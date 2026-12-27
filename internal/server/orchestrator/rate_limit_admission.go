package orchestrator

import (
	"context"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
)

// withRateLimitAdmission enforces strict per-instance RPM before an attempt is
// sent upstream. It intentionally runs after channel concurrency admission so
// queue rejections never consume RPM.
func withRateLimitAdmission(outbound *PersistentOutboundTransformer, tracker *ChannelRequestTracker) pipeline.Middleware {
	if tracker == nil {
		return &noopRateLimitAdmission{}
	}

	return &rateLimitAdmissionMiddleware{
		outbound: outbound,
		tracker:  tracker,
	}
}

type rateLimitAdmissionMiddleware struct {
	pipeline.DummyMiddleware

	outbound *PersistentOutboundTransformer
	tracker  *ChannelRequestTracker
}

func (m *rateLimitAdmissionMiddleware) Name() string {
	return "rate-limit-admission"
}

func (m *rateLimitAdmissionMiddleware) OnOutboundRawRequest(ctx context.Context, request *httpclient.Request) (*httpclient.Request, error) {
	m.outbound.setReservedTokens(0, 0)

	channel := m.outbound.GetCurrentChannel()
	if channel == nil || channel.Settings == nil || channel.Settings.RateLimit == nil {
		return request, nil
	}

	rl := channel.Settings.RateLimit

	// Reserve estimated tokens atomically before dispatch so concurrent
	// picks cannot all pass the TPM check inside one upstream latency.
	var reserved int64
	if rl.TPM != nil && *rl.TPM > 0 {
		var llmRequest *llm.Request
		if m.outbound != nil && m.outbound.state != nil {
			llmRequest = m.outbound.state.LlmRequest
		}
		estimate := estimateReservationTokens(llmRequest)
		if !m.tracker.TryAcquireTokens(channel.ID, estimate, *rl.TPM) {
			log.Debug(ctx, "channel local TPM admission rejected",
				log.Int("channel_id", channel.ID),
				log.String("channel_name", channel.Name),
				log.Int64("tpm_limit", *rl.TPM),
				log.Int64("estimated_tokens", estimate),
			)

			return nil, newLocalTPMExhaustedError(channel, *rl.TPM)
		}
		reserved = estimate
		m.outbound.setReservedTokens(channel.ID, reserved)
	}

	if rl.RPM != nil && *rl.RPM > 0 {
		if !m.tracker.TryAcquireRequest(channel.ID, *rl.RPM) {
			if reserved > 0 {
				m.tracker.AdjustTokens(channel.ID, -reserved)
				m.outbound.setReservedTokens(0, 0)
			}
			log.Debug(ctx, "channel local RPM admission rejected",
				log.Int("channel_id", channel.ID),
				log.String("channel_name", channel.Name),
				log.Int64("rpm_limit", *rl.RPM),
			)

			return nil, newLocalRPMExhaustedError(channel, *rl.RPM)
		}

		if log.DebugEnabled(ctx) {
			log.Debug(ctx, "channel local RPM admission acquired",
				log.Int("channel_id", channel.ID),
				log.String("channel_name", channel.Name),
				log.Int64("rpm_limit", *rl.RPM),
			)
		}
	}

	return request, nil
}

// estimateReservationTokens returns the tokens to reserve for an attempt: the
// prompt estimate plus the requested completion cap when the client set one.
// The reservation is settled against actual usage when the response arrives.
func estimateReservationTokens(req *llm.Request) int64 {
	total := estimatePromptTokens(req)
	if req == nil {
		return total
	}
	if req.MaxCompletionTokens != nil && *req.MaxCompletionTokens > 0 {
		total += *req.MaxCompletionTokens
	} else if req.MaxTokens != nil && *req.MaxTokens > 0 {
		total += *req.MaxTokens
	}
	return total
}

type noopRateLimitAdmission struct {
	pipeline.DummyMiddleware
}

func (m *noopRateLimitAdmission) Name() string {
	return "rate-limit-admission-noop"
}
