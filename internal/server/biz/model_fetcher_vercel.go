// 职责: 实现 Vercel AI Gateway 渠道的模型目录拉取、可用性过滤与限流降级。
// 关联文件:
//   internal/server/biz/model_fetcher.go
//   internal/server/biz/channel_llm.go
//   internal/server/biz/model_pricing_extractor.go
//   internal/server/biz/provider_quota/vercel_checker.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   裸 /v1/models 对未验证账号返回全量目录，对 Token Pass 限定密钥仍会混入未受额度覆盖的 -fast 变体；因此优先请求 /v1/models?include_availability。
//   ?include_availability 受每团队 60 秒 1 次限流，遇到 HTTP 429 时先探零限流的 /coding-agent/v1/models 以精确识别限定密钥；若回退至无过滤的 /v1/models，自动与手动渠道同步（mode != previewModels）均须跳过写库以免污染已配置模型列表。

package biz

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/looplj/axonhub/llm/httpclient"
)

func isVercelChannelType(channelType channel.Type) bool {
	return channelType == channel.TypeVercel
}

// stripVercelGatewaySurfacePath removes trailing slashes and known official
// Vercel AI Gateway entry-point suffixes so sibling routes (/coding-agent/v1,
// /typesafe/v1) resolve from the gateway root rather than nesting prefixes.
func stripVercelGatewaySurfacePath(rawPath string) string {
	return provider_quota.StripVercelGatewaySurfacePath(rawPath)
}

func validateVercelModelsTargetURL(rawURL string) error {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("invalid Vercel models URL")
	}
	if strings.EqualFold(parsed.Hostname(), "ai-gateway.vercel.sh") && !strings.EqualFold(parsed.Scheme, "https") {
		return fmt.Errorf("official Vercel AI Gateway URL must use HTTPS")
	}
	return nil
}

func vercelAvailabilityModelsURL(modelsURL string) string {
	if strings.Contains(modelsURL, "?") {
		return modelsURL + "&include_availability"
	}
	return modelsURL + "?include_availability"
}

func vercelCodingAgentModelsURL(rawBaseURL, modelsURL string) (string, bool) {
	trimmedRaw := strings.TrimRight(strings.TrimSpace(rawBaseURL), "/")
	if strings.HasSuffix(trimmedRaw, "#") {
		return "", false
	}
	if strings.Contains(modelsURL, "/coding-agent/v1/models") {
		return modelsURL, true
	}
	parsed, err := url.Parse(modelsURL)
	if err != nil || parsed.Host == "" {
		return "", false
	}
	pathWithoutModels, ok := strings.CutSuffix(strings.TrimRight(parsed.Path, "/"), "/models")
	if !ok {
		return "", false
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	parsed.Path = stripVercelGatewaySurfacePath(pathWithoutModels) + "/coding-agent/v1/models"
	return parsed.String(), true
}

func (f *ModelFetcher) fetchVercelModels(
	ctx context.Context,
	httpClient *httpclient.HttpClient,
	channelType channel.Type,
	rawBaseURL string,
	baseReq *httpclient.Request,
) ([]ModelIdentify, bool, error) {
	if err := validateVercelModelsTargetURL(baseReq.URL); err != nil {
		return nil, false, err
	}

	doGet := func(targetURL string) ([]byte, int, error) {
		headers := make(http.Header, len(baseReq.Headers))
		if baseReq.Headers != nil {
			headers = baseReq.Headers.Clone()
		}
		resp, err := httpClient.Do(ctx, &httpclient.Request{
			Method:  http.MethodGet,
			URL:     targetURL,
			Headers: headers,
		})
		if err != nil {
			if httpErr, ok := xerrors.As[*httpclient.Error](err); ok {
				return httpErr.Body, httpErr.StatusCode, nil
			}
			return nil, 0, err
		}
		return resp.Body, resp.StatusCode, nil
	}

	codingAgentURL, hasCodingAgentURL := vercelCodingAgentModelsURL(rawBaseURL, baseReq.URL)

	availBody, availStatus, availErr := doGet(vercelAvailabilityModelsURL(baseReq.URL))
	if availErr == nil && availStatus == http.StatusOK {
		models, _, parseErr := f.parseVercelModelsResponse(channelType, availBody)
		if parseErr != nil {
			return nil, false, fmt.Errorf("failed to parse models response: %w", parseErr)
		}
		return models, false, nil
	}
	if availErr == nil && (availStatus == http.StatusUnauthorized || availStatus == http.StatusForbidden) {
		return nil, false, fmt.Errorf("unexpected status: %d", availStatus)
	}

	// When ?include_availability is rate-limited (HTTP 429) or unavailable on a
	// proxy, probe /coding-agent/v1/models first: Token Pass-scoped keys receive
	// either their exact eligible Token Pass subset (allTokenPass == true, with
	// -fast variants already stripped) or an empty list when the team has no
	// active Token Pass.
	if hasCodingAgentURL {
		caBody, caStatus, caErr := doGet(codingAgentURL)
		if caErr == nil && caStatus == http.StatusOK {
			caModels, allTokenPass, parseErr := f.parseVercelModelsResponse(channelType, caBody)
			if parseErr == nil {
				if len(caModels) == 0 || allTokenPass {
					return caModels, false, nil
				}
			}
		}
	}

	plainBody, plainStatus, plainErr := doGet(baseReq.URL)
	if plainErr != nil {
		if availErr != nil {
			return nil, false, availErr
		}
		return nil, false, plainErr
	}
	if plainStatus != http.StatusOK {
		return nil, false, fmt.Errorf("unexpected status: %d", plainStatus)
	}

	models, _, parseErr := f.parseVercelModelsResponse(channelType, plainBody)
	if parseErr != nil {
		return nil, false, fmt.Errorf("failed to parse models response: %w", parseErr)
	}
	return models, true, nil
}

func extractVercelRawModelItems(body []byte) ([]json.RawMessage, error) {
	var direct []json.RawMessage
	if err := json.Unmarshal(body, &direct); err == nil && direct != nil {
		return direct, nil
	}

	var envelope struct {
		Data  *[]json.RawMessage `json:"data"`
		Error json.RawMessage    `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("failed to parse Vercel models response: %w", err)
	}
	if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
		return nil, errors.New("Vercel models response contains an error payload")
	}
	if envelope.Data == nil {
		return nil, errors.New("Vercel models response missing data array")
	}

	return *envelope.Data, nil
}

func (f *ModelFetcher) parseVercelModelsResponse(
	channelType channel.Type,
	body []byte,
) ([]ModelIdentify, bool, error) {
	rawItems, err := extractVercelRawModelItems(body)
	if err != nil {
		return nil, false, err
	}

	keptRaw := make([]json.RawMessage, 0, len(rawItems))
	models := make([]ModelIdentify, 0, len(rawItems))
	allTokenPass := len(rawItems) > 0

	for idx, rawItem := range rawItems {
		trimmedItem := bytes.TrimSpace(rawItem)
		if len(trimmedItem) == 0 || trimmedItem[0] != '{' {
			return nil, false, fmt.Errorf("invalid Vercel model entry at index %d: expected JSON object", idx)
		}
		var row struct {
			ID               *string `json:"id"`
			TokenPass        bool    `json:"token_pass"`
			ModelEligibility *struct {
				Status *string `json:"status"`
			} `json:"model_eligibility"`
		}
		if err := json.Unmarshal(trimmedItem, &row); err != nil {
			return nil, false, fmt.Errorf("failed to parse model at index %d: %w", idx, err)
		}
		modelID := strings.TrimSpace(lo.FromPtr(row.ID))
		if modelID == "" {
			return nil, false, fmt.Errorf("invalid Vercel model entry at index %d: missing id", idx)
		}
		if !row.TokenPass {
			allTokenPass = false
		}
		if row.ModelEligibility != nil {
			eligStatus := strings.ToLower(strings.TrimSpace(lo.FromPtr(row.ModelEligibility.Status)))
			if eligStatus == "ineligible" {
				continue
			}
			if eligStatus != "" && eligStatus != "eligible" {
				return nil, false, fmt.Errorf("invalid Vercel model_eligibility.status %q at index %d", eligStatus, idx)
			}
		}

		keptRaw = append(keptRaw, rawItem)
		models = append(models, ModelIdentify{ID: modelID})
	}

	if len(keptRaw) == 0 {
		allTokenPass = false
	}

	if supportsEndpointPricing(channelType) && len(keptRaw) > 0 {
		prices := extractModelPricingFromRawItems(channelType, keptRaw, models)
		for i := range models {
			models[i].Pricing = prices[models[i].ID]
		}
	}

	return lo.UniqBy(models, func(m ModelIdentify) string { return m.ID }), allTokenPass, nil
}
