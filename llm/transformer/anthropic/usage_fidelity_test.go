// 职责: 覆盖 Anthropic usage 明细字段在同协议往返中的保真回归测试。
// 关联文件:
//   llm/transformer/anthropic/usage.go
//   llm/transformer/anthropic/outbound_convert.go
//   llm/transformer/anthropic/outbound_stream.go
//   llm/transformer/anthropic/inbound_convert.go
//   llm/transformer/anthropic/inbound_stream.go
package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

func newUsageFidelityOutbound(t *testing.T) *OutboundTransformer {
	t.Helper()

	out, err := NewOutboundTransformerWithConfig(&Config{
		Type:           PlatformDirect,
		BaseURL:        "https://example.com",
		APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
	})
	require.NoError(t, err)

	return out.(*OutboundTransformer)
}

func roundTripUsageResponse(t *testing.T, upstreamBody []byte) []byte {
	t.Helper()

	out := newUsageFidelityOutbound(t)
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

func roundTripUsageStream(t *testing.T, events []*httpclient.StreamEvent) []StreamEvent {
	t.Helper()

	out := newUsageFidelityOutbound(t)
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

func usageMap(t *testing.T, v any) map[string]any {
	t.Helper()

	data, err := json.Marshal(v)
	require.NoError(t, err)

	var root map[string]any
	require.NoError(t, json.Unmarshal(data, &root))

	raw, ok := root["usage"].(map[string]any)
	require.True(t, ok, "usage object must be present")

	return raw
}

func assertUsageDetails(t *testing.T, usage map[string]any, thinkingTokens float64) {
	t.Helper()

	require.Equal(t, "priority", usage["service_tier"], "usage.service_tier must be preserved")
	require.Equal(t, map[string]any{
		"web_search_requests": float64(2),
		"web_fetch_requests":  float64(1),
	}, usage["server_tool_use"], "usage.server_tool_use must be preserved")
	require.Equal(t, map[string]any{
		"thinking_tokens": thinkingTokens,
	}, usage["output_tokens_details"], "usage.output_tokens_details must be preserved")
	require.Equal(t, "us", usage["inference_geo"], "usage.inference_geo must be preserved")
	require.Equal(t, "fast", usage["speed"], "usage.speed must be preserved")
}

func TestUsageFidelity_NonStreamRoundTrip(t *testing.T) {
	payload := map[string]any{
		"id":          "msg_usage_repro",
		"type":        "message",
		"role":        "assistant",
		"model":       "claude-sonnet-4-5",
		"stop_reason": "end_turn",
		"content":     []map[string]any{{"type": "text", "text": "hello"}},
		"usage": map[string]any{
			"input_tokens":  10,
			"output_tokens": 5,
			"service_tier":  "priority",
			"server_tool_use": map[string]any{
				"web_search_requests": 2,
				"web_fetch_requests":  1,
			},
			"output_tokens_details": map[string]any{"thinking_tokens": 3},
			"inference_geo":         "us",
			"speed":                 "fast",
		},
	}

	body, err := json.Marshal(payload)
	require.NoError(t, err)

	result := roundTripUsageResponse(t, body)

	assertUsageDetails(t, usageMap(t, json.RawMessage(result)), 3)
}

func TestUsageFidelity_StreamRoundTrip(t *testing.T) {
	messageStart := []byte(`{
		"type":"message_start",
		"message":{
			"id":"msg_usage_repro",
			"type":"message",
			"role":"assistant",
			"model":"claude-sonnet-4-5",
			"content":[],
			"usage":{
				"input_tokens":10,
				"output_tokens":0,
				"service_tier":"priority",
				"server_tool_use":{"web_search_requests":2,"web_fetch_requests":1},
				"output_tokens_details":{"thinking_tokens":0},
				"inference_geo":"us",
				"speed":"fast"
			}
		}
	}`)
	messageDelta := []byte(`{
		"type":"message_delta",
		"delta":{"stop_reason":"end_turn"},
		"usage":{
			"output_tokens":5,
			"service_tier":"priority",
			"server_tool_use":{"web_search_requests":2,"web_fetch_requests":1},
			"output_tokens_details":{"thinking_tokens":3},
			"inference_geo":"us",
			"speed":"fast"
		}
	}`)
	messageStop := []byte(`{"type":"message_stop"}`)

	events := roundTripUsageStream(t, []*httpclient.StreamEvent{
		{Type: "message_start", Data: messageStart},
		{Type: "message_delta", Data: messageDelta},
		{Type: "message_stop", Data: messageStop},
	})

	var startEvent, deltaEvent *StreamEvent
	for i := range events {
		switch events[i].Type {
		case "message_start":
			startEvent = &events[i]
		case "message_delta":
			deltaEvent = &events[i]
		}
	}

	require.NotNil(t, startEvent)
	require.NotNil(t, startEvent.Message)
	require.NotNil(t, startEvent.Message.Usage)
	require.NotNil(t, deltaEvent)
	require.NotNil(t, deltaEvent.Usage)

	assertUsageDetails(t, usageMap(t, struct {
		Usage *Usage `json:"usage"`
	}{Usage: startEvent.Message.Usage}), 0)
	assertUsageDetails(t, usageMap(t, deltaEvent), 3)
}

func TestUsageFidelity_AggregatedStream(t *testing.T) {
	rawEvents := []string{
		`{"type":"message_start","message":{"id":"msg_usage_agg","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"usage":{"input_tokens":10,"output_tokens":0,"service_tier":"priority","server_tool_use":{"web_search_requests":2,"web_fetch_requests":1},"output_tokens_details":{"thinking_tokens":0},"inference_geo":"us","speed":"fast"}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5,"output_tokens_details":{"thinking_tokens":3}}}`,
		`{"type":"message_stop"}`,
	}

	chunks := make([]*httpclient.StreamEvent, 0, len(rawEvents))
	for _, raw := range rawEvents {
		chunks = append(chunks, &httpclient.StreamEvent{Data: []byte(raw)})
	}

	out := newUsageFidelityOutbound(t)
	body, _, err := out.AggregateStreamChunks(t.Context(), nil, chunks)
	require.NoError(t, err)

	var msg Message
	require.NoError(t, json.Unmarshal(body, &msg))
	require.NotNil(t, msg.Usage)

	encoded, err := json.Marshal(msg)
	require.NoError(t, err)

	assertUsageDetails(t, usageMap(t, json.RawMessage(encoded)), 3)
}
