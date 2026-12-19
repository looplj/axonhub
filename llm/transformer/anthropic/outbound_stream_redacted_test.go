package anthropic

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

// TestOutboundTransformer_Stream_KeepsRedactedThinking covers a thinking
// response whose block is redacted: redacted_thinking arrives complete in
// content_block_start, so the streaming path must surface its data like the
// non-streaming path does.
func TestOutboundTransformer_Stream_KeepsRedactedThinking(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		Type:           PlatformDirect,
		BaseURL:        "https://api.anthropic.com",
		APIKeyProvider: auth.NewStaticKeyProvider("dummy"),
	})
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		sseEvent(t, "message_start", map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id": "msg_redacted", "type": "message", "role": "assistant",
				"model": "claude-sonnet-4-5", "content": []any{},
				"usage": map[string]any{"input_tokens": 6, "output_tokens": 0},
			},
		}),
		sseEvent(t, "content_block_start", map[string]any{
			"type":  "content_block_start",
			"index": 0,
			"content_block": map[string]any{
				"type": "redacted_thinking",
				"data": "EmwKAhgBEgy3va3pzix/LafPsn4aDFIT",
			},
		}),
		sseEvent(t, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}),
		sseEvent(t, "content_block_start", map[string]any{
			"type":          "content_block_start",
			"index":         1,
			"content_block": map[string]any{"type": "text", "text": ""},
		}),
		sseEvent(t, "content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": 1,
			"delta": map[string]any{"type": "text_delta", "text": "Hi"},
		}),
		sseEvent(t, "message_delta", map[string]any{
			"type":  "message_delta",
			"delta": map[string]any{"stop_reason": "end_turn"},
			"usage": map[string]any{"output_tokens": 3},
		}),
		sseEvent(t, "message_stop", map[string]any{"type": "message_stop"}),
	}

	out, err := transformer.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	var redacted []string

	for out.Next() {
		resp := out.Current()
		if resp == llm.DoneResponse || len(resp.Choices) == 0 || resp.Choices[0].Delta == nil {
			continue
		}

		if data := resp.Choices[0].Delta.RedactedReasoningContent; data != nil {
			redacted = append(redacted, *data)
		}
	}

	require.NoError(t, out.Err())
	require.Equal(t, []string{"EmwKAhgBEgy3va3pzix/LafPsn4aDFIT"}, redacted)
}
