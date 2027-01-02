// 职责: 按入站协议写出鉴权 401 错误体，供 API Key 与 Gemini 鉴权中间件共用。
// 关联文件:
//
//	internal/server/middleware/auth.go
//	internal/server/middleware/error.go
//	internal/server/routes.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//
// 注意事项:
//
//	只改错误信封，不改哪些 Key 能通过；管理端与 OpenAPI 保持原信封。
//
// /v1/messages 是 Anthropic 兼容入口，按 Anthropic 信封返回。
package middleware

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/objects"
)

// errorEnvelope selects the client protocol whose error shape is written.
type errorEnvelope int

const (
	// errorEnvelopeLegacy keeps the pre-existing gateway envelope for
	// management and OpenAPI routes.
	errorEnvelopeLegacy errorEnvelope = iota
	errorEnvelopeOpenAI
	errorEnvelopeAnthropic
	errorEnvelopeGemini
)

// requestErrorEnvelope maps the request path to the inbound protocol, mirroring
// the route groups in routes.go.
func requestErrorEnvelope(c *gin.Context) errorEnvelope {
	if c == nil || c.Request == nil {
		return errorEnvelopeLegacy
	}

	path := c.Request.URL.Path

	switch {
	case path == "/v1/messages" || hasRoutePrefix(path, "/anthropic"):
		return errorEnvelopeAnthropic
	case hasRoutePrefix(path, "/v1beta"), hasRoutePrefix(path, "/gemini"):
		return errorEnvelopeGemini
	case hasRoutePrefix(path, "/v1"):
		return errorEnvelopeOpenAI
	default:
		return errorEnvelopeLegacy
	}
}

func hasRoutePrefix(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// AbortWithUnauthorized writes a 401 in the inbound protocol's error shape and
// records the error for access logging.
func AbortWithUnauthorized(c *gin.Context, err error) {
	if c == nil || err == nil {
		return
	}

	_ = c.Error(err)
	c.Abort()
	c.Writer.Header().Set("Content-Type", "application/json")

	message := err.Error()

	switch requestErrorEnvelope(c) {
	case errorEnvelopeOpenAI:
		c.JSON(http.StatusUnauthorized, gin.H{"error": gin.H{
			"message": message,
			"type":    "invalid_request_error",
			"param":   nil,
			"code":    "invalid_api_key",
		}})
	case errorEnvelopeAnthropic:
		requestID, _ := contexts.GetRequestID(c.Request.Context())
		c.JSON(http.StatusUnauthorized, gin.H{
			"type":       "error",
			"error":      gin.H{"type": "authentication_error", "message": message},
			"request_id": requestID,
		})
	case errorEnvelopeGemini:
		c.JSON(http.StatusUnauthorized, gin.H{"error": gin.H{
			"code":    http.StatusUnauthorized,
			"message": message,
			"status":  "UNAUTHENTICATED",
			"details": []map[string]any{},
		}})
	default:
		c.JSON(http.StatusUnauthorized, objects.ErrorResponse{Error: objects.Error{
			Type:    http.StatusText(http.StatusUnauthorized),
			Message: message,
		}})
	}
}
