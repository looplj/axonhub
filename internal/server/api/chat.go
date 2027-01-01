package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-contrib/sse"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/internal/server/safeguards"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer/openai/codex"
)

const (
	errTypeQuotaExhausted = "quota_exhausted"
	errCodeQuotaExhausted = "quota_exhausted"
)

// StreamWriter is a function type for writing stream events to the response.
type StreamWriter func(c *gin.Context, stream streams.Stream[*httpclient.StreamEvent])

// SSEKeepAliveConfig controls downstream heartbeats for SSE-compatible APIs.
type SSEKeepAliveConfig struct {
	Enabled  bool
	Interval time.Duration
	// BeforeFirstToken starts heartbeats before the orchestrator returns the
	// upstream stream, so a slow prefill still produces downstream bytes.
	BeforeFirstToken bool
}

type sseHeartbeatFormat uint8

const (
	sseHeartbeatNone sseHeartbeatFormat = iota
	sseHeartbeatOpenAI
	sseHeartbeatAnthropic
)

type ChatCompletionHandlers struct {
	ChatCompletionOrchestrator *orchestrator.ChatCompletionOrchestrator
	StreamWriter               StreamWriter
	sseKeepAlive               SSEKeepAliveConfig
	sseHeartbeatFormat         sseHeartbeatFormat
	streamAdapterFactory       streamAdapterFactory
	safeguardsConfig           safeguards.Config
	safeguardsConfigProvider   func(context.Context) (safeguards.Config, error)
	reviewer                   safeguards.ClassifierFunc
	inputUsageCache            *inputUsageCache
}

func NewChatCompletionHandlers(orchestrator *orchestrator.ChatCompletionOrchestrator) *ChatCompletionHandlers {
	return &ChatCompletionHandlers{
		ChatCompletionOrchestrator: orchestrator,
		StreamWriter:               WriteSSEStream,
		inputUsageCache:            newInputUsageCache(),
	}
}

// WithStreamWriter returns a new ChatCompletionHandlers with the specified stream writer.
func (handlers *ChatCompletionHandlers) WithStreamWriter(writer StreamWriter) *ChatCompletionHandlers {
	copy := *handlers
	copy.StreamWriter = writer
	return &copy
}

func (handlers *ChatCompletionHandlers) ChatCompletion(c *gin.Context) {
	ctx := c.Request.Context()

	// Use ReadHTTPRequest to parse the request
	genericReq, err := httpclient.ReadHTTPRequest(c.Request)
	if err != nil {
		httpErr := handlers.ChatCompletionOrchestrator.Inbound.TransformError(ctx, err)
		c.JSON(httpErr.StatusCode, json.RawMessage(httpErr.Body))

		return
	}

	handlers.ChatCompletionWithRequest(c, genericReq)
}

func (handlers *ChatCompletionHandlers) ChatCompletionWithRequest(c *gin.Context, genericReq *httpclient.Request) {
	if genericReq != nil {
		cancel := middleware.SelectLLMTimeout(c, requestStreams(genericReq))
		defer cancel()
		if genericReq.RawRequest != nil {
			genericReq.RawRequest = genericReq.RawRequest.WithContext(c.Request.Context())
		}
	}
	started := time.Now()
	ctx := c.Request.Context()

	if genericReq == nil || len(genericReq.Body) == 0 {
		JSONError(c, http.StatusBadRequest, errors.New("Request body is empty"))
		return
	}

	config := handlers.safeguardsConfig
	// Only Claude Code requests asking for server-side safeguards need the settings lookup.
	if handlers.safeguardsConfigProvider != nil && gjson.GetBytes(genericReq.Body, "safeguards.#(type==\"dangerous_tool_use\")").Exists() {
		var err error
		config, err = handlers.safeguardsConfigProvider(ctx)
		if err != nil {
			log.Error(ctx, "Unable to load Claude Code safeguards settings", log.Cause(err))
			JSONError(c, http.StatusInternalServerError, errors.New("Unable to load Claude Code safeguards settings"))
			return
		}
	}
	evaluator, prepared, err := prepareSafeguardsRequest(genericReq, config, handlers.reviewer)
	if err != nil {
		JSONError(c, http.StatusBadRequest, err)
		return
	}
	genericReq = prepared

	processCtx := ctx
	var abortUpstream context.CancelFunc
	if evaluator != nil {
		ctx = orchestrator.WithSafeguardsParent(ctx)
		processCtx, abortUpstream = context.WithCancel(ctx)
		defer abortUpstream()
	}
	var preHeartbeat *preStreamHeartbeat
	if handlers.preFirstTokenHeartbeatEnabled(genericReq) {
		preHeartbeat = startPreStreamHeartbeat(processCtx, c, handlers.sseKeepAlive.Interval, handlers.sseHeartbeatFormat)
		defer preHeartbeat.Stop()
	}

	result, err := handlers.ChatCompletionOrchestrator.Process(processCtx, genericReq)
	if err != nil {
		log.Error(ctx, "Error processing chat completion", log.Cause(err))

		if preHeartbeat.Stop() {
			handlers.writePreStreamHeartbeatError(c, err)

			return
		}

		httpErr := transformOrchestratorError(ctx, err, handlers.ChatCompletionOrchestrator)
		c.JSON(httpErr.StatusCode, json.RawMessage(httpErr.Body))

		return
	}

	if result.ChatCompletion != nil {
		if preHeartbeat.Stop() {
			handlers.writePreStreamHeartbeatError(c, errors.New("upstream returned a non-streaming response after an SSE heartbeat was sent"))

			return
		}

		writeForwardResponseHeaders(c, genericReq, result)

		resp := result.ChatCompletion
		copyCodexTurnStateHeader(c.Writer.Header(), resp.Headers)

		contentType := "application/json"
		if ct := resp.Headers.Get("Content-Type"); ct != "" {
			contentType = ct
		}

		body, err := evaluator.AnnotateResponse(ctx, resp.Body)
		if err != nil {
			JSONError(c, http.StatusBadGateway, err)
			return
		}
		c.Data(resp.StatusCode, contentType, body)

		return
	}

	if result.ChatCompletionStream != nil {
		defer func() {
			log.Debug(ctx, "Close chat stream")

			err := result.ChatCompletionStream.Close()
			if waiter, ok := result.ChatCompletionStream.(streams.FinalizationWaiter); ok {
				waiter.WaitForFinalization()
			}
			if err != nil {
				logger.Error(ctx, "Error closing stream", log.Cause(err))
			}
		}()

		source := wrapAnthropicInputUsage(result.ChatCompletionStream, genericReq, newInputUsageCalibration(ctx, handlers.inputUsageCache, result.Route, started))
		source = wrapSafeguardsStream(ctx, source, evaluator, abortUpstream, result.ReleaseChannelAdmission)
		stream := newUpstreamErrorStream(ctx, source, handlers.ChatCompletionOrchestrator.SystemService)

		isResponses := strings.HasSuffix(genericReq.Path, "/responses")
		// Prime the first event while the pre-stream heartbeat is still running so a
		// slow first event stays covered. Headers captured here are merged only after
		// the heartbeat stops, to avoid concurrent writes to the response headers.
		var primedHeaders http.Header
		if isResponses && preHeartbeat != nil {
			primedHeaders = http.Header{}
			stream = primeCodexTurnStateHeader(primedHeaders, stream)
		}

		responseStarted := preHeartbeat.Stop()
		if !responseStarted {
			writeForwardResponseHeaders(c, genericReq, result)
			if preHeartbeat == nil && isResponses {
				stream = primeCodexTurnStateHeader(c.Writer.Header(), stream)
			} else {
				copyCodexTurnStateHeader(c.Writer.Header(), primedHeaders)
			}
			c.Header("Access-Control-Allow-Origin", "*")
		} else if isResponses && primedHeaders != nil {
			// The first heartbeat already flushed the HTTP headers, so a turn-state
			// header captured from the first upstream event cannot be added afterwards.
			// Keep the primed stream for the event body; this slow-first-token header
			// loss is an explicit limitation of the pre-first-token heartbeat.
		}

		if handlers.StreamWriter != nil {
			handlers.StreamWriter(c, stream)
			return
		}

		handlers.writeSSEStreamWithResponse(c, stream, responseStarted)
	}
}

// preFirstTokenHeartbeatEnabled reports whether heartbeats may be sent while
// the orchestrator still waits for the first upstream event.
func (handlers *ChatCompletionHandlers) preFirstTokenHeartbeatEnabled(request *httpclient.Request) bool {
	return handlers.StreamWriter == nil &&
		handlers.sseKeepAlive.Enabled &&
		handlers.sseKeepAlive.BeforeFirstToken &&
		handlers.sseKeepAlive.Interval > 0 &&
		handlers.sseHeartbeatFormat != sseHeartbeatNone &&
		requestStreams(request)
}

// writePreStreamHeartbeatError reports an error after a pre-stream heartbeat
// already committed the SSE response headers.
func (handlers *ChatCompletionHandlers) writePreStreamHeartbeatError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		log.Warn(ctx, "Stream error after client disconnected", log.Cause(err))

		return
	}

	log.Error(ctx, "Error in stream before first event", log.Cause(err))

	encodeErr := handlers.streamErrorEncoder(ctx)
	// Classify transport failures before applying the error policy. The policy can
	// wrap the error as a ResponseError, after which the transport classifier would
	// no longer recognize the original reset/EOF/timeout cause.
	err = orchestrator.ClassifyUpstreamTransportError(err)
	if handlers.streamAdapterFactory == nil {
		// The generic encoder does not apply the upstream error policy itself,
		// unlike the responses adapter's encoder.
		err = applyUpstreamErrorPolicy(ctx, pipeline.WrapUpstreamError(err), handlers.systemService())
	}

	if writeErr := writeSSEErrorEvent(ctx, c.Writer, encodeErr, err); writeErr != nil {
		log.Warn(ctx, "Failed to write SSE stream error", log.Cause(writeErr))
	}
}

func (handlers *ChatCompletionHandlers) systemService() *biz.SystemService {
	if handlers.ChatCompletionOrchestrator == nil {
		return nil
	}

	return handlers.ChatCompletionOrchestrator.SystemService
}

// streamErrorEncoder always uses the same error format the handler uses for
// errors written mid-stream, including the Responses event contract.
func (handlers *ChatCompletionHandlers) streamErrorEncoder(ctx context.Context) StreamErrorEncoder {
	if handlers.streamAdapterFactory != nil {
		_, encodeErr := handlers.streamAdapterFactory(ctx, streams.SliceStream([]*httpclient.StreamEvent{}), handlers.systemService())

		return encodeErr
	}

	return encodeStreamError(FormatStreamError)
}

func writeForwardResponseHeaders(c *gin.Context, request *httpclient.Request, result orchestrator.ChatCompletionResult) {
	if !result.CodexResponseHeadersSupported || request == nil || !strings.HasSuffix(request.Path, "/responses") || codex.GetSessionIDFromHeaders(request.Headers) == "" {
		return
	}

	var headers http.Header
	if result.ChatCompletion != nil {
		headers = result.ChatCompletion.Headers
	} else {
		headers = httpclient.GetResponseHeaders(result.ChatCompletionStream)
	}

	_ = httpclient.MergeForwardResponseHeaders(c.Writer.Header(), headers)
}

func copyCodexTurnStateHeader(dst, src http.Header) {
	if dst == nil || src == nil {
		return
	}

	if value := src.Get(codex.TurnStateHeader); value != "" {
		dst.Set(codex.TurnStateHeader, value)
	}
}

// primedStream keeps the first upstream event available after response headers
// have been copied to the downstream writer. HTTP stream executors expose
// transport headers on that first event, and SSE headers must be sent before
// the first flush.
type primedStream struct {
	stream  streams.Stream[*httpclient.StreamEvent]
	first   *httpclient.StreamEvent
	pending bool
}

func primeCodexTurnStateHeader(dst http.Header, stream streams.Stream[*httpclient.StreamEvent]) streams.Stream[*httpclient.StreamEvent] {
	if stream == nil || !stream.Next() {
		return stream
	}

	first := stream.Current()
	if first != nil {
		copyCodexTurnStateHeader(dst, first.Headers)
	}

	return &primedStream{stream: stream, first: first, pending: true}
}

func (s *primedStream) Next() bool {
	if s.pending {
		return true
	}

	return s.stream.Next()
}

func (s *primedStream) Current() *httpclient.StreamEvent {
	if s.pending {
		s.pending = false
		return s.first
	}

	return s.stream.Current()
}

func (s *primedStream) Err() error {
	return s.stream.Err()
}

func (s *primedStream) ExpectedStreamChoices() int {
	return streamExpectedChoices(s.stream)
}

func (s *primedStream) Close() error {
	return s.stream.Close()
}

// StreamErrorFormatter formats a stream error into a JSON-serializable object for SSE error events.
type StreamErrorFormatter func(ctx context.Context, err error) any

// maxStreamEventsAfterCancel bounds how many events the stream writers drain after
// the request context is canceled. Draining lets persistence wrappers observe a
// buffered terminal event, but streams are expected to end promptly on cancellation;
// the cap only guards against implementations that ignore it.
const maxStreamEventsAfterCancel = 256

const sseWriteTimeout = 30 * time.Second

// WriteSSEStream writes stream events as Server-Sent Events (SSE) with default error formatting.
func WriteSSEStream(c *gin.Context, stream streams.Stream[*httpclient.StreamEvent]) {
	WriteSSEStreamWithErrorFormatter(c, stream, FormatStreamError)
}

// WriteSSEStreamWithErrorFormatter writes stream events as SSE with a custom error formatter.
func WriteSSEStreamWithErrorFormatter(c *gin.Context, stream streams.Stream[*httpclient.StreamEvent], formatErr StreamErrorFormatter) {
	writeSSEStream(c, stream, formatErr, SSEKeepAliveConfig{}, sseHeartbeatNone)
}

func writeSSEStream(
	c *gin.Context,
	stream streams.Stream[*httpclient.StreamEvent],
	formatErr StreamErrorFormatter,
	keepAlive SSEKeepAliveConfig,
	heartbeatFormat sseHeartbeatFormat,
) {
	writeEncodedSSEStream(c, stream, encodeStreamError(formatErr), keepAlive, heartbeatFormat)
}

func writeEncodedSSEStream(
	c *gin.Context,
	stream streams.Stream[*httpclient.StreamEvent],
	encodeErr StreamErrorEncoder,
	keepAlive SSEKeepAliveConfig,
	heartbeatFormat sseHeartbeatFormat,
) {
	writeEncodedSSEStreamWithResponse(c, stream, encodeErr, keepAlive, heartbeatFormat, false)
}

// writeEncodedSSEStreamWithResponse writes the stream to a response that may
// already have sent its SSE headers, for example after a pre-stream heartbeat.
func writeEncodedSSEStreamWithResponse(
	c *gin.Context,
	stream streams.Stream[*httpclient.StreamEvent],
	encodeErr StreamErrorEncoder,
	keepAlive SSEKeepAliveConfig,
	heartbeatFormat sseHeartbeatFormat,
	responseStarted bool,
) {
	if !keepAlive.Enabled || keepAlive.Interval <= 0 || heartbeatFormat == sseHeartbeatNone {
		writeSSEStreamWithoutHeartbeat(c, stream, encodeErr, responseStarted)

		return
	}

	writeEncodedSSEStreamWithHeartbeatWithResponse(c, stream, encodeErr, keepAlive.Interval, heartbeatFormat, responseStarted)
}

func writeSSEStreamWithoutHeartbeat(
	c *gin.Context,
	stream streams.Stream[*httpclient.StreamEvent],
	formatErr StreamErrorEncoder,
	responseStarted bool,
) {
	ctx := c.Request.Context()
	clientDisconnected := false

	defer func() {
		clearSSEWriteDeadline(ctx, c.Writer)
		if clientDisconnected {
			log.Warn(ctx, "Client disconnected")
		}
	}()

	if !responseStarted {
		setSSEHeaders(c)
		if err := flushSSE(ctx, c.Writer); err != nil {
			clientDisconnected = true
			log.Warn(ctx, "Failed to flush SSE headers", log.Cause(err))

			return
		}
	}

	// Do not pre-check ctx.Done() before Next(). If the client disconnects right
	// after receiving the terminal event, a preferential ctx.Done() check can abort
	// before Next() drains EOF / the last buffered chunk, causing Close() to mark the
	// request canceled even though the stream completed. This relies on the stream
	// contract that Next() returns false promptly once cancellation is observed and
	// its buffer is drained; eventsAfterCancel bounds streams that violate it.
	eventsAfterCancel := 0
	terminalSeen := false
	terminalTracker := orchestrator.NewStreamTerminalTracker(streamExpectedChoices(stream))

	for {
		if !stream.Next() {
			writeSSEStreamEnd(c, ctx, stream.Err(), formatErr, terminalSeen, &clientDisconnected)

			return
		}

		if ctx.Err() != nil {
			eventsAfterCancel++
			if eventsAfterCancel > maxStreamEventsAfterCancel {
				log.Warn(ctx, "Stream still producing after cancellation, aborting drain",
					log.Int("events_after_cancel", eventsAfterCancel))
				writeSSEStreamEnd(c, ctx, ctx.Err(), formatErr, terminalSeen, &clientDisconnected)

				return
			}
		}

		cur := stream.Current()
		if err := writeStreamDelivery(ctx, stream, func() (bool, error) {
			if err := writeSSEEvent(ctx, c.Writer, cur.Type, cur.Data); err != nil {
				return false, err
			}
			terminal := !terminalSeen && terminalTracker.Observe(cur)
			if terminal {
				terminalSeen = true
			}
			return terminal, nil
		}); err != nil {
			clientDisconnected = true
			log.Warn(ctx, "Failed to write SSE event", log.Cause(err))

			return
		}
		log.Debug(ctx, "write stream event", log.Any("event", cur))
	}
}

func streamExpectedChoices(stream streams.Stream[*httpclient.StreamEvent]) int {
	if s, ok := stream.(interface{ ExpectedStreamChoices() int }); ok {
		return s.ExpectedStreamChoices()
	}
	return 0
}

func writeSSEStreamWithHeartbeat(
	c *gin.Context,
	stream streams.Stream[*httpclient.StreamEvent],
	formatErr StreamErrorFormatter,
	interval time.Duration,
	heartbeatFormat sseHeartbeatFormat,
) {
	writeEncodedSSEStreamWithHeartbeat(c, stream, encodeStreamError(formatErr), interval, heartbeatFormat)
}

func writeEncodedSSEStreamWithHeartbeat(
	c *gin.Context,
	stream streams.Stream[*httpclient.StreamEvent],
	formatErr StreamErrorEncoder,
	interval time.Duration,
	heartbeatFormat sseHeartbeatFormat,
) {
	writeEncodedSSEStreamWithHeartbeatWithResponse(c, stream, formatErr, interval, heartbeatFormat, false)
}

func writeEncodedSSEStreamWithHeartbeatWithResponse(
	c *gin.Context,
	stream streams.Stream[*httpclient.StreamEvent],
	formatErr StreamErrorEncoder,
	interval time.Duration,
	heartbeatFormat sseHeartbeatFormat,
	responseStarted bool,
) {
	ctx := c.Request.Context()
	clientDisconnected := false

	defer func() {
		clearSSEWriteDeadline(ctx, c.Writer)
		if clientDisconnected {
			log.Warn(ctx, "Client disconnected")
		}
	}()

	if !responseStarted {
		setSSEHeaders(c)
		if err := flushSSE(ctx, c.Writer); err != nil {
			clientDisconnected = true
			log.Warn(ctx, "Failed to flush SSE headers", log.Cause(err))

			return
		}
	}

	reader := newSSEStreamReader(ctx, stream)
	// The caller closes the stream after this function returns. Wait for the
	// reader first so Close cannot race with Next or Current.
	defer reader.Stop()

	timer := time.NewTimer(interval)
	defer timer.Stop()

	timerC := timer.C
	ctxDone := ctx.Done()
	eventsAfterCancel := 0
	terminalSeen := false
	terminalTracker := orchestrator.NewStreamTerminalTracker(streamExpectedChoices(stream))
	heartbeatCount := 0

	for {
		select {
		case <-ctxDone:
			if errors.Is(ctx.Err(), context.Canceled) {
				clientDisconnected = true
			}
			ctxDone = nil
			stopTimer(timer)
			timerC = nil

		case result := <-reader.Results():
			if result.done {
				writeSSEStreamEnd(c, ctx, result.err, formatErr, terminalSeen, &clientDisconnected)
				return
			}

			if ctx.Err() != nil {
				eventsAfterCancel++
				if eventsAfterCancel > maxStreamEventsAfterCancel {
					log.Warn(ctx, "Stream still producing after cancellation, aborting drain",
						log.Int("events_after_cancel", eventsAfterCancel))
					writeSSEStreamEnd(c, ctx, ctx.Err(), formatErr, terminalSeen, &clientDisconnected)
					return
				}
			}

			cur := result.event
			if err := writeStreamDelivery(ctx, stream, func() (bool, error) {
				if err := writeSSEEvent(ctx, c.Writer, cur.Type, cur.Data); err != nil {
					return false, err
				}
				terminal := !terminalSeen && terminalTracker.Observe(cur)
				if terminal {
					terminalSeen = true
				}
				return terminal, nil
			}); err != nil {
				clientDisconnected = true
				log.Warn(ctx, "Failed to write SSE event", log.Cause(err))

				return
			}
			log.Debug(ctx, "write stream event", log.Any("event", cur))

			if timerC != nil {
				resetTimer(timer, interval)
			}

		case <-timerC:
			if err := writeSSEHeartbeatEvent(ctx, c.Writer, heartbeatFormat); err != nil {
				clientDisconnected = true
				log.Warn(ctx, "Failed to write SSE heartbeat", log.Cause(err))
				return
			}

			heartbeatCount++
			log.Info(ctx, "SSE heartbeat sent",
				log.Int("heartbeat_count", heartbeatCount),
				log.String("heartbeat_format", sseHeartbeatFormatName(heartbeatFormat)),
				log.Duration("interval", interval),
			)

			timer.Reset(interval)
		}
	}
}

// writeSSEStreamEnd finalizes the SSE response once the stream is drained.
//
// terminalSeen reports whether a completion marker was actually written to the
// client. An upstream that ends at EOF without one produces no stream error (see
// the io.EOF branch in the SSE decoder), so without this check the response would
// end silently and the client would read a truncated generation as a successful
// completion. The orchestrator detects the same condition, but only in Close(),
// which runs after this writer returns and the body is already flushed — too late
// to tell the client anything.
func writeSSEStreamEnd(
	c *gin.Context,
	ctx context.Context,
	streamErr error,
	formatErr StreamErrorEncoder,
	terminalSeen bool,
	clientDisconnected *bool,
) {
	switch {
	case terminalSeen:
		if streamErr != nil && !errors.Is(streamErr, context.Canceled) {
			log.Warn(ctx, "Stream error after terminal event was delivered, suppressing trailing error event", log.Cause(streamErr))
		}
	case errors.Is(ctx.Err(), context.DeadlineExceeded) &&
		(streamErr == nil || errors.Is(streamErr, context.Canceled) || errors.Is(streamErr, context.DeadlineExceeded)):
		streamErr = ctx.Err()
		log.Error(ctx, "Stream deadline exceeded", log.Cause(streamErr))
		if err := writeSSEErrorEvent(ctx, c.Writer, formatErr, streamErr); err != nil {
			*clientDisconnected = true
			log.Warn(ctx, "Failed to write SSE deadline error", log.Cause(err))
		}
	case streamErr != nil:
		if errors.Is(streamErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			*clientDisconnected = true

			if !errors.Is(streamErr, context.Canceled) {
				log.Warn(ctx, "Stream error after client disconnected", log.Cause(streamErr))
			}
		} else {
			log.Error(ctx, "Error in stream", log.Cause(streamErr))
			if err := writeSSEErrorEvent(ctx, c.Writer, formatErr, streamErr); err != nil {
				*clientDisconnected = true
				log.Warn(ctx, "Failed to write SSE stream error", log.Cause(err))
			}
		}
	case errors.Is(ctx.Err(), context.Canceled):
		*clientDisconnected = true
	case !terminalSeen:
		log.Error(ctx, "Stream ended without terminal event, reporting incomplete stream to client",
			log.Cause(orchestrator.ErrStreamIncomplete))
		if err := writeSSEErrorEvent(ctx, c.Writer, formatErr, orchestrator.ErrStreamIncomplete); err != nil {
			*clientDisconnected = true
			log.Warn(ctx, "Failed to write incomplete SSE stream error", log.Cause(err))
		}
	}
}

func writeSSEErrorEvent(ctx context.Context, writer http.ResponseWriter, encodeErr StreamErrorEncoder, err error) error {
	event, encodeError := encodeErr(ctx, orchestrator.ClassifyUpstreamTransportError(err))
	if encodeError != nil {
		return encodeError
	}
	return writeSSEEvent(ctx, writer, event.Type, event.Data)
}

func writeSSEEvent(ctx context.Context, writer http.ResponseWriter, event string, data any) error {
	return writeAndFlushSSE(ctx, writer, func(writer io.Writer) error {
		return sse.Encode(writer, sse.Event{Event: event, Data: data})
	})
}

type sseErrorWriter struct {
	writer io.Writer
	err    error
}

func (w *sseErrorWriter) Write(data []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}

	n, err := w.writer.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		w.err = err
	}

	return n, err
}

func (w *sseErrorWriter) WriteString(data string) (int, error) {
	if w.err != nil {
		return 0, w.err
	}

	n, err := io.WriteString(w.writer, data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		w.err = err
	}

	return n, err
}

func writeSSEHeartbeatEvent(ctx context.Context, writer http.ResponseWriter, format sseHeartbeatFormat) error {
	return writeAndFlushSSE(ctx, writer, func(writer io.Writer) error {
		return writeSSEHeartbeat(writer, format)
	})
}

func flushSSE(ctx context.Context, writer http.ResponseWriter) error {
	return writeAndFlushSSE(ctx, writer, nil)
}

func writeAndFlushSSE(ctx context.Context, writer http.ResponseWriter, write func(io.Writer) error) error {
	refreshSSEWriteDeadline(ctx, writer)
	defer clearSSEWriteDeadline(ctx, writer)

	if write != nil {
		errorWriter := &sseErrorWriter{writer: writer}
		if err := write(errorWriter); err != nil {
			return err
		}
		if errorWriter.err != nil {
			return errorWriter.err
		}
	}

	return flushResponseWriter(writer)
}

type responseWriterFlushError interface {
	FlushError() error
}

type responseWriterUnwrapper interface {
	Unwrap() http.ResponseWriter
}

func flushResponseWriter(writer http.ResponseWriter) error {
	if headerWriter, ok := writer.(interface{ WriteHeaderNow() }); ok {
		headerWriter.WriteHeaderNow()
	}
	if flusher, ok := writer.(responseWriterFlushError); ok {
		return flusher.FlushError()
	}
	if unwrapper, ok := writer.(responseWriterUnwrapper); ok {
		return flushResponseWriter(unwrapper.Unwrap())
	}
	if flusher, ok := writer.(http.Flusher); ok {
		flusher.Flush()

		return nil
	}

	return http.ErrNotSupported
}

func refreshSSEWriteDeadline(ctx context.Context, writer http.ResponseWriter) {
	setSSEWriteDeadline(ctx, writer, time.Now().Add(sseWriteTimeout))
}

func clearSSEWriteDeadline(ctx context.Context, writer http.ResponseWriter) {
	setSSEWriteDeadline(ctx, writer, time.Time{})
}

func setSSEWriteDeadline(ctx context.Context, writer http.ResponseWriter, deadline time.Time) {
	err := http.NewResponseController(writer).SetWriteDeadline(deadline)
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		log.Warn(ctx, "Failed to set SSE write deadline", log.Cause(err))
	}
}

func stopTimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

func resetTimer(timer *time.Timer, interval time.Duration) {
	stopTimer(timer)
	timer.Reset(interval)
}

func setSSEHeaders(c *gin.Context) {
	setSSEResponseHeaders(c.Writer.Header())
}

func setSSEResponseHeaders(header http.Header) {
	header.Set("Content-Type", sse.ContentType)
	header.Set("Cache-Control", "no-cache")
	header.Set("Connection", "keep-alive")
}

func writeSSEHeartbeat(writer io.Writer, format sseHeartbeatFormat) error {
	switch format {
	case sseHeartbeatOpenAI:
		_, err := io.WriteString(writer, ": keep-alive\n\n")
		return err
	case sseHeartbeatAnthropic:
		_, err := io.WriteString(writer, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
		return err
	default:
		return errors.New("unsupported SSE heartbeat format")
	}
}

func sseHeartbeatFormatName(format sseHeartbeatFormat) string {
	switch format {
	case sseHeartbeatOpenAI:
		return "openai"
	case sseHeartbeatAnthropic:
		return "anthropic"
	default:
		return "unknown"
	}
}

// WriteBinaryStream writes raw bytes from stream events directly to the response body.
// The first chunk type is treated as the stream Content-Type when present.
func WriteBinaryStream(c *gin.Context, stream streams.Stream[*httpclient.StreamEvent]) {
	ctx := c.Request.Context()
	clientDisconnected := false
	headersWritten := false
	contentType := "application/octet-stream"

	defer func() {
		if clientDisconnected {
			log.Warn(ctx, "Client disconnected")
		}
	}()

	// Same as WriteSSEStream: do not pre-check ctx.Done() before Next(), so a
	// disconnect right after the terminal chunk does not skip drain / completion.
	// The drain after cancellation is bounded by eventsAfterCancel.
	eventsAfterCancel := 0
	terminalDelivered := false

	for {
		if !stream.Next() {
			if err := stream.Err(); err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
					clientDisconnected = true

					// Keep genuine upstream failures visible even when the client is gone.
					if !errors.Is(err, context.Canceled) {
						log.Warn(ctx, "Binary stream error after client disconnected", log.Cause(err))
					}
				} else {
					log.Error(ctx, "Error in binary stream", log.Cause(err))
					if !headersWritten {
						failure := orchestrator.ClassifyUpstreamTransportError(err)
						c.JSON(streamErrorStatus(failure), FormatStreamError(ctx, failure))

						return
					}
				}
			} else if errors.Is(ctx.Err(), context.Canceled) {
				clientDisconnected = true
			}

			if err := writeStreamDelivery(ctx, stream, func() (bool, error) {
				return terminalDelivered, flushResponseWriter(c.Writer)
			}); err != nil {
				clientDisconnected = true
				log.Warn(ctx, "Failed to flush binary stream", log.Cause(err))
			}

			return
		}

		if ctx.Err() != nil {
			eventsAfterCancel++
			if eventsAfterCancel > maxStreamEventsAfterCancel {
				clientDisconnected = true

				log.Warn(ctx, "Binary stream still producing after cancellation, aborting drain",
					log.Int("events_after_cancel", eventsAfterCancel))

				return
			}
		}

		cur := stream.Current()
		if cur != nil && cur.Type == httpclient.BinaryStreamDoneEventType {
			terminalDelivered = true
			continue
		}

		if cur == nil || len(cur.Data) == 0 {
			continue
		}

		if !headersWritten {
			if ct := strings.TrimSpace(cur.Type); ct != "" {
				contentType = ct
			}

			c.Header("Content-Type", contentType)
			c.Header("Cache-Control", "no-cache")
			c.Header("Connection", "keep-alive")
			c.Header("Access-Control-Allow-Origin", "*")
			headersWritten = true
		}

		if n, err := c.Writer.Write(cur.Data); err != nil {
			clientDisconnected = true
			log.Warn(ctx, "Failed to write binary stream chunk", log.Cause(err))

			return
		} else if n != len(cur.Data) {
			clientDisconnected = true
			log.Warn(ctx, "Failed to write binary stream chunk", log.Cause(io.ErrShortWrite))

			return
		}

		if err := flushResponseWriter(c.Writer); err != nil {
			clientDisconnected = true
			log.Warn(ctx, "Failed to flush binary stream", log.Cause(err))

			return
		}
	}
}

func streamErrorStatus(err error) int {
	var quotaErr *orchestrator.QuotaExhaustedError
	if errors.As(err, &quotaErr) {
		return http.StatusServiceUnavailable
	}

	var respErr *llm.ResponseError
	if errors.As(err, &respErr) && respErr.StatusCode != 0 {
		return respErr.StatusCode
	}

	var httpErr *httpclient.Error
	if errors.As(err, &httpErr) && httpErr.StatusCode != 0 {
		return httpErr.StatusCode
	}

	return http.StatusInternalServerError
}

// FormatStreamError formats a stream error into an OpenAI-compatible JSON error object.
// When the error carries no upstream request id, the gateway's own request id from ctx
// is used so clients can always correlate an error event with the request log.
func FormatStreamError(ctx context.Context, err error) any {
	errType := "server_error"
	errCode := ""
	requestID := ""

	var quotaErr *orchestrator.QuotaExhaustedError
	if errors.As(err, &quotaErr) {
		return gin.H{
			"error": gin.H{
				"message": quotaErr.Error(),
				"type":    errTypeQuotaExhausted,
				"code":    errCodeQuotaExhausted,
			},
		}
	}

	var respErr *llm.ResponseError
	if errors.As(err, &respErr) {
		if respErr.Detail.Type != "" {
			errType = respErr.Detail.Type
		}

		errCode = respErr.Detail.Code
		requestID = respErr.Detail.RequestID

		return gin.H{
			"error": gin.H{
				"message": respErr.Detail.Message,
				"type":    errType,
				"code":    errCode,
			},
			"request_id": streamErrorRequestID(ctx, requestID),
		}
	}

	var httpErr *httpclient.Error
	if errors.As(err, &httpErr) && len(httpErr.Body) > 0 {
		if t := gjson.GetBytes(httpErr.Body, "error.type"); t.Exists() && t.Type == gjson.String && t.String() != "" {
			errType = t.String()
		}

		if c := gjson.GetBytes(httpErr.Body, "error.code"); c.Exists() && c.Type == gjson.String && c.String() != "" {
			errCode = c.String()
		}

		if rid := gjson.GetBytes(httpErr.Body, "request_id"); rid.Exists() && rid.Type == gjson.String && rid.String() != "" {
			requestID = rid.String()
		}
	}

	return gin.H{
		"error": gin.H{
			"message": orchestrator.ExtractErrorMessage(err),
			"type":    errType,
			"code":    errCode,
		},
		"request_id": streamErrorRequestID(ctx, requestID),
	}
}

// streamErrorRequestID returns the upstream request id when present, otherwise the
// gateway request id stored in ctx (the value echoed in the AH-Request-Id header).
func streamErrorRequestID(ctx context.Context, requestID string) string {
	if requestID != "" || ctx == nil {
		return requestID
	}

	if id, ok := contexts.GetRequestID(ctx); ok {
		return id
	}

	return ""
}

func wrapQuotaExhaustedAsResponseError(err error) error {
	if err == nil {
		return nil
	}

	var quotaErr *orchestrator.QuotaExhaustedError
	if errors.As(err, &quotaErr) {
		return &llm.ResponseError{
			StatusCode: http.StatusServiceUnavailable,
			Detail: llm.ErrorDetail{
				Message: quotaErr.Error(),
				Type:    errTypeQuotaExhausted,
				Code:    errCodeQuotaExhausted,
			},
		}
	}

	return err
}
