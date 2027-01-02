// 职责: 验证 Anthropic 流内错误使用 Anthropic 事件信封并带上网关请求 ID。
// 关联文件:
//
//	internal/server/api/anthropic.go
//	llm/transformer/anthropic/inbound.go
//	llm/httpclient/request_id.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm/httpclient"
)

type anthropicFailingStream struct {
	err error
}

func (s *anthropicFailingStream) Next() bool                       { return false }
func (s *anthropicFailingStream) Current() *httpclient.StreamEvent { return nil }
func (s *anthropicFailingStream) Err() error                       { return s.err }
func (s *anthropicFailingStream) Close() error                     { return nil }

func TestAnthropicStreamErrorUsesAnthropicEnvelope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx := httpclient.WithRequestID(t.Context(), "gw-stream-1")
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(ctx)

	writeAnthropicSSEStream(c, &anthropicFailingStream{err: errors.New("boom")}, SSEKeepAliveConfig{}, sseHeartbeatAnthropic)

	body := rec.Body.String()
	require.Contains(t, body, "event:error")

	payload := ""
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if gjson.Get(line, "error").IsObject() {
			payload = line
			break
		}
	}
	require.NotEmpty(t, payload, body)
	require.Equal(t, "error", gjson.Get(payload, "type").String())
	require.Equal(t, "api_error", gjson.Get(payload, "error.type").String())
	require.Equal(t, "gw-stream-1", gjson.Get(payload, "request_id").String())
}
