package biz

import (
	"context"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/log"
)

func (svc *ProviderQuotaService) runQuotaCheckScheduled(ctx context.Context) {
	svc.mu.Lock()
	defer svc.mu.Unlock()

	ctx = authz.WithSystemBypass(ctx, "provider_quota")
	svc.runQuotaCheck(ctx, false)
	svc.armQuotaRecoveryWake(ctx, time.Now())
}

// armQuotaRecoveryWake schedules one extra quota check at the earliest upcoming
// recovery probe time (quota reset plus jitter) of a quota-disabled channel.
// The periodic task only ticks once per check interval, so without this wake-up
// a channel whose quota resets just after a tick would stay disabled until the
// following tick. Only future probe times are considered: a probe that is
// already due is picked up by the run that is ending or by the next tick, which
// keeps a probe the run skipped (for example a provider with collection turned
// off) from re-arming the timer in a loop. The wake-up run arms the next one.
func (svc *ProviderQuotaService) armQuotaRecoveryWake(ctx context.Context, now time.Time) {
	ctx = ent.NewContext(ctx, svc.db)

	channels, err := svc.db.Channel.Query().
		Where(channel.StatusEQ(channel.StatusDisabled), channel.AutoDisabledAtNotNil()).
		WithProviderQuotaStatus().
		All(ctx)
	if err != nil {
		log.Warn(ctx, "Failed to query channels for quota recovery wake-up", log.Cause(err))
		return
	}

	wakeAt, ok := nextQuotaRecoveryWakeAt(channels, now)

	svc.recoveryWakeMu.Lock()
	defer svc.recoveryWakeMu.Unlock()

	if svc.recoveryWake != nil {
		svc.recoveryWake.Stop()
		svc.recoveryWake = nil
		svc.recoveryWakeAt = time.Time{}
	}
	if !ok || svc.recoveryWakeStopped {
		return
	}

	svc.recoveryWakeAt = wakeAt
	svc.recoveryWake = time.AfterFunc(wakeAt.Sub(now), func() {
		svc.runQuotaCheckScheduled(context.Background())
	})
}

// nextQuotaRecoveryWakeAt returns the earliest recovery probe time after now
// among quota-disabled channels that have not been probed since their quota
// reset.
func nextQuotaRecoveryWakeAt(channels []*ent.Channel, now time.Time) (time.Time, bool) {
	var (
		earliest time.Time
		found    bool
	)

	for _, ch := range channels {
		status := ch.Edges.ProviderQuotaStatus
		if !isQuotaAutoDisabledChannel(ch) || status == nil || status.QuotaRecoveryDueAt == nil {
			continue
		}
		if status.LastProbeAt != nil && !status.LastProbeAt.Before(*status.QuotaRecoveryDueAt) {
			continue
		}

		probeAt := status.QuotaRecoveryDueAt.Add(quotaRecoveryJitter(ch.ID, *status.QuotaRecoveryDueAt))
		if !probeAt.After(now) {
			continue
		}
		if !found || probeAt.Before(earliest) {
			earliest = probeAt
			found = true
		}
	}

	return earliest, found
}

// StopQuotaRecoveryWake cancels a pending recovery wake-up and keeps new ones
// from being armed. It is called when the application stops.
func (svc *ProviderQuotaService) StopQuotaRecoveryWake() {
	svc.recoveryWakeMu.Lock()
	defer svc.recoveryWakeMu.Unlock()

	svc.recoveryWakeStopped = true
	if svc.recoveryWake != nil {
		svc.recoveryWake.Stop()
		svc.recoveryWake = nil
		svc.recoveryWakeAt = time.Time{}
	}
}
