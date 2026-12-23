// 职责: 验证仅官方 Codex WebSocket 请求协商压缩且兼容未启用压缩的服务端。
// 关联文件:
//
//	llm/transformer/openai/codex/outbound.go
//	llm/transformer/openai/responses/websocket_dial.go
package codex

import (
	"context"
	"encoding/json"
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
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

func TestCodexWebSocketCompression(t *testing.T) {
	for _, tc := range []struct {
		name             string
		official, accept bool
	}{
		{"negotiated", true, true},
		{"declined", true, false},
		{"relay", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			const extension = "Sec-Websocket-Extensions"
			const method = "permessage-deflate"
			text := strings.Repeat("tool result\n", 100000)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.NotContains(t, r.Header.Get(extension), "client-extension")
				assert.Equal(t, tc.official, strings.Contains(r.Header.Get(extension), method))
				opts := &websocket.AcceptOptions{}
				if tc.accept {
					opts.CompressionMode = websocket.CompressionNoContextTakeover
				}
				conn, err := websocket.Accept(w, r, opts)
				if !assert.NoError(t, err) {
					return
				}
				defer conn.CloseNow()
				conn.SetReadLimit(2 << 20)
				_, body, err := conn.Read(ctx)
				if !assert.NoError(t, err) {
					return
				}
				assert.Equal(t, text, gjson.GetBytes(body, "input.0.content").String())
				assert.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[]}}`)))
			}))
			defer server.Close()

			// Use a loopback request URL even for the official transformer.
			baseURL := server.URL
			if tc.official {
				baseURL = codexBaseURL
			}
			tr, err := NewOutboundTransformer(Params{BaseURL: baseURL, Transport: responses.TransportWebSocket, TokenProvider: staticTokenGetter{}})
			require.NoError(t, err)
			defer tr.Stop()
			exec := tr.CustomizeExecutor(httpclient.NewHttpClientWithClient(server.Client()))
			body, err := json.Marshal(map[string]any{"input": []any{map[string]string{"role": "user", "content": text}}})
			require.NoError(t, err)
			var negotiated string
			stream, err := exec.DoStream(ctx, &httpclient.Request{
				URL: server.URL, Body: body,
				Headers:           http.Header{extension: []string{"client-extension"}},
				OnResponseHeaders: func(_ context.Context, h http.Header) { negotiated = h.Get(extension) },
			})
			require.NoError(t, err)
			defer stream.Close()
			require.True(t, stream.Next())
			require.False(t, stream.Next())
			require.NoError(t, stream.Err())
			require.Equal(t, tc.accept && tc.official, strings.Contains(negotiated, method))
		})
	}
}
