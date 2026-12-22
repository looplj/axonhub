package orchestrator

import (
	"context"
	"sync"
	"time"

	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/looplj/axonhub/llm"
)

// QuotaRoutingGate applies the quota routing policy for one request.
type QuotaRoutingGate struct {
	provider     ProviderQuotaStatusProvider
	defaultMode  objects.QuotaRoutingMode
	droppedCount int
}

func NewQuotaRoutingGate(provider ProviderQuotaStatusProvider, settings biz.QuotaRoutingSettings) *QuotaRoutingGate {
	return &QuotaRoutingGate{
		provider:    provider,
		defaultMode: settings.DefaultMode,
	}
}

// DroppedCount reports how many candidates were removed from the preferred
// routing list by the last Filter call. Reserved last-resort candidates count
// as dropped for this metric: they are not routed to while the preferred list
// is usable, they are only retried after it is exhausted.
func (g *QuotaRoutingGate) DroppedCount() int {
	if g == nil {
		return 0
	}

	return g.droppedCount
}

// Keep credit fallbacks separate through priority sorting and retry truncation.
// A soft-limited subscription can still serve new requests without spending credits.
type quotaSelection struct {
	preferred, lastResort, creditFallback []*ChannelModelsCandidate
	continuationID                        int
}

// Filter promotes the first nonempty tier. A lone backup can serve the
// initial attempt even if the caller has disabled retries.
func (g *QuotaRoutingGate) Filter(
	ctx context.Context,
	candidates []*ChannelModelsCandidate,
	req *llm.Request,
	stickyID int,
	previous PreviousChannelProvider,
) quotaSelection {
	if g != nil {
		g.droppedCount = 0
	}
	if g == nil || g.provider == nil || len(candidates) == 0 {
		return quotaSelection{preferred: candidates}
	}

	limitType := provider_quota.RequestModality(req.Image != nil)
	// Only a paid continuation needs stronger evidence than ordinary affinity.
	continuationID := sync.OnceValue(func() int {
		return codexCreditContinuationChannelID(ctx, req, previous, stickyID)
	})
	var result quotaSelection
	for _, candidate := range candidates {
		decision := g.evaluate(ctx, candidate, limitType, stickyID, continuationID)
		if decision.usesCredits {
			// A candidate may be reused across requests. Never annotate the original.
			paid := *candidate
			paid.UsesCodexCredits = true
			candidate = &paid
			if decision.continuation {
				result.continuationID = candidate.Channel.ID
			}
		}
		switch decision.tier {
		case quotaPreferred:
			result.preferred = append(result.preferred, candidate)
		case quotaPressured:
			result.lastResort = append(result.lastResort, candidate)
		case quotaCreditFallback:
			result.creditFallback = append(result.creditFallback, candidate)
		}
		g.logDecision(ctx, candidate, decision)
	}

	// Deduplicate before promotion so a channel listed under two priorities
	// cannot consume the retry slot of another backup.
	result.creditFallback = quotaFallbackCandidates(result.creditFallback, len(result.creditFallback))
	if len(result.preferred) == 0 && len(result.lastResort) > 0 {
		result.preferred, result.lastResort = result.lastResort, nil
		log.Debug(ctx, "quota routing fallback promoted", log.String("tier", string(quotaPressured)))
	} else if len(result.preferred) == 0 && len(result.creditFallback) > 0 {
		result.preferred, result.creditFallback = result.creditFallback, nil
		log.Debug(ctx, "quota routing fallback promoted", log.String("tier", string(quotaCreditFallback)))
	}
	g.droppedCount = len(candidates) - len(result.preferred)
	return result
}

type quotaTier string

const (
	quotaExcluded       quotaTier = "excluded"
	quotaPreferred      quotaTier = "preferred"
	quotaPressured      quotaTier = "pressured"
	quotaCreditFallback quotaTier = "credit_fallback"
)

type quotaRoutingDecision struct {
	mode         objects.QuotaRoutingMode
	state        provider_quota.RoutingState
	reason       string
	tier         quotaTier
	usesCredits  bool
	continuation bool
}

func (g *QuotaRoutingGate) evaluate(
	ctx context.Context,
	candidate *ChannelModelsCandidate,
	limitType provider_quota.QuotaLimitType,
	stickyID int,
	continuationID func() int,
) quotaRoutingDecision {
	mode := g.defaultMode
	if candidate.Channel.Settings != nil && candidate.Channel.Settings.QuotaRoutingMode != "" {
		mode = candidate.Channel.Settings.QuotaRoutingMode
	}
	if mode != objects.QuotaRoutingModeRemoveOnExhausted &&
		mode != objects.QuotaRoutingModeBackpressure &&
		mode != objects.QuotaRoutingModeIgnoreQuota {
		mode = objects.QuotaRoutingModeRemoveOnExhausted
	}

	decision := quotaRoutingDecision{
		mode:  mode,
		state: provider_quota.RoutingUnknown,
		tier:  quotaExcluded,
	}
	if mode == objects.QuotaRoutingModeIgnoreQuota {
		decision.tier = quotaPreferred
		decision.reason = "ignore_quota"
		return decision
	}

	status := g.provider.GetQuotaStatus(ctx, candidate.Channel.ID)
	if status == nil {
		decision.tier = quotaPreferred
		decision.reason = "quota_status_unknown"
		return decision
	}

	now := time.Now()
	// Only account-wide Codex subscription exhaustion can be lifted by credits.
	// Leave model-specific limits and all other providers on the normal path.
	if status.Status == providerquotastatus.StatusExhausted {
		decision.state = provider_quota.RoutingExhausted
		decision.reason = "exhausted"
		if settings := candidate.Channel.Settings; settings != nil && settings.CodexCreditPolicy != objects.CodexCreditDisabled &&
			status.CodexCreditsAvailable(candidate.Channel.Channel, now) {
			decision.admitCodexCredits(ctx, candidate, settings.CodexCreditPolicy, continuationID)
		}
		return decision
	}
	decision.state, decision.reason = filterQuotaModels(candidate, status, limitType, now)
	if decision.state == provider_quota.RoutingExhausted {
		decision.reason = "exhausted"
		return decision
	}

	decision.tier = quotaPreferred
	if mode == objects.QuotaRoutingModeBackpressure && decision.state == provider_quota.RoutingStickyOnly &&
		(stickyID == 0 || stickyID != candidate.Channel.ID) {
		decision.tier = quotaPressured
	}

	return decision
}

// Preserve model order and the corresponding outbound formats. The first
// usable model determines the channel's pressure for the initial attempt.
func filterQuotaModels(candidate *ChannelModelsCandidate, status *biz.QuotaChannelStatus, limitType provider_quota.QuotaLimitType, now time.Time) (provider_quota.RoutingState, string) {
	if len(candidate.Models) == 0 {
		return provider_quota.EvaluateQuotaRouting(status.Limits, string(status.Status), limitType, now)
	}

	firstState, firstReason := provider_quota.RoutingExhausted, ""
	models := make([]biz.ChannelModelEntry, 0, len(candidate.Models))
	hasFormats := len(candidate.modelAPIFormats) == len(candidate.Models)
	var formats []string
	for i, entry := range candidate.Models {
		limits := provider_quota.FilterLimitsForModel(status.Limits, entry.ActualModel)
		state, reason := provider_quota.EvaluateQuotaRouting(limits, string(status.Status), limitType, now)
		if state == provider_quota.RoutingExhausted {
			continue
		}
		if len(models) == 0 {
			firstState, firstReason = state, reason
		}
		models = append(models, entry)
		if hasFormats {
			formats = append(formats, candidate.modelAPIFormats[i])
		}
	}
	if len(models) > 0 {
		candidate.Models = models
		if hasFormats {
			candidate.modelAPIFormats = formats
		}
	}
	return firstState, firstReason
}

func (g *QuotaRoutingGate) logDecision(
	ctx context.Context,
	candidate *ChannelModelsCandidate,
	decision quotaRoutingDecision,
) {
	if !log.DebugEnabled(ctx) {
		return
	}

	log.Debug(ctx, "quota routing candidate decision",
		log.Int("channel_id", candidate.Channel.ID),
		log.String("mode", string(decision.mode)),
		log.String("state", string(decision.state)),
		log.String("reason", decision.reason),
		log.String("tier", string(decision.tier)),
	)
}

// QuotaRoutingSelector keeps quota routing enabled when no load balancer is configured.
type QuotaRoutingSelector struct {
	wrapped CandidateSelector
	gate    *QuotaRoutingGate
}

// WithQuotaRoutingSelector keeps quota routing enabled when no load balancer is
// configured.
func WithQuotaRoutingSelector(wrapped CandidateSelector, gate *QuotaRoutingGate) *QuotaRoutingSelector {
	return &QuotaRoutingSelector{wrapped: wrapped, gate: gate}
}

func (s *QuotaRoutingSelector) Select(ctx context.Context, req *llm.Request) ([]*ChannelModelsCandidate, error) {
	candidates, err := s.wrapped.Select(ctx, req)
	if err != nil {
		return nil, err
	}

	selection := s.gate.Filter(ctx, candidates, req, 0, nil)
	preferred := selection.preferred
	pin := selection.continuationID
	if pin == 0 {
		pin = guardianReviewParentChannelID(ctx)
	}
	if pinned, remaining := extractStickyCandidate(preferred, pin); pinned != nil {
		preferred = append([]*ChannelModelsCandidate{pinned}, remaining...)
	}
	// The pipeline enforces the channel switch budget on the unbalanced path.
	preferred = append(preferred, selection.lastResort...)
	return append(preferred, selection.creditFallback...), nil
}
