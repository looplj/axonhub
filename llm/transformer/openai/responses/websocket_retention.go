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
	"reflect"
	"strings"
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
func fingerprintWebSocketInput(input []any, previous webSocketInput) (webSocketInput, bool, error) {
	h := sha256.New()
	encoder := json.NewEncoder(h)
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
func (turn webSocketTurn) suffix(input []any) ([]any, bool) {
	decoded, err := decodeJSONValue(bytes.NewReader(turn.output))
	output, ok := decoded.([]any)
	if err != nil || !ok || len(input) <= turn.input.count+len(output) {
		return nil, false
	}
	tail := input[turn.input.count:]
	for i, item := range output {
		if !reflect.DeepEqual(item, tail[i]) {
			return nil, false
		}
	}
	return tail[len(output):], true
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
