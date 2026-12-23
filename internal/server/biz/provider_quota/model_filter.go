package provider_quota

import (
	"slices"
	"strings"
)

// ModelPoolsAvailabilityGroup groups complementary per-model quota windows on a
// single credential (for example, a subscription model subset paired with a
// pay-as-you-go balance pool) so channel-level availability uses OR across the
// disjoint model pools while model-filtered routing clears the group to preserve
// conjunctive AND evaluation within the selected pool.
const ModelPoolsAvailabilityGroup = "model_pools"

// MatchLimitModel checks whether a limit applies to the requested model.
// Explicit Models / ExcludeModels filters take precedence; Antigravity pool
// prefixes keep their pool-name matching; limits without model restrictions
// apply to all models.
func MatchLimitModel(limit QuotaLimitStatus, actualModel string) bool {
	target := strings.ToLower(strings.TrimSpace(actualModel))
	if target == "" {
		return true
	}

	if len(limit.Models) > 0 && !containsModelCaseInsensitive(limit.Models, target) {
		return false
	}
	if len(limit.ExcludeModels) > 0 && containsModelCaseInsensitive(limit.ExcludeModels, target) {
		return false
	}

	if limit.AvailabilityGroup == "" || !strings.HasPrefix(limit.AvailabilityGroup, antigravityPoolAvailabilityGroupPrefix) {
		return true
	}
	pool := strings.TrimPrefix(limit.AvailabilityGroup, antigravityPoolAvailabilityGroupPrefix)
	modelPool := antigravityModelPool(target)
	if modelPool == "" {
		return true
	}
	return pool == modelPool
}

// FilterLimitsForModel keeps only the limits that match the requested actual model.
// Pool-level AvailabilityGroups (Antigravity pools and single-key disjoint model
// pools) are cleared after narrowing to one model so conjunctive windows inside
// the selected pool stay ANDed, whereas api_key_accounts stays intact so
// multi-key channels preserve OR semantics across accounts.
func FilterLimitsForModel(limits []QuotaLimitStatus, actualModel string) []QuotaLimitStatus {
	if strings.TrimSpace(actualModel) == "" || len(limits) == 0 {
		return limits
	}
	filtered := make([]QuotaLimitStatus, 0, len(limits))
	for _, l := range limits {
		if MatchLimitModel(l, actualModel) {
			if strings.HasPrefix(l.AvailabilityGroup, antigravityPoolAvailabilityGroupPrefix) ||
				l.AvailabilityGroup == ModelPoolsAvailabilityGroup {
				l.AvailabilityGroup = ""
			}
			filtered = append(filtered, l)
		}
	}
	return filtered
}

func containsModelCaseInsensitive(models []string, lowerTarget string) bool {
	return slices.ContainsFunc(models, func(item string) bool {
		return strings.ToLower(strings.TrimSpace(item)) == lowerTarget
	})
}
