// 职责: 检测 dl.new OpenAI 兼容渠道的每周模型额度并归一化为展示用额度数据。
// 关联文件:
//   internal/server/biz/provider_quota/neuralwatt_checker.go
//   internal/server/biz/provider_quota/normalization.go
//   internal/server/biz/provider_quota/url_detection.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
// 注意事项:
//   dl.new 的额度是纯展示型（display-only）：渠道状态始终为 available，
//   每个模型的每周限额不 gating 路由；dl.new 自己的 POST /v1/plan/fallback
//   决定模型到限时走 DeepSeek 兜底还是报错，AxonHub 不复制该强制逻辑。
//   每个 limit 不得设置 PeriodStart（避免前端 Backpressure 标记误显示），
//   AvailabilityGroup 必须保持为空（isDisplayOnlyLimit 依赖它）。

package provider_quota

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/llm/httpclient"
)

const (
	dlNewProviderType   = "dl_new"
	dlNewDefaultBaseURL = "https://api.dl.new"
)

type dlNewModel struct {
	Model        *string  `json:"model"`
	CountedLimit *float64 `json:"countedLimit"`
	CountedUsed  *float64 `json:"countedUsed"`
}

// dlNewModelUsage derives the display fields shared by normalized limits and
// the raw model rows consumed by the quota popover.
func (m *dlNewModel) usage() (percent float64, status string, ok bool) {
	if m.CountedLimit == nil || m.CountedUsed == nil || *m.CountedLimit <= 0 {
		return 0, "", false
	}
	percent = *m.CountedUsed / *m.CountedLimit * 100
	status = "ok"
	if percent >= 80 {
		status = "warning"
	}
	if percent >= 100 {
		status = "used_up"
	}
	return percent, status, true
}

type dlNewTotals struct {
	Requests      *float64 `json:"requests"`
	CountedTokens *float64 `json:"countedTokens"`
	Output        *float64 `json:"output"`
}

type dlNewUsageResponse struct {
	WeekStart     *string      `json:"weekStart"`
	ResetsAt      *string      `json:"resetsAt"`
	Totals        *dlNewTotals `json:"totals"`
	Models        []dlNewModel `json:"models"`
	Plan          *string      `json:"plan"`
	PlansEnforced *bool        `json:"plansEnforced"`
}

type DLNewQuotaChecker struct {
	httpClient *httpclient.HttpClient
}

func NewDLNewQuotaChecker(httpClient *httpclient.HttpClient) *DLNewQuotaChecker {
	return &DLNewQuotaChecker{
		httpClient: httpClient,
	}
}

func (c *DLNewQuotaChecker) CheckQuota(ctx context.Context, ch *ent.Channel) (QuotaData, error) {
	apiKey := strings.TrimSpace(ch.Credentials.APIKey)
	if apiKey == "" && len(ch.Credentials.APIKeys) > 0 {
		apiKey = ch.Credentials.APIKeys[0]
	}

	if apiKey == "" {
		return QuotaData{}, fmt.Errorf("channel has no API key")
	}

	quotaURL := buildDLNewQuotaURL(ch.BaseURL)

	httpRequest := httpclient.NewRequestBuilder().
		WithMethod("GET").
		WithURL(quotaURL).
		WithBearerToken(apiKey).
		WithHeader("Content-Type", "application/json").
		Build()

	hc := c.httpClient
	if ch.Settings != nil && ch.Settings.Proxy != nil {
		hc = c.httpClient.WithProxy(ch.Settings.Proxy)
	}

	resp, err := hc.Do(ctx, httpRequest)
	if err != nil {
		return QuotaData{}, fmt.Errorf("quota request failed: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return QuotaData{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(resp.Body))
	}

	return c.parseResponse(resp.Body)
}

func (c *DLNewQuotaChecker) parseResponse(body []byte) (QuotaData, error) {
	var response dlNewUsageResponse

	if err := json.Unmarshal(body, &response); err != nil {
		return QuotaData{}, fmt.Errorf("failed to parse dl.new usage response: %w", err)
	}

	// The channel status is always available: dl.new enforces its own plan
	// fallback, AxonHub never blocks routing on these limits.
	normalizedStatus := "available"

	var nextResetAt *time.Time
	if response.ResetsAt != nil {
		if t, err := time.Parse(time.RFC3339, *response.ResetsAt); err == nil {
			nextResetAt = &t
		}
	}

	// /v1/usage returns countedLimit/countedUsed directly on each model row.
	// Models outside the plan have no countedLimit and keep usage-only rows.
	var limits []QuotaLimitStatus
	for i := range response.Models {
		model := &response.Models[i]
		if model.Model == nil || *model.Model == "" {
			continue
		}
		percent, providerStatus, ok := model.usage()
		if !ok {
			continue
		}

		usageRatio := percent / 100
		limitStatus := "available"
		switch providerStatus {
		case "warning":
			limitStatus = "warning"
		case "used_up":
			limitStatus = "exhausted"
		}

		// The model id is the row identity; model ids are unique, so
		// normalizeQuotaLimits never merges two rows. Do NOT set PeriodStart
		// (avoids the frontend Backpressure marker) and do NOT set
		// AvailabilityGroup (stays empty so isDisplayOnlyLimit treats it as
		// display-only).
		limits = append(limits, QuotaLimitStatus{
			Type:        QuotaLimitTypeModelLimit,
			Status:      limitStatus,
			UsageRatio:  usageRatio,
			Ready:       IsReadyStatus(limitStatus),
			NextResetAt: nextResetAt,
			Window:      *model.Model,
		})
	}

	rawData := map[string]any{}

	if response.Plan != nil {
		rawData["plan"] = *response.Plan
	}
	if response.PlansEnforced != nil {
		rawData["plans_enforced"] = *response.PlansEnforced
	}
	weekMap := map[string]any{}
	if response.WeekStart != nil {
		weekMap["start"] = *response.WeekStart
	}
	if response.ResetsAt != nil {
		weekMap["resets_at"] = *response.ResetsAt
	}
	if len(weekMap) > 0 {
		rawData["week"] = weekMap
	}

	if response.Totals != nil {
		totalsMap := map[string]any{}
		if response.Totals.Requests != nil {
			totalsMap["requests"] = *response.Totals.Requests
		}
		if response.Totals.CountedTokens != nil {
			totalsMap["counted_tokens"] = *response.Totals.CountedTokens
		}
		if response.Totals.Output != nil {
			totalsMap["output"] = *response.Totals.Output
		}
		rawData["totals"] = totalsMap
	}

	// Keep models without a limit so the popover can show their usage.
	if len(response.Models) > 0 {
		models := make([]map[string]any, 0, len(response.Models))
		for i := range response.Models {
			model := &response.Models[i]
			modelMap := map[string]any{}
			if model.Model != nil {
				modelMap["model"] = *model.Model
			}
			if model.CountedLimit != nil {
				modelMap["counted_tokens_per_week"] = *model.CountedLimit
			}
			if percent, providerStatus, ok := model.usage(); ok {
				modelMap["percent"] = percent
				modelMap["state"] = providerStatus
			}
			if model.CountedUsed != nil {
				modelMap["counted_used"] = *model.CountedUsed
			}
			if response.ResetsAt != nil {
				modelMap["resets_at"] = *response.ResetsAt
			}
			models = append(models, modelMap)
		}
		rawData["models"] = models
	}

	return NormalizeQuotaData(QuotaData{
		Status:       normalizedStatus,
		ProviderType: dlNewProviderType,
		RawData:      rawData,
		NextResetAt:  nextResetAt,
		Ready:        true,
		Limits:       limits,
	}), nil
}

func (c *DLNewQuotaChecker) SupportsChannel(ch *ent.Channel) bool {
	if ch.Type != channel.TypeOpenai && ch.Type != channel.TypeOpenaiResponses {
		return false
	}

	return DetectProviderFromURL(ch.BaseURL) == dlNewProviderType
}

func buildDLNewQuotaURL(baseURL string) string {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return dlNewDefaultBaseURL + "/v1/usage"
	}

	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme == "" && parsed.Host == "") {
		return dlNewDefaultBaseURL + "/v1/usage"
	}

	scheme := parsed.Scheme
	if scheme == "http" {
		scheme = "https"
	}

	return fmt.Sprintf("%s://%s/v1/usage", scheme, parsed.Host)
}
