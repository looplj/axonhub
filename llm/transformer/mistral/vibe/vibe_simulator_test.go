// 职责: 用 simulator 端到端验证入站协议经 Mistral Vibe 出站转换并合并请求头后的最终出网报文。
// 关联文件:
//   llm/transformer/mistral/vibe/outbound.go
//   llm/simulator/simulator.go
//   llm/transformer/anthropic/inbound.go
//   llm/transformer/openai/inbound.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package vibe

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm/simulator"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

func TestVibeOutbound_SimulatorFromAnthropicClient(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.mistral.ai/v1", "sk-vibe-live-key")
	require.NoError(t, err)

	sim := simulator.NewSimulator(anthropic.NewInboundTransformer(), outbound)

	rawBody := []byte(`{
		"model": "mistral-large-4-0",
		"max_tokens": 1024,
		"stream": true,
		"metadata": {"user_id": "user_abc_account__session_xyz"},
		"system": "You are a helpful coding assistant.",
		"messages": [{"role": "user", "content": "Write hello world"}]
	}`)

	req, err := http.NewRequest(http.MethodPost, "http://localhost:8090/v1/messages", bytes.NewReader(rawBody))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", "inbound-client-key")
	req.Header.Set("User-Agent", "claude-cli/2.1.170")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	req.Header.Set("X-Stainless-Runtime", "node")
	req.Header.Set("X-Claude-Code-Session-Id", "session-from-claude-code")

	finalReq, err := sim.Simulate(t.Context(), req)
	require.NoError(t, err)

	assert.Equal(t, "https://api.mistral.ai/v1/chat/completions", finalReq.URL.String())
	assert.Equal(t, "Bearer sk-vibe-live-key", finalReq.Header.Get("Authorization"))
	assert.Empty(t, finalReq.Header.Get("X-Api-Key"))
	assert.Equal(t, DefaultUserAgent, finalReq.Header.Get("User-Agent"))
	assert.Equal(t, "text/event-stream", finalReq.Header.Get("Accept"))
	assert.Empty(t, finalReq.Header.Get("Anthropic-Version"))
	assert.Empty(t, finalReq.Header.Get("X-Stainless-Runtime"))
	assert.Empty(t, finalReq.Header.Get("X-Claude-Code-Session-Id"))

	affinity := finalReq.Header.Get(AffinityHeader)
	_, err = uuid.Parse(affinity)
	require.NoError(t, err)
	assert.Equal(t, canonicalSessionUUID("session-from-claude-code"), affinity)

	bodyBytes, err := io.ReadAll(finalReq.Body)
	require.NoError(t, err)
	assert.Equal(t, CallSource, gjson.GetBytes(bodyBytes, "metadata.call_source").String())
	assert.Equal(t, affinity, gjson.GetBytes(bodyBytes, "metadata.session_id").String())
	assert.False(t, gjson.GetBytes(bodyBytes, "metadata.user_id").Exists())
	assert.Equal(t, "You are a helpful coding assistant.", gjson.GetBytes(bodyBytes, "messages.0.content").String())
}

func TestVibeOutbound_SimulatorFromOpenAIClient(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.mistral.ai/v1", "sk-vibe-live-key")
	require.NoError(t, err)

	sim := simulator.NewSimulator(openai.NewInboundTransformer(), outbound)

	rawBody := []byte(`{
		"model": "mistral-vibe-cli-latest",
		"messages": [{"role": "user", "content": "ping"}],
		"max_completion_tokens": 16,
		"seed": 7,
		"user": "drop-me"
	}`)

	req, err := http.NewRequest(http.MethodPost, "http://localhost:8090/v1/chat/completions", bytes.NewReader(rawBody))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer inbound-key")
	req.Header.Set("X-Title", "Cursor")
	req.Header.Set("Http-Referer", "https://cursor.sh")

	finalReq, err := sim.Simulate(t.Context(), req)
	require.NoError(t, err)

	assert.Equal(t, DefaultUserAgent, finalReq.Header.Get("User-Agent"))
	assert.Equal(t, "application/json", finalReq.Header.Get("Accept"))
	assert.Empty(t, finalReq.Header.Get("X-Title"))
	assert.Empty(t, finalReq.Header.Get("Http-Referer"))

	bodyBytes, err := io.ReadAll(finalReq.Body)
	require.NoError(t, err)
	assert.Equal(t, int64(16), gjson.GetBytes(bodyBytes, "max_tokens").Int())
	assert.False(t, gjson.GetBytes(bodyBytes, "max_completion_tokens").Exists())
	assert.Equal(t, int64(7), gjson.GetBytes(bodyBytes, "random_seed").Int())
	assert.False(t, gjson.GetBytes(bodyBytes, "seed").Exists())
	assert.False(t, gjson.GetBytes(bodyBytes, "user").Exists())
	assert.Equal(t, CallSource, gjson.GetBytes(bodyBytes, "metadata.call_source").String())
	assert.Equal(t, finalReq.Header.Get(AffinityHeader), gjson.GetBytes(bodyBytes, "metadata.session_id").String())
}
