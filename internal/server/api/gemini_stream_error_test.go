// 职责: 验证 Gemini alt=sse 流内错误只输出 data 行，使用整数 code 与 details 数组。
// 关联文件:
//
//	internal/server/api/gemini.go
//	llm/transformer/gemini/inbound.go
//	llm/transformer/gemini/model.go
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

type geminiFailingStream struct {
	err error
}

func (s *geminiFailingStream) Next() bool                       { return false }
func (s *geminiFailingStream) Current() *httpclient.StreamEvent { return nil }
func (s *geminiFailingStream) Err() error                       { return s.err }
func (s *geminiFailingStream) Close() error                     { return nil }

func TestGeminiStreamErrorUsesDataOnlyEvent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/mock:streamGenerateContent?alt=sse", nil)

	WriteGeminiSSEStream(c, &geminiFailingStream{err: errors.New("boom")})

	body := rec.Body.String()
	require.NotContains(t, body, "event:")
	require.Contains(t, body, "data: ")

	payload := ""
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if gjson.Get(line, "error").IsObject() {
			payload = line
			break
		}
	}
	require.NotEmpty(t, payload, body)
	require.Equal(t, gjson.Number, gjson.Get(payload, "error.code").Type)
	require.EqualValues(t, http.StatusInternalServerError, gjson.Get(payload, "error.code").Int())
	require.Equal(t, "INTERNAL", gjson.Get(payload, "error.status").String())
	require.True(t, gjson.Get(payload, "error.details").IsArray())
}
