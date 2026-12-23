// 职责: 测量相同多轮对话通过 HTTP 全量请求与 WebSocket 增量请求发送的 JSON 负载。
// 关联文件:
//
//	llm/transformer/openai/responses/http_executor.go
//	llm/transformer/openai/responses/websocket_executor.go
//
// 注意事项: 分别统计解码后的 JSON 和本地上游从 TCP 读取的字节，不含 TLS 开销。
package responses

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

const transferDeflate = "websocket_deflate"

type transferListener struct {
	net.Listener

	received atomic.Int64
}

func (l *transferListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &transferConn{Conn: c, received: &l.received}, nil
}

type transferConn struct {
	net.Conn

	received *atomic.Int64
}

func (c *transferConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.received.Add(int64(n))
	return n, err
}

func BenchmarkResponsesRequestTransfer(b *testing.B) {
	for _, replay := range []struct {
		name         string
		omitMetadata bool
	}{
		{name: "complete_replay"},
		{name: "replay_without_output_metadata", omitMetadata: true},
	} {
		b.Run(replay.name, func(b *testing.B) {
			turns := responsesTransferTurns(b, replay.omitMetadata)
			for _, transport := range []string{TransportHTTP, TransportWebSocket, transferDeflate} {
				b.Run(transport, func(b *testing.B) {
					benchmarkResponsesTransfer(b, transport, turns)
				})
			}
		})
	}
}

type responsesTransferTurn struct {
	body       []byte
	completed  []byte
	responseID string
	inputCount int
}

func responsesTransferTurns(b *testing.B, omitMetadata bool) []responsesTransferTurn {
	b.Helper()

	const turnCount = 8
	turns := make([]responsesTransferTurn, 0, turnCount)
	input := []any{map[string]any{
		"type": "message", "role": "user",
		"content": "Review the simulated build and identify the cause of each warning.\n" +
			strings.Repeat("For each warning, record the affected package, relevant build stage, and proposed fix.\n", 160),
	}}
	for i := range turnCount {
		responseID := fmt.Sprintf("resp_transfer_%d", i)
		callID := fmt.Sprintf("call_transfer_%d", i)
		var output, nextInput map[string]any
		if i%2 == 0 {
			// Vary each record so a single repeated line cannot dominate the
			// compression result. No user data is needed for this workload.
			var log strings.Builder
			for j := range 144 {
				artifact := fmt.Sprintf("stage-%d/package-%d", i, j)
				fmt.Fprintf(&log, "warning: %s reused an artifact with digest %x\n", artifact, sha256.Sum256([]byte(artifact)))
			}
			output = map[string]any{
				"type": "function_call", "call_id": callID, "name": "read_build_log",
				"arguments": fmt.Sprintf(`{"stage":%d}`, i/2+1),
			}
			nextInput = map[string]any{
				"type": "function_call_output", "call_id": callID,
				"output": log.String(),
			}
		} else {
			output = map[string]any{
				"type": "message", "role": "assistant", "content": []any{map[string]any{
					"type": "output_text", "text": "The package manifest and cached artifact record different revisions.", "annotations": []any{},
				}},
			}
			nextInput = map[string]any{
				"type": "message", "role": "user", "content": "Check the next build stage for related warnings.",
			}
		}
		output["id"] = fmt.Sprintf("item_transfer_%d", i)
		output["status"] = "completed"

		body, err := json.Marshal(map[string]any{
			"model": "transfer-benchmark", "stream": true, "store": false, "input": input,
			"tools": json.RawMessage(`[{"type":"function","name":"read_build_log","parameters":{"type":"object","properties":{"stage":{"type":"integer"}},"required":["stage"]}}]`),
		})
		require.NoError(b, err)
		completed, err := json.Marshal(map[string]any{
			"type": "response.completed", "response": map[string]any{
				"id": responseID, "object": "response", "status": "completed", "output": []any{output},
			},
		})
		require.NoError(b, err)
		turns = append(turns, responsesTransferTurn{
			body: body, completed: completed, responseID: responseID, inputCount: len(input),
		})

		if omitMetadata {
			delete(output, "id")
			delete(output, "status")
		}
		input = append(input, output, nextInput)
	}
	return turns
}

func benchmarkResponsesTransfer(b *testing.B, transport string, turns []responsesTransferTurn) {
	b.Helper()

	var requestIndex atomic.Uint64
	payloads := make(chan []byte, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if transport != TransportHTTP {
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionNoContextTakeover})
			if err != nil {
				b.Errorf("accept local websocket: %v", err)
				return
			}
			defer conn.CloseNow()
			conn.SetReadLimit(-1)
			for _, turn := range turns {
				_, payload, err := conn.Read(r.Context())
				if err != nil {
					b.Errorf("read local websocket request: %v", err)
					return
				}
				payloads <- payload
				if err := conn.Write(r.Context(), websocket.MessageText, turn.completed); err != nil {
					b.Errorf("write local websocket response: %v", err)
					return
				}
			}
			return
		}
		payload, err := io.ReadAll(r.Body)
		if err != nil {
			b.Errorf("read local HTTP request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		payloads <- payload
		turn := turns[(requestIndex.Add(1)-1)%uint64(len(turns))]
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "event: response.completed\ndata: %s\n\n", turn.completed)
	}))
	listener := &transferListener{Listener: server.Listener}
	server.Listener = listener
	server.Start()
	defer server.Close()

	client := httpclient.NewHttpClientWithClient(server.Client())
	sizes := make([]int64, len(turns))
	runTranscript := func() {
		httpOutbound := &OutboundTransformer{config: &Config{Transport: TransportHTTP}}
		executor := httpOutbound.CustomizeExecutor(client)
		if transport != TransportHTTP {
			newExecutor := NewWebSocketExecutor
			if transport == transferDeflate {
				newExecutor = NewWebSocketExecutorWithCompression
			}
			ws := newExecutor(client)
			defer ws.Close()
			executor = ws
		}
		ctx, cancel := context.WithTimeout(shared.WithSessionID(webSocketTestContext(), "transfer-benchmark"), 5*time.Second)
		defer cancel()
		for i, turn := range turns {
			stream, err := executor.DoStream(ctx, &httpclient.Request{
				Method: http.MethodPost, URL: server.URL + "/v1/responses", ContentType: "application/json", Body: turn.body,
			})
			require.NoError(b, err)
			require.True(b, stream.Next(), "receive completion for turn %d: %v", i+1, stream.Err())
			require.Equal(b, turn.responseID, gjson.GetBytes(stream.Current().Data, "response.id").String())
			require.False(b, stream.Next())
			require.NoError(b, stream.Err())
			require.NoError(b, stream.Close())

			var payload []byte
			select {
			case payload = <-payloads:
			case <-ctx.Done():
				b.Fatal(ctx.Err())
			}
			wantInputCount, wantPreviousID := turn.inputCount, ""
			if transport != TransportHTTP && i > 0 {
				wantInputCount, wantPreviousID = 1, turns[i-1].responseID
			}
			require.Equal(b, wantPreviousID, gjson.GetBytes(payload, "previous_response_id").String())
			require.Equal(b, wantInputCount, int(gjson.GetBytes(payload, "input.#").Int()))
			sizes[i] += int64(len(payload))
		}
	}
	for b.Loop() {
		runTranscript()
	}

	var total int64
	for _, size := range sizes {
		total += size
	}
	b.ReportAllocs()
	b.ReportMetric(float64(listener.received.Load())/float64(b.N*len(turns)), "wire-B/turn")
	b.ReportMetric(float64(total)/float64(b.N*len(turns)), "B/turn")
	b.ReportMetric(float64(total-sizes[0])/float64(b.N*(len(turns)-1)), "B/continuation")
}
