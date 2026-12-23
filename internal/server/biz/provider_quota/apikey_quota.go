// 职责: 为按 API key 划分独立额度账户的提供商提供共享的逐 key 采集与聚合。
// 关联文件:
//
//	internal/server/biz/provider_quota/types.go
//	internal/server/biz/provider_quota/opencode_go_checker.go
//	internal/server/biz/provider_quota/zhipu_checker.go
//	internal/server/biz/provider_quota/deepseek_checker.go
//	internal/server/biz/provider_quota/normalization.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//
// 注意事项:
//
//	聚合结果里的 AvailabilityGroup 让路由对一个渠道的多个 key 做 OR，
//	单个 key 内部的多个窗口仍然 AND。binding limit 不能带上渠道级价格字段。

package provider_quota

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
)

// APIKeyQuotaErrorCheckFailed marks a key whose quota could not be read. The
// account row keeps no provider payload or error text; the wrapped error stays
// server-side for the caller's error classification.
const APIKeyQuotaErrorCheckFailed = "check_failed"

// apiKeyAccountsAvailabilityGroup tags the binding limit of every API key of a
// multi-key channel. EvaluateQuotaRouting ORs the members of one availability
// group, so a channel backed by several accounts stays routable while at least
// one key still has quota, while the windows inside one key keep their AND.
const apiKeyAccountsAvailabilityGroup = "api_key_accounts"

// apiKeyQuotaUnknownBindingProviders lists the providers whose per-key view
// publishes an explicit unknown binding limit for an enabled key it could not
// read, so an unreadable alternative is not reported as exhausted capacity.
// DeepSeek is excluded: it bills a balance, reports no window, and its
// account-derived status already carries the OR/unknown behavior.
var apiKeyQuotaUnknownBindingProviders = map[string]struct{}{
	"opencode_go": {},
	"zhipu":       {},
	"zai":         {},
	"mistral":     {},
	"vercel":      {},
}

// apiKeyQuotaTarget is one configured API key with its stable display ordinal.
type apiKeyQuotaTarget struct {
	Key   string
	Index int
}

// CollectAPIKeyQuotas queries the provider once per configured API key and
// folds the answers into one channel payload. Every configured key is queried,
// including keys that are disabled locally, so the per-key view stays complete;
// disabled keys only stop counting as serving capacity.
//
// A partial failure returns the other results plus unknown rows. When no key
// could be read the aggregated payload is still returned, together with a
// wrapped error so the caller can apply its usual error backoff.
func CollectAPIKeyQuotas(
	ctx context.Context,
	ch *ent.Channel,
	providerType string,
	now time.Time,
	fetch func(context.Context, *ent.Channel, string) (QuotaData, error),
) (QuotaData, error) {
	targets := apiKeyQuotaTargets(ch)
	if len(targets) == 0 {
		return QuotaData{}, fmt.Errorf("channel has no API key")
	}

	records := activeDisabledKeys(ch)
	accounts := make([]APIKeyQuota, 0, len(targets))

	var (
		failures          int
		firstErr          error
		firstTransientErr error
	)

	for _, target := range targets {
		account := APIKeyQuota{
			Key:    target.Key,
			Ref:    apiKeyQuotaRef(target.Key),
			Index:  target.Index,
			Suffix: apiKeyQuotaSuffix(target.Key),
		}
		if record, ok := records[target.Key]; ok {
			account.Disabled = true
			account.QuotaDisabled = record.QuotaDisabled
		}

		// The trim only applies to the outbound request: the stored disable
		// identity stays the configured string.
		trimmedKey := strings.TrimSpace(target.Key)
		data, err := fetch(ctx, ch, trimmedKey)
		if err != nil {
			obsID, obsAt := NewQuotaObservationVersion()
			account.ObservationID = obsID
			account.ObservedAt = obsAt
			if errors.Is(err, ErrInvalidCredentials) {
				deleteObservedAccountModelLimits(providerType, ch, trimmedKey)
			} else {
				recordObservedAccountModelLimits(providerType, ch, trimmedKey, "unknown", nil, obsID, obsAt)
			}
			failures++
			if firstErr == nil {
				firstErr = err
			}
			if firstTransientErr == nil && !errors.Is(err, ErrInvalidCredentials) {
				firstTransientErr = err
			}

			account.ErrorCode = APIKeyQuotaErrorCheckFailed
			account.Data = QuotaData{Status: "unknown", ProviderType: providerType}
			accounts = append(accounts, account)

			continue
		}

		data = NormalizeQuotaData(data)
		data.APIKeyQuotas = nil
		obsID, obsAt := NewQuotaObservationVersion()
		account.ObservationID = obsID
		account.ObservedAt = obsAt
		recordObservedAccountModelLimits(providerType, ch, trimmedKey, data.Status, data.Limits, obsID, obsAt)
		account.Data = data
		accounts = append(accounts, account)
	}

	aggregated := AggregateAPIKeyQuotas(providerType, accounts, now)
	if failures == len(accounts) {
		chosenErr := firstTransientErr
		if chosenErr == nil {
			chosenErr = firstErr
		}
		return aggregated, fmt.Errorf("%s quota check failed for all %d keys: %w", providerType, len(accounts), chosenErr)
	}

	return aggregated, nil
}

// AggregateAPIKeyQuotas folds per-key results into the channel payload: every
// account stays listed, while the channel capacity comes from locally enabled
// accounts only.
func AggregateAPIKeyQuotas(providerType string, accounts []APIKeyQuota, now time.Time) QuotaData {
	status := aggregateAPIKeyQuotaStatus(accounts)
	data := QuotaData{
		Status:       status,
		ProviderType: providerType,
		Ready:        IsReadyStatus(status),
		Limits:       aggregateAPIKeyQuotaLimits(providerType, accounts, now),
		Balances:     aggregateAPIKeyQuotaBalances(accounts),
		NextResetAt:  aggregateAPIKeyQuotaReset(accounts),
		APIKeyQuotas: accounts,
	}

	// A lone key keeps the provider fields it always published, so stored
	// single-account consumers and the provider detail branch keep working.
	if len(accounts) == 1 {
		data.RawData = lo.Assign(map[string]any{}, accounts[0].Data.RawData)
	}

	return NormalizeQuotaData(data)
}

// aggregateAPIKeyQuotaStatus derives the channel status from the serving keys:
// one ready key keeps the channel usable, an unreadable key makes it unknown
// only when no ready key remains, and a pool whose every alternative is
// exhausted or disabled locally is exhausted. normalizeQuotaDataAt reuses this,
// so the service's unconditional normalization cannot turn a
// exhausted-plus-unknown pool into exhausted.
func aggregateAPIKeyQuotaStatus(accounts []APIKeyQuota) string {
	best := ""
	hasUnknown := false

	for _, account := range accounts {
		if account.Disabled {
			continue
		}

		status := account.Data.Status
		if account.ErrorCode != "" || status == "" || status == "unknown" {
			hasUnknown = true
			continue
		}
		if !IsReadyStatus(status) {
			continue
		}
		if best == "" || normalizedQuotaStatusRank(status) > normalizedQuotaStatusRank(best) {
			best = status
		}
	}

	if best != "" {
		return best
	}
	if hasUnknown {
		return "unknown"
	}

	return "exhausted"
}

// aggregateAPIKeyQuotaLimits publishes the routing limits of the channel.
// A single key keeps the per-window shape it always had; several keys publish
// one binding limit each inside a shared availability group.
func aggregateAPIKeyQuotaLimits(providerType string, accounts []APIKeyQuota, now time.Time) []QuotaLimitStatus {
	if len(accounts) == 1 {
		if limits := accounts[0].Data.Limits; len(limits) > 0 {
			clones := make([]QuotaLimitStatus, len(limits))
			copy(clones, limits)

			return clones
		}
	}

	limits := make([]QuotaLimitStatus, 0, len(accounts))
	_, emitUnknown := apiKeyQuotaUnknownBindingProviders[providerType]
	var pendingWindowlessAccounts []QuotaLimitStatus

	for _, account := range accounts {
		if account.Disabled {
			continue
		}

		label := apiKeyQuotaLabel(account)
		if binding, ok := apiKeyBindingLimit(account, now); ok {
			binding.Account = label
			binding.AvailabilityGroup = apiKeyAccountsAvailabilityGroup
			limits = append(limits, binding)

			hasComplementaryBalance := false
			for _, extra := range account.Data.Limits {
				if !IsBalanceLimit(extra) || (len(extra.Models) == 0 && len(extra.ExcludeModels) == 0) {
					continue
				}
				hasComplementaryBalance = true
				cloned := extra
				cloned.PeriodCost = nil
				cloned.PeriodQuota = nil
				cloned.Models = slices.Clone(extra.Models)
				cloned.ExcludeModels = slices.Clone(extra.ExcludeModels)
				cloned.Account = label
				cloned.AvailabilityGroup = apiKeyAccountsAvailabilityGroup
				limits = append(limits, cloned)
			}
			// When a ready account's binding window only gates a model subset (such
			// as a subscription window on an account that also holds a positive
			// pay-as-you-go balance), publish its open capacity for the remaining
			// models so multi-key routing sees it.
			if len(binding.Models) > 0 && !hasComplementaryBalance && IsReadyStatus(account.Data.Status) {
				limits = append(limits, QuotaLimitStatus{
					Type:              QuotaLimitTypeToken,
					Status:            "available",
					UsageRatio:        0,
					Ready:             true,
					Window:            QuotaWindowCredits,
					AvailabilityGroup: apiKeyAccountsAvailabilityGroup,
					Account:           label,
					ExcludeModels:     slices.Clone(binding.Models),
				})
			}

			continue
		}

		if emitUnknown && account.ErrorCode != "" {
			limits = append(limits, QuotaLimitStatus{
				Type:              QuotaLimitTypeToken,
				Status:            "unknown",
				UsageRatio:        0,
				Ready:             false,
				Window:            QuotaWindowPrimary,
				AvailabilityGroup: apiKeyAccountsAvailabilityGroup,
				Account:           label,
			})

			continue
		}

		if emitUnknown && account.Data.Status == "unknown" {
			pendingWindowlessAccounts = append(pendingWindowlessAccounts, QuotaLimitStatus{
				Type:              QuotaLimitTypeToken,
				Status:            "unknown",
				UsageRatio:        0,
				Ready:             false,
				Window:            QuotaWindowPrimary,
				AvailabilityGroup: apiKeyAccountsAvailabilityGroup,
				Account:           label,
			})

			continue
		}

		if IsReadyStatus(account.Data.Status) {
			pendingWindowlessAccounts = append(pendingWindowlessAccounts, QuotaLimitStatus{
				Type:              QuotaLimitTypeToken,
				Status:            account.Data.Status,
				UsageRatio:        0,
				Ready:             true,
				Window:            QuotaWindowPrimary,
				AvailabilityGroup: apiKeyAccountsAvailabilityGroup,
				Account:           label,
			})
		}
	}

	// Only publish synthetic slots for windowless accounts (such as Codestral,
	// billing-restricted 403 keys, or pure AI Gateway Credits keys mixed with
	// Token Pass keys) when at least one sibling in the pool emitted a binding
	// or unknown limit. Pure windowless/balance pools keep empty limits.
	if len(limits) > 0 && len(pendingWindowlessAccounts) > 0 {
		limits = append(limits, pendingWindowlessAccounts...)
	}

	return limits
}

// apiKeyBindingLimit returns the window that limits one key most. Usage-log
// spend is recorded per channel, so the binding copy drops the money fields
// while keeping the period bounds ElapsedRatio needs for BACKPRESSURE.
func apiKeyBindingLimit(account APIKeyQuota, now time.Time) (QuotaLimitStatus, bool) {
	var (
		binding QuotaLimitStatus
		found   bool
	)

	for _, limit := range account.Data.Limits {
		if limit.Type != QuotaLimitTypeToken || IsBalanceLimit(limit) {
			continue
		}
		if !found || apiKeyBindingLimitOutranks(limit, binding, now) {
			binding = limit
			found = true
		}
	}
	if !found {
		return QuotaLimitStatus{}, false
	}

	binding.PeriodCost = nil
	binding.PeriodQuota = nil

	return binding, true
}

// apiKeyBindingLimitOutranks reports whether candidate limits the key more than
// current: an exhausted window first, then a window whose usage is ahead of its
// elapsed time, then the highest usage ratio. The original window order wins
// ties, which is what keeps the selection stable while ratios move.
func apiKeyBindingLimitOutranks(candidate, current QuotaLimitStatus, now time.Time) bool {
	candidateExhausted, candidatePressure := apiKeyBindingLimitFlags(candidate, now)
	currentExhausted, currentPressure := apiKeyBindingLimitFlags(current, now)

	if candidateExhausted != currentExhausted {
		return candidateExhausted
	}
	if candidatePressure != currentPressure {
		return candidatePressure
	}

	return candidate.UsageRatio > current.UsageRatio
}

func apiKeyBindingLimitFlags(limit QuotaLimitStatus, now time.Time) (exhausted, pressure bool) {
	if limit.Status == "exhausted" || limit.UsageRatio >= 1 {
		exhausted = true
	}
	if elapsed, ok := ElapsedRatio(limit, now); ok && limit.UsageRatio > elapsed {
		pressure = true
	}

	return exhausted, pressure
}

// aggregateAPIKeyQuotaBalances flattens the per-key money rows. Balances of
// different currencies or keys are never summed: each row keeps the account it
// belongs to so the UI can attribute it.
func aggregateAPIKeyQuotaBalances(accounts []APIKeyQuota) []QuotaBalance {
	if len(accounts) == 0 {
		return nil
	}

	labelAccounts := len(accounts) > 1
	balances := make([]QuotaBalance, 0, len(accounts))

	for _, account := range accounts {
		label := ""
		if labelAccounts {
			label = apiKeyQuotaLabel(account)
		}

		for _, balance := range account.Data.Balances {
			row := balance
			if label != "" {
				row.Account = label
			}

			balances = append(balances, row)
		}
	}

	if len(balances) == 0 {
		return nil
	}

	return balances
}

// aggregateAPIKeyQuotaReset reports the earliest provider reset among the
// serving keys. It is an observation, never an automatic re-enable deadline.
func aggregateAPIKeyQuotaReset(accounts []APIKeyQuota) *time.Time {
	var earliest *time.Time

	observe := func(candidate *time.Time) {
		if candidate == nil || candidate.IsZero() {
			return
		}
		if earliest == nil || candidate.Before(*earliest) {
			earliest = lo.ToPtr(*candidate)
		}
	}

	for _, account := range accounts {
		if account.Disabled {
			continue
		}

		observe(account.Data.NextResetAt)
		for _, limit := range account.Data.Limits {
			observe(limit.NextResetAt)
		}
	}

	return earliest
}

// apiKeyQuotaLabel builds the collision-free display label of one account. It
// never contains more than the four trailing characters of the key.
func apiKeyQuotaLabel(account APIKeyQuota) string {
	if account.Suffix == "" {
		return fmt.Sprintf("#%d", account.Index)
	}

	return fmt.Sprintf("#%d ****%s", account.Index, account.Suffix)
}

// apiKeyQuotaTargets enumerates the channel's API keys in their configured
// order, skipping blank entries and exact duplicates. Index keeps the ordinal
// of GetAllAPIKeys so a key keeps its number across checks.
func apiKeyQuotaTargets(ch *ent.Channel) []apiKeyQuotaTarget {
	candidates := ch.Credentials.GetAllAPIKeys()
	targets := make([]apiKeyQuotaTarget, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))

	for position, candidate := range candidates {
		if strings.TrimSpace(candidate) == "" {
			continue
		}
		if _, ok := seen[candidate]; ok {
			continue
		}

		seen[candidate] = struct{}{}
		targets = append(targets, apiKeyQuotaTarget{Key: candidate, Index: position + 1})
	}

	return targets
}

// activeDisabledKeys returns the active disable records of the channel, keyed
// by the configured key. Expired records disable nothing.
func activeDisabledKeys(ch *ent.Channel) map[string]objects.DisabledAPIKey {
	records := make(map[string]objects.DisabledAPIKey, len(ch.DisabledAPIKeys))

	for _, record := range ch.DisabledAPIKeys {
		if strings.TrimSpace(record.Key) == "" || record.IsExpired() {
			continue
		}

		records[record.Key] = record
	}

	return records
}

// APIKeyQuotaRef returns the SHA-256 hex digest identifying a configured API key.
func APIKeyQuotaRef(key string) string {
	return apiKeyQuotaRef(key)
}

// apiKeyQuotaRef is the stable, non-reversible identity of a key inside the
// payload: the full SHA-256 digest of the configured key.
func apiKeyQuotaRef(key string) string {
	digest := sha256.Sum256([]byte(key))

	return hex.EncodeToString(digest[:])
}

const (
	maxObservedAccountModelLimitEntries = 4096
	observedAccountModelLimitTTL        = 30 * time.Minute
)

// AccountModelLimitObservation captures one known per-key model-scoped quota
// observation together with the unique identity and timestamp assigned when the
// upstream response was observed. An empty Limits slice means the key was
// observed with no model-scoped restrictions.
type AccountModelLimitObservation struct {
	Limits        []QuotaLimitStatus
	ObservationID string
	ObservedAt    time.Time
	Unverified    bool
}

var (
	lastQuotaObservationUnixNano atomic.Int64
	observedAccountModelLimitsMu sync.RWMutex
	observedAccountModelLimits   = make(map[string]AccountModelLimitObservation)

	scopeBaseURLNormalizersMu sync.RWMutex
	scopeBaseURLNormalizers   = make(map[string]func(string) (string, error))
)

// RegisterChannelModelQuotaBaseURLNormalizer registers an optional provider
// base-URL canonicalizer for ChannelModelQuotaScope identities.
func RegisterChannelModelQuotaBaseURLNormalizer(providerType string, fn func(string) (string, error)) {
	if providerType == "" || fn == nil {
		return
	}
	scopeBaseURLNormalizersMu.Lock()
	scopeBaseURLNormalizers[providerType] = fn
	scopeBaseURLNormalizersMu.Unlock()
}

// NextObservationTime returns a strictly monotonically increasing wall-clock
// UTC timestamp within this process.
func NextObservationTime() time.Time {
	nowNano := time.Now().UnixNano()
	for {
		prev := lastQuotaObservationUnixNano.Load()
		next := nowNano
		if next <= prev {
			next = prev + 1
		}
		if lastQuotaObservationUnixNano.CompareAndSwap(prev, next) {
			return time.Unix(0, next).UTC()
		}
	}
}

// NewQuotaObservationVersion generates a globally unique observation ID paired
// with its observation timestamp once per upstream key poll, so caching,
// reconciliation, and persistence reuse the exact same version without
// regenerating processing timestamps or relying on cross-node clock sync.
func NewQuotaObservationVersion() (string, time.Time) {
	obsAt := NextObservationTime()
	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	obsID := strconv.FormatInt(obsAt.UnixNano(), 36) + "-" + hex.EncodeToString(nonce[:])
	return obsID, obsAt
}

// ClearObservedAccountModelLimitsForTest resets the process-local direct-checker
// observation cache so multi-instance tests in one Go binary do not share
// package-level state.
func ClearObservedAccountModelLimitsForTest() {
	observedAccountModelLimitsMu.Lock()
	observedAccountModelLimits = make(map[string]AccountModelLimitObservation)
	observedAccountModelLimitsMu.Unlock()
}

// ChannelModelQuotaScope returns a canonical SHA-256 identity binding a channel's
// provider, normalized gateway origin, channel ID, and configured model set so
// model-scoped quota caches never leak across channels with different model sets.
func ChannelModelQuotaScope(providerType string, ch *ent.Channel) string {
	if providerType == "" || ch == nil {
		return ""
	}
	normBase := strings.TrimRight(strings.TrimSpace(ch.BaseURL), "#/")
	scopeBaseURLNormalizersMu.RLock()
	normalizer := scopeBaseURLNormalizers[providerType]
	scopeBaseURLNormalizersMu.RUnlock()
	if normalizer != nil {
		if root, err := normalizer(ch.BaseURL); err == nil && root != "" {
			normBase = root
		}
	}

	models := make([]string, 0, len(ch.SupportedModels)+4)
	for _, raw := range ch.SupportedModels {
		if m := strings.ToLower(strings.TrimSpace(raw)); m != "" {
			models = append(models, m)
		}
	}
	if ch.Settings != nil {
		for _, mapping := range ch.Settings.ModelMappings {
			if m := strings.ToLower(strings.TrimSpace(mapping.To)); m != "" {
				models = append(models, m)
			}
		}
	}
	slices.Sort(models)
	models = slices.Compact(models)

	var b strings.Builder
	b.WriteString(providerType)
	b.WriteByte(0)
	b.WriteString(normBase)
	b.WriteByte(0)
	b.WriteString(strconv.Itoa(ch.ID))
	b.WriteByte(0)
	b.WriteString(strings.Join(models, ","))

	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func observedAccountModelLimitCacheKey(providerType string, ch *ent.Channel, apiKey string) string {
	trimmedKey := strings.TrimSpace(apiKey)
	scope := ChannelModelQuotaScope(providerType, ch)
	if scope == "" || trimmedKey == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(scope + "\x00" + trimmedKey))
	return hex.EncodeToString(digest[:])
}

// CloneModelScopedLimits extracts and deep-copies limits that carry per-model
// inclusions or exclusions.
func CloneModelScopedLimits(limits []QuotaLimitStatus) []QuotaLimitStatus {
	var out []QuotaLimitStatus
	for _, l := range limits {
		if len(l.Models) == 0 && len(l.ExcludeModels) == 0 {
			continue
		}
		cloned := l
		cloned.Models = slices.Clone(l.Models)
		cloned.ExcludeModels = slices.Clone(l.ExcludeModels)
		out = append(out, cloned)
	}
	return out
}

func recordObservedAccountModelLimits(
	providerType string,
	ch *ent.Channel,
	apiKey, status string,
	limits []QuotaLimitStatus,
	obsID string,
	obsAt time.Time,
) {
	cacheKey := observedAccountModelLimitCacheKey(providerType, ch, apiKey)
	if cacheKey == "" {
		return
	}
	if obsID == "" || obsAt.IsZero() {
		genID, genAt := NewQuotaObservationVersion()
		if obsID == "" {
			obsID = genID
		}
		if obsAt.IsZero() {
			obsAt = genAt
		}
	}
	unverified := status == "" || status == "unknown"
	var scoped []QuotaLimitStatus
	if !unverified {
		scoped = CloneModelScopedLimits(limits)
	}

	observedAccountModelLimitsMu.Lock()
	defer observedAccountModelLimitsMu.Unlock()

	if unverified {
		// Keep any previously confirmed model-eligibility snapshot across
		// transient unknown polls; only mark Unverified on cold start.
		if existing, ok := observedAccountModelLimits[cacheKey]; ok && !existing.Unverified {
			return
		}
	}

	if _, exists := observedAccountModelLimits[cacheKey]; !exists && len(observedAccountModelLimits) >= maxObservedAccountModelLimitEntries {
		var (
			oldestKey string
			oldestAt  time.Time
		)
		for k, v := range observedAccountModelLimits {
			if !v.ObservedAt.IsZero() && obsAt.Sub(v.ObservedAt) > observedAccountModelLimitTTL {
				delete(observedAccountModelLimits, k)
				continue
			}
			if oldestKey == "" || v.ObservedAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = v.ObservedAt
			}
		}
		if len(observedAccountModelLimits) >= maxObservedAccountModelLimitEntries && oldestKey != "" {
			delete(observedAccountModelLimits, oldestKey)
		}
	}

	observedAccountModelLimits[cacheKey] = AccountModelLimitObservation{
		Limits:        scoped,
		ObservationID: obsID,
		ObservedAt:    obsAt,
		Unverified:    unverified,
	}
}

func deleteObservedAccountModelLimits(providerType string, ch *ent.Channel, apiKey string) {
	cacheKey := observedAccountModelLimitCacheKey(providerType, ch, apiKey)
	if cacheKey == "" {
		return
	}
	observedAccountModelLimitsMu.Lock()
	delete(observedAccountModelLimits, cacheKey)
	observedAccountModelLimitsMu.Unlock()
}

// CachedAccountModelLimits returns the most recently observed model-scoped
// quota observation (including explicit zero-restriction observations) for an
// API key on the given channel configuration.
func CachedAccountModelLimits(providerType string, ch *ent.Channel, apiKey string) (AccountModelLimitObservation, bool) {
	cacheKey := observedAccountModelLimitCacheKey(providerType, ch, apiKey)
	if cacheKey == "" {
		return AccountModelLimitObservation{}, false
	}
	observedAccountModelLimitsMu.RLock()
	entry, ok := observedAccountModelLimits[cacheKey]
	observedAccountModelLimitsMu.RUnlock()
	if !ok {
		return AccountModelLimitObservation{}, false
	}
	if !entry.ObservedAt.IsZero() && time.Since(entry.ObservedAt) > observedAccountModelLimitTTL {
		return AccountModelLimitObservation{}, false
	}
	return AccountModelLimitObservation{
		Limits:        CloneModelScopedLimits(entry.Limits),
		ObservationID: entry.ObservationID,
		ObservedAt:    entry.ObservedAt,
		Unverified:    entry.Unverified,
	}, true
}

// apiKeyQuotaSuffix is the trailing fragment the channel UI masks keys with. A
// key short enough to be recognizable on its own gets no suffix at all.
func apiKeyQuotaSuffix(key string) string {
	runes := []rune(key)
	if len(runes) <= 4 {
		return ""
	}

	return string(runes[len(runes)-4:])
}
