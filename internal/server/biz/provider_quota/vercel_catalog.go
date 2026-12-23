// 职责: 探测 Vercel AI Gateway 模型可用性目录与 Coding Agent 目录，识别密钥作用域、账户准入状态与渠道模型池分类。
// 关联文件:
//   internal/server/biz/provider_quota/vercel_checker.go
//   internal/server/biz/provider_quota/vercel_cache.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   /v1/models?include_availability 提供权威密钥作用域（token_pass_key_scope）与账户准入状态（request_context_availability.http），优先级高于 /coding-agent/v1/models 的目录推断。
//   availability_status 与 availability_reason 来自外部响应，写入前须通过枚举令牌白名单清洗。

package provider_quota

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/looplj/axonhub/llm/httpclient"
)

type vercelCatalogInspection struct {
	keyScope                      vercelKeyScope
	availabilityStatus            string
	availabilityReason            string
	availabilityFetch             string
	hasRequestContextAvailability bool
	codingAgentCatalogValid       bool
	availabilityCatalogValid      bool
	eligibleModelCount            int
	gatewayAdmissionCapable       bool
	tokenPassModels               map[string]struct{}
	tokenPassModelsKnown          bool
}

func (c *VercelQuotaChecker) inspectKeyCatalog(
	ctx context.Context,
	hc *httpclient.HttpClient,
	gatewayRoot string,
	apiKey string,
	budgetGroup string,
	persistedPassModels []string,
	now time.Time,
) vercelCatalogInspection {
	cacheKey := vercelScopeCacheKey(gatewayRoot, apiKey)
	cachedScope, cachedAuthoritative := c.getFreshCachedKeyScope(cacheKey, now)
	result := vercelCatalogInspection{
		keyScope:                cachedScope,
		gatewayAdmissionCapable: c.isAdmissionCapableGateway(gatewayRoot),
		tokenPassModels:         make(map[string]struct{}),
	}

	// Probe `/coding-agent/v1/models` first for zero-rate-limit Token Pass model
	// tags and inferred key scope. Inferred results never overwrite a fresh
	// authoritative scope previously observed from `?include_availability`.
	if body, status, err := fetchVercelEndpoint(ctx, hc, gatewayRoot+vercelCodingAgentModelsPath, apiKey); err == nil && status == http.StatusOK {
		inferredScope := parseVercelCodingAgentModels(body, isOfficialVercelGatewayRoot(gatewayRoot), &result)
		if inferredScope != "" && !cachedAuthoritative {
			result.keyScope = inferredScope
			c.updateKeyScopeCache(cacheKey, inferredScope, false, now)
		}
	}

	// Probe `/v1/models?include_availability` for account admission
	// (`request_context_availability.http`) and authoritative `token_pass_key_scope`.
	availBody, availStatus, availErr := fetchVercelEndpoint(ctx, hc, gatewayRoot+vercelAvailabilityModelsPath, apiKey)
	switch {
	case availErr != nil:
		result.availabilityFetch = "transport_error"
		c.restoreCachedAvailability(gatewayRoot, cacheKey, budgetGroup, now, &result)
	case availStatus == http.StatusOK:
		result.availabilityFetch = "ok"
		authoritativeScope := parseVercelAvailabilityModels(availBody, &result)
		if result.hasRequestContextAvailability {
			c.recordAdmissionCapableGateway(gatewayRoot)
			result.gatewayAdmissionCapable = true
		}
		if authoritativeScope != "" {
			result.keyScope = authoritativeScope
			c.updateKeyScopeCache(cacheKey, authoritativeScope, true, now)
		}
		if result.availabilityStatus != "" {
			c.updateAvailabilityCache(gatewayRoot, cacheKey, budgetGroup, result.availabilityStatus, result.availabilityReason, now)
		}
	case availStatus == http.StatusTooManyRequests:
		result.availabilityFetch = "rate_limited"
		c.restoreCachedAvailability(gatewayRoot, cacheKey, budgetGroup, now, &result)
	default:
		result.availabilityFetch = fmt.Sprintf("http_%d", availStatus)
		if availStatus >= http.StatusInternalServerError {
			c.restoreCachedAvailability(gatewayRoot, cacheKey, budgetGroup, now, &result)
		}
	}

	if result.tokenPassModelsKnown && len(result.tokenPassModels) > 0 {
		c.updateKeyTokenPassModelsCache(cacheKey, result.tokenPassModels, now)
	} else if !result.codingAgentCatalogValid && !result.availabilityCatalogValid {
		c.restoreCachedKeyTokenPassModels(cacheKey, now, &result)
		if !result.tokenPassModelsKnown && len(persistedPassModels) > 0 {
			for _, id := range persistedPassModels {
				normalized := strings.ToLower(strings.TrimSpace(id))
				if normalized != "" {
					result.tokenPassModels[normalized] = struct{}{}
				}
			}
			if len(result.tokenPassModels) > 0 {
				result.tokenPassModelsKnown = true
			}
		}
	}

	if result.keyScope == "" {
		result.keyScope = vercelKeyScopeUnknown
	}

	return result
}

func parseVercelCodingAgentModels(body []byte, officialGateway bool, out *vercelCatalogInspection) vercelKeyScope {
	var payload struct {
		Data  *[]json.RawMessage `json:"data"`
		Error json.RawMessage    `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.Data == nil {
		return ""
	}
	if errTrimmed := bytes.TrimSpace(payload.Error); len(errTrimmed) > 0 && !bytes.Equal(errTrimmed, []byte("null")) {
		return ""
	}
	rawItems := *payload.Data
	if len(rawItems) == 0 {
		out.codingAgentCatalogValid = true
		// On official ai-gateway.vercel.sh, Standard keys always receive 120+ language
		// models on /coding-agent/v1/models even without Token Pass or verification;
		// an explicit empty `data: []` only occurs on a Token Pass-scoped key whose
		// team currently has no active Token Pass.
		if officialGateway {
			return vercelKeyScopeTokenPassOnly
		}
		return ""
	}

	passModels := make(map[string]struct{})
	nonTokenPass := 0
	for _, rawItem := range rawItems {
		trimmed := bytes.TrimSpace(rawItem)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return ""
		}
		var item struct {
			ID        *string `json:"id"`
			TokenPass bool    `json:"token_pass"`
		}
		if err := json.Unmarshal(trimmed, &item); err != nil || item.ID == nil {
			return ""
		}
		id := strings.ToLower(strings.TrimSpace(*item.ID))
		if id == "" {
			return ""
		}
		if item.TokenPass {
			passModels[id] = struct{}{}
		} else {
			nonTokenPass++
		}
	}

	out.codingAgentCatalogValid = true
	for id := range passModels {
		out.tokenPassModels[id] = struct{}{}
	}
	if len(out.tokenPassModels) > 0 {
		out.tokenPassModelsKnown = true
	}

	if len(passModels) > 0 && nonTokenPass == 0 {
		return vercelKeyScopeTokenPassOnly
	}
	if nonTokenPass > 0 {
		return vercelKeyScopeStandard
	}
	return ""
}

func parseVercelAvailabilityModels(body []byte, out *vercelCatalogInspection) vercelKeyScope {
	var payload struct {
		RequestContextAvailability json.RawMessage    `json:"request_context_availability"`
		Data                       *[]json.RawMessage `json:"data"`
		Error                      json.RawMessage    `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	if errTrimmed := bytes.TrimSpace(payload.Error); len(errTrimmed) > 0 && !bytes.Equal(errTrimmed, []byte("null")) {
		return ""
	}

	if rcaTrimmed := bytes.TrimSpace(payload.RequestContextAvailability); len(rcaTrimmed) > 0 && !bytes.Equal(rcaTrimmed, []byte("null")) {
		out.hasRequestContextAvailability = true
		if rcaTrimmed[0] == '{' {
			var rca struct {
				HTTP *struct {
					Status *string `json:"status"`
					Reason *string `json:"reason"`
				} `json:"http"`
			}
			if err := json.Unmarshal(rcaTrimmed, &rca); err == nil && rca.HTTP != nil && rca.HTTP.Status != nil {
				st := strings.ToLower(sanitizeVercelEnumToken(*rca.HTTP.Status))
				if st == "available" || st == "unavailable" {
					out.availabilityStatus = st
					if rca.HTTP.Reason != nil {
						out.availabilityReason = sanitizeVercelEnumToken(*rca.HTTP.Reason)
					}
				}
			}
		}
	}

	if payload.Data == nil {
		return ""
	}

	sawScopedReason := false
	sawEligibleNonPass := false
	eligibleCount := 0
	passModels := make(map[string]struct{})
	for _, rawItem := range *payload.Data {
		trimmed := bytes.TrimSpace(rawItem)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return ""
		}
		var item struct {
			ID               *string `json:"id"`
			TokenPass        bool    `json:"token_pass"`
			ModelEligibility *struct {
				Status *string `json:"status"`
				Reason *string `json:"reason"`
			} `json:"model_eligibility"`
		}
		if err := json.Unmarshal(trimmed, &item); err != nil || item.ID == nil {
			return ""
		}
		id := strings.ToLower(strings.TrimSpace(*item.ID))
		if id == "" {
			return ""
		}
		if item.TokenPass {
			passModels[id] = struct{}{}
		}
		eligStatus := ""
		if item.ModelEligibility != nil {
			if item.ModelEligibility.Status != nil {
				eligStatus = strings.ToLower(strings.TrimSpace(*item.ModelEligibility.Status))
				if eligStatus != "" && eligStatus != "eligible" && eligStatus != "ineligible" {
					return ""
				}
			}
			if item.ModelEligibility.Reason != nil && strings.EqualFold(strings.TrimSpace(*item.ModelEligibility.Reason), "token_pass_key_scope") {
				sawScopedReason = true
			}
			if !item.TokenPass && eligStatus == "eligible" {
				sawEligibleNonPass = true
			}
		}
		if eligStatus != "ineligible" {
			eligibleCount++
		}
	}

	out.availabilityCatalogValid = true
	out.eligibleModelCount = eligibleCount
	for id := range passModels {
		out.tokenPassModels[id] = struct{}{}
		out.tokenPassModelsKnown = true
	}

	if sawScopedReason {
		return vercelKeyScopeTokenPassOnly
	}
	if sawEligibleNonPass {
		return vercelKeyScopeStandard
	}
	return ""
}

func classifyVercelModelScope(
	keyScope vercelKeyScope,
	supportedModels []string,
	tokenPassModels map[string]struct{},
	tokenPassModelsKnown bool,
) vercelModelScope {
	if tokenPassModelsKnown && len(tokenPassModels) > 0 && len(supportedModels) > 0 {
		hasPassModel := false
		hasNonPassModel := false
		for _, rawModel := range supportedModels {
			model := strings.ToLower(strings.TrimSpace(rawModel))
			if model == "" {
				continue
			}
			if _, ok := tokenPassModels[model]; ok {
				hasPassModel = true
			} else {
				hasNonPassModel = true
			}
		}

		switch {
		case hasPassModel && !hasNonPassModel:
			return vercelModelScopeTokenPassOnly
		case hasPassModel && hasNonPassModel:
			return vercelModelScopeMixed
		case !hasPassModel && hasNonPassModel:
			return vercelModelScopeCreditsOnly
		}
	}

	if keyScope == vercelKeyScopeTokenPassOnly {
		return vercelModelScopeTokenPassOnly
	}
	return vercelModelScopeUnknown
}

func sortedVercelModelSet(models map[string]struct{}) []string {
	if len(models) == 0 {
		return nil
	}
	out := make([]string, 0, len(models))
	for id := range models {
		if id != "" {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func sanitizeVercelEnumToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 64 {
		return ""
	}
	for _, r := range s {
		if !isVercelEnumRune(r) {
			return ""
		}
	}
	return s
}

func isVercelEnumRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-'
}
