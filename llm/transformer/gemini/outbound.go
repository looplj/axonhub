package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

const (
	// DefaultBaseURL is the default base URL for Gemini API.
	DefaultBaseURL = "https://generativelanguage.googleapis.com"

	// DefaultAPIVersion is the default API version.
	DefaultAPIVersion = "v1beta"

	// PlatformVertex indicates Vertex AI platform.
	PlatformVertex = "vertex"
)

// Config holds all configuration for the Gemini outbound transformer.
type Config struct {
	// BaseURL is the base URL for the Gemini API.
	BaseURL string `json:"base_url,omitempty"`

	// BaseURLProvider can select a request-specific base URL after the API key
	// provider has selected a credential.
	BaseURLProvider func(context.Context) string `json:"-"`

	// CredentialResolver selects authentication and its resource root together.
	CredentialResolver func(context.Context) (string, *httpclient.AuthConfig, error) `json:"-"`

	// APIKeyProvider provides API keys for authentication.
	APIKeyProvider auth.APIKeyProvider `json:"-"`

	// EndpointPath is an optional custom path override for this endpoint.
	// When set, it replaces the default API path.
	// Must start with "/". Skips default version normalization when set.
	EndpointPath string `json:"endpoint_path,omitempty"`

	// APIVersion is the API version to use.
	APIVersion string `json:"api_version,omitempty"`

	// PlatformType distinguishes different platform configurations (e.g., "vertex").
	PlatformType string `json:"platform_type,omitempty"`

	// ReasoningEffortToBudget maps reasoning effort levels to thinking budget tokens.
	ReasoningEffortToBudget map[string]int64 `json:"reasoning_effort_to_budget,omitempty"`
}

// OutboundTransformer implements transformer.Outbound for Gemini format.
type OutboundTransformer struct {
	config Config
}

var _ transformer.PassThroughOutbound = (*OutboundTransformer)(nil)

// CredentialResolver allows peer endpoints to share the snapshot's token cache.
func (t *OutboundTransformer) CredentialResolver() func(context.Context) (string, *httpclient.AuthConfig, error) {
	return t.config.CredentialResolver
}

// NewOutboundTransformer creates a new Gemini OutboundTransformer with legacy parameters.
func NewOutboundTransformer(baseURL, apiKey string) (transformer.Outbound, error) {
	config := Config{
		BaseURL:        baseURL,
		APIKeyProvider: auth.NewStaticKeyProvider(apiKey),
	}

	return NewOutboundTransformerWithConfig(config)
}

func clenupConfig(config Config) Config {
	if config.BaseURL == "" {
		config.BaseURL = strings.TrimSuffix(DefaultBaseURL, "/")
	}

	if config.APIVersion == "" {
		config.APIVersion = DefaultAPIVersion

		if strings.HasSuffix(config.BaseURL, "/v1beta") {
			config.APIVersion = "v1beta"
			config.BaseURL = strings.TrimSuffix(config.BaseURL, "/v1beta")
		}

		if strings.HasSuffix(config.BaseURL, "/v1") {
			config.APIVersion = "v1"
			config.BaseURL = strings.TrimSuffix(config.BaseURL, "/v1")
		}
	} else {
		config.BaseURL = strings.TrimSuffix(config.BaseURL, "/"+config.APIVersion)
	}

	return config
}

// NewOutboundTransformerWithConfig creates a new Gemini OutboundTransformer with unified configuration.
func NewOutboundTransformerWithConfig(config Config) (transformer.Outbound, error) {
	config = clenupConfig(config)

	return &OutboundTransformer{
		config: config,
	}, nil
}

// APIFormat returns the API format of the transformer.
func (t *OutboundTransformer) APIFormat() llm.APIFormat {
	return llm.APIFormatGeminiContents
}

// TransformPassThroughRequest builds a Gemini HTTP request directly from the raw
// inbound payload without converting through llm.Request.
// Vertex returns (nil, nil) because it requires stripping function call/response IDs.
func (t *OutboundTransformer) TransformPassThroughRequest(
	ctx context.Context,
	rawReq *httpclient.Request,
	model string,
	stream *bool,
) (*httpclient.Request, error) {
	if t.config.PlatformType == PlatformVertex {
		return nil, nil
	}

	if rawReq == nil {
		return nil, fmt.Errorf("request is nil")
	}

	if model == "" {
		return nil, fmt.Errorf("model is required,%v", model)
	}

	if t.config.CredentialResolver != nil {
		baseURL, credentials, err := t.config.CredentialResolver(ctx)
		if err != nil {
			return nil, err
		}
		resolved := *t
		resolved.config.CredentialResolver = nil
		resolved.config.APIKeyProvider = nil
		resolved.config.BaseURLProvider = nil
		resolved.config.BaseURL = baseURL
		resolved.config = clenupConfig(resolved.config)
		request, err := resolved.TransformPassThroughRequest(ctx, rawReq, model, stream)
		if err != nil || request == nil {
			return request, err
		}
		request.Auth = credentials
		return request, nil
	}

	var apiKey string
	if t.config.APIKeyProvider != nil {
		apiKey = t.config.APIKeyProvider.Get(ctx)
	}

	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")

	var authConfig *httpclient.AuthConfig
	if apiKey != "" {
		authConfig = &httpclient.AuthConfig{
			Type:      "api_key",
			APIKey:    apiKey,
			HeaderKey: "x-goog-api-key",
		}
	}

	url := t.buildFullRequestURLWithContext(ctx, &llm.Request{
		Model:      model,
		Stream:     stream,
		RawRequest: rawReq,
	})

	return &httpclient.Request{
		Method:                http.MethodPost,
		URL:                   url,
		Headers:               headers,
		Body:                  rawReq.Body,
		Auth:                  authConfig,
		APIFormat:             string(llm.APIFormatGeminiContents),
		SkipInboundQueryMerge: true,
	}, nil
}

// TransformRequest transforms the unified request to Gemini HTTP request.
func (t *OutboundTransformer) TransformRequest(ctx context.Context, llmReq *llm.Request) (*httpclient.Request, error) {
	if llmReq == nil {
		return nil, fmt.Errorf("request is nil")
	}

	if t.config.CredentialResolver != nil {
		baseURL, credentials, err := t.config.CredentialResolver(ctx)
		if err != nil {
			return nil, err
		}
		// Keep the resolved pair local to this request, including concurrent calls.
		resolved := *t
		resolved.config.CredentialResolver = nil
		resolved.config.APIKeyProvider = nil
		resolved.config.BaseURLProvider = nil
		resolved.config.BaseURL = baseURL
		resolved.config = clenupConfig(resolved.config)
		request, err := resolved.TransformRequest(ctx, llmReq)
		if err != nil {
			return nil, err
		}
		request.Auth = credentials
		return request, nil
	}

	var apiKey string
	if t.config.APIKeyProvider != nil {
		apiKey = t.config.APIKeyProvider.Get(ctx)
	}

	//nolint:exhaustive // Checked.
	switch llmReq.RequestType {
	case llm.RequestTypeEmbedding:
		return t.transformEmbeddingRequest(ctx, llmReq, apiKey)
	case llm.RequestTypeImage:
		return t.buildImageGenerationRequest(ctx, llmReq, apiKey)
	case llm.RequestTypeChat, "":
		// continue
	case llm.RequestTypeCompact:
		return nil, fmt.Errorf("%w: compact is only supported by OpenAI Responses API", transformer.ErrInvalidRequest)
	default:
		return nil, fmt.Errorf("%w: %s is not supported", transformer.ErrInvalidRequest, llmReq.RequestType)
	}

	if llmReq.Model == "" {
		return nil, fmt.Errorf("model is required,%v", llmReq.Model)
	}

	if len(llmReq.Messages) == 0 {
		return nil, fmt.Errorf("%w: messages are required,%v", transformer.ErrInvalidRequest, llmReq.Messages)
	}

	// Convert to Gemini request format with config
	geminiReq := convertLLMToGeminiRequestWithConfig(llmReq, &t.config)

	// System and developer messages become systemInstruction, so a request made
	// up only of them leaves contents empty. Gemini requires at least one
	// content entry; fail here with an error that names the cause instead of
	// forwarding an empty contents array that upstream rejects without
	// mentioning the developer role.
	if len(geminiReq.Contents) == 0 {
		return nil, fmt.Errorf("%w: contents must contain at least one user or model turn; system and developer messages are converted to systemInstruction", transformer.ErrInvalidRequest)
	}

	// Clear function call/response IDs for Vertex AI (not supported)
	if t.config.PlatformType == PlatformVertex {
		clearFunctionIDsForVertexAI(geminiReq)
	}

	body, err := json.Marshal(geminiReq)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal gemini request: %w", err)
	}

	// Prepare headers
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")

	// Prepare authentication
	var authConfig *httpclient.AuthConfig

	if apiKey != "" {
		authConfig = &httpclient.AuthConfig{
			Type:      "api_key",
			APIKey:    apiKey,
			HeaderKey: "x-goog-api-key",
		}
	}

	if llmReq.RawRequest != nil {
		// We need to remove the alt query parameter to avoid passing through to the backend.
		llmReq.RawRequest.Query = nil
	}

	// Build URL
	url := t.buildFullRequestURLWithContext(ctx, llmReq)

	return &httpclient.Request{
		Method:                http.MethodPost,
		URL:                   url,
		Headers:               headers,
		Body:                  body,
		Auth:                  authConfig,
		APIFormat:             string(llm.APIFormatGeminiContents),
		SkipInboundQueryMerge: true,
		Metadata:              nil,
	}, nil
}

// resolveBaseURL returns the base URL for a request. A per-request provider, when
// configured, selects a credential-bound base URL (Vertex project and region); it
// must be consulted after the API key provider so the selection is visible.
func (t *OutboundTransformer) resolveBaseURL(ctx context.Context) string {
	if t.config.BaseURLProvider != nil {
		if requestBaseURL := t.config.BaseURLProvider(ctx); requestBaseURL != "" {
			return requestBaseURL
		}
	}

	return t.config.BaseURL
}

func (t *OutboundTransformer) buildFullRequestURLWithContext(ctx context.Context, llmReq *llm.Request) string {
	baseURL := t.resolveBaseURL(ctx)

	if t.config.EndpointPath != "" {
		return strings.TrimSuffix(baseURL, "/") + t.config.EndpointPath
	}

	// Determine endpoint based on streaming
	var action string
	if llmReq.Stream != nil && *llmReq.Stream {
		// Use SSE for streaming.
		action = "streamGenerateContent?alt=sse"
	} else {
		action = "generateContent"
	}

	version := t.config.APIVersion
	if version == "" {
		version = DefaultAPIVersion

		if llmReq.RawRequest != nil && llmReq.RawRequest.RawRequest != nil {
			requestVersion := llmReq.RawRequest.RawRequest.PathValue("gemini-api-version")
			if requestVersion != "" {
				version = requestVersion
			}
		}
	}

	// For Vertex AI platform, use different URL format:
	// https://${API_ENDPOINT}/v1/publishers/google/models/${MODEL_ID}:${ACTION}?key=${API_KEY}
	// If base URL starts with Cloudflare gateway, don't add /v1 prefix
	if t.config.PlatformType == PlatformVertex {
		baseURL := strings.TrimSuffix(baseURL, "/")
		if strings.Contains(baseURL, "/v1/") {
			return fmt.Sprintf("%s/publishers/google/models/%s:%s", baseURL, llmReq.Model, action)
		}

		return fmt.Sprintf("%s/v1/publishers/google/models/%s:%s", baseURL, llmReq.Model, action)
	}

	// Format: /base_url/{version}/models/{model}:generateContent
	return fmt.Sprintf("%s/%s/models/%s:%s", baseURL, version, llmReq.Model, action)
}

// TransformResponse transforms the Gemini HTTP response to unified response format.
func (t *OutboundTransformer) TransformResponse(ctx context.Context, httpResp *httpclient.Response) (*llm.Response, error) {
	if httpResp == nil {
		return nil, fmt.Errorf("http response is nil")
	}

	// Check if this is an embedding request
	if httpResp.Request != nil && httpResp.Request.APIFormat == string(llm.APIFormatGeminiEmbedding) {
		return t.transformEmbeddingResponse(ctx, httpResp)
	}

	// Check if this is an image generation request
	if httpResp.Request != nil && httpResp.Request.RequestType == llm.RequestTypeImage.String() {
		return transformImageGenerationResponse(httpResp)
	}

	// Check for HTTP error status
	if httpResp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP error %d", httpResp.StatusCode)
	}

	// Check for empty response body
	if len(httpResp.Body) == 0 {
		return nil, fmt.Errorf("response body is empty")
	}

	var geminiResp GenerateContentResponse
	if err := json.Unmarshal(httpResp.Body, &geminiResp); err != nil {
		return nil, fmt.Errorf("failed to unmarshal gemini response: %w", err)
	}

	// Convert to unified response (non-streaming)
	return convertGeminiToLLMResponse(&geminiResp, false), nil
}

// TransformError transforms HTTP error response to unified error response for Gemini.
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

	var geminiErr GeminiError
	if err := json.Unmarshal(rawErr.Body, &geminiErr); err == nil && geminiErr.Error.Message != "" {
		return &llm.ResponseError{
			StatusCode: rawErr.StatusCode,
			Detail: llm.ErrorDetail{
				Type:    geminiErr.Error.Status,
				Message: geminiErr.Error.Message,
				Code:    fmt.Sprintf("%d", geminiErr.Error.Code),
			},
		}
	}

	return &llm.ResponseError{
		StatusCode: rawErr.StatusCode,
		Detail: llm.ErrorDetail{
			Message: string(rawErr.Body),
			Type:    "api_error",
		},
	}
}

// SetAPIKey updates the API key.
func (t *OutboundTransformer) SetAPIKey(apiKey string) {
	t.config.APIKeyProvider = auth.NewStaticKeyProvider(apiKey)
}

// SetBaseURL updates the base URL.
func (t *OutboundTransformer) SetBaseURL(baseURL string) {
	t.config.BaseURL = baseURL
}

// clearFunctionIDsForVertexAI clears the ID field from all FunctionCall and FunctionResponse
// parts in the request. Vertex AI does not support the ID field in function_call or
// function_response objects.
func clearFunctionIDsForVertexAI(req *GenerateContentRequest) {
	for _, content := range req.Contents {
		for _, part := range content.Parts {
			if part.FunctionCall != nil {
				part.FunctionCall.ID = ""
			}

			if part.FunctionResponse != nil {
				part.FunctionResponse.ID = ""
			}
		}
	}
}
