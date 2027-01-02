package middleware

import (
	"bytes"
	"compress/gzip"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/tracing"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestWithMaxRequestBodySize(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("enforces raw and decompressed body limits", func(t *testing.T) {
		router := gin.New()
		router.Use(WithMaxRequestBodySize(128))

		var readErr error
		router.POST("/v1/responses", func(c *gin.Context) {
			_, readErr = httpclient.ReadHTTPRequest(c.Request)
			if errors.Is(readErr, httpclient.ErrRequestBodyTooLarge) {
				c.Status(http.StatusRequestEntityTooLarge)
				return
			}
			c.Status(http.StatusOK)
		})

		// Exact raw body succeeds.
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(bytes.Repeat([]byte("a"), 128))))
		require.Equal(t, http.StatusOK, rec.Code)
		require.NoError(t, readErr)

		// Oversized raw body fails via http.MaxBytesReader.
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(bytes.Repeat([]byte("a"), 129))))
		require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
		require.ErrorIs(t, readErr, httpclient.ErrRequestBodyTooLarge)
		require.Contains(t, readErr.Error(), "limit: 128 bytes")

		// Small gzip payload expanding beyond limit fails during decompression.
		var gz bytes.Buffer
		w := gzip.NewWriter(&gz)
		_, err := w.Write(bytes.Repeat([]byte("a"), 512))
		require.NoError(t, err)
		require.NoError(t, w.Close())
		require.Less(t, gz.Len(), 128)

		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(gz.Bytes()))
		req.Header.Set("Content-Encoding", "gzip")
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
		require.ErrorIs(t, readErr, httpclient.ErrRequestBodyTooLarge)
		require.Contains(t, readErr.Error(), "failed to decompress gzip body")
	})

	t.Run("defers MaxBytesError through WithTrace to protocol handler", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			path string
			cfg  tracing.Config
		}{
			{
				name: "claude code messages trace peek",
				path: "/v1/messages",
				cfg:  tracing.Config{ClaudeCodeTraceEnabled: true},
			},
			{
				name: "extra trace body fields peek",
				path: "/v1/responses",
				cfg:  tracing.Config{ExtraTraceBodyFields: []string{"metadata.trace_id"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				router := gin.New()
				router.Use(WithMaxRequestBodySize(64), WithTrace(tc.cfg, nil))

				reachedHandler := false
				var readErr error
				router.POST(tc.path, func(c *gin.Context) {
					reachedHandler = true
					_, readErr = httpclient.ReadHTTPRequest(c.Request)
					if errors.Is(readErr, httpclient.ErrRequestBodyTooLarge) {
						c.Status(http.StatusRequestEntityTooLarge)
						return
					}
					c.Status(http.StatusOK)
				})

				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(bytes.Repeat([]byte("x"), 128)))
				router.ServeHTTP(rec, req)

				require.True(t, reachedHandler, "oversized request should reach downstream protocol handler instead of aborting with 400")
				require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
				require.ErrorIs(t, readErr, httpclient.ErrRequestBodyTooLarge)
				require.Contains(t, readErr.Error(), "limit: 64 bytes")
			})
		}
	})

	t.Run("non-positive limit leaves request unbounded", func(t *testing.T) {
		router := gin.New()
		router.Use(WithMaxRequestBodySize(0))

		router.POST("/v1/responses", func(c *gin.Context) {
			got, err := httpclient.ReadHTTPRequest(c.Request)
			require.NoError(t, err)
			require.Len(t, got.Body, 256)
			c.Status(http.StatusOK)
		})

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(bytes.Repeat([]byte("a"), 256))))
		require.Equal(t, http.StatusOK, rec.Code)
	})
}
