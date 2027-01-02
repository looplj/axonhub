package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/samber/lo"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/internal/pkg/xjson"
	"github.com/looplj/axonhub/llm/streams"
	transformer "github.com/looplj/axonhub/llm/transformer"
)

// InboundTransformer implements transformer.Inbound for OpenAI format.
type InboundTransformer struct{}

var _ transformer.PassThroughInbound = (*InboundTransformer)(nil)

// NewInboundTransformer creates a new OpenAI InboundTransformer.
func NewInboundTransformer() *InboundTransformer {
	return &InboundTransformer{}
}

// ExtractRequestMetadata extracts minimal routing metadata from an OpenAI Chat Completions
// HTTP request without converting the full body into llm.Request.
func (t *InboundTransformer) ExtractRequestMetadata(
	_ context.Context,
	httpReq *httpclient.Request,
) (*transformer.InboundRequestMetadata, error) {
	if httpReq == nil {
		return nil, fmt.Errorf("%w: http request is nil", transformer.ErrInvalidRequest)
	}

	if len(httpReq.Body) == 0 {
		return nil, fmt.Errorf("%w: request body is empty", transformer.ErrInvalidRequest)
	}

	contentType := httpReq.Headers.Get("Content-Type")
	if !strings.Contains(strings.ToLower(contentType), "application/json") {
		return nil, fmt.Errorf("%w: unsupported content type: %s", transformer.ErrInvalidRequest, contentType)
	}

	if !gjson.ValidBytes(httpReq.Body) {
		return nil, fmt.Errorf("%w: invalid openai request json", transformer.ErrInvalidRequest)
	}

	model := gjson.GetBytes(httpReq.Body, "model").String()
	if model == "" {
		return nil, fmt.Errorf("%w: model is required", transformer.ErrInvalidRequest)
	}

	var stream *bool
	if s := gjson.GetBytes(httpReq.Body, "stream"); s.Exists() {
		stream = lo.ToPtr(s.Bool())
	}

	return &transformer.InboundRequestMetadata{
		APIFormat:       llm.APIFormatOpenAIChatCompletion,
		RequestType:     llm.RequestTypeChat,
		Model:           model,
		Stream:          stream,
		ReasoningEffort: gjson.GetBytes(httpReq.Body, "reasoning_effort").String(),
	}, nil
}

// TransformRequest transforms HTTP request to ChatCompletionRequest.
func (t *InboundTransformer) TransformRequest(
	ctx context.Context,
	httpReq *httpclient.Request,
) (*llm.Request, error) {
	if httpReq == nil {
		return nil, fmt.Errorf("%w: http request is nil", transformer.ErrInvalidRequest)
	}

	if len(httpReq.Body) == 0 {
		return nil, fmt.Errorf("%w: request body is empty", transformer.ErrInvalidRequest)
	}

	// Check content type
	contentType := httpReq.Headers.Get("Content-Type")
	if contentType == "" {
		contentType = httpReq.Headers.Get("Content-Type")
	}

	if !strings.Contains(strings.ToLower(contentType), "application/json") {
		return nil, fmt.Errorf("%w: unsupported content type: %s", transformer.ErrInvalidRequest, contentType)
	}

	// Parse into OpenAI-specific Request type
	var oaiReq Request

	err := json.Unmarshal(httpReq.Body, &oaiReq)
	if err != nil {
		return nil, fmt.Errorf("%w: failed to decode openai request: %w", transformer.ErrInvalidRequest, err)
	}

	// Validate required fields
	if oaiReq.Model == "" {
		return nil, fmt.Errorf("%w: model is required", transformer.ErrInvalidRequest)
	}

	if len(oaiReq.Messages) == 0 {
		return nil, fmt.Errorf("%w: messages are required", transformer.ErrInvalidRequest)
	}

	// Convert to unified llm.Request
	chatReq := oaiReq.ToLLMRequest()
	chatReq.RawRequest = httpReq
	chatReq.RequestType = llm.RequestTypeChat
	chatReq.APIFormat = llm.APIFormatOpenAIChatCompletion

	return chatReq, nil
}

// TransformResponse transforms ChatCompletionResponse to Response.
func (t *InboundTransformer) TransformResponse(
	ctx context.Context,
	chatResp *llm.Response,
) (*httpclient.Response, error) {
	if chatResp == nil {
		return nil, fmt.Errorf("chat completion response is nil")
	}

	// Convert to OpenAI Response format
	oaiResp := ResponseFromLLM(chatResp)

	body, err := json.Marshal(oaiResp)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal chat completion response: %w", err)
	}

	// Create generic response
	return &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       body,
		Headers: http.Header{
			"Content-Type":  []string{"application/json"},
			"Cache-Control": []string{"no-cache"},
		},
	}, nil
}

func (t *InboundTransformer) TransformStream(
	ctx context.Context,
	stream streams.Stream[*llm.Response],
) (streams.Stream[*httpclient.StreamEvent], error) {
	stream = newOpenAIInboundStream(stream, ctx)
	return streams.NoNil(streams.MapErr(stream, func(chunk *llm.Response) (*httpclient.StreamEvent, error) {
		return t.TransformStreamChunk(ctx, chunk)
	})), nil
}

func (t *InboundTransformer) TransformStreamChunk(
	ctx context.Context,
	chatResp *llm.Response,
) (*httpclient.StreamEvent, error) {
	if chatResp == nil {
		return nil, fmt.Errorf("chat completion response is nil")
	}

	if chatResp.Object == "[DONE]" {
		return &httpclient.StreamEvent{
			Data: []byte("[DONE]"),
		}, nil
	}

	// Skip events that only contain ReasoningSignature (used by Anthropic inbound)
	// OpenAI format doesn't support ReasoningSignature in streaming
	if isReasoningSignatureEvent(chatResp) {
		//nolint:nilnil // Skip this event
		return nil, nil
	}

	// Convert to OpenAI Response format
	oaiResp := ResponseFromLLM(chatResp)

	// Chat Completions clients reject chunks with no choices unless they carry
	// usage. Outbound transformers such as Responses emit metadata-only chunks.
	if isEmptyStreamChunk(oaiResp) {
		//nolint:nilnil // Skip this event
		return nil, nil
	}

	// For OpenAI, we keep the original response format as the event data
	eventData, err := json.Marshal(oaiResp)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal chat completion response: %w", err)
	}

	return &httpclient.StreamEvent{
		Type:                       "",
		Data:                       eventData,
		CleanEOFCompletionEvidence: chatResp.StreamCompletionEvidence == llm.StreamCompletionEvidenceOpenAIChatEOF,
	}, nil
}

// isEmptyStreamChunk reports whether a converted chunk has nothing a Chat
// Completions client can consume: no choices, usage, error, or citations.
func isEmptyStreamChunk(resp *Response) bool {
	return len(resp.Choices) == 0 && resp.Usage == nil && resp.Error == nil && len(resp.Citations) == 0
}

// isReasoningSignatureEvent checks if the response contains ONLY ReasoningSignature.
// This is a helper function to filter out reasoning signature events when transforming
// to OpenAI format, since OpenAI format doesn't support ReasoningSignature in streaming.
// If the response contains ONLY ReasoningSignature (pure signature event), we skip it.
// Chunks that also carry text, tool calls, a finish reason, or usage stay, because
// those fields have no other carrier. The signature itself is not written back.
func isReasoningSignatureEvent(resp *llm.Response) bool {
	if len(resp.Choices) != 1 {
		return false
	}

	choice := resp.Choices[0]
	delta := choice.Delta
	if delta == nil || delta.ReasoningSignature == nil || *delta.ReasoningSignature == "" {
		return false
	}

	// Gemini and Copilot can carry signatures on the terminal chunk.
	if finish := choice.FinishReason; finish != nil && *finish != "" {
		return false
	}
	// Keep usage that can be returned to the client. An all-zero placeholder
	// adds nothing to a signature-only chunk.
	if usage := UsageFromLLM(resp.Usage); usage != nil && *usage != (Usage{}) {
		return false
	}

	// Check if there's any other content besides the signature
	hasContent := delta.Content.Content != nil || len(delta.Content.MultipleContent) > 0
	hasReasoningContent := delta.ReasoningContent != nil && *delta.ReasoningContent != ""
	hasToolCalls := len(delta.ToolCalls) > 0
	hasRefusal := delta.Refusal != ""

	// Only skip if ONLY ReasoningSignature is present (pure signature event)
	return !hasContent && !hasReasoningContent && !hasToolCalls && !hasRefusal
}

func (t *InboundTransformer) AggregateStreamChunks(
	ctx context.Context,
	chunks []*httpclient.StreamEvent,
) ([]byte, llm.ResponseMeta, error) {
	return AggregateStreamChunks(ctx, chunks, DefaultTransformChunk)
}

// TransformError transforms LLM error response to HTTP error response.
func (t *InboundTransformer) TransformError(ctx context.Context, rawErr error) *httpclient.Error {
	if rawErr == nil || (reflect.ValueOf(rawErr).Kind() == reflect.Ptr && reflect.ValueOf(rawErr).IsNil()) {
		return &httpclient.Error{
			StatusCode: http.StatusInternalServerError,
			Status:     http.StatusText(http.StatusInternalServerError),
			Body:       xjson.MustMarshal(&OpenAIError{Detail: llm.ErrorDetail{Message: "An unexpected error occurred", Type: "unexpected_error"}}),
		}
	}

	llmErr, isLLMError := errors.AsType[*llm.ResponseError](rawErr)
	if isLLMError && llmErr == nil {
		return &httpclient.Error{
			StatusCode: http.StatusInternalServerError,
			Status:     http.StatusText(http.StatusInternalServerError),
			Body:       xjson.MustMarshal(&OpenAIError{Detail: llm.ErrorDetail{Message: "An unexpected error occurred", Type: "unexpected_error"}}),
		}
	}

	if errors.Is(rawErr, transformer.ErrInvalidModel) {
		return &httpclient.Error{
			StatusCode: http.StatusUnprocessableEntity,
			Status:     http.StatusText(http.StatusUnprocessableEntity),
			Body:       xjson.MustMarshal(&OpenAIError{Detail: llm.ErrorDetail{Message: rawErr.Error(), Type: "invalid_model_error"}}),
		}
	}

	if httpErr, ok := errors.AsType[*httpclient.Error](rawErr); ok {
		if httpErr == nil {
			return &httpclient.Error{
				StatusCode: http.StatusInternalServerError,
				Status:     http.StatusText(http.StatusInternalServerError),
				Body:       xjson.MustMarshal(&OpenAIError{Detail: llm.ErrorDetail{Message: "An unexpected error occurred", Type: "unexpected_error"}}),
			}
		}

		return normalizeHTTPErrorStatus(httpErr)
	}

	// Handle validation errors
	if errors.Is(rawErr, transformer.ErrInvalidRequest) {
		return &httpclient.Error{
			StatusCode: http.StatusBadRequest,
			Status:     http.StatusText(http.StatusBadRequest),
			Body:       xjson.MustMarshal(&OpenAIError{Detail: llm.ErrorDetail{Message: rawErr.Error(), Type: "invalid_request_error"}}),
		}
	}

	if isLLMError {
		statusCode := llmErr.StatusCode
		if statusCode == 0 && llmErr.Detail.Code == "context_length_exceeded" {
			statusCode = http.StatusBadRequest
		} else if statusCode < http.StatusBadRequest || statusCode > 599 {
			statusCode = http.StatusBadGateway
		}

		return &httpclient.Error{
			StatusCode: statusCode,
			Status:     http.StatusText(statusCode),
			Body:       xjson.MustMarshal(&OpenAIError{Detail: llmErr.Detail}),
		}
	}

	return &httpclient.Error{
		StatusCode: http.StatusInternalServerError,
		Status:     http.StatusText(http.StatusInternalServerError),
		Body:       xjson.MustMarshal(&OpenAIError{Detail: llm.ErrorDetail{Message: rawErr.Error(), Type: "internal_server_error"}}),
	}
}

// normalizeHTTPErrorStatus maps invalid error statuses to an upstream failure.
func normalizeHTTPErrorStatus(httpErr *httpclient.Error) *httpclient.Error {
	if httpErr.StatusCode >= http.StatusBadRequest && httpErr.StatusCode <= 599 {
		return httpErr
	}

	normalized := *httpErr
	normalized.StatusCode = http.StatusBadGateway
	normalized.Status = http.StatusText(http.StatusBadGateway)

	return &normalized
}
