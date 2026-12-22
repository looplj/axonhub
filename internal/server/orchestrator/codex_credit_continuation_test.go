// 职责: 验证 Codex 积分续接所需的成功绑定和独立的原生 WebSocket 流归属验证。
// 关联文件:
//   internal/server/orchestrator/codex_credit_continuation.go
//   internal/server/orchestrator/responses_capture.go

package orchestrator

import (
	"context"
	"errors"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

type creditBindingStub struct {
	fakePreviousChannelProvider

	completedID int
	err         error
}

func (p *creditBindingStub) HasCompletedChannelBinding(_ context.Context, channelID int) (bool, error) {
	return channelID == p.completedID, p.err
}

func TestCodexCreditContinuationRequiresConfirmedStickyID(t *testing.T) {
	req := &llm.Request{PreviousResponseID: lo.ToPtr("client-supplied")}
	provider := &creditBindingStub{completedID: 42}
	require.Zero(t, codexCreditContinuationChannelID(t.Context(), req, &fakePreviousChannelProvider{}, 42))
	require.Zero(t, codexCreditContinuationChannelID(t.Context(), req, provider, 0))
	require.Zero(t, codexCreditContinuationChannelID(t.Context(), req, provider, 7))
	require.Equal(t, 42, codexCreditContinuationChannelID(t.Context(), req, provider, 42))
	provider.err = errors.New("unavailable")
	require.Zero(t, codexCreditContinuationChannelID(t.Context(), req, provider, 42))
}

func TestCodexCreditContinuationWebSocketRequiresExactCompletedLane(t *testing.T) {
	lane := shared.NewResponsesLane("first", shared.NewResponsesBudget(100))
	other := shared.NewResponsesLane("second", shared.NewResponsesBudget(100))
	t.Cleanup(lane.Close)
	t.Cleanup(other.Close)
	ctx := contexts.WithAPIKey(contexts.WithProjectID(t.Context(), 1), &ent.APIKey{ID: 5, ProjectID: 1})
	ctx = shared.WithSessionScope(shared.WithResponsesWebSocket(ctx), "api_key:5:project:1")
	ctx = shared.WithResponsesAttempt(shared.WithResponsesLane(ctx, lane), &shared.ResponsesAttempt{})
	shared.GetResponsesAttempt(ctx).SetOrigin(shared.ResponsesOrigin{ChannelID: 23, Format: string(llm.APIFormatOpenAIResponseWebSocket)})
	c := newResponsesContinuation(nil, nil)
	req := &llm.Request{PreviousResponseID: lo.ToPtr("tool")}
	fallback := &creditBindingStub{completedID: 42}
	c.capture.body = []byte(`{"id":"tool","status":"failed"}`)
	c.accept(ctx)
	require.Zero(t, codexCreditContinuationChannelID(ctx, req, fallback, 42))
	c.capture.body = []byte(`{"id":"tool","status":"completed"}`)
	c.accept(ctx)
	require.Equal(t, 23, codexCreditContinuationChannelID(ctx, req, nil, 0))
	require.Equal(t, 23, codexCreditContinuationChannelID(ctx, req, fallback, 42))
	require.Zero(t, codexCreditContinuationChannelID(shared.WithResponsesLane(ctx, other), req, fallback, 42))
	require.Zero(t, codexCreditContinuationChannelID(shared.WithSessionScope(ctx, ""), req, fallback, 42))
	foreign := contexts.WithAPIKey(contexts.WithProjectID(t.Context(), 2), &ent.APIKey{ID: 5, ProjectID: 1})
	foreign = shared.WithSessionScope(shared.WithResponsesWebSocket(foreign), "api_key:5:project:1")
	require.Zero(t, codexCreditContinuationChannelID(shared.WithResponsesLane(foreign, lane), req, fallback, 42))
	require.Zero(t, codexCreditContinuationChannelID(ctx, &llm.Request{}, fallback, 42))
	c.capture.body = []byte(`{"id":"later","status":"completed"}`)
	c.accept(ctx)
	require.Zero(t, codexCreditContinuationChannelID(ctx, req, fallback, 42))
	shared.GetResponsesAttempt(ctx).SetOrigin(shared.ResponsesOrigin{ChannelID: 23, Format: string(llm.APIFormatOpenAIResponse)})
	c.capture.body = []byte(`{"id":"tool","status":"completed"}`)
	c.accept(ctx)
	require.Zero(t, codexCreditContinuationChannelID(ctx, req, fallback, 42))
}
