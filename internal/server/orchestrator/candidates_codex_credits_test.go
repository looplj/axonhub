// 职责: 验证 Codex 积分策略与套餐软限流、会话绑定、重试及出站账号校验的交互。
// 关联文件:
//   internal/server/orchestrator/candidates_quota.go
//   internal/server/orchestrator/codex_credit_continuation.go
//   internal/server/orchestrator/outbound.go
//   internal/server/biz/provider_quota_codex.go
//   internal/server/orchestrator/provider_quota_provider.go
// 注意事项:
//   仅作备用的渠道即使优先级更高或已绑定，也必须排在可用的软限流套餐之后。
//   重启时保留套餐耗尽状态，积分资格必须由本次启动后的成功采集重新确认。

package orchestrator

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/oauth"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/codex"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func codexCreditTestToken(account, tokenID string) string {
	token := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"jti":                         tokenID,
		"https://api.openai.com/auth": map[string]string{"chatgpt_account_id": account},
	})
	return lo.Must(token.SignedString(jwt.UnsafeAllowNoneSignatureType))
}

func codexCreditCandidate(id int, policy objects.CodexCreditPolicy) (*ChannelModelsCandidate, *biz.QuotaChannelStatus) {
	c := quotaRoutingCandidate(id, "")
	c.Channel.Type = channel.TypeCodex
	c.Channel.Credentials.OAuth = &objects.OAuthCredentials{AccessToken: codexCreditTestToken("a", "original")}
	c.Channel.Settings.CodexCreditPolicy = policy
	c.Models = []biz.ChannelModelEntry{{ActualModel: "first"}, {ActualModel: "second"}}
	c.modelAPIFormats = []string{"one", "two"}
	status := quotaExhaustedStatus()
	status.ProviderType = "codex"
	status.CodexCredits = biz.NewCodexCreditStatus(c.Channel.Channel, time.Now().Add(time.Minute))
	return c, status
}

func TestCodexCreditRouting(t *testing.T) {
	for _, tc := range []struct {
		name              string
		policy            objects.CodexCreditPolicy
		sticky, confirmed bool
		want              []int
	}{
		{"default", "", true, true, []int{1, 3}},
		{"unknown policy", "future", false, false, []int{1, 3}},
		{"fallback", objects.CodexCreditFallbackOnly, false, false, []int{1, 3, 2}},
		{"sticky cannot promote fallback", objects.CodexCreditFallbackOnly, true, true, []int{1, 3, 2}},
		{"new request", objects.CodexCreditContinuationOnly, false, false, []int{1, 3}},
		{"unconfirmed selection", objects.CodexCreditContinuationOnly, true, false, []int{1, 3}},
		{"confirmed continuation", objects.CodexCreditContinuationOnly, true, true, []int{2, 1, 3}},
		{"normal priority", objects.CodexCreditAlways, false, false, []int{2, 1, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paid, status := codexCreditCandidate(2, tc.policy)
			paid.Priority = -1
			selector, _ := newQuotaRoutingSelector([]*ChannelModelsCandidate{
				paid, quotaRoutingCandidate(1, ""), quotaRoutingCandidate(3, ""),
			}, map[int]*biz.QuotaChannelStatus{
				1: nil, 2: status, 3: quotaStickyOnlyStatus(),
			}, biz.QuotaRoutingSettings{DefaultMode: objects.QuotaRoutingModeBackpressure})
			ctx := t.Context()
			if tc.sticky {
				ctx = contexts.WithTrace(ctx, &ent.Trace{ID: 10})
			}
			if tc.confirmed {
				selector.previousChannelProvider = &creditBindingStub{
					fakePreviousChannelProvider: fakePreviousChannelProvider{traceChannelIDs: map[int]int{10: 2}},
					completedID:                 2,
				}
			}
			got, err := selector.Select(ctx, &llm.Request{})
			require.NoError(t, err)
			require.Equal(t, tc.want, quotaRoutingIDs(got))
			for _, candidate := range got {
				require.Equal(t, candidate.Channel.ID == 2, candidate.UsesCodexCredits)
				if candidate.UsesCodexCredits {
					require.Len(t, candidate.Models, 2)
					require.Equal(t, []string{"one", "two"}, candidate.modelAPIFormats)
				}
			}
			require.False(t, paid.UsesCodexCredits)
			require.False(t, status.Ready)
			require.Equal(t, providerquotastatus.StatusExhausted, status.Status)
		})
	}
}

func TestCodexCreditGateNoOtherCandidate(t *testing.T) {
	c, status := codexCreditCandidate(2, objects.CodexCreditContinuationOnly)
	selector, gate := newQuotaRoutingSelector([]*ChannelModelsCandidate{c}, map[int]*biz.QuotaChannelStatus{2: status},
		biz.QuotaRoutingSettings{DefaultMode: objects.QuotaRoutingModeRemoveOnExhausted})
	selector.retryPolicy.Enabled = false
	check := func(allowed, usesCredits bool) {
		t.Helper()
		got, err := selector.Select(t.Context(), &llm.Request{})
		require.NoError(t, err)
		if allowed {
			require.Len(t, got, 1)
			require.Equal(t, usesCredits, got[0].UsesCodexCredits)
		} else {
			require.Empty(t, got)
			require.Equal(t, 1, gate.DroppedCount())
		}
	}
	check(false, false)
	c.Channel.Settings.CodexCreditPolicy = objects.CodexCreditFallbackOnly
	check(true, true)
	status.Status = providerquotastatus.StatusWarning
	check(true, false)
	status.Status = providerquotastatus.StatusExhausted
	status.CodexCredits = biz.CodexCreditStatus{}
	check(false, false)
	gate.defaultMode = objects.QuotaRoutingModeIgnoreQuota
	check(true, false)
	c.Channel.Settings.QuotaRoutingMode = objects.QuotaRoutingModeBackpressure
	check(false, false)
}

func TestCodexCreditFallbackOrderingAndBudget(t *testing.T) {
	a, first := codexCreditCandidate(3, objects.CodexCreditFallbackOnly)
	b, second := codexCreditCandidate(4, objects.CodexCreditFallbackOnly)
	selector, gate := newQuotaRoutingSelector([]*ChannelModelsCandidate{a, b, a, quotaRoutingCandidate(2, ""), quotaRoutingCandidate(1, "")},
		map[int]*biz.QuotaChannelStatus{1: nil, 2: quotaStickyOnlyStatus(), 3: first, 4: second},
		biz.QuotaRoutingSettings{DefaultMode: objects.QuotaRoutingModeBackpressure})
	tracker := &mockSelectionTracker{}
	selector.loadBalancer = NewLoadBalancer(nil, tracker, &channelBasedStrategy{scores: map[int]float64{4: 100}})
	req := &llm.Request{}
	for n := 0; n <= 3; n++ {
		selector.retryPolicy.MaxChannelRetries = n
		got, err := selector.Select(t.Context(), req)
		require.NoError(t, err)
		require.Equal(t, []int{1, 2, 4, 3}[:n+1], quotaRoutingIDs(got))
	}
	require.Equal(t, 4, tracker.selections[1])
	require.Zero(t, tracker.selections[4])

	withoutLB := WithQuotaRoutingSelector(&staticChannelSelector{candidates: []*ChannelModelsCandidate{a, quotaRoutingCandidate(2, ""), quotaRoutingCandidate(1, "")}}, gate)
	got, err := withoutLB.Select(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, []int{1, 2, 3}, quotaRoutingIDs(got))

	// Only credit backups remain. A repeated association must not consume
	// the one available retry before we get to the other channel.
	selector.retryPolicy.MaxChannelRetries = 1
	b.Priority = 1
	selector.wrapped = &staticChannelSelector{candidates: []*ChannelModelsCandidate{a, a, b}}
	got, err = selector.Select(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, []int{3, 4}, quotaRoutingIDs(got))
}

func TestCodexCreditWebSocketOriginSurvivesShortlist(t *testing.T) {
	lane := shared.NewResponsesLane("test", shared.NewResponsesBudget(1024))
	t.Cleanup(lane.Close)
	lane.Remember(shared.ResponsesRecord{ID: "tool", Origin: shared.ResponsesOrigin{ChannelID: 2, Model: "second", Format: string(llm.APIFormatOpenAIResponseWebSocket)}})
	ctx := contexts.WithAPIKey(contexts.WithProjectID(t.Context(), 1), &ent.APIKey{ID: 5, ProjectID: 1})
	ctx = shared.WithResponsesLane(shared.WithSessionScope(shared.WithResponsesWebSocket(ctx), "api_key:5:project:1"), lane)
	c, status := codexCreditCandidate(2, objects.CodexCreditContinuationOnly)
	c.modelAPIFormats[1] = string(llm.APIFormatOpenAIResponseWebSocket)
	wrongModel := *c
	wrongModel.Priority = -1
	wrongModel.Models = c.Models[:1]
	wrongModel.modelAPIFormats = c.modelAPIFormats[:1]
	selector, _ := newQuotaRoutingSelector([]*ChannelModelsCandidate{quotaRoutingCandidate(1, ""), &wrongModel, c}, map[int]*biz.QuotaChannelStatus{2: status},
		biz.QuotaRoutingSettings{DefaultMode: objects.QuotaRoutingModeBackpressure})
	selector.retryPolicy.Enabled = false
	for _, policy := range []objects.CodexCreditPolicy{objects.CodexCreditContinuationOnly, objects.CodexCreditFallbackOnly, objects.CodexCreditDisabled} {
		c.Channel.Settings.CodexCreditPolicy = policy
		got, err := selector.Select(ctx, &llm.Request{PreviousResponseID: lo.ToPtr("tool")})
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, policy != objects.CodexCreditDisabled, got[0].UsesCodexCredits)
		if got[0].UsesCodexCredits {
			require.Equal(t, c.Models, got[0].Models)
		}
	}
}

func codexCreditRequest(c *ChannelModelsCandidate) *httpclient.Request {
	return &httpclient.Request{Headers: http.Header{
		"Authorization":      {"Bearer " + c.Channel.Credentials.OAuth.AccessToken},
		"Chatgpt-Account-Id": {"a"},
	}}
}

func TestCodexCreditRestartRejectsPersistedGrant(t *testing.T) {
	ctx, client := setupTest(t)
	paid, status := codexCreditCandidate(1, objects.CodexCreditAlways)
	// Legacy rows could contain an unexpired grant for this exact account.
	// The fingerprint is the first 16 bytes of SHA-256("codex:1:a").
	client.ProviderQuotaStatus.Create().
		SetChannelID(paid.Channel.ID).
		SetProviderType(providerquotastatus.ProviderTypeCodex).
		SetStatus(providerquotastatus.StatusExhausted).
		SetReady(false).
		SetNextCheckAt(status.CodexCredits.ValidUntil).
		SetQuotaData(map[string]any{
			"credits":                    map[string]any{"has_credits": true, "balance": "12.34"},
			"_codex_credits_valid_until": status.CodexCredits.ValidUntil.UTC().Format(time.RFC3339Nano),
			"_codex_credits_account":     "a694425f099048ff04f7c5e61c761b6b",
		}).SaveX(ctx)

	provider := biz.NewProviderQuotaService(biz.ProviderQuotaServiceParams{Ent: client, SystemService: newTestSystemService(client)})
	gate := NewQuotaRoutingGate(provider, biz.QuotaRoutingSettings{DefaultMode: objects.QuotaRoutingModeRemoveOnExhausted})
	assert.Empty(t, gate.Filter(ctx, []*ChannelModelsCandidate{paid}, &llm.Request{}, 0, nil).preferred)

	out := newTestOutbound(paid.Channel)
	out.state.CurrentCandidate.UsesCodexCredits = true
	_, err := withCodexCreditAdmission(out, provider).OnOutboundRawRequest(ctx, codexCreditRequest(paid))
	require.ErrorAs(t, err, new(*QuotaExhaustedError))
}

func TestCodexCreditAdmissionRechecksEachAttempt(t *testing.T) {
	paid, status := codexCreditCandidate(1, objects.CodexCreditAlways)
	paid.UsesCodexCredits = true
	out := newTestOutbound(paid.Channel)
	out.state.CurrentCandidate = paid
	provider := &mockQuotaStatusProvider{statuses: map[int]*biz.QuotaChannelStatus{1: status}}
	admission := withCodexCreditAdmission(out, provider)
	req := codexCreditRequest(paid)
	req.Headers.Set("Authorization", "Bearer "+codexCreditTestToken("a", "refreshed"))
	got, err := admission.OnOutboundRawRequest(t.Context(), req)
	require.NoError(t, err)
	require.Same(t, req, got)

	expired := *status
	expired.CodexCredits.ValidUntil = time.Now().Add(-time.Second)
	_, otherAccount := codexCreditCandidate(2, objects.CodexCreditAlways)
	for _, updated := range []*biz.QuotaChannelStatus{nil, quotaExhaustedStatus(), &expired, otherAccount} {
		provider.statuses[1] = updated
		_, err = admission.OnOutboundRawRequest(t.Context(), req)
		require.ErrorAs(t, err, new(*QuotaExhaustedError))
		require.False(t, out.CanRetry(err))
	}

	// Plain subscription attempts do not depend on a credit observation.
	paid.UsesCodexCredits = false
	_, err = withCodexCreditAdmission(out, nil).OnOutboundRawRequest(t.Context(), &httpclient.Request{})
	require.NoError(t, err)
}

func TestCodexCreditAdmissionChecksEffectiveAccount(t *testing.T) {
	ctx := t.Context()
	paid, status := codexCreditCandidate(1, objects.CodexCreditAlways)
	paid.UsesCodexCredits = true
	transformer, err := codex.NewOutboundTransformer(codex.Params{
		TokenProvider: oauth.NewStaticTokenProvider(paid.Channel.Credentials.OAuth),
		ClientVersion: func() string { return "0.160.0" },
	})
	require.NoError(t, err)
	paid.Channel.Outbound = transformer
	paid.modelAPIFormats = nil
	raw := &httpclient.Request{Headers: http.Header{"Chatgpt-Account-Id": {"axonhub-key-1"}}}
	req := &llm.Request{RawRequest: raw, Model: "first", Messages: []llm.Message{
		{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}},
	}}
	out := newTestOutbound(paid.Channel)
	out.state.ChannelModelsCandidates = []*ChannelModelsCandidate{paid}
	out.state.LlmRequest = req
	wire, err := out.TransformRequest(ctx, req)
	require.NoError(t, err)
	wire, err = httpclient.FinalizeAuthHeaders(httpclient.MergeInboundRequest(wire, raw))
	require.NoError(t, err)
	require.Equal(t, "axonhub-key-1", raw.Headers.Get("Chatgpt-Account-Id"))
	require.Equal(t, "a", wire.Headers.Get("Chatgpt-Account-Id"))

	provider := &mockQuotaStatusProvider{statuses: map[int]*biz.QuotaChannelStatus{1: status}}
	admission := withCodexCreditAdmission(out, provider)
	_, err = admission.OnOutboundRawRequest(ctx, wire)
	require.NoError(t, err)

	// Changing both headers to another internally consistent account must
	// not let it spend against the original account's observation.
	paid.Channel.Settings.HeaderOverrideOperations = []objects.OverrideOperation{
		{Op: objects.OverrideOpSet, Path: "Authorization", Value: "Bearer " + codexCreditTestToken("b", "other")},
		{Op: objects.OverrideOpSet, Path: "Chatgpt-Account-Id", Value: "b"},
	}
	wire, err = applyOverrideRequestHeaders(out).OnOutboundRawRequest(ctx, wire)
	require.NoError(t, err)
	require.Equal(t, "b", codexCreditRequestAccount(wire.Headers))
	_, err = admission.OnOutboundRawRequest(ctx, wire)
	require.ErrorAs(t, err, new(*QuotaExhaustedError))

	// A new observation for B must not transfer an attempt selected for A.
	reauthorized, _ := codexCreditCandidate(paid.Channel.ID, objects.CodexCreditAlways)
	reauthorized.Channel.Credentials.OAuth.AccessToken = codexCreditTestToken("b", "new")
	status.CodexCredits = biz.NewCodexCreditStatus(reauthorized.Channel.Channel, time.Now().Add(time.Minute))
	_, err = admission.OnOutboundRawRequest(ctx, wire)
	require.ErrorAs(t, err, new(*QuotaExhaustedError))
}

func TestCodexCreditRequestAccountRejectsAmbiguousHeaders(t *testing.T) {
	auth := "Bearer " + codexCreditTestToken("a", "original")
	for name, headers := range map[string]http.Header{
		"missing authorization": {"Chatgpt-Account-Id": {"a"}},
		"missing account":       {"Authorization": {auth}},
		"invalid token":         {"Authorization": {"Bearer invalid"}, "Chatgpt-Account-Id": {"a"}},
		"mismatched account":    {"Authorization": {auth}, "Chatgpt-Account-Id": {"b"}},
		"duplicate token":       {"Authorization": {auth, "Bearer other"}, "Chatgpt-Account-Id": {"a"}},
		"duplicate account":     {"Authorization": {auth}, "Chatgpt-Account-Id": {"a", "b"}},
	} {
		assert.Empty(t, codexCreditRequestAccount(headers), name)
	}
}

// Expose the updated snapshot only after the candidate gets a slot. This
// exercises middleware ordering without a timing race or a real provider.
type creditRevokedAfterQueue struct {
	*mockQuotaStatusProvider
	manager *ChannelLimiterManager
}

func (q creditRevokedAfterQueue) GetQuotaStatus(ctx context.Context, id int) *biz.QuotaChannelStatus {
	if inFlight, _, _ := q.manager.Stats(id); inFlight > 0 {
		return quotaExhaustedStatus()
	}
	return q.mockQuotaStatusProvider.GetQuotaStatus(ctx, id)
}

func TestCodexCreditAdmissionAfterQueueFailsOverBeforeRPM(t *testing.T) {
	ctx, client := setupTest(t)
	ctx = contexts.WithProjectID(ctx, createTestProject(t, ctx, client).ID)
	channels, requests, system, usage := setupTestServices(t, client)
	t.Cleanup(channels.Stop)
	require.NoError(t, system.SetRetryPolicy(ctx, &biz.RetryPolicy{
		Enabled: true, MaxChannelRetries: 2, MaxSingleChannelRetries: 1, LoadBalancerStrategy: "adaptive",
	}))
	entities := createTestChannels(t, ctx, client)
	first := quotaRoutingCandidate(entities[0].ID, "")
	queued, queuedStatus := codexCreditCandidate(entities[1].ID, objects.CodexCreditFallbackOnly)
	last, lastStatus := codexCreditCandidate(entities[2].ID, objects.CodexCreditFallbackOnly)
	queued.Channel.Settings.RateLimit = &objects.ChannelRateLimit{MaxConcurrent: lo.ToPtr(int64(1)), RPM: lo.ToPtr(int64(1))}
	candidates := []*ChannelModelsCandidate{first, queued, last}
	for i, candidate := range candidates {
		key := "test-key"
		if candidate.Channel.Type == channel.TypeCodex {
			key = candidate.Channel.Credentials.OAuth.AccessToken
			candidate.Channel.Settings.HeaderOverrideOperations = []objects.OverrideOperation{
				{Op: objects.OverrideOpSet, Path: "Chatgpt-Account-Id", Value: "a"},
			}
		}
		transformer, err := openai.NewOutboundTransformer("https://mock.invalid/v1", key)
		require.NoError(t, err)
		candidate.Channel.Outbound = transformer
		candidate.Priority = i
		candidate.Models = []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}}
		candidate.modelAPIFormats = nil
	}
	manager := NewChannelLimiterManager()
	provider := &mockQuotaStatusProvider{statuses: map[int]*biz.QuotaChannelStatus{
		queued.Channel.ID: queuedStatus, last.Channel.ID: lastStatus,
	}}
	executor := &sequenceExecutor{steps: []executorStep{
		{err: &httpclient.Error{StatusCode: 429}},
		{resp: &httpclient.Response{StatusCode: 200, Body: buildMockOpenAIResponse("ok", "gpt-4", "done", 1, 1)}},
	}}
	processor := &ChatCompletionOrchestrator{
		channelSelector: &staticChannelSelector{candidates: candidates}, Inbound: openai.NewInboundTransformer(),
		RequestService: requests, ChannelService: channels, SystemService: system, UsageLogService: usage,
		PromptProvider: &stubPromptProvider{}, ModelMapper: NewModelMapper(), PipelineFactory: pipeline.NewFactory(executor),
		channelLimiterManager: manager, rateLimitTracker: manager.requestTracker,
		quotaProvider: creditRevokedAfterQueue{provider, manager},
	}
	_, err := processor.Process(ctx, buildTestRequest("gpt-4", "hello", false))
	require.NoError(t, err)
	require.Len(t, executor.requests, 2)
	require.Equal(t, last.Channel.ID, client.Request.Query().OnlyX(ctx).ChannelID)
	require.Zero(t, manager.requestTracker.GetRequestCount(queued.Channel.ID))
	inFlight, _, found := manager.Stats(queued.Channel.ID)
	require.True(t, found)
	require.Zero(t, inFlight)
}
