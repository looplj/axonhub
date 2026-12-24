package responses

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestOutboundTransformer_TransformCompactRequest(t *testing.T) {
	transformer, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ctx := context.Background()

	t.Run("valid compact request with input", func(t *testing.T) {
		llmReq := &llm.Request{
			Model:       "gpt-4o",
			RequestType: llm.RequestTypeCompact,
			Compact: &llm.CompactRequest{
				Input: []llm.Message{
					{
						Role:    "user",
						Content: llm.MessageContent{Content: lo.ToPtr("Hello")},
					},
				},
			},
		}

		httpReq, err := transformer.TransformRequest(ctx, llmReq)
		require.NoError(t, err)
		require.NotNil(t, httpReq)

		assert.Equal(t, http.MethodPost, httpReq.Method)
		assert.Contains(t, httpReq.URL, "/responses/compact")
		assert.Equal(t, string(llm.RequestTypeCompact), httpReq.RequestType)
		assert.Equal(t, string(llm.APIFormatOpenAIResponseCompact), httpReq.APIFormat)

		var payload CompactAPIRequest

		err = json.Unmarshal(httpReq.Body, &payload)
		require.NoError(t, err)
		assert.Equal(t, "gpt-4o", payload.Model)
		require.Len(t, payload.Input.Items, 1)
		assert.Equal(t, "message", payload.Input.Items[0].Type)
		assert.Equal(t, "user", payload.Input.Items[0].Role)
	})

	t.Run("valid compact request with instructions", func(t *testing.T) {
		llmReq := &llm.Request{
			Model:       "gpt-4o",
			RequestType: llm.RequestTypeCompact,
			Compact: &llm.CompactRequest{
				Instructions: "Be concise",
			},
		}

		httpReq, err := transformer.TransformRequest(ctx, llmReq)
		require.NoError(t, err)
		require.NotNil(t, httpReq)

		var payload CompactAPIRequest

		err = json.Unmarshal(httpReq.Body, &payload)
		require.NoError(t, err)
		assert.Equal(t, "gpt-4o", payload.Model)
		assert.Equal(t, "Be concise", payload.Instructions)
	})

	t.Run("compact request with all fields", func(t *testing.T) {
		llmReq := &llm.Request{
			Model:       "gpt-4o",
			RequestType: llm.RequestTypeCompact,
			Compact: &llm.CompactRequest{
				Input: []llm.Message{
					{
						Role:    "user",
						Content: llm.MessageContent{Content: lo.ToPtr("Hello")},
					},
				},
				Instructions:   "Be concise",
				PromptCacheKey: "cache_key_1",
			},
		}

		httpReq, err := transformer.TransformRequest(ctx, llmReq)
		require.NoError(t, err)
		require.NotNil(t, httpReq)

		var payload CompactAPIRequest

		err = json.Unmarshal(httpReq.Body, &payload)
		require.NoError(t, err)
		assert.Equal(t, "gpt-4o", payload.Model)
		assert.Equal(t, "Be concise", payload.Instructions)
		assert.Equal(t, "cache_key_1", payload.PromptCacheKey)
	})

	t.Run("nil compact request", func(t *testing.T) {
		llmReq := &llm.Request{
			Model:       "gpt-4o",
			RequestType: llm.RequestTypeCompact,
		}

		_, err := transformer.TransformRequest(ctx, llmReq)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "compact request is nil")
	})
}

func TestOutboundTransformer_TransformCompactRequest_AccountIdentity(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL:        "https://api.openai.com/v1",
		APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
	})
	require.NoError(t, err)

	llmReq := &llm.Request{
		Model:       "gpt-4o",
		RequestType: llm.RequestTypeCompact,
		Compact: &llm.CompactRequest{
			Instructions: "Be concise",
		},
	}

	httpReq, err := transformer.TransformRequest(context.Background(), llmReq)
	require.NoError(t, err)
	require.NotNil(t, httpReq)
	require.Nil(t, httpReq.Metadata)
}

func TestCompactTransformRequest_PreservesOfficialOptionalFields(t *testing.T) {
	inbound := NewCompactInboundTransformer()
	outbound, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	body := []byte(`{"model":"gpt-5.6","previous_response_id":"resp_123","prompt_cache_options":{"mode":"implicit","ttl":"30m"},"prompt_cache_retention":"in_memory","service_tier":"auto"}`)
	llmRequest, err := inbound.TransformRequest(t.Context(), &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    body,
	})
	require.NoError(t, err)

	outboundRequest, err := outbound.TransformRequest(t.Context(), llmRequest)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(outboundRequest.Body, "input").Exists())
	require.Equal(t, "resp_123", gjson.GetBytes(outboundRequest.Body, "previous_response_id").String())
	require.Equal(t, "implicit", gjson.GetBytes(outboundRequest.Body, "prompt_cache_options.mode").String())
	require.Equal(t, "30m", gjson.GetBytes(outboundRequest.Body, "prompt_cache_options.ttl").String())
	require.Equal(t, "in_memory", gjson.GetBytes(outboundRequest.Body, "prompt_cache_retention").String())
	require.Equal(t, "auto", gjson.GetBytes(outboundRequest.Body, "service_tier").String())
}

func TestCompactTransformRequest_PreservesRawInputItems(t *testing.T) {
	inbound := NewCompactInboundTransformer()
	outbound, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	body := []byte(`{"model":"gpt-5.6","input":[{"type":"additional_tools","id":"at_1","tools":[{"type":"custom","name":"exec","x_nested":{"enabled":true}}]},{"type":"message","role":"user","content":"Hello"}]}`)
	llmRequest, err := inbound.TransformRequest(t.Context(), &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    body,
	})
	require.NoError(t, err)

	outboundRequest, err := outbound.TransformRequest(t.Context(), llmRequest)
	require.NoError(t, err)

	var payload struct {
		Input []json.RawMessage `json:"input"`
	}
	require.NoError(t, json.Unmarshal(outboundRequest.Body, &payload))
	require.Len(t, payload.Input, 2)
	assert.Equal(t, "additional_tools", gjson.GetBytes(payload.Input[0], "type").String())
	assert.True(t, gjson.GetBytes(payload.Input[0], "tools.0.x_nested.enabled").Bool())
	assert.Equal(t, "message", gjson.GetBytes(payload.Input[1], "type").String())
}

func TestCompactTransformRequest_PreservesRawInputOrderAfterSkippedReasoning(t *testing.T) {
	inbound := NewCompactInboundTransformer()
	outbound, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	body := []byte(`{"model":"gpt-5.6","input":[{"type":"reasoning","summary":[]},{"type":"additional_tools","id":"at_1","tools":[{"type":"custom","name":"exec"}]},{"type":"message","role":"user","content":"Hello"}]}`)
	llmRequest, err := inbound.TransformRequest(t.Context(), &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    body,
	})
	require.NoError(t, err)

	outboundRequest, err := outbound.TransformRequest(t.Context(), llmRequest)
	require.NoError(t, err)

	var payload struct {
		Input []json.RawMessage `json:"input"`
	}
	require.NoError(t, json.Unmarshal(outboundRequest.Body, &payload))
	require.Len(t, payload.Input, 2)
	assert.Equal(t, "additional_tools", gjson.GetBytes(payload.Input[0], "type").String())
	assert.Equal(t, "message", gjson.GetBytes(payload.Input[1], "type").String())
}

func TestCompactResponsePreservesEmptyPhasedMessage(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://example.invalid", "test-key")
	require.NoError(t, err)
	const empty = `{"id":"m1","type":"message","role":"assistant","phase":"commentary","status":"completed","content":[]}`
	decoded, err := outbound.TransformResponse(t.Context(), &httpclient.Response{
		Request:    &httpclient.Request{RequestType: string(llm.RequestTypeCompact)},
		StatusCode: http.StatusOK,
		Body: []byte(`{"object":"response.compaction","output":[` + empty + `,
			{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"unsupported"}]},
			{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"done"}]}
		]}`),
	})
	require.NoError(t, err)

	encoded, err := NewCompactInboundTransformer().TransformResponse(t.Context(), decoded)
	require.NoError(t, err)
	output := gjson.GetBytes(encoded.Body, "output").Array()
	require.Len(t, output, 2)
	require.JSONEq(t, empty, output[0].Raw)
	require.Equal(t, "final_answer", output[1].Get("phase").String())
	require.Equal(t, "done", output[1].Get("content.0.text").String())
}

func TestCompactResponseKeepsAssistantMessagesBeforeToolResult(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://example.invalid", "test-key")
	require.NoError(t, err)
	decoded, err := outbound.TransformResponse(t.Context(), &httpclient.Response{
		Request:    &httpclient.Request{RequestType: string(llm.RequestTypeCompact)},
		StatusCode: http.StatusOK,
		Body: []byte(`{"object":"response.compaction","output":[
			{"type":"reasoning","id":"rs","summary":[],"encrypted_content":"gAAAA_TEST"},
			{"type":"message","role":"assistant","id":"before","content":[{"type":"output_text","text":"first"}]},
			{"type":"function_call","call_id":"c","name":"check","arguments":"{}"},
			{"type":"message","role":"assistant","id":"after","content":[{"type":"output_text","text":"second"}]},
			{"type":"function_call_output","id":"result","call_id":"c","output":"ok"}
		]}`),
	})
	require.NoError(t, err)

	encoded, err := NewCompactInboundTransformer().TransformResponse(t.Context(), decoded)
	require.NoError(t, err)
	require.JSONEq(t, `["rs","before","after","result"]`, gjson.GetBytes(encoded.Body, "output.#.id").Raw)
}

func TestOutboundTransformer_TransformCompactResponse(t *testing.T) {
	transformer, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ctx := context.Background()

	t.Run("valid compact response", func(t *testing.T) {
		respBody := `{
			"id": "resp_001",
			"object": "response.compaction",
			"created_at": 1764967971,
			"model": "gpt-4o",
			"instructions": "Be concise",
			"output": [
				{"id":"rs_001","type":"reasoning","status":"completed","summary":[{"type":"summary_text","text":"Reasoning summary"}],"encrypted_content":"gAAAAAB..."},
				{"id":"msg_000","type":"message","status":"completed","content":[{"type":"output_text","text":"Hello"}],"role":"assistant"}
			],
			"usage": {
				"input_tokens": 139,
				"input_tokens_details": {"cached_tokens": 0},
				"output_tokens": 438,
				"output_tokens_details": {"reasoning_tokens": 64},
				"total_tokens": 577
			}
		}`

		httpResp := &httpclient.Response{
			StatusCode: http.StatusOK,
			Body:       []byte(respBody),
			Request: &httpclient.Request{
				RequestType: string(llm.RequestTypeCompact),
			},
		}

		llmResp, err := transformer.TransformResponse(ctx, httpResp)
		require.NoError(t, err)
		require.NotNil(t, llmResp)

		assert.Equal(t, llm.RequestTypeCompact, llmResp.RequestType)
		assert.Equal(t, llm.APIFormatOpenAIResponseCompact, llmResp.APIFormat)
		assert.Equal(t, "gpt-4o", llmResp.Model)
		assert.Empty(t, llmResp.Choices)

		require.NotNil(t, llmResp.Compact)
		assert.Equal(t, "resp_001", llmResp.Compact.ID)
		assert.Equal(t, int64(1764967971), llmResp.Compact.CreatedAt)
		assert.Equal(t, "response.compaction", llmResp.Compact.Object)
		assert.Equal(t, "Be concise", llmResp.Compact.Instructions)
		require.Len(t, llmResp.Compact.Output, 1)
		assert.Equal(t, "msg_000", llmResp.Compact.Output[0].ID)
		assert.Equal(t, "assistant", llmResp.Compact.Output[0].Role)
		require.NotNil(t, llmResp.Compact.Output[0].Content.Content)
		assert.Equal(t, "Hello", *llmResp.Compact.Output[0].Content.Content)
		require.NotNil(t, llmResp.Compact.Output[0].ReasoningContent)
		assert.Equal(t, "Reasoning summary", *llmResp.Compact.Output[0].ReasoningContent)
		require.NotNil(t, llmResp.Compact.Output[0].ReasoningSignature)
		assert.Equal(t, "gAAAAAB...", *llmResp.Compact.Output[0].ReasoningSignature)

		require.NotNil(t, llmResp.Usage)
		assert.Equal(t, int64(139), llmResp.Usage.PromptTokens)
		assert.Equal(t, int64(438), llmResp.Usage.CompletionTokens)
		assert.Equal(t, int64(577), llmResp.Usage.TotalTokens)
		require.NotNil(t, llmResp.Usage.CompletionTokensDetails)
		assert.Equal(t, int64(64), llmResp.Usage.CompletionTokensDetails.ReasoningTokens)
	})

	t.Run("error response", func(t *testing.T) {
		httpResp := &httpclient.Response{
			StatusCode: http.StatusBadRequest,
			Body:       []byte(`{"error":{"message":"Invalid model","type":"invalid_request_error"}}`),
			Request: &httpclient.Request{
				RequestType: string(llm.RequestTypeCompact),
			},
		}

		_, err := transformer.TransformResponse(ctx, httpResp)
		require.Error(t, err)
	})

	t.Run("empty body", func(t *testing.T) {
		httpResp := &httpclient.Response{
			StatusCode: http.StatusOK,
			Body:       []byte{},
			Request: &httpclient.Request{
				RequestType: string(llm.RequestTypeCompact),
			},
		}

		_, err := transformer.TransformResponse(ctx, httpResp)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "response body is empty")
	})
}

func TestOutboundTransformer_BuildCompactURL(t *testing.T) {
	t.Run("standard URL", func(t *testing.T) {
		transformer, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
		require.NoError(t, err)

		url := transformer.buildCompactURL()
		assert.Equal(t, "https://api.openai.com/v1/responses/compact", url)
	})

	t.Run("raw URL", func(t *testing.T) {
		transformer, err := NewOutboundTransformerWithConfig(&Config{
			BaseURL:        "https://custom-api.example.com/v1##",
			APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
		})
		require.NoError(t, err)

		// Raw URL mode returns base URL as-is (the user controls the full URL)
		url := transformer.buildCompactURL()
		assert.Equal(t, "https://custom-api.example.com/v1", url)
	})
}
