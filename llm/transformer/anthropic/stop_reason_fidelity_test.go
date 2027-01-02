// 职责: 覆盖 Anthropic stop_reason 与 stop_sequence 在同协议往返中的保真回归测试。
// 关联文件:
//   llm/transformer/anthropic/outbound_convert.go
//   llm/transformer/anthropic/outbound_stream.go
//   llm/transformer/anthropic/inbound_convert.go
//   llm/transformer/anthropic/inbound_stream.go
package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

func newStopReasonFidelityOutbound(t *testing.T) *OutboundTransformer {
	t.Helper()

	out, err := NewOutboundTransformerWithConfig(&Config{
		Type:           PlatformDirect,
		BaseURL:        "https://example.com",
		APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
	})
	require.NoError(t, err)

	return out.(*OutboundTransformer)
}

func roundTripStopReasonResponse(t *testing.T, upstreamBody []byte) []byte {
	t.Helper()

	out := newStopReasonFidelityOutbound(t)
	llmResp, err := out.TransformResponse(t.Context(), &httpclient.Response{
		StatusCode: 200,
		Body:       upstreamBody,
	})
	require.NoError(t, err)

	in := NewInboundTransformer()
	clientResp, err := in.TransformResponse(t.Context(), llmResp)
	require.NoError(t, err)

	return clientResp.Body
}

func roundTripStopReasonStream(t *testing.T, events []*httpclient.StreamEvent) []StreamEvent {
	t.Helper()

	out := newStopReasonFidelityOutbound(t)
	llmStream, err := out.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	in := NewInboundTransformer()
	clientStream, err := in.TransformStream(t.Context(), llmStream)
	require.NoError(t, err)

	var result []StreamEvent

	for clientStream.Next() {
		var event StreamEvent
		require.NoError(t, json.Unmarshal(clientStream.Current().Data, &event))
		result = append(result, event)
	}

	require.NoError(t, clientStream.Err())

	return result
}

func TestStopReasonFidelity_NonStreamRoundTrip(t *testing.T) {
	tests := []struct {
		stopReason     string
		stopSequence   string
		wantStopReason string
		wantSequence   string
	}{
		{"end_turn", "", "end_turn", ""},
		{"tool_use", "", "tool_use", ""},
		{"max_tokens", "", "max_tokens", ""},
		{"refusal", "", "refusal", ""},
		{"stop_sequence", "END", "stop_sequence", "END"},
		{"pause_turn", "", "pause_turn", ""},
		{"model_context_window_exceeded", "", "model_context_window_exceeded", ""},
	}

	for _, tt := range tests {
		t.Run(tt.stopReason, func(t *testing.T) {
			payload := map[string]any{
				"id":          "msg_repro",
				"type":        "message",
				"role":        "assistant",
				"model":       "claude-sonnet-4-5",
				"stop_reason": tt.stopReason,
				"content":     []map[string]any{{"type": "text", "text": "hello"}},
				"usage":       map[string]any{"input_tokens": 5, "output_tokens": 2},
			}
			if tt.stopSequence != "" {
				payload["stop_sequence"] = tt.stopSequence
			}

			body, err := json.Marshal(payload)
			require.NoError(t, err)

			result := roundTripStopReasonResponse(t, body)

			var got Message
			require.NoError(t, json.Unmarshal(result, &got))
			require.NotNil(t, got.StopReason)
			require.Equal(t, tt.wantStopReason, *got.StopReason, "client stop_reason must be preserved")
			if tt.wantSequence != "" {
				require.NotNil(t, got.StopSequence)
				require.Equal(t, tt.wantSequence, *got.StopSequence, "matched stop_sequence must be preserved")
			}
		})
	}
}

func TestStopReasonFidelity_StreamRoundTrip(t *testing.T) {
	tests := []struct {
		stopReason     string
		stopSequence   string
		wantStopReason string
		wantSequence   string
	}{
		{"end_turn", "", "end_turn", ""},
		{"stop_sequence", "END", "stop_sequence", "END"},
		{"pause_turn", "", "pause_turn", ""},
		{"model_context_window_exceeded", "", "model_context_window_exceeded", ""},
	}

	for _, tt := range tests {
		t.Run(tt.stopReason, func(t *testing.T) {
			reason := tt.stopReason
			delta := StreamDelta{StopReason: &reason}
			if tt.stopSequence != "" {
				delta.StopSequence = lo.ToPtr(tt.stopSequence)
			}

			messageStart, err := json.Marshal(StreamEvent{
				Type:    "message_start",
				Message: &StreamMessage{ID: "msg_repro", Type: "message", Role: "assistant", Model: "claude-sonnet-4-5", Usage: &Usage{InputTokens: 5}},
			})
			require.NoError(t, err)
			blockStart, err := json.Marshal(StreamEvent{
				Type:         "content_block_start",
				Index:        lo.ToPtr(int64(0)),
				ContentBlock: &MessageContentBlock{Type: "text", Text: lo.ToPtr("")},
			})
			require.NoError(t, err)
			textDelta, err := json.Marshal(StreamEvent{
				Type:  "content_block_delta",
				Index: lo.ToPtr(int64(0)),
				Delta: &StreamDelta{Type: lo.ToPtr("text_delta"), Text: lo.ToPtr("hello")},
			})
			require.NoError(t, err)
			messageDelta, err := json.Marshal(StreamEvent{
				Type:  "message_delta",
				Delta: &delta,
				Usage: &Usage{OutputTokens: 2},
			})
			require.NoError(t, err)
			messageStop, err := json.Marshal(StreamEvent{Type: "message_stop"})
			require.NoError(t, err)

			events := roundTripStopReasonStream(t, []*httpclient.StreamEvent{
				{Type: "message_start", Data: messageStart},
				{Type: "content_block_start", Data: blockStart},
				{Type: "content_block_delta", Data: textDelta},
				{Type: "message_delta", Data: messageDelta},
				{Type: "message_stop", Data: messageStop},
			})

			var gotEvent *StreamEvent
			for i := range events {
				if events[i].Type == "message_delta" {
					gotEvent = &events[i]
				}
			}
			require.NotNil(t, gotEvent, "client stream must emit a message_delta event")
			require.NotNil(t, gotEvent.Delta)
			require.NotNil(t, gotEvent.Delta.StopReason)
			require.Equal(t, tt.wantStopReason, *gotEvent.Delta.StopReason, "streamed stop_reason must be preserved")
			if tt.wantSequence != "" {
				require.NotNil(t, gotEvent.Delta.StopSequence)
				require.Equal(t, tt.wantSequence, *gotEvent.Delta.StopSequence, "streamed stop_sequence must be preserved")
			}
		})
	}
}

// Responses originating from other protocols carry only the unified finish
// reason, so the Anthropic inbound mapping must stay unchanged.
func TestStopReasonFidelity_CrossProtocolMappingUnchanged(t *testing.T) {
	tests := []struct {
		finishReason string
		want         string
	}{
		{"stop", "end_turn"},
		{"length", "max_tokens"},
		{"tool_calls", "tool_use"},
		{"content_filter", "refusal"},
	}

	for _, tt := range tests {
		t.Run(tt.finishReason, func(t *testing.T) {
			finishReason := tt.finishReason
			text := "hello"

			resp, err := NewInboundTransformer().TransformResponse(t.Context(), &llm.Response{
				ID:      "msg_cross_protocol",
				Object:  "chat.completion",
				Model:   "claude-sonnet-4-5",
				Created: 1234567890,
				Choices: []llm.Choice{{
					Index: 0,
					Message: &llm.Message{
						Role:    "assistant",
						Content: llm.MessageContent{Content: &text},
					},
					FinishReason: &finishReason,
				}},
			})
			require.NoError(t, err)

			var got Message
			require.NoError(t, json.Unmarshal(resp.Body, &got))
			require.NotNil(t, got.StopReason)
			require.Equal(t, tt.want, *got.StopReason)
			require.Nil(t, got.StopSequence)
		})
	}
}
