package responses

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/internal/pkg/xmap"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

var (
	_ transformer.Outbound                  = (*OutboundTransformer)(nil)
	_ transformer.PassThroughOutbound       = (*OutboundTransformer)(nil)
	_ transformer.TransportRequestFinalizer = (*OutboundTransformer)(nil)
	_ pipeline.ChannelCustomizedExecutor    = (*OutboundTransformer)(nil)
)

// Config holds all configuration for the OpenAI Responses outbound transformer.
const (
	TransportHTTP      = "http"
	TransportWebSocket = "websocket"
	// ResponsesLiteHeader is the Codex Responses Lite signal. It uses the
	// canonical spelling ("Openai"): http.Header canonicalizes keys, so lookups
	// match whatever case a Codex client sends.
	ResponsesLiteHeader = "X-Openai-Internal-Codex-Responses-Lite"
)

type Config struct {
	// BaseURL is the base URL for the OpenAI API, required.
	BaseURL string `json:"base_url,omitempty"`

	// RawURL is whether to use raw URL for requests, default is false.
	// If true, the request URL will be used as is, without appending the response endpoint.
	RawURL bool `json:"raw_url,omitempty"`

	// EndpointPath is an optional custom path override for this endpoint.
	// When set, it replaces the default API path (e.g., "/responses").
	// Must start with "/". Skips default version normalization when set.
	EndpointPath string `json:"endpoint_path,omitempty"`

	// APIKeyProvider provides API keys for authentication, required.
	APIKeyProvider auth.APIKeyProvider `json:"-"`

	// Transport selects the upstream transport for Responses API requests.
	// Empty and "http" use the existing HTTP/SSE transport; "websocket" uses Responses WebSocket mode.
	Transport string `json:"transport,omitempty"`
}

func NewOutboundTransformer(baseURL, apiKey string) (*OutboundTransformer, error) {
	if apiKey == "" || baseURL == "" {
		return nil, fmt.Errorf("apiKey or baseURL is empty")
	}

	config := &Config{
		BaseURL:        baseURL,
		APIKeyProvider: auth.NewStaticKeyProvider(apiKey),
	}

	return NewOutboundTransformerWithConfig(config)
}

func NewOutboundTransformerWithConfig(config *Config) (*OutboundTransformer, error) {
	if config == nil {
		return nil, fmt.Errorf("config is nil")
	}

	if config.APIKeyProvider == nil {
		return nil, fmt.Errorf("API key provider is required")
	}

	if strings.HasSuffix(config.BaseURL, "##") {
		config.RawURL = true
		config.BaseURL = strings.TrimSuffix(config.BaseURL, "##")
	} else {
		if config.EndpointPath != "" {
			config.BaseURL = transformer.NormalizeBaseURL(config.BaseURL, "")
		} else {
			config.BaseURL = transformer.NormalizeBaseURL(config.BaseURL, "v1")
		}
	}

	return &OutboundTransformer{
		config: config,
	}, nil
}

func (t *OutboundTransformer) CustomizeExecutor(executor pipeline.Executor) pipeline.Executor {
	if t == nil || t.config == nil {
		return executor
	}
	if t.config.Transport != TransportWebSocket {
		return &httpTransportExecutor{inner: executor, finalize: t.FinalizeTransportRequest}
	}

	if !ExecutorComparable(executor) {
		return NewWebSocketExecutor(executor)
	}

	t.executorMu.Lock()
	defer t.executorMu.Unlock()

	if t.webSocketExecutors == nil {
		t.webSocketExecutors = make(map[pipeline.Executor]*WebSocketExecutor)
	}
	if cached, ok := t.webSocketExecutors[executor]; ok {
		return cached
	}

	webSocketExecutor := NewWebSocketExecutor(executor)
	t.webSocketExecutors[executor] = webSocketExecutor

	return webSocketExecutor
}

func (t *OutboundTransformer) FinalizeTransportRequest(request *httpclient.Request) *httpclient.Request {
	if t == nil || t.config == nil || t.config.Transport == TransportWebSocket {
		return request
	}

	return PrepareHTTPTransportRequest(request, false)
}

func (t *OutboundTransformer) Stop() {
	if t == nil {
		return
	}

	t.executorMu.Lock()
	executors := make([]*WebSocketExecutor, 0, len(t.webSocketExecutors))
	for _, executor := range t.webSocketExecutors {
		executors = append(executors, executor)
	}
	t.webSocketExecutors = nil
	t.executorMu.Unlock()

	for _, executor := range executors {
		_ = executor.Close()
	}
}

func ExecutorComparable(executor pipeline.Executor) bool {
	if executor == nil {
		return true
	}

	return reflect.TypeOf(executor).Comparable()
}

type OutboundTransformer struct {
	config *Config

	executorMu         sync.Mutex
	webSocketExecutors map[pipeline.Executor]*WebSocketExecutor
}

func (t *OutboundTransformer) APIFormat() llm.APIFormat {
	if t.config != nil && t.config.Transport == TransportWebSocket {
		return llm.APIFormatOpenAIResponseWebSocket
	}
	return llm.APIFormatOpenAIResponse
}

// TransformPassThroughRequest builds an OpenAI Responses API HTTP request directly
// from the raw inbound payload without converting through llm.Request.
func (t *OutboundTransformer) TransformPassThroughRequest(
	ctx context.Context,
	rawReq *httpclient.Request,
	model string,
	_ *bool,
) (*httpclient.Request, error) {
	if rawReq == nil {
		return nil, fmt.Errorf("chat request is nil")
	}

	if model == "" {
		return nil, fmt.Errorf("model is required")
	}

	apiKey := t.config.APIKeyProvider.Get(ctx)

	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")

	fullURL, err := t.buildFullRequestURL(nil)
	if err != nil {
		return nil, err
	}

	return &httpclient.Request{
		Method:  http.MethodPost,
		URL:     fullURL,
		Headers: headers,
		Body:    rawReq.Body,
		Auth: &httpclient.AuthConfig{
			Type:   "bearer",
			APIKey: apiKey,
		},
		APIFormat:             t.APIFormat().String(),
		SkipInboundQueryMerge: true,
	}, nil
}

// TransformError transforms HTTP error response to unified error response.
func (t *OutboundTransformer) TransformError(ctx context.Context, rawErr *httpclient.Error) *llm.ResponseError {
	if rawErr == nil {
		return &llm.ResponseError{
			StatusCode: http.StatusInternalServerError,
			Detail: llm.ErrorDetail{
				Message: http.StatusText(http.StatusInternalServerError),
				Type:    "api_error",
			},
		}
	}

	// Try to parse as OpenAI error format first
	var openaiError struct {
		Error llm.ErrorDetail `json:"error"`
	}

	err := json.Unmarshal(rawErr.Body, &openaiError)
	if err == nil && openaiError.Error.Message != "" {
		return &llm.ResponseError{
			StatusCode: rawErr.StatusCode,
			Detail:     openaiError.Error,
		}
	}

	// If JSON parsing fails, use the upstream status text
	return &llm.ResponseError{
		StatusCode: rawErr.StatusCode,
		Detail: llm.ErrorDetail{
			Message: strings.TrimSpace(string(rawErr.Body)),
			Type:    "api_error",
		},
	}
}

func (t *OutboundTransformer) TransformRequest(ctx context.Context, llmReq *llm.Request) (*httpclient.Request, error) {
	if llmReq == nil {
		return nil, fmt.Errorf("chat request is nil")
	}
	if t.APIFormat() == llm.APIFormatOpenAIResponseWebSocket {
		switch llmReq.RequestType {
		case llm.RequestTypeChat, "":
		default:
			return nil, fmt.Errorf("%w: WebSocket Responses requires a chat request", transformer.ErrUnsupportedConversion)
		}
	}

	//nolint:exhaustive // Checked.
	switch llmReq.RequestType {
	case llm.RequestTypeCompact:
		return t.transformCompactRequest(ctx, llmReq)
	case llm.RequestTypeImage:
		return nil, fmt.Errorf("%w: native Images endpoint is required for image requests", transformer.ErrInvalidRequest)
	case llm.RequestTypeChat, "":
		// continue
	default:
		return nil, fmt.Errorf("%w: %s is not supported", transformer.ErrInvalidRequest, llmReq.RequestType)
	}

	// Initialize TransformerMetadata if nil
	if llmReq.TransformerMetadata == nil {
		llmReq.TransformerMetadata = map[string]any{}
	}

	apiKey := t.config.APIKeyProvider.Get(ctx)

	var tools []Tool
	namespaceIndexes := make(map[string]int)
	// Convert tools to Responses API format
	for _, item := range llmReq.Tools {
		switch item.Type {
		case llm.ToolTypeImageGeneration:
			tool := convertImageGenerationToTool(item)
			tools = append(tools, tool)
			// Store image output format in TransformerMetadata
			llmReq.TransformerMetadata["image_output_format"] = tool.OutputFormat
		case llm.ToolTypeWebSearch, llm.ToolTypeGoogleSearch:
			tool := convertWebSearchToTool(item)
			tools = append(tools, tool)
		case llm.ToolTypeResponsesCustomTool:
			tool := convertCustomToTool(item)
			tools = append(tools, tool)
		case "function":
			tool := convertFunctionToTool(item)
			// Anthropic and Chat Completions default to non-strict tools, but Responses may normalize
			// an omitted strict flag by making every property required.
			// Gemini may need the same default; verify its tool calling modes first.
			if tool.Strict == nil && (llmReq.APIFormat == llm.APIFormatAnthropicMessage ||
				llmReq.APIFormat == llm.APIFormatOpenAIChatCompletion) {
				tool.Strict = lo.ToPtr(false)
			}
			if namespace := item.Function.Namespace; namespace != "" {
				if index, ok := namespaceIndexes[namespace]; ok {
					tools[index].Tools = append(tools[index].Tools, tool)
				} else {
					namespaceIndexes[namespace] = len(tools)
					tools = append(tools, Tool{Type: "namespace", Name: namespace, Tools: []Tool{tool}})
				}
			} else {
				tools = append(tools, tool)
			}
		default:
			// Skip unsupported tool types
			continue
		}
	}

	input := convertInputFromMessages(llmReq.Messages, llmReq.TransformOptions)
	input = ensureJSONObjectKeyword(input, llmReq.ResponseFormat)

	payload := Request{
		Model:                llmReq.Model,
		Input:                input,
		Instructions:         convertInstructionsFromMessages(llmReq.Messages),
		Tools:                tools,
		ParallelToolCalls:    llmReq.ParallelToolCalls,
		Stream:               llmReq.Stream,
		Text:                 convertToTextOptions(llmReq),
		Store:                llmReq.Store,
		ServiceTier:          llmReq.ServiceTier,
		SafetyIdentifier:     llmReq.SafetyIdentifier,
		User:                 llmReq.User,
		Metadata:             llmReq.Metadata,
		MaxOutputTokens:      llmReq.MaxCompletionTokens,
		TopLogprobs:          llmReq.TopLogprobs,
		TopP:                 llmReq.TopP,
		ToolChoice:           convertToolChoice(llmReq.ToolChoice, llmReq.Tools),
		StreamOptions:        convertStreamOptions(llmReq.StreamOptions, llmReq.TransformerMetadata),
		Reasoning:            convertReasoning(llmReq),
		PromptCacheKey:       llmReq.PromptCacheKey,
		PreviousResponseID:   llmReq.PreviousResponseID,
		Include:              xmap.GetStringSlice(llmReq.TransformerMetadata, "include"),
		MaxToolCalls:         xmap.GetInt64Ptr(llmReq.TransformerMetadata, "max_tool_calls"),
		PromptCacheRetention: xmap.GetStringPtr(llmReq.TransformerMetadata, "prompt_cache_retention"),
		Truncation:           xmap.GetStringPtr(llmReq.TransformerMetadata, "truncation"),
	}

	// Anthropic clients expect search result links, not just an answer's citations.
	// Ask Responses backends for their full source list whenever it is available.
	if llmReq.APIFormat == llm.APIFormatAnthropicMessage && lo.ContainsBy(llmReq.Tools, func(tool llm.Tool) bool { return tool.Type == llm.ToolTypeWebSearch }) && !lo.Contains(payload.Include, "web_search_call.action.sources") {
		payload.Include = append(append([]string(nil), payload.Include...), "web_search_call.action.sources")
	}

	if payload.PromptCacheKey == nil {
		if sessionID, ok := shared.GetSessionID(ctx); ok {
			// A session may multiplex several concurrent conversations
			// (e.g. Claude Code subagents); scope the cache key to the
			// conversation so they do not evict each other upstream.
			if anchor := conversationAnchor(llmReq.Messages); anchor != "" {
				sessionID = sessionID + "-" + anchor
			}

			payload.PromptCacheKey = lo.ToPtr(shared.ClampGeneratedPromptCacheKey(sessionID))
		}
	}

	// Responses Lite requires an explicit false value, even when no top-level tools are sent.
	if llmReq.RawRequest != nil && strings.EqualFold(strings.TrimSpace(llmReq.RawRequest.Headers.Get(ResponsesLiteHeader)), "true") {
		payload.ParallelToolCalls = lo.ToPtr(false)
	} else if len(payload.Tools) == 0 {
		// Other Responses providers may reject parallel_tool_calls when tools are absent.
		payload.ParallelToolCalls = nil
	}

	// Set MaxOutputTokens to MaxTokens if not set
	if payload.MaxOutputTokens == nil {
		payload.MaxOutputTokens = llmReq.MaxTokens
	}

	body, err := marshalRequestPayload(payload, llmReq)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal responses api request: %w", err)
	}

	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")

	fullURL, err := t.buildFullRequestURL(llmReq)
	if err != nil {
		return nil, err
	}

	httpReq := &httpclient.Request{
		Method:  http.MethodPost,
		URL:     fullURL,
		Headers: headers,
		Body:    body,
		Auth: &httpclient.AuthConfig{
			Type:   "bearer",
			APIKey: apiKey,
		},
		APIFormat:             t.APIFormat().String(),
		TransformerMetadata:   llmReq.TransformerMetadata,
		SkipInboundQueryMerge: true,
		Metadata:              nil,
	}

	return httpReq, nil
}

// buildFullRequestURL constructs the appropriate URL based on the platform.
func (t *OutboundTransformer) buildFullRequestURL(_ *llm.Request) (string, error) {
	if t.config.RawURL {
		return t.config.BaseURL, nil
	}

	if t.config.EndpointPath != "" {
		return t.config.BaseURL + t.config.EndpointPath, nil
	}

	return t.config.BaseURL + "/responses", nil
}

// TransformResponse converts an OpenAI Responses API HTTP response to unified llm.Response.
// It focuses on image generation results (image_generation_call) and maps them to
// assistant message content with image_url parts.
func (t *OutboundTransformer) TransformResponse(
	ctx context.Context,
	httpResp *httpclient.Response,
) (*llm.Response, error) {
	if httpResp == nil {
		return nil, fmt.Errorf("http response is nil")
	}

	// Route compact responses to specialized handler
	if httpResp.Request != nil && httpResp.Request.RequestType == string(llm.RequestTypeCompact) {
		return t.transformCompactResponse(ctx, httpResp)
	}

	return t.transformStandardResponse(ctx, httpResp)
}

func (t *OutboundTransformer) transformStandardResponse(
	ctx context.Context,
	httpResp *httpclient.Response,
) (*llm.Response, error) {
	if httpResp == nil {
		return nil, fmt.Errorf("http response is nil")
	}

	if httpResp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP error %d: %s", httpResp.StatusCode, strings.TrimSpace(string(httpResp.Body)))
	}

	if len(httpResp.Body) == 0 {
		return nil, fmt.Errorf("response body is empty")
	}

	var resp Response
	if err := json.Unmarshal(httpResp.Body, &resp); err != nil {
		return nil, fmt.Errorf("failed to unmarshal responses api response: %w", err)
	}

	// Validate that we got a valid response. A failed response may carry only
	// an error object without id, model or output; it is still a valid payload.
	if resp.ID == "" && resp.Model == "" && len(resp.Output) == 0 && resp.Error == nil {
		return nil, fmt.Errorf("responses api returned empty response: body=%s", string(httpResp.Body))
	}

	llmResp := &llm.Response{
		Object:              "chat.completion",
		ID:                  resp.ID,
		Model:               resp.Model,
		Created:             resp.CreatedAt,
		PreviousResponseID:  resp.PreviousResponseID,
		Choices:             make([]llm.Choice, 0),
		TransformerMetadata: map[string]any{},
	}

	// Convert usage if present
	if resp.Usage != nil {
		llmResp.Usage = resp.Usage.ToUsage()
	}

	if httpResp.Request != nil && httpResp.Request.TransformerMetadata != nil {
		llmResp.TransformerMetadata = maps.Clone(httpResp.Request.TransformerMetadata)
	}

	msg := convertOutputToMessage(resp.Output, llmResp.TransformerMetadata)

	choice := llm.Choice{
		Index:   0,
		Message: &msg,
	}

	// Abnormal terminal statuses take priority over tool calls: a truncated,
	// failed or cancelled response may carry partial tool calls, and reporting
	// "tool_calls" would make clients execute incomplete arguments. This
	// matches the streaming path.
	if resp.Status != nil {
		switch *resp.Status {
		case "completed":
			choice.FinishReason = lo.ToPtr("stop")
		case "failed":
			choice.FinishReason = lo.ToPtr("error")
		case "incomplete":
			// Distinguish truncation from content-filter rejection, matching the
			// streaming path.
			if resp.IncompleteDetails != nil && resp.IncompleteDetails.Reason == "content_filter" {
				choice.FinishReason = lo.ToPtr("content_filter")
			} else {
				choice.FinishReason = lo.ToPtr("length")
			}
		case "canceled", "cancelled":
			choice.FinishReason = lo.ToPtr("cancelled")
		}
	}

	if len(msg.ToolCalls) > 0 && (choice.FinishReason == nil || *choice.FinishReason == "stop") {
		choice.FinishReason = lo.ToPtr("tool_calls")
	}

	llmResp.Choices = append(llmResp.Choices, choice)

	// Map a structured response-level error so callers classify it as the
	// upstream failure instead of an empty response. Non-streaming responses
	// report the HTTP 200 failure in the body, so the error status falls back to
	// the same 502 the streaming path uses.
	if resp.Error != nil {
		llmResp.Error = responseFailedResponseError(resp.Error, failedResponseStatus(0))
	}

	// If no choices were created, create a default empty choice
	if len(llmResp.Choices) == 0 {
		llmResp.Choices = []llm.Choice{
			{
				Index:        0,
				FinishReason: lo.ToPtr("stop"),
				Message: &llm.Message{
					Role: "assistant",
					Content: llm.MessageContent{
						Content: lo.ToPtr(""),
					},
				},
			},
		}
	}

	return llmResp, nil
}
