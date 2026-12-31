package gemini

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

// Clients may send a tool result as a list of content parts instead of a plain
// string. The text must reach Gemini either way: an empty result looks like a
// tool that succeeded without output.
func TestOutboundTransformer_ToolResultContentParts(t *testing.T) {
	anthropicBody := func(content string) string {
		return `{"model":"gemini-3-pro","max_tokens":64,"messages":[
			{"role":"user","content":"How many rows?"},
			{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"mcp__db__query","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":` + content + `}]}]}`
	}
	openaiBody := func(content string) string {
		return `{"model":"gemini-3-pro","messages":[
			{"role":"user","content":"How many rows?"},
			{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"mcp__db__query","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_1","content":` + content + `}]}`
	}

	tests := []struct {
		name    string
		inbound transformer.Inbound
		body    string
		want    string
	}{
		{
			name:    "anthropic single text block",
			inbound: anthropic.NewInboundTransformer(),
			body:    anthropicBody(`[{"type":"text","text":"42 rows"}]`),
			want:    `{"result":"42 rows"}`,
		},
		{
			name:    "anthropic several text blocks",
			inbound: anthropic.NewInboundTransformer(),
			body:    anthropicBody(`[{"type":"text","text":"42 rows"},{"type":"text","text":"took 3 ms"}]`),
			want:    `{"result":"42 rows\ntook 3 ms"}`,
		},
		{
			name:    "anthropic text block holding a JSON object",
			inbound: anthropic.NewInboundTransformer(),
			body:    anthropicBody(`[{"type":"text","text":"{\"rows\":42}"}]`),
			want:    `{"rows":42}`,
		},
		{
			name:    "openai text parts",
			inbound: openai.NewInboundTransformer(),
			body:    openaiBody(`[{"type":"text","text":"42 rows"}]`),
			want:    `{"result":"42 rows"}`,
		},
		{
			name:    "plain string is unchanged",
			inbound: anthropic.NewInboundTransformer(),
			body:    anthropicBody(`"42 rows"`),
			want:    `{"result":"42 rows"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			llmReq, err := tt.inbound.TransformRequest(t.Context(), &httpclient.Request{
				Headers: http.Header{"Content-Type": []string{"application/json"}},
				Body:    []byte(tt.body),
			})
			require.NoError(t, err)

			outbound, err := NewOutboundTransformer("https://generativelanguage.googleapis.com", "test-api-key")
			require.NoError(t, err)

			req, err := outbound.TransformRequest(t.Context(), llmReq)
			require.NoError(t, err)

			response := gjson.GetBytes(req.Body, "contents.2.parts.0.functionResponse.response")
			require.True(t, response.Exists(), "request body: %s", req.Body)
			require.JSONEq(t, tt.want, response.Raw)
		})
	}
}
