package responses

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/internal/pkg/xtest"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func TestNewOutboundTransformer(t *testing.T) {
	tests := []struct {
		name        string
		apiKey      string
		baseURL     string
		expectError bool
	}{
		{
			name:        "valid parameters",
			apiKey:      "test-api-key",
			baseURL:     "https://api.openai.com",
			expectError: false,
		},
		{
			name:        "empty api key",
			apiKey:      "",
			baseURL:     "https://api.openai.com",
			expectError: true,
		},
		{
			name:        "empty base url",
			apiKey:      "test-api-key",
			baseURL:     "",
			expectError: true,
		},
		{
			name:        "base url with trailing slash",
			apiKey:      "test-api-key",
			baseURL:     "https://api.openai.com/",
			expectError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transformer, err := NewOutboundTransformer(tt.baseURL, tt.apiKey)
			if tt.expectError {
				require.Error(t, err)
				require.Nil(t, transformer)
			} else {
				require.NoError(t, err)
				require.NotNil(t, transformer)
				require.Equal(t, tt.apiKey, transformer.config.APIKeyProvider.Get(context.Background()))
				// Base URL should be normalized with v1 version
				require.Equal(t, "https://api.openai.com/v1", transformer.config.BaseURL)
			}
		})
	}
}

func TestOutboundTransformer_TransformResponse_CanceledFinishReason(t *testing.T) {
	transformer, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	result, err := transformer.TransformResponse(context.Background(), &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       []byte(`{"id":"resp_canceled","object":"response","created_at":1700000000,"status":"canceled","model":"gpt-5","output":[]}`),
	})
	require.NoError(t, err)
	require.Len(t, result.Choices, 1)
	require.NotNil(t, result.Choices[0].FinishReason)
	require.Equal(t, "cancelled", *result.Choices[0].FinishReason)
}

func TestOutboundTransformer_TransformResponse_IncompleteFinishReason(t *testing.T) {
	tests := []struct {
		name     string
		details  string
		expected string
	}{
		{name: "content_filter reason", details: `,"incomplete_details":{"reason":"content_filter"}`, expected: "content_filter"},
		{name: "max_output_tokens reason", details: `,"incomplete_details":{"reason":"max_output_tokens"}`, expected: "length"},
		{name: "no details", details: ``, expected: "length"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transformer, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
			require.NoError(t, err)

			result, err := transformer.TransformResponse(context.Background(), &httpclient.Response{
				StatusCode: http.StatusOK,
				Body:       []byte(`{"id":"resp_incomplete","object":"response","created_at":1700000000,"status":"incomplete","model":"gpt-5","output":[]` + tt.details + `}`),
			})
			require.NoError(t, err)
			require.Len(t, result.Choices, 1)
			require.NotNil(t, result.Choices[0].FinishReason)
			require.Equal(t, tt.expected, *result.Choices[0].FinishReason)
		})
	}
}

func TestOutboundTransformer_TransformResponse_ResponseFailedError(t *testing.T) {
	transformer, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	tests := []struct {
		name           string
		body           string
		wantStatus     int
		wantDetail     llm.ErrorDetail
		wantEmptyCause bool
	}{
		{
			name:           "code-less error without id or model is allowed",
			body:           `{"object":"response","status":"failed","error":{"type":"server_error","message":"provider failed"}}`,
			wantStatus:     http.StatusBadGateway,
			wantDetail:     llm.ErrorDetail{Type: "server_error", Message: "provider failed"},
			wantEmptyCause: false,
		},
		{
			name:           "error without id or model maps code",
			body:           `{"object":"response","status":"failed","error":{"code":"server_is_overloaded","type":"server_error","message":"server overloaded"}}`,
			wantStatus:     http.StatusBadGateway,
			wantDetail:     llm.ErrorDetail{Code: "server_is_overloaded", Type: "server_error", Message: "server overloaded"},
			wantEmptyCause: true,
		},
		{
			name:           "failed response maps code, message, type and param",
			body:           `{"id":"resp_failed","model":"gpt-5","status":"failed","output":[],"error":{"code":"server_is_overloaded","type":"server_error","message":"server overloaded","param":"model"}}`,
			wantStatus:     http.StatusBadGateway,
			wantDetail:     llm.ErrorDetail{Code: "server_is_overloaded", Type: "server_error", Message: "server overloaded", Param: "model"},
			wantEmptyCause: true,
		},
		{
			name:           "client error code keeps its own classification",
			body:           `{"id":"resp_failed","model":"gpt-5","status":"failed","output":[],"error":{"code":"context_length_exceeded","type":"invalid_request_error","message":"context too long"}}`,
			wantStatus:     http.StatusBadGateway,
			wantDetail:     llm.ErrorDetail{Code: "context_length_exceeded", Type: "invalid_request_error", Message: "context too long"},
			wantEmptyCause: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := transformer.TransformResponse(context.Background(), &httpclient.Response{
				StatusCode: http.StatusOK,
				Body:       []byte(tt.body),
			})
			require.NoError(t, err)
			require.NotNil(t, result.Error)
			require.Equal(t, tt.wantStatus, result.Error.StatusCode)
			require.Equal(t, tt.wantDetail, result.Error.Detail)
			require.Equal(t, tt.wantEmptyCause, errors.Is(result.Error, llm.ErrEmptyResponse))
			require.Len(t, result.Choices, 1)
			require.NotNil(t, result.Choices[0].FinishReason)
			require.Equal(t, "error", *result.Choices[0].FinishReason)
		})
	}
}

func TestOutboundTransformer_TransformResponse_AbnormalStatusWithToolCall(t *testing.T) {
	const toolItem = `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{\"city\":"}`

	tests := []struct {
		name     string
		status   string
		details  string
		expected string
	}{
		{name: "incomplete", status: "incomplete", details: `,"incomplete_details":{"reason":"max_output_tokens"}`, expected: "length"},
		{name: "content_filter", status: "incomplete", details: `,"incomplete_details":{"reason":"content_filter"}`, expected: "content_filter"},
		{name: "failed", status: "failed", expected: "error"},
		{name: "canceled", status: "canceled", expected: "cancelled"},
		{name: "completed", status: "completed", expected: "tool_calls"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transformer, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
			require.NoError(t, err)

			result, err := transformer.TransformResponse(context.Background(), &httpclient.Response{
				StatusCode: http.StatusOK,
				Body:       []byte(`{"id":"resp_x","object":"response","created_at":1700000000,"status":"` + tt.status + `","model":"gpt-5","output":[` + toolItem + `]` + tt.details + `}`),
			})
			require.NoError(t, err)
			require.Len(t, result.Choices, 1)
			require.NotNil(t, result.Choices[0].FinishReason)
			require.Equal(t, tt.expected, *result.Choices[0].FinishReason)
		})
	}
}

func TestOutboundTransformer_buildFullRequestURL(t *testing.T) {
	tests := []struct {
		name     string
		baseURL  string
		rawURL   bool
		expected string
	}{
		{
			name:     "no v1 prefix",
			baseURL:  "https://api.openai.com",
			rawURL:   false,
			expected: "https://api.openai.com/v1/responses",
		},
		{
			name:     "with v1 suffix",
			baseURL:  "https://api.openai.com/v1",
			rawURL:   false,
			expected: "https://api.openai.com/v1/responses",
		},
		{
			name:     "with v1 in path",
			baseURL:  "https://api.openai.com/v1/custom",
			rawURL:   false,
			expected: "https://api.openai.com/v1/custom/responses",
		},
		{
			name:     "raw url with # suffix",
			baseURL:  "https://api.openai.com/custom#",
			rawURL:   true,
			expected: "https://api.openai.com/custom/responses",
		},
		{
			name:     "websocket codex base with # suffix",
			baseURL:  "wss://chatgpt.com/backend-api/codex#",
			rawURL:   true,
			expected: "wss://chatgpt.com/backend-api/codex/responses",
		},
		{
			name:     "raw url with explicit config",
			baseURL:  "https://api.openai.com/custom#",
			rawURL:   true,
			expected: "https://api.openai.com/custom/responses",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				transformer *OutboundTransformer
				err         error
			)

			if tt.rawURL && strings.HasSuffix(tt.baseURL, "#") {
				transformer, err = NewOutboundTransformer(tt.baseURL, "test-key")
			} else {
				transformer, err = NewOutboundTransformerWithConfig(&Config{
					BaseURL:        tt.baseURL,
					APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
					RawURL:         tt.rawURL,
				})
			}

			require.NoError(t, err)

			url, err := transformer.buildFullRequestURL(nil)
			require.NoError(t, err)
			require.Equal(t, tt.expected, url)
		})
	}
}

func TestOutboundTransformer_APIFormat(t *testing.T) {
	transformer, _ := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.Equal(t, llm.APIFormatOpenAIResponse, transformer.APIFormat())
}

func TestOutboundTransformer_TransformRequest_AccountIdentity(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL:        "https://api.openai.com",
		APIKeyProvider: auth.NewStaticKeyProvider("test-api-key"),
	})
	require.NoError(t, err)

	req := &llm.Request{
		Model: "gpt-4o",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
		},
	}

	hreq, err := transformer.TransformRequest(context.Background(), req)
	require.NoError(t, err)
	require.Nil(t, hreq.Metadata)
}

func TestOutboundTransformer_TransformRequest_OmitsMetadataWhenEmpty(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL:        "https://api.openai.com",
		APIKeyProvider: auth.NewStaticKeyProvider(""),
	})
	require.NoError(t, err)

	req := &llm.Request{
		Model: "gpt-4o",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
		},
	}

	hreq, err := transformer.TransformRequest(context.Background(), req)
	require.NoError(t, err)
	require.Nil(t, hreq.Metadata)
}

func TestOutboundTransformer_TransformRequest_PreservesClientMetadata(t *testing.T) {
	inboundRequest := &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body: []byte(`{
			"model":"gpt-5",
			"input":"hello",
			"stream":true,
			"client_metadata":{"x-codex-turn-state":"ts-1","custom":"kept"}
		}`),
	}

	llmRequest, err := NewInboundTransformer().TransformRequest(t.Context(), inboundRequest)
	require.NoError(t, err)
	llmRequest.RawRequest = inboundRequest

	outbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)
	outboundRequest, err := outbound.TransformRequest(t.Context(), llmRequest)
	require.NoError(t, err)

	var body map[string]any
	require.NoError(t, json.Unmarshal(outboundRequest.Body, &body))
	metadata, ok := body["client_metadata"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "ts-1", metadata["x-codex-turn-state"])
	require.Equal(t, "kept", metadata["custom"])
}

func TestOutboundTransformer_TransformRequest_WebSearchRequiredToolChoice(t *testing.T) {
	transformer, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	req := &llm.Request{
		Model: "gpt-4o-search-preview",
		Messages: []llm.Message{{
			Role: "user",
			Content: llm.MessageContent{
				Content: lo.ToPtr("latest ai news"),
			},
		}},
		Tools: []llm.Tool{{
			Type: llm.ToolTypeWebSearch,
		}},
		ToolChoice: &llm.ToolChoice{
			ToolChoice: lo.ToPtr("required"),
		},
	}

	hreq, err := transformer.TransformRequest(context.Background(), req)
	require.NoError(t, err)

	var payload map[string]any
	err = json.Unmarshal(hreq.Body, &payload)
	require.NoError(t, err)
	require.Equal(t, "required", payload["tool_choice"])
}

func TestOutboundTransformer_TransformRequest_ImageGenerationToolChoice(t *testing.T) {
	transformer, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	req := &llm.Request{
		Model:     "gpt-5.5",
		APIFormat: llm.APIFormatOpenAIResponse,
		Messages: []llm.Message{{
			Role: "user",
			Content: llm.MessageContent{
				Content: lo.ToPtr("Generate an image."),
			},
		}},
		Tools: []llm.Tool{{
			Type: llm.ToolTypeImageGeneration,
			ImageGeneration: &llm.ImageGeneration{
				Model: "gpt-image-2",
			},
		}},
		ToolChoice: &llm.ToolChoice{
			NamedToolChoice: &llm.NamedToolChoice{Type: llm.ToolTypeImageGeneration},
		},
	}

	hreq, err := transformer.TransformRequest(context.Background(), req)
	require.NoError(t, err)

	var payload map[string]any
	err = json.Unmarshal(hreq.Body, &payload)
	require.NoError(t, err)
	require.Equal(t, "image_generation", payload["tool_choice"].(map[string]any)["type"])
	require.NotContains(t, payload["tool_choice"].(map[string]any), "name")
	require.Equal(t, "image_generation", payload["tools"].([]any)[0].(map[string]any)["type"])
	require.Equal(t, "gpt-image-2", payload["tools"].([]any)[0].(map[string]any)["model"])
}

func TestResponsesImageWithoutNativeEndpointReturnsConfigurationError(t *testing.T) {
	// Given: an Images request sent to the generic Responses outbound.
	responsesOutbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	// When: the outbound transformer is asked to build a provider request.
	_, err = responsesOutbound.TransformRequest(context.Background(), &llm.Request{
		Model:       "gpt-image-2",
		RequestType: llm.RequestTypeImage,
		APIFormat:   llm.APIFormatOpenAIImageGeneration,
		Image:       &llm.ImageRequest{Prompt: "draw a square"},
	})

	// Then: Images must be routed to an explicit native Images endpoint.
	require.Error(t, err)
	require.Contains(t, err.Error(), "native Images endpoint")
}

func TestOutboundTransformer_TransformRequest_ReplaysProviderRawToolsAndToolChoice(t *testing.T) {
	inbound := NewInboundTransformer()
	inboundReq := &httpclient.Request{
		Body: []byte(`{
			"model": "gpt-4o",
			"input": "Search and run shell.",
			"tools": [
				{
					"type": "tool_search",
					"name": "search_docs",
					"namespace": "docs"
				},
				{
					"type": "function",
					"name": "get_weather",
					"parameters": {"type": "object", "properties": {}}
				}
			],
			"tool_choice": {
				"type": "tool_search",
				"tools": [
					{"type": "tool_search", "name": "search_docs"}
				]
			}
		}`),
	}

	llmReq, err := inbound.TransformRequest(context.Background(), inboundReq)
	require.NoError(t, err)
	llmReq.Model = "mapped-model"

	outbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	httpReq, err := outbound.TransformRequest(context.Background(), llmReq)
	require.NoError(t, err)

	var payload map[string]any
	err = json.Unmarshal(httpReq.Body, &payload)
	require.NoError(t, err)
	require.Equal(t, "mapped-model", payload["model"])

	tools, ok := payload["tools"].([]any)
	require.True(t, ok)
	require.Len(t, tools, 2)
	rawTool, ok := tools[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "tool_search", rawTool["type"])
	require.Equal(t, "docs", rawTool["namespace"])

	toolChoice, ok := payload["tool_choice"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "tool_search", toolChoice["type"])
	require.Len(t, toolChoice["tools"], 1)
}

func TestOutboundTransformer_TransformRequest_ReplaysNamespaceTool(t *testing.T) {
	inbound := NewInboundTransformer()
	inboundReq := &httpclient.Request{
		Body: []byte(`{
			"model": "gpt-4o",
			"input": "List the projects.",
			"tools": [
				{
					"type": "namespace",
					"name": "mcp__codebase_memory_mcp",
					"tools": [
						{"type": "function", "name": "list_projects", "parameters": {"type": "object"}},
						{"type": "function", "name": "get_project", "parameters": {"type": "object"}}
					]
				},
				{"type": "function", "name": "get_weather", "parameters": {"type": "object"}}
			]
		}`),
	}

	llmReq, err := inbound.TransformRequest(context.Background(), inboundReq)
	require.NoError(t, err)
	require.Len(t, llmReq.Tools, 3)

	outbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	httpReq, err := outbound.TransformRequest(context.Background(), llmReq)
	require.NoError(t, err)

	var payload map[string]any
	err = json.Unmarshal(httpReq.Body, &payload)
	require.NoError(t, err)

	tools, ok := payload["tools"].([]any)
	require.True(t, ok)
	require.Len(t, tools, 2)
	namespaceTool, ok := tools[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "namespace", namespaceTool["type"])
	require.Equal(t, "mcp__codebase_memory_mcp", namespaceTool["name"])
	require.Len(t, namespaceTool["tools"], 2)

	functionTool, ok := tools[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "get_weather", functionTool["name"])
}

func TestOutboundTransformer_TransformRequest_ReplaysProviderRawInputItems(t *testing.T) {
	inbound := NewInboundTransformer()
	inboundReq := &httpclient.Request{
		Body: []byte(`{
			"model": "gpt-4o",
			"input": [
				{
					"type": "tool_search_call",
					"call_id": "call_search",
					"status": "completed",
					"arguments": {"query":"image generation","limit":10}
				},
				{
					"type": "message",
					"role": "user",
					"content": [{"type":"input_text","text":"hello"}]
				}
			]
		}`),
	}

	llmReq, err := inbound.TransformRequest(context.Background(), inboundReq)
	require.NoError(t, err)

	outbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	httpReq, err := outbound.TransformRequest(context.Background(), llmReq)
	require.NoError(t, err)

	var payload map[string]any
	err = json.Unmarshal(httpReq.Body, &payload)
	require.NoError(t, err)

	input, ok := payload["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 2)

	rawItem, ok := input[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "tool_search_call", rawItem["type"])
	arguments, ok := rawItem["arguments"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "image generation", arguments["query"])
	require.Equal(t, float64(10), arguments["limit"])

	message, ok := input[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "message", message["type"])
}

// The json_object reminder is prepended after the raw-only items are merged
// back into the structured input. A fragment kept at original index 1 must
// land after the structured item from original index 0 and before the one
// from index 2, with the reminder first — the pre-fix merge shifted the
// structured cursor by one and placed the fragment before its prompt.
func TestOutboundTransformer_TransformRequest_JSONObjectReminderKeepsRawInputOrder(t *testing.T) {
	inbound := NewInboundTransformer()
	inboundReq := &httpclient.Request{
		Body: []byte(`{
			"model": "gpt-4o",
			"input": [
				{
					"type": "message",
					"role": "user",
					"content": [{"type":"input_text","text":"What images can you generate?"}]
				},
				{
					"type": "tool_search_call",
					"call_id": "call_search",
					"status": "completed",
					"arguments": {"query":"image generation","limit":10}
				},
				{
					"type": "message",
					"role": "assistant",
					"content": [{"type":"output_text","text":"Here is the JSON: {\"tool\":\"image_gen\"}"}]
				},
				{
					"type": "message",
					"role": "user",
					"content": [{"type":"input_text","text":"Use the image tool to generate a cat."}]
				}
			],
			"text": {"format": {"type": "json_object"}}
		}`),
	}

	llmReq, err := inbound.TransformRequest(context.Background(), inboundReq)
	require.NoError(t, err)

	outbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	httpReq, err := outbound.TransformRequest(context.Background(), llmReq)
	require.NoError(t, err)

	var payload map[string]any
	err = json.Unmarshal(httpReq.Body, &payload)
	require.NoError(t, err)

	input, ok := payload["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 5)

	// The reminder is the first item on every turn (WebSocket prefix stability).
	reminder, ok := input[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "message", reminder["type"])
	require.Equal(t, "developer", reminder["role"])

	// The question that prompted the search stays before the completed call.
	question, ok := input[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "user", question["role"])
	require.Contains(t, inputTextOf(t, question), "What images can you generate?")

	// The raw fragment at original index 1 lands after the structured item
	// from original index 0 and before the one from index 2.
	rawItem, ok := input[2].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "tool_search_call", rawItem["type"])

	assistant, ok := input[3].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "assistant", assistant["role"])

	lastUser, ok := input[4].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "user", lastUser["role"])
	require.Contains(t, inputTextOf(t, lastUser), "Use the image tool to generate a cat.")
}

// inputTextOf concatenates the text of every content part of a message item
// decoded as map[string]any.
func inputTextOf(t *testing.T, message map[string]any) string {
	t.Helper()

	content, ok := message["content"].([]any)
	require.True(t, ok)

	var parts []string
	for _, partValue := range content {
		part, ok := partValue.(map[string]any)
		require.True(t, ok)
		if text, ok := part["text"].(string); ok {
			parts = append(parts, text)
		}
	}

	return strings.Join(parts, "\n")
}

func TestOutboundTransformer_TransformRequest_DoesNotReplayRawToolWhenToolsChanged(t *testing.T) {
	inbound := NewInboundTransformer()
	inboundReq := &httpclient.Request{
		Body: []byte(`{
			"model": "gpt-4o",
			"input": "Search and run shell.",
			"tools": [
				{"type": "tool_search", "name": "search_docs", "namespace": "docs"},
				{"type": "function", "name": "get_weather", "parameters": {"type": "object", "properties": {}}}
			]
		}`),
	}

	llmReq, err := inbound.TransformRequest(context.Background(), inboundReq)
	require.NoError(t, err)
	llmReq.Tools = []llm.Tool{{
		Type: "function",
		Function: llm.Function{
			Name:       "different_tool",
			Parameters: json.RawMessage(`{"type":"object","properties":{}}`),
		},
	}}

	outbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	httpReq, err := outbound.TransformRequest(context.Background(), llmReq)
	require.NoError(t, err)

	var payload map[string]any
	err = json.Unmarshal(httpReq.Body, &payload)
	require.NoError(t, err)

	tools, ok := payload["tools"].([]any)
	require.True(t, ok)
	require.Len(t, tools, 1)
	tool, ok := tools[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "function", tool["type"])
	require.Equal(t, "different_tool", tool["name"])
}

func TestOutboundTransformer_TransformRequest_DropsRawToolChoiceWhenNoToolsSent(t *testing.T) {
	inbound := NewInboundTransformer()
	// A raw tool_choice must not survive when the request sends no tools:
	// providers reject tool_choice without tools.
	inboundReq := &httpclient.Request{
		Body: []byte(`{
			"model": "gpt-4o",
			"input": "Search the docs.",
			"tool_choice": {"type": "tool_search", "tools": [{"type": "tool_search", "name": "search_docs"}]}
		}`),
	}

	llmReq, err := inbound.TransformRequest(context.Background(), inboundReq)
	require.NoError(t, err)

	outbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	httpReq, err := outbound.TransformRequest(context.Background(), llmReq)
	require.NoError(t, err)

	var payload map[string]any
	err = json.Unmarshal(httpReq.Body, &payload)
	require.NoError(t, err)
	require.NotContains(t, payload, "tool_choice")
}

func TestOutboundTransformer_TransformRequest_KeepsToolChoiceWhenRawToolsAreRestored(t *testing.T) {
	inbound := NewInboundTransformer()
	// These tools are rebuilt from the raw fragments, so the marshaled body
	// still carries tools. The tool choice must survive that restore.
	inboundReq := &httpclient.Request{
		Body: []byte(`{
			"model": "gpt-4o",
			"input": "Search the docs.",
			"tools": [{"type": "tool_search", "name": "search_docs"}],
			"tool_choice": "auto"
		}`),
	}

	llmReq, err := inbound.TransformRequest(context.Background(), inboundReq)
	require.NoError(t, err)

	outbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	httpReq, err := outbound.TransformRequest(context.Background(), llmReq)
	require.NoError(t, err)

	var payload map[string]json.RawMessage
	err = json.Unmarshal(httpReq.Body, &payload)
	require.NoError(t, err)
	require.NotEmpty(t, payload["tools"])
	require.JSONEq(t, `"auto"`, string(payload["tool_choice"]))
}

func TestOutboundTransformer_TransformRequest_ReplaysRawToolChoiceWhenToolsSent(t *testing.T) {
	inbound := NewInboundTransformer()
	inboundReq := &httpclient.Request{
		Body: []byte(`{
			"model": "gpt-4o",
			"input": "Search the docs.",
			"tools": [{"type": "tool_search", "name": "search_docs"}],
			"tool_choice": {"type": "tool_search", "tools": [{"type": "tool_search", "name": "search_docs"}]}
		}`),
	}

	llmReq, err := inbound.TransformRequest(context.Background(), inboundReq)
	require.NoError(t, err)

	outbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	httpReq, err := outbound.TransformRequest(context.Background(), llmReq)
	require.NoError(t, err)

	var payload map[string]json.RawMessage
	err = json.Unmarshal(httpReq.Body, &payload)
	require.NoError(t, err)
	require.JSONEq(t,
		`{"type": "tool_search", "tools": [{"type": "tool_search", "name": "search_docs"}]}`,
		string(payload["tool_choice"]))
}

func TestProviderExtensions_NotSerializedWithLLMRequest(t *testing.T) {
	req := &llm.Request{
		Model: "gpt-4o",
		Messages: []llm.Message{{
			Role:    "user",
			Content: llm.MessageContent{Content: lo.ToPtr("hi")},
		}},
		ProviderExtensions: &llm.ProviderExtensions{
			OpenAIResponses: &llm.OpenAIResponsesProviderExtensions{
				Request: &llm.OpenAIResponsesRequestExtensions{
					RawTools: []llm.OpenAIResponsesRawFragment{{
						Type: "tool_search",
						Raw:  json.RawMessage(`{"secret":"raw prompt"}`),
					}},
					RawToolChoice: json.RawMessage(`{"secret":"raw choice"}`),
				},
			},
		},
	}

	data, err := json.Marshal(req)
	require.NoError(t, err)
	require.NotContains(t, string(data), "raw prompt")
	require.NotContains(t, string(data), "raw choice")
	require.NotContains(t, string(data), "provider_extensions")
}

func TestOutboundTransformer_TransformRequest(t *testing.T) {
	transformer, _ := NewOutboundTransformer("https://api.openai.com", "test-api-key")

	tests := []struct {
		name        string
		chatReq     *llm.Request
		expectError bool
		validate    func(t *testing.T, result *httpclient.Request, chatReq *llm.Request)
	}{
		{
			name:        "nil request",
			chatReq:     nil,
			expectError: true,
		},
		{
			name: "simple text request",
			chatReq: &llm.Request{
				Model: "gpt-4o",
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello, world!"),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				require.Equal(t, http.MethodPost, result.Method)
				require.Equal(t, "https://api.openai.com/v1/responses", result.URL)
				require.Equal(t, "application/json", result.Headers.Get("Content-Type"))
				require.Equal(t, "application/json", result.Headers.Get("Accept"))
				require.NotNil(t, result.Auth)
				require.Equal(t, "bearer", result.Auth.Type)
				require.Equal(t, "test-api-key", result.Auth.APIKey)

				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.Equal(t, chatReq.Model, req.Model)
				require.Equal(t, chatReq.Messages[0].Content.Content, req.Input.Text)
			},
		},
		{
			name: "request with system message",
			chatReq: &llm.Request{
				Model: "gpt-4o",
				Messages: []llm.Message{
					{
						Role: "system",
						Content: llm.MessageContent{
							Content: lo.ToPtr("You are a helpful assistant."),
						},
					},
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello!"),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.Equal(t, "You are a helpful assistant.", req.Instructions)
			},
		},
		{
			name: "request with multimodal content",
			chatReq: &llm.Request{
				Model: "gpt-4o",
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							MultipleContent: []llm.MessageContentPart{
								{
									Type: "text",
									Text: lo.ToPtr("What's in this image?"),
								},
								{
									Type: "image_url",
									ImageURL: &llm.ImageURL{
										URL: "data:image/jpeg;base64,/9j/4AAQSkZJRg...",
									},
								},
							},
						},
					},
				},
			},
			expectError: false,
		},
		{
			name: "request with image generation tool",
			chatReq: &llm.Request{
				Model: "gpt-4o",
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Generate an image of a cat"),
						},
					},
				},
				Tools: []llm.Tool{
					{
						Type: llm.ToolTypeImageGeneration,
						ImageGeneration: &llm.ImageGeneration{
							Quality:           "high",
							Size:              "1024x1024",
							OutputFormat:      "png",
							OutputCompression: func() *int64 { v := int64(80); return &v }(),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.Len(t, req.Tools, 1)
				require.Equal(t, llm.ToolTypeImageGeneration, req.Tools[0].Type)
				require.Equal(t, "high", req.Tools[0].Quality)
				require.Equal(t, "1024x1024", req.Tools[0].Size)
				require.Equal(t, "png", req.Tools[0].OutputFormat)
				require.Equal(t, int64(80), *req.Tools[0].OutputCompression)
			},
		},
		{
			name: "request with web search tool",
			chatReq: &llm.Request{
				Model: "gpt-4o-search-preview",
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("latest ai news"),
						},
					},
				},
				Tools: []llm.Tool{
					{
						Type: llm.ToolTypeWebSearch,
						WebSearch: &llm.WebSearch{
							AllowedDomains: []string{"openai.com"},
							UserLocation: llm.WebSearchToolUserLocation{
								Type:    "approximate",
								Country: "US",
							},
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.Equal(t, []Tool{
					{
						Type: "web_search",
						Filters: &WebSearchFilters{
							AllowedDomains: []string{"openai.com"},
						},
						UserLocation: &WebSearchUserLocation{
							Type:    "approximate",
							Country: "US",
						},
					},
				}, req.Tools)
			},
		},
		{
			name: "request with google search tool maps to web_search",
			chatReq: &llm.Request{
				Model: "gpt-5.4",
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Search the web for the latest AI announcement."),
						},
					},
				},
				Tools: []llm.Tool{{
					Type: llm.ToolTypeGoogleSearch,
					Google: &llm.GoogleTools{
						Search: &llm.GoogleSearch{},
					},
				}},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var raw map[string]any

				err := json.Unmarshal(result.Body, &raw)
				require.NoError(t, err)

				tools, ok := raw["tools"].([]any)
				require.True(t, ok)
				require.Len(t, tools, 1)

				tool, ok := tools[0].(map[string]any)
				require.True(t, ok)
				require.Equal(t, llm.ToolTypeWebSearch, tool["type"])
			},
		},
		{
			name: "request with unsupported tool type is skipped",
			chatReq: &llm.Request{
				Model: "gpt-4o",
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
				Tools: []llm.Tool{
					{
						Type: "unsupported_tool",
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				// Unsupported tools should be skipped
				require.Len(t, req.Tools, 0)
			},
		},
		{
			name: "request with function tool",
			chatReq: &llm.Request{
				Model: "gpt-4o",
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("What's the weather?"),
						},
					},
				},
				Tools: []llm.Tool{
					{
						Type: "function",
						Function: llm.Function{
							Name:        "get_weather",
							Description: "Get weather information",
							Parameters:  []byte(`{"type":"object","properties":{"location":{"type":"string"}}}`),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.Len(t, req.Tools, 1)
				require.Equal(t, "function", req.Tools[0].Type)
				require.Equal(t, "get_weather", req.Tools[0].Name)
				require.Equal(t, "Get weather information", req.Tools[0].Description)
			},
		},
		{
			name: "request with zero-arg function tool normalizes empty object schema",
			chatReq: &llm.Request{
				Model: "gpt-4o",
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Run the tool"),
						},
					},
				},
				Tools: []llm.Tool{
					{
						Type: "function",
						Function: llm.Function{
							Name:        "ping",
							Description: "Ping tool",
							Parameters:  []byte(`{"type":"object"}`),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.Len(t, req.Tools, 1)
				require.Equal(t, "object", req.Tools[0].Parameters["type"])
				require.Equal(t, map[string]any{}, req.Tools[0].Parameters["properties"])
			},
		},
		{
			name: "request with reasoning effort and budget - effort takes priority",
			chatReq: &llm.Request{
				Model:           "o3",
				ReasoningEffort: "high",
				ReasoningBudget: lo.ToPtr(int64(5000)),
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Solve this problem"),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.NotNil(t, req.Reasoning)
				require.Equal(t, "high", req.Reasoning.Effort)
				// MaxTokens should be nil when effort is specified (priority rule)
				require.Nil(t, req.Reasoning.MaxTokens)
			},
		},
		{
			name: "request with reasoning effort only",
			chatReq: &llm.Request{
				Model:           "o3",
				ReasoningEffort: "medium",
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Solve this problem"),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.NotNil(t, req.Reasoning)
				require.Equal(t, "medium", req.Reasoning.Effort)
				require.Nil(t, req.Reasoning.MaxTokens)
			},
		},
		{
			name: "request with reasoning budget only",
			chatReq: &llm.Request{
				Model:           "o3",
				ReasoningBudget: lo.ToPtr(int64(3000)),
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Solve this problem"),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.NotNil(t, req.Reasoning)
				require.Empty(t, req.Reasoning.Effort)
				require.NotNil(t, req.Reasoning.MaxTokens)
				require.Equal(t, int64(3000), *req.Reasoning.MaxTokens)
			},
		},
		{
			name: "request with tool choice auto",
			chatReq: &llm.Request{
				Model: "gpt-4o",
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
				Tools: []llm.Tool{
					{
						Type: "function",
						Function: llm.Function{
							Name:       "lookup",
							Parameters: json.RawMessage(`{"type":"object","properties":{}}`),
						},
					},
				},
				ToolChoice: &llm.ToolChoice{
					ToolChoice: lo.ToPtr("auto"),
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.NotNil(t, req.ToolChoice)
				require.NotNil(t, req.ToolChoice.Mode)
				require.Equal(t, "auto", *req.ToolChoice.Mode)
			},
		},
		{
			name: "request with top_p and top_logprobs",
			chatReq: &llm.Request{
				Model:       "gpt-4o",
				TopP:        lo.ToPtr(0.9),
				TopLogprobs: lo.ToPtr(int64(5)),
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.NotNil(t, req.TopP)
				require.Equal(t, 0.9, *req.TopP)
				require.NotNil(t, req.TopLogprobs)
				require.Equal(t, int64(5), *req.TopLogprobs)
			},
		},
		{
			name: "request with streaming enabled",
			chatReq: &llm.Request{
				Model:  "gpt-4o",
				Stream: func() *bool { v := true; return &v }(),
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.NotNil(t, req.Stream)
				require.True(t, *req.Stream)
			},
		},
		{
			name: "request with parallel tool calls",
			chatReq: &llm.Request{
				Model:             "gpt-4o",
				ParallelToolCalls: lo.ToPtr(false),
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
				Tools: []llm.Tool{
					{
						Type: "function",
						Function: llm.Function{
							Name:        "test_function",
							Description: "Test function",
							Parameters:  []byte(`{"type":"object","properties":{}}`),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.NotNil(t, req.ParallelToolCalls)
				require.False(t, *req.ParallelToolCalls)
			},
		},
		{
			name: "request with parallel tool calls but no tools",
			chatReq: &llm.Request{
				Model:             "gpt-4o",
				ParallelToolCalls: lo.ToPtr(true),
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
				// No tools provided
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.Nil(t, req.ParallelToolCalls, "ParallelToolCalls should be nil when no tools are provided")
			},
		},
		{
			name: "request with tool choice but no tools",
			chatReq: &llm.Request{
				Model: "gpt-4o",
				Messages: []llm.Message{
					{
						Role:    "user",
						Content: llm.MessageContent{Content: lo.ToPtr("Hello")},
					},
				},
				ToolChoice: &llm.ToolChoice{ToolChoice: lo.ToPtr("auto")},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.Nil(t, req.ToolChoice, "ToolChoice should be dropped when no tools are provided")
				require.NotContains(t, string(result.Body), "tool_choice")
			},
		},
		{
			name: "request with tool choice and tools",
			chatReq: &llm.Request{
				Model: "gpt-4o",
				Messages: []llm.Message{
					{
						Role:    "user",
						Content: llm.MessageContent{Content: lo.ToPtr("Hello")},
					},
				},
				Tools: []llm.Tool{
					{
						Type: "function",
						Function: llm.Function{
							Name:       "lookup",
							Parameters: json.RawMessage(`{"type":"object","properties":{}}`),
						},
					},
				},
				ToolChoice: &llm.ToolChoice{ToolChoice: lo.ToPtr("required")},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.NotNil(t, req.ToolChoice)
				require.NotNil(t, req.ToolChoice.Mode)
				require.Equal(t, "required", *req.ToolChoice.Mode)
			},
		},
		{
			name: "request with text options",
			chatReq: &llm.Request{
				Model: "gpt-4o",
				ResponseFormat: &llm.ResponseFormat{
					Type: "json_object",
				},
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: func() *string { s := "Return JSON"; return &s }(),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.NotNil(t, req.Text)
			},
		},
		{
			name: "request with include field",
			chatReq: &llm.Request{
				Model: "gpt-4o",
				TransformerMetadata: map[string]any{
					"include": []string{"file_search_call.results", "reasoning.encrypted_content"},
				},
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.NotNil(t, req.Include)
				require.Equal(t, []string{"file_search_call.results", "reasoning.encrypted_content"}, req.Include)
			},
		},
		{
			name: "request with previous_response_id",
			chatReq: &llm.Request{
				Model:              "gpt-5.4",
				PreviousResponseID: lo.ToPtr("resp_prev_123"),
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Continue"),
						},
					},
				},
			},
			expectError: false,
			validate: func(t *testing.T, result *httpclient.Request, chatReq *llm.Request) {
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)
				require.NotNil(t, req.PreviousResponseID)
				require.Equal(t, "resp_prev_123", *req.PreviousResponseID)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := transformer.TransformRequest(context.Background(), tt.chatReq)

			if tt.expectError {
				require.Error(t, err)
				require.Nil(t, result)
			} else {
				require.NoError(t, err)
				require.NotNil(t, result)

				if tt.validate != nil {
					tt.validate(t, result, tt.chatReq)
				}
			}
		})
	}
}

// TestOutboundTransformer_TransformRequest_JSONObjectKeywordAfterInstructions
// pins issue #3004: the system message moves to instructions, so a Chat
// Completions request whose only "json" mention lives there must still reach
// the upstream with the keyword somewhere in input.
func TestOutboundTransformer_TransformRequest_JSONObjectKeywordAfterInstructions(t *testing.T) {
	transformer, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	buildRequest := func(userContent string) *llm.Request {
		return &llm.Request{
			Model:          "gpt-5.4",
			ResponseFormat: &llm.ResponseFormat{Type: "json_object"},
			Messages: []llm.Message{
				{
					Role:    "system",
					Content: llm.MessageContent{Content: lo.ToPtr("Return a json object describing the person.")},
				},
				{
					Role:    "user",
					Content: llm.MessageContent{Content: lo.ToPtr(userContent)},
				},
			},
		}
	}

	t.Run("keyword only in the system message", func(t *testing.T) {
		result, err := transformer.TransformRequest(context.Background(), buildRequest("Ada Lovelace, 36"))
		require.NoError(t, err)

		var payload Request

		require.NoError(t, json.Unmarshal(result.Body, &payload))
		require.Equal(t, "Return a json object describing the person.", payload.Instructions)

		inputJSON, err := json.Marshal(payload.Input)
		require.NoError(t, err)
		require.Contains(t, strings.ToLower(string(inputJSON)), "json")
		require.NotContains(t, string(inputJSON), "Return a json object describing the person.")

		require.Len(t, payload.Input.Items, 2)
		require.Equal(t, "developer", payload.Input.Items[0].Role)
		require.Equal(t, "user", payload.Input.Items[1].Role)
	})

	t.Run("keyword already in the user message", func(t *testing.T) {
		result, err := transformer.TransformRequest(context.Background(), buildRequest("Extract the json fields."))
		require.NoError(t, err)

		var payload Request

		require.NoError(t, json.Unmarshal(result.Body, &payload))
		require.Len(t, payload.Input.Items, 1)
		require.Equal(t, "user", payload.Input.Items[0].Role)
	})
}

func TestOutboundTransformer_TransformRequest_UsesSharedSessionIDAsPromptCacheKeyFallback(t *testing.T) {
	transformer, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	ctx := shared.WithSessionID(context.Background(), "shared-session-123")

	req := &llm.Request{
		Model: "gpt-5.4",
		Messages: []llm.Message{
			{
				Role: "user",
				Content: llm.MessageContent{
					Content: lo.ToPtr("Hello"),
				},
			},
		},
	}

	httpReq, err := transformer.TransformRequest(ctx, req)
	require.NoError(t, err)

	var payload Request

	err = json.Unmarshal(httpReq.Body, &payload)
	require.NoError(t, err)
	require.NotNil(t, payload.PromptCacheKey)
	require.Equal(t, "shared-session-123-"+conversationAnchor(req.Messages), *payload.PromptCacheKey)
}

func TestOutboundTransformer_TransformRequest_PreservesExplicitEmptyPromptCacheKey(t *testing.T) {
	transformer, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	empty := ""
	req := &llm.Request{
		Model:          "gpt-5.4",
		PromptCacheKey: &empty,
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("Hello")}},
		},
	}

	httpReq, err := transformer.TransformRequest(shared.WithSessionID(context.Background(), "shared-session-123"), req)
	require.NoError(t, err)

	var payload Request
	require.NoError(t, json.Unmarshal(httpReq.Body, &payload))
	require.NotNil(t, payload.PromptCacheKey)
	require.Empty(t, *payload.PromptCacheKey)
}

func TestOutboundTransformer_TransformRequest_ClampsGeneratedPromptCacheKey(t *testing.T) {
	transformer, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	req := &llm.Request{
		Model: "gpt-5.4",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("Hello")}},
		},
	}
	tests := []struct {
		name      string
		sessionID string
		wantClamp bool
	}{
		{name: "fits at 64 characters", sessionID: strings.Repeat("s", 47)},
		{name: "exceeds by one character", sessionID: strings.Repeat("s", 48), wantClamp: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := shared.WithSessionID(context.Background(), tt.sessionID)
			transform := func() string {
				httpReq, err := transformer.TransformRequest(ctx, req)
				require.NoError(t, err)

				var payload Request
				require.NoError(t, json.Unmarshal(httpReq.Body, &payload))
				require.NotNil(t, payload.PromptCacheKey)
				return *payload.PromptCacheKey
			}

			got := transform()
			if tt.wantClamp {
				require.Len(t, got, 32)
				require.Regexp(t, `^[0-9a-f]{32}$`, got)
				require.Equal(t, got, transform())
				return
			}

			require.Equal(t, 64, len(got))
			require.Equal(t, tt.sessionID+"-"+conversationAnchor(req.Messages), got)
		})
	}
}

func TestOutboundTransformer_TransformRequest_ClampedKeyRetainsConversationAnchor(t *testing.T) {
	transformer, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	sessionID := strings.Repeat("long-session-", 8)
	require.Greater(t, len(sessionID), 64)
	ctx := shared.WithSessionID(context.Background(), sessionID)
	newReq := func(firstUser string, extraTurns ...llm.Message) *llm.Request {
		messages := []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("Shared instructions")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr(firstUser)}},
		}
		messages = append(messages, extraTurns...)

		return &llm.Request{Model: "gpt-5.4", Messages: messages}
	}
	cacheKey := func(req *llm.Request) string {
		httpReq, err := transformer.TransformRequest(ctx, req)
		require.NoError(t, err)

		var payload Request
		require.NoError(t, json.Unmarshal(httpReq.Body, &payload))
		require.NotNil(t, payload.PromptCacheKey)

		return *payload.PromptCacheKey
	}

	turn1 := cacheKey(newReq("task A"))
	require.Len(t, turn1, 32)
	require.Regexp(t, `^[0-9a-f]{32}$`, turn1)
	turn2 := cacheKey(newReq("task A",
		llm.Message{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("working")}},
		llm.Message{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("continue")}},
	))
	require.Equal(t, turn1, turn2)
	require.NotEqual(t, turn1, cacheKey(newReq("task B")))
}

func TestOutboundTransformer_TransformRequest_PromptCacheKeyScopedPerConversation(t *testing.T) {
	transformer, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	ctx := shared.WithSessionID(context.Background(), "shared-session-123")

	newReq := func(firstUser string, extraTurns ...llm.Message) *llm.Request {
		messages := []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("You are an agent.")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr(firstUser)}},
		}
		messages = append(messages, extraTurns...)

		return &llm.Request{Model: "gpt-5.4", Messages: messages}
	}

	cacheKey := func(req *llm.Request) string {
		httpReq, err := transformer.TransformRequest(ctx, req)
		require.NoError(t, err)

		var payload Request

		require.NoError(t, json.Unmarshal(httpReq.Body, &payload))
		require.NotNil(t, payload.PromptCacheKey)

		return *payload.PromptCacheKey
	}

	// Later turns of the same conversation keep the same cache key.
	turn1 := cacheKey(newReq("task A"))
	turn2 := cacheKey(newReq("task A",
		llm.Message{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("working")}},
		llm.Message{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("continue")}},
	))
	require.Equal(t, turn1, turn2)

	// Sibling conversations in the same session get distinct cache keys.
	require.NotEqual(t, turn1, cacheKey(newReq("task B")))

	// Client-provided keys are preserved untouched.
	explicit := newReq("task A")
	explicit.PromptCacheKey = lo.ToPtr("client-key")
	require.Equal(t, "client-key", cacheKey(explicit))

	longExplicit := newReq("task A")
	longExplicit.PromptCacheKey = lo.ToPtr(strings.Repeat("client-key-", 8))
	require.Equal(t, *longExplicit.PromptCacheKey, cacheKey(longExplicit))

	// A large shared instruction prefix must not starve the first user
	// message out of the fingerprint: sibling conversations still get
	// distinct keys.
	largeSystem := strings.Repeat("shared instructions. ", 2048)
	largeReq := func(firstUser string) *llm.Request {
		return &llm.Request{
			Model: "gpt-5.4",
			Messages: []llm.Message{
				{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr(largeSystem)}},
				{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr(firstUser)}},
			},
		}
	}
	require.NotEqual(t, cacheKey(largeReq("task A")), cacheKey(largeReq("task B")))

	// Non-text content contributes to the fingerprint: first user messages
	// that differ only by an image part get distinct keys.
	imageReq := func(imageURL string) *llm.Request {
		return &llm.Request{
			Model: "gpt-5.4",
			Messages: []llm.Message{
				{Role: "user", Content: llm.MessageContent{
					MultipleContent: []llm.MessageContentPart{
						{Type: "text", Text: lo.ToPtr("describe this image")},
						{Type: "image_url", ImageURL: &llm.ImageURL{URL: imageURL}},
					},
				}},
			},
		}
	}
	require.NotEqual(t,
		cacheKey(imageReq("https://example.com/a.png")),
		cacheKey(imageReq("https://example.com/b.png")),
	)
}

func TestOutboundTransformer_TransformResponse(t *testing.T) {
	transformer, _ := NewOutboundTransformer("https://api.openai.com", "test-api-key")

	tests := []struct {
		name        string
		httpResp    *httpclient.Response
		expectError bool
		validate    func(t *testing.T, result *llm.Response)
	}{
		{
			name:        "nil response",
			httpResp:    nil,
			expectError: true,
		},
		{
			name: "HTTP error status",
			httpResp: &httpclient.Response{
				StatusCode: http.StatusBadRequest,
				Body:       []byte(`{"error": {"message": "Bad request"}}`),
			},
			expectError: true,
		},
		{
			name: "empty response body",
			httpResp: &httpclient.Response{
				StatusCode: http.StatusOK,
				Body:       []byte{},
			},
			expectError: true,
		},
		{
			name: "invalid JSON response",
			httpResp: &httpclient.Response{
				StatusCode: http.StatusOK,
				Body:       []byte(`{invalid json}`),
			},
			expectError: true,
		},
		{
			name: "valid response with text output",
			httpResp: &httpclient.Response{
				StatusCode: http.StatusOK,
				Body: []byte(`{
					"id": "resp_123",
					"object": "response",
					"created_at": 1759161016,
					"status": "completed",
					"model": "gpt-4o",
					"output": [
						{
							"id": "msg_123",
							"type": "message",
							"status": "completed",
							"content": [
								{
									"type": "output_text",
									"text": "Hello! How can I help you?"
								}
							],
							"role": "assistant"
						}
					],
					"usage": {
						"input_tokens": 10,
						"output_tokens": 20,
						"total_tokens": 30
					}
				}`),
			},
			expectError: false,
			validate: func(t *testing.T, result *llm.Response) {
				require.Equal(t, "chat.completion", result.Object)
				require.Equal(t, "resp_123", result.ID)
				require.Equal(t, "gpt-4o", result.Model)
				require.Len(t, result.Choices, 1)
				require.Equal(t, "assistant", result.Choices[0].Message.Role)
				require.NotNil(t, result.Choices[0].Message.Content.Content)
				require.Equal(t, "Hello! How can I help you?", *result.Choices[0].Message.Content.Content)
				require.NotNil(t, result.Usage)
				require.Equal(t, int64(10), result.Usage.PromptTokens)
				require.Equal(t, int64(20), result.Usage.CompletionTokens)
				require.Equal(t, int64(30), result.Usage.TotalTokens)
			},
		},
		{
			name: "response with image generation result",
			httpResp: &httpclient.Response{
				StatusCode: http.StatusOK,
				Body: []byte(`{
					"id": "resp_456",
					"object": "response",
					"created_at": 1759161016,
					"status": "completed",
					"model": "gpt-4o",
					"output": [
						{
							"id": "img_123",
							"type": "image_generation_call",
							"status": "completed",
							"result": "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8/5+hHgAHggJ/PchI7wAAAABJRU5ErkJggg=="
						}
					]
				}`),
			},
			expectError: false,
			validate: func(t *testing.T, result *llm.Response) {
				require.Equal(t, "chat.completion", result.Object)
				require.Equal(t, "resp_456", result.ID)
				require.Len(t, result.Choices, 1)
				require.Equal(t, "assistant", result.Choices[0].Message.Role)
				require.Len(t, result.Choices[0].Message.Content.MultipleContent, 1)
				require.Equal(t, "image_url", result.Choices[0].Message.Content.MultipleContent[0].Type)
				require.NotNil(t, result.Choices[0].Message.Content.MultipleContent[0].ImageURL)
				require.Contains(t, result.Choices[0].Message.Content.MultipleContent[0].ImageURL.URL, "data:image/png;base64,")
			},
		},
		{
			name: "response with encrypted reasoning",
			httpResp: &httpclient.Response{
				StatusCode: http.StatusOK,
				Body: []byte(`{
					"id": "resp_789",
					"object": "response",
					"created_at": 1759161016,
					"status": "completed",
					"model": "gpt-4o",
					"output": [
						{
							"id": "rs_123",
							"type": "reasoning",
							"summary": [],
							"encrypted_content": "encrypted_data_here"
						}
					]
				}`),
			},
			expectError: false,
			validate: func(t *testing.T, result *llm.Response) {
				require.Len(t, result.Choices, 1)
				require.NotNil(t, result.Choices[0].Message)
				require.NotNil(t, result.Choices[0].Message.ReasoningSignature)
				require.Equal(t, "encrypted_data_here", *result.Choices[0].Message.ReasoningSignature)
			},
		},
		{
			name: "response with previous_response_id",
			httpResp: &httpclient.Response{
				StatusCode: http.StatusOK,
				Body: []byte(`{
					"id": "resp_456",
					"object": "response",
					"created_at": 1759161016,
					"status": "completed",
					"model": "gpt-5.4",
					"previous_response_id": "resp_prev_123",
					"output": [
						{
							"id": "msg_456",
							"type": "message",
							"status": "completed",
							"content": [
								{
									"type": "output_text",
									"text": "Continued response"
								}
							],
							"role": "assistant"
						}
					]
				}`),
			},
			expectError: false,
			validate: func(t *testing.T, result *llm.Response) {
				require.NotNil(t, result.PreviousResponseID)
				require.Equal(t, "resp_prev_123", *result.PreviousResponseID)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := transformer.TransformResponse(context.Background(), tt.httpResp)

			if tt.expectError {
				require.Error(t, err)
				require.Nil(t, result)
			} else {
				require.NoError(t, err)
				require.NotNil(t, result)

				if tt.validate != nil {
					tt.validate(t, result)
				}
			}
		})
	}
}

func TestOutboundTransformer_TransformRequest_WithTestData(t *testing.T) {
	tests := []struct {
		name        string
		requestFile string
		validate    func(t *testing.T, result *httpclient.Request, expectedReq *llm.Request)
	}{
		{
			name:        "image generation request transformation",
			requestFile: "image-generation.request.json",
			validate: func(t *testing.T, result *httpclient.Request, expectedReq *llm.Request) {
				// Verify basic HTTP request properties
				require.Equal(t, http.MethodPost, result.Method)
				require.Equal(t, "https://api.openai.com/v1/responses", result.URL)
				require.Equal(t, "application/json", result.Headers.Get("Content-Type"))
				require.Equal(t, "application/json", result.Headers.Get("Accept"))
				require.NotEmpty(t, result.Body)

				// Verify auth
				require.NotNil(t, result.Auth)
				require.Equal(t, "bearer", result.Auth.Type)
				require.Equal(t, "test-api-key", result.Auth.APIKey)

				// Parse the transformed request
				var req Request

				err := json.Unmarshal(result.Body, &req)
				require.NoError(t, err)

				// Verify model
				require.Equal(t, expectedReq.Model, req.Model)

				// Verify tools transformation
				if len(expectedReq.Tools) > 0 {
					require.NotNil(t, req.Tools)
					require.Len(t, req.Tools, len(expectedReq.Tools))

					for i, tool := range expectedReq.Tools {
						require.Equal(t, tool.Type, req.Tools[i].Type)

						if tool.ImageGeneration != nil {
							require.Equal(t, tool.ImageGeneration.Quality, req.Tools[i].Quality)
							require.Equal(t, tool.ImageGeneration.Size, req.Tools[i].Size)
							require.Equal(t, tool.ImageGeneration.OutputFormat, req.Tools[i].OutputFormat)
						}
					}
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Load the test request data
			var expectedReq llm.Request

			err := xtest.LoadTestData(t, tt.requestFile, &expectedReq)
			if err != nil {
				t.Skipf("Test data file %s not found, skipping test", tt.requestFile)
				return
			}

			// Create transformer
			transformer, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
			require.NoError(t, err)

			// Transform the request
			result, err := transformer.TransformRequest(context.Background(), &expectedReq)
			require.NoError(t, err)
			require.NotNil(t, result)

			// Run validation
			tt.validate(t, result, &expectedReq)
		})
	}
}

func TestOutboundTransformer_TransformResponse_WithTestData(t *testing.T) {
	transformer, _ := NewOutboundTransformer("https://api.openai.com", "test-api-key")

	tests := []struct {
		name         string
		responseFile string
		validate     func(t *testing.T, result *llm.Response)
	}{
		{
			name:         "stop response transformation",
			responseFile: "stop.response.json",
			validate: func(t *testing.T, result *llm.Response) {
				require.Equal(t, "chat.completion", result.Object)
				require.NotEmpty(t, result.ID)
				require.Equal(t, "gpt-4o", result.Model)
				require.Len(t, result.Choices, 1)
				require.Equal(t, "assistant", result.Choices[0].Message.Role)
				require.NotNil(t, result.Choices[0].Message.Content.Content)
				require.Contains(t, *result.Choices[0].Message.Content.Content, "weather")
				require.NotNil(t, result.Usage)
				require.Greater(t, result.Usage.TotalTokens, int64(0))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var responseData json.RawMessage
			// Load the test response data
			err := xtest.LoadTestData(t, tt.responseFile, &responseData)
			if err != nil {
				t.Errorf("Test data file %s not found, skipping test", tt.responseFile)
				return
			}

			// Create HTTP response
			httpResp := &httpclient.Response{
				StatusCode: http.StatusOK,
				Body:       responseData,
			}

			// Transform the response
			result, err := transformer.TransformResponse(context.Background(), httpResp)
			require.NoError(t, err)
			require.NotNil(t, result)

			// Run validation
			tt.validate(t, result)
		})
	}
}
