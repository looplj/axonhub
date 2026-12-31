package geminioai

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/internal/pkg/xjson"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

// Config holds all configuration for the Gemini OpenAI outbound transformer.
type Config struct {
	// API configuration
	BaseURL        string              `json:"base_url,omitempty"` // Custom base URL (optional)
	APIKeyProvider auth.APIKeyProvider `json:"-"`                  // API key provider
}

// OutboundTransformer implements transformer.Outbound for Gemini OpenAI format.
// It wraps the OpenAI transformer and adds support for Gemini-specific features
// like thinking configuration via extra_body.
type OutboundTransformer struct {
	transformer.Outbound

	BaseURL        string
	APIKeyProvider auth.APIKeyProvider
}

// ThinkingBudget accepts a numeric budget or a legacy string effort alias.
type ThinkingBudget struct {
	IntValue    *int
	StringValue *string
}

// MarshalJSON implements json.Marshaler for ThinkingBudget.
func (tb ThinkingBudget) MarshalJSON() ([]byte, error) {
	if tb.StringValue != nil {
		return json.Marshal(*tb.StringValue)
	}

	if tb.IntValue != nil {
		return json.Marshal(*tb.IntValue)
	}

	return []byte("null"), nil
}

// UnmarshalJSON implements json.Unmarshaler for ThinkingBudget.
func (tb *ThinkingBudget) UnmarshalJSON(data []byte) error {
	// Try to unmarshal as int first
	var intVal int
	if err := json.Unmarshal(data, &intVal); err == nil {
		tb.IntValue = &intVal
		return nil
	}

	// Try to unmarshal as string
	var strVal string
	if err := json.Unmarshal(data, &strVal); err == nil {
		tb.StringValue = &strVal
		return nil
	}

	return fmt.Errorf("thinking_budget must be an int or string")
}

// ThinkingConfig represents Gemini's thinking configuration.
type ThinkingConfig struct {
	// ThinkingBudget is emitted for the Gemini 2.5 text models.
	ThinkingBudget *ThinkingBudget `json:"thinking_budget,omitempty"`
	// ThinkingLevel is emitted for level-based Gemini and Gemma models.
	ThinkingLevel string `json:"thinking_level,omitempty"`
	// IncludeThoughts indicates whether to include thought summaries in the response.
	IncludeThoughts bool `json:"include_thoughts,omitempty"`
}

// GoogleExtraBody represents the Google-specific extra body structure.
type GoogleExtraBody struct {
	ThinkingConfig *ThinkingConfig `json:"thinking_config,omitempty"`
}

// ExtraBody represents the extra_body structure for Gemini OpenAI requests.
type ExtraBody struct {
	Google *GoogleExtraBody `json:"google,omitempty"`
}

// Request extends openai.Request with Gemini-specific fields.
type Request struct {
	openai.Request

	// ExtraBody contains Gemini-specific configuration like thinking_config.
	ExtraBody *ExtraBody `json:"extra_body,omitempty"`
}

// NewOutboundTransformer creates a new Gemini OpenAI OutboundTransformer with legacy parameters.
// Deprecated: Use NewOutboundTransformerWithConfig instead.
func NewOutboundTransformer(baseURL, apiKey string) (transformer.Outbound, error) {
	if baseURL == "" {
		return nil, fmt.Errorf("base URL is required for Gemini OpenAI transformer")
	}

	if apiKey == "" {
		return nil, fmt.Errorf("API key provider is required for Gemini OpenAI transformer")
	}

	config := &Config{
		BaseURL:        baseURL,
		APIKeyProvider: auth.NewStaticKeyProvider(apiKey),
	}

	return NewOutboundTransformerWithConfig(config)
}

// NewOutboundTransformerWithConfig creates a new Gemini OpenAI OutboundTransformer with unified configuration.
func NewOutboundTransformerWithConfig(config *Config) (transformer.Outbound, error) {
	if config.BaseURL == "" {
		return nil, fmt.Errorf("base URL is required for Gemini OpenAI transformer")
	}

	if config.APIKeyProvider == nil {
		return nil, fmt.Errorf("API key provider is required for Gemini OpenAI transformer")
	}

	baseURL := transformer.NormalizeBaseURL(config.BaseURL, "v1beta/openai")

	oaiConfig := &openai.Config{
		PlatformType:   openai.PlatformGoogle,
		BaseURL:        baseURL,
		APIKeyProvider: config.APIKeyProvider,
		ReasoningField: openai.ReasoningFieldContent,
	}

	outbound, err := openai.NewOutboundTransformerWithConfig(oaiConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create Gemini OpenAI outbound transformer: %w", err)
	}

	return &OutboundTransformer{
		Outbound:       outbound,
		BaseURL:        baseURL,
		APIKeyProvider: config.APIKeyProvider,
	}, nil
}

// NewThinkingBudgetInt creates a ThinkingBudget with an integer value.
func NewThinkingBudgetInt(val int) *ThinkingBudget {
	return &ThinkingBudget{IntValue: &val}
}

// NewThinkingBudgetString creates a ThinkingBudget with a string value.
func NewThinkingBudgetString(val string) *ThinkingBudget {
	return &ThinkingBudget{StringValue: &val}
}

// thinkingConfigToReasoningEffort converts Gemini's thinking_config to OpenAI's reasoning_effort.
// According to Gemini OpenAI documentation, reasoning_effort is automatically converted.
// Mapping (priority: ThinkingLevel > ThinkingBudget):
// ThinkingLevel:
//   - "minimal" -> "minimal"
//   - "low" -> "low"
//   - "medium" -> "medium"
//   - "high" -> "high"
//
// ThinkingBudget (Gemini 2.5):
//   - 1024 -> "low"
//   - 8192 -> "medium"
//   - 24576 -> "high"
func thinkingConfigToReasoningEffort(config *ThinkingConfig) string {
	if config == nil {
		return ""
	}

	// Priority 1: Use ThinkingLevel if present
	if config.ThinkingLevel != "" {
		return config.ThinkingLevel
	}

	// Priority 2: Convert ThinkingBudget to reasoning_effort
	if config.ThinkingBudget != nil {
		if config.ThinkingBudget.IntValue != nil {
			switch *config.ThinkingBudget.IntValue {
			case 1024:
				return "low"
			case 8192:
				return "medium"
			case 24576:
				return "high"
			case 0:
				return "none"
			}
		} else if config.ThinkingBudget.StringValue != nil {
			// String values like "low", "high" map directly
			return *config.ThinkingBudget.StringValue
		}
	}

	return ""
}

// ParseExtraBody parses the extra_body from llm.Request and returns the ExtraBody struct.
func ParseExtraBody(rawExtraBody json.RawMessage) *ExtraBody {
	if xjson.IsNull(rawExtraBody) {
		return nil
	}

	var extraBody ExtraBody
	if err := json.Unmarshal(rawExtraBody, &extraBody); err != nil {
		return nil
	}

	return &extraBody
}

// ThinkingInput merges an explicit thinking_config into unified reasoning settings.
// An explicit level or budget replaces the fallback's effort and budget; a config
// with only include_thoughts keeps them and sets the summary choice alone.
func (tc *ThinkingConfig) ThinkingInput(fallback shared.GeminiThinkingInput) shared.GeminiThinkingInput {
	fallback.IncludeThoughts = &tc.IncludeThoughts

	switch {
	case tc.ThinkingLevel != "":
		fallback.Effort = tc.ThinkingLevel
		fallback.Budget = nil
	case tc.ThinkingBudget != nil && tc.ThinkingBudget.IntValue != nil:
		budget := int64(*tc.ThinkingBudget.IntValue)
		fallback.Effort = ""
		fallback.Budget = &budget
	case tc.ThinkingBudget != nil && tc.ThinkingBudget.StringValue != nil:
		fallback.Effort = *tc.ThinkingBudget.StringValue
		fallback.Budget = nil
	}

	return fallback
}

func outboundThinkingConfig(ctx context.Context, req *llm.Request) *ExtraBody {
	extraBody := ParseExtraBody(req.ExtraBody)
	input := shared.GeminiThinkingInput{Effort: req.ReasoningEffort, Budget: req.ReasoningBudget}
	hasExplicitConfig := extraBody != nil && extraBody.Google != nil && extraBody.Google.ThinkingConfig != nil

	if hasExplicitConfig {
		input = extraBody.Google.ThinkingConfig.ThinkingInput(input)
	}

	thinking := shared.ResolveGeminiThinking(ctx, req.Model, input, nil)

	// Google already maps these legacy 2.5 efforts to the same numeric budgets.
	// Keep the existing wire format rather than emitting equivalent extra_body.
	if !hasExplicitConfig && input.Budget == nil && thinking != nil && thinking.Budget != nil {
		switch req.ReasoningEffort {
		case "low", "medium", "high":
			return extraBody
		}
	}

	// The endpoint rejects requests containing both reasoning_effort and thinking_config.
	req.ReasoningEffort = ""
	if thinking == nil {
		if hasExplicitConfig {
			return nil
		}

		return extraBody
	}

	tc := &ThinkingConfig{ThinkingLevel: thinking.Level, IncludeThoughts: thinking.IncludeThoughts}
	if thinking.Budget != nil {
		tc.ThinkingBudget = NewThinkingBudgetInt(int(*thinking.Budget))
	}

	return &ExtraBody{Google: &GoogleExtraBody{ThinkingConfig: tc}}
}

// TransformRequest transforms ChatCompletionRequest to Request with Gemini-specific handling.
func (t *OutboundTransformer) TransformRequest(
	ctx context.Context,
	llmReq *llm.Request,
) (*httpclient.Request, error) {
	if llmReq == nil {
		return nil, fmt.Errorf("chat completion request is nil")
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

	// Make a copy to avoid modifying the original request
	req := *llmReq
	// Gemini OpenAI endpoint does not accept metadata.
	req.Metadata = nil

	// Fallback: Filter out Google native tools (not supported by OpenAI-compatible endpoint)
	// This is a graceful degradation when no native Gemini channels are available.
	if llm.ContainsGoogleNativeTools(req.Tools) {
		slog.WarnContext(ctx, "Google native tools detected but gemini_openai channel does not support them, filtering out",
			slog.Int("original_tools_count", len(req.Tools)))

		req.Tools = llm.FilterGoogleNativeTools(req.Tools)

		// 如果过滤后为空，置为 nil 以避免某些 OpenAI 兼容实现对空数组的校验问题
		if len(req.Tools) == 0 {
			req.Tools = nil
			// 同时重置 ToolChoice，因为没有工具可选
			req.ToolChoice = nil
		}

		slog.DebugContext(ctx, "Filtered Google native tools",
			slog.Int("remaining_tools_count", len(req.Tools)))
	}

	extraBody := outboundThinkingConfig(ctx, &req)

	// Convert llm.Request to openai.Request
	oaiReq := openai.RequestFromLLM(ctx, &req, openai.ReasoningFieldContent)
	fillGeminiThoughtSignatureForGeminiOpenAIRequest(&req, oaiReq)

	geminiReq := Request{Request: *oaiReq, ExtraBody: extraBody}

	body, err := json.Marshal(geminiReq)
	if err != nil {
		return nil, fmt.Errorf("failed to transform request: %w", err)
	}

	// Prepare headers
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")

	// Get API key from provider
	apiKey := t.APIKeyProvider.Get(ctx)

	auth := &httpclient.AuthConfig{
		Type:   "bearer",
		APIKey: apiKey,
	}

	url := t.BaseURL + "/chat/completions"

	return &httpclient.Request{
		Method:                http.MethodPost,
		URL:                   url,
		Headers:               headers,
		Body:                  body,
		Auth:                  auth,
		SkipInboundQueryMerge: true,
		Metadata:              nil,
		APIFormat:             string(llm.APIFormatOpenAIChatCompletion),
	}, nil
}

func fillGeminiThoughtSignatureForGeminiOpenAIRequest(src *llm.Request, dst *openai.Request) {
	if src == nil || dst == nil {
		return
	}

	// RequestFromLLM already copies tool metadata into extra_content. Remove
	// rejected signatures there as well, before applying any message fallback.
	for i := range dst.Messages {
		for j := range dst.Messages[i].ToolCalls {
			tc := &dst.Messages[i].ToolCalls[j]
			if tc.ExtraContent != nil && tc.ExtraContent.Google != nil &&
				shared.DecodeGeminiThoughtSignature(&tc.ExtraContent.Google.ThoughtSignature) == nil {
				tc.ExtraContent = nil
			}
		}
	}

	for i := range src.Messages {
		if i >= len(dst.Messages) {
			break
		}

		srcMsg := src.Messages[i]
		if len(srcMsg.ToolCalls) == 0 || len(dst.Messages[i].ToolCalls) == 0 {
			continue
		}

		dstToolCallIndexByID := make(map[string]int, len(dst.Messages[i].ToolCalls))
		for j := range dst.Messages[i].ToolCalls {
			if dst.Messages[i].ToolCalls[j].ID != "" {
				dstToolCallIndexByID[dst.Messages[i].ToolCalls[j].ID] = j
			}
		}

		hasToolCallThoughtSignature := false

		for j := range srcMsg.ToolCalls {
			raw, ok := srcMsg.ToolCalls[j].TransformerMetadata[openai.TransformerMetadataKeyGoogleThoughtSignature].(string)
			if !ok || raw == "" {
				continue
			}

			dstToolCallIndex := -1

			if srcMsg.ToolCalls[j].ID != "" {
				if idx, exists := dstToolCallIndexByID[srcMsg.ToolCalls[j].ID]; exists {
					dstToolCallIndex = idx
				}
			}

			if dstToolCallIndex == -1 && j < len(dst.Messages[i].ToolCalls) {
				dstToolCallIndex = j
			}

			if dstToolCallIndex == -1 {
				continue
			}

			signature := shared.DecodeGeminiThoughtSignature(&raw)
			if signature == nil {
				continue
			}
			ensureGoogleThoughtSignatureExtraContent(&dst.Messages[i].ToolCalls[dstToolCallIndex]).ThoughtSignature = *signature
			hasToolCallThoughtSignature = true
		}

		if hasToolCallThoughtSignature {
			continue
		}

		if signature := shared.DecodeGeminiThoughtSignature(srcMsg.ReasoningSignature); signature != nil {
			ensureGoogleThoughtSignatureExtraContent(&dst.Messages[i].ToolCalls[0]).ThoughtSignature = *signature
		}
	}
}

func ensureGoogleThoughtSignatureExtraContent(tc *openai.ToolCall) *openai.ToolCallGoogleExtraContent {
	if tc.ExtraContent == nil {
		tc.ExtraContent = &openai.ToolCallExtraContent{}
	}

	if tc.ExtraContent.Google == nil {
		tc.ExtraContent.Google = &openai.ToolCallGoogleExtraContent{}
	}

	return tc.ExtraContent.Google
}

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

	type geminiOpenAIErrorDetail struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	}

	type geminiOpenAIErrorEnvelope struct {
		Error geminiOpenAIErrorDetail `json:"error"`
	}

	var arr []geminiOpenAIErrorEnvelope
	if err := json.Unmarshal(rawErr.Body, &arr); err == nil && len(arr) > 0 && arr[0].Error.Message != "" {
		detailType := arr[0].Error.Status
		if detailType == "" {
			detailType = "api_error"
		}

		return &llm.ResponseError{
			StatusCode: rawErr.StatusCode,
			Detail: llm.ErrorDetail{
				Code:    strconv.Itoa(arr[0].Error.Code),
				Message: arr[0].Error.Message,
				Type:    detailType,
			},
		}
	}

	var obj geminiOpenAIErrorEnvelope
	if err := json.Unmarshal(rawErr.Body, &obj); err == nil && obj.Error.Message != "" {
		detailType := obj.Error.Status
		if detailType == "" {
			detailType = "api_error"
		}

		return &llm.ResponseError{
			StatusCode: rawErr.StatusCode,
			Detail: llm.ErrorDetail{
				Code:    strconv.Itoa(obj.Error.Code),
				Message: obj.Error.Message,
				Type:    detailType,
			},
		}
	}

	if len(rawErr.Body) > 0 {
		return &llm.ResponseError{
			StatusCode: rawErr.StatusCode,
			Detail: llm.ErrorDetail{
				Message: string(rawErr.Body),
				Type:    "api_error",
			},
		}
	}

	return t.Outbound.TransformError(ctx, rawErr)
}
