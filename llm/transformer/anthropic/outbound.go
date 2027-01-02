package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	// Import bedrock package to register its decoder.
	"github.com/samber/lo"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	_ "github.com/looplj/axonhub/llm/bedrock"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/internal/pkg/xjson"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/vertex"
)

func init() {
	httpclient.RegisterMergeWithAppendHeaders("Anthropic-Beta")
}

// PlatformType represents the platform type for Anthropic API.
type PlatformType string

const (
	PlatformDirect      PlatformType = "direct"      // Direct Anthropic API
	PlatformBedrock     PlatformType = "bedrock"     // AWS Bedrock
	PlatformVertex      PlatformType = "vertex"      // Google Vertex AI
	PlatformDeepSeek    PlatformType = "deepseek"    // DeepSeek with Anthropic format
	PlatformDoubao      PlatformType = "doubao"      // Doubao with Anthropic format
	PlatformMoonshot    PlatformType = "moonshot"    // Moonshot with Anthropic format
	PlatformZhipu       PlatformType = "zhipu"       // Zhipu with Anthropic format
	PlatformZai         PlatformType = "zai"         // Zai with Anthropic format
	PlatformLongCat     PlatformType = "longcat"     // LongCat with Anthropic format (Bearer auth)
	PlatformClaudeCode  PlatformType = "claudecode"  // Claude Code CLI
	PlatformOllama      PlatformType = "ollama"      // Ollama with Anthropic format (Bearer auth)
	PlatformCommandCode PlatformType = "commandcode" // Command Code provider (Bearer auth)
	PlatformOpenCode    PlatformType = "opencode"    // OpenCode Console provider (Bearer auth)
)

// Config holds all configuration for the Anthropic outbound transformer.
type Config struct {
	// Platform configuration
	Type PlatformType `json:"type"`

	Region string `json:"region,omitempty"` // For Vertex

	ProjectID string `json:"project_id,omitempty"` // For Vertex

	JSONData string `json:"json_data,omitempty"` // For Vertex

	// BaseURL is the base URL for the Anthropic API, required.
	BaseURL string `json:"base_url,omitempty"`

	// APIKeyProvider provides API keys for authentication, required.
	APIKeyProvider auth.APIKeyProvider `json:"-"`

	// EndpointPath is an optional custom path override for this endpoint.
	// When set, it replaces the default API path (e.g., "/messages").
	// Must start with "/". Skips default version normalization when set.
	EndpointPath string `json:"endpoint_path,omitempty"`

	// Thinking configuration
	// Maps ReasoningEffort values to Anthropic thinking budget tokens
	ReasoningEffortToBudget map[string]int64 `json:"reasoning_effort_to_budget,omitempty"`

	// OmitImplicitBudgetWithEffort keeps native output_config.effort without
	// adding a conflicting budget_tokens on providers such as Bailian.
	OmitImplicitBudgetWithEffort bool `json:"omit_implicit_budget_with_effort,omitempty"`
}

// OutboundTransformer implements transformer.Outbound for Anthropic format.
type OutboundTransformer struct {
	config *Config
}

var _ transformer.PassThroughOutbound = (*OutboundTransformer)(nil)

// NewOutboundTransformer creates a new Anthropic OutboundTransformer with legacy parameters.
// Deprecated: Use NewOutboundTransformerWithConfig instead.
func NewOutboundTransformer(baseURL, apiKey string) (transformer.Outbound, error) {
	config := &Config{
		Type:           PlatformDirect,
		BaseURL:        baseURL,
		APIKeyProvider: auth.NewStaticKeyProvider(apiKey),
	}

	return NewOutboundTransformerWithConfig(config)
}

// NewOutboundTransformerWithConfig creates a new Anthropic OutboundTransformer with unified configuration.
func NewOutboundTransformerWithConfig(config *Config) (transformer.Outbound, error) {
	var t transformer.Outbound = &OutboundTransformer{
		config: config,
	}

	if config.Type == PlatformVertex {
		executor, err := vertex.NewExecutorFromJSON(config.Region, config.ProjectID, config.JSONData)
		if err != nil {
			return nil, fmt.Errorf("failed to create vertex transformer: %w", err)
		}

		t = &VertexTransformer{
			Outbound: t,
			executor: executor,
		}
	}

	// For Vertex/Bedrock, don't normalize with version - they have special URL formats
	//nolint:exhaustive // Checked.
	switch config.Type {
	case PlatformVertex, PlatformBedrock:
		config.BaseURL = transformer.NormalizeBaseURL(config.BaseURL, "")
	default:
		if config.EndpointPath != "" {
			config.BaseURL = transformer.NormalizeBaseURL(config.BaseURL, "")
		} else {
			config.BaseURL = transformer.NormalizeBaseURL(config.BaseURL, "v1")
		}
	}

	return t, nil
}

// APIFormat returns the API format of the transformer.
func (t *OutboundTransformer) APIFormat() llm.APIFormat {
	return llm.APIFormatAnthropicMessage
}

// TransformPassThroughRequest builds an Anthropic Messages HTTP request directly
// from the raw inbound payload without converting through llm.Request.
// Managed platforms (Bedrock/Vertex) return (nil, nil) because they require
// request body rewrites.
func (t *OutboundTransformer) TransformPassThroughRequest(
	ctx context.Context,
	rawReq *httpclient.Request,
	model string,
	stream *bool,
) (*httpclient.Request, error) {
	if t.config.Type == PlatformBedrock || t.config.Type == PlatformVertex {
		return nil, nil
	}

	if rawReq == nil {
		return nil, fmt.Errorf("chat completion request is nil")
	}

	if model == "" {
		return nil, fmt.Errorf("model is required")
	}

	var apiKey string
	if t.config.APIKeyProvider != nil {
		apiKey = t.config.APIKeyProvider.Get(ctx)
	}

	url, err := t.buildFullRequestURL(&llm.Request{Model: model, Stream: stream})
	if err != nil {
		return nil, fmt.Errorf("failed to build platform URL: %w", err)
	}

	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")
	headers.Set("Anthropic-Version", "2023-06-01")

	if t.config.Type == PlatformDirect {
		hasLegacyWebSearch := false
		gjson.GetBytes(rawReq.Body, "tools").ForEach(func(_, tool gjson.Result) bool {
			if tool.Get("type").String() == ToolTypeWebSearch20250305 {
				hasLegacyWebSearch = true
				return false
			}
			return true
		})
		if hasLegacyWebSearch {
			headers.Add("Anthropic-Beta", "web-search-2025-03-05")
		}
	}

	var authConfig *httpclient.AuthConfig
	if apiKey != "" {
		if t.config.Type == PlatformLongCat || t.config.Type == PlatformOllama || t.config.Type == PlatformCommandCode {
			authConfig = &httpclient.AuthConfig{
				Type:   httpclient.AuthTypeBearer,
				APIKey: apiKey,
			}
		} else {
			authConfig = &httpclient.AuthConfig{
				Type:      httpclient.AuthTypeAPIKey,
				APIKey:    apiKey,
				HeaderKey: "X-API-Key",
			}
		}
	}

	return &httpclient.Request{
		Method:    http.MethodPost,
		URL:       url,
		Headers:   headers,
		Body:      rawReq.Body,
		Auth:      authConfig,
		APIFormat: string(llm.APIFormatAnthropicMessage),
	}, nil
}

// TransformRequest transforms ChatCompletionRequest to Anthropic HTTP request.
func (t *OutboundTransformer) TransformRequest(
	ctx context.Context,
	llmReq *llm.Request,
) (*httpclient.Request, error) {
	if llmReq == nil {
		return nil, fmt.Errorf("chat completion request is nil")
	}

	// Get API key from provider (Vertex/ClaudeCode use OAuth, not API keys)
	var apiKey string
	if t.config.APIKeyProvider != nil {
		apiKey = t.config.APIKeyProvider.Get(ctx)
	}

	//nolint:exhaustive // Checked.
	switch llmReq.RequestType {
	case llm.RequestTypeChat, "":
		// continue
	case llm.RequestTypeCompact:
		return nil, fmt.Errorf("%w: compact is only supported by OpenAI Responses API", transformer.ErrInvalidRequest)
	default:
		return nil, fmt.Errorf("%w: %s is not supported", transformer.ErrInvalidRequest, llmReq.RequestType)
	}

	// Validate required fields
	if llmReq.Model == "" {
		return nil, fmt.Errorf("model is required")
	}

	if len(llmReq.Messages) == 0 {
		return nil, fmt.Errorf("%w: messages are required", transformer.ErrInvalidRequest)
	}

	// Validate max_tokens
	if llmReq.MaxTokens != nil && *llmReq.MaxTokens <= 0 {
		return nil, fmt.Errorf("%w: max_tokens must be positive", transformer.ErrInvalidRequest)
	}

	if err := validateUnsupportedContentParts(llmReq.Messages); err != nil {
		return nil, err
	}

	// Content parts without an Anthropic equivalent are dropped during the
	// conversion below. Reject a message left without any content instead of
	// forwarding "content": null, which Anthropic rejects with an error that
	// never names the unsupported part.
	if err := validateDroppedContentParts(llmReq.Messages); err != nil {
		return nil, err
	}

	// A native web search tool with a version this package does not know is not
	// downgraded to another API contract. The unified request can be filled from
	// public JSON, so reject it here with the explicit invalid-request error.
	if supportsAnthropicNativeTools(t.config) {
		if err := validateNativeWebSearchToolVersions(llmReq.Tools); err != nil {
			return nil, err
		}
	}

	// Convert to Anthropic request format
	anthropicReq := convertToAnthropicRequestWithConfig(llmReq, t.config)

	// System and developer messages are extracted into the top-level system
	// prompt. When the request carries nothing else there is no conversation
	// turn left, and Anthropic rejects the empty messages array with an error
	// that does not mention the developer role. Fail here with a clear reason.
	if len(anthropicReq.Messages) == 0 {
		return nil, fmt.Errorf("%w: messages must contain at least one user or assistant message; system and developer messages are converted to the system prompt", transformer.ErrInvalidRequest)
	}

	// Anthropic supports two prompt-caching modes (see
	// https://docs.claude.com/en/docs/build-with-claude/prompt-caching):
	//   1. Automatic caching: a single top-level cache_control field. Anthropic
	//      itself manages the breakpoint placement, so we forward it untouched
	//      and intentionally skip our own breakpoint optimization pipeline.
	//   2. Explicit cache breakpoints: per-block cache_control fields. We run
	//      our optimization pipeline only in this mode.
	//   3. Converted requests without cache metadata: opt into Anthropic's
	//      automatic caching because non-Anthropic protocols have no equivalent
	//      cache-control field to carry through the unified request.
	if anthropicReq.CacheControl == nil {
		if countCacheControls(anthropicReq) > 0 {
			optimizeCacheControl(anthropicReq)
		} else if shouldEnableAutomaticCacheControl(llmReq) {
			anthropicReq.CacheControl = &CacheControl{Type: "ephemeral"}
		}
	}

	//nolint:exhaustive // Checked.
	switch t.config.Type {
	case PlatformVertex, PlatformBedrock:
		if !moveTopLevelCacheControlToLastBlock(anthropicReq) {
			return nil, fmt.Errorf("%w: cannot safely place top-level cache control on managed Anthropic platform", transformer.ErrInvalidRequest)
		}
	}

	// Determine endpoint based on platform
	url, err := t.buildFullRequestURL(llmReq)
	if err != nil {
		return nil, fmt.Errorf("failed to build platform URL: %w", err)
	}

	// Prepare headers
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")

	//nolint:exhaustive // Checked.
	switch t.config.Type {
	case PlatformBedrock:
		headers.Set("Anthropic-Version", "bedrock-2023-05-31")

		anthropicReq.AnthropicVersion = "bedrock-2023-05-31"
		// Clear the model as it's not used with Bedrock
		anthropicReq.Model = ""
		// Clear stream as it's not used with Bedrock
		anthropicReq.Stream = nil
	case PlatformVertex:
		headers.Set("Anthropic-Version", "vertex-2023-10-16")
	default:
		headers.Set("Anthropic-Version", "2023-06-01")
	}

	// Apply platform-specific transformations
	body, err := json.Marshal(anthropicReq)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal anthropic request: %w", err)
	}

	// Add beta header for web search feature only when:
	// 1. The legacy native web search tool is present. Versioned tools that do not
	//    need the 2025-03-05 beta (for example web_search_20260209) are sent
	//    without it, and
	// 2. Platform is direct Anthropic API or Bedrock (not Vertex which may not support this beta)
	if containsLegacyNativeWebSearchTool(anthropicReq.Tools) {
		//nolint:exhaustive // Checked.
		switch t.config.Type {
		case PlatformDirect, PlatformOpenCode:
			headers.Add("Anthropic-Beta", "web-search-2025-03-05")
		case PlatformBedrock:
			anthropicReq.AnthropicBeta = append(anthropicReq.AnthropicBeta, "web-search-2025-03-05")
		}
	}

	// Prepare authentication
	var authConfig *httpclient.AuthConfig

	if apiKey != "" {
		// LongCat, Ollama, and OpenCode Console use Bearer token authentication instead of X-API-Key
		if t.config.Type == PlatformLongCat || t.config.Type == PlatformOllama || t.config.Type == PlatformBedrock || t.config.Type == PlatformCommandCode || t.config.Type == PlatformOpenCode {
			authConfig = &httpclient.AuthConfig{
				Type:   httpclient.AuthTypeBearer,
				APIKey: apiKey,
			}
		} else {
			authConfig = &httpclient.AuthConfig{
				Type:      httpclient.AuthTypeAPIKey,
				APIKey:    apiKey,
				HeaderKey: "X-API-Key",
			}
		}
	}

	return &httpclient.Request{
		Method:    http.MethodPost,
		URL:       url,
		Headers:   headers,
		Body:      body,
		Auth:      authConfig,
		APIFormat: string(llm.APIFormatAnthropicMessage),
		Metadata:  nil,
	}, nil
}

func shouldEnableAutomaticCacheControl(req *llm.Request) bool {
	if req == nil {
		return false
	}

	return req.APIFormat != "" && req.APIFormat != llm.APIFormatAnthropicMessage
}

// buildFullRequestURL constructs the appropriate URL based on the platform.
func (t *OutboundTransformer) buildFullRequestURL(chatReq *llm.Request) (string, error) {
	//nolint:exhaustive // Checked.
	switch t.config.Type {
	case PlatformBedrock:
		// Bedrock URL format: /model/{model}/invoke or /model/{model}/invoke-with-response-stream
		var endpoint string
		if chatReq.Stream != nil && *chatReq.Stream {
			endpoint = fmt.Sprintf("/model/%s/invoke-with-response-stream", chatReq.Model)
		} else {
			endpoint = fmt.Sprintf("/model/%s/invoke", chatReq.Model)
		}

		return t.config.BaseURL + endpoint, nil

	case PlatformVertex:
		// Vertex AI URL format: /v1/projects/{project}/locations/{region}/publishers/anthropic/models/{model}:rawPredict
		if t.config.ProjectID == "" {
			return "", fmt.Errorf("project ID is required for Vertex AI")
		}

		if t.config.Region == "" {
			return "", fmt.Errorf("region is required for Vertex AI")
		}

		var specifier string
		if chatReq.Stream != nil && *chatReq.Stream {
			specifier = "streamRawPredict"
		} else {
			specifier = "rawPredict"
		}

		endpoint := fmt.Sprintf("/v1/projects/%s/locations/%s/publishers/anthropic/models/%s:%s",
			t.config.ProjectID, t.config.Region, chatReq.Model, specifier)

		return t.config.BaseURL + endpoint, nil

	default:
		// BaseURL is already normalized with version in NewOutboundTransformerWithConfig
		if t.config.EndpointPath != "" {
			return t.config.BaseURL + t.config.EndpointPath, nil
		}

		return t.config.BaseURL + "/messages", nil
	}
}

// TransformResponse transforms Anthropic HTTP response to ChatCompletionResponse.
func (t *OutboundTransformer) TransformResponse(
	ctx context.Context,
	httpResp *httpclient.Response,
) (*llm.Response, error) {
	if httpResp == nil {
		return nil, fmt.Errorf("http response is nil")
	}

	// Check for HTTP error status
	if httpResp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP error %d", httpResp.StatusCode)
	}

	// Check for empty response body
	if len(httpResp.Body) == 0 {
		return nil, fmt.Errorf("response body is empty")
	}

	var anthropicResp Message

	err := json.Unmarshal(httpResp.Body, &anthropicResp)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal anthropic response: %w", err)
	}

	// Convert to ChatCompletionResponse
	chatResp := convertToLlmResponse(&anthropicResp, t.config.Type)

	return chatResp, nil
}

// AggregateStreamChunks aggregates Anthropic streaming response chunks into a complete response.
func (t *OutboundTransformer) AggregateStreamChunks(
	ctx context.Context, _ *httpclient.Request,
	chunks []*httpclient.StreamEvent,
) ([]byte, llm.ResponseMeta, error) {
	return AggregateStreamChunks(ctx, chunks, t.config.Type)
}

// SetAPIKey updates the API key.
func (t *OutboundTransformer) SetAPIKey(apiKey string) {
	t.config.APIKeyProvider = auth.NewStaticKeyProvider(apiKey)
}

// SetBaseURL updates the base URL.
func (t *OutboundTransformer) SetBaseURL(baseURL string) {
	t.config.BaseURL = baseURL
}

// SetConfig updates the entire configuration.
func (t *OutboundTransformer) SetConfig(config *Config) {
	if config == nil {
		config = &Config{Type: PlatformDirect}
	}

	t.config = config
}

// GetConfig returns the current configuration.
func (t *OutboundTransformer) GetConfig() *Config {
	return t.config
}

// GetPlatformConfig returns the current platform configuration (for backward compatibility).
// Deprecated: Use GetConfig instead.
func (t *OutboundTransformer) GetPlatformConfig() *Config {
	return t.config
}

// TransformError transforms HTTP error response to unified error response for Anthropic.
func (t *OutboundTransformer) TransformError(ctx context.Context, rawErr *httpclient.Error) *llm.ResponseError {
	if rawErr == nil {
		return &llm.ResponseError{
			StatusCode: http.StatusInternalServerError,
			Detail: llm.ErrorDetail{
				Message: "Request failed.",
				Type:    "api_error",
			},
		}
	}

	aErr, err := xjson.To[AnthropicError](rawErr.Body)
	if err == nil && aErr.Error.Message != "" {
		// Successfully parsed as Anthropic error format
		return &llm.ResponseError{
			StatusCode: rawErr.StatusCode,
			Detail: llm.ErrorDetail{
				Type:      "api_error",
				Message:   aErr.Error.Message,
				RequestID: aErr.RequestID,
			},
		}
	}

	return &llm.ResponseError{
		StatusCode: rawErr.StatusCode,
		Detail: llm.ErrorDetail{
			Message:   lo.Ternary(string(rawErr.Body) != "", strings.TrimSpace(string(rawErr.Body)), http.StatusText(rawErr.StatusCode)),
			Type:      "api_error",
			Code:      http.StatusText(rawErr.StatusCode),
			Param:     "",
			RequestID: "",
		},
	}
}

// containsLegacyNativeWebSearchTool checks whether the Anthropic tools slice
// contains the original native web search tool, which still needs the
// web-search-2025-03-05 beta header. Newer versions are sent without it.
func containsLegacyNativeWebSearchTool(tools []Tool) bool {
	for _, tool := range tools {
		if tool.Type == ToolTypeWebSearch20250305 {
			return true
		}
	}

	return false
}
