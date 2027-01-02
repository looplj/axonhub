package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

const (
	responseCreateWebSocketEventType    = "response.create"
	responseInterruptWebSocketEventType = "response.interrupt"
	responsesWebSocketMaxMessageSize    = 128 << 20 // 128 MiB
	responsesWebSocketIdleTimeout       = 5 * time.Minute
	responsesWebSocketPingInterval      = responsesWebSocketIdleTimeout / 2
	responsesWebSocketPingWriteTimeout  = 10 * time.Second
	responsesWebSocketWriteTimeout      = 10 * time.Second
	responsesWebSocketMaxActive         = 16
	responsesWebSocketMaxPending        = 64
	responsesWebSocketMaxNamedStreams   = 32
)

var errResponsesWebSocketInterrupted = errors.New("responses websocket response interrupted")

type responsesWebSocketProcessFunc func(context.Context, *httpclient.Request) (orchestrator.ChatCompletionResult, error)

type responsesWebSocketErrorFunc func(context.Context, error) *httpclient.Error

func responsesWebSocketMaxFrameBytes(ctx context.Context) int {
	limit := httpclient.MaxRequestBodySizeFromContext(ctx)
	if limit > int64(responsesWebSocketMaxMessageSize) {
		return int(limit)
	}

	return responsesWebSocketMaxMessageSize
}

// serveResponsesWebSocket implements the downstream Responses WebSocket mode.
func serveResponsesWebSocket(
	c *gin.Context,
	requestTimeout time.Duration,
	process responsesWebSocketProcessFunc,
	transformError responsesWebSocketErrorFunc,
) {
	hasToken := func(header, want string) bool {
		for _, value := range c.Request.Header.Values(header) {
			for token := range strings.SplitSeq(value, ",") {
				if strings.EqualFold(strings.TrimSpace(token), want) {
					return true
				}
			}
		}
		return false
	}
	if !hasToken("Connection", "upgrade") || !hasToken("Upgrade", "websocket") {
		JSONError(c, http.StatusBadRequest, errors.New("websocket upgrade required"))
		return
	}

	ctx, cancelSession := context.WithCancel(shared.WithResponsesWebSocket(c.Request.Context()))
	defer cancelSession()
	if _, ok := shared.GetSessionID(ctx); !ok {
		ctx = shared.WithSessionID(ctx, "responses-ws-"+uuid.NewString())
	}
	c.Request = c.Request.WithContext(ctx)

	idleTimer := time.AfterFunc(responsesWebSocketIdleTimeout, cancelSession)
	defer idleTimer.Stop()
	conn, err := websocket.Accept(c.Writer, c.Request, &websocket.AcceptOptions{
		OnPongReceived: func(context.Context, []byte) {
			idleTimer.Reset(responsesWebSocketIdleTimeout)
		},
	})
	if err != nil {
		log.Warn(ctx, "Failed to upgrade Responses WebSocket", log.Cause(err))
		return
	}
	defer func() { _ = conn.CloseNow() }()
	writer := &responsesWebSocketWriter{conn: conn}

	conn.SetReadLimit(int64(responsesWebSocketMaxFrameBytes(ctx)))

	pingDone := make(chan struct{})
	defer close(pingDone)
	go runResponsesWebSocketPings(ctx, conn, pingDone)

	dispatcher := newResponsesWebSocketDispatcher(ctx, cancelSession, conn, writer, c.Request, requestTimeout, process, transformError)
	defer dispatcher.wait()
	for {
		messageType, message, readErr := conn.Read(ctx)
		if readErr != nil {
			if websocket.CloseStatus(readErr) != websocket.StatusNormalClosure && websocket.CloseStatus(readErr) != websocket.StatusGoingAway &&
				!errors.Is(readErr, io.EOF) && ctx.Err() == nil {
				log.Warn(ctx, "Failed to read Responses WebSocket message", log.Cause(readErr))
			}
			return
		}
		idleTimer.Reset(responsesWebSocketIdleTimeout)

		if messageType != websocket.MessageText {
			if err := writeResponsesWebSocketError(writer, invalidResponsesWebSocketRequest("response.create must be sent as a text message", ""), ""); err != nil {
				return
			}
			continue
		}

		envelope, envelopeErr := parseResponsesWebSocketEnvelope(message)
		if envelopeErr != nil {
			if err := writeResponsesWebSocketError(writer, envelopeErr, ""); err != nil {
				return
			}
			continue
		}
		if envelope.EventType == responseInterruptWebSocketEventType {
			dispatcher.interrupt(envelope)
			continue
		}

		lane, laneErr := dispatcher.admit(envelope.StreamID, len(message))
		if laneErr != nil {
			if err := writeResponsesWebSocketError(writer, laneErr, envelope.StreamID); err != nil {
				return
			}
			continue
		}
		dispatcher.dispatch(lane, envelope.StreamID, append([]byte(nil), message...))
	}
}

type responsesWebSocketWriter struct {
	conn responsesWebSocketMessageWriter
	mu   sync.Mutex
}

type responsesWebSocketMessageWriter interface {
	Write(context.Context, websocket.MessageType, []byte) error
}

type responsesWebSocketLane struct {
	session    responsesWebSocketSession
	tail       <-chan struct{}
	owner      *shared.ResponsesLane
	mu         sync.Mutex
	activeTurn *responsesWebSocketActiveTurn
}

type responsesWebSocketDispatcher struct {
	ctx            context.Context
	cancel         context.CancelFunc
	conn           *websocket.Conn
	writer         *responsesWebSocketWriter
	rawRequest     *http.Request
	requestTimeout time.Duration
	process        responsesWebSocketProcessFunc
	transformError responsesWebSocketErrorFunc
	active         chan struct{}
	pending        chan struct{}
	lanes          map[string]*responsesWebSocketLane
	namedStreams   int
	wg             sync.WaitGroup
	closeOnce      sync.Once
	queueByteLimit int
	queueBudget    *shared.ResponsesBudget
	retainedBudget *shared.ResponsesBudget
}

func newResponsesWebSocketDispatcher(
	ctx context.Context,
	cancel context.CancelFunc,
	conn *websocket.Conn,
	writer *responsesWebSocketWriter,
	rawRequest *http.Request,
	requestTimeout time.Duration,
	process responsesWebSocketProcessFunc,
	transformError responsesWebSocketErrorFunc,
) *responsesWebSocketDispatcher {
	queueByteLimit := responsesWebSocketMaxFrameBytes(ctx)
	return &responsesWebSocketDispatcher{
		ctx:            ctx,
		cancel:         cancel,
		conn:           conn,
		writer:         writer,
		rawRequest:     rawRequest,
		requestTimeout: requestTimeout,
		process:        process,
		transformError: transformError,
		active:         make(chan struct{}, responsesWebSocketMaxActive),
		pending:        make(chan struct{}, responsesWebSocketMaxPending),
		lanes:          make(map[string]*responsesWebSocketLane),
		queueByteLimit: queueByteLimit,
		queueBudget:    shared.NewResponsesBudget(queueByteLimit),
		retainedBudget: shared.NewResponsesBudget(64 << 20),
	}
}

func (d *responsesWebSocketDispatcher) reserve(size int) bool {
	if !d.queueBudget.Replace(0, size) {
		return false
	}
	select {
	case d.pending <- struct{}{}:
		return true
	default:
		d.queueBudget.Replace(size, 0)
		return false
	}
}

func (d *responsesWebSocketDispatcher) admit(streamID string, size int) (*responsesWebSocketLane, *httpclient.Error) {
	lane := d.lanes[streamID]
	if lane == nil && streamID != "" && d.namedStreams >= responsesWebSocketMaxNamedStreams {
		return nil, responsesWebSocketRequestError(
			"This WebSocket connection has reached its maximum number of distinct stream IDs (32). Reuse an existing stream_id or open a new WebSocket connection.",
			"stream_id",
			"websocket_stream_limit_reached",
		)
	}

	if !d.reserve(size) {
		return nil, responsesWebSocketQueueLimitError(d.queueByteLimit)
	}
	if lane != nil {
		return lane, nil
	}
	ready := make(chan struct{})
	close(ready)
	lane = &responsesWebSocketLane{tail: ready}
	lane.owner = shared.NewResponsesLane("responses-lane-"+uuid.NewString(), d.retainedBudget)
	lane.session.budget = d.retainedBudget
	d.lanes[streamID] = lane
	if streamID != "" {
		d.namedStreams++
	}

	return lane, nil
}

func (d *responsesWebSocketDispatcher) dispatch(lane *responsesWebSocketLane, streamID string, message []byte) {
	previous := lane.tail
	done := make(chan struct{})
	lane.tail = done
	d.wg.Go(func() {
		defer func() { <-d.pending }()
		defer d.queueBudget.Replace(len(message), 0)
		defer close(done)
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Error(d.ctx, "Panic while processing Responses WebSocket request", log.Any("panic", recovered))
				d.closeOnce.Do(func() {
					d.cancel()
					_ = d.conn.CloseNow()
				})
			}
		}()

		select {
		case <-previous:
		case <-d.ctx.Done():
			return
		}
		select {
		case d.active <- struct{}{}:
			defer func() { <-d.active }()
		case <-d.ctx.Done():
			return
		}

		if err := d.processMessage(lane, streamID, message); err != nil {
			if !errors.Is(err, context.Canceled) && d.ctx.Err() == nil {
				log.Warn(d.ctx, "Failed to write Responses WebSocket result", log.Cause(err))
			}
			d.closeOnce.Do(func() {
				d.cancel()
				_ = d.conn.CloseNow()
			})
		}
	})
}

func (d *responsesWebSocketDispatcher) processMessage(lane *responsesWebSocketLane, streamID string, message []byte) error {
	request, warmup, requestErr := lane.session.prepareRequest(d.rawRequest, message)
	defer func() {
		if lane.session.mergedBytes > 0 {
			lane.session.budget.Replace(lane.session.mergedBytes, 0)
			lane.session.mergedBytes = 0
		}
	}()
	if requestErr != nil {
		return writeResponsesWebSocketError(d.writer, requestErr, streamID)
	}
	if warmup != nil {
		return writeResponsesWebSocketWarmup(d.writer, warmup, streamID)
	}

	requestCtx := shared.WithResponsesLane(d.ctx, lane.owner)
	if lane.session.mergedBytes > 0 {
		requestCtx = orchestrator.WithResponsesWarmupAccepted(requestCtx, lane.session.releaseWarmup)
	}
	if d.requestTimeout > 0 {
		var timeoutCancel context.CancelFunc
		requestCtx, timeoutCancel = context.WithTimeout(requestCtx, d.requestTimeout)
		defer timeoutCancel()
	}
	var cancel context.CancelCauseFunc
	requestCtx, cancel = context.WithCancelCause(requestCtx)
	defer cancel(nil)

	turn := &responsesWebSocketActiveTurn{
		streamID: streamID,
		cancel:   cancel,
		budget:   d.retainedBudget,
	}
	lane.setActiveTurn(turn)
	defer lane.clearActiveTurn(turn)
	defer turn.releaseRetained()

	if request.RawRequest != nil {
		request.RawRequest = request.RawRequest.WithContext(requestCtx)
	}

	result, processErr := d.process(requestCtx, request)
	if processErr != nil {
		if lane.session.mergedBytes == 0 || lane.session.warmupID == "" {
			lane.owner.RetireLeases()
		}
		if turn.isInterrupted() && d.ctx.Err() == nil {
			return writeResponsesWebSocketInterrupted(d.ctx, d.writer, turn, streamID)
		}
		httpErr := transformResponsesWebSocketError(requestCtx, processErr, d.transformError)
		return writeResponsesWebSocketError(d.writer, httpErr, streamID)
	}

	if lane.session.mergedBytes > 0 {
		lane.session.releaseWarmup()
	}
	return writeResponsesWebSocketResultWithTurn(d.ctx, requestCtx, d.writer, result, d.transformError, streamID, turn)
}

func (d *responsesWebSocketDispatcher) interrupt(envelope responsesWebSocketEnvelope) {
	if envelope.StreamID != "" {
		if lane := d.lanes[envelope.StreamID]; lane != nil {
			if turn := lane.currentTurn(); turn != nil {
				turn.tryInterrupt(envelope.ResponseID, envelope.Mode)
			}
		}
		return
	}

	if lane := d.lanes[""]; lane != nil {
		if turn := lane.currentTurn(); turn != nil {
			if turn.tryInterrupt(envelope.ResponseID, envelope.Mode) {
				return
			}
		}
	}

	if envelope.ResponseID == "" {
		return
	}
	for streamID, lane := range d.lanes {
		if streamID == "" || lane == nil {
			continue
		}
		if turn := lane.currentTurn(); turn != nil {
			if turn.tryInterrupt(envelope.ResponseID, envelope.Mode) {
				return
			}
		}
	}
}

func (l *responsesWebSocketLane) setActiveTurn(turn *responsesWebSocketActiveTurn) {
	l.mu.Lock()
	l.activeTurn = turn
	l.mu.Unlock()
}

func (l *responsesWebSocketLane) clearActiveTurn(turn *responsesWebSocketActiveTurn) {
	l.mu.Lock()
	if l.activeTurn == turn {
		l.activeTurn = nil
	}
	l.mu.Unlock()
}

func (l *responsesWebSocketLane) currentTurn() *responsesWebSocketActiveTurn {
	l.mu.Lock()
	turn := l.activeTurn
	l.mu.Unlock()
	return turn
}

type responsesWebSocketActiveTurn struct {
	mu                  sync.Mutex
	streamID            string
	cancel              context.CancelCauseFunc
	budget              *shared.ResponsesBudget
	retainedBytes       int
	completedItemsBytes int
	responseID          string
	responseRaw         json.RawMessage
	completedItems      []json.RawMessage
	outputTruncated     bool
	nextSequence        int64
	interrupted         bool
	interruptMode       string
}

func (t *responsesWebSocketActiveTurn) tryInterrupt(responseID, mode string) bool {
	t.mu.Lock()
	if responseID != "" && t.responseID != responseID {
		t.mu.Unlock()
		return false
	}
	if t.interrupted {
		t.mu.Unlock()
		return true
	}
	t.interrupted = true
	t.interruptMode = mode
	cancel := t.cancel
	t.mu.Unlock()

	if cancel != nil {
		cancel(errResponsesWebSocketInterrupted)
	}
	return true
}

func (t *responsesWebSocketActiveTurn) isInterrupted() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	interrupted := t.interrupted
	t.mu.Unlock()
	return interrupted
}

func (t *responsesWebSocketActiveTurn) reserveRetainedLocked(nextBytes int) bool {
	if t.budget == nil {
		t.retainedBytes = nextBytes
		return true
	}
	if !t.budget.Replace(t.retainedBytes, nextBytes) {
		return false
	}
	t.retainedBytes = nextBytes
	return true
}

func (t *responsesWebSocketActiveTurn) releaseRetained() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.budget != nil && t.retainedBytes > 0 {
		t.budget.Replace(t.retainedBytes, 0)
	}
	t.retainedBytes = 0
	t.responseRaw = nil
	t.completedItems = nil
	t.completedItemsBytes = 0
	t.outputTruncated = false
	t.mu.Unlock()
}

func (t *responsesWebSocketActiveTurn) observeResponse(data []byte) {
	if t == nil || len(data) == 0 {
		return
	}
	eventType := gjson.GetBytes(data, "type").String()
	respResult := gjson.GetBytes(data, "response")

	t.mu.Lock()
	defer t.mu.Unlock()
	if respResult.Exists() && respResult.IsObject() {
		if id := respResult.Get("id").String(); id != "" {
			t.responseID = id
		}
		if eventType == "response.created" || eventType == "response.in_progress" || len(t.responseRaw) == 0 {
			nextRaw := []byte(respResult.Raw)
			if t.reserveRetainedLocked(t.completedItemsBytes + len(nextRaw)) {
				t.responseRaw = append(json.RawMessage(nil), nextRaw...)
			}
		}
	}
}

func (t *responsesWebSocketActiveTurn) observeDeliveredEvent(data []byte) {
	if t == nil || len(data) == 0 {
		return
	}
	eventType := gjson.GetBytes(data, "type").String()
	seq := gjson.GetBytes(data, "sequence_number")
	item := gjson.GetBytes(data, "item")

	t.mu.Lock()
	defer t.mu.Unlock()
	if seq.Exists() && seq.Int()+1 > t.nextSequence {
		t.nextSequence = seq.Int() + 1
	}
	if eventType == "response.output_item.done" && item.Exists() && item.IsObject() {
		if t.outputTruncated {
			return
		}
		rawItem := []byte(item.Raw)
		nextItemsBytes := t.completedItemsBytes + len(rawItem)
		if t.reserveRetainedLocked(len(t.responseRaw) + nextItemsBytes) {
			t.completedItems = append(t.completedItems, append(json.RawMessage(nil), rawItem...))
			t.completedItemsBytes = nextItemsBytes
			return
		}
		// Do not retain a partial prefix of completed items when the shared budget
		// is exhausted; release item copies and mark output as truncated so an
		// interrupt reports the omission explicitly instead of dropping items silently.
		t.outputTruncated = true
		t.completedItems = nil
		t.completedItemsBytes = 0
		if t.budget != nil && t.retainedBytes > len(t.responseRaw) {
			t.budget.Replace(t.retainedBytes, len(t.responseRaw))
			t.retainedBytes = len(t.responseRaw)
		}
	}
}

func (t *responsesWebSocketActiveTurn) snapshotForIncomplete() (string, int64, json.RawMessage, []json.RawMessage, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	items := make([]json.RawMessage, len(t.completedItems))
	copy(items, t.completedItems)
	raw := append(json.RawMessage(nil), t.responseRaw...)
	return t.responseID, t.nextSequence, raw, items, t.outputTruncated
}

func (d *responsesWebSocketDispatcher) wait() {
	d.cancel()
	d.wg.Wait()
	for _, lane := range d.lanes {
		lane.owner.Close()
		lane.session.releaseWarmup()
	}
}

func runResponsesWebSocketPings(ctx context.Context, conn *websocket.Conn, done <-chan struct{}) {
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Error(ctx, "Panic while sending Responses WebSocket pings", log.Any("panic", recovered))
		}
	}()

	ticker := time.NewTicker(responsesWebSocketPingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, responsesWebSocketPingWriteTimeout)
			err := conn.Ping(pingCtx)
			cancel()
			// A missing pong is governed by the refreshed session idle timer.
			// Ping also waits for the pong, unlike a control-frame-only write.
			if err != nil && !errors.Is(err, context.DeadlineExceeded) {
				return
			}
		case <-done:
			return
		case <-ctx.Done():
			return
		}
	}
}

type responsesWebSocketEnvelope struct {
	EventType  string
	StreamID   string
	ResponseID string
	Mode       string
}

func parseResponsesWebSocketEnvelope(message []byte) (responsesWebSocketEnvelope, *httpclient.Error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(message, &payload); err != nil || payload == nil {
		return responsesWebSocketEnvelope{}, invalidResponsesWebSocketRequest("invalid response.create JSON payload", "")
	}

	var eventType string
	if rawType, ok := payload["type"]; !ok || json.Unmarshal(rawType, &eventType) != nil {
		return responsesWebSocketEnvelope{}, invalidResponsesWebSocketRequest("expected a response.create event", "type")
	}

	switch eventType {
	case responseCreateWebSocketEventType, responseInterruptWebSocketEventType:
	default:
		return responsesWebSocketEnvelope{}, invalidResponsesWebSocketRequest("expected a response.create event", "type")
	}

	var streamID string
	if rawStreamID, ok := payload["stream_id"]; ok {
		if json.Unmarshal(rawStreamID, &streamID) != nil || !validResponsesWebSocketStreamID(streamID) {
			return responsesWebSocketEnvelope{}, responsesWebSocketRequestError(
				"The 'stream_id' field must be a non-empty string with at most 256 characters and may only contain letters, numbers, underscores, hyphens, and periods.",
				"stream_id",
				"invalid_stream_id",
			)
		}
	}

	envelope := responsesWebSocketEnvelope{
		EventType: eventType,
		StreamID:  streamID,
	}

	if eventType == responseInterruptWebSocketEventType {
		if rawResponseID, ok := payload["response_id"]; ok {
			if json.Unmarshal(rawResponseID, &envelope.ResponseID) != nil {
				return responsesWebSocketEnvelope{}, invalidResponsesWebSocketRequest("response_id must be a string", "response_id")
			}
		}
		if rawMode, ok := payload["mode"]; ok {
			if json.Unmarshal(rawMode, &envelope.Mode) != nil {
				return responsesWebSocketEnvelope{}, invalidResponsesWebSocketRequest("mode must be a string", "mode")
			}
		}
	}

	return envelope, nil
}

func responsesWebSocketEnvelopeStreamID(message []byte) (string, *httpclient.Error) {
	envelope, err := parseResponsesWebSocketEnvelope(message)
	if err != nil {
		return "", err
	}
	return envelope.StreamID, nil
}

func validResponsesWebSocketStreamID(streamID string) bool {
	if streamID == "" || len(streamID) > 256 {
		return false
	}
	for _, char := range streamID {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-' || char == '.' {
			continue
		}
		return false
	}

	return true
}

type responsesWebSocketSession struct {
	warmupID      string
	warmupPayload map[string]json.RawMessage
	budget        *shared.ResponsesBudget
	warmupBytes   int
	mergedBytes   int
}

type responsesWebSocketWarmup struct {
	ID                 string
	Model              string
	PreviousResponseID string
}

func (s *responsesWebSocketSession) prepareRequest(
	rawRequest *http.Request,
	message []byte,
) (*httpclient.Request, *responsesWebSocketWarmup, *httpclient.Error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(message, &payload); err != nil || payload == nil {
		return nil, nil, invalidResponsesWebSocketRequest("invalid response.create JSON payload", "")
	}

	var eventType string
	if rawType, ok := payload["type"]; !ok || json.Unmarshal(rawType, &eventType) != nil || eventType != responseCreateWebSocketEventType {
		return nil, nil, invalidResponsesWebSocketRequest("expected a response.create event", "type")
	}

	generate := true
	if rawGenerate, ok := payload["generate"]; ok {
		if err := json.Unmarshal(rawGenerate, &generate); err != nil {
			return nil, nil, invalidResponsesWebSocketRequest("generate must be a boolean", "generate")
		}
	}
	delete(payload, "type")
	delete(payload, "generate")
	delete(payload, "background")
	delete(payload, "stream_id")

	previousResponseID := responseWebSocketStringField(payload, "previous_response_id")
	if s.warmupID != "" && previousResponseID == s.warmupID {
		mergedBytes := responsesWarmupBytes(payload) + s.warmupBytes
		if mergedBytes > 64<<20 || (s.budget != nil && !s.budget.Replace(0, mergedBytes)) {
			return nil, nil, responsesWebSocketRetentionLimitError()
		}
		var err error
		payload, err = mergeResponsesWebSocketWarmup(s.warmupPayload, payload)
		if err != nil {
			if s.budget != nil {
				s.budget.Replace(mergedBytes, 0)
			}
			return nil, nil, invalidResponsesWebSocketRequest(err.Error(), "input")
		}
		s.mergedBytes = mergedBytes
	}

	if !generate {
		model := responseWebSocketStringField(payload, "model")
		if model == "" {
			return nil, nil, invalidResponsesWebSocketRequest("model is required", "model")
		}

		id := "resp_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		if s.budget == nil {
			s.budget = shared.NewResponsesBudget(64 << 20)
		}
		size := responsesWarmupBytes(payload)
		if !s.budget.Replace(s.warmupBytes+s.mergedBytes, size) {
			return nil, nil, responsesWebSocketRetentionLimitError()
		}
		s.mergedBytes = 0
		s.warmupBytes = size
		s.warmupID = id
		s.warmupPayload = cloneResponsesWebSocketPayload(payload)

		return nil, &responsesWebSocketWarmup{
			ID:                 id,
			Model:              model,
			PreviousResponseID: responseWebSocketStringField(payload, "previous_response_id"),
		}, nil
	}

	payload["stream"] = json.RawMessage("true")

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, invalidResponsesWebSocketRequest("failed to encode response.create payload", "")
	}

	request := rawRequest.Clone(rawRequest.Context())
	request.Method = http.MethodPost
	request.Body = io.NopCloser(bytes.NewReader(body))
	request.ContentLength = int64(len(body))
	request.Header = responseWebSocketRequestHeaders(rawRequest.Header)

	genericRequest, err := httpclient.ReadHTTPRequest(request)
	if err != nil {
		if errors.Is(err, httpclient.ErrRequestBodyTooLarge) {
			log.Warn(rawRequest.Context(), "Rejected oversized Responses WebSocket request payload",
				log.String("path", rawRequest.URL.Path),
				log.Int("payload_bytes", len(body)),
				log.Cause(err),
			)
			return nil, nil, responsesWebSocketPayloadTooLargeError(err.Error())
		}
		return nil, nil, invalidResponsesWebSocketRequest(fmt.Sprintf("failed to read response.create payload: %v", err), "")
	}

	genericRequest.JSONBody = append([]byte(nil), message...)

	return genericRequest, nil, nil
}

func mergeResponsesWebSocketWarmup(
	base map[string]json.RawMessage,
	continuation map[string]json.RawMessage,
) (map[string]json.RawMessage, error) {
	merged := cloneResponsesWebSocketPayload(base)
	for key, value := range continuation {
		if key == "input" || key == "previous_response_id" {
			continue
		}
		merged[key] = append(json.RawMessage(nil), value...)
	}

	baseInput, baseHasInput := base["input"]
	continuationInput, continuationHasInput := continuation["input"]
	switch {
	case baseHasInput && continuationHasInput:
		items, err := appendResponsesWebSocketInput(baseInput, continuationInput)
		if err != nil {
			return nil, err
		}
		merged["input"] = items
	case continuationHasInput:
		merged["input"] = append(json.RawMessage(nil), continuationInput...)
	}

	if previous, ok := base["previous_response_id"]; ok {
		merged["previous_response_id"] = append(json.RawMessage(nil), previous...)
	} else {
		delete(merged, "previous_response_id")
	}

	return merged, nil
}

func appendResponsesWebSocketInput(first, second json.RawMessage) (json.RawMessage, error) {
	firstItems, err := responsesWebSocketInputItems(first)
	if err != nil {
		return nil, err
	}
	secondItems, err := responsesWebSocketInputItems(second)
	if err != nil {
		return nil, err
	}

	items := append(firstItems, secondItems...)
	return json.Marshal(items)
}

func responsesWebSocketInputItems(input json.RawMessage) ([]json.RawMessage, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(input, &items); err == nil {
		return items, nil
	}

	var text string
	if err := json.Unmarshal(input, &text); err != nil {
		return nil, fmt.Errorf("input must be a string or an array")
	}

	item, err := json.Marshal(gin.H{
		"type":    "message",
		"role":    "user",
		"content": text,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to encode warmup input: %w", err)
	}

	return []json.RawMessage{item}, nil
}

func cloneResponsesWebSocketPayload(payload map[string]json.RawMessage) map[string]json.RawMessage {
	cloned := make(map[string]json.RawMessage, len(payload))
	for key, value := range payload {
		cloned[key] = append(json.RawMessage(nil), value...)
	}
	return cloned
}

func responseWebSocketStringField(payload map[string]json.RawMessage, key string) string {
	var value string
	_ = json.Unmarshal(payload[key], &value)
	return value
}

func writeResponsesWebSocketWarmup(writer *responsesWebSocketWriter, warmup *responsesWebSocketWarmup, streamID string) error {
	if warmup == nil {
		return nil
	}

	createdAt := time.Now().Unix()
	response := gin.H{
		"id":         warmup.ID,
		"object":     "response",
		"created_at": createdAt,
		"model":      warmup.Model,
		"status":     "in_progress",
		"output":     []any{},
	}
	if warmup.PreviousResponseID != "" {
		response["previous_response_id"] = warmup.PreviousResponseID
	}

	if err := writeResponsesWebSocketJSON(writer, responsesWebSocketEvent(streamID, gin.H{
		"type":            "response.created",
		"sequence_number": 0,
		"response":        response,
	})); err != nil {
		return err
	}
	if err := writeResponsesWebSocketJSON(writer, responsesWebSocketEvent(streamID, gin.H{
		"type":            "response.in_progress",
		"sequence_number": 1,
		"response":        response,
	})); err != nil {
		return err
	}

	response["status"] = "completed"
	return writeResponsesWebSocketJSON(writer, responsesWebSocketEvent(streamID, gin.H{
		"type":            "response.completed",
		"sequence_number": 2,
		"response":        response,
	}))
}

func responseWebSocketRequestHeaders(headers http.Header) http.Header {
	result := headers.Clone()
	for key := range result {
		canonical := http.CanonicalHeaderKey(key)
		if canonical == "Connection" || canonical == "Upgrade" || strings.HasPrefix(canonical, "Sec-Websocket-") {
			result.Del(key)
		}
	}
	result.Del("Content-Encoding")
	result.Del("Content-Length")
	result.Set("Content-Type", "application/json")

	return result
}

func writeResponsesWebSocketResult(
	ctx context.Context,
	writer *responsesWebSocketWriter,
	result orchestrator.ChatCompletionResult,
	transformError responsesWebSocketErrorFunc,
	streamID string,
) error {
	return writeResponsesWebSocketResultWithTurn(ctx, ctx, writer, result, transformError, streamID, nil)
}

func writeResponsesWebSocketResultWithTurn(
	sessionCtx context.Context,
	ctx context.Context,
	writer *responsesWebSocketWriter,
	result orchestrator.ChatCompletionResult,
	transformError responsesWebSocketErrorFunc,
	streamID string,
	turn *responsesWebSocketActiveTurn,
) error {
	if result.ChatCompletionStream != nil {
		stream := result.ChatCompletionStream
		defer stream.Close()

		terminalSeen := false
		terminalTracker := orchestrator.NewStreamTerminalTracker(streamExpectedChoices(stream))
		for stream.Next() {
			if err := ctx.Err(); err != nil {
				if terminalSeen {
					return nil
				}
				if turn.isInterrupted() {
					return writeResponsesWebSocketInterrupted(sessionCtx, writer, turn, streamID)
				}
				if errors.Is(err, context.Canceled) {
					return nil
				}
				return writeResponsesWebSocketError(writer, transformResponsesWebSocketError(ctx, err, transformError), streamID)
			}
			event := stream.Current()
			if event == nil || len(event.Data) == 0 {
				continue
			}
			turn.observeResponse(event.Data)
			data, err := withResponsesWebSocketStreamID(event.Data, streamID)
			if err != nil {
				return err
			}
			eventType := gjson.GetBytes(event.Data, "type").String()
			status := gjson.GetBytes(event.Data, "response.status").String()
			if err := writeStreamDelivery(ctx, stream, func() (bool, error) {
				if err := writeResponsesWebSocketMessage(writer, websocket.MessageText, data); err != nil {
					return false, err
				}
				turn.observeDeliveredEvent(event.Data)
				terminal := !terminalSeen && terminalTracker.Observe(event)
				if terminal {
					terminalSeen = true
				}
				return terminal && (event.Type == "response.completed" || eventType == "response.completed") &&
					(event.Type == "response.completed" || event.Type == "") &&
					(eventType == "response.completed" || eventType == "") &&
					(status == "completed" || status == ""), nil
			}); err != nil {
				if turn.isInterrupted() && errors.Is(err, context.Canceled) {
					if terminalSeen {
						return nil
					}
					return writeResponsesWebSocketInterrupted(sessionCtx, writer, turn, streamID)
				}
				return err
			}
		}

		if err := stream.Err(); err != nil && !terminalSeen {
			if turn.isInterrupted() {
				return writeResponsesWebSocketInterrupted(sessionCtx, writer, turn, streamID)
			}
			return writeResponsesWebSocketError(writer, transformResponsesWebSocketError(ctx, err, transformError), streamID)
		}

		if !terminalSeen {
			if turn.isInterrupted() {
				return writeResponsesWebSocketInterrupted(sessionCtx, writer, turn, streamID)
			}
			if !errors.Is(ctx.Err(), context.Canceled) {
				err := ctx.Err()
				if err == nil {
					err = orchestrator.ErrStreamIncomplete
				}
				return writeResponsesWebSocketError(writer, transformResponsesWebSocketError(ctx, err, transformError), streamID)
			}
		}
		return nil
	}

	if result.ChatCompletion != nil {
		if turn.isInterrupted() {
			return writeResponsesWebSocketInterrupted(sessionCtx, writer, turn, streamID)
		}
		var response json.RawMessage
		if !json.Valid(result.ChatCompletion.Body) {
			return writeResponsesWebSocketError(writer, invalidResponsesWebSocketRequest("invalid Responses result", ""), streamID)
		}
		response = result.ChatCompletion.Body

		return writeResponsesWebSocketJSON(writer, responsesWebSocketEvent(streamID, gin.H{
			"type":            "response.completed",
			"sequence_number": 0,
			"response":        response,
		}))
	}

	if turn.isInterrupted() {
		return writeResponsesWebSocketInterrupted(sessionCtx, writer, turn, streamID)
	}
	return writeResponsesWebSocketError(writer, invalidResponsesWebSocketRequest("Responses request returned no result", ""), streamID)
}

func writeResponsesWebSocketInterrupted(
	sessionCtx context.Context,
	writer *responsesWebSocketWriter,
	turn *responsesWebSocketActiveTurn,
	streamID string,
) error {
	if sessionCtx != nil && sessionCtx.Err() != nil {
		return nil
	}
	responseID, nextSeq, responseRaw, completedItems, outputTruncated := turn.snapshotForIncomplete()
	if outputTruncated {
		return writeResponsesWebSocketError(writer, responsesWebSocketRetainedBudgetError(), streamID)
	}
	if responseID == "" {
		responseID = "resp_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}

	responseObj := make(map[string]any)
	if len(responseRaw) > 0 {
		_ = json.Unmarshal(responseRaw, &responseObj)
	}
	responseObj["id"] = responseID
	responseObj["object"] = "response"
	responseObj["status"] = "incomplete"
	responseObj["incomplete_details"] = map[string]any{"reason": "interrupted"}
	if len(completedItems) == 0 {
		responseObj["output"] = []any{}
	} else {
		responseObj["output"] = completedItems
	}

	return writeResponsesWebSocketJSON(writer, responsesWebSocketEvent(streamID, gin.H{
		"type":            "response.incomplete",
		"sequence_number": nextSeq,
		"response":        responseObj,
	}))
}

func responsesWebSocketRetainedBudgetError() *httpclient.Error {
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": "The interrupted response exceeded the WebSocket retained-output budget, so a complete response.incomplete payload cannot be constructed.",
			"type":    "server_error",
			"code":    "responses_incomplete_output_budget_exceeded",
		},
	})

	return &httpclient.Error{
		StatusCode: http.StatusInternalServerError,
		Status:     http.StatusText(http.StatusInternalServerError),
		Body:       body,
		Headers:    nil,
	}
}

func transformResponsesWebSocketError(ctx context.Context, err error, transformError responsesWebSocketErrorFunc) *httpclient.Error {
	if errors.Is(err, shared.ErrResponsesContinuationUnavailable) {
		if recovery, ok := errors.AsType[*httpclient.Error](err); ok {
			return recovery
		}
	}
	if transformError != nil {
		if transformed := transformError(ctx, err); transformed != nil {
			return transformed
		}
	}

	return &httpclient.Error{
		Method:     "",
		URL:        "",
		StatusCode: http.StatusInternalServerError,
		Status:     http.StatusText(http.StatusInternalServerError),
		Body:       []byte(`{"error":{"message":"internal server error","type":"server_error"}}`),
		Headers:    nil,
	}
}

func invalidResponsesWebSocketRequest(message, param string) *httpclient.Error {
	return responsesWebSocketRequestError(message, param, "invalid_request_error")
}

func responsesWebSocketPayloadTooLargeError(message string) *httpclient.Error {
	body, _ := json.Marshal(gin.H{
		"error": gin.H{
			"message": message,
			"type":    errTypeRequestTooLarge,
			"code":    errCodeRequestTooLarge,
		},
	})
	return &httpclient.Error{
		Method:     "",
		URL:        "",
		StatusCode: http.StatusRequestEntityTooLarge,
		Status:     http.StatusText(http.StatusRequestEntityTooLarge),
		Body:       body,
		Headers:    nil,
	}
}

func responsesWebSocketRequestError(message, param, code string) *httpclient.Error {
	detail := gin.H{
		"message": message,
		"type":    "invalid_request_error",
		"code":    code,
	}
	if param != "" {
		detail["param"] = param
	}

	body, _ := json.Marshal(gin.H{"error": detail})
	return &httpclient.Error{
		Method:     "",
		URL:        "",
		StatusCode: http.StatusBadRequest,
		Status:     http.StatusText(http.StatusBadRequest),
		Body:       body,
		Headers:    nil,
	}
}

func responsesWebSocketQueueLimitError(byteLimit int) *httpclient.Error {
	httpErr := responsesWebSocketRequestError(
		fmt.Sprintf(
			"This WebSocket connection has reached its pending response limit (%d) or queued raw-frame byte limit (%s). Wait for an active response to finish before sending more response.create events.",
			responsesWebSocketMaxPending,
			httpclient.FormatByteSize(int64(byteLimit)),
		),
		"",
		"websocket_queue_limit_reached",
	)
	httpErr.StatusCode = http.StatusTooManyRequests
	httpErr.Status = http.StatusText(http.StatusTooManyRequests)

	return httpErr
}

func writeResponsesWebSocketError(writer *responsesWebSocketWriter, httpErr *httpclient.Error, streamID string) error {
	status := http.StatusInternalServerError
	if httpErr != nil && httpErr.StatusCode != 0 {
		status = httpErr.StatusCode
	}

	detail := map[string]any{
		"message": http.StatusText(status),
		"type":    "server_error",
	}
	if httpErr != nil && len(httpErr.Body) > 0 {
		var envelope struct {
			Error map[string]any `json:"error"`
		}
		if err := json.Unmarshal(httpErr.Body, &envelope); err == nil && len(envelope.Error) > 0 {
			detail = envelope.Error
		}
	}

	return writeResponsesWebSocketJSON(writer, responsesWebSocketEvent(streamID, gin.H{
		"type":   "error",
		"status": status,
		"error":  detail,
	}))
}

func responsesWebSocketEvent(streamID string, event gin.H) gin.H {
	if streamID != "" {
		event["stream_id"] = streamID
	}

	return event
}

func withResponsesWebSocketStreamID(data []byte, streamID string) ([]byte, error) {
	if streamID == "" {
		return data, nil
	}

	var event map[string]json.RawMessage
	if err := json.Unmarshal(data, &event); err != nil {
		return nil, fmt.Errorf("failed to decode Responses WebSocket event: %w", err)
	}
	encodedStreamID, err := json.Marshal(streamID)
	if err != nil {
		return nil, err
	}
	event["stream_id"] = encodedStreamID

	return json.Marshal(event)
}

func writeResponsesWebSocketMessage(writer *responsesWebSocketWriter, messageType websocket.MessageType, data []byte) error {
	writer.mu.Lock()
	defer writer.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), responsesWebSocketWriteTimeout)
	defer cancel()
	return writer.conn.Write(ctx, messageType, data)
}

func writeResponsesWebSocketJSON(writer *responsesWebSocketWriter, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}

	return writeResponsesWebSocketMessage(writer, websocket.MessageText, data)
}
