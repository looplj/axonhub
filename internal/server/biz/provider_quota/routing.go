package provider_quota

import (
	"time"

	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
)

type RoutingState string

const (
	RoutingOpen       RoutingState = "open"
	RoutingStickyOnly RoutingState = "sticky_only"
	RoutingExhausted  RoutingState = "exhausted"
	RoutingUnknown    RoutingState = "unknown"
)

const (
	routingStatusExhausted = "exhausted"
	routingStatusAvailable = "available"
	routingStatusWarning   = "warning"
)

func IsBalanceLimit(l QuotaLimitStatus) bool {
	return l.Window == QuotaWindowPayAsYouGo || l.Window == QuotaWindowCredits
}

func ElapsedRatio(l QuotaLimitStatus, now time.Time) (float64, bool) {
	if l.PeriodStart == nil || l.NextResetAt == nil ||
		!l.PeriodStart.Before(now) || !now.Before(*l.NextResetAt) ||
		!l.NextResetAt.After(*l.PeriodStart) {
		return 0, false
	}

	ratio := float64(now.Sub(*l.PeriodStart)) / float64(l.NextResetAt.Sub(*l.PeriodStart))
	if ratio < 0 {
		return 0, true
	}
	if ratio > 1 {
		return 1, true
	}
	return float64(ratio), true
}

func EvaluateQuotaRouting(
	limits []QuotaLimitStatus,
	overallStatus string,
	limitType QuotaLimitType,
	now time.Time,
) (RoutingState, string) {
	return EvaluateQuotaRoutingWithReset(limits, overallStatus, nil, "", limitType, now)
}

// EvaluateQuotaRoutingWithReset evaluates routing for one channel.
//
// The overall reset time is accepted for callers that carry it, but it is
// deliberately not used to clear overall exhaustion: normalization records the
// earliest observed reset across windows, and account-level exhaustion (banned,
// suspended, inactive) does not clear when a window resets. Only an exhausted
// periodic window whose own trusted reset time has elapsed may recover by time;
// every other provider keeps the pre-existing behavior and stays exhausted
// until a quota poll observes recovery.
func EvaluateQuotaRoutingWithReset(
	limits []QuotaLimitStatus,
	overallStatus string,
	_ *time.Time,
	providerType string,
	limitType QuotaLimitType,
	now time.Time,
) (RoutingState, string) {
	if overallStatus == routingStatusExhausted {
		if !routingExhaustionExpired(limits, providerType, now) {
			return RoutingExhausted, ""
		}
		overallStatus = routingStatusAvailable
	}

	groups := routingGroups(limits, limitType)
	if len(groups) == 0 {
		if overallStatus == routingStatusAvailable || overallStatus == routingStatusWarning {
			return RoutingOpen, ""
		}
		return RoutingUnknown, ""
	}

	allGroupsExhausted := true
	hasWindow := false
	subscriptionAvailable := false
	balanceAvailable := false
	for _, group := range groups {
		grouped := group[0].AvailabilityGroup != ""
		groupAvailable := len(group) > 0 && !grouped
		// Ungrouped windows are ANDed: the subscription capacity is available
		// only when every ungrouped window is. Grouped capacity is ORed across
		// the group's non-balance members. Balance limits never count as
		// subscription capacity.
		groupWindowAvailable := !grouped
		hasGroupWindow := false
		for _, limit := range group {
			exhausted := routingLimitExhausted(limit, providerType, now)
			if !grouped {
				if exhausted {
					groupAvailable = false
				}
			} else if !exhausted {
				groupAvailable = true
			}

			if IsBalanceLimit(limit) {
				if !exhausted {
					balanceAvailable = true
				}
				continue
			}

			hasWindow = true
			hasGroupWindow = true
			if grouped {
				if !exhausted {
					groupWindowAvailable = true
				}
			} else if exhausted {
				groupWindowAvailable = false
			}
		}

		if groupAvailable {
			allGroupsExhausted = false
		}
		if hasGroupWindow && groupWindowAvailable {
			subscriptionAvailable = true
		}
	}

	if allGroupsExhausted {
		return RoutingExhausted, ""
	}

	if hasWindow && !subscriptionAvailable && balanceAvailable {
		return RoutingStickyOnly, "window_exhausted_balance_fallback"
	}

	for _, group := range groups {
		// Members of a real availability group are alternatives: the group is
		// under pressure only when no member is open, so one ahead key cannot
		// throttle a channel that still has an open key. Ungrouped windows
		// stay ANDed, per the pre-existing per-limit rule.
		if group[0].AvailabilityGroup == "" {
			for _, limit := range group {
				if IsBalanceLimit(limit) || routingLimitExhausted(limit, providerType, now) {
					continue
				}
				elapsedRatio, ok := ElapsedRatio(limit, now)
				if ok && limit.UsageRatio > elapsedRatio {
					return RoutingStickyOnly, "window_pressure"
				}
			}
			continue
		}

		groupHasOpen := false
		groupAhead := false
		for _, limit := range group {
			if IsBalanceLimit(limit) || routingLimitExhausted(limit, providerType, now) {
				continue
			}
			elapsedRatio, ok := ElapsedRatio(limit, now)
			if !ok || limit.UsageRatio <= elapsedRatio {
				groupHasOpen = true
				continue
			}
			groupAhead = true
		}
		if groupAhead && !groupHasOpen {
			return RoutingStickyOnly, "window_pressure"
		}
	}

	return RoutingOpen, ""
}

// IsExhaustionExpired reports whether every exhausted periodic window has a
// trusted reset timestamp that has elapsed at or before now.
func IsExhaustionExpired(limits []QuotaLimitStatus, providerType string, now time.Time) bool {
	return routingExhaustionExpired(limits, providerType, now)
}

// ComputeRecoveryDueAt returns the earliest future reset timestamp across all
// still-exhausted periodic windows. It returns nil if overallStatus is not
// exhausted, if no exhausted window exists, if any exhausted window is a
// non-resetting balance/credits limit, or if any exhausted window lacks a
// reset timestamp.
func ComputeRecoveryDueAt(overallStatus string, limits []QuotaLimitStatus, now time.Time) *time.Time {
	if overallStatus != routingStatusExhausted {
		return nil
	}

	var earliest *time.Time
	exhaustedCount := 0
	for _, limit := range limits {
		if IsDisplayOnlyLimit(limit) || !routingLimitStatusExhausted(limit) {
			continue
		}
		if IsBalanceLimit(limit) || limit.NextResetAt == nil {
			return nil
		}
		exhaustedCount++
		if limit.NextResetAt.After(now) {
			if earliest == nil || limit.NextResetAt.Before(*earliest) {
				t := *limit.NextResetAt
				earliest = &t
			}
		}
	}

	if exhaustedCount == 0 {
		return nil
	}

	return earliest
}

func routingExhaustionExpired(limits []QuotaLimitStatus, providerType string, now time.Time) bool {
	exhaustedWindowCount := 0
	for _, limit := range limits {
		if IsDisplayOnlyLimit(limit) || IsBalanceLimit(limit) || !routingLimitStatusExhausted(limit) {
			continue
		}

		exhaustedWindowCount++
		if !routingLimitResetElapsed(limit, providerType, now) {
			return false
		}
	}

	return exhaustedWindowCount > 0
}

func routingLimitExhausted(limit QuotaLimitStatus, providerType string, now time.Time) bool {
	return routingLimitStatusExhausted(limit) && !routingLimitResetElapsed(limit, providerType, now)
}

func routingLimitStatusExhausted(limit QuotaLimitStatus) bool {
	return limit.Status == routingStatusExhausted || limit.UsageRatio >= 1
}

func routingLimitResetElapsed(limit QuotaLimitStatus, providerType string, now time.Time) bool {
	return !IsBalanceLimit(limit) &&
		routingResetExpiryTrusted(providerType, limit) &&
		limit.NextResetAt != nil &&
		!limit.NextResetAt.After(now)
}

// routingResetExpiryTrusted reports whether an exhausted window's reset time is
// reliable evidence that the window's capacity returns. Only providers whose
// contract has genuinely periodic windows and whose checker reports that same
// window's own reset are allowlisted. Other providers keep the pre-existing
// behavior: a reset timestamp is never used to clear their exhaustion, so
// account states (ZenMux banned/suspended, NanoGPT inactive, Apertis suspended)
// and borrowed window times (CommandCode monthly) cannot release them.
func routingResetExpiryTrusted(providerType string, limit QuotaLimitStatus) bool {
	switch providerType {
	case "codex":
		switch limit.Window {
		case QuotaWindow5h, QuotaWindow7d, QuotaWindowPrimary, QuotaWindowSecondary:
			return true
		}
	case "claudecode":
		switch limit.Window {
		case QuotaWindow5h, QuotaWindow7d:
			return true
		}
	case "ollama":
		switch limit.Window {
		case QuotaWindow5h, QuotaWindowWeekly:
			return true
		}
	}

	return false
}

func routingGroups(limits []QuotaLimitStatus, limitType QuotaLimitType) [][]QuotaLimitStatus {
	groupNames := make(map[string]bool)
	for _, limit := range limits {
		if limit.Type == limitType && limit.AvailabilityGroup != "" {
			groupNames[limit.AvailabilityGroup] = true
		}
	}

	grouped := make(map[string][]QuotaLimitStatus)
	var ungroupedWindows []QuotaLimitStatus
	var ungroupedBalances []QuotaLimitStatus
	for _, limit := range limits {
		if limit.Type != limitType && !groupNames[limit.AvailabilityGroup] {
			continue
		}

		if groupNames[limit.AvailabilityGroup] {
			grouped[limit.AvailabilityGroup] = append(grouped[limit.AvailabilityGroup], limit)
			continue
		}
		if IsBalanceLimit(limit) {
			ungroupedBalances = append(ungroupedBalances, limit)
		} else {
			ungroupedWindows = append(ungroupedWindows, limit)
		}
	}

	groups := make([][]QuotaLimitStatus, 0, len(grouped)+2)
	for _, group := range grouped {
		groups = append(groups, group)
	}
	if len(ungroupedWindows) > 0 {
		groups = append(groups, ungroupedWindows)
	}
	if len(ungroupedBalances) > 0 {
		groups = append(groups, ungroupedBalances)
	}
	return groups
}

func EffectiveStatus(
	limits []QuotaLimitStatus,
	overallStatus providerquotastatus.Status,
	overallReady bool,
	limitType QuotaLimitType,
) (providerquotastatus.Status, bool) {
	if overallStatus == providerquotastatus.StatusExhausted {
		return providerquotastatus.StatusExhausted, false
	}

	if len(limits) == 0 {
		return overallStatus, overallReady
	}

	var worstStatus providerquotastatus.Status
	worstReady := true
	found := false
	groupNames := make(map[string]bool)
	grouped := make(map[string][]QuotaLimitStatus)

	for _, limit := range limits {
		if limit.Type != limitType || limit.AvailabilityGroup == "" {
			continue
		}
		groupNames[limit.AvailabilityGroup] = true
	}

	for _, limit := range limits {
		if limit.Type != limitType && !groupNames[limit.AvailabilityGroup] {
			continue
		}

		if groupNames[limit.AvailabilityGroup] {
			grouped[limit.AvailabilityGroup] = append(grouped[limit.AvailabilityGroup], limit)
			continue
		}

		limitStatus := providerquotastatus.Status(limit.Status)
		if !found || quotaStatusRank(string(limitStatus)) > quotaStatusRank(string(worstStatus)) {
			worstStatus = limitStatus
			worstReady = limit.Ready
			found = true
		} else if quotaStatusRank(string(limitStatus)) == quotaStatusRank(string(worstStatus)) {
			worstReady = worstReady && limit.Ready
		}
	}

	for _, group := range grouped {
		bestStatus := providerquotastatus.StatusUnknown
		bestReady := false
		groupFound := false
		for _, limit := range group {
			limitStatus := providerquotastatus.Status(limit.Status)
			if !groupFound ||
				(limit.Ready && !bestReady) ||
				(limit.Ready == bestReady && quotaStatusRank(string(limitStatus)) < quotaStatusRank(string(bestStatus))) {
				bestStatus = limitStatus
				bestReady = limit.Ready
				groupFound = true
			} else if quotaStatusRank(string(limitStatus)) == quotaStatusRank(string(bestStatus)) {
				bestReady = bestReady || limit.Ready
			}
		}

		if !found || quotaStatusRank(string(bestStatus)) > quotaStatusRank(string(worstStatus)) {
			worstStatus = bestStatus
			worstReady = bestReady
			found = true
		} else if quotaStatusRank(string(bestStatus)) == quotaStatusRank(string(worstStatus)) {
			worstReady = worstReady && bestReady
		}
	}

	if !found {
		return providerquotastatus.StatusUnknown, true
	}

	return worstStatus, worstReady
}
