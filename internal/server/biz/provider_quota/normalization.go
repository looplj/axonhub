package provider_quota

import (
	"math"
	"slices"
	"strings"
	"time"
)

// NormalizeQuotaData applies the common provider quota contract at the checker boundary.
func NormalizeQuotaData(data QuotaData) QuotaData {
	return normalizeQuotaDataAt(data, time.Now())
}

func normalizeQuotaDataAt(data QuotaData, now time.Time) QuotaData {
	data.Limits = normalizeQuotaLimits(data.Limits, now)

	status := normalizeOverallQuotaStatus(data.Status, data.Limits)
	// A per-key pool knows which of its accounts can still serve; deriving the
	// status from them keeps an exhausted-plus-unknown pool unknown instead of
	// folding it into exhausted by the routable limits alone.
	if len(data.APIKeyQuotas) > 0 {
		status = aggregateAPIKeyQuotaStatus(data.APIKeyQuotas)
	}

	var nextResetAt *time.Time
	if data.NextResetAt != nil && data.NextResetAt.After(now) {
		resetAt := *data.NextResetAt
		nextResetAt = &resetAt
	}
	for _, limit := range data.Limits {
		if isDisplayOnlyLimit(limit) {
			continue
		}
		if limit.NextResetAt != nil && limit.NextResetAt.After(now) &&
			(nextResetAt == nil || limit.NextResetAt.Before(*nextResetAt)) {
			resetAt := *limit.NextResetAt
			nextResetAt = &resetAt
		}
	}

	data.Status = status
	data.NextResetAt = nextResetAt
	data.Ready = IsReadyStatus(status)
	return data
}

// displayOnlyLimitTypes are listed for the operator but take no part in the
// channel-level quota status or the channel reset. Routing already ignores
// them: no RequestModality maps to these types, so routingGroups drops them
// unless they share an AvailabilityGroup with a routable limit — hence the
// group guard below.
var displayOnlyLimitTypes = map[QuotaLimitType]struct{}{
	QuotaLimitTypeSearch:     {},
	QuotaLimitTypeFreeEnergy: {},
}

// IsDisplayOnlyLimit reports whether a limit is display-only: listed for the
// operator but excluded from the channel status, the overall reset, and the
// webhook usage-ratio max.
func IsDisplayOnlyLimit(limit QuotaLimitStatus) bool {
	return isDisplayOnlyLimit(limit)
}

func isDisplayOnlyLimit(limit QuotaLimitStatus) bool {
	_, ok := displayOnlyLimitTypes[limit.Type]

	return ok && limit.AvailabilityGroup == ""
}

func normalizeOverallQuotaStatus(explicitStatus string, limits []QuotaLimitStatus) string {
	status := normalizeQuotaStatus(explicitStatus)
	if status == "exhausted" {
		return status
	}

	bestReadyStatus := ""
	if IsReadyStatus(status) {
		bestReadyStatus = status
	}
	hasExhausted := false

	for _, limit := range limits {
		if isDisplayOnlyLimit(limit) {
			continue
		}
		switch {
		case IsReadyStatus(limit.Status):
			if bestReadyStatus == "" || normalizedQuotaStatusRank(limit.Status) > normalizedQuotaStatusRank(bestReadyStatus) {
				bestReadyStatus = limit.Status
			}
		case limit.Status == "exhausted":
			hasExhausted = true
		}
	}

	if bestReadyStatus != "" {
		return bestReadyStatus
	}
	if hasExhausted {
		return "exhausted"
	}
	return "unknown"
}

func normalizeQuotaLimits(limits []QuotaLimitStatus, now time.Time) []QuotaLimitStatus {
	if len(limits) == 0 {
		return nil
	}

	normalized := make([]QuotaLimitStatus, 0, len(limits))
	indexes := make(map[string]int, len(limits))
	for _, limit := range limits {
		if limit.Type == "" || limit.Window == "" || !isFiniteRatio(limit.UsageRatio) || limit.UsageRatio < 0 {
			continue
		}

		limit.UsageRatio = min(limit.UsageRatio, 1)
		limit.Status = normalizeQuotaStatus(limit.Status)
		if limit.UsageRatio >= 1 {
			limit.Status = "exhausted"
		}
		limit.Ready = IsReadyStatus(limit.Status)
		if limit.NextResetAt != nil && limit.NextResetAt.IsZero() {
			limit.NextResetAt = nil
		}
		if limit.NextResetAt != nil && !limit.NextResetAt.After(now) {
			limit.NextResetAt = nil
		}
		if limit.NextResetAt == nil {
			limit.PeriodStart = nil
		} else if limit.PeriodStart != nil && !limit.PeriodStart.Before(*limit.NextResetAt) {
			limit.PeriodStart = nil
		}

		limit.Models = normalizeLimitModelList(limit.Models)
		limit.ExcludeModels = normalizeLimitModelList(limit.ExcludeModels)

		// Limits of different accounts or model scopes of one channel may share a
		// window, so account and model-scope identities stay part of the key.
		identity := strings.Join([]string{
			string(limit.Type),
			limit.Window,
			limit.AvailabilityGroup,
			limit.Account,
			strings.Join(limit.Models, ","),
			strings.Join(limit.ExcludeModels, ","),
		}, "\x00")
		if index, ok := indexes[identity]; ok {
			mergeQuotaLimit(&normalized[index], limit)
			continue
		}
		indexes[identity] = len(normalized)
		normalized = append(normalized, limit)
	}

	return normalized
}

func mergeQuotaLimit(existing *QuotaLimitStatus, incoming QuotaLimitStatus) {
	if incoming.UsageRatio > existing.UsageRatio {
		existing.UsageRatio = incoming.UsageRatio
	}
	if normalizedQuotaStatusRank(incoming.Status) > normalizedQuotaStatusRank(existing.Status) {
		existing.Status = incoming.Status
	}
	if incoming.NextResetAt != nil &&
		(existing.NextResetAt == nil || incoming.NextResetAt.Before(*existing.NextResetAt)) {
		resetAt := *incoming.NextResetAt
		existing.NextResetAt = &resetAt
	}
	if incoming.PeriodStart != nil &&
		(existing.PeriodStart == nil || incoming.PeriodStart.Before(*existing.PeriodStart)) {
		periodStart := *incoming.PeriodStart
		existing.PeriodStart = &periodStart
	}
	if existing.NextResetAt == nil || existing.PeriodStart == nil ||
		!existing.PeriodStart.Before(*existing.NextResetAt) {
		existing.PeriodStart = nil
	}
	existing.Ready = IsReadyStatus(existing.Status)
}

func normalizeLimitModelList(models []string) []string {
	if len(models) == 0 {
		return nil
	}
	cleaned := make([]string, 0, len(models))
	for _, m := range models {
		trimmed := strings.ToLower(strings.TrimSpace(m))
		if trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	if len(cleaned) == 0 {
		return nil
	}
	slices.Sort(cleaned)
	return slices.Compact(cleaned)
}

func isFiniteRatio(ratio float64) bool {
	return !math.IsNaN(ratio) && !math.IsInf(ratio, 0)
}

func normalizeQuotaStatus(status string) string {
	switch status {
	case "available", "warning", "exhausted", "unknown":
		return status
	default:
		return "unknown"
	}
}

func normalizedQuotaStatusRank(status string) int {
	switch status {
	case "exhausted":
		return 3
	case "warning":
		return 2
	case "available":
		return 1
	default:
		return 0
	}
}
