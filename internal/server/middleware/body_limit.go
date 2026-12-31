package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/llm/httpclient"
)

// WithMaxRequestBodySize enforces the server's configured inbound request body
// size limit on both raw HTTP reads (via http.MaxBytesReader) and decompressed
// payloads (via httpclient.WithMaxRequestBodySize). Non-positive limits leave
// the request unbounded.
func WithMaxRequestBodySize(limit int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if limit <= 0 {
			c.Next()
			return
		}

		ctx := httpclient.WithMaxRequestBodySize(c.Request.Context(), limit)
		c.Request = c.Request.WithContext(ctx)
		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		}

		c.Next()
	}
}
