// 职责: 识别可按 Codex 积分策略续接的已完成会话所属渠道。
// 关联文件:
//   internal/contexts/context.go
//   internal/server/biz/request_channel_binding.go
//   internal/server/orchestrator/candidates_quota.go
//   internal/server/orchestrator/responses_capture.go
//   internal/server/orchestrator/responses_attempt.go
// 注意事项:
//   同一 WebSocket 的多个流可能共享 trace，跨流不能借助粘性命中获得积分使用资格。

package orchestrator

import (
	"context"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

type completedChannelBindingProvider interface {
	HasCompletedChannelBinding(ctx context.Context, channelID int) (bool, error)
}

func codexCreditContinuationChannelID(ctx context.Context, req *llm.Request, previous PreviousChannelProvider, stickyID int) int {
	if shared.IsResponsesWebSocket(ctx) {
		// The dispatcher owns one lane per stream on an authenticated connection.
		// Only accepted completed responses update the lane. The outbound attempt
		// checks the actual model, endpoint and credentials before forwarding the ID.
		lane := shared.GetResponsesLane(ctx)
		_, hasProjectKey := contexts.GetAPIKeyForCurrentProject(ctx)
		scope, _ := shared.GetSessionScope(ctx)
		if lane == nil || !hasProjectKey || scope == "" ||
			req == nil || req.PreviousResponseID == nil || *req.PreviousResponseID == "" {
			return 0
		}
		record := lane.Record()
		if record.ID != *req.PreviousResponseID || record.Origin.Format != string(llm.APIFormatOpenAIResponseWebSocket) {
			return 0
		}
		return record.Origin.ChannelID
	}

	provider, ok := previous.(completedChannelBindingProvider)
	if stickyID <= 0 || !ok {
		return 0
	}
	completed, err := provider.HasCompletedChannelBinding(ctx, stickyID)
	if err != nil {
		log.Warn(ctx, "failed to verify Codex credit continuation", log.Int("channel_id", stickyID), log.Cause(err))
		return 0
	}
	if !completed {
		return 0
	}
	return stickyID
}

// A native WebSocket continuation cannot replay its history on a different
// connection. Only its verified origin can serve it, even in fallback mode.
func (d *quotaRoutingDecision) admitCodexCredits(ctx context.Context, c *ChannelModelsCandidate, policy objects.CodexCreditPolicy, continuationID func() int) {
	switch policy {
	case objects.CodexCreditAlways, objects.CodexCreditFallbackOnly, objects.CodexCreditContinuationOnly:
	default:
		return
	}

	native := shared.IsResponsesWebSocket(ctx)
	if native || policy == objects.CodexCreditContinuationOnly {
		d.continuation = c.Channel.ID != 0 && continuationID() == c.Channel.ID
	}
	switch {
	case d.continuation:
		// A channel may have separate model associations at different
		// priorities. Reject wrong ones before sticky pinning drops duplicates.
		if native && !matchesCodexOrigin(c, shared.GetResponsesLane(ctx).Record().Origin) {
			d.reason = "codex_credits_wrong_origin"
			return
		}
		d.tier, d.reason = quotaPreferred, "codex_credits_continuation"
	case policy == objects.CodexCreditContinuationOnly:
		d.reason = "codex_credits_unbound"
		return
	case policy == objects.CodexCreditFallbackOnly:
		d.tier, d.reason = quotaCreditFallback, "codex_credits_fallback"
	default:
		d.tier, d.reason = quotaPreferred, "codex_credits_allowed"
	}
	d.usesCredits = true
}

func matchesCodexOrigin(c *ChannelModelsCandidate, origin shared.ResponsesOrigin) bool {
	for i, model := range c.Models {
		format := c.APIFormat
		if len(c.modelAPIFormats) == len(c.Models) {
			format = c.modelAPIFormats[i]
		}
		if model.ActualModel == origin.Model && (format == "" || format == origin.Format) {
			return true
		}
	}
	return false
}
