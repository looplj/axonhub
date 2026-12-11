package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
)

type firstEventTimeoutGuard struct {
	timer    *time.Timer
	cancel   context.CancelFunc
	stopOnce sync.Once
	state    atomic.Uint32
}

const (
	firstEventPending uint32 = iota
	firstEventCompleted
	firstEventTimedOut
)

const (
	maxPreReadEvents           = 3
	maxPreCommitBufferedEvents = 1024
	maxPreCommitBufferedBytes  = 8 * 1024 * 1024
)

func newFirstEventTimeoutGuard(ctx context.Context, timeout time.Duration) (context.Context, *firstEventTimeoutGuard) {
	if timeout <= 0 {
		return ctx, nil
	}

	streamCtx, cancel := context.WithCancel(ctx)
	guard := &firstEventTimeoutGuard{
		cancel: cancel,
	}
	guard.timer = time.AfterFunc(timeout, func() {
		if guard.state.CompareAndSwap(firstEventPending, firstEventTimedOut) {
			cancel()
		}
	})

	return streamCtx, guard
}

func (g *firstEventTimeoutGuard) timedOut() bool {
	return g != nil && g.state.Load() == firstEventTimedOut
}

func (g *firstEventTimeoutGuard) stop() {
	if g == nil {
		return
	}

	g.stopOnce.Do(func() {
		g.timer.Stop()
	})
}

func (g *firstEventTimeoutGuard) cancelStream() {
	if g == nil {
		return
	}

	g.cancel()
}

func (g *firstEventTimeoutGuard) completeFirstEventPhase() {
	if g == nil {
		return
	}

	g.state.CompareAndSwap(firstEventPending, firstEventCompleted)
	g.stop()
}

func (g *firstEventTimeoutGuard) acceptFirstEvent() bool {
	if g == nil {
		return true
	}

	// If the timeout already canceled the stream, keep that state so callers
	// can retry instead of returning a partially usable stream.
	if g.state.CompareAndSwap(firstEventPending, firstEventCompleted) {
		g.stop()

		return true
	}

	return g.state.Load() == firstEventCompleted
}

func (g *firstEventTimeoutGuard) finishBeforeFirstEvent(err error) error {
	if g == nil {
		return err
	}

	g.completeFirstEventPhase()
	g.cancelStream()
	if g.timedOut() {
		return ErrStreamFirstEventTimeout
	}

	return err
}

type cancelOnCloseStream struct {
	stream streams.Stream[*httpclient.StreamEvent]
	cancel context.CancelFunc
	once   sync.Once
}

func (s *cancelOnCloseStream) AcknowledgeDelivery() {
	if observer, ok := s.stream.(streams.DeliveryAcknowledger); ok {
		observer.AcknowledgeDelivery()
	}
}

func (s *cancelOnCloseStream) DeliveryAcknowledged() bool {
	observer, ok := s.stream.(streams.DeliveryAcknowledger)
	return ok && observer.DeliveryAcknowledged()
}

func (s *cancelOnCloseStream) Deliver(ctx context.Context, write func() (bool, error)) error {
	boundary, ok := s.stream.(streams.DeliveryBoundary)
	if ok {
		return boundary.Deliver(ctx, write)
	}
	terminal, err := write()
	if err == nil && terminal {
		s.AcknowledgeDelivery()
	}
	return err
}

func (s *cancelOnCloseStream) WaitForFinalization() {
	if waiter, ok := s.stream.(streams.FinalizationWaiter); ok {
		waiter.WaitForFinalization()
	}
}

func (s *cancelOnCloseStream) Next() bool {
	return s.stream.Next()
}

func (s *cancelOnCloseStream) Current() *httpclient.StreamEvent {
	return s.stream.Current()
}

func (s *cancelOnCloseStream) Err() error {
	return s.stream.Err()
}

func (s *cancelOnCloseStream) Close() error {
	err := s.stream.Close()
	s.once.Do(s.cancel)

	return err
}

// hasFinishReason checks if an llm.Response event contains a finish reason.
func hasFinishReason(resp *llm.Response) bool {
	if resp == nil {
		return false
	}

	for _, choice := range resp.Choices {
		if choice.FinishReason != nil {
			return true
		}
	}

	return false
}

func isTerminalLlmStreamEvent(resp *llm.Response) bool {
	return resp == llm.DoneResponse || (resp != nil && resp.Object == "[DONE]") || hasFinishReason(resp)
}

func (p *pipeline) hasStreamRetryBudget() bool {
	return p.maxSameChannelRetriesFor() > 0 || p.maxChannelRetries > 0
}

func shouldWrapPreReadStreamError(err error) bool {
	return !errors.Is(err, ErrStreamFirstEventTimeout) &&
		!errors.Is(err, ErrEmptyResponse) &&
		!errors.Is(err, context.Canceled) &&
		!errors.Is(err, context.DeadlineExceeded)
}

// preReadLlmStream reads the initial LLM stream events so the pipeline can
// enforce first-event timeout, detect empty responses, and keep retryable stream
// failures inside the pipeline until the first meaningful response content.
// If the stream contains content, it returns a new stream with the pre-read events prepended.
// If the stream is empty (finish reason reached without content), it returns ErrEmptyResponse.
func (p *pipeline) preReadLlmStream(
	ctx context.Context,
	llmStream streams.Stream[*llm.Response],
	firstEventGuard *firstEventTimeoutGuard,
) (streams.Stream[*llm.Response], error) {
	preReadUntilContent := p.hasStreamRetryBudget()
	probeLimit := maxPreReadEvents

	var buffered []*llm.Response
	bufferedBytes := 0

	for i := 0; ; i++ {
		hasNext, err := nextLlmStreamEvent(ctx, llmStream, i == 0, firstEventGuard)
		if err != nil {
			llmStream.Close()

			return nil, err
		}
		if !hasNext {
			break
		}

		event := llmStream.Current()
		if hasResponseContent(event) {
			// Meaningful output commits the attempt immediately. Do not apply the
			// private metadata budget to legitimate large media/audio payloads.
			buffered = append(buffered, event)

			return streams.PrependStream(llmStream, buffered...), nil
		}
		if preReadUntilContent {
			eventBytes, err := json.Marshal(event)
			if err != nil || len(eventBytes) > maxPreCommitBufferedBytes-bufferedBytes {
				llmStream.Close()

				return nil, ErrPreCommitBufferExceeded
			}
			bufferedBytes += len(eventBytes)
		}
		buffered = append(buffered, event)
		if preReadUntilContent && len(buffered) > maxPreCommitBufferedEvents {
			llmStream.Close()

			return nil, ErrPreCommitBufferExceeded
		}

		if !preReadUntilContent && !p.emptyResponseDetection {
			return streams.PrependStream(llmStream, buffered...), nil
		}

		// Recognize both the shared sentinel pointer (llm.DoneResponse) and a
		// freshly-constructed "[DONE]" terminator: outbound transformers that emit
		// terminal events as new *llm.Response (e.g. OpenAI TTS binary streams) must
		// still trigger empty-response handling when no audio chunks were produced.
		if isTerminalLlmStreamEvent(event) {
			if !p.emptyResponseDetection {
				return streams.PrependStream(llmStream, buffered...), nil
			}

			// Reached end without content — empty response
			slog.WarnContext(ctx, "empty response detected",
				slog.Int("events_read", len(buffered)),
			)

			llmStream.Close()

			return nil, ErrEmptyResponse
		}

		// Once retry is enabled, metadata must remain private to this attempt
		// until meaningful content commits it, a terminal event completes it, or
		// the stream fails. Flushing merely because an event-count probe limit was
		// reached leaks a failed attempt and makes a still-safe retry impossible.
		if !preReadUntilContent && len(buffered) >= probeLimit {
			break
		}
	}

	if err := llmStream.Err(); err != nil {
		llmStream.Close()

		return nil, err
	}

	if preReadUntilContent {
		llmStream.Close()

		return nil, llm.ErrStreamIncomplete
	}

	// Didn't find content or finish in the bounded empty-response probe - treat
	// as non-empty and let the handler consume the stream.
	if len(buffered) > 0 {
		return streams.PrependStream(llmStream, buffered...), nil
	}

	return llmStream, nil
}

func nextLlmStreamEvent(
	ctx context.Context,
	llmStream streams.Stream[*llm.Response],
	firstEvent bool,
	firstEventGuard *firstEventTimeoutGuard,
) (bool, error) {
	if !firstEvent || firstEventGuard == nil {
		return llmStream.Next(), nil
	}

	hasNext := llmStream.Next()
	if hasNext {
		if !firstEventGuard.acceptFirstEvent() {
			llmStream.Close()

			return false, ErrStreamFirstEventTimeout
		}

		return true, nil
	}

	firstEventGuard.completeFirstEventPhase()
	if firstEventGuard.timedOut() {
		llmStream.Close()

		return false, ErrStreamFirstEventTimeout
	}

	if ctx.Err() != nil {
		firstEventGuard.cancelStream()
		llmStream.Close()

		return false, ctx.Err()
	}

	return hasNext, nil
}

// Process executes the streaming LLM pipeline
// Steps: outbound transform -> HTTP stream -> outbound stream transform -> inbound stream transform.
func (p *pipeline) stream(
	ctx context.Context,
	executor Executor,
	request *httpclient.Request,
	firstEventTimeout time.Duration,
) (streams.Stream[*httpclient.StreamEvent], error) {
	streamCtx, firstEventGuard := newFirstEventTimeoutGuard(ctx, firstEventTimeout)

	outboundStream, err := executor.DoStream(streamCtx, request)
	if firstEventGuard.timedOut() {
		if outboundStream != nil {
			outboundStream.Close()
		}

		timeoutErr := firstEventGuard.finishBeforeFirstEvent(ErrStreamFirstEventTimeout)
		p.applyRawErrorResponseMiddlewares(ctx, timeoutErr)

		return nil, timeoutErr
	}
	if err != nil {
		err = firstEventGuard.finishBeforeFirstEvent(err)

		// Apply error response middlewares
		p.applyRawErrorResponseMiddlewares(ctx, err)

		if errors.Is(err, ErrStreamFirstEventTimeout) {
			return nil, err
		}

		if httpErr, ok := errors.AsType[*httpclient.Error](err); ok {
			return nil, WrapUpstreamError(p.Outbound.TransformError(ctx, httpErr))
		}

		return nil, WrapUpstreamError(err)
	}
	responseHeaders := httpclient.MergeForwardResponseHeaders(nil, httpclient.GetResponseHeaders(outboundStream))

	// Apply raw stream middlewares
	rawStream := outboundStream

	outboundStream, err = p.applyRawStreamMiddlewares(ctx, outboundStream)
	if err != nil {
		rawStream.Close()
		err = firstEventGuard.finishBeforeFirstEvent(err)
		p.applyRawErrorResponseMiddlewares(ctx, err)

		if errors.Is(err, ErrStreamFirstEventTimeout) {
			return nil, err
		}

		return nil, fmt.Errorf("failed to apply raw stream middlewares: %w", err)
	}

	if slog.Default().Enabled(ctx, slog.LevelDebug) {
		outboundStream = preserveStreamCapabilities(outboundStream, streams.Map(outboundStream,
			func(event *httpclient.StreamEvent) *httpclient.StreamEvent {
				slog.DebugContext(ctx, "Outbound stream event", slog.Any("event", event))
				return event
			},
		))
	}

	llmStream, err := p.Outbound.TransformStream(ctx, request, outboundStream)
	if err != nil {
		outboundStream.Close()
		err = firstEventGuard.finishBeforeFirstEvent(err)
		p.applyRawErrorResponseMiddlewares(ctx, err)

		slog.ErrorContext(ctx, "Failed to transform streaming request", slog.Any("error", err))

		if errors.Is(err, ErrStreamFirstEventTimeout) {
			return nil, err
		}

		return nil, WrapUpstreamError(err)
	}

	rawLlmStream := llmStream

	// Apply LLM stream middlewares
	llmStream, err = p.applyLlmStreamMiddlewares(ctx, llmStream)
	if err != nil {
		rawLlmStream.Close()
		err = firstEventGuard.finishBeforeFirstEvent(err)
		p.applyRawErrorResponseMiddlewares(ctx, err)

		if errors.Is(err, ErrStreamFirstEventTimeout) {
			return nil, err
		}

		return nil, fmt.Errorf("failed to apply llm stream middlewares: %w", err)
	}

	if slog.Default().Enabled(ctx, slog.LevelDebug) {
		llmStream = preserveStreamCapabilities(llmStream, streams.Map(llmStream, func(event *llm.Response) *llm.Response {
			slog.DebugContext(ctx, "LLM stream event", slog.Any("event", event))
			return event
		}))
	}

	// Check stream start before the handler commits the response. This enforces
	// first-event timeout, empty-response detection, and pre-content retry.
	if p.emptyResponseDetection || firstEventTimeout > 0 || p.hasStreamRetryBudget() {
		rawLlmStream := llmStream

		llmStream, err = p.preReadLlmStream(ctx, llmStream, firstEventGuard)
		if err != nil {
			rawLlmStream.Close()
			err = firstEventGuard.finishBeforeFirstEvent(err)
			p.applyRawErrorResponseMiddlewares(ctx, err)

			if !shouldWrapPreReadStreamError(err) {
				return nil, err
			}

			return nil, WrapUpstreamError(err)
		}
	} else if firstEventGuard != nil {
		firstEventGuard.stop()
	}

	llmStream = preserveStreamCapabilities(llmStream, streams.MapErr(llmStream, func(resp *llm.Response) (*llm.Response, error) {
		return withTransformerMetadata(request.TransformerMetadata, resp), nil
	}))
	// The provider's format is known once its transformer produced the stream.
	// A same-format stream already reaches the pipeline in the client's wire
	// shape, so the inbound transform must forward details that need no
	// reshaping as they arrive instead of holding them for the turn's end.
	ctx = markPassthroughStream(ctx, p.Outbound)

	inboundStream, err := p.Inbound.TransformStream(ctx, llmStream)
	if err != nil {
		llmStream.Close()
		firstEventGuard.cancelStream()
		p.applyRawErrorResponseMiddlewares(ctx, err)

		slog.ErrorContext(ctx, "Failed to transform streaming request", slog.Any("error", err))

		return nil, err
	}

	rawInboundStream := inboundStream

	inboundStream, err = p.applyInboundRawStreamMiddlewares(ctx, inboundStream)
	if err != nil {
		rawInboundStream.Close()
		firstEventGuard.cancelStream()
		p.applyRawErrorResponseMiddlewares(ctx, err)

		return nil, fmt.Errorf("failed to apply inbound raw stream middlewares: %w", err)
	}

	if slog.Default().Enabled(ctx, slog.LevelDebug) {
		inboundStream = preserveStreamCapabilities(inboundStream, streams.Map(
			inboundStream,
			func(event *httpclient.StreamEvent) *httpclient.StreamEvent {
				slog.DebugContext(ctx, "Inbound stream event", slog.Any("event", event))
				return event
			},
		))
	}

	if firstEventGuard != nil {
		inboundStream = &cancelOnCloseStream{
			stream: inboundStream,
			cancel: firstEventGuard.cancelStream,
		}
	}

	return httpclient.WithResponseHeaders(inboundStream, responseHeaders), nil
}

// markPassthroughStream marks ctx when the client and the provider speak the
// same API format, so the inbound transform knows the upstream's own wire shape
// already matches what the client reads.
func markPassthroughStream(ctx context.Context, outbound transformer.Outbound) context.Context {
	inboundFormat := llm.InboundAPIFormat(ctx)
	if inboundFormat == "" || outbound == nil {
		return ctx
	}

	if inboundFormat != outbound.APIFormat() {
		return ctx
	}

	return llm.WithPassthroughStream(ctx)
}
