package responses

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/internal/pkg/xjson"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

const WebSocketBetaHeaderValue = "responses_websockets=2026-02-06"

const (
	webSocketSessionHeader    = "Session_id"
	webSocketAccountIDHeader  = "Chatgpt-Account-Id"
	webSocketOriginatorHeader = "Originator"
	webSocketUserAgentHeader  = "User-Agent"
	webSocketOrgHeader        = "Openai-Organization"
	webSocketProjectHeader    = "OpenAI-Project"
	// OpenAI limits Responses WebSocket connections to 60 minutes. The
	// Codex store=false path depends on connection-local state: real upstream
	// probes show reconnecting loses previous_response_id recovery, and
	// prompt-cache hits appear only when the same WebSocket is reused. Keep
	// useful idle connections close to the upstream cap, but leave enough
	// headroom for a new turn to finish before that cap is reached.
	defaultWebSocketIdleTTL         = 50 * time.Minute
	defaultWebSocketMaxLifetime     = 50 * time.Minute
	defaultWebSocketMaxPoolSize     = 128
	defaultWebSocketMaxRetainedTurn = 16 << 20
	minWebSocketCleanupDelay        = 10 * time.Millisecond
)

type WebSocketExecutor struct {
	inner         pipeline.Executor
	transport     *http.Transport
	compression   websocket.CompressionMode
	officialCodex bool

	mu               sync.Mutex
	pool             map[webSocketPoolKey]*pooledWebSocketConn
	cleanupScheduled bool
	cleanupTimer     *time.Timer
	closed           bool
	idleTTL          time.Duration
	maxLifetime      time.Duration
	maxPoolSize      int
	maxRetainedTurn  int
	retainedBudget   *shared.ResponsesBudget
	generation       uint64
}

// NewCodexWebSocketExecutor enables the official Codex transport's compression
// and replay rules. Compatible relays use the generic Responses executor.
func NewCodexWebSocketExecutor(inner pipeline.Executor) *WebSocketExecutor {
	executor := NewWebSocketExecutorWithCompression(inner)
	executor.officialCodex = true
	return executor
}

// NewWebSocketExecutorWithCompression offers permessage-deflate without
// sharing a compression dictionary across turns. A peer that declines the
// extension uses ordinary frames on the same connection.
func NewWebSocketExecutorWithCompression(inner pipeline.Executor) *WebSocketExecutor {
	executor := NewWebSocketExecutor(inner)
	executor.compression = websocket.CompressionNoContextTakeover
	return executor
}

func NewWebSocketExecutor(inner pipeline.Executor) *WebSocketExecutor {
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSHandshakeTimeout: 30 * time.Second,
	}
	if hc, ok := inner.(*httpclient.HttpClient); ok {
		transport.Proxy = hc.ProxyFunc()
		if native := hc.GetNativeClient(); native != nil {
			if source, ok := native.Transport.(*http.Transport); ok {
				transport.ProxyConnectHeader = source.ProxyConnectHeader.Clone()
				transport.GetProxyConnectHeader = source.GetProxyConnectHeader
				if source.TLSClientConfig != nil {
					transport.TLSClientConfig = source.TLSClientConfig.Clone()
					transport.TLSClientConfig.NextProtos = []string{"http/1.1"}
				}
			}
		}
	}

	return &WebSocketExecutor{
		inner:           inner,
		transport:       transport,
		pool:            map[webSocketPoolKey]*pooledWebSocketConn{},
		idleTTL:         defaultWebSocketIdleTTL,
		maxLifetime:     defaultWebSocketMaxLifetime,
		maxPoolSize:     defaultWebSocketMaxPoolSize,
		maxRetainedTurn: defaultWebSocketMaxRetainedTurn,
		retainedBudget:  shared.NewResponsesBudget(64 << 20),
	}
}

func (e *WebSocketExecutor) Do(ctx context.Context, request *httpclient.Request) (*httpclient.Response, error) {
	stream, err := e.DoStream(ctx, request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = stream.Close() }()

	chunks := make([]*httpclient.StreamEvent, 0, 16)
	for stream.Next() {
		ev := stream.Current()
		if ev == nil {
			continue
		}
		chunks = append(chunks, &httpclient.StreamEvent{
			Type:        ev.Type,
			LastEventID: ev.LastEventID,
			Data:        append([]byte(nil), ev.Data...),
		})
	}
	if err := stream.Err(); err != nil {
		return nil, err
	}
	if err := TopLevelWebSocketError(chunks); err != nil {
		return nil, err
	}

	body, _, err := AggregateStreamChunks(ctx, chunks)
	if err != nil {
		return nil, err
	}

	// Response-level terminal events (response.failed, response.cancelled,
	// response.incomplete) are valid Responses API payloads, not transport
	// failures. Keep them as HTTP 200 response objects so callers can inspect
	// body.status/error/incomplete_details instead of retrying or disabling the
	// channel as if the WebSocket transport failed.
	return &httpclient.Response{
		StatusCode: http.StatusOK,
		Headers: http.Header{
			"Content-Type": []string{"application/json"},
		},
		Body:    body,
		Request: request,
	}, nil
}

// TopLevelWebSocketError returns an error when collected WebSocket stream events contain a top-level protocol error.
//
// A top-level `error` frame means the upstream failed, not the request. Report
// it as a *httpclient.Error so the orchestrator can retry the channel, and keep
// the frame's own status, code and message: a frame that fails strict decoding
// must still surface the provider's reason instead of a bare constant.
func TopLevelWebSocketError(chunks []*httpclient.StreamEvent) error {
	for _, chunk := range chunks {
		if chunk == nil || chunk.Type != string(StreamEventTypeError) {
			continue
		}

		return newWebSocketErrorEvent(chunk.Data)
	}

	return nil
}

// webSocketErrorFrameMaxBytes bounds the raw frame copied into an error body;
// a pathological provider must not inflate every retry response.
const webSocketErrorFrameMaxBytes = 4 << 10

// newWebSocketErrorEvent converts a top-level error frame into an upstream
// error. A frame without a usable 4xx/5xx status becomes 502: the orchestrator
// treats 502 as retryable, so one broken connection cannot fail every request
// for the whole window.
func newWebSocketErrorEvent(raw []byte) *httpclient.Error {
	status, detail := webSocketErrorEventDetail(raw)

	return &httpclient.Error{
		StatusCode: status,
		Status:     http.StatusText(status),
		Body: xjson.MustMarshal(struct {
			Error map[string]string `json:"error"`
		}{Error: detail}),
	}
}

// newErrorEventResponseError converts a top-level Responses error frame into
// the unified streaming error. eventType is the transport-declared event name,
// which still identifies the frame when the payload cannot be decoded: a
// receiver that cannot parse the frame's JSON reports an empty type, and a
// malformed frame whose payload unambiguously starts an `error` frame must
// still surface the provider's reason. A frame without a usable 4xx/5xx
// status becomes 502, the same retryable classification the non-streaming
// path uses.
func newErrorEventResponseError(raw []byte, eventType string) *llm.ResponseError {
	if eventType != string(StreamEventTypeError) && !isErrorFrameCandidate(raw) {
		return nil
	}

	status, detail := webSocketErrorEventDetail(raw)

	return &llm.ResponseError{
		StatusCode: status,
		Detail: llm.ErrorDetail{
			Message: detail["message"],
			Type:    detail["type"],
			Code:    detail["code"],
			Param:   detail["param"],
		},
	}
}

// isErrorFrameCandidate reports whether raw can be classified as a top-level
// error frame. Fully decodable frames are classified by their type field;
// malformed frames by the frame prefix that the receiver itself could not
// parse. Anything else is left to the generic decode error so non-error
// frames keep their existing behavior.
func isErrorFrameCandidate(raw []byte) bool {
	var frame struct {
		Type  string          `json:"type"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &frame); err == nil {
		if frame.Type == string(StreamEventTypeError) {
			return true
		}

		return isNonEmptyJSONErrorValue(frame.Error)
	}

	return strings.HasPrefix(strings.TrimSpace(string(raw)), `{"type":"error"`)
}

// isNonEmptyJSONErrorValue reports whether an error field carries a real error.
// Providers that omit the event type still report failures as a top-level error
// object or scalar, while null, empty strings, empty objects and empty arrays
// carry no failure detail.
func isNonEmptyJSONErrorValue(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false
	}

	var value any
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
		return true
	}

	switch typed := value.(type) {
	case nil:
		return false
	case string:
		return typed != ""
	case map[string]any:
		return len(typed) > 0
	case []any:
		return len(typed) > 0
	default:
		return true
	}
}

// webSocketErrorEventDetail extracts what the provider reported. Providers
// disagree on the frame shape: `status` may be a number or a string, and
// `code`/`message`/`param` may sit on the frame or inside `error`. Values are
// normalized to strings so inbound transformers can decode the body into their
// error detail without a second failure.
func webSocketErrorEventDetail(raw []byte) (int, map[string]string) {
	detail := map[string]string{}

	var frame map[string]any
	if err := json.Unmarshal(raw, &frame); err != nil {
		detail["message"] = fmt.Sprintf("websocket error event: failed to decode error frame: %s; body: %s", err, truncateWebSocketErrorFrame(raw))
		detail["type"] = "upstream_error"

		return http.StatusBadGateway, detail
	}

	status, ok := webSocketErrorStatus(frame["status"])
	if !ok {
		status = http.StatusBadGateway
	}

	setWebSocketErrorText(detail, "message", frame["message"])
	setWebSocketErrorText(detail, "code", frame["code"])
	setWebSocketErrorText(detail, "param", frame["param"])

	if nested, ok := frame["error"].(map[string]any); ok {
		for _, key := range []string{"message", "code", "type", "param"} {
			setWebSocketErrorText(detail, key, nested[key])
		}

		for key, value := range nested {
			if _, ok := detail[key]; ok {
				continue
			}
			if text := webSocketErrorText(value); text != "" {
				detail[key] = text
			}
		}
	} else if text := webSocketErrorText(frame["error"]); text != "" {
		detail["message"] = text
	}

	if detail["message"] == "" {
		detail["message"] = detail["code"]
	}
	if detail["message"] == "" {
		detail["message"] = "websocket error event: " + truncateWebSocketErrorFrame(raw)
	}
	if detail["type"] == "" {
		detail["type"] = webSocketErrorTypeFromCode(detail["code"])
	}
	if detail["type"] == "" {
		detail["type"] = "upstream_error"
	}

	return status, detail
}

func setWebSocketErrorText(detail map[string]string, key string, value any) {
	if text := webSocketErrorText(value); text != "" {
		detail[key] = text
	}
}

// webSocketErrorTypeFromCode keeps the historical "code doubles as type" shape
// for symbolic codes. A numeric code is an HTTP status, not an error type, so
// it must not be copied into `error.type`.
func webSocketErrorTypeFromCode(code string) string {
	if code == "" {
		return ""
	}

	for _, r := range code {
		if r < '0' || r > '9' {
			return code
		}
	}

	return ""
}

func webSocketErrorText(value any) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	default:
		return ""
	}
}

func webSocketErrorStatus(value any) (int, bool) {
	switch v := value.(type) {
	case float64:
		if v != math.Trunc(v) {
			return 0, false
		}

		status := int(v)
		if status >= http.StatusBadRequest && status <= 599 {
			return status, true
		}
	case string:
		status, err := strconv.Atoi(strings.TrimSpace(v))
		if err == nil && status >= http.StatusBadRequest && status <= 599 {
			return status, true
		}
	}

	return 0, false
}

func truncateWebSocketErrorFrame(raw []byte) string {
	text := strings.TrimSpace(string(raw))
	if len(text) <= webSocketErrorFrameMaxBytes {
		return text
	}

	return fmt.Sprintf("%s... (%d bytes truncated)",
		strings.ToValidUTF8(text[:webSocketErrorFrameMaxBytes], ""),
		len(text)-webSocketErrorFrameMaxBytes)
}

// DoStream sends response.create on an exclusive connection lease and transfers
// its ownership to the returned stream. Idle timing excludes pooled lease waits
// and pauses between the consumer's calls to Next.
func (e *WebSocketExecutor) DoStream(ctx context.Context, request *httpclient.Request) (streams.Stream[*httpclient.StreamEvent], error) {
	if request == nil {
		return nil, fmt.Errorf("request is nil")
	}
	if e == nil {
		return nil, fmt.Errorf("websocket executor is nil")
	}

	wsURL, err := toWebSocketURL(request.URL)
	if err != nil {
		return nil, err
	}

	payload, err := buildWebSocketCreatePayload(request.Body)
	if err != nil {
		return nil, err
	}

	headers := request.Headers.Clone()
	if headers == nil {
		headers = http.Header{}
	}
	for k := range managedWebSocketHeaders() {
		headers.Del(k)
	}
	if request.Auth != nil {
		if err := applyWebSocketAuth(headers, request.Auth); err != nil {
			return nil, err
		}
	}
	headers.Set("OpenAI-Beta", WebSocketBetaHeaderValue)
	if lane := shared.GetResponsesLane(ctx); lane != nil {
		headers.Set(webSocketSessionHeader, lane.ID())
	}

	hasContinuation := explicitPreviousResponseID(payload) != ""
	stream, err := e.startWebSocketStream(ctx, request, wsURL, headers, payload)
	if !errors.Is(err, errWebSocketClosedBeforeSend) {
		return stream, err
	}
	if hasContinuation {
		return nil, shared.ResponsesRecoveryError()
	}

	// The socket closed before any write. Rebuild from the original request
	// so a delta derived for the old socket is never reused on the new one.
	payload, err = buildWebSocketCreatePayload(request.Body)
	if err != nil {
		return nil, err
	}
	return e.startWebSocketStream(ctx, request, wsURL, headers, payload)
}

func (e *WebSocketExecutor) startWebSocketStream(ctx context.Context, request *httpclient.Request, wsURL string, headers http.Header, payload map[string]any) (streams.Stream[*httpclient.StreamEvent], error) {
	lease, err := e.acquirePreparedLease(ctx, request, wsURL, headers, payload)
	if err != nil {
		if cause := httpclient.StreamContextError(ctx); cause != nil {
			err = cause
		}
		return nil, err
	}
	// Waiting for another request's pooled lease is local queueing. Start
	// inactivity tracking only once this request can write upstream.
	parentCtx := ctx
	ctx, activity, stopIdle := httpclient.NewStreamIdleContext(ctx)
	streamOwned := false
	defer func() {
		if !streamOwned {
			stopIdle()
		}
	}()
	setWebSocketActivity(lease.activityConn, activity)

	if err := lease.write(ctx, payload); err != nil {
		// Only a confirmed pre-send close allows reacquisition. A failed write
		// can mean upstream accepted the request before the error surfaced.
		setWebSocketActivity(lease.activityConn, nil)
		lease.release(true)

		if cause := httpclient.StreamContextError(ctx); cause != nil {
			err = cause
		}
		return nil, fmt.Errorf("failed to write response.create websocket event: %w", err)
	}

	httpclient.SetStreamIdleWaiting(ctx, false)
	stream := &webSocketStream{ctx: ctx, parentCtx: parentCtx, lease: lease, done: make(chan struct{}), stopIdle: stopIdle}
	streamOwned = true
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.ErrorContext(ctx, "websocket cancellation watcher panicked", slog.Any("panic", recovered))
			}
		}()
		select {
		case <-ctx.Done():
			_ = stream.Close()
		case <-stream.done:
		}
	}()

	return stream, nil
}

func (e *WebSocketExecutor) Inner() pipeline.Executor {
	if e == nil {
		return nil
	}
	return e.inner
}

func (e *WebSocketExecutor) Close() error {
	if e == nil {
		return nil
	}

	e.mu.Lock()
	e.closed = true
	if e.cleanupTimer != nil {
		e.cleanupTimer.Stop()
		e.cleanupTimer = nil
	}
	e.cleanupScheduled = false
	idle := make([]*pooledWebSocketConn, 0, len(e.pool))
	for key, pc := range e.pool {
		if pc == nil {
			delete(e.pool, key)
			continue
		}
		if len(pc.inFlight) > 0 {
			continue
		}
		delete(e.pool, key)
		idle = append(idle, pc)
	}
	e.mu.Unlock()

	for _, pc := range idle {
		pc.close()
	}
	return nil
}

type webSocketPoolKey struct {
	ChannelID  int
	Model      string
	URL        string
	SessionID  string
	Scope      string
	Auth       string
	AccountID  string
	Originator string
	UserAgent  string
	Org        string
	Project    string
	BetaHeader string
	Headers    string
}

type pooledWebSocketConn struct {
	codexTurnID  string
	receiver     *webSocketReceiver
	key          webSocketPoolKey
	conn         *websocket.Conn
	activityConn *webSocketActivityConn
	inFlight     chan struct{}
	createdAt    time.Time
	lastUsedAt   time.Time
	used         bool

	mu             sync.Mutex
	closed         bool
	lastTurn       webSocketTurn
	lastResponseID string
	generation     uint64
	retainedBytes  int
	budget         *shared.ResponsesBudget
	lane           *shared.ResponsesLane
	origin         shared.ResponsesOrigin
}

type webSocketLease struct {
	receiver     *webSocketReceiver
	readTarget   *webSocketReadTarget
	conn         *websocket.Conn
	activityConn *webSocketActivityConn
	owner        *WebSocketExecutor
	pooled       *pooledWebSocketConn
	reused       bool
	nextInput    webSocketInput
	once         sync.Once
	generation   uint64
	native       bool
	skipDelta    bool
}

func (e *WebSocketExecutor) acquirePreparedLease(ctx context.Context, request *httpclient.Request, wsURL string, headers http.Header, payload map[string]any) (*webSocketLease, error) {
	lease, err := e.acquire(ctx, request, wsURL, headers)
	if err != nil {
		return nil, err
	}

	lease.native = shared.IsResponsesWebSocket(ctx)
	lease.skipDelta = request.TransformerMetadata[droppedToolIdentityKey] == true ||
		(lease.pooled != nil && lease.pooled.codexTurnID != "" && request.TransformerMetadata[explicitReplayMetadataKey] == true)
	if err := prepareWebSocketPayloadForLease(payload, lease); err != nil {
		lease.release(true)
		return nil, err
	}
	if attempt := shared.GetResponsesAttempt(ctx); attempt != nil {
		origin := attempt.Origin()
		if explicitPreviousResponseID(payload) != "" && origin.Generation != 0 && origin.Generation != lease.generation {
			lease.release(true)
			return nil, shared.ResponsesRecoveryError()
		}
		origin.Generation = lease.generation
		attempt.SetOrigin(origin)
		if lane := shared.GetResponsesLane(ctx); lane != nil && lease.pooled != nil {
			lease.pooled.mu.Lock()
			lease.pooled.lane, lease.pooled.origin = lane, origin
			lease.pooled.mu.Unlock()
			if !lane.RegisterLease(origin, func() { e.evict(lease.pooled) }) {
				lease.release(true)
				return nil, shared.ResponsesRecoveryError()
			}
		}
	}

	return lease, nil
}

func (e *WebSocketExecutor) acquire(ctx context.Context, request *httpclient.Request, wsURL string, headers http.Header) (*webSocketLease, error) {
	key, ok := e.poolKey(ctx, request, wsURL, headers)
	if !ok {
		conn, activityConn, err := e.dial(ctx, request, wsURL, headers)
		if err != nil {
			return nil, err
		}
		return &webSocketLease{conn: conn, activityConn: activityConn, receiver: newWebSocketReceiver(conn, nil)}, nil
	}

	for {
		pc, err := e.getOrDialPooled(ctx, request, key, wsURL, headers)
		if err != nil {
			return nil, err
		}

		select {
		case pc.inFlight <- struct{}{}:
			closed, expired, used := pc.leaseState(time.Now(), e.maxLifetime)
			if closed || expired || pc.receiver.ended() {
				<-pc.inFlight
				e.evict(pc)
				continue
			}
			return &webSocketLease{conn: pc.conn, activityConn: pc.activityConn, receiver: pc.receiver, owner: e, pooled: pc, reused: used, generation: pc.generation}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (e *WebSocketExecutor) getOrDialPooled(ctx context.Context, request *httpclient.Request, key webSocketPoolKey, wsURL string, headers http.Header) (*pooledWebSocketConn, error) {
	now := time.Now()
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, fmt.Errorf("websocket executor is closed")
	}
	e.cleanupExpiredLocked(now)
	if pc := e.pool[key]; pc != nil && !pc.isClosed() {
		e.mu.Unlock()
		return pc, nil
	}
	e.mu.Unlock()

	conn, activityConn, err := e.dial(ctx, request, wsURL, headers)
	if err != nil {
		return nil, err
	}

	pc := &pooledWebSocketConn{
		key:          key,
		conn:         conn,
		activityConn: activityConn,
		inFlight:     make(chan struct{}, 1),
		createdAt:    now,
		lastUsedAt:   now,
	}
	// Only the upgrade's headers reached the server. Subsequent HTTP
	// requests can supply a different turn ID while reusing this socket.
	if e.officialCodex {
		pc.codexTurnID = codexHandshakeTurnID(headers)
	}

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		_ = conn.CloseNow()
		return nil, fmt.Errorf("websocket executor is closed")
	}
	if existing := e.pool[key]; existing != nil && !existing.isClosed() {
		e.mu.Unlock()
		_ = conn.CloseNow()
		return existing, nil
	}
	// maxPoolSize is a hard cap on tracked pooled sessions (idle + in-flight).
	// If every tracked session is currently in-flight, this returns capacity
	// backpressure instead of opening unbounded overflow WebSockets. Same-session
	// concurrency does not hit this branch; it waits on that session's inFlight slot.
	if e.maxPoolSize > 0 && len(e.pool) >= e.maxPoolSize && !e.evictOldestIdleLocked() {
		e.mu.Unlock()
		_ = conn.CloseNow()
		return nil, fmt.Errorf("websocket session pool is full")
	}
	pc.receiver = newWebSocketReceiver(conn, func() { e.evict(pc) })
	e.pool[key] = pc
	e.generation++
	pc.generation = e.generation
	pc.budget = e.retainedBudget
	e.scheduleCleanupLocked(now)
	e.mu.Unlock()

	return pc, nil
}

func (e *WebSocketExecutor) poolKey(ctx context.Context, request *httpclient.Request, wsURL string, headers http.Header) (webSocketPoolKey, bool) {
	sessionID := strings.TrimSpace(headers.Get(webSocketSessionHeader))
	if lane := shared.GetResponsesLane(ctx); lane != nil {
		sessionID = lane.ID()
	}
	if sessionID == "" {
		if value, ok := shared.GetSessionID(ctx); ok {
			sessionID = strings.TrimSpace(value)
		}
	}
	if sessionID == "" {
		return webSocketPoolKey{}, false
	}
	scope, ok := shared.GetSessionScope(ctx)
	if !ok || strings.TrimSpace(scope) == "" {
		return webSocketPoolKey{}, false
	}

	key := webSocketPoolKey{
		URL:        wsURL,
		SessionID:  sessionID,
		Scope:      strings.TrimSpace(scope),
		Auth:       authPoolIdentity(request.Auth, headers),
		AccountID:  strings.TrimSpace(headers.Get(webSocketAccountIDHeader)),
		Originator: strings.TrimSpace(headers.Get(webSocketOriginatorHeader)),
		UserAgent:  strings.TrimSpace(headers.Get(webSocketUserAgentHeader)),
		Org:        strings.TrimSpace(headers.Get(webSocketOrgHeader)),
		Project:    strings.TrimSpace(headers.Get(webSocketProjectHeader)),
		BetaHeader: strings.TrimSpace(headers.Get("OpenAI-Beta")),
		Headers:    headerPoolIdentity(headers),
	}
	if attempt := shared.GetResponsesAttempt(ctx); attempt != nil {
		origin := attempt.Origin()
		key.ChannelID, key.Model = origin.ChannelID, origin.Model
	}
	return key, true
}

func headerPoolIdentity(headers http.Header) string {
	if len(headers) == 0 {
		return ""
	}
	keys := make([]string, 0, len(headers))
	for key := range headers {
		canonical := http.CanonicalHeaderKey(key)
		if _, excluded := webSocketPoolIdentityExcludedHeaders[canonical]; excluded {
			continue
		}
		keys = append(keys, canonical)
	}
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)

	var builder strings.Builder
	for _, key := range keys {
		values := slices.Clone(headers.Values(key))
		sort.Strings(values)
		builder.WriteString(key)
		builder.WriteByte(':')
		for _, value := range values {
			builder.WriteString(value)
			builder.WriteByte('\x00')
		}
		builder.WriteByte('\n')
	}

	return hashSecret(builder.String())
}

var webSocketPoolIdentityExcludedHeaders = canonicalHeaderSet(
	// Already represented as dedicated webSocketPoolKey fields.
	"Authorization",
	webSocketSessionHeader,
	webSocketAccountIDHeader,
	webSocketOriginatorHeader,
	webSocketUserAgentHeader,
	webSocketOrgHeader,
	webSocketProjectHeader,
	"OpenAI-Beta",

	// Protocol/request-shape headers do not affect the WebSocket session identity.
	"Accept",
	"Cache-Control",
	"Connection",

	// Per-request observability headers must not shard the session pool.
	"Baggage",
	"Traceparent",
	"Tracestate",
	"Sentry-Trace",
	"Uber-Trace-Id",
	"X-Amzn-Trace-Id",
	"X-B3-Flags",
	"X-B3-ParentSpanId",
	"X-B3-Sampled",
	"X-B3-SpanId",
	"X-B3-TraceId",
	"X-Cloud-Trace-Context",
	"X-Client-Request-Id",
	"X-Codex-Turn-Metadata",
	"X-Correlation-Id",
	"X-Datadog-Parent-Id",
	"X-Datadog-Sampling-Priority",
	"X-Datadog-Trace-Id",
	"X-Request-Id",
	"X-Request-Start",
	"X-Span-Id",
	"X-Trace-Id",
)

func canonicalHeaderSet(keys ...string) map[string]struct{} {
	set := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		set[http.CanonicalHeaderKey(key)] = struct{}{}
	}
	return set
}

func authPoolIdentity(auth *httpclient.AuthConfig, headers http.Header) string {
	if auth != nil {
		return auth.Type + ":" + auth.HeaderKey + ":" + hashSecret(auth.APIKey)
	}
	return hashSecret(headers.Get("Authorization"))
}

func hashSecret(value string) string {
	if value == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func (e *WebSocketExecutor) evictOldestIdleLocked() bool {
	var oldestKey webSocketPoolKey
	var oldest *pooledWebSocketConn
	for key, pc := range e.pool {
		if pc == nil {
			delete(e.pool, key)
			continue
		}
		closed, lastUsedAt, _ := pc.poolState(time.Now(), e.maxLifetime)
		if closed {
			delete(e.pool, key)
			continue
		}
		if len(pc.inFlight) > 0 {
			continue
		}
		if oldest == nil || lastUsedAt.Before(oldest.poolLastUsedAt()) {
			oldestKey = key
			oldest = pc
		}
	}
	if oldest == nil {
		return false
	}
	delete(e.pool, oldestKey)
	oldest.close()
	return true
}

func (e *WebSocketExecutor) cleanupExpiredLocked(now time.Time) {
	for key, pc := range e.pool {
		if pc == nil {
			delete(e.pool, key)
			continue
		}
		closed, lastUsedAt, expired := pc.poolState(now, e.maxLifetime)
		if closed {
			delete(e.pool, key)
			continue
		}
		if len(pc.inFlight) > 0 {
			continue
		}
		if expired || (e.idleTTL > 0 && now.Sub(lastUsedAt) > e.idleTTL) {
			delete(e.pool, key)
			pc.close()
		}
	}
}

func (e *WebSocketExecutor) scheduleCleanupLocked(now time.Time) {
	if e.closed || e.cleanupScheduled || len(e.pool) == 0 || (e.idleTTL <= 0 && e.maxLifetime <= 0) {
		return
	}
	delay := e.nextCleanupDelayLocked(now)
	e.cleanupScheduled = true
	e.cleanupTimer = time.AfterFunc(delay, e.runScheduledCleanup)
}

func (e *WebSocketExecutor) runScheduledCleanup() {
	now := time.Now()
	e.mu.Lock()
	e.cleanupScheduled = false
	e.cleanupTimer = nil
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.cleanupExpiredLocked(now)
	e.scheduleCleanupLocked(now)
	e.mu.Unlock()
}

func (e *WebSocketExecutor) nextCleanupDelayLocked(now time.Time) time.Duration {
	var delay time.Duration
	for _, pc := range e.pool {
		if pc == nil || len(pc.inFlight) > 0 {
			continue
		}
		closed, lastUsedAt, expired := pc.poolState(now, e.maxLifetime)
		if closed || expired {
			return minWebSocketCleanupDelay
		}
		if e.idleTTL > 0 {
			remaining := e.idleTTL - now.Sub(lastUsedAt)
			if remaining <= 0 {
				return minWebSocketCleanupDelay
			}
			if delay == 0 || remaining < delay {
				delay = remaining
			}
		}
		if e.maxLifetime > 0 {
			remaining := e.maxLifetime - now.Sub(pc.createdAt)
			if remaining <= 0 {
				return minWebSocketCleanupDelay
			}
			if delay == 0 || remaining < delay {
				delay = remaining
			}
		}
	}
	if delay <= 0 {
		if e.idleTTL > 0 {
			return e.idleTTL
		}
		if e.maxLifetime > 0 {
			return e.maxLifetime
		}
		return minWebSocketCleanupDelay
	}
	if delay < minWebSocketCleanupDelay {
		return minWebSocketCleanupDelay
	}
	return delay
}

func (e *WebSocketExecutor) evict(pc *pooledWebSocketConn) {
	if pc == nil {
		return
	}
	e.mu.Lock()
	if e.pool[pc.key] == pc {
		delete(e.pool, pc.key)
	}
	e.mu.Unlock()
	pc.close()
}

func (pc *pooledWebSocketConn) leaseState(now time.Time, maxLifetime time.Duration) (closed bool, expired bool, used bool) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.closed, maxLifetime > 0 && now.Sub(pc.createdAt) > maxLifetime, pc.used
}

func (pc *pooledWebSocketConn) poolState(now time.Time, maxLifetime time.Duration) (closed bool, lastUsedAt time.Time, expired bool) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.closed, pc.lastUsedAt, maxLifetime > 0 && now.Sub(pc.createdAt) > maxLifetime
}

func (pc *pooledWebSocketConn) poolLastUsedAt() time.Time {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.lastUsedAt
}

func (pc *pooledWebSocketConn) isClosed() bool {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.closed
}

func (pc *pooledWebSocketConn) markUsed() {
	pc.mu.Lock()
	pc.lastUsedAt = time.Now()
	pc.used = true
	pc.mu.Unlock()
}

func (pc *pooledWebSocketConn) close() {
	pc.mu.Lock()
	if pc.closed {
		pc.mu.Unlock()
		return
	}
	pc.closed = true
	if pc.lane != nil {
		pc.lane.ForgetLease(pc.origin)
	}
	if pc.budget != nil {
		pc.budget.Replace(pc.retainedBytes, 0)
	}
	pc.retainedBytes = 0
	pc.lastTurn = webSocketTurn{}
	pc.lastResponseID = ""
	pc.mu.Unlock()
	pc.receiver.close()
}

func (pc *pooledWebSocketConn) previousTurn() (webSocketTurn, string) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.lastTurn, pc.lastResponseID
}

func (l *webSocketLease) release(evict bool) {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.readTarget != nil {
			l.receiver.detach(l.readTarget)
		}
		if l.pooled == nil {
			l.receiver.close()
			return
		}
		if l.owner != nil {
			l.owner.releasePooled(l.pooled, evict)
			return
		}
		if evict {
			l.pooled.close()
		} else {
			l.pooled.markUsed()
		}
		l.pooled.releaseSlot()
	})
}

func (pc *pooledWebSocketConn) releaseSlot() {
	select {
	case <-pc.inFlight:
	default:
	}
}

func (e *WebSocketExecutor) releasePooled(pc *pooledWebSocketConn, evict bool) {
	e.mu.Lock()
	if !evict && !e.closed {
		// Close skips in-flight connections, so publish the idle slot before unlocking.
		pc.markUsed()
		pc.releaseSlot()
		e.scheduleCleanupLocked(time.Now())
		e.mu.Unlock()
		return
	}

	if e.pool[pc.key] == pc {
		delete(e.pool, pc.key)
	}
	e.mu.Unlock()

	// A waiting lease must see the connection as closed when it acquires the slot.
	pc.close()
	pc.releaseSlot()
}

func toWebSocketURL(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("invalid websocket request url: %w", err)
	}

	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "wss", "ws":
	default:
		return "", fmt.Errorf("unsupported websocket request scheme %q", u.Scheme)
	}

	return u.String(), nil
}

func prepareWebSocketPayloadForLease(payload map[string]any, lease *webSocketLease) error {
	if explicitID := explicitPreviousResponseID(payload); explicitID != "" {
		if lease == nil || lease.pooled == nil || !lease.reused {
			return shared.ResponsesRecoveryError()
		}
		lease.pooled.mu.Lock()
		valid := !lease.pooled.closed && lease.pooled.generation == lease.generation && lease.pooled.lastResponseID == explicitID
		lease.pooled.mu.Unlock()
		if !valid {
			return shared.ResponsesRecoveryError()
		}
		return nil
	}
	if lease == nil || lease.pooled == nil {
		return nil
	}
	// Server-managed history cannot be verified from the client input alone.
	// Skip both lookup and retention so the next turn cannot inherit it.
	if lease.native || payload["conversation"] != nil || payload["prompt"] != nil || payload["context_management"] != nil {
		return nil
	}

	input, ok := payload["input"].([]any)
	if !ok || len(input) == 0 {
		return nil
	}

	previous, id := lease.pooled.previousTurn()
	next, matches, err := fingerprintWebSocketInput(payload["model"], input, previous.input)
	if err != nil {
		return err
	}
	lease.nextInput = next
	if !lease.reused || id == "" || !matches {
		return nil
	}

	// Typed conversion can strip an explicit edit anywhere in the prefix.
	// Keep the full input's fingerprint for the next turn.
	if lease.skipDelta {
		return nil
	}
	suffix, ok := previous.suffix(input, lease.pooled.codexTurnID)
	if !ok || suffixStartsWithResponseOutput(suffix) {
		return nil
	}
	payload["input"] = suffix
	payload["previous_response_id"] = id
	return nil
}

func explicitPreviousResponseID(payload map[string]any) string {
	value, ok := payload["previous_response_id"]
	if !ok {
		return ""
	}
	previousResponseID, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(previousResponseID)
}

func suffixStartsWithResponseOutput(suffix []any) bool {
	item, ok := suffix[0].(map[string]any)
	if !ok {
		return false
	}
	switch item["type"] {
	case "reasoning", "function_call", "custom_tool_call":
		return true
	}
	return item["role"] == "assistant"
}

func buildWebSocketCreatePayload(body []byte) (map[string]any, error) {
	payload := map[string]any{}
	if len(body) > 0 {
		decoded, err := decodeJSONValue(bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("failed to decode responses request body: %w", err)
		}
		var ok bool
		payload, ok = decoded.(map[string]any)
		if !ok {
			return nil, errors.New("expected a Responses request object")
		}
	}

	payload["type"] = "response.create"
	delete(payload, "stream")
	delete(payload, "background")

	return payload, nil
}

func applyWebSocketAuth(headers http.Header, auth *httpclient.AuthConfig) error {
	switch auth.Type {
	case httpclient.AuthTypeBearer:
		headers.Set("Authorization", "Bearer "+auth.APIKey)
	case httpclient.AuthTypeAPIKey:
		if auth.HeaderKey == "" {
			return fmt.Errorf("api key header is required")
		}
		headers.Set(auth.HeaderKey, auth.APIKey)
	default:
		return fmt.Errorf("unsupported auth type %q", auth.Type)
	}

	return nil
}

func managedWebSocketHeaders() map[string]struct{} {
	return map[string]struct{}{
		"Sec-Websocket-Extensions": {},
		"Content-Length":           {},
		"Content-Type":             {},
		"Host":                     {},
	}
}

func newWebSocketDialError(request *httpclient.Request, resp *http.Response, err error) error {
	if resp == nil {
		return fmt.Errorf("websocket dial failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return fmt.Errorf("websocket dial failed: %w", err)
	}

	return &httpclient.Error{
		Method:     request.Method,
		URL:        request.URL,
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		Body:       body,
		Headers:    resp.Header,
	}
}

type webSocketStream struct {
	ctx       context.Context
	parentCtx context.Context
	lease     *webSocketLease
	done      chan struct{}
	doneOnce  sync.Once
	mu        sync.Mutex
	current   *httpclient.StreamEvent
	err       error
	closed    bool
	terminal  bool
	stopIdle  func()
}

// Next times upstream reads while yielding terminal response events before
// releasing the lease. Read failures and recovery events evict the connection.
func (s *webSocketStream) Next() bool {
	if s.contextCancelled() {
		return false
	}
	if s.isClosed() {
		return false
	}

	s.mu.Lock()
	lease := s.lease
	s.mu.Unlock()
	httpclient.SetStreamIdleWaiting(s.ctx, true)
	msg, err := lease.receiver.next(s.ctx, lease.readTarget)
	httpclient.SetStreamIdleWaiting(s.ctx, false)
	if err != nil {
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return false
		}
		if websocket.CloseStatus(err) == websocket.StatusNormalClosure || strings.Contains(err.Error(), "use of closed network connection") {
			err = fmt.Errorf("upstream websocket closed before terminal response event: %w: %w", llm.ErrStreamIncomplete, err)
		}
		s.setErr(err)
		s.finish(true)
		return false
	}

	typ := streamEventType(msg)
	if typ == "error" && isWebSocketRecoveryEvent(msg) {
		s.setErr(shared.ResponsesRecoveryError())
		s.finish(true)
		return false
	}
	s.setCurrent(&httpclient.StreamEvent{
		Type: typ,
		Data: normalizeWebSocketEvent(msg),
	})
	if isTerminalWebSocketEvent(typ) {
		s.markTerminal()
		// Only top-level `error` events are transport failures. Response-level
		// terminal events are yielded and then close the stream normally so the
		// non-streaming Do path can aggregate their response object.
		evict := terminalWebSocketEventEvicts(typ)
		if typ == "response.completed" {
			responseID := responseIDFromWebSocketEvent(msg)
			if responseID == "" {
				evict = true
			} else {
				// Retaining the input fingerprint and output enables
				// future incremental sends. If the output exceeds the memory
				// budget, keep the healthy WebSocket connection and let the
				// next turn send full context instead of evicting the session.
				if s.lease.native || (s.lease.owner != nil && len(msg) > s.lease.owner.maxRetainedTurn) {
					s.lease.nextInput = webSocketInput{}
					s.lease.rememberTurn(responseID, nil)
				} else {
					s.lease.rememberTurn(responseID, responseOutputFromWebSocketEvent(msg))
				}
			}
		}
		s.finish(evict)
	}

	return true
}

func (s *webSocketStream) Current() *httpclient.StreamEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (s *webSocketStream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *webSocketStream) Close() error {
	s.finish(true)
	return nil
}

// contextCancelled ends an active stream with its cancellation cause. Once the
// stream is closed, only parent cancellation counts; watchdog cleanup does not.
func (s *webSocketStream) contextCancelled() bool {
	s.mu.Lock()
	ctx := s.ctx
	if s.closed && s.parentCtx != nil {
		// Finishing cancels the watchdog context to release its resources.
		// Only a caller cancellation can change an already finished stream.
		ctx = s.parentCtx
	}
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		s.setContextErr(httpclient.StreamContextError(ctx))
		s.finish(true)
		return true
	default:
		return false
	}
}

// setContextErr records cancellation only before a terminal event or prior error.
func (s *webSocketStream) setContextErr(cause error) {
	s.mu.Lock()
	if s.err == nil && !s.terminal {
		s.err = cause
	}
	s.mu.Unlock()
}

func (s *webSocketStream) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err != nil || s.closed
}

func (s *webSocketStream) setCurrent(event *httpclient.StreamEvent) {
	s.mu.Lock()
	s.current = event
	s.mu.Unlock()
}

func (s *webSocketStream) markTerminal() {
	s.mu.Lock()
	s.terminal = true
	s.mu.Unlock()
}

// setErr prefers the context's cause before a terminal event; otherwise it
// accepts transport errors only while the stream remains open.
func (s *webSocketStream) setErr(err error) {
	s.mu.Lock()
	if ctxErr := httpclient.StreamContextError(s.ctx); ctxErr != nil && !s.terminal {
		s.err = ctxErr
	} else if !s.closed {
		s.err = err
	}
	s.mu.Unlock()
}

// finish captures cancellation before disarming the watchdog, detaches the read
// observer, and releases the lease exactly once, evicting it when requested.
func (s *webSocketStream) finish(evict bool) {
	s.doneOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		if ctxErr := httpclient.StreamContextError(s.ctx); ctxErr != nil && !s.terminal {
			s.err = ctxErr
		}
		lease := s.lease
		s.mu.Unlock()
		// coder may still be closing a canceled read even after it returned a
		// terminal event. Retire that socket before cleanup cancels healthy reads.
		evict = evict || s.ctx.Err() != nil
		if s.stopIdle != nil {
			setWebSocketActivity(lease.activityConn, nil)
			s.stopIdle()
		}
		lease.release(evict)
		close(s.done)
	})
}

func responseIDFromWebSocketEvent(raw []byte) string {
	var payload struct {
		Response struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"response"`
	}
	_ = json.Unmarshal(raw, &payload)
	if payload.Response.Status != "completed" {
		return ""
	}
	return payload.Response.ID
}

func responseOutputFromWebSocketEvent(raw []byte) json.RawMessage {
	var payload struct {
		Response struct {
			Output json.RawMessage `json:"output"`
		} `json:"response"`
	}
	_ = json.Unmarshal(raw, &payload)
	return payload.Response.Output
}

func streamEventType(raw []byte) string {
	var payload struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &payload); err == nil && payload.Type != "" {
		return payload.Type
	}

	// A top-level error frame may omit its type. Classify it through the same
	// check used to parse error frames so Next() terminates and evicts the
	// connection instead of waiting for a timeout.
	if isErrorFrameCandidate(raw) {
		return string(StreamEventTypeError)
	}

	return ""
}

func isTerminalWebSocketEvent(eventType string) bool {
	switch eventType {
	case "response.completed", "response.failed", "response.cancelled", "response.incomplete", "error":
		return true
	default:
		return false
	}
}

func terminalWebSocketEventEvicts(eventType string) bool {
	switch eventType {
	case "response.failed", "response.cancelled", "response.incomplete", "error":
		return true
	default:
		return false
	}
}

func normalizeWebSocketEvent(raw []byte) []byte {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return append([]byte(nil), raw...)
	}
	if payload["type"] != "error" {
		return append([]byte(nil), raw...)
	}
	errorValue, ok := payload["error"].(map[string]any)
	if !ok {
		return append([]byte(nil), raw...)
	}
	if jsonValueIsEmpty(payload["code"]) {
		if value, ok := errorValue["code"]; ok {
			payload["code"] = value
		} else if value, ok := errorValue["type"]; ok {
			payload["code"] = value
		}
	}
	for _, key := range []string{"message", "param"} {
		if jsonValueIsEmpty(payload[key]) {
			value, ok := errorValue[key]
			if !ok {
				continue
			}
			payload[key] = value
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return append([]byte(nil), raw...)
	}
	return body
}

func jsonValueIsEmpty(value any) bool {
	if value == nil {
		return true
	}
	text, ok := value.(string)
	return ok && text == ""
}

// Track socket reads rather than decoded events: control frames and partial
// message payloads are upstream activity too, including on pooled connections.
type webSocketActivityConn struct {
	net.Conn
	mu       sync.Mutex
	activity func()
}

// Read reports raw socket bytes to the current lease's activity observer,
// including partial messages and control frames.
func (c *webSocketActivityConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.mu.Lock()
		activity := c.activity
		c.mu.Unlock()
		if activity != nil {
			activity()
		}
	}
	return n, err
}

// setWebSocketActivity replaces the observer retained separately from coder's
// connection. A nil observer detaches the finished request's watchdog.
func setWebSocketActivity(conn *webSocketActivityConn, activity func()) {
	if conn == nil {
		return
	}
	conn.mu.Lock()
	conn.activity = activity
	conn.mu.Unlock()
}
