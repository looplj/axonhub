// 职责: 验证首个 token 之前的 SSE 心跳、默认关闭行为以及心跳后的错误与流式收尾。
// 关联文件:
//
//	internal/server/api/chat.go
//	internal/server/api/sse_pre_heartbeat.go
//	internal/server/api/sse_encoder.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//
// 注意事项:
//
//	心跳会让响应头提前写出，错误只能通过 SSE error 事件返回。
package api

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-contrib/sse"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer/openai/codex"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

func TestPreStreamHeartbeat_WritesBeforeFirstToken(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)

	heartbeat := startPreStreamHeartbeat(c.Request.Context(), c, 10*time.Millisecond, sseHeartbeatOpenAI)
	time.Sleep(35 * time.Millisecond)

	require.True(t, heartbeat.Stop())
	require.Equal(t, sse.ContentType, w.Header().Get("Content-Type"))
	require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
	body := w.Body.String()
	require.GreaterOrEqual(t, strings.Count(body, ": keep-alive\n\n"), 2)
	require.NotContains(t, body, "data:")
}

func TestPreStreamHeartbeat_WaitsForFirstInterval(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)

	heartbeat := startPreStreamHeartbeat(c.Request.Context(), c, time.Hour, sseHeartbeatOpenAI)

	require.False(t, heartbeat.Stop())
	require.Empty(t, w.Body.String())
	require.Empty(t, w.Header().Get("Content-Type"))
}

func TestPreStreamHeartbeat_AnthropicPingStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)

	heartbeat := startPreStreamHeartbeat(ctx, c, 5*time.Millisecond, sseHeartbeatAnthropic)
	time.Sleep(25 * time.Millisecond)
	cancel()

	require.True(t, heartbeat.Stop())
	body := w.Body.String()
	require.Contains(t, body, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
	require.NotContains(t, body, ": keep-alive")
}

func TestPreStreamHeartbeat_CanceledBeforeIntervalWritesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)

	heartbeat := startPreStreamHeartbeat(ctx, c, time.Hour, sseHeartbeatOpenAI)
	cancel()

	require.False(t, heartbeat.Stop())
	require.Empty(t, w.Body.String())
}

func TestWritePreStreamHeartbeatError_WritesSSEError(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)

	handlers := &ChatCompletionHandlers{}
	handlers.writePreStreamHeartbeatError(c, errors.New("upstream failed"))

	parsed := parseSSEErrorEvent(t, w.Body.String())
	errorField, ok := parsed["error"].(map[string]any)
	require.True(t, ok)
	require.Contains(t, errorField["message"], "upstream failed")
}

func TestWritePreStreamHeartbeatError_AppliesPolicyWithResponsesContract(t *testing.T) {
	ctx, systemService := setupUpstreamErrorPolicyTest(t, biz.UpstreamErrorPolicy{Mode: biz.UpstreamErrorModeHidden})
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil).WithContext(ctx)

	handlers := &ChatCompletionHandlers{
		streamAdapterFactory:       newResponsesStreamAdapter,
		ChatCompletionOrchestrator: &orchestrator.ChatCompletionOrchestrator{SystemService: systemService},
	}
	handlers.writePreStreamHeartbeatError(c, pipeline.WrapUpstreamError(&llm.ResponseError{
		StatusCode: http.StatusInternalServerError,
		Detail: llm.ErrorDetail{
			Message: "secret provider text",
			Code:    "provider_code",
			Type:    "provider_error",
		},
	}))

	parsed := parseSSEErrorEvent(t, w.Body.String())
	require.Equal(t, "error", parsed["type"])
	require.Equal(t, biz.DefaultUpstreamErrorMessage, parsed["message"])
	require.Equal(t, "provider_code", parsed["code"])
	require.NotNil(t, parsed["sequence_number"])
	require.NotContains(t, w.Body.String(), "secret provider text")
}

func TestWritePreStreamHeartbeatError_ClassifiesTransportBeforePolicy(t *testing.T) {
	ctx, systemService := setupUpstreamErrorPolicyTest(t, biz.UpstreamErrorPolicy{Mode: biz.UpstreamErrorModeHidden})
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/chat/completions", nil).WithContext(ctx)

	handlers := &ChatCompletionHandlers{
		ChatCompletionOrchestrator: &orchestrator.ChatCompletionOrchestrator{SystemService: systemService},
	}
	handlers.writePreStreamHeartbeatError(c, io.ErrUnexpectedEOF)

	parsed := parseSSEErrorEvent(t, w.Body.String())
	errorField, ok := parsed["error"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, orchestrator.ErrCodeUpstreamStreamInterrupted, errorField["code"])
	require.Equal(t, biz.DefaultUpstreamErrorMessage, errorField["message"])
	require.NotContains(t, w.Body.String(), io.ErrUnexpectedEOF.Error())
}

func TestWritePreStreamHeartbeatError_ClientCanceledWritesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)

	handlers := &ChatCompletionHandlers{}
	handlers.writePreStreamHeartbeatError(c, context.Canceled)

	require.Empty(t, w.Body.String())
}

type flushCommitThenWriteFailsWriter struct {
	*httptest.ResponseRecorder
}

func (w *flushCommitThenWriteFailsWriter) Write(p []byte) (int, error) {
	return 0, errors.New("client disconnected")
}

func (w *flushCommitThenWriteFailsWriter) WriteString(string) (int, error) {
	return 0, errors.New("client disconnected")
}

func (w *flushCommitThenWriteFailsWriter) FlushError() error {
	return nil
}

func TestPreStreamHeartbeat_StopReportsCommittedWhenEventWriteFails(t *testing.T) {
	w := &flushCommitThenWriteFailsWriter{ResponseRecorder: httptest.NewRecorder()}
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)

	heartbeat := startPreStreamHeartbeat(c.Request.Context(), c, 10*time.Millisecond, sseHeartbeatOpenAI)
	time.Sleep(35 * time.Millisecond)

	require.True(t, heartbeat.Stop())
	require.True(t, heartbeat.committed.Load())
	require.False(t, heartbeat.wrote.Load())
}

func TestPreFirstTokenHeartbeatEnabled(t *testing.T) {
	streamRequest := func() *httpclient.Request {
		return &httpclient.Request{
			Path: "/v1/chat/completions",
			Body: []byte(`{"model":"gpt-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		}
	}
	nonStreamRequest := func() *httpclient.Request {
		return &httpclient.Request{
			Path: "/v1/chat/completions",
			Body: []byte(`{"model":"gpt-test","messages":[{"role":"user","content":"hi"}]}`),
		}
	}

	tests := []struct {
		name     string
		handlers ChatCompletionHandlers
		request  *httpclient.Request
		want     bool
	}{
		{
			name: "enabled",
			handlers: ChatCompletionHandlers{
				sseKeepAlive:       SSEKeepAliveConfig{Enabled: true, Interval: time.Second, BeforeFirstToken: true},
				sseHeartbeatFormat: sseHeartbeatOpenAI,
			},
			request: streamRequest(),
			want:    true,
		},
		{
			name: "flag off",
			handlers: ChatCompletionHandlers{
				sseKeepAlive:       SSEKeepAliveConfig{Enabled: true, Interval: time.Second},
				sseHeartbeatFormat: sseHeartbeatOpenAI,
			},
			request: streamRequest(),
			want:    false,
		},
		{
			name: "non streaming request",
			handlers: ChatCompletionHandlers{
				sseKeepAlive:       SSEKeepAliveConfig{Enabled: true, Interval: time.Second, BeforeFirstToken: true},
				sseHeartbeatFormat: sseHeartbeatOpenAI,
			},
			request: nonStreamRequest(),
			want:    false,
		},
		{
			name: "custom stream writer",
			handlers: ChatCompletionHandlers{
				StreamWriter:       WriteSSEStream,
				sseKeepAlive:       SSEKeepAliveConfig{Enabled: true, Interval: time.Second, BeforeFirstToken: true},
				sseHeartbeatFormat: sseHeartbeatOpenAI,
			},
			request: streamRequest(),
			want:    false,
		},
		{
			name: "no heartbeat format",
			handlers: ChatCompletionHandlers{
				sseKeepAlive: SSEKeepAliveConfig{Enabled: true, Interval: time.Second, BeforeFirstToken: true},
			},
			request: streamRequest(),
			want:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.handlers.preFirstTokenHeartbeatEnabled(tt.request))
		})
	}
}

// TestWriteEncodedSSEStreamWithResponse_AfterResponseStarted verifies the
// writer continues on a response whose SSE headers were already flushed.
func TestWriteEncodedSSEStreamWithResponse_AfterResponseStarted(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Pre-Heartbeat", "written")

	stream := streams.SliceStream([]*httpclient.StreamEvent{
		{Data: []byte(`{"id":"1","choices":[{"delta":{"content":"Hi"}}]}`)},
		{Data: []byte(`[DONE]`)},
	})

	writeEncodedSSEStreamWithResponse(c, stream, encodeStreamError(FormatStreamError), SSEKeepAliveConfig{
		Enabled:          true,
		Interval:         time.Hour,
		BeforeFirstToken: true,
	}, sseHeartbeatOpenAI, true)

	require.Equal(t, "text/event-stream", w.Header().Get("Content-Type"))
	require.Equal(t, "written", w.Header().Get("X-Pre-Heartbeat"))
	require.Contains(t, w.Body.String(), `"content":"Hi"`)
	require.Contains(t, w.Body.String(), "[DONE]")
}

func TestChatCompletion_BeforeFirstTokenHeartbeat(t *testing.T) {
	var releaseOnce sync.Once
	release := make(chan struct{})
	releaseUpstream := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseUpstream)

	upstreamStarted := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(upstreamStarted)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, streamDeliveryChat(12, 34, true))
		w.(http.Flusher).Flush()
	}))
	t.Cleanup(upstream.Close)

	fixture := newStreamDeliveryE2EFixture(t, llm.APIFormatOpenAIChatCompletion, streamDeliveryChat(12, 34, true), false)
	var err error
	fixture.channel, err = fixture.channel.Update().
		SetBaseURL(upstream.URL).
		SetEndpoints([]objects.ChannelEndpoint{{APIFormat: fixture.format.String(), BaseURL: upstream.URL, Transport: objects.ChannelEndpointTransportHTTP}}).
		Save(fixture.ctx)
	require.NoError(t, err)

	handlers := fixture.handler(t)
	handlers.StreamWriter = nil
	handlers.sseKeepAlive = SSEKeepAliveConfig{
		Enabled:          true,
		Interval:         20 * time.Millisecond,
		BeforeFirstToken: true,
	}

	engine := gin.New()
	engine.Use(fixture.testContext)
	engine.POST("/v1/chat/completions", handlers.ChatCompletion)
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-test","messages":[{"role":"user","content":"hello"}],"stream":true}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	client := server.Client()
	client.Timeout = 5 * time.Second
	resp, err := client.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Contains(t, resp.Header.Get("Content-Type"), "text/event-stream")

	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, ": keep-alive\n", line)

	<-upstreamStarted
	releaseUpstream()

	rest, err := io.ReadAll(reader)
	require.NoError(t, err)
	body := string(rest)
	require.Contains(t, body, `"delta":{"content":"ok"}`)
	require.Contains(t, body, "data: [DONE]")
}

func TestChatCompletion_BeforeFirstTokenHeartbeatDisabledKeepsExistingBehavior(t *testing.T) {
	var releaseOnce sync.Once
	release := make(chan struct{})
	releaseUpstream := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseUpstream)

	upstreamStarted := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(upstreamStarted)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, streamDeliveryChat(12, 34, true))
		w.(http.Flusher).Flush()
	}))
	t.Cleanup(upstream.Close)

	fixture := newStreamDeliveryE2EFixture(t, llm.APIFormatOpenAIChatCompletion, streamDeliveryChat(12, 34, true), false)
	var err error
	fixture.channel, err = fixture.channel.Update().
		SetBaseURL(upstream.URL).
		SetEndpoints([]objects.ChannelEndpoint{{APIFormat: fixture.format.String(), BaseURL: upstream.URL, Transport: objects.ChannelEndpointTransportHTTP}}).
		Save(fixture.ctx)
	require.NoError(t, err)

	handlers := fixture.handler(t)
	handlers.StreamWriter = nil
	handlers.sseKeepAlive = SSEKeepAliveConfig{
		Enabled:  true,
		Interval: 20 * time.Millisecond,
	}

	engine := gin.New()
	engine.Use(fixture.testContext)
	engine.POST("/v1/chat/completions", handlers.ChatCompletion)
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-test","messages":[{"role":"user","content":"hello"}],"stream":true}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	client := server.Client()
	client.Timeout = 5 * time.Second
	type result struct {
		resp *http.Response
		err  error
	}
	responses := make(chan result, 1)
	go func() {
		resp, err := client.Do(req)
		responses <- result{resp: resp, err: err}
	}()

	<-upstreamStarted
	select {
	case got := <-responses:
		require.NoError(t, got.err)
		_ = got.resp.Body.Close()
		t.Fatal("response headers were sent before the first upstream event without before_first_token")
	case <-time.After(150 * time.Millisecond):
	}

	releaseUpstream()
	got := <-responses
	require.NoError(t, got.err)
	t.Cleanup(func() { _ = got.resp.Body.Close() })

	body, err := io.ReadAll(got.resp.Body)
	require.NoError(t, err)
	require.Contains(t, string(body), "data: [DONE]")
	require.NotContains(t, string(body), ": keep-alive")
}

func TestChatCompletion_BeforeFirstTokenHeartbeatUpstreamError(t *testing.T) {
	var releaseOnce sync.Once
	release := make(chan struct{})
	releaseUpstream := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseUpstream)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"bad key","type":"invalid_request_error"}}`)
	}))
	t.Cleanup(upstream.Close)

	fixture := newStreamDeliveryE2EFixture(t, llm.APIFormatOpenAIChatCompletion, streamDeliveryChat(12, 34, true), false)
	var err error
	fixture.channel, err = fixture.channel.Update().
		SetBaseURL(upstream.URL).
		SetEndpoints([]objects.ChannelEndpoint{{APIFormat: fixture.format.String(), BaseURL: upstream.URL, Transport: objects.ChannelEndpointTransportHTTP}}).
		Save(fixture.ctx)
	require.NoError(t, err)

	handlers := fixture.handler(t)
	handlers.StreamWriter = nil
	handlers.sseKeepAlive = SSEKeepAliveConfig{
		Enabled:          true,
		Interval:         20 * time.Millisecond,
		BeforeFirstToken: true,
	}

	engine := gin.New()
	engine.Use(fixture.testContext)
	engine.POST("/v1/chat/completions", handlers.ChatCompletion)
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-test","messages":[{"role":"user","content":"hello"}],"stream":true}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	client := server.Client()
	client.Timeout = 15 * time.Second
	resp, err := client.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, ": keep-alive\n", line)

	releaseUpstream()
	rest, err := io.ReadAll(reader)
	require.NoError(t, err)

	body := ": keep-alive\n" + string(rest)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Contains(t, resp.Header.Get("Content-Type"), "text/event-stream")
	parsed := parseSSEErrorEvent(t, body)
	errorField, ok := parsed["error"].(map[string]any)
	require.True(t, ok)
	require.NotEmpty(t, errorField["message"])
}

func TestChatCompletion_ResponsesBeforeFirstTokenHeartbeatCoversPrimedEvent(t *testing.T) {
	var releaseOnce sync.Once
	release := make(chan struct{})
	releaseUpstream := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseUpstream)

	upstreamStarted := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set(codex.TurnStateHeader, "ts-slow-first-token")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(upstreamStarted)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, streamDeliveryChat(12, 34, true))
		w.(http.Flusher).Flush()
	}))
	t.Cleanup(upstream.Close)

	fixture := newStreamDeliveryE2EFixture(t, llm.APIFormatOpenAIChatCompletion, streamDeliveryChat(12, 34, true), false)
	var err error
	fixture.channel, err = fixture.channel.Update().
		SetBaseURL(upstream.URL).
		SetEndpoints([]objects.ChannelEndpoint{{APIFormat: fixture.format.String(), BaseURL: upstream.URL, Transport: objects.ChannelEndpointTransportHTTP}}).
		Save(fixture.ctx)
	require.NoError(t, err)

	handlers := fixture.handler(t)
	handlers.ChatCompletionOrchestrator.Inbound = responses.NewInboundTransformer()
	handlers.streamAdapterFactory = newResponsesStreamAdapter
	require.NoError(t, handlers.ChatCompletionOrchestrator.SystemService.SetRetryPolicy(fixture.ctx, &biz.RetryPolicy{Enabled: false}))
	handlers.StreamWriter = nil
	handlers.sseKeepAlive = SSEKeepAliveConfig{
		Enabled:          true,
		Interval:         20 * time.Millisecond,
		BeforeFirstToken: true,
	}

	engine := gin.New()
	engine.Use(fixture.testContext)
	engine.POST("/v1/responses", handlers.ChatCompletion)
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-test","input":"hello","stream":true}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	client := server.Client()
	client.Timeout = 5 * time.Second
	resp, err := client.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Contains(t, resp.Header.Get("Content-Type"), "text/event-stream")
	require.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))
	// The heartbeat commits headers before the first upstream event arrives, so
	// the turn-state header cannot be forwarded after the fact.
	require.Empty(t, resp.Header.Get(codex.TurnStateHeader))

	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, ": keep-alive\n", line)

	<-upstreamStarted
	releaseUpstream()

	rest, err := io.ReadAll(reader)
	require.NoError(t, err)
	body := string(rest)
	require.Contains(t, body, "response.completed")
	require.NotContains(t, body, "event:response.created\nevent:response.created")
}
