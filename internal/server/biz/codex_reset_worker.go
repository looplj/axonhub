// 职责: 为已开启的 Codex 账户核实即将过期的重置额度并领取。
// 关联文件:
//
//	internal/server/biz/codex_reset_state.go
//	internal/server/biz/provider_quota.go
//	internal/server/biz/provider_quota/codex_checker.go
//
// 注意事项: 结果不明的请求只能核对原额度，不能改领其他额度。
package biz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/looplj/axonhub/llm/httpclient"
)

type codexResetChecker interface {
	CheckQuota(context.Context, *ent.Channel) (provider_quota.QuotaData, error)
	ListCodexResetCredits(context.Context, *ent.Channel) ([]provider_quota.CodexResetCredit, error)
	RedeemCodexResetCredit(context.Context, *ent.Channel, string, string) (provider_quota.CodexResetConsumeResponse, error)
}

const codexInventoryInterval = 5 * time.Minute

func (svc *ProviderQuotaService) runCodexResetScheduled(ctx context.Context) {
	ctx = authz.WithSystemBypass(ent.NewContext(ctx, svc.db), "codex-reset-redemption")
	if err := svc.scanCodexResets(ctx); err != nil {
		log.Warn(ctx, "Could not check Codex reset credits", log.Cause(err))
	}
}

func (svc *ProviderQuotaService) scanCodexResets(ctx context.Context) error {
	policy, err := svc.SystemService.codexResetAutomationPolicy(ctx)
	if err != nil || len(policy.EnabledAccounts) == 0 {
		return err
	}
	enabled, err := svc.codexResetCollectionEnabled(ctx)
	if err != nil || !enabled {
		return err
	}
	channels, err := svc.db.Channel.Query().Where(channel.TypeEQ(channel.TypeCodex), channel.StatusEQ(channel.StatusEnabled)).Order(ent.Asc(channel.FieldID)).All(ctx)
	if err != nil {
		return err
	}
	checker, ok := svc.checkers["codex"].(codexResetChecker)
	if !ok {
		return errors.New("Codex quota checker does not support exact reset redemption")
	}
	seen := make(map[string]bool)
	var group errgroup.Group
	group.SetLimit(maxConcurrentQuotaChecks)
	for _, ch := range channels {
		account, err := provider_quota.CodexResetAccountKey(ch)
		if err != nil || !policy.EnabledAccounts[account] || seen[account] || !provider_quota.CodexResetTokenFresh(ch) {
			continue
		}
		seen[account] = true
		group.Go(func() error {
			if err := svc.checkCodexReset(ctx, checker, ch, account, time.Duration(policy.HeadroomMinutes)*time.Minute); err != nil && !errors.Is(err, errCodexResetChanged) {
				log.Warn(ctx, "Could not process Codex reset credit", log.Int("channel_id", ch.ID), log.Cause(err))
			}
			return nil
		})
	}
	return group.Wait()
}

// This controls an irreversible operation. A remote replica may have disabled
// collection since the ordinary quota-settings cache was populated.
func (svc *ProviderQuotaService) codexResetCollectionEnabled(ctx context.Context) (bool, error) {
	row, err := svc.SystemService.querySystemRow(ctx, SystemKeyProviderQuotaCollectionSettings)
	if ent.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	var settings ProviderQuotaCollectionSettings
	if err := json.Unmarshal([]byte(row.Value), &settings); err != nil {
		return false, err
	}
	enabled, found := settings.Providers["codex"]
	return settings.Enabled && (!found || enabled), nil
}

func earliestCodexReset(credits []provider_quota.CodexResetCredit, now time.Time) (result provider_quota.CodexResetCredit) {
	var earliest *time.Time
	for _, credit := range credits {
		expiry := credit.Expiry()
		if (credit.ResetType != "" && credit.ResetType != "codex_rate_limits") || credit.Status != "available" || credit.ID == "" || expiry == nil || !expiry.After(now) {
			continue
		}
		if earliest == nil || expiry.Before(*earliest) || (expiry.Equal(*earliest) && credit.ID < result.ID) {
			earliest = expiry
			result = credit
		}
	}
	return result
}

func (state *codexResetState) recordInventory(candidate provider_quota.CodexResetCredit, now time.Time) {
	state.CandidateID = candidate.ID
	state.Expiry = candidate.Expiry()
	state.Discovered = now
}

// A newly granted earlier credit may supersede one that is still available.
func (state *codexResetState) recordSkipped(id string, expiry *time.Time, credits []provider_quota.CodexResetCredit, now time.Time) {
	if state.Attempt.CreditID == id {
		return
	}
	outcome := "unavailable"
	if expiry != nil && !expiry.After(now) {
		outcome = "expired"
	}
	for _, credit := range credits {
		if credit.ID != id {
			continue
		}
		switch credit.Status {
		case "available":
			if actual := credit.Expiry(); actual != nil {
				if actual.After(now) {
					return
				}
				outcome = "expired"
			}
		case "redeemed", "failed", "expired":
			outcome = credit.Status
		}
		break
	}
	state.Attempt = codexResetAttempt{CreditID: id, At: now, Outcome: outcome}
}

func (state *codexResetState) isDue(now time.Time, headroom time.Duration) bool {
	if state.Attempt.coolingDown(now) {
		return false
	}
	return !state.Discovered.Add(codexInventoryInterval).After(now) || state.Attempt.unresolved() ||
		(state.Expiry != nil && !state.Expiry.After(now.Add(headroom)))
}

func (svc *ProviderQuotaService) checkCodexReset(ctx context.Context, checker codexResetChecker, ch *ent.Channel, account string, headroom time.Duration) error {
	state, err := readCodexResetState(ctx, svc.db, account)
	if err != nil || !state.isDue(time.Now(), headroom) {
		return err
	}
	credits, err := checker.ListCodexResetCredits(ctx, ch)
	if err != nil {
		return err
	}
	now := time.Now()
	if state.Attempt.unresolved() {
		return svc.reconcileCodexReset(ctx, checker, ch, account, &state, credits)
	}
	candidate := earliestCodexReset(credits, now)
	previousID, previousExpiry := state.CandidateID, state.Expiry
	state.recordInventory(candidate, now)
	if previousExpiry != nil && !previousExpiry.After(now.Add(headroom)) && previousID != candidate.ID {
		state.recordSkipped(previousID, previousExpiry, credits, now)
		return state.save(ctx, svc.db, account)
	}
	if state.Expiry == nil || state.Expiry.After(now.Add(headroom)) || (candidate.ID == state.Attempt.CreditID && state.Attempt.RequestID != "") {
		return state.save(ctx, svc.db, account)
	}
	quota, err := checker.CheckQuota(ctx, ch)
	if err != nil {
		return err
	}
	state.observeUsage(quota, time.Now())
	if state.AwaitUsage || !provider_quota.CodexQuotaHasUsage(quota) {
		return state.save(ctx, svc.db, account)
	}
	// Re-list after the usage read. Inventory changes abort this attempt even
	// when the replacement credit would independently qualify.
	credits, err = checker.ListCodexResetCredits(ctx, ch)
	if err != nil {
		return err
	}
	now = time.Now()
	current := earliestCodexReset(credits, now)
	if current.ID != candidate.ID {
		state.recordSkipped(candidate.ID, state.Expiry, credits, now)
		state.recordInventory(current, now)
		return state.save(ctx, svc.db, account)
	}
	if err := svc.sendCodexReset(ctx, checker, ch, account, &state, current, &quota); err != nil {
		return err
	}
	svc.refreshAfterQuotaReset(ctx, ch, "codex")
	return nil
}

func (svc *ProviderQuotaService) manualCodexReset(ctx context.Context, checker codexResetChecker, ch *ent.Channel) error {
	account, err := provider_quota.CodexManualResetAccountKey(ch)
	if err != nil {
		return err
	}
	state, err := readCodexResetState(ctx, svc.db, account)
	if err != nil {
		return err
	}
	if state.Attempt.coolingDown(time.Now()) {
		return fmt.Errorf("Codex reset is rate limited until %s", state.Attempt.RetryAt.UTC().Format(time.RFC3339))
	}
	credits, err := checker.ListCodexResetCredits(ctx, ch)
	if err != nil {
		return err
	}
	if state.Attempt.unresolved() {
		if err := svc.reconcileCodexReset(ctx, checker, ch, account, &state, credits); err != nil {
			return err
		}
		return errCodexResetChanged
	}
	for _, credit := range credits {
		if credit.Status == "available" {
			return svc.sendCodexReset(ctx, checker, ch, account, &state, credit, nil)
		}
	}
	return errors.New("no available codex reset credit")
}

func (svc *ProviderQuotaService) reconcileCodexReset(ctx context.Context, checker codexResetChecker, ch *ent.Channel, account string, state *codexResetState, credits []provider_quota.CodexResetCredit) error {
	for _, credit := range credits {
		if credit.ID != state.Attempt.CreditID {
			continue
		}
		switch credit.Status {
		case "redeemed":
			state.Attempt.ConfirmedAt = time.Now()
			state.AwaitUsage = true
		case "expired", "failed", "unavailable":
			state.AwaitUsage = false
		default:
			return nil
		}
		state.Attempt.Outcome = credit.Status
		state.recordInventory(provider_quota.CodexResetCredit{}, time.Time{})
		if err := state.save(ctx, svc.db, account); err != nil {
			return err
		}
		if credit.Status == "redeemed" {
			svc.refreshAfterQuotaReset(ctx, ch, "codex")
		}
		return nil
	}
	// Retain the unknown outcome and the exact credit claim. A later tick can
	// act independently only after the missing credit has expired and fresh
	// usage shows the account has entered a new usage epoch.
	if state.Attempt.ExpiresAt == nil || state.Attempt.ExpiresAt.After(time.Now()) {
		return nil
	}
	quota, err := checker.CheckQuota(ctx, ch)
	if err != nil {
		return err
	}
	state.observeUsage(quota, time.Now())
	state.Attempt.Released = !state.AwaitUsage
	return state.save(ctx, svc.db, account)
}

func (svc *ProviderQuotaService) sendCodexReset(ctx context.Context, checker codexResetChecker, ch *ent.Channel, account string, state *codexResetState, credit provider_quota.CodexResetCredit, quota *provider_quota.QuotaData) error {
	providerAccount, err := provider_quota.CodexResetProviderAccountKey(ch)
	if err != nil {
		return err
	}
	previousAwaitUsage, previousWindows := state.AwaitUsage, state.Windows
	state.Attempt = codexResetAttempt{CreditID: credit.ID, RequestID: uuid.NewString(), At: time.Now(), ExpiresAt: credit.Expiry(), Outcome: "unknown"}
	state.AwaitUsage = true
	state.Windows = nil
	if quota != nil {
		state.observeUsage(*quota, time.Now())
	}
	state.recordInventory(provider_quota.CodexResetCredit{}, time.Time{})
	var current *ent.Channel
	// Commit independently of caller-owned transactions. Validate the current
	// settings and channel after obtaining the account/credit write locks.
	err = svc.RunInTransaction(ctx, func(txCtx context.Context) error {
		db := ent.FromContext(txCtx)
		if err := storeCodexResetClaim(txCtx, db, account, providerAccount, state); err != nil {
			return err
		}
		var err error
		current, err = db.Channel.Get(txCtx, ch.ID)
		if err != nil {
			return err
		}
		key, err := provider_quota.CodexManualResetAccountKey(current)
		if current.Type != channel.TypeCodex || err != nil || key != account {
			return errCodexResetChanged
		}
		enabled, err := svc.codexResetCollectionEnabled(txCtx)
		if err != nil {
			return err
		}
		if !enabled {
			return errors.New("provider quota collection is disabled for codex")
		}
		if quota == nil {
			return nil
		}
		policy, err := svc.SystemService.codexResetAutomationPolicy(txCtx)
		if err != nil {
			return err
		}
		now := time.Now()
		expiry := credit.Expiry()
		if !policy.EnabledAccounts[account] || current.Status != channel.StatusEnabled || !provider_quota.CodexResetTokenFresh(current) ||
			expiry == nil || !expiry.After(now) || expiry.After(now.Add(time.Duration(policy.HeadroomMinutes)*time.Minute)) {
			return errCodexResetChanged
		}
		return nil
	})
	if err != nil {
		return err
	}
	postCtx := ctx
	if quota != nil {
		var cancel context.CancelFunc
		postCtx, cancel = context.WithDeadline(ctx, *state.Attempt.ExpiresAt)
		defer cancel()
	}
	_, err = checker.RedeemCodexResetCredit(postCtx, current, credit.ID, state.Attempt.RequestID)
	if err != nil {
		if retryAt, rateLimited := httpclient.RetryAfterDeadline(err, time.Now()); rateLimited {
			state.AwaitUsage, state.Windows = previousAwaitUsage, previousWindows
			if releaseErr := svc.releaseRejectedCodexReset(ctx, account, providerAccount, state, retryAt); releaseErr != nil {
				return fmt.Errorf("record rejected Codex reset: %w", releaseErr)
			}
			return fmt.Errorf("Codex reset is rate limited until %s: %w", retryAt.UTC().Format(time.RFC3339), err)
		}
		return fmt.Errorf("Codex reset outcome is unknown: %w", err)
	}
	state.Attempt.Outcome = "redeemed"
	state.Attempt.ConfirmedAt = time.Now()
	if err := state.save(ctx, svc.db, account); err != nil {
		// The committed claim remains available for read-only reconciliation.
		log.Warn(ctx, "Could not record confirmed Codex redemption", log.Int("channel_id", ch.ID), log.Cause(err))
	}
	return nil
}
