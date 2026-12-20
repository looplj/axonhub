//nolint:exhaustruct_v5 // Test fixtures intentionally set only fields relevant to each scenario.
package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	entchannel "github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/pipeline/cc"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

// mockTransformer is a simple mock transformer for testing.
type mockTransformer struct {
	aggregatedResponse []byte
	aggregatedMeta     llm.ResponseMeta
	aggregatedErr      error
	apiFormat          llm.APIFormat
	requestAPIFormat   llm.APIFormat
	includeEffort      bool
}

type mockTransportFinalizer struct {
	*mockTransformer

	marker string
}

func (m *mockTransportFinalizer) FinalizeTransportRequest(request *httpclient.Request) *httpclient.Request {
	cloned := *request
	cloned.Headers = request.Headers.Clone()
	cloned.Headers.Set("X-Test-Transport", m.marker)
	return &cloned
}

func (m *mockTransformer) TransformRequest(ctx context.Context, req *llm.Request) (*httpclient.Request, error) {
	payload := map[string]any{
		"model":       req.Model,
		"messages":    req.Messages,
		"temperature": 0.5,
		"max_tokens":  1000,
	}
	if m.includeEffort {
		payload["reasoning_effort"] = req.ReasoningEffort
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	return &httpclient.Request{
		Method:    "POST",
		URL:       "https://api.example.com/v1/chat/completions",
		Body:      body,
		APIFormat: string(m.requestAPIFormat),
	}, nil
}

func TestPersistentOutboundTransformer_TransformRequest_ReasoningEffortMapping(t *testing.T) {
	tests := []struct {
		name           string
		channelType    entchannel.Type
		userAgent      string
		wantEffort     string
		wantSecondRole string
	}{
		{
			name:           "Claude Code maps DeepSeek OpenAI outbound",
			channelType:    entchannel.TypeDeepseek,
			userAgent:      "claude-cli/2.1.170 (external, cli)",
			wantEffort:     "max",
			wantSecondRole: "user",
		},
		{
			name:           "Claude Code maps OpenCode OpenAI outbound",
			channelType:    entchannel.TypeOpencodeGo,
			userAgent:      "claude-cli/2.1.170 (external, cli)",
			wantEffort:     "max",
			wantSecondRole: "user",
		},
		{
			name:           "non Claude Code client gets the channel mapping too",
			channelType:    entchannel.TypeDeepseek,
			userAgent:      "codex_cli_rs/1.0",
			wantEffort:     "max",
			wantSecondRole: "system",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			outbound := &mockTransformer{
				apiFormat:        llm.APIFormatGeminiContents,
				requestAPIFormat: llm.APIFormatOpenAIChatCompletion,
				includeEffort:    true,
			}
			selectedChannel := &biz.Channel{
				Channel: &ent.Channel{
					ID:   1,
					Name: tt.name,
					Type: tt.channelType,
					Settings: &objects.ChannelSettings{TransformOptions: objects.TransformOptions{
						ReasoningEffortMapping: []llm.ReasoningEffortMapping{{From: "xhigh", To: "max"}},
					}},
				},
				Outbound: outbound,
			}
			processor := &PersistentOutboundTransformer{
				wrapped: outbound,
				outboundLlmRequestMiddlewares: []pipeline.OutboundLlmRequestMiddleware{
					cc.SystemCacheCompatibility(),
				},
				state: &PersistenceState{
					ChannelModelsCandidates: []*ChannelModelsCandidate{{
						Channel:   selectedChannel,
						Models:    []biz.ChannelModelEntry{{RequestModel: "alias", ActualModel: "provider-model"}},
						APIFormat: llm.APIFormatOpenAIChatCompletion.String(),
					}},
				},
			}
			request := &llm.Request{
				Model:           "alias",
				ReasoningEffort: "xhigh",
				Messages: []llm.Message{
					{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}},
					{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("reminder")}},
				},
				RawRequest: &httpclient.Request{Headers: http.Header{
					"User-Agent": []string{tt.userAgent},
				}},
			}

			httpRequest, err := processor.TransformRequest(context.Background(), request)
			require.NoError(t, err)
			require.Equal(t, tt.wantEffort, gjson.GetBytes(httpRequest.Body, "reasoning_effort").String())
			require.Equal(t, tt.wantSecondRole, gjson.GetBytes(httpRequest.Body, "messages.1.role").String())
		})
	}
}

func TestPersistentOutboundTransformer_TransformRequest_UsesModelCardOutputLimit(t *testing.T) {
	outbound, err := anthropic.NewOutboundTransformer("https://api.anthropic.com", "test-api-key")
	require.NoError(t, err)

	channel := &biz.Channel{
		Channel:  &ent.Channel{ID: 1, Name: "anthropic"},
		Outbound: outbound,
		Outbounds: map[string]transformer.Outbound{
			llm.APIFormatAnthropicMessage.String(): outbound,
		},
	}
	processor := &PersistentOutboundTransformer{
		wrapped: outbound,
		state: &PersistenceState{
			OriginalModel: "glm-5.3",
			ChannelModelsCandidates: []*ChannelModelsCandidate{{
				Channel:          channel,
				Models:           []biz.ChannelModelEntry{{RequestModel: "glm-5.3", ActualModel: "glm-5.3"}},
				APIFormat:        llm.APIFormatAnthropicMessage.String(),
				DefaultMaxTokens: 131072,
			}},
		},
	}

	t.Run("injects model card output limit when client omitted max_tokens", func(t *testing.T) {
		request := &llm.Request{
			Model: "glm-5.3",
			Messages: []llm.Message{
				{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}},
			},
		}

		httpRequest, err := processor.TransformRequest(context.Background(), request)
		require.NoError(t, err)
		require.Equal(t, int64(131072), gjson.GetBytes(httpRequest.Body, "max_tokens").Int())
		require.Nil(t, request.MaxTokens)
		require.Nil(t, request.TransformOptions.DefaultMaxTokens)
	})

	t.Run("keeps client max_tokens", func(t *testing.T) {
		request := &llm.Request{
			Model:     "glm-5.3",
			MaxTokens: lo.ToPtr(int64(1024)),
			Messages: []llm.Message{
				{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}},
			},
		}

		httpRequest, err := processor.TransformRequest(context.Background(), request)
		require.NoError(t, err)
		require.Equal(t, int64(1024), gjson.GetBytes(httpRequest.Body, "max_tokens").Int())
	})
}

func TestPersistentOutboundTransformer_TransformRequest_AppliesSystemCompatibilityPerAttempt(t *testing.T) {
	tests := []struct {
		name          string
		formats       []llm.APIFormat
		expectedRoles []string
	}{
		{
			name:          "supported then unsupported",
			formats:       []llm.APIFormat{llm.APIFormatOpenAIChatCompletion, llm.APIFormatGeminiContents},
			expectedRoles: []string{"user", "system"},
		},
		{
			name:          "unsupported then supported",
			formats:       []llm.APIFormat{llm.APIFormatGeminiContents, llm.APIFormatOpenAIResponse},
			expectedRoles: []string{"system", "user"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			candidates := make([]*ChannelModelsCandidate, 0, len(tt.formats))
			for index, format := range tt.formats {
				outbound := &mockTransformer{apiFormat: format, requestAPIFormat: format}
				channel := &biz.Channel{
					Channel:  &ent.Channel{ID: index + 1, Name: format.String()},
					Outbound: outbound,
				}
				candidates = append(candidates, &ChannelModelsCandidate{
					Channel:   channel,
					Models:    []biz.ChannelModelEntry{{RequestModel: "alias", ActualModel: "provider-model"}},
					APIFormat: format.String(),
				})
			}

			state := &PersistenceState{ChannelModelsCandidates: candidates}
			_, processor := NewPersistentTransformers(state, nil, cc.SystemCacheCompatibility())
			request := &llm.Request{
				Model: "alias",
				Messages: []llm.Message{
					{Role: "system"},
					{Role: "user"},
					{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("reminder")}},
				},
				RawRequest: &httpclient.Request{Headers: http.Header{
					"User-Agent": []string{"claude-cli/2.1.170 (external, cli)"},
				}},
			}

			for attempt, expectedRole := range tt.expectedRoles {
				processor.state.CurrentCandidateIndex = attempt
				httpRequest, err := processor.TransformRequest(context.Background(), request)
				require.NoError(t, err)
				require.Equal(t, expectedRole, gjson.GetBytes(httpRequest.Body, "messages.2.role").String())
				require.Equal(t, "system", request.Messages[2].Role, "attempt middleware must not mutate the shared request")
			}
		})
	}
}

func (m *mockTransformer) TransformResponse(ctx context.Context, resp *httpclient.Response) (*llm.Response, error) {
	return &llm.Response{}, nil
}

func (m *mockTransformer) TransformStream(ctx context.Context, req *httpclient.Request, stream streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	return nil, nil
}

func (m *mockTransformer) TransformError(ctx context.Context, err *httpclient.Error) *llm.ResponseError {
	return nil
}

func (m *mockTransformer) AggregateStreamChunks(ctx context.Context, _ *httpclient.Request, chunks []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return m.aggregatedResponse, m.aggregatedMeta, m.aggregatedErr
}

func (m *mockTransformer) APIFormat() llm.APIFormat {
	if m.apiFormat != "" {
		return m.apiFormat
	}

	return llm.APIFormatOpenAIChatCompletion
}

func TestPersistentOutboundTransformer_TransformRequest_OriginalModelRestoration(t *testing.T) {
	tests := []struct {
		name               string
		originalModel      string
		inputModel         string
		actualModel        string
		expectedFinalModel string
	}{
		{
			name:               "no original model - should use candidate ActualModel",
			originalModel:      "",
			inputModel:         "gpt-4",
			actualModel:        "gpt-4",
			expectedFinalModel: "gpt-4",
		},
		{
			name:               "has original model - should use candidate ActualModel (not OriginalModel)",
			originalModel:      "gpt-3.5-turbo",
			inputModel:         "mapped-gpt-4",
			actualModel:        "gpt-4",
			expectedFinalModel: "gpt-4",
		},
		{
			name:               "candidate ActualModel different from input - should use ActualModel",
			originalModel:      "gpt-4",
			inputModel:         "mapped-gpt-4",
			actualModel:        "claude-3-opus",
			expectedFinalModel: "claude-3-opus",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Setup
			ctx := context.Background()

			channel := &biz.Channel{
				Channel: &ent.Channel{
					ID:              1,
					Name:            "test-channel",
					SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
					Settings:        nil,
				},
				Outbound: &mockTransformer{},
			}

			processor := &PersistentOutboundTransformer{
				wrapped: &mockTransformer{},
				state: &PersistenceState{
					OriginalModel:    tt.originalModel,
					CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
					ChannelModelsCandidates: []*ChannelModelsCandidate{
						{Channel: channel, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: tt.inputModel, ActualModel: tt.actualModel}}},
					},
					CurrentCandidateIndex: 0,
					RequestExec:           &ent.RequestExecution{ID: 1}, // Dummy to skip creation
				},
			}

			text := "Hello"
			llmRequest := &llm.Request{
				Model: tt.inputModel,
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: &text,
						},
					},
				},
			}

			// Execute
			channelRequest, err := processor.TransformRequest(ctx, llmRequest)

			// Assert
			require.NoError(t, err)
			require.NotNil(t, channelRequest)

			// Verify model restoration in the request body
			bodyStr := string(channelRequest.Body)
			model := gjson.Get(bodyStr, "model")
			require.Equal(t, tt.expectedFinalModel, model.String())

			// Also verify the llmRequest was modified
			require.Equal(t, tt.expectedFinalModel, llmRequest.Model)
		})
	}
}

func TestPersistentOutboundTransformer_PrepareForRetry(t *testing.T) {
	// Setup
	ctx := context.Background()

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test-channel",
		},
		Outbound: &mockTransformer{},
	}

	t.Run("single model, retry should trigger 'reuse same model' logic", func(t *testing.T) {
		// Case: single model, retry should trigger "reuse same model" logic
		processor := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				StreamCompleted:        true,
				OutboundStreamTerminal: streamTerminalFailed,
				CurrentCandidate: &ChannelModelsCandidate{
					Channel: channel,
					Models: []biz.ChannelModelEntry{
						{RequestModel: "gpt-4", ActualModel: "gpt-4"},
					},
				},
				CurrentModelIndex: 0,
				RequestExec:       &ent.RequestExecution{ID: 1},
			},
		}

		// Execute PrepareForRetry
		// It should reset RequestExec and do not increase the CurrentModelIndex
		err := processor.PrepareForRetry(ctx)

		// Assert
		require.NoError(t, err)
		require.Zero(t, processor.state.CurrentModelIndex)
		require.Nil(t, processor.state.RequestExec)
		require.False(t, processor.state.StreamCompleted)
		require.Equal(t, streamTerminalNone, processor.state.OutboundStreamTerminal)
	})

	t.Run("multiple models, retry should trigger 'reuse same model' logic", func(t *testing.T) {
		// Case: multiple models, retry should trigger "reuse same model" logic
		processor := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{
					Channel: channel,
					Models: []biz.ChannelModelEntry{
						{RequestModel: "gpt-4", ActualModel: "gpt-4"},
						{RequestModel: "gpt-3.5-turbo", ActualModel: "gpt-3.5-turbo"},
					},
				},
				CurrentModelIndex: 0,
				RequestExec:       &ent.RequestExecution{ID: 1},
			},
		}

		// Execute PrepareForRetry
		// It should reset RequestExec and do increased the CurrentModelIndex
		err := processor.PrepareForRetry(ctx)

		// Assert
		require.NoError(t, err)
		require.Equal(t, 1, processor.state.CurrentModelIndex)
		require.Nil(t, processor.state.RequestExec)
	})
}

func TestPersistentOutboundTransformer_PrepareForRetry_UsesCandidateAPIFormatOutbound(t *testing.T) {
	ctx := context.Background()

	primaryOutbound := &mockTransformer{apiFormat: llm.APIFormatOpenAIChatCompletion}
	embeddingOutbound := &mockTransformer{apiFormat: llm.APIFormatOpenAIEmbedding}
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test-channel",
		},
		Outbound: primaryOutbound,
		Outbounds: map[string]transformer.Outbound{
			llm.APIFormatOpenAIEmbedding.String(): embeddingOutbound,
		},
	}

	processor := &PersistentOutboundTransformer{
		wrapped: primaryOutbound,
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{
				Channel:   channel,
				APIFormat: llm.APIFormatOpenAIEmbedding.String(),
				Models: []biz.ChannelModelEntry{
					{RequestModel: "text-embedding-3-small", ActualModel: "text-embedding-3-small"},
					{RequestModel: "text-embedding-3-large", ActualModel: "text-embedding-3-large"},
				},
			},
			CurrentModelIndex: 0,
			RequestExec:       &ent.RequestExecution{ID: 1},
		},
	}

	err := processor.PrepareForRetry(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, processor.state.CurrentModelIndex)
	require.Same(t, embeddingOutbound, processor.wrapped)
}

func TestPersistentOutboundTransformer_PrepareForRetry_RefreshesModelAPIFormat(t *testing.T) {
	ctx := context.Background()
	ch := &biz.Channel{Channel: &ent.Channel{
		ID:   1,
		Name: "multi-model",
		Endpoints: []objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
			{APIFormat: llm.APIFormatOpenAIResponse.String()},
			{APIFormat: llm.APIFormatAnthropicMessage.String()},
		},
		Settings: &objects.ChannelSettings{ModelProtocols: []objects.ModelProtocol{
			{Model: "model-a", APIFormats: []string{llm.APIFormatAnthropicMessage.String()}},
			{Model: "model-b", APIFormats: []string{llm.APIFormatOpenAIResponse.String()}},
		}},
	}}
	req := &llm.Request{
		Model:       "requested-model",
		RequestType: llm.RequestTypeChat,
		APIFormat:   llm.APIFormatOpenAIChatCompletion,
	}
	candidate := &ChannelModelsCandidate{
		Channel: ch,
		Models: []biz.ChannelModelEntry{
			{RequestModel: "model-a", ActualModel: "model-a"},
			{RequestModel: "model-b", ActualModel: "model-b"},
		},
	}
	populateAPIFormat(ctx, []*ChannelModelsCandidate{candidate}, req)

	processor := &PersistentOutboundTransformer{
		state: &PersistenceState{
			CurrentCandidate:  candidate,
			CurrentModelIndex: 0,
			OriginalModel:     req.Model,
			LlmRequest:        req,
			RequestExec:       &ent.RequestExecution{ID: 1},
		},
	}

	require.Equal(t, llm.APIFormatAnthropicMessage.String(), candidate.APIFormat)
	require.NoError(t, processor.PrepareForRetry(ctx))
	require.Equal(t, 1, processor.state.CurrentModelIndex)
	require.Equal(t, llm.APIFormatOpenAIResponse.String(), candidate.APIFormat)
}

func TestPersistentOutboundTransformer_NextChannel_UsesCandidateAPIFormatOutbound(t *testing.T) {
	ctx := context.Background()

	primaryOutbound := &mockTransformer{apiFormat: llm.APIFormatOpenAIChatCompletion}
	embeddingOutbound := &mockTransformer{apiFormat: llm.APIFormatOpenAIEmbedding}
	chatChannel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "chat-channel",
		},
		Outbound: primaryOutbound,
	}
	embeddingChannel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   2,
			Name: "embedding-channel",
		},
		Outbound: primaryOutbound,
		Outbounds: map[string]transformer.Outbound{
			llm.APIFormatOpenAIEmbedding.String(): embeddingOutbound,
		},
	}

	processor := &PersistentOutboundTransformer{
		wrapped: primaryOutbound,
		state: &PersistenceState{
			CurrentCandidateIndex: 0,
			ChannelModelsCandidates: []*ChannelModelsCandidate{
				{
					Channel: chatChannel,
					Models:  []biz.ChannelModelEntry{{RequestModel: "gpt-4o-mini", ActualModel: "gpt-4o-mini"}},
				},
				{
					Channel:   embeddingChannel,
					APIFormat: llm.APIFormatOpenAIEmbedding.String(),
					Models:    []biz.ChannelModelEntry{{RequestModel: "text-embedding-3-small", ActualModel: "text-embedding-3-small"}},
				},
			},
		},
	}

	err := processor.NextChannel(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, processor.state.CurrentCandidateIndex)
	require.Same(t, embeddingChannel, processor.state.CurrentCandidate.Channel)
	require.Same(t, embeddingOutbound, processor.wrapped)
}

func TestFinalizeTransportRequestUsesSwitchedCandidate(t *testing.T) {
	firstOutbound := new(mockTransportFinalizer)
	firstOutbound.mockTransformer = new(mockTransformer)
	firstOutbound.marker = "websocket"
	secondOutbound := new(mockTransportFinalizer)
	secondOutbound.mockTransformer = new(mockTransformer)
	secondOutbound.marker = "http"

	firstEntChannel := new(ent.Channel)
	firstEntChannel.ID = 1
	firstEntChannel.Name = "websocket"
	firstChannel := new(biz.Channel)
	firstChannel.Channel = firstEntChannel
	firstChannel.Outbound = firstOutbound
	var firstModel biz.ChannelModelEntry
	firstModel.RequestModel = "gpt-5"
	firstModel.ActualModel = "gpt-5"
	firstCandidate := new(ChannelModelsCandidate)
	firstCandidate.Channel = firstChannel
	firstCandidate.Models = []biz.ChannelModelEntry{firstModel}

	secondEntChannel := new(ent.Channel)
	secondEntChannel.ID = 2
	secondEntChannel.Name = "http"
	secondChannel := new(biz.Channel)
	secondChannel.Channel = secondEntChannel
	secondChannel.Outbound = secondOutbound
	var secondModel biz.ChannelModelEntry
	secondModel.RequestModel = "gpt-5"
	secondModel.ActualModel = "gpt-5"
	secondCandidate := new(ChannelModelsCandidate)
	secondCandidate.Channel = secondChannel
	secondCandidate.Models = []biz.ChannelModelEntry{secondModel}

	state := new(PersistenceState)
	state.CurrentCandidateIndex = 0
	state.ChannelModelsCandidates = []*ChannelModelsCandidate{firstCandidate, secondCandidate}
	processor := new(PersistentOutboundTransformer)
	processor.wrapped = firstOutbound
	processor.state = state
	middleware := finalizeTransportRequest(processor)
	request := new(httpclient.Request)
	request.Headers = make(http.Header)

	first, err := middleware.OnOutboundRawRequest(context.Background(), request)
	require.NoError(t, err)
	require.Equal(t, "websocket", first.Headers.Get("X-Test-Transport"))

	require.NoError(t, processor.NextChannel(context.Background()))
	second, err := middleware.OnOutboundRawRequest(context.Background(), request)
	require.NoError(t, err)
	require.Equal(t, "http", second.Headers.Get("X-Test-Transport"))
}

func TestSelectOutboundForCandidate(t *testing.T) {
	primaryOutbound := &mockTransformer{apiFormat: llm.APIFormatOpenAIChatCompletion}
	embeddingOutbound := &mockTransformer{apiFormat: llm.APIFormatOpenAIEmbedding}

	t.Run("nil candidate returns nil", func(t *testing.T) {
		require.Nil(t, selectOutboundForCandidate(nil))
	})

	t.Run("candidate with nil channel returns nil", func(t *testing.T) {
		candidate := &ChannelModelsCandidate{APIFormat: llm.APIFormatOpenAIEmbedding.String()}
		require.Nil(t, selectOutboundForCandidate(candidate))
	})

	t.Run("api format set and found in outbounds returns matching outbound", func(t *testing.T) {
		channel := &biz.Channel{
			Channel:   &ent.Channel{ID: 1, Name: "test"},
			Outbound:  primaryOutbound,
			Outbounds: map[string]transformer.Outbound{llm.APIFormatOpenAIEmbedding.String(): embeddingOutbound},
		}
		candidate := &ChannelModelsCandidate{
			Channel:   channel,
			APIFormat: llm.APIFormatOpenAIEmbedding.String(),
		}
		require.Same(t, embeddingOutbound, selectOutboundForCandidate(candidate))
	})

	t.Run("api format set but not in outbounds falls back to channel outbound", func(t *testing.T) {
		channel := &biz.Channel{
			Channel:   &ent.Channel{ID: 1, Name: "test"},
			Outbound:  primaryOutbound,
			Outbounds: map[string]transformer.Outbound{},
		}
		candidate := &ChannelModelsCandidate{
			Channel:   channel,
			APIFormat: llm.APIFormatOpenAIEmbedding.String(),
		}
		require.Same(t, primaryOutbound, selectOutboundForCandidate(candidate))
	})

	t.Run("nil outbounds falls back to channel outbound", func(t *testing.T) {
		channel := &biz.Channel{
			Channel:  &ent.Channel{ID: 1, Name: "test"},
			Outbound: primaryOutbound,
		}
		candidate := &ChannelModelsCandidate{
			Channel:   channel,
			APIFormat: llm.APIFormatOpenAIEmbedding.String(),
		}
		require.Same(t, primaryOutbound, selectOutboundForCandidate(candidate))
	})

	t.Run("empty api format falls back to channel outbound", func(t *testing.T) {
		channel := &biz.Channel{
			Channel:   &ent.Channel{ID: 1, Name: "test"},
			Outbound:  primaryOutbound,
			Outbounds: map[string]transformer.Outbound{llm.APIFormatOpenAIEmbedding.String(): embeddingOutbound},
		}
		candidate := &ChannelModelsCandidate{
			Channel:   channel,
			APIFormat: "",
		}
		require.Same(t, primaryOutbound, selectOutboundForCandidate(candidate))
	})
}

func TestPersistentOutboundTransformer_TransformRequest_ResetsStreamCompletedForNewAttempt(t *testing.T) {
	ctx := context.Background()

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:              1,
			Name:            "test-channel",
			SupportedModels: []string{"gpt-4"},
		},
		Outbound: &mockTransformer{},
	}

	processor := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			StreamCompleted:        true,
			OutboundStreamTerminal: streamTerminalFailed,
			ChannelModelsCandidates: []*ChannelModelsCandidate{
				{Channel: channel, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}}},
			},
			CurrentCandidateIndex: 0,
			RequestExec:           &ent.RequestExecution{ID: 1},
		},
	}

	text := "Hello"
	llmRequest := &llm.Request{
		Model: "gpt-4",
		Messages: []llm.Message{{
			Role: "user",
			Content: llm.MessageContent{
				Content: &text,
			},
		}},
	}

	_, err := processor.TransformRequest(ctx, llmRequest)
	require.NoError(t, err)
	require.False(t, processor.state.StreamCompleted)
	require.Equal(t, streamTerminalNone, processor.state.OutboundStreamTerminal)
}

func TestPersistentOutboundTransformer_CanRetry(t *testing.T) {
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test-channel",
		},
		Outbound: &mockTransformer{},
	}

	retryableErr := &httpclient.Error{StatusCode: http.StatusTooManyRequests}
	nonRetryableErr := &httpclient.Error{StatusCode: http.StatusBadRequest}

	t.Run("no current candidate", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: nil,
			},
		}

		require.False(t, outbound.CanRetry(retryableErr))
	})

	t.Run("nil error", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{
					Channel: channel,
					Models:  []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}},
				},
			},
		}

		require.False(t, outbound.CanRetry(nil))
	})

	t.Run("non-retryable error", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{
					Channel: channel,
					Models:  []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}},
				},
			},
		}

		require.False(t, outbound.CanRetry(nonRetryableErr))
	})

	t.Run("skip-by-circuit-breaker should not trigger same-channel retry", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{
					Channel: channel,
					Models: []biz.ChannelModelEntry{
						{RequestModel: "gpt-4", ActualModel: "gpt-4"},
						{RequestModel: "gpt-3.5-turbo", ActualModel: "gpt-3.5-turbo"},
					},
				},
				CurrentModelIndex: 0,
			},
		}

		require.False(t, outbound.CanRetry(errSkipCandidateByCircuitBreaker))
	})

	t.Run("sticky candidate follows normal same-channel retry rules", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{
					Channel:     channel,
					TraceSticky: true,
					Models: []biz.ChannelModelEntry{
						{RequestModel: "gpt-4", ActualModel: "gpt-4"},
					},
				},
			},
		}

		require.True(t, outbound.CanRetry(&httpclient.Error{StatusCode: http.StatusInternalServerError}))
		require.True(t, outbound.CanRetry(pipeline.ErrEmptyResponse))
		require.False(t, outbound.CanRetry(nonRetryableErr))
		require.False(t, outbound.CanRetry(&httpclient.Error{StatusCode: http.StatusTooManyRequests}))
		require.False(t, outbound.CanRetry(errSkipCandidateByCircuitBreaker))

		outbound.state.CurrentCandidate.Models = append(outbound.state.CurrentCandidate.Models,
			biz.ChannelModelEntry{RequestModel: "gpt-4", ActualModel: "gpt-4-alternative"})
		require.True(t, outbound.CanRetry(nonRetryableErr), "sticky channels can retry another mapped model")
	})

	t.Run("auto-aggregate empty errors are retryable", func(t *testing.T) {
		for _, retryErr := range []error{
			fmt.Errorf("failed to auto-aggregate streaming response: %w", pipeline.ErrEmptyResponse),
			fmt.Errorf("failed to auto-aggregate streaming response: %w", pipeline.ErrEmptyStreamChunks),
			fmt.Errorf("failed to auto-aggregate streaming response: %w", pipeline.ErrEmptyAggregatedBody),
		} {
			outbound := &PersistentOutboundTransformer{
				wrapped: &mockTransformer{},
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{
						Channel: channel,
						Models:  []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}},
					},
					CurrentModelIndex: 0,
				},
			}

			require.True(t, outbound.CanRetry(retryErr))
		}
	})

	// A channel that lists 429 asks for a same-channel retry on a rate limit. The
	// candidate keeps a single mapped model so the decision is about the 429
	// branch itself — with a second model the retry is also allowed for "try the
	// next mapped model".
	t.Run("a channel that lists 429 opts a rate limit into same-channel retry", func(t *testing.T) {
		optInChannel := &biz.Channel{
			Channel: &ent.Channel{
				ID:       2,
				Name:     "opt-in-channel",
				Settings: &objects.ChannelSettings{RetryableStatusCodes: []int{http.StatusTooManyRequests}},
			},
			Outbound: &mockTransformer{},
		}
		newOutbound := func(ch *biz.Channel) *PersistentOutboundTransformer {
			return &PersistentOutboundTransformer{
				wrapped: &mockTransformer{},
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{
						Channel: ch,
						Models:  []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}},
					},
				},
			}
		}

		require.True(t, newOutbound(optInChannel).CanRetry(&httpclient.Error{StatusCode: http.StatusTooManyRequests}))
		require.True(t, newOutbound(optInChannel).CanRetry(&llm.ResponseError{StatusCode: http.StatusTooManyRequests}))

		// Without 429 in the list a rate limit still switches channels.
		require.False(t, newOutbound(channel).CanRetry(&httpclient.Error{StatusCode: http.StatusTooManyRequests}))
		require.False(t, newOutbound(channel).CanRetry(&llm.ResponseError{StatusCode: http.StatusTooManyRequests}))
	})
}

func TestShouldForceStreamingForCandidate(t *testing.T) {
	newCandidate := func(policy objects.CapabilityPolicy, apiFormat llm.APIFormat) *ChannelModelsCandidate {
		return &ChannelModelsCandidate{
			APIFormat: apiFormat.String(),
			Channel: &biz.Channel{
				Channel: &ent.Channel{
					Policies: objects.ChannelPolicies{Stream: policy},
				},
			},
		}
	}

	t.Run("supported require-stream fallback request forces streaming", func(t *testing.T) {
		require.True(t, shouldForceStreamingForCandidate(
			newCandidate(objects.CapabilityPolicyRequire, llm.APIFormatOpenAIChatCompletion),
			&llm.Request{RequestType: llm.RequestTypeChat, APIFormat: llm.APIFormatOpenAIChatCompletion},
		))
	})

	t.Run("native non-stream candidate does not force streaming", func(t *testing.T) {
		require.False(t, shouldForceStreamingForCandidate(
			newCandidate(objects.CapabilityPolicyUnlimited, llm.APIFormatOpenAIChatCompletion),
			&llm.Request{RequestType: llm.RequestTypeChat, APIFormat: llm.APIFormatOpenAIChatCompletion},
		))
	})

	t.Run("unsupported embedding request does not force streaming", func(t *testing.T) {
		require.False(t, shouldForceStreamingForCandidate(
			newCandidate(objects.CapabilityPolicyRequire, llm.APIFormatOpenAIEmbedding),
			&llm.Request{RequestType: llm.RequestTypeEmbedding, APIFormat: llm.APIFormatOpenAIEmbedding},
		))
	})

	t.Run("unsupported compact request does not force streaming", func(t *testing.T) {
		require.False(t, shouldForceStreamingForCandidate(
			newCandidate(objects.CapabilityPolicyRequire, llm.APIFormatOpenAIResponseCompact),
			&llm.Request{RequestType: llm.RequestTypeCompact, APIFormat: llm.APIFormatOpenAIResponseCompact},
		))
	})

	t.Run("client requested stream keeps existing streaming path", func(t *testing.T) {
		require.False(t, shouldForceStreamingForCandidate(
			newCandidate(objects.CapabilityPolicyRequire, llm.APIFormatOpenAIChatCompletion),
			&llm.Request{Stream: lo.ToPtr(true), RequestType: llm.RequestTypeChat, APIFormat: llm.APIFormatOpenAIChatCompletion},
		))
	})
}

func TestPersistentOutboundTransformer_TransformRequest_PreservesNonStreaming(t *testing.T) {
	outbound, err := anthropic.NewOutboundTransformer("https://api.example.com", "test-api-key")
	require.NoError(t, err)

	channel := &biz.Channel{
		Channel:  &ent.Channel{ID: 1, Name: "custom-anthropic"},
		Outbound: outbound,
		Outbounds: map[string]transformer.Outbound{
			llm.APIFormatAnthropicMessage.String(): outbound,
		},
	}
	processor := &PersistentOutboundTransformer{
		wrapped: outbound,
		state: &PersistenceState{
			OriginalModel: "MiniMax-M2.7",
			ChannelModelsCandidates: []*ChannelModelsCandidate{{
				Channel:   channel,
				Models:    []biz.ChannelModelEntry{{RequestModel: "MiniMax-M2.7", ActualModel: "MiniMax-M2.7"}},
				APIFormat: llm.APIFormatAnthropicMessage.String(),
			}},
		},
	}
	request := &llm.Request{
		Model:     "MiniMax-M2.7",
		APIFormat: llm.APIFormatAnthropicMessage,
		Messages: []llm.Message{{
			Role:    "user",
			Content: llm.MessageContent{Content: lo.ToPtr("Hi")},
		}},
	}

	httpRequest, err := processor.TransformRequest(context.Background(), request)
	require.NoError(t, err)
	require.True(t, gjson.GetBytes(httpRequest.Body, "stream").Exists())
	require.False(t, gjson.GetBytes(httpRequest.Body, "stream").Bool())
}

func TestIsCompletedAggregatedOutboundResponse(t *testing.T) {
	t.Run("usage with completion tokens means completed", func(t *testing.T) {
		require.False(t, isCompletedAggregated(llm.ResponseMeta{Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}}))
	})

	t.Run("usage with zero completion tokens is not completed", func(t *testing.T) {
		require.False(t, isCompletedAggregated(llm.ResponseMeta{Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 0, TotalTokens: 10}}))
	})

	t.Run("response id without usage is not completed", func(t *testing.T) {
		require.False(t, isCompletedAggregated(llm.ResponseMeta{ID: "resp_123"}))
		require.True(t, isCompletedAggregated(llm.ResponseMeta{Completed: true}))
	})

	t.Run("explicit completed flag is completed", func(t *testing.T) {
		require.True(t, isCompletedAggregated(llm.ResponseMeta{ID: llm.SpeechStreamResponseID, Completed: true}))
	})

	t.Run("speech stream aggregate id alone is not completed", func(t *testing.T) {
		require.False(t, isCompletedAggregated(llm.ResponseMeta{ID: llm.SpeechStreamResponseID}))
	})

	t.Run("missing usage and id is not completed", func(t *testing.T) {
		require.False(t, isCompletedAggregated(llm.ResponseMeta{}))
	})
}

type sliceEventStream struct {
	events []*httpclient.StreamEvent
	index  int
	err    error
	closed bool
}

func (s *sliceEventStream) Next() bool {
	if s.index >= len(s.events) {
		return false
	}

	s.index++
	return true
}

func (s *sliceEventStream) Current() *httpclient.StreamEvent {
	if s.index == 0 || s.index > len(s.events) {
		return nil
	}

	return s.events[s.index-1]
}

func (s *sliceEventStream) Err() error {
	return s.err
}

func (s *sliceEventStream) Close() error {
	s.closed = true
	return nil
}

// TestOutboundPersistentStream_Close_AggregatedResponsesCompletionHandling
// verifies that aggregated Responses chunks and terminal events produce the
// correct request execution completion status.
func TestOutboundPersistentStream_Close_AggregatedResponsesCompletionHandling(t *testing.T) {
	ctx := context.Background()
	ctx = authz.WithTestBypass(ctx)

	t.Run("response in_progress without terminal event is not completed", func(t *testing.T) {
		client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
		defer client.Close()

		ctx := ent.NewContext(ctx, client)
		project := createTestProject(t, ctx, client)
		ch := createTestChannel(t, ctx, client)
		_, requestService, systemService, usageLogService := setupTestServices(t, client)
		require.NoError(t, systemService.SetStoragePolicy(ctx, &biz.StoragePolicy{
			StoreChunks:       true,
			StoreRequestBody:  true,
			StoreResponseBody: true,
		}))

		req, err := client.Request.Create().
			SetProjectID(project.ID).
			SetChannelID(ch.ID).
			SetModelID("gpt-4.1").
			SetStatus(request.StatusPending).
			SetRequestBody([]byte(`{"stream":true}`)).
			Save(ctx)
		require.NoError(t, err)

		exec, err := client.RequestExecution.Create().
			SetRequestID(req.ID).
			SetProjectID(project.ID).
			SetChannelID(ch.ID).
			SetModelID("gpt-4.1").
			SetRequestBody([]byte(`{"stream":true}`)).
			SetFormat("openai/responses").
			SetStatus(requestexecution.StatusPending).
			SetStream(true).
			Save(ctx)
		require.NoError(t, err)

		partialEvent := &httpclient.StreamEvent{Type: "response.in_progress", Data: []byte(`{"type":"response.in_progress"}`)}
		stream := &sliceEventStream{
			events: []*httpclient.StreamEvent{partialEvent},
		}
		transformer := &mockTransformer{
			apiFormat:          llm.APIFormatOpenAIResponse,
			aggregatedResponse: []byte(`{"id":"resp_123","status":"in_progress"}`),
		}
		state := &PersistenceState{}

		persistentStream := NewOutboundPersistentStream(ctx, stream, req, exec, requestService, usageLogService, transformer, nil, state)
		for persistentStream.Next() {
			_ = persistentStream.Current()
		}
		require.NoError(t, persistentStream.Close())

		dbExec, err := client.RequestExecution.Get(ctx, exec.ID)
		require.NoError(t, err)
		require.NotEqual(t, requestexecution.StatusCompleted, dbExec.Status)
		require.Equal(t, requestexecution.StatusFailed, dbExec.Status)
		require.Contains(t, dbExec.ErrorMessage, "stream ended without terminal event or completed response")
		require.False(t, state.StreamCompleted)

		storeChunks, err := systemService.StoreChunks(ctx)
		require.NoError(t, err)
		require.True(t, storeChunks, "store_chunks should be enabled for this test")

		// Incomplete streams must still persist buffered chunks for debugging.
		require.Len(t, dbExec.ResponseChunks, 1, "failed execution should keep response_chunks in DB")
	})
	t.Run("response failure terminal is not completed", func(t *testing.T) {
		client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
		defer client.Close()

		ctx := ent.NewContext(ctx, client)
		project := createTestProject(t, ctx, client)
		ch := createTestChannel(t, ctx, client)
		_, requestService, _, usageLogService := setupTestServices(t, client)

		req, err := client.Request.Create().
			SetProjectID(project.ID).
			SetChannelID(ch.ID).
			SetModelID("gpt-4.1").
			SetStatus(request.StatusPending).
			SetRequestBody([]byte(`{"stream":true}`)).
			Save(ctx)
		require.NoError(t, err)

		exec, err := client.RequestExecution.Create().
			SetRequestID(req.ID).
			SetProjectID(project.ID).
			SetChannelID(ch.ID).
			SetModelID("gpt-4.1").
			SetRequestBody([]byte(`{"stream":true}`)).
			SetFormat("openai/responses").
			SetStatus(requestexecution.StatusPending).
			SetStream(true).
			Save(ctx)
		require.NoError(t, err)

		stream := &sliceEventStream{
			events: []*httpclient.StreamEvent{{
				Type: "response.failed",
				Data: []byte(`{"type":"response.failed","response":{"id":"resp_failed","status":"failed"}}`),
			}},
		}
		transformer := &mockTransformer{
			apiFormat:          llm.APIFormatOpenAIResponse,
			aggregatedResponse: []byte(`{"id":"resp_failed","status":"completed"}`),
			aggregatedMeta: llm.ResponseMeta{
				ID:    "resp_failed",
				Usage: &llm.Usage{CompletionTokens: 1},
			},
		}
		state := &PersistenceState{}

		persistentStream := NewOutboundPersistentStream(ctx, stream, req, exec, requestService, usageLogService, transformer, nil, state)
		require.True(t, persistentStream.Next())
		_ = persistentStream.Current()
		require.False(t, state.StreamCompleted)
		require.NoError(t, persistentStream.Close())

		dbExec, err := client.RequestExecution.Get(ctx, exec.ID)
		require.NoError(t, err)
		require.Equal(t, requestexecution.StatusFailed, dbExec.Status)
		require.NotEqual(t, requestexecution.StatusCompleted, dbExec.Status)
	})

	t.Run("aggregated completed response without terminal event is completed", func(t *testing.T) {
		client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
		defer client.Close()

		ctx := ent.NewContext(ctx, client)
		project := createTestProject(t, ctx, client)
		ch := createTestChannel(t, ctx, client)
		_, requestService, _, usageLogService := setupTestServices(t, client)

		req, err := client.Request.Create().
			SetProjectID(project.ID).
			SetChannelID(ch.ID).
			SetModelID("gpt-4.1").
			SetStatus(request.StatusPending).
			SetRequestBody([]byte(`{"stream":true}`)).
			Save(ctx)
		require.NoError(t, err)

		exec, err := client.RequestExecution.Create().
			SetRequestID(req.ID).
			SetProjectID(project.ID).
			SetChannelID(ch.ID).
			SetModelID("gpt-4.1").
			SetRequestBody([]byte(`{"stream":true}`)).
			SetFormat("openai/responses").
			SetStatus(requestexecution.StatusPending).
			SetStream(true).
			Save(ctx)
		require.NoError(t, err)

		aggregated := []byte(`{"id":"resp_456","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]}]}`)
		stream := &sliceEventStream{
			events: []*httpclient.StreamEvent{{Type: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","delta":"hi"}`)}},
		}
		transformer := &mockTransformer{
			apiFormat:          llm.APIFormatOpenAIResponse,
			aggregatedResponse: aggregated,
			aggregatedMeta: llm.ResponseMeta{
				ID:        "resp_456",
				Completed: true,
				Usage: &llm.Usage{
					PromptTokens:     10,
					CompletionTokens: 2,
					TotalTokens:      12,
				},
			},
		}
		state := &PersistenceState{}

		persistentStream := NewOutboundPersistentStream(ctx, stream, req, exec, requestService, usageLogService, transformer, nil, state)
		for persistentStream.Next() {
			_ = persistentStream.Current()
		}
		require.NoError(t, persistentStream.Close())

		dbExec, err := client.RequestExecution.Get(ctx, exec.ID)
		require.NoError(t, err)
		require.Equal(t, requestexecution.StatusCompleted, dbExec.Status)
		require.JSONEq(t, string(aggregated), string(dbExec.ResponseBody))
		require.Equal(t, "resp_456", dbExec.ExternalID)
		require.False(t, state.StreamCompleted)
	})

	t.Run("canceled client with aggregated response remains canceled", func(t *testing.T) {
		client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
		defer client.Close()

		baseCtx := ent.NewContext(ctx, client)
		project := createTestProject(t, baseCtx, client)
		ch := createTestChannel(t, baseCtx, client)
		_, requestService, _, usageLogService := setupTestServices(t, client)

		req, err := client.Request.Create().
			SetProjectID(project.ID).
			SetChannelID(ch.ID).
			SetModelID("gpt-4.1").
			SetStatus(request.StatusPending).
			SetRequestBody([]byte(`{"stream":true}`)).
			Save(baseCtx)
		require.NoError(t, err)

		exec, err := client.RequestExecution.Create().
			SetRequestID(req.ID).
			SetProjectID(project.ID).
			SetChannelID(ch.ID).
			SetModelID("gpt-4.1").
			SetRequestBody([]byte(`{"stream":true}`)).
			SetFormat("openai/responses").
			SetStatus(requestexecution.StatusPending).
			SetStream(true).
			Save(baseCtx)
		require.NoError(t, err)

		aggregated := []byte(`{"id":"resp_codex_like","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"done"}]}]}`)
		stream := &sliceEventStream{
			events: []*httpclient.StreamEvent{{Type: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","delta":"done"}`)}},
			err:    context.Canceled,
		}
		transformer := &mockTransformer{
			apiFormat:          llm.APIFormatOpenAIResponse,
			aggregatedResponse: aggregated,
			aggregatedMeta: llm.ResponseMeta{
				ID: "resp_codex_like",
				Usage: &llm.Usage{
					PromptTokens:     20,
					CompletionTokens: 1,
					TotalTokens:      21,
				},
			},
		}
		state := &PersistenceState{}

		requestCtx, cancel := context.WithCancel(baseCtx)
		cancel()

		persistentStream := NewOutboundPersistentStream(requestCtx, stream, req, exec, requestService, usageLogService, transformer, nil, state)
		for persistentStream.Next() {
			_ = persistentStream.Current()
		}
		require.NoError(t, persistentStream.Close())

		dbExec, err := client.RequestExecution.Get(baseCtx, exec.ID)
		require.NoError(t, err)
		require.Equal(t, requestexecution.StatusCanceled, dbExec.Status)
		require.NotEqual(t, "resp_codex_like", dbExec.ExternalID)
		require.False(t, state.StreamCompleted)
	})

	t.Run("canceled client after finish reason remains completed from terminal evidence", func(t *testing.T) {
		client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
		defer client.Close()

		baseCtx := ent.NewContext(ctx, client)
		project := createTestProject(t, baseCtx, client)
		ch := createTestChannel(t, baseCtx, client)
		_, requestService, _, usageLogService := setupTestServices(t, client)

		req, err := client.Request.Create().
			SetProjectID(project.ID).
			SetChannelID(ch.ID).
			SetModelID("gpt-4.1").
			SetStatus(request.StatusPending).
			SetRequestBody([]byte(`{"stream":true}`)).
			Save(baseCtx)
		require.NoError(t, err)

		exec, err := client.RequestExecution.Create().
			SetRequestID(req.ID).
			SetProjectID(project.ID).
			SetChannelID(ch.ID).
			SetModelID("gpt-4.1").
			SetRequestBody([]byte(`{"stream":true}`)).
			SetFormat("openai/chat_completions").
			SetStatus(requestexecution.StatusPending).
			SetStream(true).
			Save(baseCtx)
		require.NoError(t, err)

		finalChunk := &httpclient.StreamEvent{
			Data: []byte(`{"id":"chatcmpl_complete","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`),
		}
		stream := &sliceEventStream{events: []*httpclient.StreamEvent{finalChunk}}
		aggregated := []byte(`{"id":"chatcmpl_complete","choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
		transformer := &mockTransformer{
			apiFormat:          llm.APIFormatOpenAIChatCompletion,
			aggregatedResponse: aggregated,
			aggregatedMeta:     llm.ResponseMeta{ID: "chatcmpl_complete"},
		}
		state := &PersistenceState{}

		requestCtx, cancel := context.WithCancel(baseCtx)
		persistentStream := NewOutboundPersistentStream(requestCtx, stream, req, exec, requestService, usageLogService, transformer, nil, state)
		require.True(t, persistentStream.Next())
		require.Equal(t, finalChunk, persistentStream.Current())
		require.False(t, state.StreamCompleted)

		// Simulate the agent closing its SSE request immediately after consuming
		// the final semantic response, before a trailing [DONE] can be consumed.
		cancel()
		require.NoError(t, persistentStream.Close())

		dbExec, err := client.RequestExecution.Get(baseCtx, exec.ID)
		require.NoError(t, err)
		require.Equal(t, requestexecution.StatusCompleted, dbExec.Status)
		require.Empty(t, dbExec.ErrorMessage)
		require.JSONEq(t, string(aggregated), string(dbExec.ResponseBody))
	})
}

func TestOutboundPersistentStream_Close_AnthropicStopReasonAfterStreamErrorCompletesExecution(t *testing.T) {
	ctx := authz.WithTestBypass(context.Background())
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx = ent.NewContext(ctx, client)
	project := createTestProject(t, ctx, client)
	ch := createTestChannel(t, ctx, client)
	_, requestService, _, usageLogService := setupTestServices(t, client)
	req, err := client.Request.Create().
		SetProjectID(project.ID).
		SetChannelID(ch.ID).
		SetModelID("claude-opus-5-5").
		SetStatus(request.StatusPending).
		SetRequestBody([]byte(`{"stream":true}`)).
		Save(ctx)
	require.NoError(t, err)
	exec, err := client.RequestExecution.Create().
		SetRequestID(req.ID).
		SetProjectID(project.ID).
		SetChannelID(ch.ID).
		SetModelID("claude-opus-5-5").
		SetRequestBody([]byte(`{"stream":true}`)).
		SetFormat("anthropic/messages").
		SetStatus(requestexecution.StatusPending).
		SetStream(true).
		Save(ctx)
	require.NoError(t, err)

	stream := &sliceEventStream{
		events: []*httpclient.StreamEvent{
			{Data: []byte(`{"type":"message_start","message":{"id":"msg_stop","type":"message","role":"assistant","content":[],"model":"claude-opus-5-5"}}`)},
			{Data: []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}`)},
			{Data: []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":10,"output_tokens":1}}`)},
		},
		err: io.ErrUnexpectedEOF,
	}
	outbound, err := anthropic.NewOutboundTransformer("https://api.anthropic.com", "test-key")
	require.NoError(t, err)
	state := &PersistenceState{}
	persistentStream := NewOutboundPersistentStream(ctx, stream, req, exec, requestService, usageLogService, outbound, nil, state)

	for persistentStream.Next() {
		_ = persistentStream.Current()
	}
	require.ErrorIs(t, persistentStream.Err(), io.ErrUnexpectedEOF)
	require.NoError(t, persistentStream.Close())

	savedExec, err := client.RequestExecution.Get(ctx, exec.ID)
	require.NoError(t, err)
	require.Equal(t, requestexecution.StatusCompleted, savedExec.Status)
	require.Equal(t, "msg_stop", savedExec.ExternalID)
	require.False(t, state.StreamCompleted)
}

func TestOutboundPersistentStream_Close_ResponsesTerminalPersistsOutcome(t *testing.T) {
	tests := []struct {
		name             string
		eventType        string
		responseBody     string
		expectedStatus   requestexecution.Status
		expectedError    string
		channelSuccess   bool
		channelCanceled  bool
		channelErrorCode int
	}{
		{
			name:      "failed",
			eventType: "response.failed",
			responseBody: `{"id":"resp_failed","status":"failed","output":[],` +
				`"error":{"type":"server_error","code":"provider_error","message":"provider failed"},` +
				`"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}`,
			expectedStatus:   requestexecution.StatusFailed,
			expectedError:    "provider failed",
			channelErrorCode: 500,
		},
		{
			name:      "incomplete",
			eventType: "response.incomplete",
			responseBody: `{"id":"resp_incomplete","status":"incomplete","output":[],` +
				`"incomplete_details":{"reason":"max_output_tokens"},` +
				`"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}`,
			expectedStatus: requestexecution.StatusFailed,
			expectedError:  "max_output_tokens",
			channelSuccess: true,
		},
		{
			name:      "content filter",
			eventType: "response.incomplete",
			responseBody: `{"id":"resp_filtered","status":"incomplete","output":[],` +
				`"incomplete_details":{"reason":"content_filter"}}`,
			expectedStatus: requestexecution.StatusFailed,
			expectedError:  "content_filter",
			channelSuccess: true,
		},
		{
			name:      "completed event with incomplete status",
			eventType: "response.completed",
			responseBody: `{"id":"resp_incomplete_status","status":"incomplete","output":[],` +
				`"incomplete_details":{"reason":"max_output_tokens"}}`,
			expectedStatus: requestexecution.StatusFailed,
			expectedError:  "max_output_tokens",
			channelSuccess: true,
		},
		{
			name:      "canceled",
			eventType: "response.cancelled",
			responseBody: `{"id":"resp_canceled","status":"canceled","output":[],` +
				`"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}`,
			expectedStatus:  requestexecution.StatusCanceled,
			expectedError:   "canceled",
			channelCanceled: true,
		},
		{
			name:            "completed event with canceled status and no details",
			eventType:       "response.completed",
			responseBody:    `{"id":"resp_canceled_status","status":"canceled","output":[]}`,
			expectedStatus:  requestexecution.StatusCanceled,
			expectedError:   "canceled",
			channelCanceled: true,
		},
		{
			name:           "completed event with incomplete status and no details",
			eventType:      "response.completed",
			responseBody:   `{"id":"resp_incomplete_status","status":"incomplete","output":[]}`,
			expectedStatus: requestexecution.StatusFailed,
			expectedError:  "incomplete",
			channelSuccess: true,
		},
		{
			name:             "completed event with failed status and no details",
			eventType:        "response.completed",
			responseBody:     `{"id":"resp_failed_status","status":"failed","output":[]}`,
			expectedStatus:   requestexecution.StatusFailed,
			expectedError:    "failed",
			channelErrorCode: 500,
		},
		{
			name:            "canceled status with provider error message",
			eventType:       "response.completed",
			responseBody:    `{"id":"resp_canceled_message","status":"canceled","output":[],"error":{"message":"canceled by provider"}}`,
			expectedStatus:  requestexecution.StatusCanceled,
			expectedError:   "canceled by provider",
			channelCanceled: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
			defer client.Close()

			ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
			project := createTestProject(t, ctx, client)
			ch := createTestChannel(t, ctx, client)
			_, requestService, systemService, usageLogService := setupTestServices(t, client)
			require.NoError(t, systemService.SetStoragePolicy(ctx, &biz.StoragePolicy{
				StoreChunks:       true,
				StoreRequestBody:  true,
				StoreResponseBody: true,
			}))

			req, err := client.Request.Create().
				SetProjectID(project.ID).
				SetChannelID(ch.ID).
				SetModelID("gpt-5").
				SetStatus(request.StatusProcessing).
				SetRequestBody([]byte(`{"stream":true}`)).
				SetStream(true).
				Save(ctx)
			require.NoError(t, err)
			exec, err := client.RequestExecution.Create().
				SetRequestID(req.ID).
				SetProjectID(project.ID).
				SetChannelID(ch.ID).
				SetModelID("gpt-5").
				SetFormat(llm.APIFormatOpenAIResponse.String()).
				SetStatus(requestexecution.StatusProcessing).
				SetRequestBody([]byte(`{"stream":true}`)).
				SetStream(true).
				Save(ctx)
			require.NoError(t, err)

			event := &httpclient.StreamEvent{
				Type: tt.eventType,
				Data: []byte(`{"type":"` + tt.eventType + `","response":` + tt.responseBody + `}`),
			}
			stream := &sliceEventStream{
				events: []*httpclient.StreamEvent{event},
				err:    io.ErrUnexpectedEOF,
			}
			responseID := gjson.Get(tt.responseBody, "id").String()
			transformer := &mockTransformer{
				apiFormat:          llm.APIFormatOpenAIResponse,
				aggregatedResponse: []byte(tt.responseBody),
				aggregatedMeta: llm.ResponseMeta{
					ID: responseID,
					Usage: &llm.Usage{
						PromptTokens:     10,
						CompletionTokens: 2,
						TotalTokens:      12,
					},
				},
			}
			perf := &biz.PerformanceRecord{StartTime: time.Now(), Stream: true}
			state := &PersistenceState{Perf: perf}
			persistentStream := NewOutboundPersistentStream(
				ctx,
				stream,
				req,
				exec,
				requestService,
				usageLogService,
				transformer,
				perf,
				state,
			)

			require.True(t, persistentStream.Next())
			require.Equal(t, event, persistentStream.Current())
			require.False(t, persistentStream.Next())
			require.NoError(t, persistentStream.Close())
			require.False(t, state.StreamCompleted)
			require.True(t, perf.RequestCompleted)
			require.Equal(t, tt.channelSuccess, perf.Success)
			require.Equal(t, tt.channelCanceled, perf.Canceled)
			require.Equal(t, tt.channelErrorCode, perf.ResponseStatusCode)
			if tt.channelErrorCode == 0 {
				require.Empty(t, perf.ErrorMessage)
			} else {
				require.Equal(t, tt.expectedError, perf.ErrorMessage)
			}

			dbExec, err := client.RequestExecution.Get(ctx, exec.ID)
			require.NoError(t, err)
			require.Equal(t, tt.expectedStatus, dbExec.Status)
			require.Equal(t, tt.expectedError, dbExec.ErrorMessage)
			require.Equal(t, responseID, dbExec.ExternalID)
			require.JSONEq(t, tt.responseBody, string(dbExec.ResponseBody))
			require.NotEmpty(t, dbExec.ResponseChunks)
		})
	}
}

func TestOutboundPersistentStream_Close_AggregationErrorPreservesTerminal(t *testing.T) {
	tests := []struct {
		name           string
		eventType      string
		details        string
		expectedStatus requestexecution.Status
		expectedError  string
	}{
		{"completed", "response.completed", "", requestexecution.StatusCompleted, ""},
		{"failed", "response.failed", `,"error":{"message":"provider failed"}`, requestexecution.StatusFailed, "provider failed"},
		{"incomplete", "response.incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`, requestexecution.StatusFailed, "max_output_tokens"},
		{"canceled", "response.cancelled", "", requestexecution.StatusCanceled, "canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
			defer client.Close()
			ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
			streamCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			project := createTestProject(t, ctx, client)
			channel := createTestChannel(t, ctx, client)
			_, requestService, systemService, usageLogService := setupTestServices(t, client)
			require.NoError(t, systemService.SetStoragePolicy(ctx, &biz.StoragePolicy{
				StoreChunks: true, StoreRequestBody: true, StoreResponseBody: true,
			}))
			req, err := client.Request.Create().
				SetProjectID(project.ID).SetChannelID(channel.ID).SetModelID("gpt-5").
				SetStatus(request.StatusProcessing).SetRequestBody([]byte(`{"stream":true}`)).
				SetStream(true).Save(ctx)
			require.NoError(t, err)
			execution, err := client.RequestExecution.Create().
				SetRequestID(req.ID).SetProjectID(project.ID).SetChannelID(channel.ID).SetModelID("gpt-5").
				SetFormat(llm.APIFormatOpenAIResponse.String()).SetStatus(requestexecution.StatusProcessing).
				SetRequestBody([]byte(`{"stream":true}`)).SetExternalID("resp_existing").
				SetResponseBody([]byte(`{"existing":true}`)).SetStream(true).Save(ctx)
			require.NoError(t, err)

			event := &httpclient.StreamEvent{
				Type: tt.eventType,
				Data: []byte(`{"type":"` + tt.eventType + `","response":{"id":"resp_existing"` + tt.details + `}}`),
			}
			// A failed aggregation may return partial data. Do not persist it or
			// charge usage from it; the raw chunks remain available for diagnosis.
			transformer := &mockTransformer{
				aggregatedErr:      fmt.Errorf("cannot aggregate response"),
				aggregatedResponse: []byte(`{"partial":true}`),
				aggregatedMeta: llm.ResponseMeta{
					ID: "partial-id", Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12},
				},
			}
			perf := &biz.PerformanceRecord{
				StartTime: time.Now().Add(-time.Second), FirstTokenTime: lo.ToPtr(time.Now().Add(-500 * time.Millisecond)), Stream: true,
			}
			stream := NewOutboundPersistentStream(streamCtx, &sliceEventStream{
				events: []*httpclient.StreamEvent{event}, err: io.ErrUnexpectedEOF,
			}, req, execution, requestService, usageLogService, transformer, perf, &PersistenceState{})
			require.True(t, stream.Next())
			stream.Current()
			require.False(t, stream.Next())
			cancel()
			require.NoError(t, stream.Close())

			saved, err := client.RequestExecution.Get(ctx, execution.ID)
			require.NoError(t, err)
			require.Equal(t, tt.expectedStatus, saved.Status)
			require.Equal(t, tt.expectedError, saved.ErrorMessage)
			require.Equal(t, "resp_existing", saved.ExternalID)
			require.JSONEq(t, `{"existing":true}`, string(saved.ResponseBody))
			require.NotEmpty(t, saved.ResponseChunks)
			require.NotNil(t, saved.MetricsLatencyMs)
			require.Positive(t, *saved.MetricsLatencyMs)
			require.NotNil(t, saved.MetricsFirstTokenLatencyMs)
			require.Positive(t, *saved.MetricsFirstTokenLatencyMs)
			usageCount, err := client.UsageLog.Query().Count(ctx)
			require.NoError(t, err)
			require.Zero(t, usageCount)
		})
	}
}

func TestPersistentOutboundTransformer_TransformRequest_WithPrepopulatedState(t *testing.T) {
	// Setup
	ctx := context.Background()

	// Pre-populate channels (now done by inbound transformer)
	testChannel := &biz.Channel{
		Channel: &ent.Channel{
			ID:              1,
			Name:            "test-channel",
			SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"}, // Add gpt-3.5-turbo
			Settings:        nil,
		},
		Outbound: &mockTransformer{},
	}

	processor := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			OriginalModel: "gpt-3.5-turbo",
			ChannelModelsCandidates: []*ChannelModelsCandidate{
				{Channel: testChannel, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-3.5-turbo", ActualModel: "gpt-3.5-turbo"}}},
			}, // Pre-populated by inbound
			CurrentCandidateIndex: 0,
			RequestExec:           &ent.RequestExecution{ID: 1}, // Dummy to skip creation
		},
	}

	text := "Hello"
	llmRequest := &llm.Request{
		Model: "mapped-gpt-4", // This was mapped by inbound transformer
		Messages: []llm.Message{
			{
				Role: "user",
				Content: llm.MessageContent{
					Content: &text,
				},
			},
		},
	}

	// Execute
	channelRequest, err := processor.TransformRequest(ctx, llmRequest)

	// Assert
	require.NoError(t, err)
	require.NotNil(t, channelRequest)

	// Verify original model was restored
	require.Equal(t, "gpt-3.5-turbo", llmRequest.Model)

	// Verify channel was used
	require.Equal(t, testChannel, processor.state.CurrentCandidate.Channel)
}

func TestResponsesToolImagesThroughChat(t *testing.T) {
	body := []byte(`{"model":"test-model","input":[
		{"type":"custom_tool_call","call_id":"screenshot","name":"exec","input":"show(image)"},
		{"type":"function_call","call_id":"lookup","name":"lookup","arguments":"{}"},
		{"type":"function_call","call_id":"status","name":"status","arguments":"{}"},
		{"type":"custom_tool_call_output","call_id":"screenshot","output":[
			{"type":"input_image","image_url":"data:image/png;base64,AAAA","detail":"high"}]},
		{"type":"function_call_output","call_id":"lookup","output":[
			{"type":"input_text","text":"before"},
			{"type":"input_image","image_url":"https://example.com/a.png"},
			{"type":"input_image","image_url":"https://example.com/b.png"},
			{"type":"input_text","text":"after"}]},
		{"type":"function_call_output","call_id":"status","output":"done"},
		{"role":"user","content":"compare"}
	]}`)
	request, err := responses.NewInboundTransformer().TransformRequest(t.Context(), &httpclient.Request{Body: body})
	require.NoError(t, err)
	chat, err := openai.NewOutboundTransformer("https://example.com/v1", "test")
	require.NoError(t, err)
	converted := filterResponseCustomToolMessagesForNonResponsesOutbound(request, chat.APIFormat())
	wire, err := chat.TransformRequest(t.Context(), converted)
	require.NoError(t, err)
	msgs := gjson.GetBytes(wire.Body, "messages").Array()
	require.Len(t, msgs, 6)
	require.Equal(t, "function", msgs[0].Get("tool_calls.0.type").String())
	require.Equal(t, "exec", msgs[0].Get("tool_calls.0.function.name").String())
	require.JSONEq(t, `{"input":"show(image)"}`, msgs[0].Get("tool_calls.0.function.arguments").String())
	for i, id := range []string{"screenshot", "lookup", "status"} {
		require.Equal(t, id, msgs[0].Get("tool_calls").Array()[i].Get("id").String())
		require.Equal(t, "tool", msgs[i+1].Get("role").String())
		require.Equal(t, id, msgs[i+1].Get("tool_call_id").String())
		require.Equal(t, gjson.String, msgs[i+1].Get("content").Type)
	}
	require.NotEmpty(t, msgs[1].Get("content").String())
	require.Equal(t, "before\nafter", msgs[2].Get("content").String())
	require.Equal(t, "done", msgs[3].Get("content").String())
	require.Equal(t, "user", msgs[4].Get("role").String())
	parts := msgs[4].Get("content").Array()
	require.Len(t, parts, 5)
	require.Contains(t, parts[0].Get("text").String(), "screenshot")
	require.Equal(t, "data:image/png;base64,AAAA", parts[1].Get("image_url.url").String())
	require.Equal(t, "high", parts[1].Get("image_url.detail").String())
	require.Contains(t, parts[2].Get("text").String(), "lookup")
	require.Equal(t, "https://example.com/a.png", parts[3].Get("image_url.url").String())
	require.Equal(t, "https://example.com/b.png", parts[4].Get("image_url.url").String())
	require.Equal(t, "compare", msgs[5].Get("content").String())

	// A retry on a native Responses channel still needs the original call types and images.
	native, err := responses.NewOutboundTransformer("https://example.com/v1", "test")
	require.NoError(t, err)
	retry, err := native.TransformRequest(t.Context(), request)
	require.NoError(t, err)
	items := gjson.GetBytes(retry.Body, "input").Array()
	require.Len(t, items, 7)
	require.Equal(t, "custom_tool_call", items[0].Get("type").String())
	require.Equal(t, "custom_tool_call_output", items[3].Get("type").String())
	require.Equal(t, "data:image/png;base64,AAAA", items[3].Get("output.0.image_url").String())
	require.Equal(t, "function_call_output", items[4].Get("type").String())
	require.Equal(t, "https://example.com/b.png", items[4].Get("output.2.image_url").String())
}

func TestFilterResponseCustomToolMessagesForNonResponsesOutbound(t *testing.T) {
	baseRequest := &llm.Request{
		APIFormat: llm.APIFormatOpenAIResponse,
		Messages: []llm.Message{
			{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{
					{
						ID:   "call_custom_1",
						Type: llm.ToolTypeResponsesCustomTool,
						ResponseCustomToolCall: &llm.ResponseCustomToolCall{
							CallID: "call_custom_1",
							Name:   "apply_patch",
							Input:  "*** Begin Patch\n*** End Patch\n",
						},
					},
					{
						ID:   "call_function_1",
						Type: llm.ToolTypeFunction,
						Function: llm.FunctionCall{
							Name:      "get_weather",
							Arguments: "{}",
						},
					},
				},
			},
			{
				Role:       "tool",
				ToolCallID: func() *string { v := "call_custom_1"; return &v }(),
				Content: llm.MessageContent{
					Content: func() *string { v := "custom"; return &v }(),
				},
			},
			{
				Role:       "tool",
				ToolCallID: func() *string { v := "call_function_1"; return &v }(),
				Content: llm.MessageContent{
					Content: func() *string { v := "function"; return &v }(),
				},
			},
		},
	}

	t.Run("filters when inbound is responses and outbound is not", func(t *testing.T) {
		got := filterResponseCustomToolMessagesForNonResponsesOutbound(baseRequest, llm.APIFormatOpenAIChatCompletion)
		require.NotSame(t, baseRequest, got)
		require.Len(t, got.Messages, 2)
		require.Len(t, got.Messages[0].ToolCalls, 1)
		require.Equal(t, llm.ToolTypeFunction, got.Messages[0].ToolCalls[0].Type)
		require.NotNil(t, got.Messages[1].ToolCallID)
		require.Equal(t, "call_function_1", *got.Messages[1].ToolCallID)
	})

	t.Run("does not filter when outbound is responses", func(t *testing.T) {
		got := filterResponseCustomToolMessagesForNonResponsesOutbound(baseRequest, llm.APIFormatOpenAIResponse)
		require.Same(t, baseRequest, got)
	})

	t.Run("does not filter when inbound is not responses", func(t *testing.T) {
		nonResponsesReq := *baseRequest
		nonResponsesReq.APIFormat = llm.APIFormatOpenAIChatCompletion
		got := filterResponseCustomToolMessagesForNonResponsesOutbound(&nonResponsesReq, llm.APIFormatOpenAIChatCompletion)
		require.Same(t, &nonResponsesReq, got)
	})
}

// ========== 429 Retry-After Tests ==========

func TestPersistentOutboundTransformer_CanRetry_429_WithRetryAfter(t *testing.T) {
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test-channel",
		},
		Outbound: &mockTransformer{},
	}

	t.Run("429 with Retry-After should not retry same channel", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{
					Channel: channel,
					Models:  []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}},
				},
				CurrentModelIndex: 0,
			},
		}

		// 429 error with Retry-After header
		httpErr := &httpclient.Error{
			StatusCode: http.StatusTooManyRequests,
			Headers:    http.Header{"Retry-After": []string{"30"}},
		}

		require.False(t, outbound.CanRetry(httpErr))
	})

	t.Run("429 with multiple headers including Retry-After should not retry", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{
					Channel: channel,
					Models:  []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}},
				},
				CurrentModelIndex: 0,
			},
		}

		// 429 error with multiple headers
		httpErr := &httpclient.Error{
			StatusCode: http.StatusTooManyRequests,
			Headers: http.Header{
				"Retry-After":  []string{"60"},
				"Content-Type": []string{"application/json"},
			},
		}

		require.False(t, outbound.CanRetry(httpErr))
	})
}

func TestPersistentOutboundTransformer_CanRetry_429_WithoutRetryAfter(t *testing.T) {
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test-channel",
		},
		Outbound: &mockTransformer{},
	}

	t.Run("429 without Retry-After (nil headers) should skip same-channel retry", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{
					Channel: channel,
					Models:  []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}},
				},
				CurrentModelIndex: 0,
			},
		}

		// 429 error without headers
		httpErr := &httpclient.Error{
			StatusCode: http.StatusTooManyRequests,
			Headers:    nil,
		}

		require.False(t, outbound.CanRetry(httpErr))
	})

	t.Run("429 without Retry-After (empty headers) should skip same-channel retry", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{
					Channel: channel,
					Models:  []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}},
				},
				CurrentModelIndex: 0,
			},
		}

		// 429 error with empty headers
		httpErr := &httpclient.Error{
			StatusCode: http.StatusTooManyRequests,
			Headers:    http.Header{},
		}

		require.False(t, outbound.CanRetry(httpErr))
	})

	t.Run("429 without Retry-After (headers but no Retry-After key) should skip same-channel retry", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{
					Channel: channel,
					Models:  []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}},
				},
				CurrentModelIndex: 0,
			},
		}

		// 429 error with headers but no Retry-After
		httpErr := &httpclient.Error{
			StatusCode: http.StatusTooManyRequests,
			Headers: http.Header{
				"Content-Type": []string{"application/json"},
			},
		}

		require.False(t, outbound.CanRetry(httpErr))
	})
}

func TestPersistentOutboundTransformer_CanRetry_ChannelRetryableStatusCodes(t *testing.T) {
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test-channel",
			Settings: &objects.ChannelSettings{
				RetryableStatusCodes: []int{http.StatusBadRequest, http.StatusForbidden},
			},
		},
		Outbound: &mockTransformer{},
	}

	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{
				Channel: channel,
				Models:  []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}},
			},
			CurrentModelIndex: 0,
		},
	}

	require.True(t, outbound.CanRetry(&httpclient.Error{StatusCode: http.StatusBadRequest}))
	require.True(t, outbound.CanRetry(&httpclient.Error{StatusCode: http.StatusForbidden}))
	require.False(t, outbound.CanRetry(&httpclient.Error{StatusCode: http.StatusUnauthorized}))
}

func TestPersistentOutboundTransformer_CanRetry_429_WithMultipleModels(t *testing.T) {
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test-channel",
		},
		Outbound: &mockTransformer{},
	}

	t.Run("429 with Retry-After should not retry even with multiple models", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{
					Channel: channel,
					Models: []biz.ChannelModelEntry{
						{RequestModel: "gpt-4", ActualModel: "gpt-4"},
						{RequestModel: "gpt-3.5-turbo", ActualModel: "gpt-3.5-turbo"},
					},
				},
				CurrentModelIndex: 0,
			},
		}

		// 429 error with Retry-After header
		httpErr := &httpclient.Error{
			StatusCode: http.StatusTooManyRequests,
			Headers:    http.Header{"Retry-After": []string{"30"}},
		}

		// Should skip retry even though there are more models
		require.False(t, outbound.CanRetry(httpErr))
	})
}

func TestPersistentOutboundTransformer_CanRetry_520_WithMultipleModels(t *testing.T) {
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test-channel",
		},
		Outbound: &mockTransformer{},
	}

	t.Run("520 edge error should switch channel instead of iterating models", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{
					Channel: channel,
					Models: []biz.ChannelModelEntry{
						{RequestModel: "gpt-4", ActualModel: "gpt-4"},
						{RequestModel: "gpt-3.5-turbo", ActualModel: "gpt-3.5-turbo"},
					},
				},
				CurrentModelIndex: 0,
			},
		}

		// 520 with empty body from a Cloudflare-fronted relay
		httpErr := &httpclient.Error{
			StatusCode: 520,
		}

		// Should skip same-channel model iteration so the pipeline switches
		// to the next candidate instead of grinding aliases on a dead edge.
		require.False(t, outbound.CanRetry(httpErr))
	})
}

func TestPersistentOutboundTransformer_CanRetry_402_WithMultipleModels(t *testing.T) {
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test-channel",
		},
		Outbound: &mockTransformer{},
	}

	t.Run("402 balance exhausted should switch channel instead of iterating models", func(t *testing.T) {
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{
					Channel: channel,
					Models: []biz.ChannelModelEntry{
						{RequestModel: "gpt-4", ActualModel: "gpt-4"},
						{RequestModel: "gpt-3.5-turbo", ActualModel: "gpt-3.5-turbo"},
					},
				},
				CurrentModelIndex: 0,
			},
		}

		// An exhausted account cannot serve any alias on this channel.
		httpErr := &httpclient.Error{
			StatusCode: http.StatusPaymentRequired,
		}

		// Should skip same-channel model iteration so the pipeline switches
		// to the next candidate (a backup channel with a funded account).
		require.False(t, outbound.CanRetry(httpErr))
	})
}

// A transport failure after content was delivered must keep the latency metrics that
// were already captured and persist a classified error, so operators can tell "stalled
// before the first byte" from "cut after N tokens" and the status code is not lost.
func TestOutboundPersistentStream_Close_TransportErrorKeepsMetricsAndClassifiesError(t *testing.T) {
	ctx := authz.WithTestBypass(context.Background())

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx = ent.NewContext(ctx, client)
	project := createTestProject(t, ctx, client)
	ch := createTestChannel(t, ctx, client)
	_, requestService, _, usageLogService := setupTestServices(t, client)

	req, err := client.Request.Create().
		SetProjectID(project.ID).
		SetChannelID(ch.ID).
		SetModelID("gpt-4.1").
		SetStatus(request.StatusPending).
		SetRequestBody([]byte(`{"stream":true}`)).
		Save(ctx)
	require.NoError(t, err)

	exec, err := client.RequestExecution.Create().
		SetRequestID(req.ID).
		SetProjectID(project.ID).
		SetChannelID(ch.ID).
		SetModelID("gpt-4.1").
		SetRequestBody([]byte(`{"stream":true}`)).
		SetFormat("openai/chat_completions").
		SetStatus(requestexecution.StatusPending).
		SetStream(true).
		Save(ctx)
	require.NoError(t, err)

	stream := &sliceEventStream{
		events: []*httpclient.StreamEvent{
			{Data: []byte(`{"id":"1","choices":[{"delta":{"content":"He"}}]}`)},
		},
		err: fmt.Errorf("read body: %w", io.ErrUnexpectedEOF),
	}

	start := time.Now().Add(-1500 * time.Millisecond)
	firstToken := start.Add(400 * time.Millisecond)
	perf := &biz.PerformanceRecord{StartTime: start, FirstTokenTime: &firstToken, Stream: true}
	transformer := &mockTransformer{apiFormat: llm.APIFormatOpenAIResponse}

	persistentStream := NewOutboundPersistentStream(ctx, stream, req, exec, requestService, usageLogService, transformer, perf, &PersistenceState{})
	for persistentStream.Next() {
		_ = persistentStream.Current()
	}
	require.NoError(t, persistentStream.Close())

	dbExec, err := client.RequestExecution.Get(ctx, exec.ID)
	require.NoError(t, err)
	require.Equal(t, requestexecution.StatusFailed, dbExec.Status)
	require.Contains(t, dbExec.ErrorMessage, "Upstream provider closed the connection before the response completed")
	require.Contains(t, dbExec.ErrorMessage, "unexpected EOF")
	require.NotNil(t, dbExec.ResponseStatusCode)
	require.Equal(t, http.StatusBadGateway, *dbExec.ResponseStatusCode)
	require.NotNil(t, dbExec.MetricsFirstTokenLatencyMs)
	require.Equal(t, int64(400), *dbExec.MetricsFirstTokenLatencyMs)
	require.NotNil(t, dbExec.MetricsLatencyMs)
	require.GreaterOrEqual(t, *dbExec.MetricsLatencyMs, int64(1500))
}

func TestPersistentOutboundTransformer_RetrySelectionCounts(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:retry-counts?mode=memory&_fk=0")
	defer client.Close()
	ctx := context.Background()
	service := biz.NewChannelServiceForTest(client)
	defer service.Stop()
	first := &ChannelModelsCandidate{
		Channel: &biz.Channel{Channel: &ent.Channel{ID: 1}, Outbound: &mockTransformer{}},
		Models:  []biz.ChannelModelEntry{{ActualModel: "model-a"}, {ActualModel: "model-b"}},
	}
	second := &ChannelModelsCandidate{
		Channel: &biz.Channel{Channel: &ent.Channel{ID: 2}, Outbound: &mockTransformer{}},
		Models:  []biz.ChannelModelEntry{{ActualModel: "model-c"}},
	}
	lb := NewLoadBalancer(nil, service)
	candidates := (&LoadBalancedSelector{}).sortCandidates(ctx, lb,
		[]*ChannelModelsCandidate{first, second}, &llm.Request{Model: "model"}, 2, 2, true)
	require.Same(t, first, candidates[0])
	processor := &PersistentOutboundTransformer{
		wrapped: first.Channel.Outbound,
		state: &PersistenceState{
			ChannelService: service, CurrentCandidate: first, ChannelModelsCandidates: candidates,
		},
	}
	assertCounts := func(firstCount, secondCount int64) {
		t.Helper()
		for id, want := range map[int]int64{1: firstCount, 2: secondCount} {
			metrics, err := service.GetChannelMetrics(ctx, id)
			require.NoError(t, err)
			require.Equal(t, want, metrics.RequestCount, "channel %d", id)
		}
	}
	assertCounts(1, 0)
	require.NoError(t, processor.PrepareForRetry(ctx)) // next model, same channel
	require.Equal(t, 1, processor.state.CurrentModelIndex)
	assertCounts(2, 0)
	require.NoError(t, processor.PrepareForRetry(ctx)) // same model, same channel
	assertCounts(3, 0)
	require.NoError(t, processor.NextChannel(ctx))
	assertCounts(3, 1)
	require.NoError(t, processor.PrepareForRetry(ctx))
	assertCounts(3, 2)
	require.Error(t, processor.NextChannel(ctx)) // exhausted candidates are not attempts
	assertCounts(3, 2)
}

func TestPersistentStreams_RecordOncePerAdvance(t *testing.T) {
	// Two actual events with identical content must both survive. Repeated Current
	// calls must not add records, including when the same pointer is reused.
	event := &httpclient.StreamEvent{Data: []byte(`{"choices":[{"index":0,"delta":{"content":"x"}}]}`)}
	state := &PersistenceState{}
	outbound := &OutboundPersistentStream{
		ctx: t.Context(), stream: streams.SliceStream([]*httpclient.StreamEvent{event, event}),
		state: state, terminalTracker: NewStreamTerminalTracker(1),
	}
	inbound := &InboundPersistentStream{
		ctx: t.Context(), stream: outbound,
		state: state, terminalTracker: NewStreamTerminalTracker(1),
	}
	require.Nil(t, inbound.Current())
	require.Nil(t, outbound.Current())
	for i := 1; i <= 2; i++ {
		require.True(t, inbound.Next())
		// Recording happens on advancement, even before the first Current call.
		require.Len(t, outbound.responseChunks, i)
		require.Len(t, inbound.responseChunks, i)
		for range 3 {
			require.Same(t, event, inbound.Current())
			require.Same(t, event, outbound.Current())
		}
		require.Len(t, outbound.responseChunks, i)
		require.Len(t, inbound.responseChunks, i)
	}
	require.False(t, inbound.Next())
	require.Nil(t, inbound.Current())
	require.Nil(t, outbound.Current())
}
