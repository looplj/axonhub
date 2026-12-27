package orchestrator

import (
	"context"
	"net/http"
	"time"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
)

// withRateLimitTracking creates a middleware that tracks token usage and
// provider cooldown signals for rate limiting.
func withRateLimitTracking(outbound *PersistentOutboundTransformer, tracker *ChannelRequestTracker) pipeline.Middleware {
	if tracker == nil {
		return &noopRateLimitTracking{}
	}

	return &rateLimitTracking{
		outbound: outbound,
		tracker:  tracker,
	}
}

// rateLimitTracking records TPM usage and provider Retry-After cooldowns. RPM
// accounting is owned by rateLimitAdmissionMiddleware so request slots are
// consumed atomically before an attempt reaches upstream.
type rateLimitTracking struct {
	pipeline.DummyMiddleware

	outbound *PersistentOutboundTransformer
	tracker  *ChannelRequestTracker
}

func (m *rateLimitTracking) Name() string {
	return "track-rate-limit"
}

func (m *rateLimitTracking) OnOutboundLlmResponse(ctx context.Context, response *llm.Response) (*llm.Response, error) {
	channel := m.outbound.GetCurrentChannel()
	if channel == nil {
		return response, nil
	}

	reservedChannel, reserved := m.outbound.takeReservedTokens()
	if response == nil || response.Usage == nil {
		return response, nil
	}

	totalTokens := response.Usage.TotalTokens
	if totalTokens > 0 {
		delta := totalTokens
		if reserved > 0 && reservedChannel == channel.ID {
			delta = totalTokens - reserved
		}
		m.tracker.AdjustTokens(channel.ID, delta)

		if log.DebugEnabled(ctx) {
			log.Debug(ctx, "Incremented rate limit token count",
				log.Int("channel_id", channel.ID),
				log.String("channel_name", channel.Name),
				log.Int64("tokens", totalTokens),
				log.Int64("current_tpm", m.tracker.GetTokenCount(channel.ID)),
			)
		}
	}

	return response, nil
}

func (m *rateLimitTracking) OnOutboundLlmStream(ctx context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*llm.Response], error) {
	return &rateLimitTrackingStream{
		ctx:      ctx,
		stream:   stream,
		tracker:  m.tracker,
		outbound: m.outbound,
	}, nil
}

// noHeaderless429Cooldown is the fallback cooldown applied when an upstream
// 429 carries no Retry-After header (e.g. AMD's process_concurrency_limit
// errors). Without it the channel is never cooled down and every subsequent
// request slams the same hot channel. Kept short on purpose: concurrency
// windows are seconds-scale, and a cooled-down channel is only deprioritized
// (-10000 score), never fully excluded, so it can still serve as fallback.
const noHeaderless429Cooldown = 20 * time.Second

// OnOutboundRawError handles raw HTTP errors, specifically capturing 429 Too Many Requests.
// When a 429 is received, it parses the Retry-After header and sets a cooldown for the channel.
// A 429 without a Retry-After header gets a short default cooldown instead of none.
func (m *rateLimitTracking) OnOutboundRawError(ctx context.Context, err error) {
	if isLocalAdmissionError(err) {
		return
	}
	if m.outbound == nil {
		return
	}

	channel := m.outbound.GetCurrentChannel()
	if channel == nil {
		return
	}

	// Only cool down a channel on upstream rate limiting. The Retry-After
	// header takes precedence when present; otherwise fall back to a short
	// default so headerless 429s still route around the hot channel.
	// This attempt produced no billable response, so release its TPM
	// reservation before any cooldown handling.
	if reservedChannel, reserved := m.outbound.takeReservedTokens(); reserved > 0 {
		if reservedChannel == 0 {
			reservedChannel = channel.ID
		}
		m.tracker.AdjustTokens(reservedChannel, -reserved)
	}

	if ExtractStatusCodeFromError(err) != http.StatusTooManyRequests {
		return
	}

	cooldown := noHeaderless429Cooldown
	if httpclient.HasRetryAfterHeader(err) {
		// Parse Retry-After header from 429 error
		parsed, ok := httpclient.ParseRetryAfter(err)
		if !ok {
			return
		}
		cooldown = parsed
	}

	// Set cooldown for this channel
	m.tracker.SetCooldown(channel.ID, time.Now().Add(cooldown))

	log.Warn(ctx, "channel cooling down due to 429",
		log.Int("channel_id", channel.ID),
		log.String("channel_name", channel.Name),
		log.Duration("cooldown", cooldown),
	)
}

// rateLimitTrackingStream wraps a stream to track token usage for rate limiting.
//
//nolint:containedctx // ctx is used for logging.
type rateLimitTrackingStream struct {
	ctx      context.Context
	stream   streams.Stream[*llm.Response]
	tracker  *ChannelRequestTracker
	outbound *PersistentOutboundTransformer
}

func (s *rateLimitTrackingStream) Current() *llm.Response {
	event := s.stream.Current()
	if event == nil {
		return event
	}

	// Track tokens if usage information is present (typically in the last chunk)
	if event.Usage != nil && event.Usage.TotalTokens > 0 {
		channel := s.outbound.GetCurrentChannel()
		if channel != nil {
			reservedChannel, reserved := s.outbound.takeReservedTokens()
			delta := event.Usage.TotalTokens
			if reserved > 0 && reservedChannel == channel.ID {
				delta -= reserved
			}
			s.tracker.AdjustTokens(channel.ID, delta)

			if log.DebugEnabled(s.ctx) {
				log.Debug(s.ctx, "Incremented rate limit token count from stream",
					log.Int("channel_id", channel.ID),
					log.String("channel_name", channel.Name),
					log.Int64("tokens", event.Usage.TotalTokens),
					log.Int64("current_tpm", s.tracker.GetTokenCount(channel.ID)),
				)
			}
		}
	}

	return event
}

func (s *rateLimitTrackingStream) Next() bool {
	return s.stream.Next()
}

func (s *rateLimitTrackingStream) Close() error {
	return s.stream.Close()
}

func (s *rateLimitTrackingStream) Err() error {
	return s.stream.Err()
}

// noopRateLimitTracking is a no-op middleware when rate limit tracking is disabled.
type noopRateLimitTracking struct {
	pipeline.DummyMiddleware
}

func (m *noopRateLimitTracking) Name() string {
	return "track-rate-limit-noop"
}

func (m *noopRateLimitTracking) OnOutboundLlmStream(ctx context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*llm.Response], error) {
	return stream, nil
}
