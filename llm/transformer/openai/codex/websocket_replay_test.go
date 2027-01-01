// 职责: 验证 Codex WebSocket 回放中的握手注解匹配和输入项顺序。
// 关联文件:
//
//	llm/transformer/openai/codex/outbound.go
//	llm/transformer/openai/responses/websocket_executor.go
//	llm/transformer/openai/responses/websocket_retention.go
package codex

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
	const message = `{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"done"}]}`
	const changed = `,"metadata":{"turn_id":"different"}`
	history := func(extra string) string {
		return question + "," + call[:len(call)-1] + extra + "}," + result
	}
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
		{"explicit metadata", true, initial, changed, false},
		{"explicit null", true, initial, `,"internal_chat_message_metadata_passthrough":null`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			send := codexWebSocketReplay(t, tc.official, output, "["+message+"]", "[]", "[]")
			send(tc.handshake, question)
			frame, full := send(later, history(tc.extra))
			if !tc.delta {
				require.False(t, gjson.GetBytes(frame, "previous_response_id").Exists())
				require.JSONEq(t, full, gjson.GetBytes(frame, "input").Raw)
				return
			}
			require.Equal(t, "r1", gjson.GetBytes(frame, "previous_response_id").String())
			require.JSONEq(t, "["+gjson.Get(full, "2").Raw+"]", gjson.GetBytes(frame, "input").Raw)

			// The edit is in the fingerprinted prefix. The newest output has
			// no annotations, so disabling annotation matching alone is insufficient.
			const followup = "," + message + "," + question
			frame, full = send(later, history(changed)+followup)
			require.False(t, gjson.Get(full, "1.metadata").Exists())
			require.False(t, gjson.GetBytes(frame, "previous_response_id").Exists())
			require.JSONEq(t, full, gjson.GetBytes(frame, "input").Raw)

			// The full third request establishes a new, verifiable prefix.
			frame, full = send(later, history("")+followup+","+question)
			require.Equal(t, "r3", gjson.GetBytes(frame, "previous_response_id").String())
			require.JSONEq(t, "["+gjson.Get(full, "5").Raw+"]", gjson.GetBytes(frame, "input").Raw)
		})
	}
}

func TestCodexWebSocketPreservesReplayItemOrder(t *testing.T) {
	const turnID = "9bfc3079-c233-415a-90e2-35cc93b839a6"
	const question = `{"type":"message","role":"user","content":[{"type":"input_text","text":"check"}]}`
	const reasoning = `{"type":"reasoning","id":"rs_check","encrypted_content":"gAAAA_CHECK","summary":[]}`
	const text = `{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"checking"}]}`
	const commentary = `{"type":"message","role":"assistant","phase":"commentary","status":"completed","content":[{"type":"output_text","text":"checking"}]}`
	const call = `{"type":"function_call","call_id":"c","name":"check","arguments":"{}"}`
	const result = `{"type":"function_call_output","call_id":"c","output":"ok"}`

	for _, tc := range []struct {
		name           string
		providerOutput string
		replayedOutput string
		delta          bool
	}{
		{"faithful replay after reasoning", reasoning + "," + call + "," + commentary, reasoning + "," + call + "," + commentary, true},
		{"commentary moved after the call", reasoning + "," + commentary + "," + call, reasoning + "," + call + "," + commentary, false},
		{"faithful replay without reasoning", call + "," + commentary, call + "," + commentary, true},
		{"commentary inserted before tool result", call, call + "," + commentary, false},
		{"unphased text inserted before call", reasoning + "," + call + "," + text, reasoning + "," + text + "," + call + "," + text, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			send := codexWebSocketReplay(t, true, "["+tc.providerOutput+"]", "[]")
			send(turnID, question)
			history := question + "," + tc.replayedOutput + "," + result
			frame, _ := send(turnID, history)

			if tc.delta {
				require.Equal(t, "r1", gjson.GetBytes(frame, "previous_response_id").String())
				require.JSONEq(t, "["+result+"]", gjson.GetBytes(frame, "input").Raw)
				return
			}
			require.False(t, gjson.GetBytes(frame, "previous_response_id").Exists())
			require.JSONEq(t, "["+history+"]", gjson.GetBytes(frame, "input").Raw)
		})
	}
}

func TestCodexWebSocketReplaysToolCallIdentity(t *testing.T) {
	const turnID = "9bfc3079-c233-415a-90e2-35cc93b839a6"
	const question = `{"type":"message","role":"user","content":[{"type":"input_text","text":"check"}]}`
	const reasoning = `{"type":"reasoning","id":"rs_check","encrypted_content":"gAAAA_CHECK","summary":[]}`
	const commentary = `{"type":"message","role":"assistant","phase":"commentary","status":"completed","content":[{"type":"output_text","text":"checking"}]}`
	const identity = `"id":"item_1","status":"completed",`

	for _, tc := range []struct {
		name, output, result string
	}{
		{
			"function after reasoning",
			reasoning + `,{"type":"function_call",` + identity + `"call_id":"c","name":"check","arguments":"{}"},` + commentary,
			`{"type":"function_call_output","call_id":"c","output":"ok"}`,
		},
		{
			"standalone custom tool",
			`{"type":"custom_tool_call",` + identity + `"call_id":"c","name":"run","input":"check"}`,
			`{"type":"custom_tool_call_output","call_id":"c","output":"ok"}`,
		},
	} {
		for _, replay := range []struct {
			name, fields string
			delta        bool
		}{
			{"unchanged", identity, true},
			{"omitted", "", true},
			{"changed item ID", `"id":"item_2","status":"completed",`, false},
			{"changed status", `"id":"item_1","status":"incomplete",`, false},
		} {
			t.Run(tc.name+"/"+replay.name, func(t *testing.T) {
				send := codexWebSocketReplay(t, true, "["+tc.output+"]", "[]")
				send(turnID, question)
				history := question + "," + strings.Replace(tc.output, identity, replay.fields, 1) + "," + tc.result
				frame, full := send(turnID, history)
				require.JSONEq(t, "["+history+"]", full)
				if replay.delta {
					require.Equal(t, "r1", gjson.GetBytes(frame, "previous_response_id").String())
					require.JSONEq(t, "["+tc.result+"]", gjson.GetBytes(frame, "input").Raw)
					return
				}
				require.False(t, gjson.GetBytes(frame, "previous_response_id").Exists())
				require.JSONEq(t, full, gjson.GetBytes(frame, "input").Raw)
			})
		}
	}
}

func TestWebSocketReplayRejectsDroppedToolIdentity(t *testing.T) {
	const turnID = "9bfc3079-c233-415a-90e2-35cc93b839a6"
	const question = `{"role":"user","content":"check"}`
	const call = `"type":"function_call","call_id":"c","name":"check","arguments":"{}"`
	const output = `[{` + call + `,"id":"fc","status":"completed"}]`
	const result = `{"type":"function_call_output","call_id":"c","output":"ok"}`
	for _, field := range []string{`"id":null`, `"id":""`, `"status":null`} {
		t.Run(field, func(t *testing.T) {
			// A relay has no Codex handshake annotation to disable reuse.
			send := codexWebSocketReplay(t, false, output, "[]")
			send(turnID, question)
			frame, full := send(turnID, question+",{"+call+","+field+"},"+result)
			require.False(t, gjson.GetBytes(frame, "previous_response_id").Exists())
			require.JSONEq(t, full, gjson.GetBytes(frame, "input").Raw)
		})
	}
}

func codexWebSocketReplay(t *testing.T, official bool, outputs ...string) func(turnID, items string) ([]byte, string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(shared.WithSessionScope(t.Context(), "test"), 5*time.Second)
	t.Cleanup(cancel)
	ctx = shared.WithSessionID(ctx, "session")
	frames := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer conn.CloseNow()
		for i, output := range outputs {
			_, frame, err := conn.Read(ctx)
			if err != nil {
				return
			}
			frames <- frame
			response := fmt.Sprintf(`{"type":"response.completed","response":{"id":"r%d","status":"completed","output":%s}}`, i+1, output)
			if !assert.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(response))) {
				return
			}
		}
	}))
	t.Cleanup(server.Close)

	base := server.URL
	if official {
		base = codexBaseURL
	}
	tr, err := NewOutboundTransformer(Params{
		BaseURL: base, Transport: responses.TransportWebSocket,
		TokenProvider: staticTokenGetter{creds: &oauth.OAuthCredentials{AccessToken: "synthetic"}},
	})
	require.NoError(t, err)
	t.Cleanup(tr.Stop)
	exec := tr.CustomizeExecutor(httpclient.NewHttpClientWithClient(server.Client()))
	return func(turnID, items string) ([]byte, string) {
		t.Helper()

		// max_output_tokens makes Codex use the typed request body.
		raw := &httpclient.Request{Body: []byte(`{"model":"gpt-5","max_output_tokens":100,"input":[` + items + `]}`)}
		llmReq, err := responses.NewInboundTransformer().TransformRequest(ctx, raw)
		require.NoError(t, err)
		req, err := tr.TransformRequest(ctx, llmReq)
		require.NoError(t, err)
		req.URL = server.URL
		req.Headers.Set(TurnMetadataHeader, `{"turn_id":"`+turnID+`"}`)
		s, err := exec.DoStream(ctx, req)
		require.NoError(t, err)
		for s.Next() {
		}
		require.NoError(t, s.Err())
		require.NoError(t, s.Close())
		return <-frames, gjson.GetBytes(req.Body, "input").Raw
	}
}
