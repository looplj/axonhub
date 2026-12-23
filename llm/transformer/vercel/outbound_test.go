// 职责: 验证 Vercel AI Gateway 出站转换器的空消息归一化、reasoning 字段序列化、Moderation 前缀剥离、直通策略与错误解析。
// 关联文件:
//   llm/transformer/vercel/outbound.go
//   llm/transformer/anthropic/outbound.go
//   llm/transformer/openai/decisions/outbound.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package vercel

import (
	"context"
	"net/http"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai/decisions"
)

func TestOutboundTransformer_ChatEmptyContentAndReasoning(t *testing.T) {
	tr, err := NewOutboundTransformer("https://ai-gateway.vercel.sh/v1", "test-key")
	require.NoError(t, err)
	outbound := tr.(*OutboundTransformer)

	req := &llm.Request{
		Model: "zai/glm-5.3-flash",
		Messages: []llm.Message{
			{
				Role:    "system",
				Content: llm.MessageContent{Content: lo.ToPtr("")},
			},
			{
				Role:    "developer",
				Content: llm.MessageContent{Content: lo.ToPtr("")},
			},
			{
				Role:             "assistant",
				ReasoningContent: lo.ToPtr("step-by-step thought"),
				Content:          llm.MessageContent{Content: lo.ToPtr("")},
				ToolCalls: []llm.ToolCall{{
					ID:   "call_1",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "lookup",
						Arguments: `{}`,
					},
				}},
			},
			{
				Role:    "user",
				Content: llm.MessageContent{},
			},
		},
	}

	httpReq, err := outbound.TransformRequest(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "https://ai-gateway.vercel.sh/v1/chat/completions", httpReq.URL)
	require.False(t, outbound.AllowPassThroughBody(context.Background(), req, httpReq))

	require.JSONEq(t, `[{"type":"text","text":""}]`, gjson.GetBytes(httpReq.Body, "messages.0.content").Raw)
	require.JSONEq(t, `[{"type":"text","text":""}]`, gjson.GetBytes(httpReq.Body, "messages.1.content").Raw)
	require.Equal(t, "step-by-step thought", gjson.GetBytes(httpReq.Body, "messages.2.reasoning").String())
	require.False(t, gjson.GetBytes(httpReq.Body, "messages.2.reasoning_content").Exists())
	require.NotEqual(t, `[{"type":"text","text":""}]`, gjson.GetBytes(httpReq.Body, "messages.2.content").Raw)
	require.JSONEq(t, `[{"type":"text","text":""}]`, gjson.GetBytes(httpReq.Body, "messages.3.content").Raw)
}

func TestOutboundTransformer_ChatMergedEmptySystemMessages(t *testing.T) {
	tr, err := NewOutboundTransformer("https://ai-gateway.vercel.sh/v1", "test-key")
	require.NoError(t, err)

	req := &llm.Request{
		Model: "zai/glm-5.3",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("")}},
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("")}},
		},
	}

	httpReq, err := tr.TransformRequest(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, 2, len(gjson.GetBytes(httpReq.Body, "messages").Array()))
	require.JSONEq(t, `[{"type":"text","text":""}]`, gjson.GetBytes(httpReq.Body, "messages.0.content").Raw)
	require.JSONEq(t, `[{"type":"text","text":""}]`, gjson.GetBytes(httpReq.Body, "messages.1.content").Raw)
}

func TestOutboundTransformer_AllowPassThroughBodyForNormalChat(t *testing.T) {
	tr, err := NewOutboundTransformer("https://ai-gateway.vercel.sh/v1", "test-key")
	require.NoError(t, err)
	outbound := tr.(*OutboundTransformer)

	normalReq := &llm.Request{
		Model: "zai/glm-5.3",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}},
		},
		RawRequest: &httpclient.Request{
			Body: []byte(`{"model":"zai/glm-5.3","messages":[{"role":"user","content":"hello"}]}`),
		},
	}
	httpReq, err := outbound.TransformRequest(context.Background(), normalReq)
	require.NoError(t, err)
	require.True(t, outbound.AllowPassThroughBody(context.Background(), normalReq, httpReq))

	rawReasoningContentReq := &llm.Request{
		Model: "zai/glm-5.3",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}},
		},
		RawRequest: &httpclient.Request{
			Body: []byte(`{"model":"zai/glm-5.3","messages":[{"role":"assistant","reasoning_content":"think","content":"hi"}]}`),
		},
	}
	require.False(t, outbound.AllowPassThroughBody(context.Background(), rawReasoningContentReq, httpReq))
}

func TestOutboundTransformer_ModerationStripsOpenAIPrefix(t *testing.T) {
	tr, err := NewOutboundTransformer("https://ai-gateway.vercel.sh/v1", "test-key")
	require.NoError(t, err)
	outbound := tr.(*OutboundTransformer)

	text := "check safety"
	req := &llm.Request{
		Model:       "openai/omni-moderation-latest",
		RequestType: llm.RequestTypeModeration,
		Moderation: &llm.ModerationRequest{
			Input: llm.ModerationInput{String: text},
		},
	}

	httpReq, err := outbound.TransformRequest(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "https://ai-gateway.vercel.sh/v1/moderations", httpReq.URL)
	require.Equal(t, "omni-moderation-latest", gjson.GetBytes(httpReq.Body, "model").String())
	require.False(t, outbound.AllowPassThroughBody(context.Background(), req, httpReq))
}

func TestTransformError_VercelStructuredParamAndGatewayTypes(t *testing.T) {
	tr, err := NewOutboundTransformer("https://ai-gateway.vercel.sh/v1", "test-key")
	require.NoError(t, err)

	t.Run("object param in chat error", func(t *testing.T) {
		respErr := tr.TransformError(context.Background(), &httpclient.Error{
			StatusCode: http.StatusForbidden,
			Body:       []byte(`{"error":{"message":"AI Gateway requires a valid credit card on file","type":"customer_verification_required","param":{"modelId":"openai/gpt-5.4-nano"},"code":"customer_verification_required"}}`),
		})
		require.Equal(t, http.StatusForbidden, respErr.StatusCode)
		require.Equal(t, "AI Gateway requires a valid credit card on file", respErr.Detail.Message)
		require.Equal(t, "customer_verification_required", respErr.Detail.Type)
		require.Equal(t, "customer_verification_required", respErr.Detail.Code)
		require.JSONEq(t, `{"modelId":"openai/gpt-5.4-nano"}`, respErr.Detail.Param)
	})

	t.Run("array param in decisions error", func(t *testing.T) {
		decOutbound, err := decisions.NewOutboundTransformer("https://ai-gateway.vercel.sh/v1", "test-key")
		require.NoError(t, err)

		respErr := decOutbound.TransformError(context.Background(), &httpclient.Error{
			StatusCode: http.StatusBadRequest,
			Body:       []byte(`{"error":{"message":"Invalid prompt item","type":"invalid_request_error","param":["prompt",0,"content"],"code":400}}`),
		})
		require.Equal(t, http.StatusBadRequest, respErr.StatusCode)
		require.Equal(t, "Invalid prompt item", respErr.Detail.Message)
		require.Equal(t, "invalid_request_error", respErr.Detail.Type)
		require.Equal(t, "400", respErr.Detail.Code)
		require.JSONEq(t, `["prompt",0,"content"]`, respErr.Detail.Param)
	})

	t.Run("vercel anthropic gateway error without top-level type", func(t *testing.T) {
		anthOutbound, err := anthropic.NewOutboundTransformerWithConfig(&anthropic.Config{
			Type:           anthropic.PlatformVercel,
			BaseURL:        "https://ai-gateway.vercel.sh",
			APIKeyProvider: nil,
		})
		require.NoError(t, err)

		respErr := anthOutbound.TransformError(context.Background(), &httpclient.Error{
			StatusCode: http.StatusForbidden,
			Body:       []byte(`{"error":{"type":"quota_for_entity_exceeded","message":"Token Pass quota exceeded for 5h window"},"request_id":"req_vercel_1"}`),
		})
		require.Equal(t, http.StatusForbidden, respErr.StatusCode)
		require.Equal(t, "quota_for_entity_exceeded", respErr.Detail.Type)
		require.Equal(t, "Token Pass quota exceeded for 5h window", respErr.Detail.Message)
		require.Equal(t, "req_vercel_1", respErr.Detail.RequestID)
	})
}

func TestOutboundTransformer_PassThroughAndEdgeContentNormalization(t *testing.T) {
	tr, err := NewOutboundTransformer("https://ai-gateway.vercel.sh/v1", "test-key")
	require.NoError(t, err)
	outbound := tr.(*OutboundTransformer)
	providerReq := &httpclient.Request{APIFormat: string(llm.APIFormatOpenAIChatCompletion)}

	// Prompt text containing literal `"reasoning_content"` must NOT falsely disable pass-through.
	promptWithLiteral := &llm.Request{
		Model: "zai/glm-5.3-flash",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr(`explain "reasoning_content" field`)}},
		},
		RawRequest: &httpclient.Request{
			Body: []byte(`{"model":"zai/glm-5.3-flash","messages":[{"role":"user","content":"explain \"reasoning_content\" field"}]}`),
		},
	}
	require.True(t, outbound.AllowPassThroughBody(context.Background(), promptWithLiteral, providerReq))

	// Missing RawRequest with ReasoningContent on message must disable pass-through so TransformRequest emits `"reasoning"`.
	noRawWithReasoning := &llm.Request{
		Model: "zai/glm-5.3-flash",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
			{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("ok")}, ReasoningContent: lo.ToPtr("thought")},
		},
	}
	require.False(t, outbound.AllowPassThroughBody(context.Background(), noRawWithReasoning, providerReq))

	// Compaction-only content and multi-element nil text parts must disable pass-through and normalize to valid text part.
	multiNilParts := &llm.Request{
		Model: "zai/glm-5.3-flash",
		Messages: []llm.Message{
			{
				Role: "user",
				Content: llm.MessageContent{
					MultipleContent: []llm.MessageContentPart{
						{Type: "text", Text: nil},
						{Type: "text", Text: nil},
					},
				},
			},
		},
	}
	require.False(t, outbound.AllowPassThroughBody(context.Background(), multiNilParts, providerReq))
	built, err := outbound.TransformRequest(context.Background(), multiNilParts)
	require.NoError(t, err)
	require.JSONEq(t, `[{"type":"text","text":""}]`, gjson.GetBytes(built.Body, "messages.0.content").Raw)
}
