package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	doubao "github.com/looplj/axonhub/llm/transformer/doubao"
	"github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/interactions"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

type failingReadCloser struct {
	err error
}

func (r failingReadCloser) Read([]byte) (int, error) {
	return 0, r.err
}

func (r failingReadCloser) Close() error {
	return nil
}

func gzipCompress(t *testing.T, data []byte) []byte {
	t.Helper()

	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	_, err := writer.Write(data)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return buf.Bytes()
}

func TestModelEndpoints_Return413OnOversizedRequestBody(t *testing.T) {
	const testLimit int64 = 128

	oversizedBody := bytes.Repeat([]byte("a"), int(testLimit)+1)
	oversizedGzip := gzipCompress(t, bytes.Repeat([]byte("a"), int(testLimit)*4))
	require.Less(t, len(oversizedGzip), int(testLimit))

	tests := []struct {
		name            string
		path            string
		contentEncoding string
		body            []byte
		invoke          gin.HandlerFunc
		assertBody      func(t *testing.T, body []byte)
	}{
		{
			name: "openai chat completions raw",
			path: "/v1/chat/completions",
			body: oversizedBody,
			invoke: func(c *gin.Context) {
				handlers := &ChatCompletionHandlers{
					ChatCompletionOrchestrator: &orchestrator.ChatCompletionOrchestrator{
						Inbound: openai.NewInboundTransformer(),
					},
				}
				handlers.ChatCompletion(c)
			},
			assertBody: func(t *testing.T, body []byte) {
				assert.Equal(t, errTypeRequestTooLarge, gjson.GetBytes(body, "error.type").String())
				assert.Equal(t, errCodeRequestTooLarge, gjson.GetBytes(body, "error.code").String())
				assert.Contains(t, gjson.GetBytes(body, "error.message").String(), "limit: 128 bytes")
			},
		},
		{
			name:            "openai responses gzip",
			path:            "/v1/responses",
			contentEncoding: "gzip",
			body:            oversizedGzip,
			invoke: func(c *gin.Context) {
				handlers := &ChatCompletionHandlers{
					ChatCompletionOrchestrator: &orchestrator.ChatCompletionOrchestrator{
						Inbound: responses.NewInboundTransformer(),
					},
				}
				handlers.ChatCompletion(c)
			},
			assertBody: func(t *testing.T, body []byte) {
				assert.Equal(t, errTypeRequestTooLarge, gjson.GetBytes(body, "error.type").String())
				assert.Equal(t, errCodeRequestTooLarge, gjson.GetBytes(body, "error.code").String())
				assert.Contains(t, gjson.GetBytes(body, "error.message").String(), "failed to decompress gzip body")
				assert.Contains(t, gjson.GetBytes(body, "error.message").String(), "limit: 128 bytes")
			},
		},
		{
			name: "openai responses compact",
			path: "/v1/responses/compact",
			body: oversizedBody,
			invoke: func(c *gin.Context) {
				handlers := &ChatCompletionHandlers{
					ChatCompletionOrchestrator: &orchestrator.ChatCompletionOrchestrator{
						Inbound: responses.NewCompactInboundTransformer(),
					},
				}
				handlers.ChatCompletion(c)
			},
			assertBody: func(t *testing.T, body []byte) {
				assert.Equal(t, errTypeRequestTooLarge, gjson.GetBytes(body, "error.type").String())
				assert.Equal(t, errCodeRequestTooLarge, gjson.GetBytes(body, "error.code").String())
				assert.Contains(t, gjson.GetBytes(body, "error.message").String(), "limit: 128 bytes")
			},
		},
		{
			name: "openai speech",
			path: "/v1/audio/speech",
			body: oversizedBody,
			invoke: func(c *gin.Context) {
				handlers := &OpenAIHandlers{
					SpeechHandlers: &ChatCompletionHandlers{
						ChatCompletionOrchestrator: &orchestrator.ChatCompletionOrchestrator{
							Inbound: openai.NewSpeechInboundTransformer(),
						},
					},
				}
				handlers.CreateSpeech(c)
			},
			assertBody: func(t *testing.T, body []byte) {
				assert.Equal(t, errTypeRequestTooLarge, gjson.GetBytes(body, "error.type").String())
				assert.Equal(t, errCodeRequestTooLarge, gjson.GetBytes(body, "error.code").String())
				assert.Contains(t, gjson.GetBytes(body, "error.message").String(), "limit: 128 bytes")
			},
		},
		{
			name: "openai video",
			path: "/v1/videos",
			body: oversizedBody,
			invoke: func(c *gin.Context) {
				handlers := &OpenAIHandlers{
					VideoHandlers: &ChatCompletionHandlers{
						ChatCompletionOrchestrator: &orchestrator.ChatCompletionOrchestrator{
							Inbound: openai.NewVideoInboundTransformer(),
						},
					},
				}
				handlers.CreateVideo(c)
			},
			assertBody: func(t *testing.T, body []byte) {
				assert.Equal(t, errTypeRequestTooLarge, gjson.GetBytes(body, "error.type").String())
				assert.Equal(t, errCodeRequestTooLarge, gjson.GetBytes(body, "error.code").String())
				assert.Contains(t, gjson.GetBytes(body, "error.message").String(), "limit: 128 bytes")
			},
		},
		{
			name: "anthropic messages",
			path: "/v1/messages",
			body: oversizedBody,
			invoke: func(c *gin.Context) {
				handlers := &ChatCompletionHandlers{
					ChatCompletionOrchestrator: &orchestrator.ChatCompletionOrchestrator{
						Inbound: anthropic.NewInboundTransformer(),
					},
				}
				handlers.ChatCompletion(c)
			},
			assertBody: func(t *testing.T, body []byte) {
				assert.Equal(t, "error", gjson.GetBytes(body, "type").String())
				assert.Equal(t, errTypeRequestTooLarge, gjson.GetBytes(body, "error.type").String())
				assert.Contains(t, gjson.GetBytes(body, "error.message").String(), "limit: 128 bytes")
			},
		},
		{
			name: "gemini generateContent",
			path: "/v1beta/models/gemini-2.5-pro:generateContent",
			body: oversizedBody,
			invoke: func(c *gin.Context) {
				handlers := &ChatCompletionHandlers{
					ChatCompletionOrchestrator: &orchestrator.ChatCompletionOrchestrator{
						Inbound: gemini.NewInboundTransformer(),
					},
				}
				handlers.ChatCompletion(c)
			},
			assertBody: func(t *testing.T, body []byte) {
				assert.EqualValues(t, http.StatusRequestEntityTooLarge, gjson.GetBytes(body, "error.code").Int())
				assert.Equal(t, "INVALID_ARGUMENT", gjson.GetBytes(body, "error.status").String())
				assert.Contains(t, gjson.GetBytes(body, "error.message").String(), "limit: 128 bytes")
			},
		},
		{
			name: "interactions create",
			path: "/v1beta/interactions",
			body: oversizedBody,
			invoke: func(c *gin.Context) {
				handlers := &ChatCompletionHandlers{
					ChatCompletionOrchestrator: &orchestrator.ChatCompletionOrchestrator{
						Inbound: interactions.NewInboundTransformer(),
					},
				}
				handlers.ChatCompletion(c)
			},
			assertBody: func(t *testing.T, body []byte) {
				assert.EqualValues(t, http.StatusRequestEntityTooLarge, gjson.GetBytes(body, "error.code").Int())
				assert.Contains(t, gjson.GetBytes(body, "error.message").String(), "limit: 128 bytes")
			},
		},
		{
			name: "doubao video create",
			path: "/api/v3/contents/generations/tasks",
			body: oversizedBody,
			invoke: func(c *gin.Context) {
				handlers := &DoubaoHandlers{
					CreateOrchestrator: &orchestrator.ChatCompletionOrchestrator{
						Inbound: doubao.NewVideoInboundTransformer(),
					},
				}
				handlers.CreateTask(c)
			},
			assertBody: func(t *testing.T, body []byte) {
				assert.Equal(t, errTypeRequestTooLarge, gjson.GetBytes(body, "error.type").String())
				assert.Contains(t, gjson.GetBytes(body, "error.message").String(), "limit: 128 bytes")
			},
		},
		{
			name: "playground chat",
			path: "/playground/chat",
			body: oversizedBody,
			invoke: func(c *gin.Context) {
				handlers := &PlaygroundHandlers{}
				handlers.ChatCompletion(c)
			},
			assertBody: func(t *testing.T, body []byte) {
				assert.EqualValues(t, http.StatusRequestEntityTooLarge, gjson.GetBytes(body, "error.code").Int())
				assert.Contains(t, gjson.GetBytes(body, "error.message").String(), "limit: 128 bytes")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var capturedErrors []*gin.Error
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Next()
				capturedErrors = append([]*gin.Error(nil), c.Errors...)
			})
			router.Use(middleware.WithMaxRequestBodySize(testLimit))
			router.POST(tt.path, tt.invoke)

			recorder := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, tt.path, bytes.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			if tt.contentEncoding != "" {
				req.Header.Set("Content-Encoding", tt.contentEncoding)
			}

			router.ServeHTTP(recorder, req)

			require.Equal(t, http.StatusRequestEntityTooLarge, recorder.Code)
			require.NotEmpty(t, capturedErrors)
			tt.assertBody(t, recorder.Body.Bytes())
		})
	}
}

func TestModelEndpoints_NonSizeReadErrorPreservesExistingStatus(t *testing.T) {
	t.Run("chat handler preserves 500 on unexpected EOF", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Body = failingReadCloser{err: io.ErrUnexpectedEOF}
		c.Request = req

		var inbound transformer.Inbound = responses.NewInboundTransformer()
		handlers := &ChatCompletionHandlers{
			ChatCompletionOrchestrator: &orchestrator.ChatCompletionOrchestrator{
				Inbound: inbound,
			},
		}
		handlers.ChatCompletion(c)

		require.Equal(t, http.StatusInternalServerError, recorder.Code)
	})

	t.Run("playground handler preserves 400 on unexpected EOF", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		req := httptest.NewRequest(http.MethodPost, "/playground/chat", nil)
		req.Body = failingReadCloser{err: io.ErrUnexpectedEOF}
		c.Request = req

		handlers := &PlaygroundHandlers{}
		handlers.ChatCompletion(c)

		require.Equal(t, http.StatusBadRequest, recorder.Code)
	})
}

func TestResponsesWebSocket_OversizedResponseCreateReturns413(t *testing.T) {
	router := gin.New()
	router.GET("/v1/responses", middleware.WithMaxRequestBodySize(64), func(c *gin.Context) {
		serveResponsesWebSocket(c, 0, func(context.Context, *httpclient.Request) (orchestrator.ChatCompletionResult, error) {
			t.Fatal("oversized request must not reach orchestrator")
			return orchestrator.ChatCompletionResult{}, nil
		}, nil)
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	conn := dialResponsesWebSocket(t, server.URL, nil)
	defer conn.CloseNow()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	payload := fmt.Sprintf(`{"type":"response.create","model":"gpt-5","input":"%s"}`, strings.Repeat("x", 128))
	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(payload)))

	_, event, err := conn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "error", gjson.GetBytes(event, "type").String())
	require.EqualValues(t, http.StatusRequestEntityTooLarge, gjson.GetBytes(event, "status").Int())
	require.Equal(t, errTypeRequestTooLarge, gjson.GetBytes(event, "error.type").String())
	require.Equal(t, errCodeRequestTooLarge, gjson.GetBytes(event, "error.code").String())
	require.Contains(t, gjson.GetBytes(event, "error.message").String(), "limit: 64 bytes")
}

func TestResponsesWebSocket_QueueLimitErrorReportsConfiguredBudget(t *testing.T) {
	t.Run("default 128 MiB floor", func(t *testing.T) {
		d := newResponsesWebSocketDispatcher(context.Background(), func() {}, nil, nil, nil, 0, nil, nil)
		require.True(t, d.reserve(128<<20))
		_, rejected := d.admit("new", 1)
		require.NotNil(t, rejected)
		require.Equal(t, http.StatusTooManyRequests, rejected.StatusCode)
		require.Contains(t, string(rejected.Body), "queued raw-frame byte limit (128 MiB)")
	})

	t.Run("scaled 256 MiB budget", func(t *testing.T) {
		ctx := httpclient.WithMaxRequestBodySize(context.Background(), 256<<20)
		d := newResponsesWebSocketDispatcher(ctx, func() {}, nil, nil, nil, 0, nil, nil)
		require.True(t, d.reserve(256<<20))
		_, rejected := d.admit("new", 1)
		require.NotNil(t, rejected)
		require.Equal(t, http.StatusTooManyRequests, rejected.StatusCode)
		require.Contains(t, string(rejected.Body), "queued raw-frame byte limit (256 MiB)")
	})
}
