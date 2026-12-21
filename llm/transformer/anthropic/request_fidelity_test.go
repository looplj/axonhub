// 职责: 覆盖 Anthropic 请求原生字段在同协议往返中的保真回归测试。
// 关联文件:
//   llm/transformer/anthropic/model.go
//   llm/transformer/anthropic/inbound_convert.go
//   llm/transformer/anthropic/outbound_convert.go
package anthropic

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
)

func newRequestFidelityOutbound(t *testing.T) *OutboundTransformer {
	t.Helper()

	out, err := NewOutboundTransformerWithConfig(&Config{
		Type:           PlatformDirect,
		BaseURL:        "https://example.com",
		APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
	})
	require.NoError(t, err)

	return out.(*OutboundTransformer)
}

func roundTripRequestFidelity(t *testing.T, clientBody []byte) map[string]any {
	t.Helper()

	in := NewInboundTransformer()
	llmReq, err := in.TransformRequest(t.Context(), &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    clientBody,
	})
	require.NoError(t, err)

	outReq, err := newRequestFidelityOutbound(t).TransformRequest(t.Context(), llmReq)
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(outReq.Body, &got))

	return got
}

func TestRequestFidelity_NonNativeFieldsRoundTrip(t *testing.T) {
	clientBody := []byte(`{
		"model": "claude-sonnet-4-5",
		"max_tokens": 64,
		"messages": [{"role": "user", "content": "hello"}],
		"speed": "fast",
		"inference_geo": "us",
		"diagnostics": {"previous_message_id": "msg_prev"},
		"service_tier": "auto",
		"stop_sequences": ["END"],
		"metadata": {"user_id": "user-1"}
	}`)

	got := roundTripRequestFidelity(t, clientBody)

	require.Equal(t, "fast", got["speed"], "request.speed must round-trip")
	require.Equal(t, "us", got["inference_geo"], "request.inference_geo must round-trip")
	require.Equal(t, map[string]any{"previous_message_id": "msg_prev"}, got["diagnostics"], "request.diagnostics must round-trip")
	require.Equal(t, "auto", got["service_tier"], "request.service_tier must round-trip")
	require.Equal(t, []any{"END"}, got["stop_sequences"], "request.stop_sequences must round-trip")
	require.Equal(t, map[string]any{"user_id": "user-1"}, got["metadata"], "request.metadata must round-trip")
}

// Unified requests that come from other protocols may carry a service_tier
// value from a different enum (for example OpenAI's "default"). Only the
// native Anthropic value recorded by the Anthropic inbound transformer should
// be restored on the Anthropic outbound request.
func TestRequestFidelity_OpenAIServiceTierNotLeakedToAnthropic(t *testing.T) {
	llmReq := &llm.Request{
		Model:       "claude-sonnet-4-5",
		MaxTokens:   lo.ToPtr(int64(64)),
		ServiceTier: lo.ToPtr("default"),
		Messages: []llm.Message{{
			Role: "user",
			Content: llm.MessageContent{
				Content: lo.ToPtr("hello"),
			},
		}},
	}

	outReq, err := newRequestFidelityOutbound(t).TransformRequest(t.Context(), llmReq)
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(outReq.Body, &got))
	require.NotContains(t, got, "service_tier", "OpenAI service_tier must not be forwarded to Anthropic")
}
