// 职责: 验证鉴权 401 按入站协议返回官方错误信封，管理端保持原有信封。
// 关联文件:
//
//	internal/server/middleware/auth.go
//	internal/server/middleware/error.go
//	internal/server/middleware/protocol_errors.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/server/biz"
)

func TestAuth401UsesInboundProtocolEnvelope(t *testing.T) {
	gin.SetMode(gin.TestMode)

	router := gin.New()
	router.Use(WithStrictAPIKeyConfig(&biz.AuthService{}, nil))
	handler := func(c *gin.Context) { c.Status(http.StatusOK) }
	router.POST("/v1/chat/completions", handler)
	router.POST("/v1/messages", handler)
	router.POST("/anthropic/v1/messages", handler)
	router.POST("/v1beta/models/mock:generateContent", handler)
	router.POST("/gemini/v1/models/mock:generateContent", handler)
	router.POST("/admin/graphql", handler)

	tests := []struct {
		name      string
		method    string
		path      string
		adminMode bool
		check     func(t *testing.T, body []byte)
	}{
		{
			name:   "openai",
			method: http.MethodPost,
			path:   "/v1/chat/completions",
			check: func(t *testing.T, body []byte) {
				require.Equal(t, "invalid_request_error", gjson.GetBytes(body, "error.type").String())
				require.Equal(t, "invalid_api_key", gjson.GetBytes(body, "error.code").String())
				require.True(t, gjson.GetBytes(body, "error.param").Exists())
			},
		},
		{
			name:   "anthropic via messages",
			method: http.MethodPost,
			path:   "/v1/messages",
			check: func(t *testing.T, body []byte) {
				require.Equal(t, "error", gjson.GetBytes(body, "type").String())
				require.Equal(t, "authentication_error", gjson.GetBytes(body, "error.type").String())
				require.True(t, gjson.GetBytes(body, "request_id").Exists())
			},
		},
		{
			name:   "anthropic prefix",
			method: http.MethodPost,
			path:   "/anthropic/v1/messages",
			check: func(t *testing.T, body []byte) {
				require.Equal(t, "error", gjson.GetBytes(body, "type").String())
				require.Equal(t, "authentication_error", gjson.GetBytes(body, "error.type").String())
			},
		},
		{
			name:   "gemini v1beta",
			method: http.MethodPost,
			path:   "/v1beta/models/mock:generateContent",
			check: func(t *testing.T, body []byte) {
				require.EqualValues(t, http.StatusUnauthorized, gjson.GetBytes(body, "error.code").Int())
				require.Equal(t, "UNAUTHENTICATED", gjson.GetBytes(body, "error.status").String())
				require.True(t, gjson.GetBytes(body, "error.details").IsArray())
			},
		},
		{
			name:   "gemini versioned",
			method: http.MethodPost,
			path:   "/gemini/v1/models/mock:generateContent",
			check: func(t *testing.T, body []byte) {
				require.EqualValues(t, http.StatusUnauthorized, gjson.GetBytes(body, "error.code").Int())
				require.Equal(t, "UNAUTHENTICATED", gjson.GetBytes(body, "error.status").String())
			},
		},
		{
			name:      "management keeps legacy envelope",
			method:    http.MethodPost,
			path:      "/admin/graphql",
			adminMode: true,
			check: func(t *testing.T, body []byte) {
				require.Equal(t, "Unauthorized", gjson.GetBytes(body, "error.type").String())
				require.False(t, gjson.GetBytes(body, "error.param").Exists())
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusUnauthorized, rec.Code)
			tt.check(t, rec.Body.Bytes())
		})
	}
}
