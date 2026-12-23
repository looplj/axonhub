// 职责: 编排 Vercel AI Gateway 逐 API key 的配额检查流程，组合账户准入、Token Pass 窗口、模型范围约束与 AI Gateway Credits 余额生成 QuotaData。
// 关联文件:
//   internal/server/biz/provider_quota/vercel_identity.go
//   internal/server/biz/provider_quota/vercel_catalog.go
//   internal/server/biz/provider_quota/vercel_token_pass.go
//   internal/server/biz/provider_quota/vercel_cache.go
//   internal/server/biz/provider_quota/apikey_quota.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   非空自定义 BaseURL 缺少合法 scheme/host 或使用明文 HTTP 指向官方域名时必须直接报错中止，严禁回退到官方域名外发密钥；全链路禁用重定向。
//   已被配额停用（QuotaDisabled）的密钥在 /v1/models?include_availability 因 429 或网络故障未能观测到明确准入状态且无有效缓存时，必须保持 unknown 以禁止仅凭正数余额被错误解封。
//   混合模型渠道（同时配置 Token Pass 模型与纯 Credits 付费模型）必须为 Token Pass 窗口绑定适用模型列表，并在无可用 Credits 时为付费模型输出 exhausted 模型级约束。

package provider_quota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/llm/httpclient"
)

type (
	vercelKeyScope   string
	vercelModelScope string
)

func init() {
	RegisterChannelModelQuotaBaseURLNormalizer(vercelProviderType, buildVercelGatewayRoot)
}

const (
	vercelProviderType            = "vercel"
	vercelDefaultGatewayOrigin    = "https://ai-gateway.vercel.sh"
	vercelDefaultPlatformOrigin   = "https://api.vercel.com"
	vercelCreditsPath             = "/v1/credits"
	vercelAvailabilityModelsPath  = "/v1/models?include_availability"
	vercelCodingAgentModelsPath   = "/coding-agent/v1/models"
	vercelPlatformUserPath        = "/v1/user"
	vercelPlatformProjectsPath    = "/v9/projects"
	vercelCreditsFallbackUsageCap = 0.999
	vercelMaxResponseBodySize     = 4 << 20

	vercelKeyScopeStandard      vercelKeyScope = "standard"
	vercelKeyScopeTokenPassOnly vercelKeyScope = "token_pass_only"
	vercelKeyScopeUnknown       vercelKeyScope = "unknown"

	vercelModelScopeTokenPassOnly vercelModelScope = "token_pass_only"
	vercelModelScopeMixed         vercelModelScope = "mixed"
	vercelModelScopeCreditsOnly   vercelModelScope = "credits_only"
	vercelModelScopeUnknown       vercelModelScope = "unknown"

	vercelWindowStateActive      = "active"
	vercelWindowStateInactive    = "inactive"
	vercelWindowStateUnavailable = "unavailable"

	vercelTierTokenPass     = "token_pass"
	vercelTierTokenPassPlus = "token_pass_plus"
)

// VercelQuotaChecker inspects per-key Vercel AI Gateway credits, Token Pass windows, key scope, and team grouping.
type VercelQuotaChecker struct {
	httpClient      *httpclient.HttpClient
	now             func() time.Time
	platformAPIRoot string

	cacheMu                  sync.RWMutex
	keyCache                 map[string]vercelKeyCacheEntry
	teamAvailabilityCache    map[string]vercelAvailabilityCacheEntry
	admissionCapableGateways map[string]bool
}

// NewVercelQuotaChecker creates a new Vercel AI Gateway per-key quota checker.
func NewVercelQuotaChecker(httpClient *httpclient.HttpClient) *VercelQuotaChecker {
	return &VercelQuotaChecker{
		httpClient:               httpClient,
		now:                      time.Now,
		platformAPIRoot:          vercelDefaultPlatformOrigin,
		keyCache:                 make(map[string]vercelKeyCacheEntry),
		teamAvailabilityCache:    make(map[string]vercelAvailabilityCacheEntry),
		admissionCapableGateways: make(map[string]bool),
	}
}

// SupportsChannel reports whether the channel uses Vercel AI Gateway.
func (c *VercelQuotaChecker) SupportsChannel(ch *ent.Channel) bool {
	return ch != nil && ch.Type == channel.TypeVercel
}

// CheckQuota collects per-key quota snapshots across all configured API keys on the channel.
func (c *VercelQuotaChecker) CheckQuota(ctx context.Context, ch *ent.Channel) (QuotaData, error) {
	if ch == nil {
		return QuotaData{}, errors.New("channel is nil")
	}

	gatewayRoot, err := buildVercelGatewayRoot(ch.BaseURL)
	if err != nil {
		return QuotaData{}, err
	}

	hc := c.httpClient
	if ch.Settings != nil && ch.Settings.Proxy != nil {
		hc = c.httpClient.WithProxy(ch.Settings.Proxy)
		defer hc.CloseIdleConnections()
	}
	// Reject all redirects so Bearer credentials are never forwarded across origins.
	hc = hc.WithRejectRedirects()

	now := time.Now()
	if c.now != nil {
		now = c.now()
	}

	quotaDisabledKeys := make(map[string]bool, len(ch.DisabledAPIKeys))
	quotaAdmissionBlockedKeys := make(map[string]bool, len(ch.DisabledAPIKeys))
	for rawKey, record := range activeDisabledKeys(ch) {
		if record.QuotaDisabled {
			trimmed := strings.TrimSpace(rawKey)
			quotaDisabledKeys[rawKey] = true
			quotaDisabledKeys[trimmed] = true
			if record.QuotaAdmissionBlocked {
				quotaAdmissionBlockedKeys[rawKey] = true
				quotaAdmissionBlockedKeys[trimmed] = true
			}
		}
	}
	admissionBlockedRefs, persistedAdmissionCapable := extractPersistedVercelAdmissionState(ch)
	if persistedAdmissionCapable {
		c.recordAdmissionCapableGateway(gatewayRoot)
	}
	persistedPassModelsByRef := extractPersistedVercelTokenPassModelsByRef(ch)
	configuredModels := collectVercelConfiguredActualModels(ch)

	return CollectAPIKeyQuotas(ctx, ch, vercelProviderType, now, func(ctx context.Context, _ *ent.Channel, apiKey string) (QuotaData, error) {
		keyRef := apiKeyQuotaRef(apiKey)
		prevAdmissionBlocked := quotaAdmissionBlockedKeys[apiKey] || admissionBlockedRefs[keyRef]
		return c.fetchAccountQuota(ctx, hc, gatewayRoot, configuredModels, persistedPassModelsByRef[keyRef], apiKey, quotaDisabledKeys[apiKey], prevAdmissionBlocked, now)
	})
}

func collectVercelConfiguredActualModels(ch *ent.Channel) []string {
	if ch == nil {
		return nil
	}
	var mappingsCount int
	if ch.Settings != nil {
		mappingsCount = len(ch.Settings.ModelMappings)
	}
	if len(ch.SupportedModels) == 0 && mappingsCount == 0 {
		return nil
	}
	out := make([]string, 0, len(ch.SupportedModels)+mappingsCount)
	out = append(out, ch.SupportedModels...)
	if ch.Settings != nil {
		for _, m := range ch.Settings.ModelMappings {
			if trimmed := strings.TrimSpace(m.To); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func extractPersistedVercelAdmissionState(ch *ent.Channel) (map[string]bool, bool) {
	if ch == nil || ch.Edges.ProviderQuotaStatus == nil || len(ch.Edges.ProviderQuotaStatus.QuotaData) == 0 {
		return nil, false
	}
	topData := ch.Edges.ProviderQuotaStatus.QuotaData
	gatewayCapable, _ := topData["gateway_admission_capable"].(bool)
	if !gatewayCapable {
		if avail, _ := topData["availability_status"].(string); avail != "" {
			gatewayCapable = true
		}
	}

	rawAccounts, ok := topData["_api_key_quotas"]
	if !ok {
		return nil, gatewayCapable
	}
	var rows []map[string]any
	switch typed := rawAccounts.(type) {
	case []map[string]any:
		rows = typed
	case []any:
		for _, item := range typed {
			if m, ok := item.(map[string]any); ok {
				rows = append(rows, m)
			}
		}
	}
	if len(rows) == 0 {
		return nil, gatewayCapable
	}
	out := make(map[string]bool, len(rows))
	for _, row := range rows {
		ref, _ := row["ref"].(string)
		nested, _ := row["quotaData"].(map[string]any)
		if ref == "" || nested == nil {
			continue
		}
		if capFlag, _ := nested["gateway_admission_capable"].(bool); capFlag {
			gatewayCapable = true
		}
		avail, _ := nested["availability_status"].(string)
		if avail != "" {
			gatewayCapable = true
		}
		latched, _ := nested["admission_blocked"].(bool)
		basis, _ := nested["status_basis"].(string)
		softBlocked, _ := nested["soft_blocked"].(bool)
		if latched || basis == "account_unavailable" || basis == "account_soft_blocked" ||
			strings.EqualFold(avail, "unavailable") || softBlocked {
			out[ref] = true
		}
	}
	return out, gatewayCapable
}

func extractPersistedVercelTokenPassModelsByRef(ch *ent.Channel) map[string][]string {
	if ch == nil || ch.Edges.ProviderQuotaStatus == nil || len(ch.Edges.ProviderQuotaStatus.QuotaData) == 0 {
		return nil
	}
	collectFromAccountMap := func(data map[string]any, dst map[string]struct{}) {
		if len(data) == 0 {
			return
		}
		collectVercelStringListIntoSet(data["token_pass_models"], dst)
		for _, limitMap := range coerceVercelMapSlice(data["_limits"]) {
			collectVercelStringListIntoSet(limitMap["models"], dst)
		}
	}

	topData := ch.Edges.ProviderQuotaStatus.QuotaData
	rows := coerceVercelMapSlice(topData["_api_key_quotas"])
	if len(rows) > 0 {
		out := make(map[string][]string, len(rows)*2)
		for _, row := range rows {
			ref, _ := row["ref"].(string)
			if ref == "" {
				continue
			}
			seen := make(map[string]struct{})
			if nested, ok := row["quotaData"].(map[string]any); ok {
				collectFromAccountMap(nested, seen)
			}
			if carried, ok := row["carriedModelEligibility"].(map[string]any); ok {
				for _, limitMap := range coerceVercelMapSlice(carried["limits"]) {
					collectVercelStringListIntoSet(limitMap["models"], seen)
				}
			}
			if sorted := sortedVercelModelSet(seen); len(sorted) > 0 {
				out[ref] = sorted
			}
		}
		if len(out) == 0 {
			return nil
		}
		for _, target := range apiKeyQuotaTargets(ch) {
			rawRef := apiKeyQuotaRef(target.Key)
			trimmedRef := apiKeyQuotaRef(strings.TrimSpace(target.Key))
			if trimmedRef != rawRef {
				if models, exists := out[rawRef]; exists {
					out[trimmedRef] = models
				}
			}
		}
		return out
	}

	// Legacy single-key fallback only when _api_key_quotas is absent and the
	// channel has a single configured credential.
	targets := apiKeyQuotaTargets(ch)
	if len(targets) != 1 {
		return nil
	}
	seen := make(map[string]struct{})
	collectFromAccountMap(topData, seen)
	sorted := sortedVercelModelSet(seen)
	if len(sorted) == 0 {
		return nil
	}
	rawRef := apiKeyQuotaRef(targets[0].Key)
	trimmedRef := apiKeyQuotaRef(strings.TrimSpace(targets[0].Key))
	return map[string][]string{
		rawRef:     sorted,
		trimmedRef: sorted,
	}
}

func coerceVercelMapSlice(raw any) []map[string]any {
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

func collectVercelStringListIntoSet(raw any, dst map[string]struct{}) {
	switch typed := raw.(type) {
	case []string:
		for _, s := range typed {
			if norm := strings.ToLower(strings.TrimSpace(s)); norm != "" {
				dst[norm] = struct{}{}
			}
		}
	case []any:
		for _, item := range typed {
			if s, ok := item.(string); ok {
				if norm := strings.ToLower(strings.TrimSpace(s)); norm != "" {
					dst[norm] = struct{}{}
				}
			}
		}
	}
}

func (c *VercelQuotaChecker) fetchAccountQuota(
	ctx context.Context,
	hc *httpclient.HttpClient,
	gatewayRoot string,
	supportedModels []string,
	persistedPassModels []string,
	apiKey string,
	currentlyQuotaDisabled bool,
	previouslyAdmissionBlocked bool,
	now time.Time,
) (QuotaData, error) {
	creditsBody, statusCode, err := fetchVercelEndpoint(ctx, hc, gatewayRoot+vercelCreditsPath, apiKey)
	if err != nil {
		return QuotaData{}, fmt.Errorf("vercel credits request failed: %w", err)
	}
	if statusCode == http.StatusUnauthorized {
		return QuotaData{}, fmt.Errorf("vercel credits API returned status %d: %w", statusCode, ErrInvalidCredentials)
	}
	if statusCode != http.StatusOK {
		return QuotaData{}, fmt.Errorf("vercel credits API returned status %d", statusCode)
	}

	var credits vercelCreditsWire
	if err := json.Unmarshal(creditsBody, &credits); err != nil {
		return QuotaData{}, fmt.Errorf("failed to parse vercel credits response: %w", err)
	}

	ownership := c.inspectKeyOwnership(ctx, hc, gatewayRoot, apiKey, now)
	catalog := c.inspectKeyCatalog(ctx, hc, gatewayRoot, apiKey, ownership.budgetGroup, persistedPassModels, now)

	return buildVercelAccountQuotaWithState(credits, catalog, ownership, supportedModels, currentlyQuotaDisabled, previouslyAdmissionBlocked, now)
}

func buildVercelAccountQuota(
	credits vercelCreditsWire,
	catalog vercelCatalogInspection,
	ownership vercelOwnershipInspection,
	supportedModels []string,
	now time.Time,
) (QuotaData, error) {
	return buildVercelAccountQuotaWithState(credits, catalog, ownership, supportedModels, false, false, now)
}

func buildVercelAccountQuotaWithState(
	credits vercelCreditsWire,
	catalog vercelCatalogInspection,
	ownership vercelOwnershipInspection,
	supportedModels []string,
	currentlyQuotaDisabled bool,
	previouslyAdmissionBlocked bool,
	now time.Time,
) (QuotaData, error) {
	if catalog.keyScope == "" {
		catalog.keyScope = vercelKeyScopeUnknown
	}

	balanceDec, hasBalance := parseVercelDecimal(credits.Balance)
	hasTokenPass, tpWire, err := decodeOptionalObject[vercelTokenPassWire](credits.TokenPass)
	if err != nil {
		return QuotaData{}, fmt.Errorf("failed to parse vercel token_pass: %w", err)
	}

	var balances []QuotaBalance
	if hasBalance && catalog.keyScope != vercelKeyScopeTokenPassOnly {
		balances = []QuotaBalance{{
			Currency: "USD",
			Total:    balanceDec.InexactFloat64(),
		}}
	}

	rawData := initVercelAccountRawData(credits, catalog, ownership, balanceDec, hasBalance)
	accountUnavailable, admissionUnverified := evaluateVercelAccountAdmission(
		catalog,
		ownership,
		currentlyQuotaDisabled,
		previouslyAdmissionBlocked,
		rawData,
	)

	if !hasTokenPass {
		rawData["pool"] = "credits"
		rawData["has_token_pass"] = false
		return buildVercelCreditsOnlyAccountQuota(
			catalog,
			ownership,
			balanceDec,
			hasBalance,
			balances,
			rawData,
			accountUnavailable,
			currentlyQuotaDisabled,
			admissionUnverified,
			"credits_balance",
			now,
		), nil
	}

	rawData["has_token_pass"] = true
	passModels := sortedVercelModelSet(catalog.tokenPassModels)
	if catalog.tokenPassModelsKnown && len(passModels) > 0 {
		rawData["token_pass_models"] = passModels
	}
	modelScope := classifyVercelModelScope(catalog.keyScope, supportedModels, catalog.tokenPassModels, catalog.tokenPassModelsKnown)
	rawData["model_scope"] = string(modelScope)

	canFallbackToCredits := catalog.keyScope == vercelKeyScopeStandard &&
		hasBalance && balanceDec.IsPositive() && !accountUnavailable

	eval, err := evaluateVercelTokenPass(tpWire, catalog.keyScope, modelScope, canFallbackToCredits, now)
	if err != nil {
		return QuotaData{}, err
	}
	rawData["token_pass"] = eval.summary

	if modelScope == vercelModelScopeCreditsOnly {
		return buildVercelPassKeyOnCreditsOnlyModels(
			catalog,
			ownership,
			balanceDec,
			hasBalance,
			balances,
			rawData,
			accountUnavailable,
			currentlyQuotaDisabled,
			admissionUnverified,
			now,
		), nil
	}

	if catalog.keyScope != vercelKeyScopeStandard {
		balances = nil
	}
	if catalog.keyScope == vercelKeyScopeTokenPassOnly {
		rawData["pool"] = "token_pass_only"
	} else {
		rawData["pool"] = "token_pass"
	}

	status, statusBasis, limits := resolveVercelTokenPassAccountOutcome(
		eval,
		catalog,
		ownership,
		modelScope,
		passModels,
		supportedModels,
		balanceDec,
		hasBalance,
		canFallbackToCredits,
		accountUnavailable,
		currentlyQuotaDisabled,
		admissionUnverified,
	)
	rawData["status_basis"] = statusBasis

	return normalizeQuotaDataAt(QuotaData{
		Status:       status,
		ProviderType: vercelProviderType,
		RawData:      rawData,
		Ready:        IsReadyStatus(status),
		Limits:       limits,
		Balances:     balances,
	}, now), nil
}

func initVercelAccountRawData(
	credits vercelCreditsWire,
	catalog vercelCatalogInspection,
	ownership vercelOwnershipInspection,
	balanceDec decimal.Decimal,
	hasBalance bool,
) map[string]any {
	totalUsedStr, hasTotalUsed := parseVercelDecimalString(credits.TotalUsed)
	if !hasTotalUsed {
		totalUsedStr, hasTotalUsed = parseVercelDecimalString(credits.Used)
	}

	rawData := map[string]any{
		"key_scope": string(catalog.keyScope),
	}
	if hasBalance {
		rawData["credits_balance"] = balanceDec.String()
	}
	if hasTotalUsed {
		rawData["total_used"] = totalUsedStr
	}
	if credits.Plan != nil && strings.TrimSpace(*credits.Plan) != "" {
		rawData["plan"] = strings.TrimSpace(*credits.Plan)
	}
	if catalog.availabilityStatus != "" {
		rawData["availability_status"] = catalog.availabilityStatus
	}
	if catalog.availabilityReason != "" {
		rawData["availability_reason"] = catalog.availabilityReason
	}
	if catalog.availabilityFetch != "" {
		rawData["availability_fetch"] = catalog.availabilityFetch
	}
	if ownership.budgetGroup != "" {
		rawData["budget_group"] = ownership.budgetGroup
	}
	if ownership.softBlocked {
		rawData["soft_blocked"] = true
		if ownership.softBlockReason != "" {
			rawData["soft_block_reason"] = ownership.softBlockReason
		}
	}
	return rawData
}

func evaluateVercelAccountAdmission(
	catalog vercelCatalogInspection,
	ownership vercelOwnershipInspection,
	currentlyQuotaDisabled bool,
	previouslyAdmissionBlocked bool,
	rawData map[string]any,
) (bool, bool) {
	accountUnavailable := strings.EqualFold(catalog.availabilityStatus, "unavailable") || ownership.softBlocked
	admissionConfirmed := strings.EqualFold(catalog.availabilityStatus, "available")
	if catalog.gatewayAdmissionCapable || catalog.hasRequestContextAvailability {
		rawData["gateway_admission_capable"] = true
	}
	// Preserve the original account-admission block latch across any number of
	// interstitial unknown/unverified polls until explicit semantic recovery is
	// observed or the quota-owned disable is removed.
	if accountUnavailable || (currentlyQuotaDisabled && previouslyAdmissionBlocked && !admissionConfirmed) {
		rawData["admission_blocked"] = true
	}
	if !admissionConfirmed &&
		!catalog.gatewayAdmissionCapable &&
		!catalog.hasRequestContextAvailability &&
		!previouslyAdmissionBlocked &&
		catalog.availabilityFetch == "ok" &&
		catalog.availabilityCatalogValid &&
		catalog.eligibleModelCount > 0 {
		// Compatible third-party proxy without request_context_availability:
		// allow recovery from balance/window exhaustion only when it returns a
		// valid HTTP 200 catalog containing at least one callable model.
		admissionConfirmed = true
	}
	return accountUnavailable, !admissionConfirmed
}

func vercelAccountBlockStatusBasis(catalog vercelCatalogInspection, ownership vercelOwnershipInspection) string {
	if ownership.softBlocked && !strings.EqualFold(catalog.availabilityStatus, "unavailable") {
		return "account_soft_blocked"
	}
	return "account_unavailable"
}

func buildVercelCreditsOnlyAccountQuota(
	catalog vercelCatalogInspection,
	ownership vercelOwnershipInspection,
	balanceDec decimal.Decimal,
	hasBalance bool,
	balances []QuotaBalance,
	rawData map[string]any,
	accountUnavailable bool,
	currentlyQuotaDisabled bool,
	admissionUnverified bool,
	balanceBasis string,
	now time.Time,
) QuotaData {
	status := "unknown"
	statusBasis := "balance_unreadable"
	switch {
	case catalog.keyScope == vercelKeyScopeTokenPassOnly:
		status = "exhausted"
		statusBasis = "token_pass_missing_on_scoped_key"
	case accountUnavailable:
		status = "exhausted"
		statusBasis = vercelAccountBlockStatusBasis(catalog, ownership)
	case currentlyQuotaDisabled && admissionUnverified:
		status = "unknown"
		statusBasis = "admission_unverified_while_disabled"
	case hasBalance && balanceDec.IsPositive():
		status = "available"
		statusBasis = balanceBasis
	case hasBalance:
		status = "exhausted"
		statusBasis = balanceBasis
	}
	rawData["status_basis"] = statusBasis

	return normalizeQuotaDataAt(QuotaData{
		Status:       status,
		ProviderType: vercelProviderType,
		RawData:      rawData,
		Ready:        IsReadyStatus(status),
		Balances:     balances,
	}, now)
}

func buildVercelPassKeyOnCreditsOnlyModels(
	catalog vercelCatalogInspection,
	ownership vercelOwnershipInspection,
	balanceDec decimal.Decimal,
	hasBalance bool,
	balances []QuotaBalance,
	rawData map[string]any,
	accountUnavailable bool,
	currentlyQuotaDisabled bool,
	admissionUnverified bool,
	now time.Time,
) QuotaData {
	if catalog.keyScope == vercelKeyScopeTokenPassOnly {
		rawData["pool"] = "token_pass_only"
		rawData["status_basis"] = "credits_only_models_on_scoped_key"
		return normalizeQuotaDataAt(QuotaData{
			Status:       "exhausted",
			ProviderType: vercelProviderType,
			RawData:      rawData,
			Ready:        false,
		}, now)
	}
	if catalog.keyScope == vercelKeyScopeUnknown && hasBalance && balanceDec.IsPositive() && !accountUnavailable {
		rawData["pool"] = "credits"
		rawData["status_basis"] = "model_eligibility_unverified"
		return normalizeQuotaDataAt(QuotaData{
			Status:       "unknown",
			ProviderType: vercelProviderType,
			RawData:      rawData,
			Ready:        false,
		}, now)
	}
	rawData["pool"] = "credits"
	if catalog.keyScope != vercelKeyScopeStandard {
		balances = nil
	}
	return buildVercelCreditsOnlyAccountQuota(
		catalog,
		ownership,
		balanceDec,
		hasBalance,
		balances,
		rawData,
		accountUnavailable,
		currentlyQuotaDisabled,
		admissionUnverified,
		"credits_only_models",
		now,
	)
}

func resolveVercelTokenPassAccountOutcome(
	eval vercelTokenPassEval,
	catalog vercelCatalogInspection,
	ownership vercelOwnershipInspection,
	modelScope vercelModelScope,
	passModels []string,
	supportedModels []string,
	balanceDec decimal.Decimal,
	hasBalance bool,
	canFallbackToCredits bool,
	accountUnavailable bool,
	currentlyQuotaDisabled bool,
	admissionUnverified bool,
) (string, string, []QuotaLimitStatus) {
	limits := eval.limits
	status := eval.status
	statusBasis := "token_pass_windows"

	switch {
	case accountUnavailable:
		status = "exhausted"
		statusBasis = vercelAccountBlockStatusBasis(catalog, ownership)
		for i := range limits {
			limits[i].Status = "exhausted"
			limits[i].Ready = false
		}
		return status, statusBasis, limits
	case eval.exhausted && !canFallbackToCredits:
		return "exhausted", "token_pass_windows", limits
	case currentlyQuotaDisabled && admissionUnverified:
		return "unknown", "admission_unverified_while_disabled", nil
	case eval.exhausted && canFallbackToCredits:
		status = "warning"
		statusBasis = "mixed_pool_pass_exhausted"
	case eval.unreadable:
		return "unknown", "token_pass_unreadable", nil
	}

	if !IsReadyStatus(status) {
		return status, statusBasis, limits
	}

	if !catalog.tokenPassModelsKnown {
		if !canFallbackToCredits && (len(supportedModels) > 0 || catalog.availabilityFetch != "") {
			return "unknown", "model_eligibility_unverified", nil
		}
		return status, statusBasis, limits
	}

	if (modelScope == vercelModelScopeMixed || len(supportedModels) == 0) && len(passModels) > 0 {
		if catalog.keyScope == vercelKeyScopeUnknown && hasBalance && balanceDec.IsPositive() {
			return "unknown", "model_eligibility_unverified", nil
		}
		if catalog.keyScope == vercelKeyScopeStandard && !hasBalance {
			return "unknown", "balance_unreadable", nil
		}
		limits = applyVercelMixedModelPoolLimits(limits, passModels, canFallbackToCredits)
	}

	return status, statusBasis, limits
}

func applyVercelMixedModelPoolLimits(
	limits []QuotaLimitStatus,
	passModels []string,
	canFallbackToCredits bool,
) []QuotaLimitStatus {
	paidExhausted := !canFallbackToCredits
	for i := range limits {
		limits[i].Models = passModels
		if paidExhausted {
			limits[i].AvailabilityGroup = ModelPoolsAvailabilityGroup
		}
	}
	if paidExhausted {
		limits = append(limits, QuotaLimitStatus{
			Type:              QuotaLimitTypeToken,
			Status:            "exhausted",
			UsageRatio:        1,
			Ready:             false,
			Window:            QuotaWindowCredits,
			AvailabilityGroup: ModelPoolsAvailabilityGroup,
			ExcludeModels:     passModels,
		})
	}
	return limits
}

var vercelGatewaySurfaceSuffixes = []string{
	"/coding-agent/v1",
	"/coding-agent",
	"/claude-code/v1",
	"/claude-code",
	"/codex/v1",
	"/codex",
	"/cursor/v1",
	"/cursor",
	"/typesafe/v1",
	"/typesafe",
	"/v1",
}

// StripVercelGatewaySurfacePath removes trailing slashes and known official
// Vercel AI Gateway entry-point suffixes so sibling routes (/coding-agent/v1,
// /typesafe/v1, /v1/credits, /v1/models) resolve from the gateway root.
func StripVercelGatewaySurfacePath(rawPath string) string {
	cleanPath := strings.TrimRight(rawPath, "/")
	for _, suffix := range vercelGatewaySurfaceSuffixes {
		if before, found := strings.CutSuffix(cleanPath, suffix); found {
			return strings.TrimRight(before, "/")
		}
	}
	return cleanPath
}

func buildVercelGatewayRoot(baseURL string) (string, error) {
	cleaned := strings.TrimSpace(baseURL)
	cleaned = strings.TrimRight(cleaned, "#/")
	if cleaned == "" {
		return vercelDefaultGatewayOrigin, nil
	}

	parsed, err := url.Parse(cleaned)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", errors.New("invalid Vercel channel base URL: scheme and host are required")
	}

	switch strings.ToLower(parsed.Scheme) {
	case "https", "wss":
		parsed.Scheme = "https"
	case "http", "ws":
		parsed.Scheme = "http"
	default:
		return "", fmt.Errorf("unsupported Vercel channel URL scheme %q", parsed.Scheme)
	}

	hostname := parsed.Hostname()
	if (strings.EqualFold(hostname, "ai-gateway.vercel.sh") || strings.EqualFold(hostname, "api.vercel.com")) &&
		parsed.Scheme != "https" {
		return "", errors.New("official Vercel AI Gateway URL must use HTTPS or WSS")
	}

	parsed.Path = StripVercelGatewaySurfacePath(parsed.Path)
	parsed.RawQuery = ""
	parsed.Fragment = ""
	parsed.User = nil

	return strings.TrimRight(parsed.String(), "/"), nil
}

func fetchVercelEndpoint(
	ctx context.Context,
	hc *httpclient.HttpClient,
	targetURL string,
	apiKey string,
) ([]byte, int, error) {
	req := httpclient.NewRequestBuilder().
		WithMethod(http.MethodGet).
		WithURL(targetURL).
		WithBearerToken(apiKey).
		WithHeader("Accept", "application/json").
		Build()

	resp, err := hc.Do(ctx, req)
	if err != nil {
		if httpErr, ok := xerrors.As[*httpclient.Error](err); ok {
			body := httpErr.Body
			if len(body) > vercelMaxResponseBodySize {
				body = body[:vercelMaxResponseBodySize]
			}
			return body, httpErr.StatusCode, nil
		}
		return nil, 0, err
	}

	body := resp.Body
	if len(body) > vercelMaxResponseBodySize {
		body = body[:vercelMaxResponseBodySize]
	} else if body == nil && resp.RawResponse != nil && resp.RawResponse.Body != nil {
		defer resp.RawResponse.Body.Close()
		readBytes, readErr := io.ReadAll(io.LimitReader(resp.RawResponse.Body, vercelMaxResponseBodySize))
		if readErr != nil {
			return nil, resp.StatusCode, readErr
		}
		body = readBytes
	}

	return body, resp.StatusCode, nil
}
