package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
)

// OpenAI clients send text parts with an empty string next to an image or a
// real prompt. Anthropic rejects text content blocks that are empty, so they
// must not reach the upstream request.
func TestOutboundTransformer_EmptyTextPartsAreDropped(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.anthropic.com", "test-api-key")
	require.NoError(t, err)

	result, err := outbound.TransformRequest(t.Context(), &llm.Request{
		Model:     "claude-3-sonnet-20240229",
		MaxTokens: lo.ToPtr(int64(1024)),
		Messages: []llm.Message{
			{
				Role: "user",
				Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{
					{Type: "text", Text: lo.ToPtr("")},
					{Type: "text", Text: lo.ToPtr("hi")},
				}},
			},
		},
	})
	require.NoError(t, err)

	var req MessageRequest
	require.NoError(t, json.Unmarshal(result.Body, &req))
	require.Len(t, req.Messages, 1)

	blocks := req.Messages[0].Content.MultipleContent
	require.Len(t, blocks, 1)
	require.Equal(t, "hi", lo.FromPtr(blocks[0].Text))
}

// The same empty text part next to a tool result is merged into the tool
// result turn and must be dropped there as well.
func TestOutboundTransformer_EmptyTextPartBesideToolResultIsDropped(t *testing.T) {
	messages := []llm.Message{
		{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("run it")}},
		{
			Role:      "assistant",
			ToolCalls: []llm.ToolCall{{ID: "call_1", Type: "function", Function: llm.FunctionCall{Name: "run", Arguments: "{}"}}},
		},
		{
			Role:         "tool",
			ToolCallID:   lo.ToPtr("call_1"),
			Content:      llm.MessageContent{Content: lo.ToPtr("done")},
			MessageIndex: lo.ToPtr(1),
		},
		{
			Role:         "user",
			MessageIndex: lo.ToPtr(1),
			Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{
				{Type: "text", Text: lo.ToPtr("")},
			}},
		},
	}

	converted := convertMessages(&llm.Request{Messages: messages}, nil)
	require.Len(t, converted, 3)

	blocks := converted[2].Content.MultipleContent
	require.Len(t, blocks, 1)
	require.Equal(t, "tool_result", blocks[0].Type)
}

// Tool output arriving as text parts can carry an empty part too; the
// tool_result content must not contain an empty text block.
func TestOutboundTransformer_EmptyTextPartInToolResultIsDropped(t *testing.T) {
	messages := []llm.Message{
		{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("run it")}},
		{
			Role:      "assistant",
			ToolCalls: []llm.ToolCall{{ID: "call_1", Type: "function", Function: llm.FunctionCall{Name: "run", Arguments: "{}"}}},
		},
		{
			Role:       "tool",
			ToolCallID: lo.ToPtr("call_1"),
			Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{
				{Type: "text", Text: lo.ToPtr("")},
				{Type: "text", Text: lo.ToPtr("done")},
			}},
		},
	}

	converted := convertMessages(&llm.Request{Messages: messages}, nil)
	require.Len(t, converted, 3)

	result := converted[2].Content.MultipleContent[0]
	require.Equal(t, "tool_result", result.Type)
	require.Len(t, result.Content.MultipleContent, 1)
	require.Equal(t, "done", lo.FromPtr(result.Content.MultipleContent[0].Text))
}
