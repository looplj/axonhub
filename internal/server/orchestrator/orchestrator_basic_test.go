package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/pipeline/stream"
	"github.com/looplj/axonhub/llm/streams"
	anthropictransformer "github.com/looplj/axonhub/llm/transformer/anthropic"
	geminitransformer "github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

func TestChatCompletionOrchestrator_Process_GeminiVersionlessChannel(t *testing.T) {
	const response = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":1,"totalTokenCount":5}}`
	upstreamRequests := make(chan *http.Request, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamRequests <- r.Clone(r.Context())
		if r.URL.Query().Get("alt") == "sse" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: "+response+"\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(upstream.Close)

	ctx, client := setupTest(t)
	project := createTestProject(t, ctx, client)
	ctx = contexts.WithProjectID(ctx, project.ID)

	channelRow := client.Channel.Create().
		SetName("Versionless Gemini").
		SetType(channel.TypeGemini).
		SetStatus(channel.StatusEnabled).
		SetBaseURL(upstream.URL + "/api/google#").
		SetCredentials(objects.ChannelCredentials{APIKey: "synthetic-key"}).
		SetSettings(&objects.ChannelSettings{HeaderOverrideOperations: []objects.OverrideOperation{
			{Op: objects.OverrideOpSet, Path: "Authorization", Value: "Bearer synthetic-key"},
			{Op: objects.OverrideOpDelete, Path: "X-Goog-Api-Key"},
		}}).
		SetSupportedModels([]string{"ep-neon", "ep-carbon"}).
		SetDefaultTestModel("ep-neon").
		SaveX(ctx)

	models := []struct{ alias, endpoint string }{
		{alias: "gemini-neon", endpoint: "ep-neon"},
		{alias: "gemini-carbon", endpoint: "ep-carbon"},
	}
	for _, entry := range models {
		client.Model.Create().
			SetModelID(entry.alias).
			SetName(entry.alias).
			SetDeveloper("google").
			SetGroup("gemini").
			SetIcon("gemini").
			SetModelCard(&objects.ModelCard{}).
			SetType(model.TypeChat).
			SetStatus(model.StatusEnabled).
			SetSettings(&objects.ModelSettings{Associations: []*objects.ModelAssociation{{
				Type: "channel_model",
				ChannelModel: &objects.ChannelModelAssociation{
					ChannelID: channelRow.ID, ModelID: entry.endpoint,
				},
			}}}).SaveX(ctx)
	}

	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)
	builtChannel, err := channelService.GetChannel(ctx, channelRow.ID)
	require.NoError(t, err)
	channelService.SetEnabledChannelsForTest([]*biz.Channel{builtChannel})
	processor := &ChatCompletionOrchestrator{
		channelSelector:       NewDefaultSelector(channelService, newTestModelService(client), systemService),
		Inbound:               geminitransformer.NewInboundTransformer(),
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(httpclient.NewHttpClient()),
		ModelMapper:           NewModelMapper(),
		channelLimiterManager: NewChannelLimiterManager(),
	}

	for _, entry := range models {
		for _, method := range []string{"generateContent", "streamGenerateContent"} {
			t.Run(entry.alias+"/"+method, func(t *testing.T) {
				isStream := method == "streamGenerateContent"
				result, err := processor.Process(ctx, &httpclient.Request{
					Method:  http.MethodPost,
					Path:    "/gemini/v1beta/models/" + entry.alias + ":" + method,
					Headers: http.Header{"Content-Type": []string{"application/json"}},
					Body:    []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
				})
				require.NoError(t, err)
				require.Equal(t, channelRow.ID, result.Route.ChannelID)
				if isStream {
					require.NotNil(t, result.ChatCompletionStream)
					defer result.ChatCompletionStream.Close()
					require.True(t, result.ChatCompletionStream.Next())
					require.Contains(t, string(result.ChatCompletionStream.Current().Data), "hello")
					for result.ChatCompletionStream.Next() {
					}
					require.NoError(t, result.ChatCompletionStream.Err())
					if acknowledger, ok := result.ChatCompletionStream.(streams.DeliveryAcknowledger); ok {
						acknowledger.AcknowledgeDelivery()
					}
				} else {
					require.NotNil(t, result.ChatCompletion)
					require.Contains(t, string(result.ChatCompletion.Body), "hello")
				}

				expectedURI := "/api/google/models/" + entry.endpoint + ":" + method
				if isStream {
					expectedURI += "?alt=sse"
				}
				upstreamRequest := <-upstreamRequests
				require.Equal(t, expectedURI, upstreamRequest.URL.RequestURI())
				require.Equal(t, "Bearer synthetic-key", upstreamRequest.Header.Get("Authorization"))
				require.Empty(t, upstreamRequest.Header.Get("X-Goog-Api-Key"))
			})
		}
	}
}

func TestChatCompletionOrchestrator_Process_NonStreaming_PreservesGeminiGroundingAnnotations(t *testing.T) {
	ctx := context.Background()
	ctx = authz.WithTestBypass(ctx)

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx = ent.NewContext(ctx, client)

	project := createTestProject(t, ctx, client)
	channelRow, err := client.Channel.Create().
		SetType(channel.TypeGemini).
		SetName("Test Gemini Channel").
		SetBaseURL("https://generativelanguage.googleapis.com").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-api-key"}).
		SetSupportedModels([]string{"gpt-4"}).
		SetDefaultTestModel("gpt-4").
		Save(ctx)
	require.NoError(t, err)

	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)

	geminiResp := geminitransformer.GenerateContentResponse{
		ResponseID:   "resp_gemini_orchestrator_grounding",
		ModelVersion: "gemini-2.5-flash",
		Candidates: []*geminitransformer.Candidate{{
			Index: 0,
			Content: &geminitransformer.Content{
				Role:  "model",
				Parts: []*geminitransformer.Part{{Text: "Grounded answer"}},
			},
			FinishReason: "STOP",
			GroundingMetadata: &geminitransformer.GroundingMetadata{
				WebSearchQueries: []string{"grounded query"},
				GroundingChunks: []*geminitransformer.GroundingChunk{{
					Web: &geminitransformer.GroundingChunkWeb{
						URI:   "https://example.com/gemini",
						Title: "Gemini Source",
					},
				}},
				GroundingSupports: []*geminitransformer.GroundingSupport{{
					Segment: &geminitransformer.Segment{
						StartIndex: 0,
						EndIndex:   8,
						Text:       "Grounded",
					},
					GroundingChunkIndices: []int32{0},
				}},
			},
		}},
		UsageMetadata: &geminitransformer.UsageMetadata{
			PromptTokenCount:     10,
			CandidatesTokenCount: 5,
			TotalTokenCount:      15,
		},
	}
	geminiRespBody, err := json.Marshal(geminiResp)
	require.NoError(t, err)

	executor := &mockExecutor{
		response: &httpclient.Response{
			StatusCode: 200,
			Body:       geminiRespBody,
			Headers:    http.Header{"Content-Type": []string{"application/json"}},
		},
	}

	outbound, err := geminitransformer.NewOutboundTransformer(channelRow.BaseURL, channelRow.Credentials.APIKey)
	require.NoError(t, err)

	bizChannel := &biz.Channel{Channel: channelRow, Outbound: outbound}
	channelSelector := &staticChannelSelector{candidates: channelsToTestCandidates([]*biz.Channel{bizChannel}, "gpt-4")}

	orchestrator := &ChatCompletionOrchestrator{
		channelSelector:       channelSelector,
		Inbound:               openai.NewInboundTransformer(),
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(executor),
		ModelMapper:           NewModelMapper(),
		channelLimiterManager: NewChannelLimiterManager(),
		Middlewares: []pipeline.Middleware{
			stream.EnsureUsage(),
		},
	}

	httpRequest := buildTestRequest("gpt-4", "Summarize with citations", false)
	ctx = contexts.WithProjectID(ctx, project.ID)

	result, err := orchestrator.Process(ctx, httpRequest)
	require.NoError(t, err)
	require.NotNil(t, result.ChatCompletion)
	require.Nil(t, result.ChatCompletionStream)

	var clientResp openai.Response
	err = json.Unmarshal(result.ChatCompletion.Body, &clientResp)
	require.NoError(t, err)
	require.Len(t, clientResp.Choices, 1)
	require.NotNil(t, clientResp.Choices[0].Message)
	require.Equal(t, "assistant", clientResp.Choices[0].Message.Role)
	require.Equal(t, "Grounded answer", lo.FromPtr(clientResp.Choices[0].Message.Content.Content))
	require.Len(t, clientResp.Choices[0].Message.Annotations, 1)
	require.Equal(t, "url_citation", clientResp.Choices[0].Message.Annotations[0].Type)
	require.NotNil(t, clientResp.Choices[0].Message.Annotations[0].URLCitation)
	require.Equal(t, "https://example.com/gemini", clientResp.Choices[0].Message.Annotations[0].URLCitation.URL)
	require.Equal(t, "Gemini Source", clientResp.Choices[0].Message.Annotations[0].URLCitation.Title)
	require.NotNil(t, clientResp.Choices[0].Message.Annotations[0].StartIndex)
	require.EqualValues(t, 0, *clientResp.Choices[0].Message.Annotations[0].StartIndex)
	require.NotNil(t, clientResp.Choices[0].Message.Annotations[0].EndIndex)
	require.EqualValues(t, 8, *clientResp.Choices[0].Message.Annotations[0].EndIndex)

	requests, err := client.Request.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, requests, 1)

	var persistedResp openai.Response
	err = json.Unmarshal(requests[0].ResponseBody, &persistedResp)
	require.NoError(t, err)
	require.Len(t, persistedResp.Choices, 1)
	require.NotNil(t, persistedResp.Choices[0].Message)
	require.Len(t, persistedResp.Choices[0].Message.Annotations, 1)
	require.Equal(t, "https://example.com/gemini", persistedResp.Choices[0].Message.Annotations[0].URLCitation.URL)
	require.Equal(t, "Gemini Source", persistedResp.Choices[0].Message.Annotations[0].URLCitation.Title)
	require.NotNil(t, persistedResp.Choices[0].Message.Annotations[0].StartIndex)
	require.EqualValues(t, 0, *persistedResp.Choices[0].Message.Annotations[0].StartIndex)
	require.NotNil(t, persistedResp.Choices[0].Message.Annotations[0].EndIndex)
	require.EqualValues(t, 8, *persistedResp.Choices[0].Message.Annotations[0].EndIndex)
}

func TestChatCompletionOrchestrator_Process_NonStreaming_PreservesAnthropicCitations(t *testing.T) {
	ctx := context.Background()
	ctx = authz.WithTestBypass(ctx)

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx = ent.NewContext(ctx, client)

	project := createTestProject(t, ctx, client)
	channelRow, err := client.Channel.Create().
		SetType(channel.TypeAnthropic).
		SetName("Test Anthropic Channel").
		SetBaseURL("https://api.anthropic.com").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-api-key"}).
		SetSupportedModels([]string{"gpt-4"}).
		SetDefaultTestModel("gpt-4").
		Save(ctx)
	require.NoError(t, err)

	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)

	anthropicResp := anthropictransformer.Message{
		ID:   "msg_citation_orchestrator",
		Type: "message",
		Role: "assistant",
		Content: []anthropictransformer.MessageContentBlock{{
			Type: "text",
			Text: lo.ToPtr("Answer with source"),
			Citations: []anthropictransformer.TextCitation{{
				Type:           "url_citation",
				URL:            "https://example.com/anthropic",
				Title:          "Anthropic Source",
				EncryptedIndex: lo.ToPtr("secret-index"),
				CitedText:      lo.ToPtr("quoted text"),
			}},
		}},
		Model:      "claude-3-7-sonnet-latest",
		StopReason: lo.ToPtr("end_turn"),
		Usage: &anthropictransformer.Usage{
			InputTokens:  15,
			OutputTokens: 25,
		},
	}
	anthropicRespBody, err := json.Marshal(anthropicResp)
	require.NoError(t, err)

	executor := &mockExecutor{
		response: &httpclient.Response{
			StatusCode: 200,
			Body:       anthropicRespBody,
			Headers:    http.Header{"Content-Type": []string{"application/json"}},
		},
	}

	outbound, err := anthropictransformer.NewOutboundTransformer(channelRow.BaseURL, channelRow.Credentials.APIKey)
	require.NoError(t, err)

	bizChannel := &biz.Channel{Channel: channelRow, Outbound: outbound}
	channelSelector := &staticChannelSelector{candidates: channelsToTestCandidates([]*biz.Channel{bizChannel}, "gpt-4")}

	orchestrator := &ChatCompletionOrchestrator{
		channelSelector:       channelSelector,
		Inbound:               openai.NewInboundTransformer(),
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(executor),
		ModelMapper:           NewModelMapper(),
		channelLimiterManager: NewChannelLimiterManager(),
		Middlewares: []pipeline.Middleware{
			stream.EnsureUsage(),
		},
	}

	httpRequest := buildTestRequest("gpt-4", "Summarize with citations", false)
	ctx = contexts.WithProjectID(ctx, project.ID)

	result, err := orchestrator.Process(ctx, httpRequest)
	require.NoError(t, err)
	require.NotNil(t, result.ChatCompletion)
	require.Nil(t, result.ChatCompletionStream)

	var clientResp openai.Response
	err = json.Unmarshal(result.ChatCompletion.Body, &clientResp)
	require.NoError(t, err)
	require.Len(t, clientResp.Choices, 1)
	require.NotNil(t, clientResp.Choices[0].Message)
	require.Equal(t, "assistant", clientResp.Choices[0].Message.Role)
	require.Equal(t, "Answer with source", lo.FromPtr(clientResp.Choices[0].Message.Content.Content))
	require.Len(t, clientResp.Choices[0].Message.Annotations, 1)
	require.Equal(t, "url_citation", clientResp.Choices[0].Message.Annotations[0].Type)
	require.NotNil(t, clientResp.Choices[0].Message.Annotations[0].URLCitation)
	require.Equal(t, "https://example.com/anthropic", clientResp.Choices[0].Message.Annotations[0].URLCitation.URL)
	require.Equal(t, "Anthropic Source", clientResp.Choices[0].Message.Annotations[0].URLCitation.Title)

	requests, err := client.Request.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, requests, 1)

	var persistedResp openai.Response
	err = json.Unmarshal(requests[0].ResponseBody, &persistedResp)
	require.NoError(t, err)
	require.Len(t, persistedResp.Choices, 1)
	require.NotNil(t, persistedResp.Choices[0].Message)
	require.Len(t, persistedResp.Choices[0].Message.Annotations, 1)
	require.Equal(t, "https://example.com/anthropic", persistedResp.Choices[0].Message.Annotations[0].URLCitation.URL)
	require.Equal(t, "Anthropic Source", persistedResp.Choices[0].Message.Annotations[0].URLCitation.Title)
}

// TestChatCompletionOrchestrator_Process_NonStreaming tests the complete non-streaming flow.
func TestChatCompletionOrchestrator_Process_NonStreaming(t *testing.T) {
	ctx := context.Background()
	ctx = authz.WithTestBypass(ctx)

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx = ent.NewContext(ctx, client)

	// Setup
	project := createTestProject(t, ctx, client)
	ch := createTestChannel(t, ctx, client)
	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)

	// Create mock executor with response
	mockResp := buildMockOpenAIResponse("chatcmpl-123", "gpt-4", "Hello! How can I help you?", 10, 20)
	executor := &mockExecutor{
		response: &httpclient.Response{
			StatusCode: 200,
			Body:       mockResp,
			Headers: http.Header{
				"Content-Type":  {"application/json"},
				"Authorization": {"Bearer secret"},
			},
		},
	}

	// Create outbound transformer
	outbound, err := openai.NewOutboundTransformer(ch.BaseURL, ch.Credentials.APIKey)
	require.NoError(t, err)

	// Create channel selector that returns our test channel
	bizChannel := &biz.Channel{
		Channel:  ch,
		Outbound: outbound,
	}

	channelSelector := &staticChannelSelector{candidates: channelsToTestCandidates([]*biz.Channel{bizChannel}, "gpt-4")}

	orchestrator := &ChatCompletionOrchestrator{
		channelSelector:       channelSelector,
		Inbound:               openai.NewInboundTransformer(),
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(executor),
		ModelMapper:           NewModelMapper(),
		channelLimiterManager: NewChannelLimiterManager(),
		Middlewares: []pipeline.Middleware{
			stream.EnsureUsage(),
		},
	}

	// Build request
	httpRequest := buildTestRequest("gpt-4", "Hello!", false)

	// Set project ID in context
	ctx = contexts.WithProjectID(ctx, project.ID)

	// Execute
	result, err := orchestrator.Process(ctx, httpRequest)

	// Assert - no error
	require.NoError(t, err)
	assert.NotNil(t, result.ChatCompletion)
	assert.Nil(t, result.ChatCompletionStream)

	// Verify executor was called
	assert.True(t, executor.requestCalled)

	// Verify request was created in database
	requests, err := client.Request.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, requests, 1)

	dbRequest := requests[0]
	assert.Equal(t, "gpt-4", dbRequest.ModelID)
	assert.Equal(t, project.ID, dbRequest.ProjectID)
	assert.Equal(t, ch.ID, dbRequest.ChannelID)
	assert.Equal(t, request.StatusCompleted, dbRequest.Status)
	assert.Equal(t, "chatcmpl-123", dbRequest.ExternalID)
	assert.JSONEq(t, `{"Content-Type":["application/json"],"Authorization":["******"]}`, string(dbRequest.ResponseHeaders))

	// Verify request execution was created
	executions, err := client.RequestExecution.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, executions, 1)

	dbExec := executions[0]
	assert.Equal(t, ch.ID, dbExec.ChannelID)
	assert.Equal(t, dbRequest.ID, dbExec.RequestID)
	assert.Equal(t, "chatcmpl-123", dbExec.ExternalID)

	// Verify usage log was created
	usageLogs, err := client.UsageLog.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, usageLogs, 1)

	dbUsageLog := usageLogs[0]
	assert.Equal(t, dbRequest.ID, dbUsageLog.RequestID)
	assert.Equal(t, int64(10), dbUsageLog.PromptTokens)
	assert.Equal(t, int64(20), dbUsageLog.CompletionTokens)
	assert.Equal(t, int64(30), dbUsageLog.TotalTokens)
}

func TestChatCompletionOrchestrator_Process_NonStreamingRequireStreamCandidate(t *testing.T) {
	ctx := context.Background()
	ctx = authz.WithTestBypass(ctx)

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx = ent.NewContext(ctx, client)

	project := createTestProject(t, ctx, client)
	ch, err := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("Require Stream Channel").
		SetBaseURL("https://api.openai.com/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-api-key"}).
		SetSupportedModels([]string{"gpt-4"}).
		SetDefaultTestModel("gpt-4").
		SetPolicies(objects.ChannelPolicies{Stream: objects.CapabilityPolicyRequire}).
		Save(ctx)
	require.NoError(t, err)

	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)

	streamEvents := []*httpclient.StreamEvent{
		{
			Data: []byte(`{"id":"chatcmpl-require-stream","object":"chat.completion.chunk","created":1677652288,"model":"gpt-4","choices":[{"index":0,"delta":{"role":"assistant","content":"Need provider stream"}}]}`),
		},
		{
			Data: []byte(`{"id":"chatcmpl-require-stream","object":"chat.completion.chunk","created":1677652288,"model":"gpt-4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":13,"total_tokens":24}}`),
		},
	}

	executor := &mockExecutor{
		streamEvents: streamEvents,
	}

	outbound, err := openai.NewOutboundTransformer(ch.BaseURL, ch.Credentials.APIKey)
	require.NoError(t, err)

	bizChannel := &biz.Channel{
		Channel:  ch,
		Outbound: outbound,
	}

	channelSelector := &staticChannelSelector{candidates: channelsToTestCandidates([]*biz.Channel{bizChannel}, "gpt-4")}

	orchestrator := &ChatCompletionOrchestrator{
		channelSelector:       channelSelector,
		Inbound:               openai.NewInboundTransformer(),
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(executor),
		ModelMapper:           NewModelMapper(),
		channelLimiterManager: NewChannelLimiterManager(),
		Middlewares: []pipeline.Middleware{
			stream.EnsureUsage(),
		},
	}

	httpRequest := buildTestRequest("gpt-4", "Hello!", false)
	ctx = contexts.WithProjectID(ctx, project.ID)

	result, err := orchestrator.Process(ctx, httpRequest)
	require.NoError(t, err)
	require.NotNil(t, result.ChatCompletion)
	assert.Nil(t, result.ChatCompletionStream)
	assert.True(t, executor.requestCalled)
	require.NotNil(t, executor.lastRequest)

	var reqBody map[string]any
	err = json.Unmarshal(executor.lastRequest.Body, &reqBody)
	require.NoError(t, err)
	assert.Equal(t, true, reqBody["stream"])
	streamOptions, ok := reqBody["stream_options"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, streamOptions["include_usage"])
}

func TestChatCompletionOrchestrator_Process_NonStreamingRequireStreamCandidate_DisablesPassThroughBody(t *testing.T) {
	ctx := context.Background()
	ctx = authz.WithTestBypass(ctx)

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx = ent.NewContext(ctx, client)

	project := createTestProject(t, ctx, client)
	ch, err := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("Require Stream PassThrough Channel").
		SetBaseURL("https://api.openai.com/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-api-key"}).
		SetSupportedModels([]string{"gpt-4"}).
		SetDefaultTestModel("gpt-4").
		SetPolicies(objects.ChannelPolicies{Stream: objects.CapabilityPolicyRequire}).
		SetSettings(&objects.ChannelSettings{PassThroughBody: lo.ToPtr(true)}).
		Save(ctx)
	require.NoError(t, err)

	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)

	streamEvents := []*httpclient.StreamEvent{
		{
			Data: []byte(`{"id":"chatcmpl-pass-through-upgrade","object":"chat.completion.chunk","created":1677652288,"model":"gpt-4","choices":[{"index":0,"delta":{"role":"assistant","content":"Upgraded"}}]}`),
		},
		{
			Data: []byte(`{"id":"chatcmpl-pass-through-upgrade","object":"chat.completion.chunk","created":1677652288,"model":"gpt-4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":9,"total_tokens":16}}`),
		},
	}

	executor := &mockExecutor{streamEvents: streamEvents}

	outbound, err := openai.NewOutboundTransformer(ch.BaseURL, ch.Credentials.APIKey)
	require.NoError(t, err)

	bizChannel := &biz.Channel{Channel: ch, Outbound: outbound}
	channelSelector := &staticChannelSelector{candidates: channelsToTestCandidates([]*biz.Channel{bizChannel}, "gpt-4")}

	orchestrator := &ChatCompletionOrchestrator{
		channelSelector:       channelSelector,
		Inbound:               openai.NewInboundTransformer(),
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(executor),
		ModelMapper:           NewModelMapper(),
		channelLimiterManager: NewChannelLimiterManager(),
		Middlewares: []pipeline.Middleware{
			stream.EnsureUsage(),
		},
	}

	httpRequest := buildTestRequest("gpt-4", "Hello!", false)
	ctx = contexts.WithProjectID(ctx, project.ID)

	result, err := orchestrator.Process(ctx, httpRequest)
	require.NoError(t, err)
	require.NotNil(t, result.ChatCompletion)
	require.NotNil(t, executor.lastRequest)

	var reqBody map[string]any
	err = json.Unmarshal(executor.lastRequest.Body, &reqBody)
	require.NoError(t, err)
	assert.Equal(t, true, reqBody["stream"])
	assert.Equal(t, "gpt-4", reqBody["model"])
	assert.NotContains(t, string(executor.lastRequest.Body), `"stream":false`)
}

// TestChatCompletionOrchestrator_Process_WithModelMapping tests model mapping from API key.
func TestChatCompletionOrchestrator_Process_WithModelMapping(t *testing.T) {
	ctx := context.Background()
	ctx = authz.WithTestBypass(ctx)

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx = ent.NewContext(ctx, client)

	// Setup
	project := createTestProject(t, ctx, client)
	ch := createTestChannel(t, ctx, client)
	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)

	// Create a user for the API key
	user, err := client.User.Create().
		SetEmail("testuser@example.com").
		SetPassword("password").
		Save(ctx)
	require.NoError(t, err)

	// Create API key with model mapping
	apiKey, err := client.APIKey.Create().
		SetName("Test API Key").
		SetKey("sk-test-key").
		SetProjectID(project.ID).
		SetUserID(user.ID).
		SetProfiles(&objects.APIKeyProfiles{
			ActiveProfile: "default",
			Profiles: []objects.APIKeyProfile{
				{
					Name: "default",
					ModelMappings: []objects.ModelMapping{
						{From: "my-custom-model", To: "gpt-4"},
					},
				},
			},
		}).
		Save(ctx)
	require.NoError(t, err)

	// Create mock executor
	mockResp := buildMockOpenAIResponse("chatcmpl-456", "gpt-4", "Mapped response", 15, 25)
	executor := &mockExecutor{
		response: &httpclient.Response{
			StatusCode: 200,
			Body:       mockResp,
			Headers:    http.Header{"Content-Type": []string{"application/json"}},
		},
	}

	// Create outbound transformer
	outbound, err := openai.NewOutboundTransformer(ch.BaseURL, ch.Credentials.APIKey)
	require.NoError(t, err)

	bizChannel := &biz.Channel{
		Channel:  ch,
		Outbound: outbound,
	}

	channelSelector := &staticChannelSelector{candidates: channelsToTestCandidates([]*biz.Channel{bizChannel}, "gpt-4")}

	orchestrator := &ChatCompletionOrchestrator{
		channelSelector:       channelSelector,
		Inbound:               openai.NewInboundTransformer(),
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(executor),
		ModelMapper:           NewModelMapper(),
		modelCircuitBreaker:   biz.NewModelCircuitBreaker(),
		channelLimiterManager: NewChannelLimiterManager(),
		Middlewares: []pipeline.Middleware{
			stream.EnsureUsage(),
		},
	}

	// Build request with custom model name
	httpRequest := buildTestRequest("my-custom-model", "Test mapping", false)

	// Set context with API key and project
	ctx = contexts.WithProjectID(ctx, project.ID)
	ctx = contexts.WithAPIKey(ctx, apiKey)

	// Execute
	result, err := orchestrator.Process(ctx, httpRequest)

	// Assert
	require.NoError(t, err)
	assert.NotNil(t, result.ChatCompletion)

	// Verify the request was made with mapped model (gpt-4)
	// The original model in request should be stored, but actual request to provider uses mapped model
	requests, err := client.Request.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, requests, 1)

	// The stored model should be the mapped model (gpt-4) since that's what was actually used
	dbRequest := requests[0]
	assert.Equal(t, "gpt-4", dbRequest.ModelID)
}

// TestChatCompletionOrchestrator_Process_WithOverrideParameters tests channel override parameters.
func TestChatCompletionOrchestrator_Process_WithOverrideParameters(t *testing.T) {
	ctx := context.Background()
	ctx = authz.WithTestBypass(ctx)

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx = ent.NewContext(ctx, client)

	// Setup
	project := createTestProject(t, ctx, client)

	// Create channel with override parameters
	ch, err := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("Test Channel with Overrides").
		SetBaseURL("https://api.openai.com/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-api-key"}).
		SetSupportedModels([]string{"gpt-4"}).
		SetDefaultTestModel("gpt-4").
		SetSettings(&objects.ChannelSettings{
			OverrideParameters: `{"temperature": 0.9, "max_tokens": 2000}`,
		}).
		Save(ctx)
	require.NoError(t, err)

	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)

	// Create mock executor that captures the request
	mockResp := buildMockOpenAIResponse("chatcmpl-789", "gpt-4", "Override test", 10, 15)
	executor := &mockExecutor{
		response: &httpclient.Response{
			StatusCode: 200,
			Body:       mockResp,
			Headers:    http.Header{"Content-Type": []string{"application/json"}},
		},
	}

	// Create outbound transformer
	outbound, err := openai.NewOutboundTransformer(ch.BaseURL, ch.Credentials.APIKey)
	require.NoError(t, err)

	bizChannel := &biz.Channel{
		Channel:  ch,
		Outbound: outbound,
	}

	channelSelector := &staticChannelSelector{candidates: channelsToTestCandidates([]*biz.Channel{bizChannel}, "gpt-4")}

	orchestrator := &ChatCompletionOrchestrator{
		channelSelector:       channelSelector,
		Inbound:               openai.NewInboundTransformer(),
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(executor),
		ModelMapper:           NewModelMapper(),
		channelLimiterManager: NewChannelLimiterManager(),
		Middlewares: []pipeline.Middleware{
			stream.EnsureUsage(),
		},
	}

	// Build request without temperature
	httpRequest := buildTestRequest("gpt-4", "Test override", false)

	// Set project ID in context
	ctx = contexts.WithProjectID(ctx, project.ID)

	// Execute
	result, err := orchestrator.Process(ctx, httpRequest)

	// Assert
	require.NoError(t, err)
	assert.NotNil(t, result.ChatCompletion)

	// Verify the request was modified with override parameters
	assert.True(t, executor.requestCalled)
	assert.NotNil(t, executor.lastRequest)

	// Parse the request body to verify overrides were applied
	var reqBody map[string]any

	err = json.Unmarshal(executor.lastRequest.Body, &reqBody)
	require.NoError(t, err)

	// Check that temperature was overridden
	assert.Equal(t, 0.9, reqBody["temperature"])
	assert.Equal(t, float64(2000), reqBody["max_tokens"])
}

// TestChatCompletionOrchestrator_Process_MultipleRequests tests multiple sequential requests.
func TestChatCompletionOrchestrator_Process_MultipleRequests(t *testing.T) {
	ctx := context.Background()
	ctx = authz.WithTestBypass(ctx)

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx = ent.NewContext(ctx, client)

	// Setup
	project := createTestProject(t, ctx, client)
	ch := createTestChannel(t, ctx, client)
	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)

	requestCount := 0
	executor := &mockExecutor{}

	outbound, err := openai.NewOutboundTransformer(ch.BaseURL, ch.Credentials.APIKey)
	require.NoError(t, err)

	bizChannel := &biz.Channel{
		Channel:  ch,
		Outbound: outbound,
	}

	channelSelector := &staticChannelSelector{candidates: channelsToTestCandidates([]*biz.Channel{bizChannel}, "gpt-4")}

	orchestrator := &ChatCompletionOrchestrator{
		channelSelector:       channelSelector,
		Inbound:               openai.NewInboundTransformer(),
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(executor),
		ModelMapper:           NewModelMapper(),
		channelLimiterManager: NewChannelLimiterManager(),
		Middlewares: []pipeline.Middleware{
			stream.EnsureUsage(),
		},
	}

	ctx = contexts.WithProjectID(ctx, project.ID)

	// Execute multiple requests
	for i := range 3 {
		requestCount++
		respID := lo.RandomString(10, lo.LettersCharset)
		mockResp := buildMockOpenAIResponse(
			respID,
			"gpt-4",
			"Response "+string(rune('A'+i)),
			10+i,
			20+i,
		)
		executor.response = &httpclient.Response{
			StatusCode: 200,
			Body:       mockResp,
			Headers:    http.Header{"Content-Type": []string{"application/json"}},
		}

		httpRequest := buildTestRequest("gpt-4", "Request "+string(rune('A'+i)), false)
		result, err := orchestrator.Process(ctx, httpRequest)

		require.NoError(t, err)
		assert.NotNil(t, result.ChatCompletion)
	}

	// Verify all requests were created
	requests, err := client.Request.Query().All(ctx)
	require.NoError(t, err)
	assert.Len(t, requests, 3)

	// Verify all executions were created
	executions, err := client.RequestExecution.Query().All(ctx)
	require.NoError(t, err)
	assert.Len(t, executions, 3)

	// Verify all usage logs were created
	usageLogs, err := client.UsageLog.Query().All(ctx)
	require.NoError(t, err)
	assert.Len(t, usageLogs, 3)
}

type executorStep struct {
	resp *httpclient.Response
	err  error
}

type sequenceExecutor struct {
	steps    []executorStep
	stepIdx  int
	requests []*httpclient.Request
}

func (e *sequenceExecutor) Do(ctx context.Context, request *httpclient.Request) (*httpclient.Response, error) {
	e.requests = append(e.requests, request)

	if e.stepIdx >= len(e.steps) {
		return nil, errors.New("no more steps available")
	}

	step := e.steps[e.stepIdx]
	e.stepIdx++

	if step.err != nil {
		return nil, step.err
	}

	return step.resp, nil
}

func (e *sequenceExecutor) DoStream(ctx context.Context, request *httpclient.Request) (streams.Stream[*httpclient.StreamEvent], error) {
	return nil, errors.New("streaming not supported by this executor")
}

func TestChatCompletionOrchestrator_Process_SameChannelRetryNextModel(t *testing.T) {
	ctx := context.Background()
	ctx = authz.WithTestBypass(ctx)

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx = ent.NewContext(ctx, client)

	project := createTestProject(t, ctx, client)
	ch := createTestChannel(t, ctx, client)
	channelService, requestService, systemService, usageLogService := setupTestServices(t, client)

	err := systemService.SetRetryPolicy(ctx, &biz.RetryPolicy{
		Enabled:                 true,
		MaxChannelRetries:       1,
		MaxSingleChannelRetries: 1,
		RetryDelayMs:            0,
		LoadBalancerStrategy:    "adaptive",
	})
	require.NoError(t, err)

	mockResp := buildMockOpenAIResponse("chatcmpl-retry-1", "gpt-3.5-turbo", "Recovered", 10, 20)
	executor := &sequenceExecutor{
		steps: []executorStep{
			{
				err: &httpclient.Error{
					StatusCode: 500,
					Body:       []byte(`{"error":{"message":"upstream error","type":"api_error"}}`),
				},
			},
			{
				resp: &httpclient.Response{
					StatusCode: 200,
					Body:       mockResp,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
				},
			},
		},
	}

	outbound, err := openai.NewOutboundTransformer(ch.BaseURL, ch.Credentials.APIKey)
	require.NoError(t, err)

	bizChannel := &biz.Channel{
		Channel:  ch,
		Outbound: outbound,
	}

	channelSelector := &staticChannelSelector{
		candidates: []*ChannelModelsCandidate{
			{
				Channel:  bizChannel,
				Priority: 0,
				Models: []biz.ChannelModelEntry{
					{RequestModel: "gpt-4", ActualModel: "gpt-4"},
					{RequestModel: "gpt-4", ActualModel: "gpt-3.5-turbo"},
				},
			},
		},
	}

	orchestrator := &ChatCompletionOrchestrator{
		channelSelector:       channelSelector,
		Inbound:               openai.NewInboundTransformer(),
		RequestService:        requestService,
		ChannelService:        channelService,
		PromptProvider:        &stubPromptProvider{},
		SystemService:         systemService,
		UsageLogService:       usageLogService,
		PipelineFactory:       pipeline.NewFactory(executor),
		ModelMapper:           NewModelMapper(),
		channelLimiterManager: NewChannelLimiterManager(),
		Middlewares: []pipeline.Middleware{
			stream.EnsureUsage(),
		},
	}

	httpRequest := buildTestRequest("gpt-4", "Hello!", false)
	ctx = contexts.WithProjectID(ctx, project.ID)

	result, err := orchestrator.Process(ctx, httpRequest)
	require.NoError(t, err)
	require.NotNil(t, result.ChatCompletion)
	require.Len(t, executor.requests, 2)

	var firstBody map[string]any

	err = json.Unmarshal(executor.requests[0].Body, &firstBody)
	require.NoError(t, err)
	assert.Equal(t, "gpt-4", firstBody["model"])

	var secondBody map[string]any

	err = json.Unmarshal(executor.requests[1].Body, &secondBody)
	require.NoError(t, err)
	assert.Equal(t, "gpt-3.5-turbo", secondBody["model"])

	requests, err := client.Request.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, requests, 1)

	executions, err := client.RequestExecution.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, executions, 2)
}

func TestChatCompletionOrchestrator_Process_StickyChannelRetryBudget(t *testing.T) {
	for _, tt := range []struct {
		name       string
		retries    int
		failures   int
		fallback   bool
		wantError  bool
		wantModels []string
	}{
		{
			name: "zero retries", failures: 1, wantError: true,
			wantModels: []string{"gpt-4"},
		},
		{
			name: "single channel exhausts retries", retries: 2, failures: 3, wantError: true,
			wantModels: []string{"gpt-4", "gpt-4", "gpt-4"},
		},
		{
			name: "single channel recovers on final retry", retries: 2, failures: 2,
			wantModels: []string{"gpt-4", "gpt-4", "gpt-4"},
		},
		{
			name: "fallback follows sticky retries", retries: 2, failures: 3, fallback: true,
			wantModels: []string{"gpt-4", "gpt-4", "gpt-4", "gpt-3.5-turbo"},
		},
		{
			name: "zero retries switches directly to fallback", failures: 1, fallback: true,
			wantModels: []string{"gpt-4", "gpt-3.5-turbo"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := authz.WithTestBypass(context.Background())
			client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
			defer client.Close()
			ctx = ent.NewContext(ctx, client)
			project := createTestProject(t, ctx, client)
			ctx = contexts.WithProjectID(ctx, project.ID)
			ch := createTestChannel(t, ctx, client)
			channelService, requestService, systemService, usageLogService := setupTestServices(t, client)
			require.NoError(t, systemService.SetRetryPolicy(ctx, &biz.RetryPolicy{
				Enabled:                 true,
				MaxChannelRetries:       1,
				MaxSingleChannelRetries: tt.retries,
				LoadBalancerStrategy:    "adaptive",
				TraceStickyMode:         biz.TraceStickyPreferPreviousChannel,
			}))

			outbound, err := openai.NewOutboundTransformer(ch.BaseURL, ch.Credentials.APIKey)
			require.NoError(t, err)
			selector := &staticChannelSelector{candidates: []*ChannelModelsCandidate{{
				Channel:     &biz.Channel{Channel: ch, Outbound: outbound},
				TraceSticky: true,
				Models:      []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}},
			}}}
			if tt.fallback {
				backup, err := client.Channel.Create().
					SetType(ch.Type).
					SetName("Backup channel").
					SetBaseURL(ch.BaseURL).
					SetCredentials(ch.Credentials).
					SetSupportedModels(ch.SupportedModels).
					SetDefaultTestModel(ch.DefaultTestModel).
					Save(ctx)
				require.NoError(t, err)
				selector.candidates = append(selector.candidates, &ChannelModelsCandidate{
					Channel: &biz.Channel{Channel: backup, Outbound: outbound},
					Models:  []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-3.5-turbo"}},
				})
			}

			executor := &sequenceExecutor{}
			for range tt.failures {
				executor.steps = append(executor.steps, executorStep{err: &httpclient.Error{
					StatusCode: http.StatusInternalServerError,
					Body:       []byte(`{"error":{"message":"upstream error","type":"api_error"}}`),
				}})
			}
			// Keep a success available even in exhaustion cases to detect extra attempts.
			executor.steps = append(executor.steps, executorStep{resp: &httpclient.Response{
				StatusCode: http.StatusOK,
				Body:       buildMockOpenAIResponse("chatcmpl-sticky-retry", tt.wantModels[len(tt.wantModels)-1], "Recovered", 10, 20),
				Headers:    http.Header{"Content-Type": []string{"application/json"}},
			}})
			orchestrator := &ChatCompletionOrchestrator{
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
			result, err := orchestrator.Process(ctx, buildTestRequest("gpt-4", "Hello!", false))
			if tt.wantError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.NotNil(t, result.ChatCompletion)
			}
			models := make([]string, 0, len(executor.requests))
			for _, req := range executor.requests {
				var body struct {
					Model string `json:"model"`
				}
				require.NoError(t, json.Unmarshal(req.Body, &body))
				models = append(models, body.Model)
			}
			require.Equal(t, tt.wantModels, models)
			executions, err := client.RequestExecution.Query().All(ctx)
			require.NoError(t, err)
			require.Len(t, executions, len(tt.wantModels))
		})
	}
}
