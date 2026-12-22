package orchestrator

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer/openai/codex"
)

// ProviderQuotaStatusProvider provides quota status information for channels.
type ProviderQuotaStatusProvider interface {
	GetQuotaStatus(ctx context.Context, channelID int) *biz.QuotaChannelStatus
}

// Selection runs once, but a retry or a wait for a concurrency slot can
// outlive the credit observation. Recheck the account on every paid attempt.
func withCodexCreditAdmission(outbound *PersistentOutboundTransformer, provider ProviderQuotaStatusProvider) pipeline.Middleware {
	return pipeline.OnRawRequest("codex-credit-admission", func(ctx context.Context, req *httpclient.Request) (*httpclient.Request, error) {
		candidate := outbound.state.CurrentCandidate
		if candidate == nil || !candidate.UsesCodexCredits {
			return req, nil
		}

		ch := candidate.Channel.Channel
		status := provider.GetQuotaStatus(ctx, ch.ID)
		if !status.CodexCreditsCoverAttempt(ch, codexCreditRequestAccount(req.Headers), time.Now()) {
			return nil, NewQuotaExhaustedError(outbound.GetRequestedModel())
		}
		return req, nil
	})
}

// Header overrides can replace or append credentials after transformation.
// Only an unambiguous token and matching account header identify a paid attempt.
func codexCreditRequestAccount(headers http.Header) string {
	auth, accounts := headers.Values("Authorization"), headers.Values("Chatgpt-Account-Id")
	if len(auth) != 1 || len(accounts) != 1 {
		return ""
	}
	token, ok := strings.CutPrefix(auth[0], "Bearer ")
	if !ok || codex.ExtractChatGPTAccountIDFromJWT(token) != accounts[0] {
		return ""
	}
	return accounts[0]
}
