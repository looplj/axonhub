// 职责: 持久化 Codex 重置领取状态，协调手动操作和多实例定时任务。
// 关联文件:
//
//	internal/server/biz/codex_reset_worker.go
//	internal/server/biz/provider_quota.go
//
// 注意事项: 领取记录必须先于上游 POST 独立提交，未确认结果只通过清单核对。
package biz

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/system"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
)

var errCodexResetChanged = errors.New("Codex reset state changed; check the current credit status")

type codexResetAttempt struct {
	CreditID    string     `json:"creditID"`
	RequestID   string     `json:"requestID"`
	At          time.Time  `json:"at"`
	ConfirmedAt time.Time  `json:"confirmedAt"`
	ExpiresAt   *time.Time `json:"expiresAt"`
	Released    bool       `json:"released"`
	Outcome     string     `json:"outcome"`
}

func (a codexResetAttempt) unresolved() bool { return a.Outcome == "unknown" && !a.Released }

type codexResetState struct {
	// original is the compare-and-swap token. Empty means the record did not exist.
	original    string
	Revision    string                      `json:"revision"`
	CandidateID string                      `json:"candidateID"`
	Expiry      *time.Time                  `json:"expiry"`
	Discovered  time.Time                   `json:"discovered"`
	Attempt     codexResetAttempt           `json:"attempt"`
	AwaitUsage  bool                        `json:"awaitUsage"`
	Windows     map[string]codexResetWindow `json:"windows"`
}

type codexResetWindow struct {
	Usage   float64    `json:"usage"`
	ResetAt *time.Time `json:"resetAt"`
	Dropped bool       `json:"dropped"`
}

func readCodexResetState(ctx context.Context, db *ent.Client, account string) (codexResetState, error) {
	var state codexResetState
	row, err := db.System.Query().Where(system.KeyEQ("codex_reset_account:" + account)).Only(ctx)
	if ent.IsNotFound(err) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal([]byte(row.Value), &state); err != nil {
		return state, err
	}
	state.original = row.Value
	return state, nil
}

func (svc *ProviderQuotaService) codexResetAutomationOutcome(ctx context.Context, accountKey string) (string, *time.Time, error) {
	state, err := authz.RunAsHost(ctx, svc.entFromContext(ctx), "codex-reset-outcome", func(hostCtx context.Context) (codexResetState, error) {
		return readCodexResetState(hostCtx, ent.FromContext(hostCtx), accountKey)
	})
	if err != nil || state.Attempt.Outcome == "" {
		return "", nil, err
	}
	return state.Attempt.Outcome, &state.Attempt.At, nil
}

// Each update owns a unique revision even if the inventory later returns to
// exactly the same contents. A stale reader can never win by coincidence.
func (s *codexResetState) save(ctx context.Context, db *ent.Client, account string) error {
	key := "codex_reset_account:" + account
	s.Revision = uuid.NewString()
	value, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if s.original == "" {
		err = db.System.Create().SetKey(key).SetValue(string(value)).Exec(ctx)
		if ent.IsConstraintError(err) {
			return errCodexResetChanged
		}
	} else {
		var count int
		count, err = db.System.Update().Where(system.KeyEQ(key), system.ValueEQ(s.original)).SetValue(string(value)).Save(ctx)
		if err == nil && count != 1 {
			return errCodexResetChanged
		}
	}
	if err == nil {
		s.original = string(value)
	}
	return err
}

// A later positive measurement is safe after the provider showed a cleared
// account, a completed natural window rollover, or a decline followed by new
// usage in the same window. Unchanged positive measurements never qualify.
func (s *codexResetState) observeUsage(quota provider_quota.QuotaData, now time.Time) bool {
	if !s.AwaitUsage {
		return false
	}
	if provider_quota.CodexQuotaUsageCleared(quota) {
		s.AwaitUsage = false
		s.Windows = nil
		return true
	}
	if s.Windows == nil {
		s.Windows = make(map[string]codexResetWindow)
	}
	changed := false
	for name, window := range provider_quota.CodexResetUsageWindows(quota, now) {
		prev, ok := s.Windows[name]
		if ok && ((prev.Dropped && window.UsedPercent > prev.Usage) ||
			(window.UsedPercent > 0 && prev.ResetAt != nil && !prev.ResetAt.After(now) && window.ResetAt != nil && window.ResetAt.After(now))) {
			s.AwaitUsage = false
			s.Windows = nil
			return true
		}
		if !ok || prev.Usage > window.UsedPercent {
			changed = true
			s.Windows[name] = codexResetWindow{Usage: window.UsedPercent, ResetAt: window.ResetAt, Dropped: ok}
		}
	}
	return changed
}

// Both writes run inside the same transaction. Per-credit uniqueness also
// protects an inventory shared with a legacy login that lacks a subject.
func storeCodexResetClaim(ctx context.Context, db *ent.Client, account, providerAccount string, state *codexResetState) error {
	digest := sha256.Sum256([]byte(providerAccount + "\x00" + state.Attempt.CreditID))
	if err := state.save(ctx, db, account); err != nil {
		return err
	}
	err := db.System.Create().SetKey(fmt.Sprintf("codex_reset_credit:%x", digest)).SetValue(state.Attempt.RequestID).Exec(ctx)
	if ent.IsConstraintError(err) {
		return errCodexResetChanged
	}
	return err
}

// Reuse ordinary polling and the immediate post-reset refresh as observations.
// A poll started before the latest POST cannot clear its propagation guard.
func (svc *ProviderQuotaService) observeCodexResetQuota(ctx context.Context, ch *ent.Channel, quota provider_quota.QuotaData, started time.Time) {
	account, err := provider_quota.CodexManualResetAccountKey(ch)
	if err != nil {
		return
	}
	_, err = authz.RunAsHost(ctx, svc.db, "codex-reset-usage-observation", func(hostCtx context.Context) (bool, error) {
		state, err := readCodexResetState(hostCtx, svc.db, account)
		if err != nil || !state.AwaitUsage || state.Attempt.Outcome != "redeemed" || !started.After(state.Attempt.ConfirmedAt) {
			return false, err
		}
		if !state.observeUsage(quota, time.Now()) {
			return false, nil
		}
		return true, state.save(hostCtx, svc.db, account)
	})
	if err != nil && !errors.Is(err, errCodexResetChanged) {
		log.Warn(ctx, "Could not record usage after Codex reset", log.Int("channel_id", ch.ID), log.Cause(err))
	}
}
