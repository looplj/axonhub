package biz

import (
	"slices"
	"sync"
	"sync/atomic"

	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/looplj/axonhub/internal/objects"
)

// apiKeySelectionState is the per-channel selection state that has to outlive a
// channel snapshot.
//
// Any channel change (disabling a key, editing a channel, the periodic cleanup
// of expired disables, even a change to a *different* channel) rebuilds every
// enabled *Channel, and with it every outbound transformer and key provider.
// A strategy that remembers anything between requests would lose it on each of
// those rebuilds: the round-robin rotation would restart at the first key and an
// in-flight session would be scattered across keys. The state therefore lives on
// ChannelService, keyed by channel id; only the snapshot pointer is refreshed
// when a channel is rebuilt.
type apiKeySelectionState struct {
	mu sync.Mutex

	// strategy is the strategy the channel was last built with. The success
	// report uses it to decide whether this channel counts successes at all.
	strategy string

	// snapshot points at the freshest *Channel of this channel, published by the
	// enabled-channel cache. Providers do not select from it (each one keeps the
	// channel it was built with); the success report reads it to know the key
	// array the round_robin_success cursor should advance through.
	snapshot atomic.Pointer[Channel]

	// rrCounter is the round_robin request counter. It is kept here, not in the
	// provider, so that rebuilding a snapshot does not restart the rotation at
	// the first key.
	rrCounter uint64

	// stickyCache remembers traceID → key for the sticky strategy, for the same
	// reason: a rebuild must not scatter an ongoing session across keys.
	stickyCache *lru.Cache[string, string]

	// fixedCursorKey / fixedCursorIdx remember the key the fixed strategy is
	// using and where it sits in the channel's key array.
	fixedCursorKey string
	fixedCursorIdx int

	// rrSuccessCursor / rrSuccessIdx point at the key the round_robin_success
	// strategy is currently using, rrSuccessCount is how many successful
	// requests that key has already served, and rrSuccessPer is the threshold
	// after which the cursor moves on.
	rrSuccessCursor string
	rrSuccessIdx    int
	rrSuccessCount  int
	rrSuccessPer    int

	// rrSuccessByModel tracks per-model cursors when model-scoped quota limits
	// narrow the eligible credential set to a strict subset of enabled keys, so
	// models restricted to a subset still rotate on success even while the
	// unscoped cursor sits on a key ineligible for that model.
	rrSuccessByModel *lru.Cache[string, *rrSuccessModelCursor]
}

const rrSuccessModelLRUSize = 128

type rrSuccessModelCursor struct {
	cursor string
	idx    int
	count  int
}

// apiKeySelectionStateFor returns the shared state of a channel, creating it on
// first use. Strategies that need no memory between requests get nil, so their
// channels never allocate one.
func (svc *ChannelService) apiKeySelectionStateFor(ch *Channel) *apiKeySelectionState {
	if ch == nil || !strategyKeepsSelectionState(channelAPIKeyStrategy(ch)) {
		return nil
	}

	svc.apiKeyStatesLock.Lock()

	if svc.apiKeyStates == nil {
		svc.apiKeyStates = make(map[int]*apiKeySelectionState)
	}

	state, ok := svc.apiKeyStates[ch.ID]
	if !ok {
		state = &apiKeySelectionState{}
		svc.apiKeyStates[ch.ID] = state
	}

	svc.apiKeyStatesLock.Unlock()

	state.mu.Lock()
	state.strategy = channelAPIKeyStrategy(ch)

	per := channelAPIKeySwitchAfter(ch)
	if per != state.rrSuccessPer {
		// The reuse threshold changed: the successes counted under the previous
		// threshold no longer mean anything.
		state.rrSuccessCount = 0
		if state.rrSuccessByModel != nil {
			for _, modelKey := range state.rrSuccessByModel.Keys() {
				if sub, exists := state.rrSuccessByModel.Peek(modelKey); exists && sub != nil {
					sub.count = 0
				}
			}
		}
	}
	state.rrSuccessPer = per
	state.mu.Unlock()

	return state
}

// publishAPIKeySelectionSnapshot records the channel the success report should
// read its key array from, so a round_robin_success cursor advances over the
// channels that are actually in service.
//
// Only the enabled-channel cache calls this. Other builds — a single channel
// lookup, the key-test flow (GetChannelWithKey) or endpoint detection — must not
// overwrite it: they build a channel outside the serving set, and a success
// report reading their key array would move the cursor over keys that are not
// being served.
//
// The store takes st.mu, the same mutex that guards the cursor updates. A
// provider decides whether it still owns the cursor by comparing the snapshot
// (isServing) and then writes it; if publication were not serialized with that
// pair, a reload could land in between and the provider would write a cursor
// computed from a key array that is no longer served.
func (svc *ChannelService) publishAPIKeySelectionSnapshot(ch *Channel) {
	if ch == nil || ch.apiKeyState == nil {
		return
	}

	state := ch.apiKeyState

	state.mu.Lock()
	defer state.mu.Unlock()

	state.snapshot.Store(ch)
}

// apiKeySelectionState returns the shared state of a channel, or nil when the
// channel never registered one.
func (svc *ChannelService) apiKeySelectionState(channelID int) *apiKeySelectionState {
	svc.apiKeyStatesLock.Lock()
	defer svc.apiKeyStatesLock.Unlock()

	return svc.apiKeyStates[channelID]
}

// forgetAPIKeySelectionState drops the shared state of a channel, so a deleted
// channel does not leave state behind for the lifetime of the process.
func (svc *ChannelService) forgetAPIKeySelectionState(channelID int) {
	svc.forgetQuotaKeyModelLimits(channelID)

	svc.apiKeyStatesLock.Lock()
	defer svc.apiKeyStatesLock.Unlock()

	delete(svc.apiKeyStates, channelID)
}

// nextRoundRobinKey advances the shared round-robin counter and returns the key
// for this request. Every request counts, whatever its outcome.
func (st *apiKeySelectionState) nextRoundRobinKey(ch *Channel, per int) string {
	return st.nextRoundRobinKeyForEligible(selectableKeys(ch), per)
}

func (st *apiKeySelectionState) nextRoundRobinKeyForEligible(eligible []string, per int) string {
	if len(eligible) == 0 {
		return ""
	}

	if per < 1 {
		per = 1
	}

	st.mu.Lock()
	defer st.mu.Unlock()

	index := st.rrCounter / uint64(per) % uint64(len(eligible))
	st.rrCounter++

	return eligible[index]
}

// stickyKeyFor returns the sticky key of a trace, remembering the choice on the
// shared state so a channel rebuild keeps the same key. The cache outlives the
// provider it used to live in, so a remembered key is only reused while it is
// still in the enabled set: once it is disabled or removed, the trace moves to a
// key that can actually serve.
func (st *apiKeySelectionState) stickyKeyFor(ch *Channel, traceID string) string {
	return st.stickyKeyForEligible(ch, ch.cachedEnabledAPIKeys, traceID, "", false)
}

func (st *apiKeySelectionState) stickyKeyForEligible(
	ch *Channel,
	eligible []string,
	traceID string,
	model string,
	narrowed bool,
) string {
	if len(eligible) == 0 {
		return ""
	}

	if len(eligible) == 1 {
		return eligible[0]
	}

	st.mu.Lock()
	defer st.mu.Unlock()

	if st.stickyCache == nil {
		st.stickyCache, _ = lru.New[string, string](traceStickyLRUSize)
	}

	if cached, ok := st.stickyCache.Get(traceID); ok && slices.Contains(eligible, cached) {
		return cached
	}

	if narrowed {
		scopedTraceKey := traceID + "\x00" + ch.resolveActualModelForQuota(model)
		if cachedScoped, ok := st.stickyCache.Get(scopedTraceKey); ok && slices.Contains(eligible, cachedScoped) {
			return cachedScoped
		}
		selected := rendezvousSelect(eligible, traceID)
		st.stickyCache.Add(scopedTraceKey, selected)
		if _, hadTrace := st.stickyCache.Peek(traceID); !hadTrace {
			st.stickyCache.Add(traceID, selected)
		}
		return selected
	}

	selected := rendezvousSelect(eligible, traceID)
	st.stickyCache.Add(traceID, selected)

	return selected
}

// isServing reports whether ch is the channel generation this state currently
// serves, i.e. the latest snapshot published by the enabled-channel cache.
//
// A provider built from an older snapshot must not move the cursor of a channel
// that has been rebuilt since. Its key array is a different one, so walking it
// can step the cursor backwards (a stale provider does not know the key the
// current provider just moved to) or reset a counter the current provider
// already advanced. Reading is always allowed: the provider only ever hands back
// a key from its own snapshot, which is the generation its outbound transformer
// belongs to.
//
// A state that was never published (the enabled cache starts out empty) has no
// current generation, so it accepts writes.
//
// Callers hold st.mu.
func (st *apiKeySelectionState) isServing(ch *Channel) bool {
	serving := st.snapshot.Load()

	return serving == nil || serving == ch
}

// selectFixedKey returns the key the fixed strategy should use and records it.
//
// The key in use wins as long as it is still selectable. Otherwise the walk
// starts at that key's current position, or at its remembered position when the
// key has been removed from the channel, and moves forward through the full key
// array (wrapping around) skipping disabled keys.
func (st *apiKeySelectionState) selectFixedKey(ch *Channel) string {
	return st.selectFixedKeyForEligible(ch, ch.cachedEnabledAPIKeys, false)
}

func (st *apiKeySelectionState) selectFixedKeyForEligible(ch *Channel, eligible []string, narrowed bool) string {
	all := ch.Credentials.GetAllCredentialRefs()
	if len(all) == 0 || len(eligible) == 0 {
		return ""
	}

	disabled := ch.cachedDisabledKeySet

	st.mu.Lock()
	defer st.mu.Unlock()

	wasUnset := st.fixedCursorKey == ""
	var (
		globalKey string
		globalIdx int
	)

	if idx := slices.Index(all, st.fixedCursorKey); idx >= 0 {
		if _, isDisabled := disabled[st.fixedCursorKey]; !isDisabled {
			if st.isServing(ch) {
				st.fixedCursorIdx = idx
			}
			globalKey = st.fixedCursorKey
			globalIdx = idx
		}
	}

	if globalKey == "" {
		globalKey, globalIdx = firstSelectableFrom(all, disabled, positionOf(all, st.fixedCursorKey, st.fixedCursorIdx))
		if globalKey == "" {
			return ""
		}
		if st.isServing(ch) {
			st.fixedCursorKey = globalKey
			st.fixedCursorIdx = globalIdx
		}
	}

	if !narrowed || slices.Contains(eligible, globalKey) {
		return globalKey
	}

	eligibleKey, eligibleIdx := firstEligibleFrom(all, eligible, globalIdx)
	if eligibleKey == "" {
		return ""
	}
	if wasUnset && st.isServing(ch) {
		st.fixedCursorKey = eligibleKey
		st.fixedCursorIdx = eligibleIdx
	}
	return eligibleKey
}

func firstEligibleFrom(all []string, eligible []string, start int) (string, int) {
	n := len(all)
	if n == 0 || len(eligible) == 0 {
		return "", -1
	}
	if start < 0 || start >= n {
		start = 0
	}
	for i := range n {
		idx := (start + i) % n
		if slices.Contains(eligible, all[idx]) {
			return all[idx], idx
		}
	}
	return eligible[0], slices.Index(all, eligible[0])
}

// selectRoundRobinSuccessKey returns the key the round_robin_success strategy
// should use. It counts nothing: the counter is advanced by the success report
// (see onAPIKeySuccess), so only successful calls move the cursor.
//
// The cursor key is reused while it stays selectable. When it is disabled or
// removed, the cursor moves forward through the full key array (wrapping around)
// and the success counter restarts.
//
// Only the provider built from the currently served snapshot moves the cursor;
// see isServing.
func (st *apiKeySelectionState) selectRoundRobinSuccessKey(ch *Channel) string {
	selectedKey, _ := st.selectRoundRobinSuccessKeyForEligible(ch, ch.cachedEnabledAPIKeys, "", false)
	return selectedKey
}

func (st *apiKeySelectionState) selectRoundRobinSuccessKeyForEligible(
	ch *Channel,
	eligible []string,
	model string,
	narrowed bool,
) (string, string) {
	all := ch.Credentials.GetAllCredentialRefs()
	if len(all) == 0 || len(eligible) == 0 {
		return "", ""
	}

	disabled := ch.cachedDisabledKeySet

	st.mu.Lock()
	defer st.mu.Unlock()

	serving := st.isServing(ch)
	modelKey := ch.resolveActualModelForQuota(model)
	if !narrowed || modelKey == "" {
		var globalKey string
		if idx := slices.Index(all, st.rrSuccessCursor); idx >= 0 {
			if _, isDisabled := disabled[st.rrSuccessCursor]; !isDisabled {
				if serving {
					st.rrSuccessIdx = idx
				}
				globalKey = st.rrSuccessCursor
			}
		}
		if globalKey == "" {
			var globalIdx int
			globalKey, globalIdx = firstSelectableFrom(all, disabled, positionOf(all, st.rrSuccessCursor, st.rrSuccessIdx))
			if globalKey == "" {
				return "", ""
			}
			if serving {
				st.rrSuccessCursor = globalKey
				st.rrSuccessIdx = globalIdx
				st.rrSuccessCount = 0
			}
		}
		if serving && modelKey != "" && st.rrSuccessByModel != nil {
			st.rrSuccessByModel.Remove(modelKey)
		}
		return globalKey, ""
	}

	var sub *rrSuccessModelCursor
	if st.rrSuccessByModel != nil {
		if serving {
			sub, _ = st.rrSuccessByModel.Get(modelKey)
		} else {
			sub, _ = st.rrSuccessByModel.Peek(modelKey)
		}
	}
	if sub != nil {
		if idx := slices.Index(all, sub.cursor); idx >= 0 && slices.Contains(eligible, sub.cursor) {
			if serving {
				sub.idx = idx
			}
			return sub.cursor, modelKey
		}
	}

	var startPos int
	if sub != nil {
		startPos = positionOf(all, sub.cursor, sub.idx)
	} else if idx := slices.Index(all, st.rrSuccessCursor); idx >= 0 {
		if _, isDisabled := disabled[st.rrSuccessCursor]; !isDisabled {
			startPos = idx
		} else {
			_, startPos = firstSelectableFrom(all, disabled, idx)
		}
	} else {
		_, startPos = firstSelectableFrom(all, disabled, positionOf(all, st.rrSuccessCursor, st.rrSuccessIdx))
	}

	eligibleKey, eligibleIdx := firstEligibleFrom(all, eligible, startPos)
	if eligibleKey == "" {
		return "", ""
	}
	if serving {
		if st.rrSuccessByModel == nil {
			st.rrSuccessByModel, _ = lru.New[string, *rrSuccessModelCursor](rrSuccessModelLRUSize)
		}
		if sub == nil {
			sub = &rrSuccessModelCursor{}
		}
		sub.cursor = eligibleKey
		sub.idx = eligibleIdx
		sub.count = 0
		st.rrSuccessByModel.Add(modelKey, sub)
	}
	return eligibleKey, modelKey
}

// onAPIKeySuccess advances the unscoped round_robin_success cursor after a
// successful request without a narrowed model cursor scope (for example
// Realtime connections or unscoped requests).
func (svc *ChannelService) onAPIKeySuccess(channelID int, apiKey string) {
	svc.onAPIKeySuccessForScope(channelID, apiKey, "")
}

// onAPIKeySuccessForScope advances only the specific round_robin_success cursor
// (unscoped when modelScope == "", or that model's dedicated cursor when
// modelScope != "") that selected apiKey for the completed request. It is a
// no-op for every other strategy, and for reports that do not belong to the
// cursor's active key.
func (svc *ChannelService) onAPIKeySuccessForScope(channelID int, apiKey string, modelScope string) {
	if apiKey == "" {
		return
	}

	state := svc.apiKeySelectionState(channelID)
	if state == nil {
		return
	}

	state.mu.Lock()
	defer state.mu.Unlock()

	if state.strategy != objects.APIKeyStrategyRoundRobinSuccess {
		return
	}

	per := max(state.rrSuccessPer, 1)
	ch := state.snapshot.Load()

	if modelScope == "" {
		if state.rrSuccessCursor == "" || state.rrSuccessCursor != apiKey {
			return
		}
		state.rrSuccessCount++
		if state.rrSuccessCount < per {
			return
		}
		if ch == nil {
			state.rrSuccessCount = 0
			return
		}
		all := ch.Credentials.GetAllCredentialRefs()
		if len(all) == 0 {
			state.rrSuccessCount = 0
			return
		}
		// Move past the key that just finished its turn, not back onto it.
		selectedKey, idx := firstSelectableFrom(
			all,
			ch.cachedDisabledKeySet,
			positionOf(all, state.rrSuccessCursor, state.rrSuccessIdx)+1,
		)
		state.rrSuccessCursor = selectedKey
		state.rrSuccessIdx = idx
		state.rrSuccessCount = 0
		return
	}

	if state.rrSuccessByModel == nil {
		return
	}
	sub, ok := state.rrSuccessByModel.Peek(modelScope)
	if !ok || sub == nil || sub.cursor == "" || sub.cursor != apiKey {
		return
	}
	sub.count++
	if sub.count < per {
		return
	}
	if ch == nil {
		sub.count = 0
		return
	}
	all := ch.Credentials.GetAllCredentialRefs()
	if len(all) == 0 {
		sub.count = 0
		return
	}
	eligible, narrowed := selectableKeysForModel(ch, modelScope)
	if !narrowed {
		state.rrSuccessByModel.Remove(modelScope)
		return
	}
	if len(eligible) == 0 {
		sub.cursor = ""
		sub.count = 0
		return
	}
	nextKey, nextIdx := firstEligibleFrom(
		all,
		eligible,
		positionOf(all, sub.cursor, sub.idx)+1,
	)
	sub.cursor = nextKey
	sub.idx = nextIdx
	sub.count = 0
}
