package cline

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
)

func newTestTransformer(t *testing.T) *OutboundTransformer {
	t.Helper()

	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL:        "https://api.cline.bot/api/v1",
		APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
	})
	require.NoError(t, err)

	clineTransformer, ok := transformer.(*OutboundTransformer)
	require.True(t, ok)

	return clineTransformer
}

func TestOutboundTransformer_TransformRequest_UsesConfiguredEndpointPath(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL:        "https://api.cline.bot/api/v1",
		EndpointPath:   "/custom/chat/completions",
		APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
	})
	require.NoError(t, err)

	content := "hello"
	req, err := transformer.TransformRequest(context.Background(), &llm.Request{
		Model: "cline-pass/deepseek-v4-flash",
		Messages: []llm.Message{{
			Role:    "user",
			Content: llm.MessageContent{Content: &content},
		}},
	})
	require.NoError(t, err)

	assert.Equal(t, http.MethodPost, req.Method)
	assert.Equal(t, "https://api.cline.bot/api/v1/custom/chat/completions", req.URL)
}

func TestOutboundTransformer_TransformRequest_IdentifiesAsClineCLI(t *testing.T) {
	transformer := newTestTransformer(t)
	content := "hello"

	for _, model := range []string{
		"cline-pass/deepseek-v4-flash",
		"cline-free/glm-5.2",
		"zai/glm-5.2",
	} {
		t.Run(model, func(t *testing.T) {
			req, err := transformer.TransformRequest(context.Background(), &llm.Request{
				Model: model,
				Messages: []llm.Message{{
					Role:    "user",
					Content: llm.MessageContent{Content: &content},
				}},
			})
			require.NoError(t, err)

			assert.Equal(t, http.MethodPost, req.Method)
			assert.Equal(t, "cline-cli", req.Headers.Get("X-Client-Type"))
			assert.Equal(t, string(llm.APIFormatOpenAIChatCompletion), req.APIFormat)

			var body struct {
				Model string `json:"model"`
			}
			require.NoError(t, json.Unmarshal(req.Body, &body))
			assert.Equal(t, model, body.Model)
		})
	}
}

func TestOutboundTransformer_TransformRequest_NormalizesOnlyRequiredEmptyContent(t *testing.T) {
	transformer := newTestTransformer(t)
	empty := ""
	whitespace := "   "

	req, err := transformer.TransformRequest(context.Background(), &llm.Request{
		Model: "cline-pass/deepseek-v4-flash",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: &empty}},
			{Role: "system"},
			{Role: "developer", Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{}}},
			{Role: "user", Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{{Type: "text", Text: &empty}}}},
			{Role: "user", Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{{Type: "text"}}}},
			{Role: "assistant", Content: llm.MessageContent{Content: &empty}},
			{Role: "tool", Content: llm.MessageContent{Content: &empty}},
			{Role: "user", Content: llm.MessageContent{Content: &whitespace}},
		},
	})
	require.NoError(t, err)

	assert.Equal(t, "cline-cli", req.Headers.Get("X-Client-Type"))

	var body struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(req.Body, &body))
	require.Len(t, body.Messages, 8)

	const emptyTextPart = `[{"type":"text","text":""}]`
	assert.JSONEq(t, emptyTextPart, string(body.Messages[0].Content))
	assert.JSONEq(t, emptyTextPart, string(body.Messages[1].Content))
	assert.JSONEq(t, emptyTextPart, string(body.Messages[2].Content))
	assert.JSONEq(t, emptyTextPart, string(body.Messages[3].Content))
	assert.JSONEq(t, emptyTextPart, string(body.Messages[4].Content))
	assert.Equal(t, `""`, string(body.Messages[5].Content))
	assert.Equal(t, `""`, string(body.Messages[6].Content))
	assert.Equal(t, `"   "`, string(body.Messages[7].Content))
}

func TestOutboundTransformer_TransformRequest_NormalizesAfterSystemMessageMerge(t *testing.T) {
	transformer := newTestTransformer(t)
	empty := ""
	sys1 := "sys1"
	sys2 := "sys2"
	rules := "rules"
	hello := "hello"
	reply := "real reply"
	done := "done"

	const emptyTextPart = `[{"type":"text","text":""}]`

	type serializedMessage struct {
		Role      string          `json:"role"`
		Content   json.RawMessage `json:"content"`
		ToolCalls []struct {
			ID string `json:"id"`
		} `json:"tool_calls"`
	}

	t.Run("multiple system messages before empty user and assistant", func(t *testing.T) {
		req, err := transformer.TransformRequest(context.Background(), &llm.Request{
			Model: "cline-pass/deepseek-v4-flash",
			Messages: []llm.Message{
				{Role: "system", Content: llm.MessageContent{Content: &sys1}},
				{Role: "system", Content: llm.MessageContent{Content: &sys2}},
				{Role: "user", Content: llm.MessageContent{Content: &empty}},
				{Role: "assistant", Content: llm.MessageContent{Content: &reply}},
			},
		})
		require.NoError(t, err)

		var body struct {
			Messages []serializedMessage `json:"messages"`
		}
		require.NoError(t, json.Unmarshal(req.Body, &body))
		require.Len(t, body.Messages, 3)

		assert.Equal(t, "system", body.Messages[0].Role)
		assert.Equal(t, `"sys1\n\nsys2"`, string(body.Messages[0].Content))
		assert.Equal(t, "user", body.Messages[1].Role)
		assert.JSONEq(t, emptyTextPart, string(body.Messages[1].Content))
		assert.Equal(t, "assistant", body.Messages[2].Role)
		assert.Equal(t, `"real reply"`, string(body.Messages[2].Content))
	})

	t.Run("multiple system messages before trailing empty user", func(t *testing.T) {
		req, err := transformer.TransformRequest(context.Background(), &llm.Request{
			Model: "cline-pass/deepseek-v4-flash",
			Messages: []llm.Message{
				{Role: "system", Content: llm.MessageContent{Content: &sys1}},
				{Role: "system", Content: llm.MessageContent{Content: &sys2}},
				{Role: "user", Content: llm.MessageContent{Content: &hello}},
				{Role: "user", Content: llm.MessageContent{Content: &empty}},
			},
		})
		require.NoError(t, err)

		var body struct {
			Messages []serializedMessage `json:"messages"`
		}
		require.NoError(t, json.Unmarshal(req.Body, &body))
		require.Len(t, body.Messages, 3)

		assert.Equal(t, "system", body.Messages[0].Role)
		assert.Equal(t, `"sys1\n\nsys2"`, string(body.Messages[0].Content))
		assert.Equal(t, "user", body.Messages[1].Role)
		assert.Equal(t, `"hello"`, string(body.Messages[1].Content))
		assert.Equal(t, "user", body.Messages[2].Role)
		assert.JSONEq(t, emptyTextPart, string(body.Messages[2].Content))
	})

	t.Run("non-leading empty system message reordered before user", func(t *testing.T) {
		req, err := transformer.TransformRequest(context.Background(), &llm.Request{
			Model: "cline-pass/deepseek-v4-flash",
			Messages: []llm.Message{
				{Role: "user", Content: llm.MessageContent{Content: &hello}},
				{Role: "system", Content: llm.MessageContent{Content: &empty}},
			},
		})
		require.NoError(t, err)

		var body struct {
			Messages []serializedMessage `json:"messages"`
		}
		require.NoError(t, json.Unmarshal(req.Body, &body))
		require.Len(t, body.Messages, 2)

		assert.Equal(t, "system", body.Messages[0].Role)
		assert.JSONEq(t, emptyTextPart, string(body.Messages[0].Content))
		assert.Equal(t, "user", body.Messages[1].Role)
		assert.Equal(t, `"hello"`, string(body.Messages[1].Content))
	})

	t.Run("empty first system message merged with non-empty system message", func(t *testing.T) {
		req, err := transformer.TransformRequest(context.Background(), &llm.Request{
			Model: "cline-pass/deepseek-v4-flash",
			Messages: []llm.Message{
				{Role: "system", Content: llm.MessageContent{Content: &empty}},
				{Role: "system", Content: llm.MessageContent{Content: &rules}},
				{Role: "user", Content: llm.MessageContent{Content: &hello}},
			},
		})
		require.NoError(t, err)

		var body struct {
			Messages []serializedMessage `json:"messages"`
		}
		require.NoError(t, json.Unmarshal(req.Body, &body))
		require.Len(t, body.Messages, 2)

		assert.Equal(t, "system", body.Messages[0].Role)
		assert.Equal(t, `"rules"`, string(body.Messages[0].Content))
		assert.Equal(t, "user", body.Messages[1].Role)
		assert.Equal(t, `"hello"`, string(body.Messages[1].Content))
	})

	t.Run("multiple empty system messages normalize merged system content", func(t *testing.T) {
		req, err := transformer.TransformRequest(context.Background(), &llm.Request{
			Model: "cline-pass/deepseek-v4-flash",
			Messages: []llm.Message{
				{Role: "system", Content: llm.MessageContent{Content: &empty}},
				{Role: "system"},
				{Role: "user", Content: llm.MessageContent{Content: &hello}},
			},
		})
		require.NoError(t, err)

		var body struct {
			Messages []serializedMessage `json:"messages"`
		}
		require.NoError(t, json.Unmarshal(req.Body, &body))
		require.Len(t, body.Messages, 2)

		assert.Equal(t, "system", body.Messages[0].Role)
		assert.JSONEq(t, emptyTextPart, string(body.Messages[0].Content))
		assert.Equal(t, "user", body.Messages[1].Role)
		assert.Equal(t, `"hello"`, string(body.Messages[1].Content))
	})

	t.Run("multi-turn tool call conversation after merged system messages", func(t *testing.T) {
		toolCallID := "call_1"
		req, err := transformer.TransformRequest(context.Background(), &llm.Request{
			Model: "cline-pass/deepseek-v4-flash",
			Messages: []llm.Message{
				{Role: "system", Content: llm.MessageContent{Content: &sys1}},
				{Role: "system", Content: llm.MessageContent{Content: &sys2}},
				{Role: "user", Content: llm.MessageContent{Content: &hello}},
				{
					Role:    "assistant",
					Content: llm.MessageContent{Content: &empty},
					ToolCalls: []llm.ToolCall{{
						ID:   toolCallID,
						Type: "function",
						Function: llm.FunctionCall{
							Name:      "get_weather",
							Arguments: `{"city":"Tokyo"}`,
						},
					}},
				},
				{Role: "tool", ToolCallID: &toolCallID, Content: llm.MessageContent{Content: &empty}},
				{Role: "user", Content: llm.MessageContent{Content: &empty}},
				{Role: "assistant", Content: llm.MessageContent{Content: &done}},
			},
		})
		require.NoError(t, err)

		var body struct {
			Messages []serializedMessage `json:"messages"`
		}
		require.NoError(t, json.Unmarshal(req.Body, &body))
		require.Len(t, body.Messages, 6)

		assert.Equal(t, "system", body.Messages[0].Role)
		assert.Equal(t, `"sys1\n\nsys2"`, string(body.Messages[0].Content))
		assert.Equal(t, "user", body.Messages[1].Role)
		assert.Equal(t, `"hello"`, string(body.Messages[1].Content))
		assert.Equal(t, "assistant", body.Messages[2].Role)
		assert.Equal(t, `""`, string(body.Messages[2].Content))
		require.Len(t, body.Messages[2].ToolCalls, 1)
		assert.Equal(t, toolCallID, body.Messages[2].ToolCalls[0].ID)
		assert.Equal(t, "tool", body.Messages[3].Role)
		assert.Equal(t, `""`, string(body.Messages[3].Content))
		assert.Equal(t, "user", body.Messages[4].Role)
		assert.JSONEq(t, emptyTextPart, string(body.Messages[4].Content))
		assert.Equal(t, "assistant", body.Messages[5].Role)
		assert.Equal(t, `"done"`, string(body.Messages[5].Content))
	})
}

func TestOutboundTransformer_TransformRequest_SkipsMessageNormalizationForNonChatRequests(t *testing.T) {
	transformer := newTestTransformer(t)
	empty := ""

	req, err := transformer.TransformRequest(context.Background(), &llm.Request{
		Model:       "text-embedding-3-small",
		RequestType: llm.RequestTypeEmbedding,
		Embedding: &llm.EmbeddingRequest{
			Input: llm.EmbeddingInput{String: "hello"},
		},
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: &empty}},
		},
	})
	require.NoError(t, err)
	assert.Empty(t, req.Headers.Get("X-Client-Type"))
	assert.Equal(t, string(llm.APIFormatOpenAIEmbedding), req.APIFormat)

	var body map[string]any
	require.NoError(t, json.Unmarshal(req.Body, &body))
	_, hasMessages := body["messages"]
	assert.False(t, hasMessages)
}

func TestOutboundTransformer_TransformRequest_PreservesMultimodalAndNormalizesDeveloperAfterMerge(t *testing.T) {
	transformer := newTestTransformer(t)
	empty := ""
	sys1 := "sys1"
	sys2 := "sys2"

	req, err := transformer.TransformRequest(context.Background(), &llm.Request{
		Model: "cline-pass/deepseek-v4-flash",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: &sys1}},
			{Role: "system", Content: llm.MessageContent{Content: &sys2}},
			{Role: "developer", Content: llm.MessageContent{Content: &empty}},
			{
				Role: "user",
				Content: llm.MessageContent{
					MultipleContent: []llm.MessageContentPart{
						{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/a.png"}},
					},
				},
			},
			{
				Role: "user",
				Content: llm.MessageContent{
					MultipleContent: []llm.MessageContentPart{
						{Type: "text", Text: &empty},
						{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/b.png"}},
					},
				},
			},
		},
	})
	require.NoError(t, err)

	var body struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(req.Body, &body))
	require.Len(t, body.Messages, 4)

	assert.Equal(t, "system", body.Messages[0].Role)
	assert.Equal(t, `"sys1\n\nsys2"`, string(body.Messages[0].Content))
	assert.Equal(t, "developer", body.Messages[1].Role)
	assert.JSONEq(t, `[{"type":"text","text":""}]`, string(body.Messages[1].Content))
	assert.Equal(t, "user", body.Messages[2].Role)
	assert.JSONEq(t, `[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]`, string(body.Messages[2].Content))
	assert.Equal(t, "user", body.Messages[3].Role)
	assert.JSONEq(t, `[{"type":"text","text":""},{"type":"image_url","image_url":{"url":"https://example.com/b.png"}}]`, string(body.Messages[3].Content))
}

func TestIsEmptyClineJSONContent(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "missing", raw: `{}`, want: true},
		{name: "null", raw: `{"content":null}`, want: true},
		{name: "empty string", raw: `{"content":""}`, want: true},
		{name: "whitespace string", raw: `{"content":"   "}`, want: false},
		{name: "empty array", raw: `{"content":[]}`, want: true},
		{name: "single empty text part", raw: `{"content":[{"type":"text","text":""}]}`, want: true},
		{name: "single missing text field", raw: `{"content":[{"type":"text"}]}`, want: true},
		{name: "single null text field", raw: `{"content":[{"type":"text","text":null}]}`, want: true},
		{name: "single non-empty text part", raw: `{"content":[{"type":"text","text":"hi"}]}`, want: false},
		{name: "single image part", raw: `{"content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}`, want: false},
		{name: "multiple empty text parts", raw: `{"content":[{"type":"text","text":""},{"type":"text","text":""}]}`, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, isEmptyClineJSONContent(gjson.Get(tc.raw, "content")))
		})
	}
}

func TestOutboundTransformer_TransformResponse_UnwrapsClineData(t *testing.T) {
	transformer := newTestTransformer(t)

	resp, err := transformer.TransformResponse(context.Background(), &httpclient.Response{
		StatusCode: http.StatusOK,
		Body: []byte(`{
			"success": true,
			"data": {
				"id": "chatcmpl-1",
				"object": "chat.completion",
				"created": 123,
				"model": "cline-pass/deepseek-v4-flash",
				"choices": [{
					"index": 0,
					"message": {
						"role": "assistant",
						"content": "ok"
					},
					"finish_reason": "stop"
				}],
				"usage": {
					"prompt_tokens": 10,
					"completion_tokens": 2,
					"total_tokens": 12
				}
			}
		}`),
	})

	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "chatcmpl-1", resp.ID)
	assert.Equal(t, "chat.completion", resp.Object)
	assert.Equal(t, int64(123), resp.Created)
	assert.Equal(t, "cline-pass/deepseek-v4-flash", resp.Model)
	require.Len(t, resp.Choices, 1)
	require.NotNil(t, resp.Choices[0].Message)
	require.NotNil(t, resp.Choices[0].Message.Content.Content)
	assert.Equal(t, "ok", *resp.Choices[0].Message.Content.Content)
	require.NotNil(t, resp.Choices[0].FinishReason)
	assert.Equal(t, "stop", *resp.Choices[0].FinishReason)
	require.NotNil(t, resp.Usage)
	assert.Equal(t, int64(10), resp.Usage.PromptTokens)
	assert.Equal(t, int64(2), resp.Usage.CompletionTokens)
	assert.Equal(t, int64(12), resp.Usage.TotalTokens)
}

func TestOutboundTransformer_TransformResponse_ReturnsClineErrorEnvelope(t *testing.T) {
	transformer := newTestTransformer(t)

	_, err := transformer.TransformResponse(context.Background(), &httpclient.Response{
		StatusCode: http.StatusOK,
		Body: []byte(`{
			"success": false,
			"error": "model not found"
		}`),
	})

	require.Error(t, err)
	var respErr *llm.ResponseError
	require.True(t, errors.As(err, &respErr))
	assert.Equal(t, http.StatusBadGateway, respErr.StatusCode)
	assert.Equal(t, "model not found", respErr.Detail.Message)
	assert.Equal(t, "api_error", respErr.Detail.Type)
}

func TestOutboundTransformer_TransformResponse_UsesErrorsFallbackForClineFailure(t *testing.T) {
	transformer := newTestTransformer(t)

	_, err := transformer.TransformResponse(context.Background(), &httpclient.Response{
		StatusCode: http.StatusOK,
		Body: []byte(`{
			"success": false,
			"errors": [{"message": "quota exceeded"}]
		}`),
	})

	require.Error(t, err)
	var respErr *llm.ResponseError
	require.True(t, errors.As(err, &respErr))
	assert.Equal(t, http.StatusBadGateway, respErr.StatusCode)
	assert.Contains(t, respErr.Detail.Message, "quota exceeded")
	assert.Equal(t, "api_error", respErr.Detail.Type)
}

func TestOutboundTransformer_TransformError_ParsesStringError(t *testing.T) {
	transformer := newTestTransformer(t)

	respErr := transformer.TransformError(context.Background(), &httpclient.Error{
		StatusCode: http.StatusNotFound,
		Body:       []byte(`{"success":false,"error":"model not found"}`),
	})

	require.NotNil(t, respErr)
	assert.Equal(t, http.StatusNotFound, respErr.StatusCode)
	assert.Equal(t, "model not found", respErr.Detail.Message)
	assert.Equal(t, "api_error", respErr.Detail.Type)
}

func TestOutboundTransformer_TransformError_MapsBalanceExhaustionTo402(t *testing.T) {
	transformer := newTestTransformer(t)

	respErr := transformer.TransformError(context.Background(), &httpclient.Error{
		StatusCode: http.StatusBadGateway,
		Body:       []byte(`{"success":false,"error":"Insufficient balance. Your Cline Credits balance is $-0.00"}`),
	})

	require.NotNil(t, respErr)
	assert.Equal(t, http.StatusPaymentRequired, respErr.StatusCode)
	assert.Contains(t, respErr.Detail.Message, "Insufficient balance")
}

func TestOutboundTransformer_TransformError_KeepsStatusOnBalanceServiceUnavailable(t *testing.T) {
	transformer := newTestTransformer(t)

	respErr := transformer.TransformError(context.Background(), &httpclient.Error{
		StatusCode: http.StatusBadGateway,
		Body:       []byte(`{"success":false,"error":"Cline credit balance service unavailable"}`),
	})

	require.NotNil(t, respErr)
	assert.Equal(t, http.StatusBadGateway, respErr.StatusCode)
}

func TestOutboundTransformer_TransformStreamChunk_ReturnsClineInBandError(t *testing.T) {
	transformer := newTestTransformer(t)

	_, err := transformer.TransformStreamChunk(context.Background(), &httpclient.StreamEvent{
		Data: []byte(`{"success":false,"error":"response_format json_object is not supported"}`),
	})

	require.Error(t, err)
	var respErr *llm.ResponseError
	require.True(t, errors.As(err, &respErr))
	assert.Equal(t, "response_format json_object is not supported", respErr.Detail.Message)
}

func TestOutboundTransformer_TransformStreamChunk_UsesErrorsFallbackForClineFailure(t *testing.T) {
	transformer := newTestTransformer(t)

	_, err := transformer.TransformStreamChunk(context.Background(), &httpclient.StreamEvent{
		Data: []byte(`{"success":false,"errors":[{"message":"quota exceeded"}]}`),
	})

	require.Error(t, err)
	var respErr *llm.ResponseError
	require.True(t, errors.As(err, &respErr))
	assert.Equal(t, http.StatusBadGateway, respErr.StatusCode)
	assert.Contains(t, respErr.Detail.Message, "quota exceeded")
}

func TestOutboundTransformer_AggregateStreamChunks_UsesClineReasoningFields(t *testing.T) {
	transformer := newTestTransformer(t)

	data, meta, err := transformer.AggregateStreamChunks(context.Background(), nil, []*httpclient.StreamEvent{
		{Data: []byte(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":123,"model":"cline-pass/deepseek-v4-flash","choices":[{"index":0,"delta":{"role":"assistant"}}]}`)},
		{Data: []byte(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":123,"model":"cline-pass/deepseek-v4-flash","choices":[{"index":0,"delta":{"reasoning":"think ","reasoning_details":[{"type":"reasoning.text","text":"think "}]}}]}`)},
		{Data: []byte(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":123,"model":"cline-pass/deepseek-v4-flash","choices":[{"index":0,"delta":{"reasoning":"then answer","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)},
	})

	require.NoError(t, err)
	assert.Equal(t, "chatcmpl-1", meta.ID)
	require.NotNil(t, meta.Usage)
	assert.Equal(t, int64(7), meta.Usage.TotalTokens)

	var resp llm.Response
	require.NoError(t, json.Unmarshal(data, &resp))
	require.Len(t, resp.Choices, 1)
	require.NotNil(t, resp.Choices[0].Message)
	require.NotNil(t, resp.Choices[0].Message.ReasoningContent)
	assert.Equal(t, "think then answer", *resp.Choices[0].Message.ReasoningContent)
	require.NotNil(t, resp.Choices[0].Message.Content.Content)
	assert.Equal(t, "ok", *resp.Choices[0].Message.Content.Content)
}

func TestOutboundTransformer_AggregateStreamChunks_IgnoresDoneChunk(t *testing.T) {
	transformer := newTestTransformer(t)

	data, meta, err := transformer.AggregateStreamChunks(context.Background(), nil, []*httpclient.StreamEvent{
		{Data: []byte(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":123,"model":"cline-pass/deepseek-v4-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)},
		{Data: []byte(`[DONE]`)},
	})

	require.NoError(t, err)
	assert.Equal(t, "chatcmpl-1", meta.ID)

	var resp llm.Response
	require.NoError(t, json.Unmarshal(data, &resp))
	require.Len(t, resp.Choices, 1)
	require.NotNil(t, resp.Choices[0].Message)
	require.NotNil(t, resp.Choices[0].Message.Content.Content)
	assert.Equal(t, "ok", *resp.Choices[0].Message.Content.Content)
}
