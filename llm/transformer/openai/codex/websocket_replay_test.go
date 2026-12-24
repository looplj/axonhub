// 职责: 验证只有官方 Codex 连接上与握手匹配的输出元数据允许在回放时省略。
// 关联文件:
//
//	llm/transformer/openai/codex/outbound.go
//	llm/transformer/openai/responses/websocket_executor.go
//	llm/transformer/openai/responses/websocket_retention.go
package codex

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/oauth"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

// Exercise the actual dial and write path: each HTTP request has its own
// turn metadata, but the server only sees headers on the first upgrade.
func TestCodexWebSocketReplaysHandshakeMetadata(t *testing.T) {
	const initial = "9bfc3079-c233-415a-90e2-35cc93b839a6"
	const later = "eda91cfe-0a26-41ac-940d-a114da6d7253"
	const question = `{"role":"user","content":"check"}`
	const call = `{"type":"function_call","call_id":"c","name":"check","arguments":"{}"}`
	const result = `{"type":"function_call_output","call_id":"c","output":"ok"}`
	const annotations = `"metadata":{"turn_id":"` + initial + `"},"internal_chat_message_metadata_passthrough":{"turn_id":"` + initial + `","create_time":1700000000.123}`
	const output = `[{"type":"function_call","call_id":"c","name":"check","arguments":"{ }","status":"completed","id":"fc",` + annotations + `}]`
	for _, tc := range []struct {
		name      string
		official  bool
		handshake string
		extra     string
		delta     bool
	}{
		{"official", true, initial, "", true},
		{"relay", false, initial, "", false},
		{"wrong turn", true, later, "", false},
		{"invalid turn", true, "invalid", "", false},
		{"explicit metadata", true, initial, `,"metadata":{"turn_id":"different"}`, false},
		{"explicit null", true, initial, `,"internal_chat_message_metadata_passthrough":null`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(shared.WithSessionScope(t.Context(), "test"), 5*time.Second)
			defer cancel()
			ctx = shared.WithSessionID(ctx, "session")
			frames := make(chan []byte, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if !assert.NoError(t, err) {
					return
				}
				defer conn.CloseNow()
				for _, response := range []string{
					`{"type":"response.completed","response":{"id":"r1","status":"completed","output":` + output + `}}`,
					`{"type":"response.completed","response":{"id":"r2","status":"completed","output":[]}}`,
				} {
					_, frame, err := conn.Read(ctx)
					if err != nil {
						return
					}
					frames <- frame
					if !assert.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(response))) {
						return
					}
				}
			}))
			defer server.Close()
			base := server.URL
			if tc.official {
				base = codexBaseURL
			}
			tr, err := NewOutboundTransformer(Params{
				BaseURL: base, Transport: responses.TransportWebSocket,
				TokenProvider: staticTokenGetter{creds: &oauth.OAuthCredentials{AccessToken: "synthetic"}},
			})
			require.NoError(t, err)
			defer tr.Stop()
			exec := tr.CustomizeExecutor(httpclient.NewHttpClientWithClient(server.Client()))
			send := func(id, items string) ([]byte, string) {
				t.Helper()
				raw := &httpclient.Request{Body: []byte(`{"model":"gpt-5","max_output_tokens":100,"input":[` + items + `]}`)}
				llmReq, err := responses.NewInboundTransformer().TransformRequest(ctx, raw)
				require.NoError(t, err)
				req, err := tr.TransformRequest(ctx, llmReq)
				require.NoError(t, err)
				req.URL = server.URL
				req.Headers.Set(TurnMetadataHeader, `{"turn_id":"`+id+`"}`)
				s, err := exec.DoStream(ctx, req)
				require.NoError(t, err)
				for s.Next() {
				}
				require.NoError(t, s.Err())
				require.NoError(t, s.Close())
				return <-frames, gjson.GetBytes(req.Body, "input").Raw
			}
			send(tc.handshake, question)
			history := question + "," + call[:len(call)-1] + tc.extra + "}," + result
			frame, full := send(later, history)
			if tc.delta {
				require.Equal(t, "r1", gjson.GetBytes(frame, "previous_response_id").String())
				require.JSONEq(t, "["+gjson.Get(full, "2").Raw+"]", gjson.GetBytes(frame, "input").Raw)
			} else {
				require.False(t, gjson.GetBytes(frame, "previous_response_id").Exists())
				require.JSONEq(t, full, gjson.GetBytes(frame, "input").Raw)
			}
		})
	}
}
