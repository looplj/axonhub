// 职责: 按 API key 查询 Mistral whoami 与公开 billing，填入 QuotaData。
// 关联文件:
//   internal/server/biz/provider_quota/apikey_quota.go
//   internal/server/biz/provider_quota/types.go
//   internal/server/biz/channel_apikey_quota.go
//   llm/transformer/mistral/vibe/constants.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   whoami 失败或瞬态账单错误必须返回 error，以便触发退避并保留上次已知额度；仅 budget 403（无账单权限的子 key）降级为 unknown。
//   预算池由渠道类型决定（mistral_vibe 查 vibe_budget，mistral_studio 查 api_budget），whoami 仅用于识别 key 来源、Codestral 跳过与组织去重。
//   自定义 BaseURL（如反代或中转）不请求 console.mistral.ai/api/vibe/whoami，避免把对方 Key 外泄到官方控制台并保证反代可直查 /v1/billing/*；所有请求均拒绝 30x 重定向。
//   currency 非空且 initial_budget <= 0 且未开 PAYG 时判为 exhausted（实际调用会 402）；PAYG 时 UsageRatio 封顶 0.999，PeriodCost 用未封顶百分比。
//   RawData 不得写入原始 email 或 customer_id；同工作区同预算池的去重仅写入不可逆摘要 budget_group。

package provider_quota

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/llm/httpclient"
	mistralvibe "github.com/looplj/axonhub/llm/transformer/mistral/vibe"
)

const (
	mistralProviderType        = "mistral"
	mistralWhoamiURL           = "https://console.mistral.ai/api/vibe/whoami"
	mistralDefaultAPIBase      = "https://api.mistral.ai"
	mistralPAYGUsageCap        = 0.999
	mistralQuotaRequestTimeout = 15 * time.Second
	mistralPlanChat            = "CHAT"
	mistralPlanAPI             = "API"
	mistralPlanCode            = "mistral_code"
	mistralBudgetPoolVibe      = "vibe"
	mistralBudgetPoolStudio    = "studio"
)

type mistralWhoamiResponse struct {
	PlanType   string `json:"plan_type"`
	PlanName   string `json:"plan_name"`
	CustomerID string `json:"customer_id"`
}

type mistralSubscriptionResponse struct {
	PlanName        string `json:"plan_name"`
	PaygEnabled     bool   `json:"payg_enabled"`
	VibePaygEnabled bool   `json:"vibe_payg_enabled"`
}

type mistralBudgetDetail struct {
	UsagePercentage float64 `json:"usage_percentage"`
	InitialBudget   float64 `json:"initial_budget"`
	Currency        *string `json:"currency"`
	ResetAt         string  `json:"reset_at"`
	PaygEnabled     *bool   `json:"payg_enabled"`
}

type mistralBudgetResponse struct {
	VibeBudget mistralBudgetDetail `json:"vibe_budget"`
	APIBudget  mistralBudgetDetail `json:"api_budget"`
}

type mistralWorkspaceBilling struct {
	hasSubscription bool
	subscription    mistralSubscriptionResponse
	budget          mistralBudgetResponse
}

type mistralHTTPStatusError struct {
	endpoint   string
	statusCode int
}

func (e *mistralHTTPStatusError) Error() string {
	return fmt.Sprintf("mistral %s API returned status %d", e.endpoint, e.statusCode)
}

type MistralQuotaChecker struct {
	httpClient *httpclient.HttpClient
}

func NewMistralQuotaChecker(httpClient *httpclient.HttpClient) *MistralQuotaChecker {
	return &MistralQuotaChecker{httpClient: httpClient}
}

func (c *MistralQuotaChecker) SupportsChannel(ch *ent.Channel) bool {
	return ch != nil && (ch.Type == channel.TypeMistralStudio || ch.Type == channel.TypeMistralVibe)
}

func (c *MistralQuotaChecker) CheckQuota(ctx context.Context, ch *ent.Channel) (QuotaData, error) {
	hc := c.httpClient
	if ch.Settings != nil && ch.Settings.Proxy != nil {
		hc = c.httpClient.WithProxy(ch.Settings.Proxy)
		defer hc.CloseIdleConnections()
	}
	// Reject all redirects so the Bearer API key is never forwarded on a 30x redirect.
	hc = hc.WithRejectRedirects()

	budgetPool := mistralBudgetPool(ch.Type)
	billingCache := make(map[string]mistralWorkspaceBilling)

	return CollectAPIKeyQuotas(ctx, ch, mistralProviderType, time.Now(), func(ctx context.Context, _ *ent.Channel, apiKey string) (QuotaData, error) {
		return fetchMistralAccountQuota(ctx, hc, ch.BaseURL, budgetPool, apiKey, billingCache)
	})
}

func mistralBudgetPool(chType channel.Type) string {
	if chType == channel.TypeMistralVibe {
		return mistralBudgetPoolVibe
	}

	return mistralBudgetPoolStudio
}

func mistralQuotaUserAgent(budgetPool string) string {
	if budgetPool == mistralBudgetPoolVibe {
		return mistralvibe.DefaultUserAgent
	}

	return ""
}

func mistralOfficialBaseURL(baseURL string) bool {
	cleaned := strings.TrimRight(strings.TrimSpace(baseURL), "#")
	if cleaned == "" {
		return true
	}
	parsed, err := url.Parse(cleaned)
	if err != nil || parsed.User != nil || !strings.EqualFold(parsed.Scheme, "https") || !strings.EqualFold(parsed.Hostname(), "api.mistral.ai") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	if port := parsed.Port(); port != "" && port != "443" {
		return false
	}
	path := strings.TrimRight(parsed.EscapedPath(), "/")
	if withoutChat, found := strings.CutSuffix(strings.ToLower(path), "/chat/completions"); found {
		path = strings.TrimRight(path[:len(withoutChat)], "/")
	}

	return path == "" || strings.EqualFold(path, "/v1")
}

func fetchMistralAccountQuota(
	ctx context.Context,
	hc *httpclient.HttpClient,
	baseURL string,
	budgetPool string,
	apiKey string,
	billingCache map[string]mistralWorkspaceBilling,
) (QuotaData, error) {
	rawData := map[string]any{
		"budget_pool": budgetPool,
	}

	userAgent := mistralQuotaUserAgent(budgetPool)

	var customerID string
	if mistralOfficialBaseURL(baseURL) {
		whoami, err := fetchMistralJSON[mistralWhoamiResponse](ctx, hc, "whoami", mistralWhoamiURL, apiKey, userAgent)
		if err != nil {
			return QuotaData{}, err
		}

		planType := strings.TrimSpace(whoami.PlanType)
		if planType == "" {
			return QuotaData{}, errors.New("mistral whoami response missing plan_type")
		}
		rawData["plan_type"] = planType
		switch {
		case strings.EqualFold(planType, mistralPlanCode):
			rawData["codestral_plan"] = strings.ToUpper(strings.TrimSpace(whoami.PlanName))

			return NormalizeQuotaData(QuotaData{
				Status:       "available",
				ProviderType: mistralProviderType,
				Ready:        true,
				RawData:      rawData,
			}), nil
		case !strings.EqualFold(planType, mistralPlanChat) &&
			!strings.EqualFold(planType, mistralPlanAPI):
			return NormalizeQuotaData(QuotaData{
				Status:       "unknown",
				ProviderType: mistralProviderType,
				RawData:      rawData,
			}), nil
		}

		customerID = strings.TrimSpace(whoami.CustomerID)
		if customerID != "" {
			rawData["budget_group"] = mistralBudgetGroup(customerID, budgetPool)
		}
	}

	var (
		subscription    mistralSubscriptionResponse
		subscriptionErr error
		budget          mistralBudgetResponse
		budgetErr       error
	)

	if cached, ok := billingCache[customerID]; ok && customerID != "" {
		budget = cached.budget
		if cached.hasSubscription {
			subscription = cached.subscription
		} else {
			subscription, subscriptionErr = fetchMistralJSON[mistralSubscriptionResponse](
				ctx, hc, "subscription", buildMistralBillingURL(baseURL, "subscription"), apiKey, userAgent,
			)
			if subscriptionErr == nil {
				cached.hasSubscription = true
				cached.subscription = subscription
				billingCache[customerID] = cached
			}
		}
	} else {
		var requests errgroup.Group
		requests.Go(func() error {
			defer func() {
				if r := recover(); r != nil {
					log.Error(ctx, "mistral billing request panicked", log.Any("panic", r), log.String("endpoint", "subscription"))
					if subscriptionErr == nil {
						subscriptionErr = fmt.Errorf("mistral subscription request panicked: %v", r)
					}
				}
			}()
			subscription, subscriptionErr = fetchMistralJSON[mistralSubscriptionResponse](
				ctx, hc, "subscription", buildMistralBillingURL(baseURL, "subscription"), apiKey, userAgent,
			)

			return nil
		})
		requests.Go(func() error {
			defer func() {
				if r := recover(); r != nil {
					log.Error(ctx, "mistral billing request panicked", log.Any("panic", r), log.String("endpoint", "budget"))
					if budgetErr == nil {
						budgetErr = fmt.Errorf("mistral budget request panicked: %v", r)
					}
				}
			}()
			budget, budgetErr = fetchMistralJSON[mistralBudgetResponse](
				ctx, hc, "budget", buildMistralBillingURL(baseURL, "budget"), apiKey, userAgent,
			)

			return nil
		})
		_ = requests.Wait()

		if budgetErr == nil && customerID != "" {
			billingCache[customerID] = mistralWorkspaceBilling{
				hasSubscription: subscriptionErr == nil,
				subscription:    subscription,
				budget:          budget,
			}
		}
	}

	if subscriptionErr == nil && strings.TrimSpace(subscription.PlanName) != "" {
		rawData["plan_name"] = subscription.PlanName
	}
	if budgetErr != nil {
		if isMistralHTTPStatus(budgetErr, http.StatusForbidden) {
			return NormalizeQuotaData(QuotaData{
				Status:       "unknown",
				ProviderType: mistralProviderType,
				RawData:      rawData,
			}), nil
		}

		return QuotaData{}, budgetErr
	}

	detail, fallbackPAYG := mistralBudgetForPool(budgetPool, budget, subscription)
	if math.IsNaN(detail.UsagePercentage) || math.IsInf(detail.UsagePercentage, 0) || detail.UsagePercentage < 0 {
		return QuotaData{}, fmt.Errorf("mistral budget reported invalid usage_percentage: %v", detail.UsagePercentage)
	}

	payg := fallbackPAYG
	if detail.PaygEnabled != nil {
		payg = *detail.PaygEnabled
	}
	rawData["payg"] = payg

	currency := ""
	if detail.Currency != nil {
		currency = strings.TrimSpace(*detail.Currency)
	}
	if currency != "" {
		rawData["currency"] = currency
	}
	if currency == "" {
		return NormalizeQuotaData(QuotaData{
			Status:       "available",
			ProviderType: mistralProviderType,
			Ready:        true,
			RawData:      rawData,
		}), nil
	}
	if detail.InitialBudget <= 0 {
		status := "exhausted"
		ready := false
		if payg {
			status = "available"
			ready = true
		}

		return NormalizeQuotaData(QuotaData{
			Status:       status,
			ProviderType: mistralProviderType,
			Ready:        ready,
			RawData:      rawData,
		}), nil
	}

	realRatio := detail.UsagePercentage / 100
	usageRatio := realRatio
	if payg {
		usageRatio = min(usageRatio, mistralPAYGUsageCap)
	}

	status := mistralStatus(realRatio, payg)
	nextResetAt := mistralResetAt(detail.ResetAt)
	periodCost := detail.InitialBudget * realRatio
	periodQuota := detail.InitialBudget
	limit := QuotaLimitStatus{
		Type:        QuotaLimitTypeToken,
		Status:      status,
		UsageRatio:  usageRatio,
		Ready:       IsReadyStatus(status),
		NextResetAt: nextResetAt,
		Window:      QuotaWindowMonthly,
		PeriodStart: PeriodStartFromMonthlyReset(nextResetAt),
		PeriodCost:  &periodCost,
		PeriodQuota: &periodQuota,
	}

	return NormalizeQuotaData(QuotaData{
		Status:       status,
		ProviderType: mistralProviderType,
		RawData:      rawData,
		NextResetAt:  nextResetAt,
		Ready:        IsReadyStatus(status),
		Limits:       []QuotaLimitStatus{limit},
	}), nil
}

func fetchMistralJSON[T any](
	ctx context.Context,
	hc *httpclient.HttpClient,
	endpoint string,
	requestURL string,
	apiKey string,
	userAgent string,
) (T, error) {
	var result T

	reqCtx, cancel := context.WithTimeout(ctx, mistralQuotaRequestTimeout)
	defer cancel()

	builder := httpclient.NewRequestBuilder().
		WithMethod(http.MethodGet).
		WithURL(requestURL).
		WithBearerToken(apiKey).
		WithHeader("Accept", "application/json")
	if userAgent != "" {
		builder = builder.WithHeader("User-Agent", userAgent)
	}
	request := builder.Build()
	response, err := hc.Do(reqCtx, request)
	if err != nil {
		var upstream *httpclient.Error
		if errors.As(err, &upstream) {
			if upstream.StatusCode == http.StatusUnauthorized {
				return result, fmt.Errorf("mistral %s API returned status %d: %w", endpoint, upstream.StatusCode, ErrInvalidCredentials)
			}

			return result, &mistralHTTPStatusError{endpoint: endpoint, statusCode: upstream.StatusCode}
		}

		return result, fmt.Errorf("mistral %s request failed: %w", endpoint, err)
	}
	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusUnauthorized {
			return result, fmt.Errorf("mistral %s API returned status %d: %w", endpoint, response.StatusCode, ErrInvalidCredentials)
		}

		return result, &mistralHTTPStatusError{endpoint: endpoint, statusCode: response.StatusCode}
	}
	if err := json.Unmarshal(response.Body, &result); err != nil {
		return result, fmt.Errorf("failed to parse Mistral %s response: %w", endpoint, err)
	}

	return result, nil
}

func isMistralHTTPStatus(err error, statusCode int) bool {
	var statusErr *mistralHTTPStatusError
	return errors.As(err, &statusErr) && statusErr.statusCode == statusCode
}

func mistralBudgetGroup(customerID, budgetPool string) string {
	sum := sha256.Sum256([]byte("axonhub:mistral_budget:" + customerID + ":" + strings.ToLower(budgetPool)))
	return hex.EncodeToString(sum[:8])
}

func buildMistralBillingURL(baseURL, subpath string) string {
	cleaned := strings.TrimRight(strings.TrimSpace(baseURL), "#")
	parsed, err := url.Parse(cleaned)
	if err != nil || parsed.Host == "" {
		parsed, _ = url.Parse(mistralDefaultAPIBase)
	}
	if parsed.Scheme == "" {
		parsed.Scheme = "https"
	}

	path := strings.TrimRight(parsed.Path, "/")
	if withoutChat, found := strings.CutSuffix(path, "/chat/completions"); found {
		path = strings.TrimRight(withoutChat, "/")
	}
	if withoutV1, found := strings.CutSuffix(path, "/v1"); found {
		path = withoutV1
	}
	parsed.Path = strings.TrimRight(path, "/") + "/v1/billing/" + strings.Trim(subpath, "/")
	parsed.RawQuery = ""
	parsed.Fragment = ""
	parsed.User = nil

	return parsed.String()
}

func mistralBudgetForPool(
	budgetPool string,
	budget mistralBudgetResponse,
	subscription mistralSubscriptionResponse,
) (mistralBudgetDetail, bool) {
	if budgetPool == mistralBudgetPoolVibe {
		return budget.VibeBudget, subscription.VibePaygEnabled
	}

	return budget.APIBudget, subscription.PaygEnabled
}

func mistralStatus(realRatio float64, payg bool) string {
	if !payg && realRatio >= 1 {
		return "exhausted"
	}
	if realRatio >= WarningThresholdRatio {
		return "warning"
	}

	return "available"
}

func mistralResetAt(value string) *time.Time {
	resetAt, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil
	}

	utc := resetAt.UTC()
	return &utc
}
