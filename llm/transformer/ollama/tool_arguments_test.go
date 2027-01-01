package ollama

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestOllamaToolArgumentsPreserveNumbers(t *testing.T) {
	tr, err := NewOutboundTransformerWithConfig(&Config{BaseURL: "http://localhost:11434"})
	require.NoError(t, err)
	transformer := tr.(*OutboundTransformer)
	ctx := context.Background()

	const args = `{"id":9007199254740993,"nested":{"values":[-9223372036854775807,1.234567890123456789]},"text":"9007199254740993"}`

	req, err := transformer.TransformRequest(ctx, &llm.Request{
		Model: "qwen3",
		Messages: []llm.Message{{
			Role: "assistant",
			ToolCalls: []llm.ToolCall{{
				ID:       "call-1",
				Type:     "function",
				Function: llm.FunctionCall{Name: "lookup", Arguments: args},
			}},
		}},
	})
	require.NoError(t, err)
	require.Equal(t, args, gjson.GetBytes(req.Body, "messages.0.tool_calls.0.function.arguments").Raw)

	body := `{"model":"qwen3","message":{"role":"assistant","tool_calls":[{"function":{"name":"lookup","arguments":` + args + `}}]},"done":true}`
	resp, err := transformer.TransformResponse(ctx, &httpclient.Response{Body: []byte(body)})
	require.NoError(t, err)
	require.Len(t, resp.Choices, 1)
	require.Len(t, resp.Choices[0].Message.ToolCalls, 1)
	require.Equal(t, args, resp.Choices[0].Message.ToolCalls[0].Function.Arguments)

	chunk, err := transformer.TransformStreamChunk(ctx, &httpclient.StreamEvent{Data: []byte(body)})
	require.NoError(t, err)
	require.Len(t, chunk.Choices, 1)
	require.Len(t, chunk.Choices[0].Delta.ToolCalls, 1)
	require.Equal(t, args, chunk.Choices[0].Delta.ToolCalls[0].Function.Arguments)

	aggregated, _, err := transformer.AggregateStreamChunks(ctx, nil, []*httpclient.StreamEvent{{Data: []byte(body)}})
	require.NoError(t, err)
	require.Equal(t, args, gjson.GetBytes(aggregated, "choices.0.message.tool_calls.0.function.arguments").Str)
}
