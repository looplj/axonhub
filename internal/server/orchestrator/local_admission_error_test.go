package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

func localAdmissionCases() map[string]error {
	ch := &biz.Channel{Channel: &ent.Channel{ID: 42, Name: "test"}}
	return map[string]error{
		"queue full":    asChannelQueueError(ch, ErrChannelQueueFull),
		"queue timeout": asChannelQueueError(ch, ErrChannelQueueTimeout),
		"rpm":           newLocalRPMExhaustedError(ch, 1),
		"model quota":   newLocalModelQuotaExhaustedError(ch, "openai/gpt-5.4"),
		"plugin":        NewPluginOverloadedError(&llm.ResponseError{StatusCode: http.StatusTooManyRequests}),
	}
}

func TestLocalAdmissionErrorClassification(t *testing.T) {
	for name, err := range localAdmissionCases() {
		t.Run(name, func(t *testing.T) {
			require.True(t, isLocalAdmissionError(err))
			require.True(t, isLocalAdmissionError(fmt.Errorf("raw middleware: %w", err)))
			require.True(t, isLocalAdmissionError(errors.Join(errors.New("another cause"), err)))
		})
	}
	for _, err := range []error{nil, context.Canceled, errors.New("network failure"), &httpclient.Error{StatusCode: 429}, &llm.ResponseError{StatusCode: 429}} {
		require.False(t, isLocalAdmissionError(err), "ordinary/upstream errors are not local admission")
	}
}

func TestLocalAdmissionDoesNotPenalizeHealthOrOverwritePerformance(t *testing.T) {
	for name, err := range localAdmissionCases() {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			wrapped := fmt.Errorf("raw middleware: %w", err)
			previous := biz.PerformanceRecord{ChannelID: 7, Success: true, RequestCompleted: true, CompletionTokens: 12}
			perf := previous
			candidate := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 42, Name: "next"}}}
			state := &PersistenceState{
				Perf: &perf, OriginalModel: "m", CurrentCandidate: candidate,
				ChannelModelsCandidates: []*ChannelModelsCandidate{candidate, {}},
				RoutingPolicy:           EffectiveRoutingPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyCircuitBreaker},
			}
			outbound := &PersistentOutboundTransformer{state: state}
			// The current attempt's request callback may not have run. A nil service
			// also ensures this path cannot enqueue an upstream failure as a side effect.
			(&performanceRecording{outbound: outbound}).OnOutboundRawError(ctx, wrapped)
			require.Equal(t, previous, perf)
			cb := biz.NewModelCircuitBreaker()
			cb.RecordError(ctx, 42, "m", false)
			circuit := withModelCircuitBreaker(outbound, cb).(*modelCircuitBreakerTracker)
			circuit.probeActive = true
			circuit.probeChannelID = 42
			circuit.probeModelID = "m"
			circuit.OnOutboundRawError(ctx, wrapped)
			require.False(t, circuit.probeActive, "admission failure still releases a probe lease")
			require.Equal(t, 1, cb.GetModelCircuitBreakerStats(ctx, 42, "m").ConsecutiveFailures)
			tracker := NewChannelRequestTracker()
			rate := &rateLimitTracking{outbound: outbound, tracker: tracker}
			// Even joined transport diagnostics must not turn a local rejection into cooldown.
			withHeaders := errors.Join(&httpclient.Error{StatusCode: 429, Headers: http.Header{"Retry-After": []string{"60"}}}, wrapped)
			rate.OnOutboundRawError(ctx, withHeaders)
			require.False(t, tracker.IsCoolingDown(42))
			require.False(t, outbound.CanRetry(wrapped))
			if isPluginOverloaded(wrapped) {
				state.PluginOverloaded = true
			}
			require.Equal(t, !isPluginOverloaded(wrapped), outbound.HasMoreChannels())
		})
	}
}

func TestAdmissionPersistenceDistinguishesEarlyPluginOverload(t *testing.T) {
	for name, admissionErr := range localAdmissionCases() {
		t.Run(name, func(t *testing.T) {
			ctx, client, state := newUpstreamModelPersistenceTest(t)
			execution := createUpstreamModelTestExecution(t, ctx, client, state.Request, "model", llm.APIFormatOpenAIChatCompletion, false)
			if isPluginOverloaded(admissionErr) {
				// This belongs to the preceding attempt, not the overloaded one.
				var err error
				execution, err = execution.Update().SetStatus(requestexecution.StatusFailed).SetErrorMessage("previous upstream failure").Save(ctx)
				require.NoError(t, err)
			}
			state.RequestExec = execution
			middleware := &persistRequestExecutionMiddleware{outbound: &PersistentOutboundTransformer{state: state}}
			middleware.OnOutboundRawError(ctx, fmt.Errorf("raw middleware: %w", admissionErr))
			saved, err := client.RequestExecution.Get(ctx, execution.ID)
			require.NoError(t, err)
			require.Equal(t, requestexecution.StatusFailed, saved.Status)
			if isPluginOverloaded(admissionErr) {
				require.Equal(t, "previous upstream failure", saved.ErrorMessage)
			} else {
				require.NotEmpty(t, saved.ErrorMessage)
			}
		})
	}
}

func TestLocalAdmissionDoesNotAdvanceCredentialDisableRules(t *testing.T) {
	ctx, client, state := newUpstreamModelPersistenceTest(t)
	entity, err := client.Channel.Get(ctx, state.Request.ChannelID)
	require.NoError(t, err)
	entity, err = entity.Update().SetCredentials(objects.ChannelCredentials{APIKeys: []string{"key1", "key2"}}).
		SetPolicies(objects.ChannelPolicies{
			APIKeyAutoDisableMode:  objects.APIKeyAutoDisableModeCustom,
			APIKeyAutoDisableRules: []objects.APIKeyAutoDisableRule{{StatusCodes: []int{429}, Times: 2, Action: objects.APIKeyAutoDisableActionTemporary, DisableDurationMinutes: lo.ToPtr(30)}},
		}).Save(ctx)
	require.NoError(t, err)
	svc := biz.NewChannelServiceForTest(client)
	ch := &biz.Channel{Channel: entity}
	svc.SetEnabledChannelsForTest([]*biz.Channel{ch})
	state.ChannelService = svc
	state.CurrentCandidate = &ChannelModelsCandidate{Channel: ch}
	outbound := &PersistentOutboundTransformer{state: state}
	ctx = contexts.WithChannelAPIKey(ctx, "key1")
	for _, localErr := range localAdmissionCases() {
		maybeEvaluateChannelAPIKeyRulesOnFailure(ctx, outbound, fmt.Errorf("wrapped: %w", localErr))
	}
	saved, err := client.Channel.Get(ctx, entity.ID)
	require.NoError(t, err)
	require.Empty(t, saved.DisabledAPIKeys)
	// A real upstream rejection must still count. Two real failures, not local
	// rejections, are required to reach the configured threshold.
	upstreamErr := &httpclient.Error{StatusCode: 429, Body: []byte(`{"error":{"message":"upstream limit"}}`)}
	maybeEvaluateChannelAPIKeyRulesOnFailure(ctx, outbound, upstreamErr)
	saved, err = client.Channel.Get(ctx, entity.ID)
	require.NoError(t, err)
	require.Empty(t, saved.DisabledAPIKeys)
	maybeEvaluateChannelAPIKeyRulesOnFailure(ctx, outbound, upstreamErr)
	saved, err = client.Channel.Get(ctx, entity.ID)
	require.NoError(t, err)
	require.Len(t, saved.DisabledAPIKeys, 1)
	require.Equal(t, "key1", saved.DisabledAPIKeys[0].Key)
}

func TestProcessPluginOverloadPreservesPreviousExecutionFailure(t *testing.T) {
	ctx := authz.WithTestBypass(context.Background())
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	ctx = ent.NewContext(ctx, client)
	project := createTestProject(t, ctx, client)
	ctx = contexts.WithProjectID(ctx, project.ID)
	ch := createTestChannel(t, ctx, client)
	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)
	require.NoError(t, systemService.SetRetryPolicy(ctx, &biz.RetryPolicy{
		Enabled: true, MaxChannelRetries: 1, MaxSingleChannelRetries: 1,
		LoadBalancerStrategy: "adaptive", TraceStickyMode: biz.TraceStickyPreferPreviousChannel,
	}))
	provider, err := openai.NewOutboundTransformer(ch.BaseURL, ch.Credentials.APIKey)
	require.NoError(t, err)
	selector := &staticChannelSelector{candidates: []*ChannelModelsCandidate{{
		Channel: &biz.Channel{Channel: ch, Outbound: provider}, TraceSticky: true,
		Models: []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}},
	}}}
	executor := &sequenceExecutor{steps: []executorStep{
		{err: &httpclient.Error{StatusCode: 500, Body: []byte(`{"error":{"message":"first upstream failure"}}`)}},
		{resp: &httpclient.Response{StatusCode: 200, Body: buildMockOpenAIResponse("unexpected", "gpt-4", "not reached", 1, 1)}},
	}}
	hook := &overloadOnSecondAttempt{}
	processor := &ChatCompletionOrchestrator{
		channelSelector: selector, Inbound: openai.NewInboundTransformer(), RequestService: requestService, ChannelService: channelService,
		PromptProvider: &stubPromptProvider{}, SystemService: systemService, UsageLogService: usageLogService,
		PipelineFactory: pipeline.NewFactory(executor), ModelMapper: NewModelMapper(), channelLimiterManager: NewChannelLimiterManager(),
		Plugins: PluginIntegration{Hooks: hookProvider{middleware: hook}},
	}
	_, err = processor.Process(ctx, buildTestRequest("gpt-4", "Hello", false))
	var overloaded *PluginOverloadedError
	require.ErrorAs(t, err, &overloaded)
	require.Equal(t, 429, overloaded.Response.StatusCode)
	require.Equal(t, 2, hook.calls)
	require.Len(t, executor.requests, 1)
	executions, err := client.RequestExecution.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, executions, 1)
	require.Equal(t, requestexecution.StatusFailed, executions[0].Status)
	require.Contains(t, executions[0].ErrorMessage, "first upstream failure")
	require.NotContains(t, executions[0].ErrorMessage, "plugin_overloaded")
	requests, err := client.Request.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, requests, 1)
	require.Equal(t, request.StatusFailed, requests[0].Status)
}

// Attempt-only hooks do not own any request-scoped resources.
type overloadOnSecondAttempt struct {
	pipeline.DummyMiddleware

	calls int
}

func (h *overloadOnSecondAttempt) OnOutboundRawRequest(_ context.Context, req *httpclient.Request) (*httpclient.Request, error) {
	h.calls++
	if h.calls == 2 {
		return nil, NewPluginOverloadedError(&llm.ResponseError{StatusCode: 429, Detail: llm.ErrorDetail{Code: "plugin_overloaded", Message: "plugin at capacity"}})
	}
	return req, nil
}

func TestOrchestrator_FailoverWhenChannelHasNoEligibleAPIKeyForModel(t *testing.T) {
	ctx := authz.WithTestBypass(context.Background())
	client := enttest.NewEntClient(t, "sqlite3", "file:model_key_failover?mode=memory&_fk=0")
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	ctx = ent.NewContext(ctx, client)

	project := createTestProject(t, ctx, client)
	ctx = contexts.WithProjectID(ctx, project.ID)

	// Channel 1: Primary channel with a single $0-balance subscription key (eligible for glm-5, exhausted for gpt-5.4).
	ch1 := client.Channel.Create().
		SetName("primary-sub-only").
		SetType(channel.TypeOpencodeGo).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://opencode.ai/zen/go/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "key_sub_zero_balance"}).
		SetSupportedModels([]string{"glm-5", "gpt-5.4"}).
		SetDefaultTestModel("glm-5").
		SaveX(ctx)
	client.ProviderQuotaStatus.Create().
		SetChannelID(ch1.ID).
		SetProviderType(providerquotastatus.ProviderTypeOpencodeGo).
		SetStatus(providerquotastatus.StatusAvailable).
		SetReady(true).
		SetQuotaData(map[string]any{
			"_api_key_quotas": []map[string]any{
				{
					"ref":    provider_quota.APIKeyQuotaRef("key_sub_zero_balance"),
					"index":  1,
					"status": "available",
					"ready":  true,
					"quotaData": map[string]any{
						"_limits": []map[string]any{
							{
								"type":       "token",
								"status":     "available",
								"usageRatio": 0.0,
								"ready":      true,
								"window":     "monthly",
								"models":     []string{"glm-5"},
							},
							{
								"type":          "token",
								"status":        "exhausted",
								"usageRatio":    1.0,
								"ready":         false,
								"window":        "credits",
								"excludeModels": []string{"glm-5"},
							},
						},
					},
				},
			},
		}).
		SetNextCheckAt(time.Now().Add(time.Hour)).
		SaveX(ctx)

	// Channel 2: Funded backup channel for gpt-5.4.
	ch2 := client.Channel.Create().
		SetName("funded-backup").
		SetType(channel.TypeOpencodeGo).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://opencode.ai/zen/go/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "key_funded_backup"}).
		SetSupportedModels([]string{"gpt-5.4"}).
		SetDefaultTestModel("gpt-5.4").
		SaveX(ctx)

	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)
	require.NoError(t, systemService.SetRetryPolicy(ctx, &biz.RetryPolicy{
		Enabled:                 true,
		MaxChannelRetries:       2,
		MaxSingleChannelRetries: 2,
		LoadBalancerStrategy:    "adaptive",
	}))

	built1, err := channelService.GetChannel(ctx, ch1.ID)
	require.NoError(t, err)
	built2, err := channelService.GetChannel(ctx, ch2.ID)
	require.NoError(t, err)
	built1.HTTPClient = nil
	built2.HTTPClient = nil
	channelService.SetEnabledChannelsForTest([]*biz.Channel{built1, built2})
	require.NotNil(t, built1)
	require.NotNil(t, built2)
	require.False(t, built1.HasEligibleAPIKeyForModel("gpt-5.4"))
	require.True(t, built1.HasEligibleAPIKeyForModel("glm-5"))

	// 1. Cross-channel failover when Candidate 1 only targets gpt-5.4:
	// zero HTTP calls sent to Channel 1, immediate failover to Channel 2 with key_funded_backup.
	executor := &sequenceExecutor{steps: []executorStep{
		{resp: &httpclient.Response{StatusCode: 200, Body: buildMockOpenAIResponse("resp-1", "gpt-5.4", "ok", 5, 5)}},
	}}
	selector := &staticChannelSelector{candidates: []*ChannelModelsCandidate{
		{Channel: built1, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-5.4", ActualModel: "gpt-5.4"}}},
		{Channel: built2, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-5.4", ActualModel: "gpt-5.4"}}},
	}}
	processor := &ChatCompletionOrchestrator{
		channelSelector:       selector,
		Inbound:               openai.NewInboundTransformer(),
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(executor),
		ModelMapper:           NewModelMapper(),
		channelLimiterManager: NewChannelLimiterManager(),
	}
	_, err = processor.Process(ctx, buildTestRequest("gpt-5.4", "Hello", false))
	require.NoError(t, err)
	require.Len(t, executor.requests, 1)
	require.Equal(t, "Bearer key_funded_backup", executor.requests[0].Headers.Get("Authorization"))

	// 2. Multi-model candidate failover on the same channel: [gpt-5.4 -> glm-5] advances to glm-5 with key_sub_zero_balance.
	executorSameChannel := &sequenceExecutor{steps: []executorStep{
		{resp: &httpclient.Response{StatusCode: 200, Body: buildMockOpenAIResponse("resp-2", "glm-5", "ok", 5, 5)}},
	}}
	selectorSameChannel := &staticChannelSelector{candidates: []*ChannelModelsCandidate{
		{
			Channel: built1,
			Models: []biz.ChannelModelEntry{
				{RequestModel: "coding-alias", ActualModel: "gpt-5.4"},
				{RequestModel: "coding-alias", ActualModel: "glm-5"},
			},
		},
	}}
	processorSameChannel := &ChatCompletionOrchestrator{
		channelSelector:       selectorSameChannel,
		Inbound:               openai.NewInboundTransformer(),
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(executorSameChannel),
		ModelMapper:           NewModelMapper(),
		channelLimiterManager: NewChannelLimiterManager(),
	}
	_, err = processorSameChannel.Process(ctx, buildTestRequest("coding-alias", "Hello", false))
	require.NoError(t, err)
	require.Len(t, executorSameChannel.requests, 1)
	require.Equal(t, "Bearer key_sub_zero_balance", executorSameChannel.requests[0].Headers.Get("Authorization"))
	require.Contains(t, string(executorSameChannel.requests[0].Body), `"glm-5"`)
}
