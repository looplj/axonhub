// 职责: 验证同协议默认透传跳过 Inbound/Outbound TransformRequest 并支持按需惰性物化。
// 关联文件:
//   internal/server/orchestrator/inbound.go
//   internal/server/orchestrator/outbound.go
//   internal/server/orchestrator/pass_through.go
//   internal/server/orchestrator/candidates_condition.go
//   internal/server/orchestrator/prompt_protection.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer"
	anthropictransformer "github.com/looplj/axonhub/llm/transformer/anthropic"
	geminitransformer "github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/openai"
	responsestransformer "github.com/looplj/axonhub/llm/transformer/openai/responses"
)

type spyPassThroughInbound struct {
	transformer.Inbound
	pt             transformer.PassThroughInbound
	transformCalls atomic.Int32
	extractCalls   atomic.Int32
}

func (s *spyPassThroughInbound) ExtractRequestMetadata(ctx context.Context, req *httpclient.Request) (*transformer.InboundRequestMetadata, error) {
	s.extractCalls.Add(1)
	return s.pt.ExtractRequestMetadata(ctx, req)
}

func (s *spyPassThroughInbound) TransformRequest(ctx context.Context, req *httpclient.Request) (*llm.Request, error) {
	s.transformCalls.Add(1)
	return s.Inbound.TransformRequest(ctx, req)
}

type spyPassThroughOutbound struct {
	transformer.Outbound
	pt             transformer.PassThroughOutbound
	transformCalls atomic.Int32
	directCalls    atomic.Int32
}

func (s *spyPassThroughOutbound) TransformPassThroughRequest(ctx context.Context, rawReq *httpclient.Request, model string, stream *bool) (*httpclient.Request, error) {
	s.directCalls.Add(1)
	return s.pt.TransformPassThroughRequest(ctx, rawReq, model, stream)
}

func (s *spyPassThroughOutbound) TransformRequest(ctx context.Context, req *llm.Request) (*httpclient.Request, error) {
	s.transformCalls.Add(1)
	return s.Outbound.TransformRequest(ctx, req)
}

type stubPromptProtectionChecker struct {
	rules []*ent.PromptProtectionRule
	calls atomic.Int32
}

func (s *stubPromptProtectionChecker) ListEnabledRules(_ context.Context) ([]*ent.PromptProtectionRule, error) {
	return s.rules, nil
}

func (s *stubPromptProtectionChecker) Protect(_ context.Context, req *llm.Request) (*llm.Request, error) {
	s.calls.Add(1)
	return req, nil
}

func TestDirectPassThrough_SkipsLLMRequestConversion(t *testing.T) {
	tests := []struct {
		name         string
		channelType  channel.Type
		baseURL      string
		inbound      func() transformer.Inbound
		outbound     func(baseURL, apiKey string) (transformer.Outbound, error)
		httpReq      *httpclient.Request
		respBody     []byte
		wantUnknown  string
		wantEffort   string
		effortPath   string
		effortMap    []llm.ReasoningEffortMapping
		mappedModel  string
		wantReqModel string
	}{
		{
			name:        "openai chat completions",
			channelType: channel.TypeOpenai,
			baseURL:     "https://api.openai.com/v1",
			inbound:     func() transformer.Inbound { return openai.NewInboundTransformer() },
			outbound:    openai.NewOutboundTransformer,
			httpReq: &httpclient.Request{
				Method: http.MethodPost,
				Path:   "/v1/chat/completions",
				Headers: http.Header{
					"Content-Type": []string{"application/json"},
				},
				Body: []byte(`{"model":"alias-gpt","reasoning_effort":"none","vendor_ext":{"keep":true},"messages":[{"role":"user","content":"hi"}]}`),
			},
			respBody:     buildMockOpenAIResponse("chatcmpl-pt", "upstream-gpt", "ok", 1, 2),
			wantUnknown:  "vendor_ext.keep",
			effortPath:   "reasoning_effort",
			wantEffort:   "low",
			effortMap:    []llm.ReasoningEffortMapping{{From: llm.ReasoningEffortNone, To: llm.ReasoningEffortLow}},
			mappedModel:  "upstream-gpt",
			wantReqModel: "alias-gpt",
		},
		{
			name:        "anthropic messages",
			channelType: channel.TypeAnthropic,
			baseURL:     "https://api.anthropic.com",
			inbound:     func() transformer.Inbound { return anthropictransformer.NewInboundTransformer() },
			outbound:    anthropictransformer.NewOutboundTransformer,
			// Intentionally omit max_tokens: TransformRequest would reject this,
			// proving direct pass-through never calls full inbound conversion.
			httpReq: &httpclient.Request{
				Method: http.MethodPost,
				Path:   "/v1/messages",
				Headers: http.Header{
					"Content-Type": []string{"application/json"},
				},
				Body: []byte(`{"model":"alias-claude","output_config":{"effort":"none"},"vendor_ext":{"keep":true},"messages":[{"role":"user","content":"hi"}]}`),
			},
			respBody:     []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"upstream-claude","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`),
			wantUnknown:  "vendor_ext.keep",
			effortPath:   "output_config.effort",
			wantEffort:   "low",
			effortMap:    []llm.ReasoningEffortMapping{{From: llm.ReasoningEffortNone, To: llm.ReasoningEffortLow}},
			mappedModel:  "upstream-claude",
			wantReqModel: "alias-claude",
		},
		{
			name:        "openai responses",
			channelType: channel.TypeOpenai,
			baseURL:     "https://api.openai.com/v1",
			inbound:     func() transformer.Inbound { return responsestransformer.NewInboundTransformer() },
			outbound: func(baseURL, apiKey string) (transformer.Outbound, error) {
				return responsestransformer.NewOutboundTransformer(baseURL, apiKey)
			},
			httpReq: &httpclient.Request{
				Method: http.MethodPost,
				Path:   "/v1/responses",
				Headers: http.Header{
					"Content-Type": []string{"application/json"},
				},
				Body: []byte(`{"model":"alias-resp","reasoning":{"effort":"none"},"vendor_ext":{"keep":true},"input":"hi"}`),
			},
			respBody:     []byte(`{"id":"resp_1","object":"response","status":"completed","model":"upstream-resp","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`),
			wantUnknown:  "vendor_ext.keep",
			effortPath:   "reasoning.effort",
			wantEffort:   "low",
			effortMap:    []llm.ReasoningEffortMapping{{From: llm.ReasoningEffortNone, To: llm.ReasoningEffortLow}},
			mappedModel:  "upstream-resp",
			wantReqModel: "alias-resp",
		},
		{
			name:        "gemini contents",
			channelType: channel.TypeGemini,
			baseURL:     "https://generativelanguage.googleapis.com",
			inbound:     func() transformer.Inbound { return geminitransformer.NewInboundTransformer() },
			outbound:    geminitransformer.NewOutboundTransformer,
			httpReq: &httpclient.Request{
				Method: http.MethodPost,
				Path:   "/v1beta/models/alias-gemini:generateContent",
				Headers: http.Header{
					"Content-Type": []string{"application/json"},
				},
				Body: []byte(`{"vendor_ext":{"keep":true},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
			},
			respBody:     []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3}}`),
			wantUnknown:  "vendor_ext.keep",
			mappedModel:  "upstream-gemini",
			wantReqModel: "alias-gemini",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := authz.WithTestBypass(context.Background())
			client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
			defer client.Close()
			ctx = ent.NewContext(ctx, client)

			project := createTestProject(t, ctx, client)
			ctx = contexts.WithProjectID(ctx, project.ID)

			ch, err := client.Channel.Create().
				SetType(tt.channelType).
				SetName("Direct PT Channel").
				SetBaseURL(tt.baseURL).
				SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
				SetSupportedModels([]string{tt.wantReqModel}).
				SetDefaultTestModel(tt.wantReqModel).
				SetSettings(&objects.ChannelSettings{
					TransformOptions: objects.TransformOptions{
						ReasoningEffortMapping: tt.effortMap,
					},
				}).
				Save(ctx)
			require.NoError(t, err)

			channelService, requestService, systemService, usageLogService := setupTestServices(t, client)

			rawIn := tt.inbound()
			spyIn := &spyPassThroughInbound{Inbound: rawIn, pt: rawIn.(transformer.PassThroughInbound)}

			rawOut, err := tt.outbound(ch.BaseURL, ch.Credentials.APIKey)
			require.NoError(t, err)
			spyOut := &spyPassThroughOutbound{Outbound: rawOut, pt: rawOut.(transformer.PassThroughOutbound)}

			bizCh := &biz.Channel{Channel: ch, Outbound: spyOut}
			selector := &staticChannelSelector{
				candidates: []*ChannelModelsCandidate{{
					Channel:   bizCh,
					APIFormat: string(rawOut.APIFormat()),
					Models:    []biz.ChannelModelEntry{{RequestModel: tt.wantReqModel, ActualModel: tt.mappedModel}},
				}},
			}

			executor := &mockExecutor{
				response: &httpclient.Response{
					StatusCode: http.StatusOK,
					Body:       tt.respBody,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
				},
			}

			checker := &stubPromptProtectionChecker{}
			orch := &ChatCompletionOrchestrator{
				channelSelector:       selector,
				Inbound:               spyIn,
				RequestService:        requestService,
				ChannelService:        channelService,
				PromptProvider:        &stubPromptProvider{},
				PromptProtecter:       checker,
				SystemService:         systemService,
				UsageLogService:       usageLogService,
				PipelineFactory:       pipeline.NewFactory(executor),
				ModelMapper:           NewModelMapper(),
				channelLimiterManager: NewChannelLimiterManager(),
			}

			result, err := orch.Process(ctx, tt.httpReq)
			require.NoError(t, err)
			require.NotNil(t, result.ChatCompletion)

			assert.Equal(t, int32(1), spyIn.extractCalls.Load(), "should extract lightweight metadata")
			assert.Equal(t, int32(0), spyIn.transformCalls.Load(), "should skip inbound TransformRequest")
			assert.Equal(t, int32(1), spyOut.directCalls.Load(), "should use direct pass-through outbound")
			assert.Equal(t, int32(0), spyOut.transformCalls.Load(), "should skip outbound TransformRequest")
			assert.Equal(t, int32(0), checker.calls.Load(), "should skip prompt protection when no rules are enabled")

			require.NotNil(t, executor.lastRequest)
			assert.True(t, gjson.GetBytes(executor.lastRequest.Body, tt.wantUnknown).Bool(), "unknown fields must be preserved")
			if tt.effortPath != "" {
				assert.Equal(t, tt.wantEffort, gjson.GetBytes(executor.lastRequest.Body, tt.effortPath).String())
			}
			if tt.channelType != channel.TypeGemini {
				assert.Equal(t, tt.mappedModel, gjson.GetBytes(executor.lastRequest.Body, "model").String())
			} else {
				assert.Contains(t, executor.lastRequest.URL, tt.mappedModel)
			}

			execs, err := client.RequestExecution.Query().All(ctx)
			require.NoError(t, err)
			require.Len(t, execs, 1)
			assert.True(t, execs[0].PassThroughApplied)
		})
	}
}

func TestDirectPassThrough_CrossProtocolMaterializesLazily(t *testing.T) {
	ctx := authz.WithTestBypass(context.Background())
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()
	ctx = ent.NewContext(ctx, client)

	project := createTestProject(t, ctx, client)
	ctx = contexts.WithProjectID(ctx, project.ID)

	ch, err := client.Channel.Create().
		SetType(channel.TypeAnthropic).
		SetName("Anthropic Target").
		SetBaseURL("https://api.anthropic.com").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"claude-test"}).
		SetDefaultTestModel("claude-test").
		Save(ctx)
	require.NoError(t, err)

	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)

	rawIn := openai.NewInboundTransformer()
	spyIn := &spyPassThroughInbound{Inbound: rawIn, pt: rawIn}

	rawOut, err := anthropictransformer.NewOutboundTransformer(ch.BaseURL, ch.Credentials.APIKey)
	require.NoError(t, err)
	spyOut := &spyPassThroughOutbound{Outbound: rawOut, pt: rawOut.(transformer.PassThroughOutbound)}

	selector := &staticChannelSelector{
		candidates: []*ChannelModelsCandidate{{
			Channel:   &biz.Channel{Channel: ch, Outbound: spyOut},
			APIFormat: string(rawOut.APIFormat()),
			Models:    []biz.ChannelModelEntry{{RequestModel: "claude-test", ActualModel: "claude-test"}},
		}},
	}

	executor := &mockExecutor{
		response: &httpclient.Response{
			StatusCode: http.StatusOK,
			Body:       []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`),
			Headers:    http.Header{"Content-Type": []string{"application/json"}},
		},
	}

	orch := &ChatCompletionOrchestrator{
		channelSelector:       selector,
		Inbound:               spyIn,
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(executor),
		ModelMapper:           NewModelMapper(),
		channelLimiterManager: NewChannelLimiterManager(),
	}

	result, err := orch.Process(ctx, buildTestRequest("claude-test", "hello", false))
	require.NoError(t, err)
	require.NotNil(t, result.ChatCompletion)

	assert.Equal(t, int32(1), spyIn.extractCalls.Load())
	assert.Equal(t, int32(1), spyIn.transformCalls.Load(), "cross-protocol must materialize inbound")
	assert.Equal(t, int32(0), spyOut.directCalls.Load(), "cross-protocol must not use direct pass-through")
	assert.Equal(t, int32(1), spyOut.transformCalls.Load())
}

func TestDirectPassThrough_FailoverToCrossProtocolMaterializesOnce(t *testing.T) {
	ctx := authz.WithTestBypass(context.Background())
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()
	ctx = ent.NewContext(ctx, client)

	project := createTestProject(t, ctx, client)
	ctx = contexts.WithProjectID(ctx, project.ID)

	primaryCh, err := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("Primary OpenAI").
		SetBaseURL("https://api.openai.com/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"dual-model"}).
		SetDefaultTestModel("dual-model").
		Save(ctx)
	require.NoError(t, err)

	backupCh, err := client.Channel.Create().
		SetType(channel.TypeAnthropic).
		SetName("Backup Anthropic").
		SetBaseURL("https://api.anthropic.com").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"dual-model"}).
		SetDefaultTestModel("dual-model").
		Save(ctx)
	require.NoError(t, err)

	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)
	require.NoError(t, systemService.SetRetryPolicy(ctx, &biz.RetryPolicy{
		Enabled:                 true,
		MaxChannelRetries:       1,
		MaxSingleChannelRetries: 0,
		LoadBalancerStrategy:    "adaptive",
	}))

	rawIn := openai.NewInboundTransformer()
	spyIn := &spyPassThroughInbound{Inbound: rawIn, pt: rawIn}

	primaryOut, err := openai.NewOutboundTransformer(primaryCh.BaseURL, primaryCh.Credentials.APIKey)
	require.NoError(t, err)
	spyPrimary := &spyPassThroughOutbound{Outbound: primaryOut, pt: primaryOut.(transformer.PassThroughOutbound)}

	backupOut, err := anthropictransformer.NewOutboundTransformer(backupCh.BaseURL, backupCh.Credentials.APIKey)
	require.NoError(t, err)
	spyBackup := &spyPassThroughOutbound{Outbound: backupOut, pt: backupOut.(transformer.PassThroughOutbound)}

	selector := &staticChannelSelector{
		candidates: []*ChannelModelsCandidate{
			{
				Channel:   &biz.Channel{Channel: primaryCh, Outbound: spyPrimary},
				APIFormat: string(primaryOut.APIFormat()),
				Models:    []biz.ChannelModelEntry{{RequestModel: "dual-model", ActualModel: "dual-model"}},
			},
			{
				Channel:   &biz.Channel{Channel: backupCh, Outbound: spyBackup},
				APIFormat: string(backupOut.APIFormat()),
				Models:    []biz.ChannelModelEntry{{RequestModel: "dual-model", ActualModel: "dual-model"}},
			},
		},
	}

	executor := &sequenceExecutor{
		steps: []executorStep{
			{err: &httpclient.Error{
				StatusCode: http.StatusInternalServerError,
				Body:       []byte(`{"error":{"message":"boom","type":"api_error"}}`),
			}},
			{resp: &httpclient.Response{
				StatusCode: http.StatusOK,
				Body:       []byte(`{"id":"msg_backup","type":"message","role":"assistant","model":"dual-model","content":[{"type":"text","text":"recovered"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`),
				Headers:    http.Header{"Content-Type": []string{"application/json"}},
			}},
		},
	}

	orch := &ChatCompletionOrchestrator{
		channelSelector:       selector,
		Inbound:               spyIn,
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(executor),
		ModelMapper:           NewModelMapper(),
		channelLimiterManager: NewChannelLimiterManager(),
	}

	result, err := orch.Process(ctx, buildTestRequest("dual-model", "hello", false))
	require.NoError(t, err)
	require.NotNil(t, result.ChatCompletion)

	assert.Equal(t, int32(1), spyIn.extractCalls.Load())
	assert.Equal(t, int32(1), spyIn.transformCalls.Load(), "should materialize once on failover")
	assert.Equal(t, int32(1), spyPrimary.directCalls.Load(), "primary same-protocol attempt should use direct pass-through")
	assert.Equal(t, int32(0), spyPrimary.transformCalls.Load())
	assert.Equal(t, int32(0), spyBackup.directCalls.Load())
	assert.Equal(t, int32(1), spyBackup.transformCalls.Load())

	var resp openai.Response
	require.NoError(t, json.Unmarshal(result.ChatCompletion.Body, &resp))
	require.Len(t, resp.Choices, 1)
	assert.Equal(t, "recovered", lo.FromPtr(resp.Choices[0].Message.Content.Content))
}

func TestDirectPassThrough_DisabledAndTransformOptionsMaterialize(t *testing.T) {
	tests := []struct {
		name            string
		disableGlobal   bool
		channelSettings *objects.ChannelSettings
	}{
		{
			name:          "global pass-through disabled",
			disableGlobal: true,
		},
		{
			name: "channel pass-through disabled",
			channelSettings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(false),
			},
		},
		{
			name: "channel transform options enabled",
			channelSettings: &objects.ChannelSettings{
				TransformOptions: objects.TransformOptions{
					ForceArrayStop: true,
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := authz.WithTestBypass(context.Background())
			client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
			defer client.Close()
			ctx = ent.NewContext(ctx, client)

			project := createTestProject(t, ctx, client)
			ctx = contexts.WithProjectID(ctx, project.ID)

			ch, err := client.Channel.Create().
				SetType(channel.TypeOpenai).
				SetName("Test OpenAI").
				SetBaseURL("https://api.openai.com/v1").
				SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
				SetSupportedModels([]string{"gpt-4"}).
				SetDefaultTestModel("gpt-4").
				SetSettings(tt.channelSettings).
				Save(ctx)
			require.NoError(t, err)

			channelService, requestService, systemService, usageLogService := setupTestServices(t, client)
			if tt.disableGlobal {
				require.NoError(t, systemService.SetPassThrough(ctx, false))
			}

			rawIn := openai.NewInboundTransformer()
			spyIn := &spyPassThroughInbound{Inbound: rawIn, pt: rawIn}

			rawOut, err := openai.NewOutboundTransformer(ch.BaseURL, ch.Credentials.APIKey)
			require.NoError(t, err)
			spyOut := &spyPassThroughOutbound{Outbound: rawOut, pt: rawOut.(transformer.PassThroughOutbound)}

			selector := &staticChannelSelector{
				candidates: []*ChannelModelsCandidate{{
					Channel:   &biz.Channel{Channel: ch, Outbound: spyOut},
					APIFormat: string(rawOut.APIFormat()),
					Models:    []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}},
				}},
			}

			executor := &mockExecutor{
				response: &httpclient.Response{
					StatusCode: http.StatusOK,
					Body:       buildMockOpenAIResponse("chatcmpl-mat", "gpt-4", "ok", 1, 2),
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
				},
			}

			orch := &ChatCompletionOrchestrator{
				channelSelector:       selector,
				Inbound:               spyIn,
				RequestService:        requestService,
				ChannelService:        channelService,
				PromptProvider:        &stubPromptProvider{},
				SystemService:         systemService,
				UsageLogService:       usageLogService,
				PipelineFactory:       pipeline.NewFactory(executor),
				ModelMapper:           NewModelMapper(),
				channelLimiterManager: NewChannelLimiterManager(),
			}

			result, err := orch.Process(ctx, buildTestRequest("gpt-4", "hello", false))
			require.NoError(t, err)
			require.NotNil(t, result.ChatCompletion)

			assert.Equal(t, int32(1), spyIn.transformCalls.Load())
			assert.Equal(t, int32(0), spyOut.directCalls.Load())
			assert.Equal(t, int32(1), spyOut.transformCalls.Load())
		})
	}
}
