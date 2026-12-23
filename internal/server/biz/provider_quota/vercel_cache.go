// 职责: 管理 VercelQuotaChecker 的密钥维度与团队维度内存缓存、正负缓存 TTL、权威作用域优先级及逐项淘汰生命周期。
// 关联文件:
//   internal/server/biz/provider_quota/vercel_checker.go
//   internal/server/biz/provider_quota/vercel_identity.go
//   internal/server/biz/provider_quota/vercel_catalog.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   /v1/models?include_availability 受每团队 60 秒限流，回退缓存时须同时比较单密钥与团队缓存的时间戳取较新记录。
//   容量达上限时优先清理过期条目并仅淘汰最旧单项，避免整表清空放大限流期冷启动风险。

package provider_quota

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"
)

const (
	vercelMaxKeyScopeCacheEntries  = 4096
	vercelTeamAvailabilityCacheTTL = 10 * time.Minute
	vercelKeyScopeCacheTTL         = 30 * time.Minute
	vercelTokenPassModelsCacheTTL  = 30 * time.Minute
	vercelTeamAuthPositiveTTL      = 30 * time.Minute
	vercelTeamAuthNegativeTTL      = 5 * time.Minute
)

type vercelTeamAuthEntry struct {
	teamID     string
	authorized bool
	verifiedAt time.Time
}

func (e *vercelTeamAuthEntry) isFresh(now time.Time) bool {
	if e == nil || e.verifiedAt.IsZero() {
		return false
	}
	ttl := vercelTeamAuthNegativeTTL
	if e.authorized {
		ttl = vercelTeamAuthPositiveTTL
	}
	return now.Sub(e.verifiedAt) <= ttl
}

type vercelKeyCacheEntry struct {
	scope              vercelKeyScope
	scopeAuthoritative bool
	scopeAt            time.Time
	tokenPassModels    []string
	tokenPassModelsAt  time.Time
	teamAuth           *vercelTeamAuthEntry
	budgetGroup        string
	availabilityStatus string
	availabilityReason string
	availabilityAt     time.Time
	updatedAt          time.Time
}

type vercelAvailabilityCacheEntry struct {
	status    string
	reason    string
	updatedAt time.Time
}

func vercelScopeCacheKey(gatewayRoot, apiKey string) string {
	sum := sha256.Sum256([]byte(gatewayRoot + "\x00" + apiKey))
	return hex.EncodeToString(sum[:])
}

func (c *VercelQuotaChecker) recordAdmissionCapableGateway(gatewayRoot string) {
	if gatewayRoot == "" || isOfficialVercelGatewayRoot(gatewayRoot) {
		return
	}
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.admissionCapableGateways == nil || len(c.admissionCapableGateways) >= vercelMaxKeyScopeCacheEntries {
		c.admissionCapableGateways = make(map[string]bool)
	}
	c.admissionCapableGateways[gatewayRoot] = true
}

func (c *VercelQuotaChecker) isAdmissionCapableGateway(gatewayRoot string) bool {
	if isOfficialVercelGatewayRoot(gatewayRoot) {
		return true
	}
	c.cacheMu.RLock()
	defer c.cacheMu.RUnlock()
	return c.admissionCapableGateways != nil && c.admissionCapableGateways[gatewayRoot]
}

func (c *VercelQuotaChecker) getKeyCacheEntry(cacheKey string) vercelKeyCacheEntry {
	c.cacheMu.RLock()
	defer c.cacheMu.RUnlock()
	if c.keyCache == nil {
		return vercelKeyCacheEntry{}
	}
	return c.keyCache[cacheKey]
}

func (c *VercelQuotaChecker) getFreshCachedKeyScope(cacheKey string, now time.Time) (vercelKeyScope, bool) {
	entry := c.getKeyCacheEntry(cacheKey)
	if entry.scope == "" || entry.scope == vercelKeyScopeUnknown {
		return "", false
	}
	if !entry.scopeAt.IsZero() && now.Sub(entry.scopeAt) > vercelKeyScopeCacheTTL {
		return "", false
	}
	return entry.scope, entry.scopeAuthoritative
}

func (c *VercelQuotaChecker) mutateKeyCacheEntry(cacheKey string, now time.Time, fn func(*vercelKeyCacheEntry)) {
	if cacheKey == "" {
		return
	}
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.keyCache == nil {
		c.keyCache = make(map[string]vercelKeyCacheEntry)
	}
	if _, exists := c.keyCache[cacheKey]; !exists && len(c.keyCache) >= vercelMaxKeyScopeCacheEntries {
		evictVercelKeyCacheLocked(c.keyCache, now)
	}
	entry := c.keyCache[cacheKey]
	fn(&entry)
	if !now.IsZero() {
		entry.updatedAt = now
	}
	c.keyCache[cacheKey] = entry
}

func evictVercelKeyCacheLocked(cache map[string]vercelKeyCacheEntry, now time.Time) {
	var (
		oldestKey string
		oldestAt  time.Time
	)
	for k, v := range cache {
		if !now.IsZero() && !v.updatedAt.IsZero() && now.Sub(v.updatedAt) > vercelKeyScopeCacheTTL {
			delete(cache, k)
			continue
		}
		if oldestKey == "" || v.updatedAt.Before(oldestAt) {
			oldestKey = k
			oldestAt = v.updatedAt
		}
	}
	if len(cache) >= vercelMaxKeyScopeCacheEntries && oldestKey != "" {
		delete(cache, oldestKey)
	}
}

func evictVercelTeamAvailabilityCacheLocked(cache map[string]vercelAvailabilityCacheEntry, now time.Time) {
	var (
		oldestKey string
		oldestAt  time.Time
	)
	for k, v := range cache {
		if !now.IsZero() && !v.updatedAt.IsZero() && now.Sub(v.updatedAt) > vercelTeamAvailabilityCacheTTL {
			delete(cache, k)
			continue
		}
		if oldestKey == "" || v.updatedAt.Before(oldestAt) {
			oldestKey = k
			oldestAt = v.updatedAt
		}
	}
	if len(cache) >= vercelMaxKeyScopeCacheEntries && oldestKey != "" {
		delete(cache, oldestKey)
	}
}

func (c *VercelQuotaChecker) updateKeyScopeCache(cacheKey string, scope vercelKeyScope, authoritative bool, now time.Time) {
	if scope == "" || scope == vercelKeyScopeUnknown {
		return
	}
	c.mutateKeyCacheEntry(cacheKey, now, func(entry *vercelKeyCacheEntry) {
		if entry.scopeAuthoritative && !authoritative && !entry.scopeAt.IsZero() && now.Sub(entry.scopeAt) <= vercelKeyScopeCacheTTL {
			return
		}
		entry.scope = scope
		entry.scopeAuthoritative = authoritative
		entry.scopeAt = now
	})
}

func (c *VercelQuotaChecker) updateTeamOwnershipCache(cacheKey, teamID string, authorized bool, budgetGroup string, now time.Time) {
	if teamID == "" {
		return
	}
	c.mutateKeyCacheEntry(cacheKey, now, func(entry *vercelKeyCacheEntry) {
		entry.teamAuth = &vercelTeamAuthEntry{teamID: teamID, authorized: authorized, verifiedAt: now}
		entry.budgetGroup = budgetGroup
	})
}

func (c *VercelQuotaChecker) clearTeamOwnershipCache(cacheKey string, now time.Time) {
	c.mutateKeyCacheEntry(cacheKey, now, func(entry *vercelKeyCacheEntry) {
		entry.teamAuth = nil
		entry.budgetGroup = ""
	})
}

func (c *VercelQuotaChecker) updateAvailabilityCache(
	gatewayRoot, cacheKey, budgetGroup, status, reason string,
	now time.Time,
) {
	c.mutateKeyCacheEntry(cacheKey, now, func(entry *vercelKeyCacheEntry) {
		entry.availabilityStatus = status
		entry.availabilityReason = reason
		entry.availabilityAt = now
	})
	if budgetGroup == "" {
		return
	}
	teamKey := gatewayRoot + "\x00" + budgetGroup
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.teamAvailabilityCache == nil {
		c.teamAvailabilityCache = make(map[string]vercelAvailabilityCacheEntry)
	}
	if _, exists := c.teamAvailabilityCache[teamKey]; !exists && len(c.teamAvailabilityCache) >= vercelMaxKeyScopeCacheEntries {
		evictVercelTeamAvailabilityCacheLocked(c.teamAvailabilityCache, now)
	}
	c.teamAvailabilityCache[teamKey] = vercelAvailabilityCacheEntry{
		status:    status,
		reason:    reason,
		updatedAt: now,
	}
}

func (c *VercelQuotaChecker) restoreCachedAvailability(
	gatewayRoot, cacheKey, budgetGroup string,
	now time.Time,
	out *vercelCatalogInspection,
) {
	c.cacheMu.RLock()
	defer c.cacheMu.RUnlock()

	var (
		bestStatus string
		bestReason string
		bestAt     time.Time
	)

	if c.keyCache != nil {
		if entry, ok := c.keyCache[cacheKey]; ok && entry.availabilityStatus != "" &&
			!entry.availabilityAt.IsZero() && now.Sub(entry.availabilityAt) <= vercelTeamAvailabilityCacheTTL {
			bestStatus = entry.availabilityStatus
			bestReason = entry.availabilityReason
			bestAt = entry.availabilityAt
		}
	}
	if budgetGroup != "" && c.teamAvailabilityCache != nil {
		teamKey := gatewayRoot + "\x00" + budgetGroup
		if entry, ok := c.teamAvailabilityCache[teamKey]; ok && entry.status != "" &&
			!entry.updatedAt.IsZero() && now.Sub(entry.updatedAt) <= vercelTeamAvailabilityCacheTTL &&
			(bestAt.IsZero() || !entry.updatedAt.Before(bestAt)) {
			bestStatus = entry.status
			bestReason = entry.reason
		}
	}
	if bestStatus != "" {
		out.availabilityStatus = bestStatus
		out.availabilityReason = bestReason
	}
}

func (c *VercelQuotaChecker) updateKeyTokenPassModelsCache(cacheKey string, models map[string]struct{}, now time.Time) {
	sorted := sortedVercelModelSet(models)
	if cacheKey == "" || len(sorted) == 0 {
		return
	}
	c.mutateKeyCacheEntry(cacheKey, now, func(entry *vercelKeyCacheEntry) {
		entry.tokenPassModels = sorted
		entry.tokenPassModelsAt = now
	})
}

func (c *VercelQuotaChecker) restoreCachedKeyTokenPassModels(cacheKey string, now time.Time, out *vercelCatalogInspection) {
	if cacheKey == "" || out == nil {
		return
	}
	entry := c.getKeyCacheEntry(cacheKey)
	if len(entry.tokenPassModels) == 0 {
		return
	}
	if !now.IsZero() && !entry.tokenPassModelsAt.IsZero() && now.Sub(entry.tokenPassModelsAt) > vercelTokenPassModelsCacheTTL {
		return
	}
	cached := slices.Clone(entry.tokenPassModels)
	if out.tokenPassModels == nil {
		out.tokenPassModels = make(map[string]struct{}, len(cached))
	}
	for _, id := range cached {
		out.tokenPassModels[id] = struct{}{}
	}
	out.tokenPassModelsKnown = true
}
