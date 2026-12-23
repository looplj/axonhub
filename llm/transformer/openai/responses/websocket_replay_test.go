// 职责: 验证 WebSocket 回放时对服务端元数据和函数参数格式的匹配规则。
// 关联文件:
//
//	llm/transformer/openai/responses/websocket_retention.go
//	llm/transformer/openai/responses/websocket_executor.go
package responses

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWebSocketReplayMatchesOnlyLatestOutput(t *testing.T) {
	pc := &pooledWebSocketConn{}
	prepare := func(history string, reused bool) (*webSocketLease, map[string]any) {
		t.Helper()
		payload, err := buildWebSocketCreatePayload([]byte(`{"input":[` + history + `]}`))
		require.NoError(t, err)
		lease := &webSocketLease{pooled: pc, reused: reused}
		require.NoError(t, prepareWebSocketPayloadForLease(payload, lease))
		return lease, payload
	}
	const question = `{"role":"user","content":"go"}`
	const call = `{"type":"function_call","call_id":"c","name":"check","arguments":"{}"}`
	const result = `{"type":"function_call_output","call_id":"c","output":"done"}`
	first, _ := prepare(question, false)
	require.True(t, first.rememberTurn("r1", json.RawMessage(`[{"id":"fc","status":"completed","type":"function_call","call_id":"c","name":"check","arguments":"{ }"}]`)))
	history := question + "," + call + "," + result
	second, delta := prepare(history, true)
	require.Equal(t, "r1", delta["previous_response_id"])
	require.Len(t, delta["input"], 1)
	raw, err := json.Marshal(delta["input"])
	require.NoError(t, err)
	require.JSONEq(t, "["+result+"]", string(raw))

	require.True(t, second.rememberTurn("r2", json.RawMessage(`[{"type":"message","role":"assistant","id":"m","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[],"logprobs":[]}]}]`)))
	history += `,{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]},{"role":"user","content":"next"}`
	_, delta = prepare(history, true)
	require.Equal(t, "r2", delta["previous_response_id"])
	require.Len(t, delta["input"], 1)
	// Formatting differences are only allowed on the latest output.
	_, reformatted := prepare(strings.Replace(history, `"arguments":"{}"`, `"arguments":"{ }"`, 1), true)
	require.NotContains(t, reformatted, "previous_response_id")
	require.Len(t, reformatted["input"], 5)

	// Reintroducing the ID in older history is an edit, even though that ID
	// was optional when the function call was the newest output.
	_, full := prepare(strings.Replace(history, `"name":"check"`, `"id":"fc","name":"check"`, 1), true)
	require.NotContains(t, full, "previous_response_id")
	require.Len(t, full["input"], 5)
}

func TestWebSocketReplayOutputDifferences(t *testing.T) {
	const tool = `{"type":"function_call","id":"fc","status":"completed","call_id":"c","name":"run","arguments":"{}"}`
	withArgs := func(args string) string {
		encoded, err := json.Marshal(args)
		require.NoError(t, err)
		return strings.Replace(tool, `"{}"`, string(encoded), 1)
	}
	const message = `{"type":"message","role":"assistant","id":"m","content":[{"type":"output_text","text":"ok","annotations":[]}]}`
	const reasoning = `{"type":"reasoning","id":"r","summary":[],"encrypted_content":"opaque"}`
	const custom = `{"type":"custom_tool_call","id":"tc","name":"edit","call_id":"c","input":"code"}`
	noID := func(s, id string) string { return strings.Replace(s, `"id":"`+id+`",`, "", 1) }
	for _, tc := range []struct {
		name, output, replay string
		match                bool
	}{
		{"custom tool", custom, noID(custom, "tc"), true},
		{"reasoning", reasoning, noID(reasoning, "r"), true},
		{"id changed", tool, strings.Replace(tool, `"fc"`, `"other"`, 1), false},
		{"status changed", tool, strings.Replace(tool, "completed", "incomplete", 1), false},
		{"incomplete omitted", strings.Replace(tool, "completed", "incomplete", 1), strings.Replace(tool, `"status":"completed",`, "", 1), false},
		{"call changed", tool, strings.Replace(noID(tool, "fc"), `"c"`, `"d"`, 1), false},
		{"argument whitespace", withArgs(" \n{ \"a\": [1,\t2] }\r\n"), withArgs(`{"a":[1,2]}`), true},
		{"string whitespace", withArgs(`{"s":"a b"}`), withArgs(`{"s":"ab"}`), false},
		{"key order", withArgs(`{"a":1,"b":2}`), withArgs(`{"b":2,"a":1}`), false},
		{"duplicate key", withArgs(`{"a":1,"a":2}`), withArgs(`{"a":2}`), false},
		{"number spelling", withArgs(`{"n":1.0}`), withArgs(`{"n":1}`), false},
		{"escape spelling", withArgs(`{"s":"\u0061"}`), withArgs(`{"s":"a"}`), false},
		{"malformed arguments", withArgs(`{"n":1 2}`), withArgs(`{"n":12}`), false},
		{"trailing value", withArgs(`{} {}`), withArgs(`{}{}`), false},
		{"custom tool whitespace", strings.Replace(custom, "code", "{ }", 1), strings.Replace(custom, "code", "{}", 1), false},
		{"arguments changed", tool, strings.Replace(noID(tool, "fc"), "{}", "[]", 1), false},
		{"custom input", custom, strings.Replace(noID(custom, "tc"), "code", "edit", 1), false},
		{"text changed", message, strings.Replace(noID(message, "m"), "ok", "no", 1), false},
		{"annotation omitted", strings.Replace(message, "[]", "[{}]", 1), strings.Replace(message, `,"annotations":[]`, "", 1), false},
		{"phase omitted", strings.Replace(message, `"id":"m"`, `"phase":"commentary"`, 1), noID(message, "m"), false},
		{"no opaque identity", `{"id":"r","type":"reasoning","summary":[]}`, `{"type":"reasoning","summary":[]}`, false},
		{"reasoning changed", reasoning, strings.Replace(noID(reasoning, "r"), "opaque", "other", 1), false},
		{"reasoning omitted", reasoning + "," + tool, tool, false},
		{"reordered", reasoning + "," + tool, tool + "," + reasoning, false},
		{"unknown output", `{"type":"future","id":"x"}`, `{"type":"future"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := webSocketTurn{output: json.RawMessage("[" + tc.output + "]")}
			payload, err := buildWebSocketCreatePayload([]byte(`{"input":[` + tc.replay + `,{"role":"user","content":"next"}]}`))
			require.NoError(t, err)
			before, err := json.Marshal(payload)
			require.NoError(t, err)
			items, valid := payload["input"].([]any)
			require.True(t, valid)
			_, ok := turn.suffix(items)
			require.Equal(t, tc.match, ok)
			after, err := json.Marshal(payload)
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}

func TestWebSocketReplayRequiresSelfContainedHistory(t *testing.T) {
	for _, tc := range []struct{ name, first, second string }{
		{"different model", `"model":"a"`, `"model":"b"`},
		{"past conversation", `"conversation":"conv"`, `"store":false`},
		{"new conversation", `"store":false`, `"conversation":"conv"`},
		{"past prompt", `"prompt":{"id":"p"}`, `"store":false`},
		{"new prompt", `"store":false`, `"prompt":{"id":"p"}`},
		{"managed context", `"context_management":[]`, `"context_management":[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pc := &pooledWebSocketConn{}
			first, err := buildWebSocketCreatePayload([]byte(`{"input":[{"role":"user","content":"a"}],` + tc.first + `}`))
			require.NoError(t, err)
			lease := &webSocketLease{pooled: pc}
			require.NoError(t, prepareWebSocketPayloadForLease(first, lease))
			require.True(t, lease.rememberTurn("resp", json.RawMessage("[]")))
			second, err := buildWebSocketCreatePayload([]byte(`{"input":[{"role":"user","content":"a"},{"role":"user","content":"b"}],` + tc.second + `}`))
			require.NoError(t, err)
			require.NoError(t, prepareWebSocketPayloadForLease(second, &webSocketLease{pooled: pc, reused: true}))
			require.NotContains(t, second, "previous_response_id")
			require.Len(t, second["input"], 2)
		})
	}
}
