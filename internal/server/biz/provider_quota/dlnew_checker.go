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

type dlNewModelLimit struct {
	CountedTokensPerWeek *float64 `json:"countedTokensPerWeek"`
	CountedUsed          *float64 `json:"countedUsed"`
	Percent              *float64 `json:"percent"`
	ResetsAt             *string  `json:"resetsAt"`
	State                *string  `json:"state"`
}

type dlNewModel struct {
	Model *string          `json:"model"`
	Limit *dlNewModelLimit `json:"limit"`
}

type dlNewWeek struct {
	Start    *string `json:"start"`
	ResetsAt *string `json:"resetsAt"`
}

type dlNewTotals struct {
	Requests      *float64 `json:"requests"`
	CountedTokens *float64 `json:"countedTokens"`
	Output        *float64 `json:"output"`
}

type dlNewUsageResponse struct {
	Week              *dlNewWeek   `json:"week"`
	Totals            *dlNewTotals `json:"totals"`
	Models            []dlNewModel `json:"models"`
	Plan              *string      `json:"plan"`
	PlansEnforced     *bool        `json:"plansEnforced"`
	CachedTokenWeight *float64     `json:"cachedTokenWeight"`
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
	if response.Week != nil && response.Week.ResetsAt != nil {
		if t, err := time.Parse(time.RFC3339, *response.Week.ResetsAt); err == nil {
			nextResetAt = &t
		}
	}

	// Per-model display-only limits. Skip a row when any field the normalized
	// limit needs is missing: a partial row must not panic and must not invent
	// 0% usage.
	var limits []QuotaLimitStatus
	for i := range response.Models {
		model := response.Models[i]
		if model.Model == nil || *model.Model == "" || model.Limit == nil || model.Limit.Percent == nil {
			continue
		}

		limit := model.Limit
		limitStatus := "available"
		if limit.State != nil {
			switch *limit.State {
			case "warning":
				limitStatus = "warning"
			case "used_up":
				limitStatus = "exhausted"
			}
		}

		var modelResetAt *time.Time
		if limit.ResetsAt != nil {
			if t, err := time.Parse(time.RFC3339, *limit.ResetsAt); err == nil {
				modelResetAt = &t
			}
		}

		// The model id is the row identity; model ids are unique, so
		// normalizeQuotaLimits never merges two rows. Do NOT set PeriodStart
		// (avoids the frontend Backpressure marker) and do NOT set
		// AvailabilityGroup (stays empty so isDisplayOnlyLimit treats it as
		// display-only).
		limits = append(limits, QuotaLimitStatus{
			Type:        QuotaLimitTypeModelLimit,
			Status:      limitStatus,
			UsageRatio:  *limit.Percent / 100,
			Ready:       IsReadyStatus(limitStatus),
			NextResetAt: modelResetAt,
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
	if response.CachedTokenWeight != nil {
		rawData["cached_token_weight"] = *response.CachedTokenWeight
	}

	if response.Week != nil {
		weekMap := map[string]any{}
		if response.Week.Start != nil {
			weekMap["start"] = *response.Week.Start
		}
		if response.Week.ResetsAt != nil {
			weekMap["resets_at"] = *response.Week.ResetsAt
		}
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

	// Keep the full models array (including rows whose normalized limit was
	// skipped) so the popover can show absolute counted_used /
	// counted_tokens_per_week figures.
	if len(response.Models) > 0 {
		models := make([]map[string]any, 0, len(response.Models))
		for _, model := range response.Models {
			modelMap := map[string]any{}
			if model.Model != nil {
				modelMap["model"] = *model.Model
			}
			if model.Limit != nil {
				if model.Limit.CountedTokensPerWeek != nil {
					modelMap["counted_tokens_per_week"] = *model.Limit.CountedTokensPerWeek
				}
				if model.Limit.CountedUsed != nil {
					modelMap["counted_used"] = *model.Limit.CountedUsed
				}
				if model.Limit.Percent != nil {
					modelMap["percent"] = *model.Limit.Percent
				}
				if model.Limit.ResetsAt != nil {
					modelMap["resets_at"] = *model.Limit.ResetsAt
				}
				if model.Limit.State != nil {
					modelMap["state"] = *model.Limit.State
				}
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
