package biz

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
)

// fillPeriodQuotas prices each limit period of a channel: it sums what the
// channel cost according to AxonHub usage logs since the period started, and
// derives the period's total money quota from the usage ratio the provider
// reported (see provider_quota.EstimatePeriodQuota).
//
// Only limits whose checker could pin down a period start participate; the rest
// keep a nil estimate. Any aggregation failure is logged and skipped so the
// quota status itself is still saved. Providers that report the period's money
// themselves (Synthetic, Mistral, and Vercel) are skipped so the checker's figures
// survive.
func (svc *ProviderQuotaService) fillPeriodQuotas(
	ctx context.Context,
	channelID int,
	quotaData *provider_quota.QuotaData,
	now time.Time,
) {
	if quotaData.ProviderType == "zenmux" {
		for i := range quotaData.Limits {
			quotaData.Limits[i].PeriodCost = nil
			quotaData.Limits[i].PeriodQuota = nil
		}
		return
	}

	if quotaData.ProviderType == "synthetic" {
		// Synthetic reports the weekly pool's money in its own credits and
		// regenerates it in ticks, so there is no window to aggregate usage-log
		// cost over: the checker's PeriodCost/PeriodQuota stay authoritative.
		return
	}

	if quotaData.ProviderType == "mistral" || quotaData.ProviderType == "vercel" {
		return
	}

	// Providers repeat the same period start across limits (Claude Code reports
	// a 5h and a 7d window, Cline three windows), so the cost of each distinct
	// period is only queried once.
	costs := make(map[time.Time]float64)

	for i := range quotaData.Limits {
		limit := &quotaData.Limits[i]
		limit.PeriodCost = nil

		// An account label marks the binding limit of one API key of a
		// multi-key channel. The usage-log spend behind these periods is
		// recorded per channel, so pricing a binding limit would attribute the
		// whole channel's spend to one key; the per-key details keep the
		// provider-reported amounts instead.
		if limit.Account != "" {
			limit.PeriodQuota = nil

			continue
		}

		start := limit.PeriodStart
		if start == nil || !start.Before(now) || limit.UsageRatio <= 0 || math.IsNaN(limit.UsageRatio) || math.IsInf(limit.UsageRatio, 0) {
			continue
		}

		cost, ok := costs[*start]
		if !ok {
			aggregated, err := svc.channelCostSince(ctx, channelID, *start, now)
			if err != nil {
				log.Warn(ctx, "Failed to aggregate channel cost for quota period",
					log.Int("channel_id", channelID),
					log.Time("period_start", *start),
					log.Cause(err))

				continue
			}

			cost = aggregated
			costs[*start] = cost
		}

		if cost <= 0 {
			continue
		}

		limit.PeriodCost = &cost
	}

	quotaData.FillPeriodQuotas()
}

// channelCostSince sums the cost of the usage logs a channel produced in
// [since, until). The usage_logs_by_channel_id_created_at index covers it.
func (svc *ProviderQuotaService) channelCostSince(
	ctx context.Context,
	channelID int,
	since time.Time,
	until time.Time,
) (float64, error) {
	// Manual checks run from a GraphQL mutation, whose context carries a user
	// principal that cannot read usage logs across projects; the scheduled path
	// already runs under a system bypass.
	db := svc.entFromContext(ctx)
	metadata, err := authz.RunAsHost(ctx, db, "provider-quota-period-cost", func(ctx context.Context) (*UsageMetadata, error) {
		return aggregateUsageMetadata(ctx, db.UsageLog.Query().Where(
			usagelog.ChannelIDEQ(channelID),
			usagelog.CreatedAtGTE(since),
			usagelog.CreatedAtLT(until),
		))
	})
	if err != nil {
		return 0, fmt.Errorf("failed to aggregate channel period cost: %w", err)
	}

	return metadata.TotalCost.InexactFloat64(), nil
}
