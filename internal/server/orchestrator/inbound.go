package orchestrator

import (
	"context"
	"errors"
	"sync"

	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/dumper"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

// ErrStreamIncomplete reports an upstream stream that ended without a terminal
// event and without an aggregated complete response. The same value is persisted
// on the request and delivered to the client, so both sides agree on the reason.
var ErrStreamIncomplete = errors.New("stream ended without terminal event or completed response")

type streamTerminalState string

const (
	streamTerminalNone       streamTerminalState = ""
	streamTerminalCompleted  streamTerminalState = "completed"
	streamTerminalFailed     streamTerminalState = "failed"
	streamTerminalIncomplete streamTerminalState = "incomplete"
	streamTerminalCanceled   streamTerminalState = "canceled"
)

// InboundPersistentStream wraps a stream and tracks all responses for final saving to database.
// It implements the streams.Stream interface and handles persistence in the Close method.
//
//nolint:containedctx // Checked.
type InboundPersistentStream struct {
	current *httpclient.StreamEvent

	ctx             context.Context
	stream          streams.Stream[*httpclient.StreamEvent]
	request         *ent.Request
	requestExec     *ent.RequestExecution
	requestService  *biz.RequestService
	transformer     transformer.Inbound
	perf            *biz.PerformanceRecord
	responseChunks  []*httpclient.StreamEvent
	terminalState   streamTerminalState
	outcome         streamOutcome
	closed          bool
	closeMu         sync.Mutex
	stateMu         sync.Mutex
	closeDone       chan struct{}
	state           *PersistenceState
	terminalTracker *StreamTerminalTracker
	lifecycle       *streamLifecycle
}

var _ streams.Stream[*httpclient.StreamEvent] = (*InboundPersistentStream)(nil)

func NewInboundPersistentStream(
	ctx context.Context,
	stream streams.Stream[*httpclient.StreamEvent],
	request *ent.Request,
	requestExec *ent.RequestExecution,
	requestService *biz.RequestService,
	transformer transformer.Inbound,
	perf *biz.PerformanceRecord,
	state *PersistenceState,
) *InboundPersistentStream {
	s := &InboundPersistentStream{
		ctx:             ctx,
		stream:          stream,
		request:         request,
		requestExec:     requestExec,
		requestService:  requestService,
		transformer:     transformer,
		perf:            perf,
		responseChunks:  make([]*httpclient.StreamEvent, 0),
		closed:          false,
		closeDone:       make(chan struct{}),
		state:           state,
		terminalTracker: NewStreamTerminalTrackerForRequest(request, state),
		lifecycle:       streamLifecycleFromContext(ctx),
	}

	return s
}

func (ts *InboundPersistentStream) Next() bool {
	ts.current = nil
	if !ts.stream.Next() {
		return false
	}
	ts.recordCurrent()
	return true
}

func (ts *InboundPersistentStream) ExpectedStreamChoices() int {
	return ts.terminalTracker.expectedChoices
}

// Current is a cached read; repeated reads must not duplicate persisted chunks.
func (ts *InboundPersistentStream) Current() *httpclient.StreamEvent {
	return ts.current
}

func (ts *InboundPersistentStream) recordCurrent() {
	event := ts.stream.Current()
	ts.current = event
	if event != nil {
		// For raw binary audio chunks (TTS stream_format=audio), persist only a size
		// summary to avoid buffering the full audio payload in memory.
		ts.responseChunks = append(ts.responseChunks, httpclient.SummarizeBinaryChunk(event))
		if ts.terminalState == streamTerminalNone {
			if event.CleanEOFCompletionEvidence {
				ts.state.CleanEOFCompletionEvidence = true
			}
			if ts.terminalTracker.Observe(event) {
				ts.stateMu.Lock()
				ts.terminalState = classifyAcceptedTerminalEvent(event)
				ts.terminalState = ts.finalTerminalState()
				ts.outcome.observeTerminalEvent(ts.terminalState, event)
				ts.state.StreamCompleted = ts.outcome.deliveryState() == streamTerminalCompleted
				ts.stateMu.Unlock()
			}
		}
	}
}

// IsTerminalStreamEvent classifies one event with the default single-choice
// contract. Stream consumers use StreamTerminalTracker for multi-choice streams.
func IsTerminalStreamEvent(event *httpclient.StreamEvent) bool {
	return NewStreamTerminalTracker(1).Observe(event)
}

func isResponsesTerminalEvent(eventType string) bool {
	switch eventType {
	case "response.completed", "response.failed", "response.incomplete", "response.cancelled", "error":
		return true
	default:
		return false
	}
}

func classifyStreamTerminalEvent(event *httpclient.StreamEvent) streamTerminalState {
	if !IsTerminalStreamEvent(event) {
		return streamTerminalNone
	}
	return classifyAcceptedTerminalEvent(event)
}

func classifyAcceptedTerminalEvent(event *httpclient.StreamEvent) streamTerminalState {
	const responseStatusCanceledBritish = "cancelled" //nolint:misspell // OpenAI protocol spelling.

	eventType := event.Type
	jsonEventType := gjson.GetBytes(event.Data, "type").String()
	responseStatus := gjson.GetBytes(event.Data, "response.status").String()
	if eventType == "interaction.completed" || gjson.GetBytes(event.Data, "event_type").String() == "interaction.completed" {
		responseStatus = gjson.GetBytes(event.Data, "interaction.status").String()
	}

	// Standalone errors can arrive before response.created and have no response status.
	if eventType == "error" || jsonEventType == "error" {
		return streamTerminalFailed
	}

	if eventType == "response.cancelled" || jsonEventType == "response.cancelled" ||
		responseStatus == responseStatusCanceledBritish || responseStatus == "canceled" {
		return streamTerminalCanceled
	}
	if eventType == "response.failed" || jsonEventType == "response.failed" || responseStatus == "failed" {
		return streamTerminalFailed
	}
	if eventType == "response.incomplete" || jsonEventType == "response.incomplete" || responseStatus == "incomplete" {
		return streamTerminalIncomplete
	}

	return streamTerminalCompleted
}

// streamTerminalErrorMessage is called for a non-successful terminal event.
func streamTerminalErrorMessage(event *httpclient.StreamEvent, state streamTerminalState) string {
	for _, path := range []string{
		"response.error.message",
		"error.message",
		"response.incomplete_details.reason",
	} {
		if message := gjson.GetBytes(event.Data, path).String(); message != "" {
			return message
		}
	}

	// Compatible providers may use response.completed for abnormal outcomes.
	// Report the classified outcome rather than a misleading event type.
	return string(state)
}

func hasNonEmptyJSONStringField(data []byte, arrayPath, field string) bool {
	arr := gjson.GetBytes(data, arrayPath)
	if !arr.IsArray() {
		return false
	}

	completed := false
	arr.ForEach(func(_, item gjson.Result) bool {
		value := item.Get(field)
		completed = value.Type == gjson.String && value.String() != ""

		return !completed
	})

	return completed
}

func (ts *InboundPersistentStream) Err() error {
	return ts.stream.Err()
}

func (ts *InboundPersistentStream) Deliver(ctx context.Context, write func() (bool, error)) error {
	if ts.lifecycle != nil {
		terminal, err := deliverAndTrack(write, func(write func() (bool, error)) error {
			return ts.lifecycle.Deliver(ctx, write)
		})
		if err == nil && terminal {
			ts.AcknowledgeDelivery()
		}
		return err
	}
	if boundary, ok := ts.stream.(streams.DeliveryBoundary); ok {
		terminal, err := deliverAndTrack(write, func(write func() (bool, error)) error {
			return boundary.Deliver(ctx, write)
		})
		if err == nil && terminal {
			ts.AcknowledgeDelivery()
		}
		return err
	}
	terminal, err := write()
	if err == nil && terminal {
		ts.AcknowledgeDelivery()
	}
	return err
}

func deliverAndTrack(write func() (bool, error), deliver func(func() (bool, error)) error) (bool, error) {
	terminal := false
	err := deliver(func() (bool, error) {
		var writeErr error
		terminal, writeErr = write()
		return terminal, writeErr
	})
	return terminal, err
}

func (ts *InboundPersistentStream) AcknowledgeDelivery() {
	ts.stateMu.Lock()
	defer ts.stateMu.Unlock()
	if ts.lifecycle != nil {
		ts.lifecycle.AcknowledgeDelivery()
		if !ts.lifecycle.DeliveryAcknowledged() {
			return
		}
	}
	ts.outcome.observeDeliveryAcknowledgement()
	ts.state.DeliveryAcknowledged = true
}

func (ts *InboundPersistentStream) DeliveryAcknowledged() bool {
	if ts.lifecycle != nil {
		return ts.lifecycle.DeliveryAcknowledged()
	}

	return ts.state != nil && ts.state.DeliveryAcknowledged
}

func (ts *InboundPersistentStream) WaitForFinalization() {
	if ts.lifecycle != nil {
		ts.lifecycle.WaitForFinalization()
	}
}

func (ts *InboundPersistentStream) finalTerminalState() streamTerminalState {
	// Generic finish_reason/message_stop events can lose the provider's failure
	// or cancellation. Preserve that outcome even if the client disconnects
	// before the converted terminal event is consumed. A successful provider
	// outcome must not hide a downstream transformation failure.
	switch ts.state.OutboundStreamTerminal {
	case streamTerminalFailed, streamTerminalIncomplete, streamTerminalCanceled:
		return ts.state.OutboundStreamTerminal
	default:
		return ts.terminalState
	}
}

func (ts *InboundPersistentStream) Close() error {
	ts.closeMu.Lock()
	if ts.closed {
		done := ts.closeDone
		ts.closeMu.Unlock()
		<-done
		return nil
	}
	ts.closed = true
	ts.closeMu.Unlock()
	defer close(ts.closeDone)
	if ts.lifecycle != nil {
		// Return channel admission only after downstream delivery, stream cleanup,
		// and final request persistence have completed.
		defer ts.lifecycle.ReleaseAdmission()
	}

	// The lifecycle finalizes the upstream attempt before the chain is closed:
	// closing the chain may cancel the attempt's transport before its tail is read.
	if ts.lifecycle != nil {
		ts.lifecycle.Close()
		_ = ts.stream.Close()
	}

	ts.stateMu.Lock()
	defer ts.stateMu.Unlock()

	if ts.lifecycle != nil && ts.lifecycle.DeliveryAcknowledged() {
		ts.outcome.observeDeliveryAcknowledgement()
		ts.state.DeliveryAcknowledged = true
	}
	ctx := ts.ctx
	// Close is idempotent; publish only after the final outcome and persistence
	// have been resolved, including failures arriving after Process returned.
	defer func() {
		if ts.terminalState == streamTerminalNone || ts.terminalState == streamTerminalCompleted {
			return
		}
		publishRequestFailed(context.WithoutCancel(ctx), ts.state, ts.outcome.deliveryDecision().cause)
	}()

	log.Debug(ctx, "Closing persistent stream", log.Int("chunk_count", len(ts.responseChunks)), log.Bool("request_completed", ts.state.StreamCompleted))

	streamErr := ts.stream.Err()
	ctxErr := ctx.Err()
	ts.outcome.observeTransportError(streamErr)
	ts.outcome.observeContextError(ctxErr)
	decision := ts.outcome.deliveryDecision()
	deliveryBlocked := ts.outcome.finalDecision().state == streamTerminalCompleted && decision.state != streamTerminalCompleted
	ts.terminalState = ts.finalTerminalState()
	if ts.outcome.hasFinalEvidence() {
		ts.terminalState = decision.state
		ts.state.StreamCompleted = ts.terminalState == streamTerminalCompleted
	}

	// A terminal event carries the final stream outcome. Persist its structured
	// response even if a transport or context error arrives afterward.
	if ts.terminalState != streamTerminalNone && !deliveryBlocked {
		log.Debug(ctx, "Stream terminal event received, performing final persistence",
			log.String("terminal_state", string(ts.terminalState)))
		ts.persistResponseChunks(ctx)

		return ts.stream.Close()
	}

	// If we haven't received a terminal event, check if the chunks we DO have form a complete response.
	// This handles models that aggregate internally (like Codex) or upstream proxy hung connections
	// where the provider sent the full JSON payload but failed to send [DONE] before dropping.
	var responseBody []byte
	var meta llm.ResponseMeta
	var aggErr error
	if len(ts.responseChunks) > 0 && !ts.outcome.hasFinalEvidence() {
		responseBody, meta, aggErr = ts.transformer.AggregateStreamChunks(context.WithoutCancel(ctx), ts.responseChunks)
		aggregatedCompleted := isCompletedAggregated(meta)
		if ts.request != nil && ts.request.Format == llm.APIFormatOpenAIChatCompletion.String() &&
			(streamErr != nil || ctxErr != nil) {
			if ts.state.CleanEOFCompletionEvidence {
				aggregatedCompleted = aggregatedCompleted && ts.terminalTracker.AllChoicesObserved()
			} else {
				aggregatedCompleted = aggregatedCompleted && ts.terminalTracker.AllChoicesFinished()
			}
		}
		if aggErr == nil && meta.ID != "" && len(responseBody) > 0 && aggregatedCompleted {
			log.Debug(ctx, "Stream has valid complete response without terminal event, treating as completed")
			if streamErr != nil || ctxErr != nil {
				ts.outcome.observeValidatedCompletion()
			} else {
				ts.outcome.observeAggregatedCompletion(true)
			}
			ts.state.StreamCompleted = true
		}
	}
	if ts.outcome.hasFinalEvidence() {
		ts.terminalState = ts.outcome.deliveryDecision().state
		ts.state.StreamCompleted = ts.terminalState == streamTerminalCompleted
	}
	decision = ts.outcome.deliveryDecision()
	if ts.terminalState == streamTerminalNone {
		ts.terminalState = decision.state
	}

	if decision.state != streamTerminalCompleted && (streamErr != nil || ctxErr != nil) {
		persistCtx := context.WithoutCancel(ctx)

		if ts.request != nil {
			if err := ts.requestService.UpdateRequestStatusFromError(persistCtx, ts.request, decision.cause, finalRequestResponseHeaders(persistCtx, ts.state), ts.responseChunks...); err != nil {
				log.Warn(persistCtx, "Failed to update request status from error", log.Cause(err))
			}
		}

		return ts.stream.Close()
	}

	// If the stream ended without a terminal event and we couldn't determine it was
	// completed through aggregation, mark it as incomplete/failed. This handles the case
	// where the upstream connection drops silently (EOF) without sending a terminal event,
	// which would otherwise fall through and incorrectly mark the request as "completed".
	if decision.state != streamTerminalCompleted {
		log.Debug(ctx, "Stream ended without terminal event or completed response, treating as incomplete")

		persistCtx := context.WithoutCancel(ctx)
		// Persist partial chunks with the failed status for debugging.
		if ts.request != nil {
			if err := ts.requestService.UpdateRequestStatusFromError(persistCtx, ts.request, decision.cause, finalRequestResponseHeaders(persistCtx, ts.state), ts.responseChunks...); err != nil {
				log.Warn(persistCtx, "Failed to update request status from error", log.Cause(err))
			}
		}

		return ts.stream.Close()
	}

	// Stream completed successfully - perform final persistence
	log.Debug(ctx, "Stream completed successfully, performing final persistence")

	// We already aggregated the chunks above, so pass them directly to avoid double-aggregation
	if len(responseBody) > 0 {
		ts._persistResponse(context.WithoutCancel(ctx), responseBody, meta)
	} else {
		ts.persistResponseChunks(ctx)
	}

	return ts.stream.Close()
}

func (ts *InboundPersistentStream) persistResponseChunks(ctx context.Context) {
	defer func() {
		if cause := recover(); cause != nil {
			log.Warn(ctx, "Failed to persist inbound response chunks", log.Any("cause", cause))
		}
	}()

	// Use context without cancellation to ensure persistence even if client canceled
	persistCtx := context.WithoutCancel(ctx)

	// Aggregate stream chunks first, then delegate to _persistResponse
	responseBody, meta, err := ts.transformer.AggregateStreamChunks(persistCtx, ts.responseChunks)
	if err != nil {
		log.Warn(persistCtx, "Failed to aggregate chunks for main request", log.Cause(err))
		dumper.DumpStreamEvents(persistCtx, ts.responseChunks, "response_chunks.json")
	}

	ts._persistResponse(persistCtx, responseBody, meta)
}

// _persistResponse performs the actual persistence with pre-aggregated data.
// This avoids redundant aggregation when the data is already available.
func (ts *InboundPersistentStream) _persistResponse(ctx context.Context, responseBody []byte, meta llm.ResponseMeta) {
	if ts.request == nil {
		return
	}

	// Build latency metrics from performance record
	var metrics *biz.LatencyMetrics

	if ts.perf != nil {
		firstTokenLatencyMs, requestLatencyMs, _ := ts.perf.Calculate()

		metrics = &biz.LatencyMetrics{
			LatencyMs: &requestLatencyMs,
		}
		if ts.perf.Stream && ts.perf.FirstTokenTime != nil {
			metrics.FirstTokenLatencyMs = &firstTokenLatencyMs
		}
	}

	status := ts.terminalState.requestStatus()
	err := ts.requestService.UpdateRequestFinalized(ctx, ts.request, status, meta.ID, responseBody, metrics, finalRequestResponseHeaders(ctx, ts.state), ts.responseChunks...)
	if err != nil {
		log.Warn(ctx, "Failed to update finalized request", log.Cause(err), log.Any("status", status))
	}
	if status == request.StatusCompleted {
		publishRequestCompleted(ctx, ts.state, meta.Usage, true, metrics)
	}
}

func (s streamTerminalState) requestStatus() request.Status {
	switch s {
	case streamTerminalFailed, streamTerminalIncomplete:
		return request.StatusFailed
	case streamTerminalCanceled:
		return request.StatusCanceled
	default:
		return request.StatusCompleted
	}
}

// PersistentInboundTransformer wraps an inbound transformer with enhanced capabilities.
type PersistentInboundTransformer struct {
	wrapped transformer.Inbound
	state   *PersistenceState
}

func (p *PersistentInboundTransformer) TransformError(ctx context.Context, rawErr error) *httpclient.Error {
	return p.wrapped.TransformError(ctx, rawErr)
}

func (p *PersistentInboundTransformer) TransformRequest(ctx context.Context, request *httpclient.Request) (*llm.Request, error) {
	if !p.state.ForceMaterialize {
		if ptInbound, ok := p.wrapped.(transformer.PassThroughInbound); ok {
			meta, err := ptInbound.ExtractRequestMetadata(ctx, request)
			if err != nil {
				return nil, err
			}

			llmRequest := &llm.Request{
				APIFormat:       meta.APIFormat,
				RequestType:     meta.RequestType,
				Model:           meta.Model,
				Stream:          meta.Stream,
				ReasoningEffort: meta.ReasoningEffort,
				RawRequest:      request,
			}
			if shared.IsResponsesWebSocket(ctx) && llmRequest.APIFormat == llm.APIFormatOpenAIResponse {
				llmRequest.APIFormat = llm.APIFormatOpenAIResponseWebSocket
			}

			p.state.RawRequest = request
			p.state.LlmRequest = llmRequest
			p.state.OriginalRequestStream = llmRequest.Stream
			p.state.DeferredInbound = true

			return llmRequest, nil
		}
	}

	llmRequest, err := p.wrapped.TransformRequest(ctx, request)
	if err != nil {
		return nil, err
	}
	if shared.IsResponsesWebSocket(ctx) && llmRequest.APIFormat == llm.APIFormatOpenAIResponse {
		llmRequest.APIFormat = llm.APIFormatOpenAIResponseWebSocket
	}

	llmRequest.RawRequest = request
	p.state.RawRequest = request
	p.state.LlmRequest = llmRequest
	p.state.OriginalRequestStream = llmRequest.Stream
	p.state.DeferredInbound = false

	return llmRequest, nil
}

// EnsureMaterialized decodes the full llm.Request once when inbound parsing was
// deferred for same-protocol pass-through. Routing fields mutated on current
// before materialization are preserved, and current is updated in place so
// pipeline retries share the materialized request.
func (p *PersistentInboundTransformer) EnsureMaterialized(ctx context.Context, current *llm.Request) (*llm.Request, error) {
	if p == nil || p.state == nil || !p.state.DeferredInbound {
		return current, nil
	}

	decoded, err := p.wrapped.TransformRequest(ctx, p.state.RawRequest)
	if err != nil {
		return nil, err
	}
	if shared.IsResponsesWebSocket(ctx) && decoded.APIFormat == llm.APIFormatOpenAIResponse {
		decoded.APIFormat = llm.APIFormatOpenAIResponseWebSocket
	}

	decoded.RawRequest = p.state.RawRequest
	if current != nil {
		if current.APIFormat != "" {
			decoded.APIFormat = current.APIFormat
		}
		if current.Model != "" {
			decoded.Model = current.Model
		}
		if p.state.AutoReasoningEffortApplied && current.ReasoningEffort != "" {
			decoded.ReasoningEffort = current.ReasoningEffort
		}
		if current.Stream != nil {
			decoded.Stream = current.Stream
		}
		if current.StreamOptions != nil && current.StreamOptions.IncludeUsage {
			if decoded.StreamOptions == nil {
				decoded.StreamOptions = &llm.StreamOptions{}
			}
			decoded.StreamOptions.IncludeUsage = true
		}

		*current = *decoded
		p.state.LlmRequest = current
		p.state.DeferredInbound = false

		return current, nil
	}

	p.state.LlmRequest = decoded
	p.state.DeferredInbound = false

	return decoded, nil
}

func (p *PersistentInboundTransformer) TransformResponse(ctx context.Context, response *llm.Response) (*httpclient.Response, error) {
	return p.wrapped.TransformResponse(ctx, response)
}

func (p *PersistentInboundTransformer) TransformStream(ctx context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*httpclient.StreamEvent], error) {
	channelStream, err := p.wrapped.TransformStream(ctx, stream)
	if err != nil {
		return nil, err
	}

	persistentStream := NewInboundPersistentStream(
		ctx,
		channelStream,
		p.state.Request,
		p.state.RequestExec,
		p.state.RequestService,
		p, // Use the PersistentInboundTransformer as the transformer
		p.state.Perf,
		p.state,
	)

	return persistentStream, nil
}

func (p *PersistentInboundTransformer) AggregateStreamChunks(ctx context.Context, chunks []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return p.wrapped.AggregateStreamChunks(ctx, chunks)
}
