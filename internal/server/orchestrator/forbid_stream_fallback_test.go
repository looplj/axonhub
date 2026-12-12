// 职责: 端到端验证 forbid 渠道在收到流式请求时自动降级为非流式上游调用并封装 SSE 返回及完整持久化。
// 关联文件:
//
//	internal/server/orchestrator/candidates_stream_policy.go
//	internal/server/orchestrator/outbound.go
//	internal/server/orchestrator/inbound.go
//	internal/server/orchestrator/pass_through.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package orchestrator

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

func TestOrchestrator_ForbidStreamChannel_GeminiStreamFallbackToNonStream(t *testing.T) {
	ctx, client := setupTest(t)
	project := createTestProject(t, ctx, client)
	ctx = contexts.WithProjectID(ctx, project.ID)

	var seenPath string
	var seenQuery string
	var seenRawBody []byte
	var seenReadErr error
	var upstreamCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		seenPath = r.URL.Path
		seenQuery = r.URL.RawQuery
		seenRawBody, seenReadErr = io.ReadAll(r.Body)

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"candidates": [{
				"content": {
					"role": "model",
					"parts": [{
						"text": "Hi from Gemini non-stream!",
						"thoughtSignature": "SIG_END_TO_END_999"
					}]
				},
				"finishReason": "STOP"
			}],
			"usageMetadata": {
				"promptTokenCount": 10,
				"candidatesTokenCount": 7,
				"totalTokenCount": 17,
				"thoughtsTokenCount": 4
			},
			"modelVersion": "gemini-4-neon",
			"responseId": "gem_resp_1"
		}`))
	}))
	t.Cleanup(server.Close)

	ch, err := client.Channel.Create().
		SetType(channel.TypeGemini).
		SetName("AnyRouter Gemini Forbid").
		SetBaseURL(server.URL + "/v1beta").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"gemini-4-neon"}).
		SetDefaultTestModel("gemini-4-neon").
		SetStatus(channel.StatusEnabled).
		SetPolicies(objects.ChannelPolicies{Stream: objects.CapabilityPolicyForbid}).
		SetSettings(&objects.ChannelSettings{PassThroughBody: lo.ToPtr(true)}).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.Model.Create().
		SetDeveloper("google").
		SetModelID("gemini-4-neon").
		SetName("Gemini 4 Neon").
		SetType(model.TypeChat).
		SetIcon("google").
		SetGroup("gemini").
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{
			Associations: []*objects.ModelAssociation{
				{
					Type:     "channel_model",
					Priority: 0,
					ChannelModel: &objects.ChannelModelAssociation{
						ChannelID: ch.ID,
						ModelID:   "gemini-4-neon",
					},
				},
			},
		}).
		SetStatus(model.StatusEnabled).
		Save(ctx)
	require.NoError(t, err)

	_, requestService, systemService, usageLogService := setupTestServices(t, client)
	channelService := newTestChannelServiceForChannels(client)
	require.NoError(t, systemService.SetModelSettings(ctx, biz.SystemModelSettings{FallbackToChannelsOnModelNotFound: true}))
	modelService := newTestModelService(client)
	protection := biz.NewPromptProtectionRuleService(biz.PromptProtectionRuleServiceParams{Ent: client})
	t.Cleanup(protection.Stop)
	processor := NewChatCompletionOrchestrator(
		channelService,
		NewDefaultSelector(channelService, modelService, systemService),
		requestService,
		httpclient.NewHttpClient(),
		gemini.NewInboundTransformer(),
		systemService,
		usageLogService,
		nil,
		nil,
		protection,
		nil,
		NewChannelLimiterManager(),
		nil,
		PluginIntegration{},
	)
	processor.PromptProvider = &stubPromptProvider{}

	result, err := processor.Process(ctx, &httpclient.Request{
		Path:    "/v1beta/models/gemini-4-neon:streamGenerateContent",
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"customClientField":"keep-me"}`),
	})
	require.NoError(t, err)
	require.NotNil(t, result.ChatCompletionStream)
	require.Equal(t, int32(1), upstreamCalls.Load())
	require.NoError(t, seenReadErr)
	var seenBody map[string]any
	require.NoError(t, json.Unmarshal(seenRawBody, &seenBody))
	require.Equal(t, "/v1beta/models/gemini-4-neon:generateContent", seenPath)
	require.Empty(t, seenQuery, "alt=sse must not be sent to non-stream generateContent")
	require.Equal(t, "keep-me", seenBody["customClientField"], "Gemini pass-through body should stay intact across stream downgrade")

	var chunks [][]byte
	for result.ChatCompletionStream.Next() {
		ev := result.ChatCompletionStream.Current()
		if ev != nil {
			chunks = append(chunks, ev.Data)
		}
	}
	require.NoError(t, result.ChatCompletionStream.Err())
	ack, ok := result.ChatCompletionStream.(streams.DeliveryAcknowledger)
	require.True(t, ok, "fake stream must preserve DeliveryAcknowledger for HTTP delivery confirmation")
	ack.AcknowledgeDelivery()
	require.NoError(t, result.ChatCompletionStream.Close())

	require.Len(t, chunks, 1)
	require.Contains(t, string(chunks[0]), `"thoughtSignature":"SIG_END_TO_END_999"`)
	require.Contains(t, string(chunks[0]), `"thoughtsTokenCount":4`)

	reqs, err := client.Request.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, reqs, 1)
	require.Equal(t, request.StatusCompleted, reqs[0].Status)

	execs, err := client.RequestExecution.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, execs, 1)
	require.Equal(t, requestexecution.StatusCompleted, execs[0].Status)

	usageLogs, err := client.UsageLog.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, usageLogs, 1)
	require.Equal(t, int64(17), usageLogs[0].TotalTokens)
}

func TestOrchestrator_ForbidStreamChannel_OpenAIStreamClearsStreamOptions(t *testing.T) {
	ctx, client := setupTest(t)
	project := createTestProject(t, ctx, client)
	ctx = contexts.WithProjectID(ctx, project.ID)

	var seenRawBody []byte
	var seenReadErr error
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenRawBody, seenReadErr = io.ReadAll(r.Body)

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "chatcmpl-forbid-1",
			"object": "chat.completion",
			"created": 1700000000,
			"model": "gpt-4o",
			"choices": [{
				"index": 0,
				"message": {"role": "assistant", "content": "Hello from non-stream OpenAI!"},
				"finish_reason": "stop"
			}],
			"usage": {"prompt_tokens": 8, "completion_tokens": 6, "total_tokens": 14}
		}`))
	}))
	t.Cleanup(server.Close)

	ch, err := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("OpenAI Forbid").
		SetBaseURL(server.URL + "/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"gpt-4o"}).
		SetDefaultTestModel("gpt-4o").
		SetStatus(channel.StatusEnabled).
		SetPolicies(objects.ChannelPolicies{Stream: objects.CapabilityPolicyForbid}).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.Model.Create().
		SetDeveloper("openai").
		SetModelID("gpt-4o").
		SetName("GPT-4o").
		SetType(model.TypeChat).
		SetIcon("openai").
		SetGroup("gpt").
		SetModelCard(&objects.ModelCard{}).
		SetSettings(&objects.ModelSettings{
			Associations: []*objects.ModelAssociation{
				{
					Type:     "channel_model",
					Priority: 0,
					ChannelModel: &objects.ChannelModelAssociation{
						ChannelID: ch.ID,
						ModelID:   "gpt-4o",
					},
				},
			},
		}).
		SetStatus(model.StatusEnabled).
		Save(ctx)
	require.NoError(t, err)

	_, requestService, systemService, usageLogService := setupTestServices(t, client)
	channelService := newTestChannelServiceForChannels(client)
	require.NoError(t, systemService.SetModelSettings(ctx, biz.SystemModelSettings{FallbackToChannelsOnModelNotFound: true}))
	modelService := newTestModelService(client)
	protection := biz.NewPromptProtectionRuleService(biz.PromptProtectionRuleServiceParams{Ent: client})
	t.Cleanup(protection.Stop)
	processor := NewChatCompletionOrchestrator(
		channelService,
		NewDefaultSelector(channelService, modelService, systemService),
		requestService,
		httpclient.NewHttpClient(),
		openai.NewInboundTransformer(),
		systemService,
		usageLogService,
		nil,
		nil,
		protection,
		nil,
		NewChannelLimiterManager(),
		nil,
		PluginIntegration{},
	)
	processor.PromptProvider = &stubPromptProvider{}

	result, err := processor.Process(ctx, &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
	})
	require.NoError(t, err)
	require.NotNil(t, result.ChatCompletionStream)
	require.NoError(t, seenReadErr)
	var seenBody map[string]any
	require.NoError(t, json.Unmarshal(seenRawBody, &seenBody))
	require.Equal(t, false, seenBody["stream"])
	require.Nil(t, seenBody["stream_options"], "stream_options from EnsureUsage must be stripped on non-stream downgrade")

	var events []*httpclient.StreamEvent
	for result.ChatCompletionStream.Next() {
		ev := result.ChatCompletionStream.Current()
		if ev != nil {
			events = append(events, ev)
		}
	}
	require.NoError(t, result.ChatCompletionStream.Err())
	ack, ok := result.ChatCompletionStream.(streams.DeliveryAcknowledger)
	require.True(t, ok, "fake stream must preserve DeliveryAcknowledger for HTTP delivery confirmation")
	ack.AcknowledgeDelivery()
	require.NoError(t, result.ChatCompletionStream.Close())
	require.NotEmpty(t, events)
	require.Equal(t, "[DONE]", string(events[len(events)-1].Data))

	reqs, err := client.Request.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, reqs, 1)
	require.Equal(t, request.StatusCompleted, reqs[0].Status)

	usageLogs, err := client.UsageLog.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, usageLogs, 1)
	require.Equal(t, int64(14), usageLogs[0].TotalTokens)
}
