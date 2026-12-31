package orchestrator

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
)

// withChannelLimiter constructs the per-request middleware that enforces
// per-channel admission control via ChannelLimiterManager.
//
// Manager must be non-nil. Channels without a configured concurrency limit
// (manager returns nil from GetOrCreate) bypass admission and run unmodified.
// metrics may be nil — the middleware skips emissions in that case.
func withChannelLimiter(
	outbound *PersistentOutboundTransformer,
	manager *ChannelLimiterManager,
	metrics *ChannelLimiterMetrics,
) pipeline.Middleware {
	return &channelLimiterMiddleware{
		outbound: outbound,
		manager:  manager,
		metrics:  metrics,
	}
}

// channelLimiterMiddleware acquires a slot before forwarding the request to the
// upstream provider and returns it when the request ends (or the attempt fails).
// Keeping the slot until request finalization keeps AxonHub admission aligned
// with upstreams that release their own concurrency accounting after the
// response completes.
//
// One instance per Process call, but Process re-enters OnOutboundRawRequest on
// same-channel retry and channel switch. Each Acquire mints its own limiterSlot
// so the release Once cannot bleed across attempts.
type channelLimiterMiddleware struct {
	pipeline.DummyMiddleware

	outbound *PersistentOutboundTransformer
	manager  *ChannelLimiterManager
	metrics  *ChannelLimiterMetrics

	// Single-writer: pipeline.Process invokes middleware hooks serially, so
	// Acquire/Store of current is never racing itself. The only concurrent
	// reader is a wrapped stream's Close, which captures the slot pointer at
	// wrap time and never reads current.
	current atomic.Pointer[limiterSlot]
}

// limiterSlot owns one Acquire/Release pair so each pipeline attempt has its
// own once guard.
type limiterSlot struct {
	lim  *ChannelLimiter
	once sync.Once
}

func (m *channelLimiterMiddleware) Name() string { return "channel-limiter" }

func (m *channelLimiterMiddleware) OnOutboundRawRequest(ctx context.Context, request *httpclient.Request) (*httpclient.Request, error) {
	channel := m.outbound.GetCurrentChannel()
	if channel == nil {
		return request, nil
	}

	lim := m.manager.GetOrCreate(channel)
	if lim == nil {
		return request, nil
	}

	// The limiter is always a hard blocking semaphore, so any Acquire may wait.
	// Time every acquire; fast-path (slot immediately free) acquires record ~0.
	acquireStart := time.Now()

	if err := lim.Acquire(ctx); err != nil {
		if queueErr := asChannelQueueError(channel, err); queueErr != nil {
			switch queueErr.Reason {
			case channelQueueReasonFull:
				m.metrics.IncQueueFull(ctx, channel)
			case channelQueueReasonTimeout:
				m.metrics.IncQueueTimeout(ctx, channel)
			}

			log.Debug(ctx, "channel queue admission rejected",
				log.Int("channel_id", channel.ID),
				log.String("channel_name", channel.Name),
				log.String("reason", queueErr.Reason),
			)

			return nil, queueErr
		}

		return nil, err
	}

	m.metrics.ObserveQueueWait(ctx, channel, time.Since(acquireStart))

	slot := &limiterSlot{lim: lim}
	m.current.Store(slot)
	if owner := streamLifecycleFromContext(ctx); owner != nil {
		owner.AddAdmissionRelease(func() { m.releaseSlot(ctx, slot) })
	}

	if log.DebugEnabled(ctx) {
		inFlight, waiting := lim.Stats()
		log.Debug(ctx, "channel limiter slot acquired",
			log.Int("channel_id", channel.ID),
			log.String("channel_name", channel.Name),
			log.Int("in_flight", inFlight),
			log.Int("waiting", waiting),
		)
	}

	return request, nil
}

func (m *channelLimiterMiddleware) OnOutboundLlmStream(ctx context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*llm.Response], error) {
	if m.current.Load() == nil {
		return stream, nil
	}

	return &channelLimiterStream{Stream: stream}, nil
}

func (m *channelLimiterMiddleware) OnOutboundRawError(ctx context.Context, err error) {
	m.releaseCurrent(ctx)
}

func (m *channelLimiterMiddleware) releaseCurrent(ctx context.Context) {
	if slot := m.current.Load(); slot != nil {
		m.releaseSlot(ctx, slot)
	}
}

// releaseSlot must be passed the slot the caller intends to release — stream
// wrappers release the slot they were minted with, not whatever's current at
// Close time.
func (m *channelLimiterMiddleware) releaseSlot(ctx context.Context, slot *limiterSlot) {
	slot.once.Do(func() {
		slot.lim.Release()

		if log.DebugEnabled(ctx) {
			channel := m.outbound.GetCurrentChannel()
			inFlight, waiting := slot.lim.Stats()
			fields := []log.Field{
				log.Int("in_flight", inFlight),
				log.Int("waiting", waiting),
			}
			if channel != nil {
				fields = append(fields,
					log.Int("channel_id", channel.ID),
					log.String("channel_name", channel.Name),
				)
			}
			log.Debug(ctx, "channel limiter slot released", fields...)
		}
	})
}

// channelLimiterStream wraps an outbound stream so consuming it to EOF closes
// the upstream connection promptly without returning admission capacity. The
// slot stays held until the request finalizes, after downstream delivery and
// persistence finish.
type channelLimiterStream struct {
	streams.Stream[*llm.Response]

	closeOnce sync.Once
	closeErr  error
}

func (s *channelLimiterStream) Next() bool {
	if s.Stream.Next() {
		return true
	}
	// Upstream data is exhausted; close its connection now while keeping the
	// admission slot until the request ends.
	_ = s.Close()
	return false
}

func (s *channelLimiterStream) Close() error {
	s.closeOnce.Do(func() {
		s.closeErr = s.Stream.Close()
	})
	return s.closeErr
}
