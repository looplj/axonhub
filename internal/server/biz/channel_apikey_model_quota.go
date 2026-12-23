// 职责: 在渠道快照构建、正常缓存刷新与密钥选择阶段执行逐 API key 的模型级配额资格判定与因果版本仲裁。
// 关联文件:
//   internal/server/biz/channel.go
//   internal/server/biz/channel_llm.go
//   internal/server/biz/channel_apikey_quota.go
//   internal/server/biz/provider_quota.go
//   internal/server/biz/provider_quota/apikey_quota.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   模型级配额快照必须冻结在当前 *Channel 快照的 cachedEnabledAPIKeys 上，严禁跨快照读取密钥。
//   单次上游观测仅在采集完成时分配一次 ObservationID 与 ObservedAt；数据库行提取严格按 逐密钥观测时间 -> _observed_at -> 旧数据 UpdatedAt 回退，严禁与 UpdatedAt 取最大值。
//   跨实例刷新通知必须在 ProviderQuotaStatus 成功落库后由 OnQuotaStatusPersisted 触发，且正常 reloadEnabledChannels 通过比对服务中快照的有效资格摘要实现通知丢失后的最终一致收敛。

package biz

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcontext"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/looplj/axonhub/llm/auth"
)

type reconciledKeyModelObservation struct {
	Limits           []provider_quota.QuotaLimitStatus
	ObservationID    string
	ObservedAt       time.Time
	ObservationToken string
	BaseEdgeToken    string
	FromLoadedDBEdge bool
	Unverified       bool
}

type edgeKeyModelObservation struct {
	Limits            []provider_quota.QuotaLimitStatus
	ObservationID     string
	ObservedAt        time.Time
	ObservationToken  string
	SyntheticExplicit bool
	Unverified        bool
}

type channelQuotaKeyModelState struct {
	scopeSig                 string
	collectingDisabled       bool
	collectingAt             time.Time
	pendingPostSaveBroadcast bool
	byRef                    map[string]reconciledKeyModelObservation
}

func (svc *ChannelService) getQuotaKeyModelState(channelID int) (channelQuotaKeyModelState, bool) {
	if svc == nil || channelID == 0 {
		return channelQuotaKeyModelState{}, false
	}
	svc.quotaKeyModelLimitsLock.RLock()
	st, ok := svc.quotaKeyModelLimits[channelID]
	svc.quotaKeyModelLimitsLock.RUnlock()
	return st, ok
}

func (svc *ChannelService) forgetQuotaKeyModelLimits(channelID int) {
	if svc == nil || channelID == 0 {
		return
	}
	svc.quotaKeyModelLimitsLock.Lock()
	delete(svc.quotaKeyModelLimits, channelID)
	svc.quotaKeyModelLimitsLock.Unlock()
}

func (svc *ChannelService) clearPendingQuotaModelBroadcast(channelID int) {
	if svc == nil || channelID == 0 {
		return
	}
	svc.quotaKeyModelLimitsLock.Lock()
	if st, ok := svc.quotaKeyModelLimits[channelID]; ok && st.pendingPostSaveBroadcast {
		st.pendingPostSaveBroadcast = false
		svc.quotaKeyModelLimits[channelID] = st
	}
	svc.quotaKeyModelLimitsLock.Unlock()
}

func (svc *ChannelService) updateChannelQuotaKeyModelLimits(
	ch *ent.Channel,
	accounts []provider_quota.APIKeyQuota,
	collecting bool,
) bool {
	return svc.updateChannelQuotaKeyModelLimitsWithSource(ch, accounts, collecting, ch != nil && ch.Edges.ProviderQuotaStatus != nil)
}

func (svc *ChannelService) updateChannelQuotaKeyModelLimitsWithSource(
	ch *ent.Channel,
	accounts []provider_quota.APIKeyQuota,
	collecting bool,
	fromLoadedDBEdge bool,
) bool {
	if svc == nil || ch == nil || ch.ID == 0 {
		return false
	}
	providerType, ok := quotaKeyProviderType(ch)
	if !ok {
		return false
	}
	scopeSig := provider_quota.ChannelModelQuotaScope(providerType, ch)

	var preEdgeByRef map[string]edgeKeyModelObservation
	if ch.Edges.ProviderQuotaStatus != nil && ch.Edges.ProviderQuotaStatus.ProviderType.String() == providerType {
		preEdgeByRef, _ = extractAccountModelObservationsFromEdge(ch.Edges.ProviderQuotaStatus, providerType)
	}

	svc.quotaKeyModelLimitsLock.Lock()
	defer svc.quotaKeyModelLimitsLock.Unlock()

	if svc.quotaKeyModelLimits == nil {
		svc.quotaKeyModelLimits = make(map[int]channelQuotaKeyModelState)
	}

	prev, hadPrev := svc.quotaKeyModelLimits[ch.ID]

	if !collecting {
		next := channelQuotaKeyModelState{
			scopeSig:           scopeSig,
			collectingDisabled: true,
			collectingAt:       provider_quota.NextObservationTime(),
		}
		changed := !hadPrev || !quotaKeyModelEligibilityEqual(prev, next)
		next.pendingPostSaveBroadcast = prev.pendingPostSaveBroadcast || changed
		svc.quotaKeyModelLimits[ch.ID] = next
		return changed
	}

	if accounts == nil {
		return false
	}

	var fallbackObsID string
	var fallbackObsAt time.Time

	nextByRef := make(map[string]reconciledKeyModelObservation, len(accounts)*2)
	for _, acc := range accounts {
		rawRef := acc.Ref
		if rawRef == "" {
			rawRef = provider_quota.APIKeyQuotaRef(acc.Key)
		}
		trimmedRef := provider_quota.APIKeyQuotaRef(strings.TrimSpace(acc.Key))

		baseEdgeToken := ""
		edgeObs, hasPreEdge := lookupEdgeObservationByRef(preEdgeByRef, rawRef, trimmedRef)
		if hasPreEdge {
			baseEdgeToken = edgeObs.ObservationToken
		}

		unknown := acc.ErrorCode != "" || acc.Data.Status == "" || acc.Data.Status == "unknown"
		if unknown {
			carried := reconcileUnknownAccountModelObservation(
				acc,
				prev,
				hadPrev,
				scopeSig,
				rawRef,
				trimmedRef,
				baseEdgeToken,
				edgeObs,
				hasPreEdge,
				fromLoadedDBEdge,
				&fallbackObsID,
				&fallbackObsAt,
			)
			nextByRef[rawRef] = carried
			nextByRef[trimmedRef] = carried
			continue
		}

		obsID, obsAt := ensureAccountObservationVersion(acc.ObservationID, acc.ObservedAt, &fallbackObsID, &fallbackObsAt)
		scoped := provider_quota.CloneModelScopedLimits(acc.Data.Limits)
		token := buildObservationToken(obsID, obsAt, true, scoped, false)
		obs := reconciledKeyModelObservation{
			Limits:           scoped,
			ObservationID:    obsID,
			ObservedAt:       obsAt,
			ObservationToken: token,
			BaseEdgeToken:    baseEdgeToken,
			FromLoadedDBEdge: fromLoadedDBEdge,
		}
		nextByRef[rawRef] = obs
		nextByRef[trimmedRef] = obs
	}

	next := channelQuotaKeyModelState{
		scopeSig:           scopeSig,
		collectingDisabled: false,
		byRef:              nextByRef,
	}
	eligibilityChanged := !hadPrev || !quotaKeyModelEligibilityEqual(prev, next)
	next.pendingPostSaveBroadcast = prev.pendingPostSaveBroadcast || eligibilityChanged
	svc.quotaKeyModelLimits[ch.ID] = next
	return eligibilityChanged
}

func ensureAccountObservationVersion(
	obsID string,
	obsAt time.Time,
	fallbackObsID *string,
	fallbackObsAt *time.Time,
) (string, time.Time) {
	if obsID != "" && !obsAt.IsZero() {
		return obsID, obsAt
	}
	if *fallbackObsID == "" {
		*fallbackObsID, *fallbackObsAt = provider_quota.NewQuotaObservationVersion()
	}
	if obsID == "" {
		obsID = *fallbackObsID
	}
	if obsAt.IsZero() {
		obsAt = *fallbackObsAt
	}
	return obsID, obsAt
}

func reconcileUnknownAccountModelObservation(
	acc provider_quota.APIKeyQuota,
	prev channelQuotaKeyModelState,
	hadPrev bool,
	scopeSig, rawRef, trimmedRef, baseEdgeToken string,
	edgeObs edgeKeyModelObservation,
	hasPreEdge, fromLoadedDBEdge bool,
	fallbackObsID *string,
	fallbackObsAt *time.Time,
) reconciledKeyModelObservation {
	var existing reconciledKeyModelObservation
	hasExisting := false
	if hadPrev && !prev.collectingDisabled && prev.scopeSig == scopeSig {
		existing, hasExisting = lookupReconciledObservationByRef(prev.byRef, rawRef, trimmedRef)
	}
	hasConfirmedPreEdge := hasPreEdge && !edgeObs.Unverified
	hasConfirmedExisting := hasExisting && !existing.Unverified
	edgeSupersededExisting := hasConfirmedPreEdge && hasConfirmedExisting &&
		edgeObs.ObservationToken != existing.ObservationToken &&
		((existing.FromLoadedDBEdge && edgeObs.ObservationToken != existing.BaseEdgeToken) ||
			(!existing.FromLoadedDBEdge && (edgeObs.SyntheticExplicit || (!edgeObs.ObservedAt.IsZero() && edgeObs.ObservedAt.After(existing.ObservedAt)))))

	switch {
	case fromLoadedDBEdge && hasConfirmedPreEdge && (!hasConfirmedExisting || edgeSupersededExisting):
		return reconciledKeyModelObservation{
			Limits:           provider_quota.CloneModelScopedLimits(edgeObs.Limits),
			ObservationID:    edgeObs.ObservationID,
			ObservedAt:       edgeObs.ObservedAt,
			ObservationToken: edgeObs.ObservationToken,
			BaseEdgeToken:    edgeObs.ObservationToken,
			FromLoadedDBEdge: true,
		}
	case hasConfirmedExisting:
		cloned := existing
		cloned.Limits = provider_quota.CloneModelScopedLimits(existing.Limits)
		if existing.ObservationToken == baseEdgeToken && baseEdgeToken != "" {
			cloned.BaseEdgeToken = baseEdgeToken
			cloned.FromLoadedDBEdge = true
		}
		return cloned
	default:
		obsID, obsAt := ensureAccountObservationVersion(acc.ObservationID, acc.ObservedAt, fallbackObsID, fallbackObsAt)
		return reconciledKeyModelObservation{
			ObservationID:    obsID,
			ObservedAt:       obsAt,
			ObservationToken: buildObservationToken(obsID, obsAt, true, nil, true),
			BaseEdgeToken:    baseEdgeToken,
			FromLoadedDBEdge: fromLoadedDBEdge,
			Unverified:       true,
		}
	}
}

// advanceKeyModelBaseToken records that the database ProviderQuotaStatus row has
// caught up to memToken, so a subsequent return to an earlier state by another
// writer is still recognized as a new DB transition. Uses copy-on-write on byRef
// so concurrent lock-free readers holding a previous map snapshot never race.
func (svc *ChannelService) advanceKeyModelBaseToken(channelID int, scopeSig, rawRef, trimmedRef, memToken string) {
	if svc == nil || channelID == 0 || memToken == "" {
		return
	}
	svc.quotaKeyModelLimitsLock.Lock()
	defer svc.quotaKeyModelLimitsLock.Unlock()

	st, ok := svc.quotaKeyModelLimits[channelID]
	if !ok || st.scopeSig != scopeSig || len(st.byRef) == 0 {
		return
	}
	entry, exists := lookupReconciledObservationByRef(st.byRef, rawRef, trimmedRef)
	if !exists || entry.ObservationToken != memToken || (entry.BaseEdgeToken == memToken && entry.FromLoadedDBEdge) {
		return
	}
	entry.BaseEdgeToken = memToken
	entry.FromLoadedDBEdge = true
	clonedByRef := maps.Clone(st.byRef)
	clonedByRef[rawRef] = entry
	clonedByRef[trimmedRef] = entry
	st.byRef = clonedByRef
	svc.quotaKeyModelLimits[channelID] = st
}

// adoptEdgeModelObservation synchronizes the in-memory reconciled entry when a
// newer database ProviderQuotaStatus observation supersedes local memory, using
// copy-on-write on byRef for lock-free reader safety.
func (svc *ChannelService) adoptEdgeModelObservation(
	channelID int,
	scopeSig, rawRef, trimmedRef, expectedMemToken string,
	edgeObs edgeKeyModelObservation,
) {
	if svc == nil || channelID == 0 || edgeObs.ObservationToken == "" {
		return
	}
	svc.quotaKeyModelLimitsLock.Lock()
	defer svc.quotaKeyModelLimitsLock.Unlock()

	st, ok := svc.quotaKeyModelLimits[channelID]
	if !ok || st.collectingDisabled || st.scopeSig != scopeSig || len(st.byRef) == 0 {
		return
	}
	cur, exists := lookupReconciledObservationByRef(st.byRef, rawRef, trimmedRef)
	if !exists || cur.ObservationToken != expectedMemToken {
		return
	}
	adopted := reconciledKeyModelObservation{
		Limits:           provider_quota.CloneModelScopedLimits(edgeObs.Limits),
		ObservationID:    edgeObs.ObservationID,
		ObservedAt:       edgeObs.ObservedAt,
		ObservationToken: edgeObs.ObservationToken,
		BaseEdgeToken:    edgeObs.ObservationToken,
		FromLoadedDBEdge: true,
		Unverified:       edgeObs.Unverified,
	}
	clonedByRef := maps.Clone(st.byRef)
	clonedByRef[rawRef] = adopted
	clonedByRef[trimmedRef] = adopted
	st.byRef = clonedByRef
	svc.quotaKeyModelLimits[channelID] = st
}

// OnQuotaStatusPersisted runs strictly after ProviderQuotaStatus has been
// committed to the database. When per-key model eligibility changed during the
// preceding reconciliation, it reloads the local serving cache against the
// committed DB row and broadcasts the refresh event to peer instances.
func (svc *ChannelService) OnQuotaStatusPersisted(ctx context.Context, channelID int) {
	if svc == nil || channelID == 0 {
		return
	}
	svc.quotaKeyModelLimitsLock.Lock()
	st, ok := svc.quotaKeyModelLimits[channelID]
	shouldBroadcast := ok && st.pendingPostSaveBroadcast
	if shouldBroadcast {
		st.pendingPostSaveBroadcast = false
		svc.quotaKeyModelLimits[channelID] = st
	}
	svc.quotaKeyModelLimitsLock.Unlock()

	if !shouldBroadcast {
		return
	}
	svc.reloadLocalChannelsAfterQuotaModelChange(ctx, channelID)
	svc.asyncReloadChannels()
}

// OnQuotaStatusConflict runs when ProviderQuotaService rejects a stale quota
// write at the database CAS boundary. It clears any pending post-save broadcast,
// replaces unpersisted in-memory per-key model eligibility with the authoritative
// ProviderQuotaStatus row currently committed in the database, and refreshes
// only the local serving cache without broadcasting stale state to peers.
func (svc *ChannelService) OnQuotaStatusConflict(ctx context.Context, channelID int) {
	if svc == nil || channelID == 0 {
		return
	}

	freshCh, err := svc.entFromContext(ctx).Channel.Query().
		Where(channel.IDEQ(channelID)).
		WithProviderQuotaStatus().
		Only(ctx)

	svc.quotaKeyModelLimitsLock.Lock()
	if err == nil && freshCh != nil {
		if pt, ok := quotaKeyProviderType(freshCh); ok &&
			freshCh.Edges.ProviderQuotaStatus != nil &&
			freshCh.Edges.ProviderQuotaStatus.ProviderType.String() == pt {
			edgeByRef, _ := extractAccountModelObservationsFromEdge(freshCh.Edges.ProviderQuotaStatus, pt)
			var syncedByRef map[string]reconciledKeyModelObservation
			if len(edgeByRef) > 0 {
				syncedByRef = make(map[string]reconciledKeyModelObservation, len(edgeByRef))
				for ref, obs := range edgeByRef {
					syncedByRef[ref] = reconciledKeyModelObservation{
						Limits:           provider_quota.CloneModelScopedLimits(obs.Limits),
						ObservationID:    obs.ObservationID,
						ObservedAt:       obs.ObservedAt,
						ObservationToken: obs.ObservationToken,
						BaseEdgeToken:    obs.ObservationToken,
						FromLoadedDBEdge: true,
						Unverified:       obs.Unverified,
					}
				}
			}
			if svc.quotaKeyModelLimits == nil {
				svc.quotaKeyModelLimits = make(map[int]channelQuotaKeyModelState)
			}
			svc.quotaKeyModelLimits[channelID] = channelQuotaKeyModelState{
				scopeSig:                 provider_quota.ChannelModelQuotaScope(pt, freshCh),
				collectingDisabled:       false,
				pendingPostSaveBroadcast: false,
				byRef:                    syncedByRef,
			}
		} else {
			delete(svc.quotaKeyModelLimits, channelID)
		}
	} else {
		delete(svc.quotaKeyModelLimits, channelID)
	}
	svc.quotaKeyModelLimitsLock.Unlock()

	svc.reloadLocalChannelsAfterQuotaModelChange(ctx, channelID)
}

func (svc *ChannelService) reloadLocalChannelsAfterQuotaModelChange(ctx context.Context, channelID int) {
	if svc == nil || svc.enabledChannelsCache == nil {
		return
	}
	reloadCtx, cancel := xcontext.DetachWithTimeout(ctx, 10*time.Second)
	defer cancel()

	if err := svc.enabledChannelsCache.Load(reloadCtx, true); err != nil {
		log.Warn(ctx, "Failed to synchronously reload channels after model quota update",
			log.Int("channel_id", channelID),
			log.Cause(err),
		)
	}
}

func isLimitExhaustedForKeySelection(l provider_quota.QuotaLimitStatus) bool {
	return l.Status == "exhausted" || l.UsageRatio >= 1
}

func buildObservationToken(obsID string, obsAt time.Time, hasExplicitObsTime bool, scoped []provider_quota.QuotaLimitStatus, unverified bool) string {
	digest := limitsEligibilityDigest(scoped, unverified)
	if obsID != "" {
		return "id:" + obsID + ":" + digest
	}
	if hasExplicitObsTime && !obsAt.IsZero() {
		return "ts:" + obsAt.UTC().Format(time.RFC3339Nano) + ":" + digest
	}
	return "raw:" + digest
}

func limitsEligibilityDigest(limits []provider_quota.QuotaLimitStatus, unverified bool) string {
	if unverified {
		return "unverified"
	}
	effective := effectiveEligibilityLimits(limits)
	if len(effective) == 0 {
		return "open"
	}
	var b strings.Builder
	for _, l := range effective {
		b.WriteString(string(l.Type))
		b.WriteByte('|')
		b.WriteString(strconv.FormatBool(isLimitExhaustedForKeySelection(l)))
		b.WriteByte('|')
		b.WriteString(l.AvailabilityGroup)
		b.WriteByte('|')
		b.WriteString(strings.Join(l.Models, ","))
		b.WriteByte('|')
		b.WriteString(strings.Join(l.ExcludeModels, ","))
		b.WriteByte(';')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

// quotaKeyModelEligibilityEqual compares only the properties that affect per-key
// model eligibility (exhaustion state, limit type, availability group, and model
// inclusion/exclusion sets), ignoring sub-exhaustion UsageRatio movements so
// routine usage ticks do not force a full enabled-channels cache rebuild.
func quotaKeyModelEligibilityEqual(a, b channelQuotaKeyModelState) bool {
	if a.collectingDisabled != b.collectingDisabled || a.scopeSig != b.scopeSig {
		return false
	}
	if a.collectingDisabled {
		return true
	}

	refs := make(map[string]struct{}, len(a.byRef)+len(b.byRef))
	for ref := range a.byRef {
		refs[ref] = struct{}{}
	}
	for ref := range b.byRef {
		refs[ref] = struct{}{}
	}

	for ref := range refs {
		obsA := a.byRef[ref]
		obsB := b.byRef[ref]
		if obsA.Unverified != obsB.Unverified || !effectiveLimitsSliceEqual(obsA.Limits, obsB.Limits) {
			return false
		}
	}
	return true
}

func channelKeyModelEligibilityMapsEqual(
	a, b map[string][]provider_quota.QuotaLimitStatus,
) bool {
	keys := make(map[string]struct{}, len(a)+len(b))
	for k := range a {
		keys[k] = struct{}{}
	}
	for k := range b {
		keys[k] = struct{}{}
	}
	for k := range keys {
		if !effectiveLimitsSliceEqual(a[k], b[k]) {
			return false
		}
	}
	return true
}

func effectiveLimitsSliceEqual(rawA, rawB []provider_quota.QuotaLimitStatus) bool {
	limitsA := effectiveEligibilityLimits(rawA)
	limitsB := effectiveEligibilityLimits(rawB)
	if len(limitsA) != len(limitsB) {
		return false
	}
	for i := range limitsA {
		la, lb := limitsA[i], limitsB[i]
		if la.Type != lb.Type ||
			isLimitExhaustedForKeySelection(la) != isLimitExhaustedForKeySelection(lb) ||
			la.AvailabilityGroup != lb.AvailabilityGroup ||
			!slices.Equal(la.Models, lb.Models) ||
			!slices.Equal(la.ExcludeModels, lb.ExcludeModels) {
			return false
		}
	}
	return true
}

func effectiveEligibilityLimits(limits []provider_quota.QuotaLimitStatus) []provider_quota.QuotaLimitStatus {
	if !slices.ContainsFunc(limits, isLimitExhaustedForKeySelection) {
		// When zero model-scoped limits are exhausted, every model is eligible
		// regardless of non-exhausted window counts or usage ratios.
		return nil
	}
	return limits
}

// hasServingModelQuotaEligibilityDrift checks during normal (non-forced)
// reloadEnabledChannels ticks whether any currently served per-key quota channel
// has drifted from the persisted ProviderQuotaStatus model eligibility in the
// database, allowing peer instances to converge even if a pub/sub notification
// was dropped or arrived before the DB write committed.
func (svc *ChannelService) hasServingModelQuotaEligibilityDrift(
	ctx context.Context,
	current []*Channel,
) (bool, error) {
	if svc == nil || len(current) == 0 {
		return false, nil
	}

	var quotaChannels []*Channel
	var channelIDs []int
	for _, ch := range current {
		if ch == nil || ch.Channel == nil || ch.ID == 0 {
			continue
		}
		pt, ok := quotaKeyProviderType(ch.Channel)
		if !ok || !svc.quotaModelFilteringEnabled(ch.Channel, pt) {
			if len(ch.cachedKeyModelLimits) > 0 || len(ch.cachedUnverifiedQuotaKeys) > 0 {
				return true, nil
			}
			continue
		}
		quotaChannels = append(quotaChannels, ch)
		channelIDs = append(channelIDs, ch.ID)
	}
	if len(quotaChannels) == 0 {
		return false, nil
	}

	rows, err := svc.entFromContext(ctx).ProviderQuotaStatus.Query().
		Where(providerquotastatus.ChannelIDIn(channelIDs...)).
		All(ctx)
	if err != nil {
		return false, err
	}
	statusByChannelID := make(map[int]*ent.ProviderQuotaStatus, len(rows))
	for _, row := range rows {
		statusByChannelID[row.ChannelID] = row
	}

	for _, curCh := range quotaChannels {
		entCopy := *curCh.Channel
		entCopy.Edges.ProviderQuotaStatus = statusByChannelID[curCh.ID]
		nextLimits, nextUnverified := computeChannelKeyModelLimits(svc, &entCopy, curCh.cachedEnabledAPIKeys)
		if !channelKeyModelEligibilityMapsEqual(curCh.cachedKeyModelLimits, nextLimits) ||
			!maps.Equal(curCh.cachedUnverifiedQuotaKeys, nextUnverified) {
			return true, nil
		}
	}
	return false, nil
}

func (svc *ChannelService) quotaModelFilteringEnabled(c *ent.Channel, providerType string) bool {
	if c == nil {
		return false
	}
	if c.Settings != nil && c.Settings.QuotaRoutingMode == objects.QuotaRoutingModeIgnoreQuota {
		return false
	}
	if svc == nil || svc.SystemService == nil {
		return true
	}
	ctx := context.Background()
	enabled, err := svc.SystemService.IsProviderQuotaCollectionEnabled(ctx, providerType)
	if err == nil && !enabled {
		return false
	}
	mode := svc.SystemService.QuotaRoutingSettingsOrDefault(ctx).DefaultMode
	if c.Settings != nil && c.Settings.QuotaRoutingMode != "" {
		mode = c.Settings.QuotaRoutingMode
	}
	return mode != objects.QuotaRoutingModeIgnoreQuota
}

func populateChannelKeyModelLimits(svc *ChannelService, c *ent.Channel, ch *Channel) {
	if c == nil || ch == nil {
		return
	}
	ch.cachedKeyModelLimits, ch.cachedUnverifiedQuotaKeys = computeChannelKeyModelLimits(svc, c, ch.cachedEnabledAPIKeys)
}

func computeChannelKeyModelLimits(
	svc *ChannelService,
	c *ent.Channel,
	enabled []string,
) (map[string][]provider_quota.QuotaLimitStatus, map[string]struct{}) {
	if c == nil || len(enabled) == 0 {
		return nil, nil
	}
	providerType, ok := quotaKeyProviderType(c)
	if !ok || !svc.quotaModelFilteringEnabled(c, providerType) {
		return nil, nil
	}

	currentScopeSig := provider_quota.ChannelModelQuotaScope(providerType, c)

	var (
		memState    channelQuotaKeyModelState
		hasMemState bool
	)
	if st, found := svc.getQuotaKeyModelState(c.ID); found && st.scopeSig == currentScopeSig {
		memState = st
		hasMemState = true
	}

	edgeStatus := c.Edges.ProviderQuotaStatus
	if edgeStatus == nil && svc != nil && svc.db != nil && c.ID != 0 {
		if _, edgeErr := c.Edges.ProviderQuotaStatusOrErr(); ent.IsNotLoaded(edgeErr) {
			if dbEdge, dbErr := svc.db.ProviderQuotaStatus.Query().
				Where(providerquotastatus.ChannelIDEQ(c.ID)).
				Only(context.Background()); dbErr == nil {
				edgeStatus = dbEdge
			}
		}
	}

	edgeByRef, edgeWipedByError := extractAccountModelObservationsFromEdge(edgeStatus, providerType)

	var (
		frozen         map[string][]provider_quota.QuotaLimitStatus
		unverifiedKeys map[string]struct{}
		confirmedCount int
	)
	for _, key := range enabled {
		chosenLimits, chosenUnverified, hasChosen := selectKeyModelObservation(
			svc,
			c,
			providerType,
			currentScopeSig,
			key,
			memState,
			hasMemState,
			edgeStatus,
			edgeByRef,
			edgeWipedByError,
		)
		if !hasChosen {
			continue
		}
		if chosenUnverified {
			if unverifiedKeys == nil {
				unverifiedKeys = make(map[string]struct{}, len(enabled))
			}
			unverifiedKeys[key] = struct{}{}
			continue
		}
		confirmedCount++
		if len(chosenLimits) > 0 {
			if frozen == nil {
				frozen = make(map[string][]provider_quota.QuotaLimitStatus, len(enabled))
			}
			frozen[key] = provider_quota.CloneModelScopedLimits(chosenLimits)
		}
	}

	if confirmedCount == 0 {
		unverifiedKeys = nil
	}
	return frozen, unverifiedKeys
}

func selectKeyModelObservation(
	svc *ChannelService,
	c *ent.Channel,
	providerType, currentScopeSig, key string,
	memState channelQuotaKeyModelState,
	hasMemState bool,
	edgeStatus *ent.ProviderQuotaStatus,
	edgeByRef map[string]edgeKeyModelObservation,
	edgeWipedByError bool,
) ([]provider_quota.QuotaLimitStatus, bool, bool) {
	rawRef := provider_quota.APIKeyQuotaRef(key)
	trimmedRef := provider_quota.APIKeyQuotaRef(strings.TrimSpace(key))

	memObs, hasMemObs := lookupReconciledObservationByRef(memState.byRef, rawRef, trimmedRef)
	if hasMemState && memState.collectingDisabled {
		hasMemObs = false
	}
	edgeObs, hasEdgeObs := lookupEdgeObservationByRef(edgeByRef, rawRef, trimmedRef)

	switch {
	case hasMemObs && hasEdgeObs:
		if edgeObs.ObservationToken == memObs.ObservationToken {
			svc.advanceKeyModelBaseToken(c.ID, currentScopeSig, rawRef, trimmedRef, memObs.ObservationToken)
			return edgeObs.Limits, edgeObs.Unverified, true
		}
		if memObs.FromLoadedDBEdge {
			if edgeObs.ObservationToken == memObs.BaseEdgeToken {
				// DB still holds the pre-reconcile observation (even if
				// NextCheckAt or error backoff bumped edge.UpdatedAt).
				return memObs.Limits, memObs.Unverified, true
			}
			// Another writer committed a new observation to DB after
			// BaseEdgeToken; adopt DB regardless of cross-node clock skew.
			svc.adoptEdgeModelObservation(c.ID, currentScopeSig, rawRef, trimmedRef, memObs.ObservationToken, edgeObs)
			return edgeObs.Limits, edgeObs.Unverified, true
		}
		if edgeObs.SyntheticExplicit || (!edgeObs.ObservedAt.IsZero() && edgeObs.ObservedAt.After(memObs.ObservedAt)) {
			svc.adoptEdgeModelObservation(c.ID, currentScopeSig, rawRef, trimmedRef, memObs.ObservationToken, edgeObs)
			return edgeObs.Limits, edgeObs.Unverified, true
		}
		return memObs.Limits, memObs.Unverified, true

	case hasEdgeObs:
		if !hasMemState || !memState.collectingDisabled || edgeObs.SyntheticExplicit || edgeObs.ObservedAt.After(memState.collectingAt) {
			return edgeObs.Limits, edgeObs.Unverified, true
		}
		return nil, false, false

	case hasMemObs:
		if !edgeWipedByError || !memObs.FromLoadedDBEdge || memObs.BaseEdgeToken == "" {
			return memObs.Limits, memObs.Unverified, true
		}
		return nil, false, false

	case !hasMemState && edgeStatus == nil:
		// Fallback strictly for edge-less, unreconciled unit-test Channel
		// structs built directly after CheckQuota. Never consulted when a
		// service memory state or persisted DB edge exists.
		if directObs, ok := provider_quota.CachedAccountModelLimits(providerType, c, key); ok {
			return directObs.Limits, directObs.Unverified, true
		}
		return nil, false, false

	default:
		return nil, false, false
	}
}

func lookupReconciledObservationByRef(
	byRef map[string]reconciledKeyModelObservation,
	rawRef, trimmedRef string,
) (reconciledKeyModelObservation, bool) {
	if len(byRef) == 0 {
		return reconciledKeyModelObservation{}, false
	}
	if obs, ok := byRef[rawRef]; ok {
		return obs, true
	}
	if trimmedRef != rawRef {
		if obs, ok := byRef[trimmedRef]; ok {
			return obs, true
		}
	}
	return reconciledKeyModelObservation{}, false
}

func lookupEdgeObservationByRef(
	byRef map[string]edgeKeyModelObservation,
	rawRef, trimmedRef string,
) (edgeKeyModelObservation, bool) {
	if len(byRef) == 0 {
		return edgeKeyModelObservation{}, false
	}
	if obs, ok := byRef[rawRef]; ok {
		return obs, true
	}
	if trimmedRef != rawRef {
		if obs, ok := byRef[trimmedRef]; ok {
			return obs, true
		}
	}
	return edgeKeyModelObservation{}, false
}

// extractAccountModelObservationsFromEdge decodes per-key model observations
// from ProviderQuotaStatus using strict timestamp fallback priority:
//  1. Per-key row `observedAt` (or carried `carriedModelEligibility.observedAt`)
//  2. Top-level `QuotaData["_observed_at"]`
//  3. Legacy fallback to `edge.UpdatedAt` ONLY when no observation timestamp exists.
//
// `edge.UpdatedAt` is never combined via max(), so metadata-only updates such as
// `NextCheckAt` or `error_count` cannot inflate an old observation's version.
func extractAccountModelObservationsFromEdge(
	edge *ent.ProviderQuotaStatus,
	providerType string,
) (map[string]edgeKeyModelObservation, bool) {
	if edge == nil || edge.ProviderType.String() != providerType || len(edge.QuotaData) == 0 {
		return nil, false
	}
	out, wipedByError := extractAccountModelObservationsMap(edge.QuotaData, edge.UpdatedAt)
	return out, wipedByError
}

func extractAccountModelObservationsMap(
	quotaData map[string]any,
	legacyFallbackUpdatedAt time.Time,
) (map[string]edgeKeyModelObservation, bool) {
	if len(quotaData) == 0 {
		return nil, false
	}

	var topObservedAt time.Time
	hasTopObservedAt := false
	if rawTop, ok := quotaData["_observed_at"].(string); ok && rawTop != "" {
		if parsed, err := parseQuotaTimestamp(rawTop); err == nil {
			topObservedAt = parsed
			hasTopObservedAt = true
		}
	}

	rawAccounts, ok := quotaData["_api_key_quotas"]
	if !ok {
		_, hasErrCode := quotaData["error_code"]
		return nil, hasErrCode
	}
	rows := coerceQuotaMapSlice(rawAccounts)
	if len(rows) == 0 {
		return nil, false
	}

	out := make(map[string]edgeKeyModelObservation, len(rows))
	for _, row := range rows {
		ref, _ := row["ref"].(string)
		if ref == "" {
			continue
		}
		errCode, _ := row["errorCode"].(string)
		status, _ := row["status"].(string)
		obsID, _ := row["observationId"].(string)
		rowAt, hasExplicitObsTime, syntheticExplicit := resolveEdgeRowObservationTime(
			row,
			obsID,
			topObservedAt,
			hasTopObservedAt,
			legacyFallbackUpdatedAt,
		)
		if errCode != "" || status == "" || status == "unknown" {
			if carried, ok := row["carriedModelEligibility"].(map[string]any); ok {
				if obs, valid := decodeCarriedEdgeObservation(carried, topObservedAt, hasTopObservedAt, legacyFallbackUpdatedAt); valid {
					out[ref] = obs
					continue
				}
			}
			out[ref] = edgeKeyModelObservation{
				ObservationID:     obsID,
				ObservedAt:        rowAt,
				ObservationToken:  buildObservationToken(obsID, rowAt, hasExplicitObsTime, nil, true),
				SyntheticExplicit: syntheticExplicit,
				Unverified:        true,
			}
			continue
		}

		var scoped []provider_quota.QuotaLimitStatus
		if nested, _ := row["quotaData"].(map[string]any); len(nested) > 0 {
			scoped = provider_quota.CloneModelScopedLimits(extractLimitsFromQuotaData(nested))
		}

		out[ref] = edgeKeyModelObservation{
			Limits:            scoped,
			ObservationID:     obsID,
			ObservedAt:        rowAt,
			ObservationToken:  buildObservationToken(obsID, rowAt, hasExplicitObsTime, scoped, false),
			SyntheticExplicit: syntheticExplicit,
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, false
}

func decodeCarriedEdgeObservation(
	carried map[string]any,
	topObservedAt time.Time,
	hasTopObservedAt bool,
	legacyFallbackUpdatedAt time.Time,
) (edgeKeyModelObservation, bool) {
	if len(carried) == 0 {
		return edgeKeyModelObservation{}, false
	}
	obsID, _ := carried["observationId"].(string)
	var (
		rowAt              time.Time
		hasExplicitObsTime bool
	)
	if rawObs, ok := carried["observedAt"].(string); ok && rawObs != "" {
		if parsed, err := parseQuotaTimestamp(rawObs); err == nil {
			rowAt = parsed
			hasExplicitObsTime = true
		}
	}
	if !hasExplicitObsTime && hasTopObservedAt {
		rowAt = topObservedAt
		hasExplicitObsTime = true
	}
	if !hasExplicitObsTime {
		rowAt = legacyFallbackUpdatedAt
	}
	var scoped []provider_quota.QuotaLimitStatus
	if rawLimits, exists := carried["limits"]; exists {
		scoped = provider_quota.CloneModelScopedLimits(extractLimitsFromQuotaData(map[string]any{"_limits": rawLimits}))
	}
	return edgeKeyModelObservation{
		Limits:           scoped,
		ObservationID:    obsID,
		ObservedAt:       rowAt,
		ObservationToken: buildObservationToken(obsID, rowAt, hasExplicitObsTime, scoped, false),
	}, true
}

func resolveEdgeRowObservationTime(
	row map[string]any,
	obsID string,
	topObservedAt time.Time,
	hasTopObservedAt bool,
	legacyFallbackUpdatedAt time.Time,
) (time.Time, bool, bool) {
	var (
		rowAt              time.Time
		hasExplicitObsTime bool
	)
	if rawRowObs, ok := row["observedAt"].(string); ok && rawRowObs != "" {
		if parsed, err := parseQuotaTimestamp(rawRowObs); err == nil {
			rowAt = parsed
			hasExplicitObsTime = true
		}
	}
	if !hasExplicitObsTime && hasTopObservedAt {
		rowAt = topObservedAt
		hasExplicitObsTime = true
	}
	syntheticExplicit := false
	if !hasExplicitObsTime {
		rowAt = legacyFallbackUpdatedAt
		syntheticExplicit = legacyFallbackUpdatedAt.IsZero() && obsID == ""
	}
	return rowAt, hasExplicitObsTime, syntheticExplicit
}

func parseQuotaTimestamp(raw string) (time.Time, error) {
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func coerceQuotaMapSlice(raw any) []map[string]any {
	switch typed := raw.(type) {
	case []map[string]any:
		return typed
	case []any:
		out := make([]map[string]any, 0, len(typed))
		for _, item := range typed {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func (c *Channel) resolveActualModelForQuota(model string) string {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" || c == nil {
		return trimmed
	}
	if entries := c.GetModelEntries(); len(entries) > 0 {
		if entry, ok := entries[trimmed]; ok && entry.ActualModel != "" {
			return entry.ActualModel
		}
	}
	return trimmed
}

func isKeyEligibleForModel(ch *Channel, key, model string) bool {
	if ch == nil || key == "" || len(ch.cachedKeyModelLimits) == 0 {
		return true
	}
	if ch.Settings != nil && ch.Settings.QuotaRoutingMode == objects.QuotaRoutingModeIgnoreQuota {
		return true
	}
	actualModel := ch.resolveActualModelForQuota(model)
	if actualModel == "" {
		return true
	}
	limits := ch.cachedKeyModelLimits[key]
	if len(limits) == 0 {
		return true
	}
	filtered := provider_quota.FilterLimitsForModel(limits, actualModel)
	if len(filtered) == 0 {
		return true
	}
	state, _ := provider_quota.EvaluateQuotaRouting(
		filtered,
		"available",
		provider_quota.QuotaLimitTypeToken,
		time.Now(),
	)
	return state != provider_quota.RoutingExhausted
}

// HasEligibleAPIKeyForModel reports whether this channel snapshot has at least
// one enabled credential eligible to serve model under per-key quota constraints.
func (c *Channel) HasEligibleAPIKeyForModel(model string) bool {
	if c == nil || c.Channel == nil {
		return false
	}
	if c.apiKeyOverride != "" || len(c.cachedKeyModelLimits) == 0 || strings.TrimSpace(model) == "" {
		return true
	}
	if c.Settings != nil && c.Settings.QuotaRoutingMode == objects.QuotaRoutingModeIgnoreQuota {
		return true
	}
	enabled := c.cachedEnabledAPIKeys
	if len(enabled) == 0 {
		enabled = c.Credentials.GetEnabledCredentialRefs(c.DisabledAPIKeys)
	}
	if len(enabled) == 0 {
		return len(c.Credentials.GetAllCredentialRefs()) == 0
	}
	for _, key := range enabled {
		if isKeyEligibleForModel(c, key, model) {
			return true
		}
	}
	return false
}

func selectableKeysForModel(ch *Channel, model string) ([]string, bool) {
	if ch == nil {
		return nil, false
	}
	enabled := ch.cachedEnabledAPIKeys
	if len(enabled) == 0 {
		return nil, false
	}
	if model == "" || (len(ch.cachedKeyModelLimits) == 0 && len(ch.cachedUnverifiedQuotaKeys) == 0) ||
		(ch.Settings != nil && ch.Settings.QuotaRoutingMode == objects.QuotaRoutingModeIgnoreQuota) {
		return enabled, false
	}

	var (
		filtered          []string
		confirmedFiltered []string
		narrowed          bool
	)
	hasUnverifiedMap := len(ch.cachedUnverifiedQuotaKeys) > 0
	for i, key := range enabled {
		if isKeyEligibleForModel(ch, key, model) {
			if narrowed {
				filtered = append(filtered, key)
			}
			if hasUnverifiedMap {
				if _, unverified := ch.cachedUnverifiedQuotaKeys[key]; !unverified {
					confirmedFiltered = append(confirmedFiltered, key)
				}
			}
		} else if !narrowed {
			narrowed = true
			filtered = make([]string, 0, len(enabled)-1)
			filtered = append(filtered, enabled[:i]...)
		}
	}
	if !narrowed {
		filtered = enabled
	}
	if hasUnverifiedMap && len(confirmedFiltered) > 0 && len(confirmedFiltered) < len(filtered) {
		return confirmedFiltered, true
	}
	if !narrowed {
		return enabled, false
	}
	return filtered, true
}

func selectableKeysForContext(ctx context.Context, ch *Channel) ([]string, string, bool) {
	if ch == nil {
		return nil, "", false
	}
	model, hasModel := auth.RequestModelFromContext(ctx)
	if !hasModel {
		return ch.cachedEnabledAPIKeys, "", false
	}
	filtered, narrowed := selectableKeysForModel(ch, model)
	if narrowed && len(filtered) == 0 {
		auth.MarkModelKeyExhausted(ctx)
	}
	return filtered, model, narrowed
}

type singleModelAwareKeyProvider struct {
	channel *Channel
	apiKey  string
}

func newSingleModelAwareKeyProvider(ch *Channel, apiKey string) auth.APIKeyProvider {
	return &singleModelAwareKeyProvider{channel: ch, apiKey: apiKey}
}

func (p *singleModelAwareKeyProvider) Get(ctx context.Context) string {
	if p == nil || p.apiKey == "" {
		return ""
	}
	if model, ok := auth.RequestModelFromContext(ctx); ok && !isKeyEligibleForModel(p.channel, p.apiKey, model) {
		auth.MarkModelKeyExhausted(ctx)
		return ""
	}
	return p.apiKey
}
