package biz

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/oauth"
	"github.com/looplj/axonhub/llm/transformer/cline"
	"github.com/looplj/axonhub/llm/transformer/gemini/vertex"
	mistralvibe "github.com/looplj/axonhub/llm/transformer/mistral/vibe"
	"github.com/looplj/axonhub/llm/transformer/openai/codex"
	"github.com/looplj/axonhub/llm/transformer/openai/copilot"
	openairt "github.com/looplj/axonhub/llm/transformer/openai/realtime"
	"github.com/looplj/axonhub/llm/transformer/xai/subscription"
)

const providerConfCacheDuration = 1 * time.Hour

// ModelFetcher handles fetching models from provider APIs.
type ModelFetcher struct {
	httpClient                *httpclient.HttpClient
	channelService            *ChannelService
	clineRecommendedModelsURL string
	copilotFetcher            *providerConfFetcher
	geminiVertexFetcher       *providerConfFetcher
}

// providerConfFetcher handles fetching models from PublicProviderConf with caching.
type providerConfFetcher struct {
	modelsCache    []ModelIdentify
	cacheMu        sync.RWMutex
	cacheTimestamp time.Time
	cacheDuration  time.Duration
	providerURL    string
}

// fetch fetches models with caching using double-check locking.
func (f *providerConfFetcher) fetch(ctx context.Context, httpClient *httpclient.HttpClient) []ModelIdentify {
	f.cacheMu.RLock()
	if len(f.modelsCache) > 0 && time.Since(f.cacheTimestamp) < f.cacheDuration {
		models := make([]ModelIdentify, len(f.modelsCache))
		copy(models, f.modelsCache)
		f.cacheMu.RUnlock()
		return models
	}
	f.cacheMu.RUnlock()

	f.cacheMu.Lock()
	defer f.cacheMu.Unlock()

	// Double-check after acquiring write lock
	if len(f.modelsCache) > 0 && time.Since(f.cacheTimestamp) < f.cacheDuration {
		models := make([]ModelIdentify, len(f.modelsCache))
		copy(models, f.modelsCache)
		return models
	}

	models, err := f.fetchFromSource(ctx, httpClient)
	if err != nil {
		slog.Error("failed to fetch models from source", "providerURL", f.providerURL, "error", err)
		// If fetch failed but cache exists, return defensive copy
		if len(f.modelsCache) > 0 {
			cached := make([]ModelIdentify, len(f.modelsCache))
			copy(cached, f.modelsCache)
			return cached
		}
		return nil
	}
	if len(models) > 0 {
		// Store a copy in cache to avoid shared backing array
		f.modelsCache = make([]ModelIdentify, len(models))
		copy(f.modelsCache, models)
		f.cacheTimestamp = time.Now()

		// Return a copy to callers
		copied := make([]ModelIdentify, len(models))
		copy(copied, models)
		return copied
	}

	return nil
}

// fetchFromSource fetches models from PublicProviderConf.
func (f *providerConfFetcher) fetchFromSource(ctx context.Context, httpClient *httpclient.HttpClient) ([]ModelIdentify, error) {
	req := &httpclient.Request{
		Method: http.MethodGet,
		URL:    f.providerURL,
		Headers: http.Header{
			"Accept": []string{"application/json"},
		},
	}

	resp, err := httpClient.Do(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch models: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to fetch models: non-OK status %d: %s", resp.StatusCode, string(resp.Body))
	}

	type providerConfResponse struct {
		ID     string `json:"id"`
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}

	var conf providerConfResponse
	if err := json.Unmarshal(resp.Body, &conf); err != nil {
		return nil, fmt.Errorf("failed to parse provider conf: %w", err)
	}

	if conf.ID == "" {
		return nil, fmt.Errorf("provider ID not found in response")
	}

	// Build models slice, filtering out empty IDs
	models := make([]ModelIdentify, 0, len(conf.Models))
	for _, m := range conf.Models {
		if m.ID != "" {
			models = append(models, ModelIdentify{ID: m.ID})
		}
	}

	return models, nil
}

// NewModelFetcher creates a new ModelFetcher instance.
func NewModelFetcher(httpClient *httpclient.HttpClient, channelService *ChannelService) *ModelFetcher {
	return &ModelFetcher{
		httpClient:                httpClient,
		channelService:            channelService,
		clineRecommendedModelsURL: cline.RecommendedModelsURL,
		copilotFetcher: &providerConfFetcher{
			cacheDuration: providerConfCacheDuration,
			providerURL:   copilot.ProviderConfURL,
		},
		geminiVertexFetcher: &providerConfFetcher{
			cacheDuration: providerConfCacheDuration,
			providerURL:   vertex.ProviderConfURL,
		},
	}
}

// FetchModelsInput represents the input for fetching models.
type FetchModelsInput struct {
	Proxy       *objects.ProxyConfig
	ChannelType string
	BaseURL     string
	//nolint:gosec // G117: Field name contains "APIKey" but this is input data, not a hardcoded secret
	APIKey    *string
	ProjectID *string
	Region    *string
	ChannelID *int
}

// FetchModelsResult represents the result of fetching models.
// CodexCatalogVersion is set only when Models came from a catalog queried with it.
type FetchModelsResult struct {
	Models                    []ModelIdentify
	Error                     *string
	Fallback                  bool
	FallbackReason            *ModelCatalogFallbackReason
	CodexCatalogVersion       *CodexCatalogVersion
	CodexCatalogSkippedReason *string
}

const (
	codexCatalogNoCredentials  = "no_credentials"
	codexCatalogUnsupportedURL = "unsupported_url"
)

func staticModelResult(models []ModelIdentify, typ channel.Type, codexSkippedReason string) *FetchModelsResult {
	result := &FetchModelsResult{Models: models}
	if typ == channel.TypeCodex {
		result.Fallback = true
		result.CodexCatalogSkippedReason = &codexSkippedReason
	}
	return result
}

var qiniuFallbackModels = []ModelIdentify{{ID: "deepseek-v3"}}

func isQiniuChannelType(channelType channel.Type) bool {
	return channelType == channel.TypeQiniu || channelType == channel.TypeQiniuAnthropic
}

func isCommandCodeChannelType(channelType channel.Type) bool {
	return channelType == channel.TypeCommandcode || channelType == channel.TypeCommandcodeAnthropic
}

// Command Code exposes model IDs without protocol metadata. Its Anthropic
// models currently use the Claude family prefixes, so route those models to
// the Anthropic channel and keep the remaining models on the OpenAI channel.
func isCommandCodeAnthropicModel(modelID string) bool {
	normalized := strings.ToLower(strings.TrimSpace(modelID))
	return normalized == "claude" ||
		strings.HasPrefix(normalized, "claude-") ||
		strings.HasPrefix(normalized, "anthropic/claude-")
}

func filterCommandCodeModels(channelType channel.Type, models []ModelIdentify) []ModelIdentify {
	if !isCommandCodeChannelType(channelType) {
		return models
	}

	wantAnthropic := channelType == channel.TypeCommandcodeAnthropic
	return lo.Filter(models, func(model ModelIdentify, _ int) bool {
		return isCommandCodeAnthropicModel(model.ID) == wantAnthropic
	})
}

func (f *ModelFetcher) getDefaultModelsByType(ctx context.Context, typ channel.Type) []ModelIdentify {
	//nolint:exhaustive // only supports default model fetching for specific channel types.
	switch typ {
	case channel.TypeCodex:
		return lo.Map(codex.DefaultModels(), func(id string, _ int) ModelIdentify { return ModelIdentify{ID: id} })
	case channel.TypeClaudecode:
		return defaultClaudeCodeModels()
	case channel.TypeXaiSubscription:
		return lo.Map(subscription.DefaultModels(), func(id string, _ int) ModelIdentify { return ModelIdentify{ID: id} })
	case channel.TypeGithubCopilot:
		return f.fetchCopilotModels(ctx)
	case channel.TypeGeminiVertex:
		return f.fetchGeminiVertexModels(ctx)
	default:
		return nil
	}
}

// isOfficialOnlyType returns true for channel types where default models should
// only be returned for official (OAuth) channels. Non-official channels of these
// types should fetch models from the provider API instead.
func isOfficialOnlyType(typ channel.Type) bool {
	return typ == channel.TypeClaudecode || typ == channel.TypeCodex || typ == channel.TypeXaiSubscription
}

// fetchCopilotModels fetches GitHub Copilot models from PublicProviderConf with caching.
func (f *ModelFetcher) fetchCopilotModels(ctx context.Context) []ModelIdentify {
	return f.copilotFetcher.fetch(ctx, f.httpClient)
}

// fetchGeminiVertexModels fetches Gemini Vertex models from PublicProviderConf with caching.
func (f *ModelFetcher) fetchGeminiVertexModels(ctx context.Context) []ModelIdentify {
	return f.geminiVertexFetcher.fetch(ctx, f.httpClient)
}

// clineRecommendedModel identifies a model returned by Cline's recommended-models endpoint.
type clineRecommendedModel struct {
	ID string `json:"id"`
}

// clineRecommendedModelsResponse groups Cline models by recommendation and billing category.
type clineRecommendedModelsResponse struct {
	Recommended []clineRecommendedModel `json:"recommended"`
	Free        []clineRecommendedModel `json:"free"`
	ClinePass   []clineRecommendedModel `json:"clinePass"`
}

// clineFallbackModels returns the static Cline Pass models used when discovery is degraded.
func clineFallbackModels() []ModelIdentify {
	return lo.Map(cline.DefaultModels(), func(id string, _ int) ModelIdentify {
		return ModelIdentify{ID: id}
	})
}

// appendUniqueClineModels appends non-empty model IDs while preserving their first-seen order.
func appendUniqueClineModels(models []ModelIdentify, seen map[string]struct{}, entries []clineRecommendedModel) []ModelIdentify {
	for _, entry := range entries {
		id := strings.TrimSpace(entry.ID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}

		seen[id] = struct{}{}
		models = append(models, ModelIdentify{ID: id})
	}

	return models
}

// hasUsableClineModel reports whether a model group contains at least one non-empty ID.
func hasUsableClineModel(entries []clineRecommendedModel) bool {
	return lo.SomeBy(entries, func(entry clineRecommendedModel) bool {
		return strings.TrimSpace(entry.ID) != ""
	})
}

// fetchClineRecommendedModels fetches the public Cline catalog and reports whether static fallback data was used.
func (f *ModelFetcher) fetchClineRecommendedModels(ctx context.Context, httpClient *httpclient.HttpClient) ([]ModelIdentify, bool) {
	fallback := clineFallbackModels()
	req := &httpclient.Request{
		Method: http.MethodGet,
		URL:    f.clineRecommendedModelsURL,
		Headers: http.Header{
			"Accept": []string{"application/json"},
		},
	}

	resp, err := httpClient.Do(ctx, req)
	if err != nil {
		slog.Warn("failed to fetch Cline recommended models", "error", err)
		return fallback, true
	}
	if resp.StatusCode != http.StatusOK {
		slog.Warn("failed to fetch Cline recommended models", "statusCode", resp.StatusCode)
		return fallback, true
	}

	var response clineRecommendedModelsResponse
	if err := json.Unmarshal(resp.Body, &response); err != nil {
		slog.Warn("failed to parse Cline recommended models", "error", err)
		return fallback, true
	}

	models := make([]ModelIdentify, 0, len(response.Recommended)+len(response.Free)+len(response.ClinePass))
	seen := make(map[string]struct{}, cap(models))
	models = appendUniqueClineModels(models, seen, response.Recommended)
	models = appendUniqueClineModels(models, seen, response.Free)

	models = appendUniqueClineModels(models, seen, response.ClinePass)
	usedFallback := !hasUsableClineModel(response.ClinePass)
	if usedFallback {
		fallbackEntries := lo.Map(fallback, func(model ModelIdentify, _ int) clineRecommendedModel {
			return clineRecommendedModel{ID: model.ID}
		})
		models = appendUniqueClineModels(models, seen, fallbackEntries)
	}

	if len(models) == 0 {
		return fallback, true
	}

	return models, usedFallback
}

func (f *ModelFetcher) tryReturnDefaultModels(ctx context.Context, channelType string) (*FetchModelsResult, bool) {
	typ := channel.Type(channelType)

	// Official-only types (claudecode, codex) should not return defaults unconditionally;
	// they only return defaults when the channel is confirmed as official (OAuth).
	if isOfficialOnlyType(typ) {
		return nil, false
	}

	models := f.getDefaultModelsByType(ctx, typ)
	if models != nil {
		return &FetchModelsResult{Models: models}, true
	}

	return nil, false
}

func fetchModelsInputMatchesChannel(input FetchModelsInput, ch *ent.Channel) bool {
	if ch == nil {
		return false
	}

	return input.ChannelType == ch.Type.String() &&
		strings.TrimRight(input.BaseURL, "/") == strings.TrimRight(ch.BaseURL, "/")
}

// 仅显式保存的 OpenAI Realtime 地址可授权复用密钥，连接默认值不参与匹配。
func fetchModelsInputMatchesOpenAIRealtime(input FetchModelsInput, ch *ent.Channel) bool {
	if ch == nil || ch.Type != channel.TypeOpenai || input.ChannelType != ch.Type.String() || ch.Settings == nil {
		return false
	}
	cfg := ch.Settings.Realtime
	if cfg == nil || !cfg.Enabled || cfg.BaseURL == "" || ValidateChannelRealtime(ch.Type, cfg) != nil {
		return false
	}
	base, err := openairt.ModelsBaseURL(cfg.BaseURL, cfg.Path)
	return err == nil && input.BaseURL == base
}

type modelFetchMode int

const (
	previewModels modelFetchMode = iota
	syncModelsNow
	syncModelsPeriodically
)

func (f *ModelFetcher) FetchModels(ctx context.Context, input FetchModelsInput) (*FetchModelsResult, error) {
	return f.fetchModels(ctx, input, previewModels)
}

//nolint:maintidx // Handles every channel type in one pass and is hard to split.
func (f *ModelFetcher) fetchModels(ctx context.Context, input FetchModelsInput, mode modelFetchMode) (*FetchModelsResult, error) {
	if input.ChannelType == channel.TypeAntigravity.String() {
		models, err := f.fetchAntigravityModels(ctx, input)
		if err != nil {
			return &FetchModelsResult{Models: []ModelIdentify{}, Error: lo.ToPtr(err.Error())}, nil
		}
		return &FetchModelsResult{Models: models}, nil
	}
	if input.ChannelType == channel.TypeVolcengine.String() {
		return &FetchModelsResult{
			Models: []ModelIdentify{},
		}, nil
	}

	if input.ChannelType == channel.TypeCline.String() {
		httpClient := f.httpClient
		if input.Proxy != nil {
			httpClient = f.httpClient.WithProxy(input.Proxy)
		}
		if input.ChannelID != nil {
			ch, err := f.channelService.entFromContext(ctx).Channel.Get(ctx, *input.ChannelID)
			if err != nil {
				return &FetchModelsResult{
					Models: []ModelIdentify{},
					Error:  lo.ToPtr(fmt.Sprintf("failed to get channel: %v", err)),
				}, nil
			}
			if input.Proxy == nil && ch.Settings != nil && ch.Settings.Proxy != nil {
				httpClient = f.httpClient.WithProxy(ch.Settings.Proxy)
			}
		}

		models, fallback := f.fetchClineRecommendedModels(ctx, httpClient)
		return &FetchModelsResult{Models: models, Fallback: fallback}, nil
	}

	if result, ok := f.tryReturnDefaultModels(ctx, input.ChannelType); ok {
		return result, nil
	}

	var (
		apiKey            string
		proxyConfig       *httpclient.ProxyConfig
		headerOverrideOps []objects.OverrideOperation
		codexChannel      *ent.Channel
		savedChannel      *ent.Channel
	)

	if input.APIKey != nil && *input.APIKey != "" {
		apiKey = *input.APIKey
	}

	proxyConfig = input.Proxy

	if input.ChannelID != nil {
		ch, err := f.channelService.entFromContext(ctx).Channel.Get(ctx, *input.ChannelID)
		if err != nil {
			return &FetchModelsResult{
				Models: []ModelIdentify{},
				Error:  lo.ToPtr(fmt.Sprintf("failed to get channel: %v", err)),
			}, nil
		}

		savedChannel = ch
		if ch.Type == channel.TypeClaudecode && apiKey == "" &&
			ch.Credentials.IsOAuth() && fetchModelsInputMatchesChannel(input, ch) {
			return f.claudeCodeCatalog(ctx, input, "", ch, mode), nil
		}

		if input.ChannelType != channel.TypeClaudecode.String() && ch.Type != channel.TypeClaudecode && ch.Credentials.IsOAuth() && (ch.Type != channel.TypeCodex ||
			(apiKey == "" && fetchModelsInputMatchesChannel(input, ch))) {
			if ch.Type == channel.TypeCodex && codex.SupportsModelCatalog(ch.BaseURL) {
				codexChannel = ch
			} else if models := f.getDefaultModelsByType(ctx, ch.Type); models != nil {
				return staticModelResult(models, ch.Type, codexCatalogUnsupportedURL), nil
			}
		}

		if apiKey == "" {
			matchesChannel := fetchModelsInputMatchesChannel(input, ch)
			if !matchesChannel && !fetchModelsInputMatchesOpenAIRealtime(input, ch) {
				return &FetchModelsResult{
					Models: []ModelIdentify{},
					Error:  lo.ToPtr("API key is required when channel type or base URL is changed"),
				}, nil
			}

			apiKey = ch.Credentials.APIKey
			if apiKey == "" && len(ch.Credentials.APIKeys) > 0 {
				apiKey = ch.Credentials.APIKeys[0]
			}
			if apiKey == "" && ch.Type == channel.TypeGeminiVertex && len(ch.Credentials.VertexAPIKeys) > 0 {
				apiKey = ch.Credentials.VertexAPIKeys[0].APIKey
			}
			input.ChannelType = ch.Type.String()
			if matchesChannel {
				input.BaseURL = ch.BaseURL
			}
		}

		if ch.Type == channel.TypeGeminiVertex {
			if credential, ok := ch.Credentials.VertexAPIKey(apiKey); ok {
				if input.ProjectID == nil || strings.TrimSpace(*input.ProjectID) == "" {
					input.ProjectID = lo.ToPtr(credential.ProjectID)
				}
				if input.Region == nil || strings.TrimSpace(*input.Region) == "" {
					input.Region = lo.ToPtr(credential.Region)
				}
			}
		}

		if ch.Settings != nil {
			if proxyConfig == nil {
				proxyConfig = ch.Settings.Proxy
			}

			headerOverrideOps = channelHeaderOverrideOperations(ch)
		}
	}

	channelType := channel.Type(input.ChannelType)
	if channelType == channel.TypeClaudecode {
		if apiKey == "" {
			return claudeCodePreset(catalogNoCredentials), nil
		}
		if isClaudeCodeCatalogCredential(apiKey) {
			return f.claudeCodeCatalog(ctx, input, apiKey, savedChannel, mode), nil
		}
	}
	thirdPartyCodexCatalog := channelType == channel.TypeCodex && codexChannel == nil && !isOAuthJSON(apiKey)

	if apiKey == "" && codexChannel == nil {
		if isQiniuChannelType(channelType) {
			return &FetchModelsResult{
				Models: qiniuFallbackModels,
			}, nil
		}
		if isOfficialOnlyType(channelType) {
			if models := f.getDefaultModelsByType(ctx, channelType); models != nil {
				return staticModelResult(models, channelType, codexCatalogNoCredentials), nil
			}
		}
		return &FetchModelsResult{
			Models: []ModelIdentify{},
			Error:  lo.ToPtr("API key is required"),
		}, nil
	}

	if codexChannel == nil && isOAuthJSON(apiKey) {
		if channelType == channel.TypeCodex && codex.SupportsModelCatalog(input.BaseURL) {
			codexChannel = &ent.Channel{
				Type: channelType, BaseURL: input.BaseURL,
				Credentials: objects.ChannelCredentials{APIKey: apiKey},
			}
		} else if models := f.getDefaultModelsByType(ctx, channelType); models != nil {
			return staticModelResult(models, channelType, codexCatalogUnsupportedURL), nil
		}
	}

	// Validate channel type
	if err := channel.TypeValidator(channelType); err != nil {
		return &FetchModelsResult{
			Models: []ModelIdentify{},
			Error:  lo.ToPtr(fmt.Sprintf("invalid channel type: %v", err)),
		}, nil
	}
	if isCommandCodeChannelType(channelType) {
		if err := validateCommandCodeBaseURL(input.BaseURL); err != nil {
			return &FetchModelsResult{
				Models: []ModelIdentify{},
				Error:  lo.ToPtr(err.Error()),
			}, nil
		}
	}

	modelsURL, authHeaders := f.prepareModelsEndpointWithVertexBinding(channelType, input.BaseURL, input.ProjectID, input.Region)

	// GitHub Copilot uses cached provider conf instead of API endpoint
	if channelType == channel.TypeGithubCopilot {
		models := f.fetchCopilotModels(ctx)
		if models == nil {
			return &FetchModelsResult{
				Models: []ModelIdentify{},
				Error:  lo.ToPtr("failed to fetch copilot models"),
			}, nil
		}
		return &FetchModelsResult{
			Models: models,
			Error:  nil,
		}, nil
	}

	req := &httpclient.Request{
		Method:  http.MethodGet,
		URL:     modelsURL,
		Headers: authHeaders,
	}
	httpClient := f.httpClient
	if proxyConfig != nil {
		httpClient = httpClient.WithProxy(proxyConfig)
	}
	if isCommandCodeChannelType(channelType) || codexChannel != nil || thirdPartyCodexCatalog {
		httpClient = httpClient.WithRejectHTTPSDowngrade()
	}

	var catalogBaseURL string
	if thirdPartyCodexCatalog {
		httpClient = httpClient.WithRejectRedirects()
		catalogBaseURL = httpModelsBaseURL(input.BaseURL)
		parsedCatalogURL, err := url.Parse(strings.TrimRight(catalogBaseURL, "/#"))
		if err != nil || (parsedCatalogURL.Scheme != "http" && parsedCatalogURL.Scheme != "https") || parsedCatalogURL.Host == "" {
			return &FetchModelsResult{
				Models: []ModelIdentify{},
				Error:  lo.ToPtr("failed to prepare Codex models request: Codex catalog URL must use HTTP or HTTPS"),
			}, nil
		}
	}

	var catalogVersion *CodexCatalogVersion
	if codexChannel != nil || thirdPartyCodexCatalog {
		if mode != syncModelsPeriodically && f.channelService != nil {
			f.channelService.refreshCodexRelease(ctx)
		}
		version := f.channelService.resolveCodexClientVersion(headerOverrideOps)
		catalogVersion = &version
	}
	parse := func(body []byte) ([]ModelIdentify, error) {
		return f.parseModelsResponse(channelType, body)
	}
	if codexChannel != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		var err error
		req, err = f.prepareCodexModelsRequest(ctx, codexChannel, httpClient, catalogVersion.Version)
		if err != nil {
			return &FetchModelsResult{Models: f.getDefaultModelsByType(ctx, channel.TypeCodex), Fallback: true}, nil
		}
		parse = parseCodexModels
	} else if thirdPartyCodexCatalog {
		var err error
		req, err = codex.ModelsRequest(ctx, oauth.NewAPIKeyTokenProvider(func(context.Context) string {
			return apiKey
		}), catalogBaseURL, catalogVersion.Version)
		if err != nil {
			return &FetchModelsResult{Models: []ModelIdentify{}, Error: lo.ToPtr(fmt.Sprintf("failed to prepare Codex models request: %v", err))}, nil
		}
		parse = parseThirdPartyCodexModels
	} else if isCommandCodeChannelType(channelType) {
		// Command Code authenticates with a Bearer API key, never X-Api-Key.
		req.Headers.Set("Authorization", "Bearer "+apiKey)
	} else if isOpencodeChannelType(channelType) {
		// OpenCode Console model listing accepts Authorization: Bearer (or x-api-key);
		// send Bearer directly so Anthropic channels do not spend an unauthorized probe.
		req.Headers.Set("Authorization", "Bearer "+apiKey)
	} else if channelType.UsesAnthropicModelAPI() {
		req.Headers.Set("X-Api-Key", apiKey)
	} else if channelType.IsGemini() {
		req.Headers.Set("X-Goog-Api-Key", apiKey)
	} else {
		req.Headers.Set("Authorization", "Bearer "+apiKey)
	}

	if req.Headers == nil {
		req.Headers = make(http.Header)
	}
	// Channel header overrides win over the standard auth headers, matching the
	// chat/completion path.
	ApplyModelFetchHeaderOverrides(req.Headers, headerOverrideOps)
	if catalogVersion != nil {
		// Keep the query and version header aligned, including after copy or rename.
		// A deleted header remains absent.
		if _, ok := req.Headers["Version"]; ok {
			req.Headers.Set("Version", catalogVersion.Version)
		}
	}

	if channelType.IsGemini() {
		models, err := f.fetchGeminiModels(ctx, httpClient, req)
		if err != nil {
			return &FetchModelsResult{
				Models: []ModelIdentify{},
				Error:  lo.ToPtr(fmt.Sprintf("failed to fetch models: %v", err)),
			}, nil
		}

		return &FetchModelsResult{
			Models: lo.Uniq(models),
			Error:  nil,
		}, nil
	}

	execute := httpClient.Do
	if channelType.UsesAnthropicModelAPI() && !isCommandCodeChannelType(channelType) && !isOpencodeChannelType(channelType) {
		execute = func(ctx context.Context, req *httpclient.Request) (*httpclient.Response, error) {
			resp, err := httpClient.Do(ctx, req)
			if err != nil || resp.StatusCode != http.StatusOK {
				req.Headers.Del("X-Api-Key")
				req.Headers.Set("Authorization", "Bearer "+apiKey)
				return httpClient.Do(ctx, req)
			}
			return resp, nil
		}
	}
	models, err := fetchModels(ctx, req, execute, parse)
	if err != nil {
		if codexChannel != nil {
			return &FetchModelsResult{Models: f.getDefaultModelsByType(ctx, channel.TypeCodex), Fallback: true}, nil
		}
		if isQiniuChannelType(channelType) {
			return &FetchModelsResult{
				Models: qiniuFallbackModels,
			}, nil
		}
		return &FetchModelsResult{
			Models: []ModelIdentify{},
			Error:  lo.ToPtr(fmt.Sprintf("failed to fetch models: %v", err)),
		}, nil
	}

	if isCommandCodeChannelType(channelType) {
		models = filterCommandCodeModels(channelType, models)
	}

	return &FetchModelsResult{
		Models:              models,
		Error:               nil,
		CodexCatalogVersion: catalogVersion,
	}, nil
}

func fetchModels(
	ctx context.Context,
	req *httpclient.Request,
	execute func(context.Context, *httpclient.Request) (*httpclient.Response, error),
	parse func([]byte) ([]ModelIdentify, error),
) ([]ModelIdentify, error) {
	resp, err := execute(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status: %d", resp.StatusCode)
	}
	models, err := parse(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to parse models response: %w", err)
	}
	return lo.Uniq(models), nil
}

func (f *ModelFetcher) prepareCodexModelsRequest(ctx context.Context, ch *ent.Channel, client *httpclient.HttpClient, version string) (*httpclient.Request, error) {
	creds, err := ch.Credentials.ResolveOAuthCredentials()
	if err != nil {
		return nil, err
	}
	params := codex.TokenProviderParams{Credentials: creds, HTTPClient: client}
	if ch.ID != 0 {
		params.OnRefreshed = f.channelService.onTokenRefreshed(ch)
	}
	return codex.ModelsRequest(ctx, codex.NewTokenProvider(params), ch.BaseURL, version)
}

func parseCodexModels(body []byte) ([]ModelIdentify, error) {
	ids, err := codex.ParseModelCatalog(body)
	if err != nil {
		return nil, err
	}
	return lo.Map(ids, func(id string, _ int) ModelIdentify { return ModelIdentify{ID: id} }), nil
}

func parseThirdPartyCodexModels(body []byte) ([]ModelIdentify, error) {
	ids, err := codex.ParseThirdPartyModelCatalog(body)
	if err != nil {
		return nil, err
	}
	return lo.Map(ids, func(id string, _ int) ModelIdentify { return ModelIdentify{ID: id} }), nil
}

type geminiListModelsResponse struct {
	Models        []GeminiModelResponse `json:"models"`
	NextPageToken string                `json:"nextPageToken"`
}

func (f *ModelFetcher) fetchGeminiModels(ctx context.Context, httpClient *httpclient.HttpClient, req *httpclient.Request) ([]ModelIdentify, error) {
	const maxPages = 50
	const pageSize = 1000

	allModels := make([]ModelIdentify, 0, 128)
	pageToken := ""
	seenTokens := make(map[string]struct{}, 8)

	for i := 0; i < maxPages; i++ {
		pageURL, err := withGeminiModelsPagination(req.URL, pageSize, pageToken)
		if err != nil {
			return nil, err
		}

		req.URL = pageURL

		resp, err := httpClient.Do(ctx, req)
		if err != nil {
			return nil, err
		}

		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("unexpected status: %s", resp.RawResponse.Status)
		}

		var page geminiListModelsResponse
		if err := json.Unmarshal(resp.Body, &page); err != nil {
			models, parseErr := f.parseModelsResponse(channel.TypeGemini, resp.Body)
			if parseErr != nil {
				return nil, fmt.Errorf("failed to parse models response: paginated unmarshal: %w; fallback parse: %w", err, parseErr)
			}
			allModels = append(allModels, models...)
			return allModels, nil
		}

		for _, model := range page.Models {
			allModels = append(allModels, ModelIdentify{
				ID: strings.TrimPrefix(model.Name, "models/"),
			})
		}

		if page.NextPageToken == "" {
			return allModels, nil
		}

		if _, ok := seenTokens[page.NextPageToken]; ok {
			return allModels, nil
		}

		seenTokens[page.NextPageToken] = struct{}{}
		pageToken = page.NextPageToken
	}

	return allModels, nil
}

func withGeminiModelsPagination(modelsURL string, pageSize int, pageToken string) (string, error) {
	parsed, err := url.Parse(modelsURL)
	if err != nil {
		return "", err
	}

	query := parsed.Query()
	if pageSize > 0 {
		query.Set("pageSize", strconv.Itoa(pageSize))
	}
	if pageToken != "" {
		query.Set("pageToken", pageToken)
	} else {
		query.Del("pageToken")
	}

	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

// prepareModelsEndpoint returns the models endpoint URL and auth headers for the given channel type.
func (f *ModelFetcher) prepareModelsEndpoint(channelType channel.Type, baseURL string) (string, http.Header) {
	return f.prepareModelsEndpointWithVertexBinding(channelType, baseURL, nil, nil)
}

func (f *ModelFetcher) prepareModelsEndpointWithVertexBinding(channelType channel.Type, baseURL string, projectID, region *string) (string, http.Header) {
	headers := make(http.Header)

	baseURL = strings.TrimSuffix(baseURL, "/")

	useRawURL := false

	if before, ok := strings.CutSuffix(baseURL, "#"); ok {
		baseURL = before
		useRawURL = true
	}

	baseURL = httpModelsBaseURL(baseURL)

	switch {
	case isOpencodeChannelType(channelType):
		if useRawURL {
			return baseURL + "/models", headers
		}

		baseURL = strings.TrimSuffix(baseURL, "/openai/v1")
		baseURL = strings.TrimSuffix(baseURL, "/openai")
		baseURL = strings.TrimSuffix(baseURL, "/anthropic/v1")
		baseURL = strings.TrimSuffix(baseURL, "/anthropic")

		if strings.HasSuffix(baseURL, "/v1") {
			return baseURL + "/models", headers
		}

		return baseURL + "/v1/models", headers
	case channelType.IsAnthropic() || channelType == channel.TypeClaudecode:
		headers.Set("Anthropic-Version", "2023-06-01")

		baseURL = strings.TrimSuffix(baseURL, "/anthropic")
		baseURL = strings.TrimSuffix(baseURL, "/claude")

		if useRawURL {
			return baseURL + "/models", headers
		}

		if strings.HasSuffix(baseURL, "/v1") {
			return baseURL + "/models", headers
		}

		return baseURL + "/v1/models", headers
	case channelType == channel.TypeZhipuAnthropic || channelType == channel.TypeZaiAnthropic:
		if useRawURL {
			return baseURL + "/models", headers
		}

		baseURL = strings.TrimSuffix(baseURL, "/anthropic")

		if strings.HasSuffix(baseURL, "/v1") {
			return baseURL + "/models", headers
		}

		return baseURL + "/paas/v4/models", headers
	case channelType == channel.TypeZai || channelType == channel.TypeZhipu:
		if useRawURL {
			return baseURL + "/models", headers
		}

		baseURL = strings.TrimSuffix(baseURL, "/v4")

		if strings.HasSuffix(baseURL, "/v1") {
			return baseURL + "/models", headers
		}

		return baseURL + "/v4/models", headers
	case channelType == channel.TypeDoubao || channelType == channel.TypeVolcengine:
		baseURL = strings.TrimSuffix(baseURL, "/v3")

		return baseURL + "/v3/models", headers
	case channelType == channel.TypeDoubaoAnthropic:
		baseURL = strings.TrimSuffix(baseURL, "/compatible")

		return baseURL + "/v3/models", headers
	case isCommandCodeChannelType(channelType):
		baseURL = strings.TrimSuffix(baseURL, "/anthropic")
		baseURL = strings.TrimSuffix(baseURL, "/claude")

		if useRawURL {
			return baseURL + "/models", headers
		}

		if strings.HasSuffix(baseURL, "/v1") {
			return baseURL + "/models", headers
		}

		return baseURL + "/v1/models", headers
	case channelType.IsAnthropicLike():
		baseURL = strings.TrimSuffix(baseURL, "/anthropic")
		baseURL = strings.TrimSuffix(baseURL, "/claude")

		if strings.HasSuffix(baseURL, "/v1") {
			return baseURL + "/models", headers
		}

		return baseURL + "/v1/models", headers
	case channelType == channel.TypeGeminiVertex:
		if projectID != nil && region != nil {
			project := strings.TrimSpace(*projectID)
			location := strings.TrimSpace(*region)
			if project != "" && location != "" {
				return fmt.Sprintf("%s/projects/%s/locations/%s/publishers/google/models", baseURL, url.PathEscape(project), url.PathEscape(location)), headers
			}
		}
		if strings.HasSuffix(baseURL, "/v1") {
			return baseURL + "/models", headers
		}

		return baseURL + "/v1/models", headers
	case channelType.IsGemini():
		if useRawURL || strings.Contains(baseURL, "/v1") {
			return strings.TrimRight(baseURL, "/") + "/models", headers
		}

		return baseURL + "/v1beta/models", headers
	case channelType == channel.TypeGithub:
		// GitHub Models uses a separate catalog endpoint
		return "https://models.github.ai/catalog/models", headers
	case channelType == channel.TypeGithubCopilot:
		// GitHub Copilot models are fetched from cached provider conf, not via API endpoint
		// Return empty URL to indicate no direct model API - use fetchCopilotModels instead
		return "", headers
	default:
		if channelType == channel.TypeMistralVibe {
			headers.Set("User-Agent", mistralvibe.DefaultUserAgent)
		}
		if useRawURL {
			return baseURL + "/models", headers
		}

		if strings.Contains(baseURL, "/v1") {
			return baseURL + "/models", headers
		}

		return baseURL + "/v1/models", headers
	}
}

// httpModelsBaseURL converts a channel's WebSocket endpoint to the matching
// HTTP endpoint used by the provider's model listing API.
func httpModelsBaseURL(baseURL string) string {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return baseURL
	}

	switch parsed.Scheme {
	case "ws":
		parsed.Scheme = "http"
	case "wss":
		parsed.Scheme = "https"
	}

	return parsed.String()
}

type GeminiModelResponse struct {
	Name        string `json:"name"`
	BaseModelID string `json:"baseModelId"`
	Version     string `json:"version"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
}

type commonModelsResponse struct {
	Data   []json.RawMessage     `json:"data"`
	Models []GeminiModelResponse `json:"models"`
}

var jsonArrayRegex = regexp.MustCompile(`\[[^\]]*\]`)

// ExtractJSONArray uses regex to extract JSON array from body and unmarshal to target.
func ExtractJSONArray(body []byte, target any) error {
	matches := jsonArrayRegex.FindAll(body, -1)
	if len(matches) == 0 {
		return fmt.Errorf("no JSON array found in response")
	}

	for _, match := range matches {
		if err := json.Unmarshal(match, target); err == nil {
			return nil
		}
	}

	return fmt.Errorf("failed to unmarshal any JSON array")
}

// opencodeModelAPIKeys maps each OpenCode Console channel type to the protocol
// families its discovery should sync. The inference model list reports each
// model's protocols in its "api" object; the OpenAI-compatible channel syncs
// chat-completions and embeddings models, while responses-only models belong on
// the dedicated responses channel so endpoint selection never pairs a model
// with an unsupported protocol route.
var opencodeModelAPIKeys = map[channel.Type][]string{
	channel.TypeOpencode:          {"chat-completions", "embeddings"},
	channel.TypeOpencodeResponses: {"responses"},
	channel.TypeOpencodeAnthropic: {"messages"},
}

func filterOpencodeModelItems(channelType channel.Type, items []json.RawMessage) ([]json.RawMessage, error) {
	allowed := opencodeModelAPIKeys[channelType]
	if len(allowed) == 0 {
		return items, nil
	}

	filtered := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var model struct {
			API map[string]json.RawMessage `json:"api"`
		}
		if err := json.Unmarshal(item, &model); err != nil {
			return nil, fmt.Errorf("failed to parse OpenCode model API metadata: %w", err)
		}

		// Minimal/outage model lists may omit api metadata; keep those rows so
		// an upstream metadata outage does not empty the model sync.
		if len(model.API) == 0 {
			filtered = append(filtered, item)
			continue
		}

		for _, key := range allowed {
			if _, ok := model.API[key]; ok {
				filtered = append(filtered, item)
				break
			}
		}
	}

	return filtered, nil
}

// parseModelsResponse parses the models response from the provider API.
func (f *ModelFetcher) parseModelsResponse(channelType channel.Type, body []byte) ([]ModelIdentify, error) {
	rawItems, geminiModels, err := extractRawModelResponse(body)
	if err != nil {
		return nil, err
	}

	if isOpencodeChannelType(channelType) {
		rawItems, err = filterOpencodeModelItems(channelType, rawItems)
		if err != nil {
			return nil, err
		}
	}

	models := make([]ModelIdentify, 0, len(rawItems)+len(geminiModels))
	for _, rawItem := range rawItems {
		var model struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rawItem, &model); err != nil {
			return nil, fmt.Errorf("failed to parse model: %w", err)
		}
		models = append(models, ModelIdentify{ID: model.ID})
	}

	for _, model := range geminiModels {
		// remove "models/" prefix for gemini.
		models = append(models, ModelIdentify{ID: strings.TrimPrefix(model.Name, "models/")})
	}

	if supportsEndpointPricing(channelType) {
		prices := extractModelPricingFromRawItems(rawItems, models[:len(rawItems)])
		for i := range models {
			models[i].Pricing = prices[models[i].ID]
		}
	}

	return models, nil
}
