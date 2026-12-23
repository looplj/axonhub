// 职责: 定义渠道服务与提供商额度服务之间的可选回调契约。
// 关联文件:
//
//	internal/server/biz/channel_apikey_quota.go
//	internal/server/biz/provider_quota.go
//	internal/server/biz/fx_module.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//
// 注意事项:
//
//	回调由额度服务在持有自身互斥锁时调用，实现方不得回调 ProviderQuotaService。

package biz

import (
	"context"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
)

// ChannelProviderQuotaInvalidator lets ChannelService discard quota state when
// a channel's provider identity changes. It lives in biz to avoid coupling the
// channel service to a concrete quota implementation.
type ChannelProviderQuotaInvalidator interface {
	InvalidateChannelQuota(ctx context.Context, channelID int) error
}

// ChannelQuotaKeyReconciler lets the provider quota service align quota-owned
// key disables with the per-key quota observation it just collected.
type ChannelQuotaKeyReconciler interface {
	ReconcileQuotaKeys(ctx context.Context, snapshot *ent.Channel, accounts []provider_quota.APIKeyQuota) (*ent.Channel, error)
}

// quotaKeyPostCommitFunc executes in-memory cache updates, watcher broadcasts,
// credential events, and channel auto-disable notifications strictly after the
// database transaction persisting ProviderQuotaStatus and Channel commits.
type quotaKeyPostCommitFunc func(ctx context.Context, commitIncludesQuotaStatus bool)

// channelTransactionalQuotaKeyReconciler runs Channel key reconciliation and
// ProviderQuotaStatus CAS persistence inside one atomic database transaction,
// rolling back both tables and suppressing all events/webhooks on any CAS failure.
type channelTransactionalQuotaKeyReconciler interface {
	RunQuotaKeyReconcileTx(
		ctx context.Context,
		snapshot *ent.Channel,
		baseline quotaCASBaseline,
		accounts []provider_quota.APIKeyQuota,
		persistQuotaFn func(txCtx context.Context, projected *ent.Channel) error,
	) (quotaKeyPostCommitFunc, error)
}

// channelQuotaPostSaveNotifier is an optional hook notified by ProviderQuotaService
// strictly after ProviderQuotaStatus has been persisted to the database, so
// cross-instance channel cache reload broadcasts never race ahead of the DB write.
type channelQuotaPostSaveNotifier interface {
	OnQuotaStatusPersisted(ctx context.Context, channelID int)
}

// channelQuotaConflictNotifier is an optional hook notified when a conditional
// ProviderQuotaStatus write loses an optimistic CAS race to a newer concurrent
// writer, allowing ChannelService to discard unpersisted in-memory eligibility
// and resynchronize its local serving cache from the authoritative database row.
type channelQuotaConflictNotifier interface {
	OnQuotaStatusConflict(ctx context.Context, channelID int)
}

// SetChannelProviderQuotaInvalidator wires the provider quota invalidator once
// at startup. It is optional for tests that construct ChannelService directly.
func (svc *ChannelService) SetChannelProviderQuotaInvalidator(invalidator ChannelProviderQuotaInvalidator) {
	svc.providerQuotaInvalidator = invalidator
}

// SetQuotaKeyReconciler wires the per-key quota reconciler once at startup. It
// is optional for tests that construct ProviderQuotaService directly.
func (svc *ProviderQuotaService) SetQuotaKeyReconciler(reconciler ChannelQuotaKeyReconciler) {
	svc.quotaKeyReconciler = reconciler
}

func (svc *ChannelService) invalidateProviderQuota(ctx context.Context, channelID int) {
	svc.forgetQuotaKeyModelLimits(channelID)

	if svc.providerQuotaInvalidator == nil {
		return
	}

	if err := svc.providerQuotaInvalidator.InvalidateChannelQuota(ctx, channelID); err != nil {
		log.Warn(ctx, "failed to invalidate provider quota after channel provider change",
			log.Int("channel_id", channelID),
			log.Cause(err))
		return
	}

	// The invalidator just hard-deleted the quota status row, so the reconciler
	// can no longer read the previous provider from the channel's edge. Release
	// the previous provider's quota-owned key disables here, at the identity
	// transition, where the channel row still carries them. The reconciler
	// takes the channel's own mutex and never calls back into the provider
	// quota service, so this runs outside its lock.
	//
	// This runs after the surrounding transaction has committed (runAfterCommit),
	// so the transaction client the caller's context carries is already done.
	// Reload and release through the live client on a context detached from
	// that transaction, keeping the cancellation behavior runAfterCommit
	// provides.
	liveCtx := ent.NewContext(context.WithoutCancel(ctx), svc.db)
	ch, err := svc.db.Channel.Get(liveCtx, channelID)
	if err != nil {
		log.Warn(ctx, "failed to load channel for quota key release after provider change",
			log.Int("channel_id", channelID),
			log.Cause(err))
		return
	}

	svc.releasePreviousProviderQuotaDisables(liveCtx, ch)
}
