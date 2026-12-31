// 职责: 记录上游 WebSocket 的输入指纹和最近一次输出，识别可增量发送的历史。
// 关联文件:
//
//	llm/transformer/openai/responses/websocket_executor.go
//	llm/transformer/shared/responses_lane.go
//
// 注意事项:
//
//	只在原连接内匹配，无法确认历史时发送完整输入。保留预算不影响显式续传的响应 ID。
package responses

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/google/uuid"
)

// A completed turn keeps no copy of the client's input, including inline media.
// Its output is immutable and owned by the terminal event decoder.
type webSocketTurn struct {
	input  webSocketInput
	output json.RawMessage
}

type webSocketInput struct {
	count  int
	digest [sha256.Size]byte
}

// Hash the previous prefix and the entire new input in one pass. The encoder
// sorts object keys and separates items with newlines. UseNumber at decode time
// preserves numeric lexemes even for integers beyond float64 precision.
func fingerprintWebSocketInput(model any, input []any, previous webSocketInput) (webSocketInput, bool, error) {
	h := sha256.New()
	encoder := json.NewEncoder(h)
	// Converted requests can share a session without a ResponsesAttempt
	// supplying a model to the connection pool key.
	if err := encoder.Encode(model); err != nil {
		return webSocketInput{}, false, fmt.Errorf("encode websocket model: %w", err)
	}
	matches := false
	for i, item := range input {
		if err := encoder.Encode(item); err != nil {
			return webSocketInput{}, false, fmt.Errorf("encode websocket input: %w", err)
		}
		if i+1 == previous.count {
			matches = bytes.Equal(h.Sum(nil), previous.digest[:])
		}
	}
	next := webSocketInput{count: len(input)}
	h.Sum(next.digest[:0])
	return next, matches, nil
}

// Only the last server output may be replayed in a different representation.
// All earlier items have already matched the exact input fingerprint.
func (turn webSocketTurn) suffix(input []any, codexTurnID string) ([]any, bool) {
	decoded, err := decodeJSONValue(bytes.NewReader(turn.output))
	output, ok := decoded.([]any)
	if err != nil || !ok || len(input) <= turn.input.count+len(output) {
		return nil, false
	}
	tail := input[turn.input.count:]
	for i, item := range output {
		if !matchesReplayedOutput(item, tail[i], codexTurnID) {
			return nil, false
		}
	}
	return tail[len(output):], true
}

// Normalize only the freshly decoded server item. The original client input
// must remain intact if a later item requires a full replay.
func matchesReplayedOutput(item, replay any, codexTurnID string) bool {
	server, ok := item.(map[string]any)
	client, clientOK := replay.(map[string]any)
	if !ok || !clientOK {
		return false
	}
	switch server["type"] {
	case "message":
		if server["role"] != "assistant" {
			return reflect.DeepEqual(server, client)
		}
		omitEmptyTextMetadata(server, client)
	case "reasoning":
		// Without the opaque reasoning state the ID can be the only identity.
		if encrypted, _ := server["encrypted_content"].(string); encrypted == "" {
			return reflect.DeepEqual(server, client)
		}
	case "function_call":
		args, hasArgs := server["arguments"].(string)
		replayed, hasReplay := client["arguments"].(string)
		if hasArgs && hasReplay && args != replayed && equalJSONExceptWhitespace(args, replayed) {
			server["arguments"] = replayed
		}
	case "custom_tool_call":
		// Custom tool input is opaque.
	default:
		return reflect.DeepEqual(server, client)
	}

	if codexTurnID != "" && server["type"] != "custom_tool_call" {
		omitCodexReplayMetadata(server, client, codexTurnID)
	}
	id, _ := server["id"].(string)
	if _, sent := client["id"]; !sent && id != "" {
		delete(server, "id")
	}
	if _, sent := client["status"]; !sent && server["status"] == "completed" {
		delete(server, "status")
	}
	return reflect.DeepEqual(server, client)
}

func codexHandshakeTurnID(headers http.Header) string {
	var meta struct {
		TurnID string `json:"turn_id"`
	}
	if json.Unmarshal([]byte(headers.Get("X-Codex-Turn-Metadata")), &meta) != nil ||
		len(meta.TurnID) != 36 || uuid.Validate(meta.TurnID) != nil {
		return ""
	}
	return meta.TurnID
}

// Codex stamps its output with the upgrade's turn ID. Clients that reconstruct
// items may omit these annotations. Preserve explicit values and unknown fields
// so differences still force a full replay.
func omitCodexReplayMetadata(server, client map[string]any, turnID string) {
	if _, sent := client["metadata"]; !sent {
		meta, _ := server["metadata"].(map[string]any)
		if len(meta) == 1 && meta["turn_id"] == turnID {
			delete(server, "metadata")
		}
	}

	const internal = "internal_chat_message_metadata_passthrough"
	if _, sent := client[internal]; sent {
		return
	}
	meta, _ := server[internal].(map[string]any)
	if meta["turn_id"] != turnID {
		return
	}
	created, _ := meta["create_time"].(json.Number)
	if timestamp, err := created.Float64(); err != nil || timestamp <= 0 {
		return
	}
	if len(meta) == 3 && server["type"] == "message" {
		count, _ := meta["content_token_count"].(json.Number)
		if tokens, err := count.Int64(); err != nil || tokens < 0 {
			return
		}
	} else if len(meta) != 2 {
		return
	}
	delete(server, internal)
}

// Compact preserves key order, duplicate keys, escapes and number spelling.
// Decoding into maps would accept more than whitespace changes.
func equalJSONExceptWhitespace(a, b string) bool {
	var left, right bytes.Buffer
	return json.Compact(&left, []byte(a)) == nil &&
		json.Compact(&right, []byte(b)) == nil &&
		bytes.Equal(left.Bytes(), right.Bytes())
}

func omitEmptyTextMetadata(server, client map[string]any) {
	parts, _ := server["content"].([]any)
	replayed, _ := client["content"].([]any)
	if len(parts) != len(replayed) {
		return
	}
	for i, part := range parts {
		text, ok := part.(map[string]any)
		want, valid := replayed[i].(map[string]any)
		if !ok || !valid || text["type"] != "output_text" {
			continue
		}
		for _, name := range []string{"annotations", "logprobs"} {
			values, array := text[name].([]any)
			if _, sent := want[name]; !sent && array && len(values) == 0 {
				delete(text, name)
			}
		}
	}
}

func (pc *pooledWebSocketConn) rememberTurn(turn webSocketTurn, responseID string, limit int) bool {
	if strings.TrimSpace(responseID) == "" {
		return false
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if pc.closed {
		return false
	}
	pc.lastResponseID = strings.TrimSpace(responseID)
	size := 0
	if turn.input.count != 0 {
		size = sha256.Size + len(turn.output)
	}
	if (limit > 0 && size > limit) || (pc.budget != nil && !pc.budget.Replace(pc.retainedBytes, size)) {
		if pc.budget != nil {
			pc.budget.Replace(pc.retainedBytes, 0)
		}
		pc.lastTurn, pc.retainedBytes = webSocketTurn{}, 0
		return false
	}
	pc.lastTurn = turn
	pc.retainedBytes = size
	return true
}

func (l *webSocketLease) rememberTurn(responseID string, output json.RawMessage) bool {
	if l == nil || l.pooled == nil {
		return false
	}
	limit := 0
	if l.owner != nil {
		limit = l.owner.maxRetainedTurn
	}
	if l.native || l.nextInput.count == 0 || len(output) == 0 {
		return l.pooled.rememberTurn(webSocketTurn{}, responseID, limit)
	}
	return l.pooled.rememberTurn(webSocketTurn{input: l.nextInput, output: output}, responseID, limit)
}
