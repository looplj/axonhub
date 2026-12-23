package jina

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

// RerankError represents an error response from the rerank API.
type RerankError struct {
	StatusCode int
	Message    string
}

func (e *RerankError) Error() string {
	return fmt.Sprintf("rerank error (status %d): %s", e.StatusCode, e.Message)
}

// Config holds configuration for Jina transformer.
type Config struct {
	BaseURL        string              `json:"base_url,omitempty"`
	APIKeyProvider auth.APIKeyProvider `json:"-"`

	// EndpointPath is an optional custom path override for this endpoint.
	// When set, it replaces the default API path (e.g., "/rerank", "/embeddings").
	// Must start with "/". Skips default version normalization when set.
	EndpointPath string `json:"endpoint_path,omitempty"`
}

// OutboundTransformer implements the outbound transformer for Jina APIs (Rerank and Embedding).
type OutboundTransformer struct {
	config *Config
}

// NewOutboundTransformer creates a new RerankOutboundTransformer.
func NewOutboundTransformer(baseURL, apiKey string) (*OutboundTransformer, error) {
	config := &Config{
		BaseURL:        baseURL,
		APIKeyProvider: auth.NewStaticKeyProvider(apiKey),
	}

	return NewOutboundTransformerWithConfig(config)
}

// NewOutboundTransformerWithConfig creates a transformer with the given config.
func NewOutboundTransformerWithConfig(config *Config) (*OutboundTransformer, error) {
	if err := validateConfig(config); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}

	if config.EndpointPath != "" {
		config.BaseURL = transformer.NormalizeBaseURL(config.BaseURL, "")
	} else {
		config.BaseURL = transformer.NormalizeBaseURL(config.BaseURL, "v1")
	}

	return &OutboundTransformer{
		config: config,
	}, nil
}

func validateConfig(config *Config) error {
	if config == nil {
		return fmt.Errorf("config cannot be nil")
	}

	if config.APIKeyProvider == nil {
		return fmt.Errorf("API key provider is required")
	}

	if config.BaseURL == "" {
		return fmt.Errorf("base URL is required")
	}

	return nil
}

func (t *OutboundTransformer) APIFormat() llm.APIFormat {
	return llm.APIFormatJinaRerank // Primary format, routing handled in methods
}

// TransformRequest transforms unified llm.Request to HTTP request (rerank or embedding).
func (t *OutboundTransformer) TransformRequest(
	ctx context.Context,
	llmReq *llm.Request,
) (*httpclient.Request, error) {
	if llmReq == nil {
		return nil, fmt.Errorf("llm request is nil")
	}
	if llmReq.Model != "" {
		ctx = auth.WithRequestModel(ctx, llmReq.Model)
	}

	//nolint:exhaustive // Checked.
	switch llmReq.RequestType {
	case llm.RequestTypeRerank:
		return t.transformRerankRequest(ctx, llmReq)
	case llm.RequestTypeEmbedding:
		return t.transformEmbeddingRequest(ctx, llmReq)
	case llm.RequestTypeCompact:
		return nil, fmt.Errorf("%w: compact is only supported by OpenAI Responses API", transformer.ErrInvalidRequest)
	default:
		return nil, fmt.Errorf("%w: %s is not supported", transformer.ErrInvalidRequest, llmReq.RequestType)
	}
}

// transformRerankRequest handles rerank request transformation.
func (t *OutboundTransformer) transformRerankRequest(
	ctx context.Context,
	llmReq *llm.Request,
) (*httpclient.Request, error) {
	// Extract rerank request from the unified request
	if llmReq.Rerank == nil {
		return nil, fmt.Errorf("rerank request is nil in llm.Request")
	}

	rerankReq := llmReq.Rerank

	// Validate required fields
	if llmReq.Model == "" {
		return nil, fmt.Errorf("model is required")
	}

	if rerankReq.Query == "" {
		return nil, fmt.Errorf("query is required")
	}

	if len(rerankReq.Documents) == 0 {
		return nil, fmt.Errorf("documents are required")
	}

	// Create Jina rerank request with model from top-level
	jinaRerankReq := RerankRequest{
		Model:           llmReq.Model,
		Query:           rerankReq.Query,
		Documents:       rerankReq.Documents,
		TopN:            rerankReq.TopN,
		ReturnDocuments: rerankReq.ReturnDocuments,
	}

	// Marshal request body
	body, err := json.Marshal(jinaRerankReq)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal rerank request: %w", err)
	}

	// Get API key from provider
	apiKey := t.config.APIKeyProvider.Get(ctx)
	if err := auth.CheckModelKeyExhausted(ctx); err != nil {
		return nil, err
	}

	// Prepare headers
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")

	// Build URL
	url := t.buildRerankURL()

	httpReq := &httpclient.Request{
		Method:  http.MethodPost,
		URL:     url,
		Headers: headers,
		Body:    body,
		Auth: &httpclient.AuthConfig{
			Type:   "bearer",
			APIKey: apiKey,
		},
		RequestType: string(llm.RequestTypeRerank),
		APIFormat:   string(llm.APIFormatJinaRerank),
	}

	return httpReq, nil
}

// transformEmbeddingRequest handles embedding request transformation.
func (t *OutboundTransformer) transformEmbeddingRequest(
	ctx context.Context,
	llmReq *llm.Request,
) (*httpclient.Request, error) {
	if llmReq.Embedding == nil {
		return nil, fmt.Errorf("embedding request is nil in llm.Request")
	}

	embReq := llmReq.Embedding

	if llmReq.Model == "" {
		return nil, fmt.Errorf("model is required")
	}

	jinaEmbReq := EmbeddingRequest{
		Input:          embReq.Input,
		Model:          llmReq.Model,
		Task:           embReq.Task,
		EncodingFormat: embReq.EncodingFormat,
		Dimensions:     embReq.Dimensions,
		User:           embReq.User,
	}

	if jinaEmbReq.Task == "" {
		jinaEmbReq.Task = "text-matching"
	}

	body, err := json.Marshal(jinaEmbReq)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal embedding request: %w", err)
	}

	// Get API key from provider
	apiKey := t.config.APIKeyProvider.Get(ctx)
	if err := auth.CheckModelKeyExhausted(ctx); err != nil {
		return nil, err
	}

	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")

	url := t.buildEmbeddingURL()

	httpReq := &httpclient.Request{
		Method:  http.MethodPost,
		URL:     url,
		Headers: headers,
		Body:    body,
		Auth: &httpclient.AuthConfig{
			Type:   "bearer",
			APIKey: apiKey,
		},
		RequestType: string(llm.RequestTypeEmbedding),
		APIFormat:   string(llm.APIFormatJinaEmbedding),
	}

	return httpReq, nil
}

// buildRerankURL constructs the rerank API URL.
func (t *OutboundTransformer) buildRerankURL() string {
	if t.config.EndpointPath != "" {
		return t.config.BaseURL + t.config.EndpointPath
	}

	return t.config.BaseURL + "/rerank"
}

// buildEmbeddingURL constructs the embedding API URL.
func (t *OutboundTransformer) buildEmbeddingURL() string {
	if t.config.EndpointPath != "" {
		return t.config.BaseURL + t.config.EndpointPath
	}

	return t.config.BaseURL + "/embeddings"
}

// TransformResponse transforms HTTP response to unified llm.Response (rerank or embedding).
func (t *OutboundTransformer) TransformResponse(
	ctx context.Context,
	httpResp *httpclient.Response,
) (*llm.Response, error) {
	if httpResp == nil {
		return nil, fmt.Errorf("http response is nil")
	}

	// Check HTTP status codes
	if httpResp.StatusCode >= 400 {
		return nil, t.TransformError(ctx, &httpclient.Error{
			StatusCode: httpResp.StatusCode,
			Body:       httpResp.Body,
		})
	}

	// Check for empty response body
	if len(httpResp.Body) == 0 {
		return nil, fmt.Errorf("response body is empty")
	}

	// Route to specialized transformers based on request APIFormat
	//nolint:exhaustive // Checked.
	switch httpResp.Request.APIFormat {
	case string(llm.APIFormatJinaEmbedding):
		return t.transformEmbeddingResponse(ctx, httpResp)
	case string(llm.APIFormatJinaRerank):
		fallthrough
	default:
		return t.transformRerankResponse(ctx, httpResp)
	}
}

// transformRerankResponse handles rerank response transformation.
func (t *OutboundTransformer) transformRerankResponse(
	ctx context.Context,
	httpResp *httpclient.Response,
) (*llm.Response, error) {
	// Unmarshal into Jina rerank response
	var jinaResp RerankResponse
	if err := json.Unmarshal(httpResp.Body, &jinaResp); err != nil {
		return nil, fmt.Errorf("failed to unmarshal rerank response: %w", err)
	}

	// Prefer the standard Jina "results" array. When it is missing or empty,
	// fall back to the Voyage AI-style "data" array (e.g. Voyage routed through
	// a multi-provider channel), so the client still receives a standard Jina
	// response. A response with neither array present yields zero results and
	// is left as an empty response for upstream empty-response detection.
	results := jinaResp.Results
	if len(results) == 0 && len(jinaResp.Data) > 0 {
		results = make([]RerankResult, len(jinaResp.Data))
		for i := range jinaResp.Data {
			results[i] = RerankResult{
				Index:          jinaResp.Data[i].Index,
				RelevanceScore: jinaResp.Data[i].RelevanceScore,
				Document:       parseRerankDocument(jinaResp.Data[i].Document),
			}
		}
	}

	// Convert to llm.RerankResponse (without Model field)
	llmRerankResp := llm.RerankResponse{
		Object:  jinaResp.Object,
		Results: make([]llm.RerankResult, len(results)),
	}

	// Convert results
	for i, result := range results {
		var doc *llm.RerankDocument
		if result.Document != nil {
			doc = &llm.RerankDocument{
				Text: result.Document.Text,
			}
		}

		llmRerankResp.Results[i] = llm.RerankResult{
			Index:          result.Index,
			RelevanceScore: result.RelevanceScore,
			Document:       doc,
		}
	}

	// Build unified response
	llmResp := &llm.Response{
		RequestType: llm.RequestTypeRerank,
		APIFormat:   llm.APIFormatJinaRerank,
		Rerank:      &llmRerankResp,
		Model:       jinaResp.Model,
	}

	// Set usage on Response. Voyage reports only total_tokens; for rerank there
	// are no completion tokens, so the total is the billable input count.
	// Mirror it into PromptTokens when prompt_tokens is absent, otherwise input
	// token pricing would compute zero cost for these successful calls.
	if jinaResp.Usage != nil {
		promptTokens := jinaResp.Usage.PromptTokens
		totalTokens := jinaResp.Usage.TotalTokens
		if promptTokens == 0 && totalTokens > 0 {
			promptTokens = totalTokens
		}

		llmResp.Usage = &llm.Usage{
			PromptTokens: int64(promptTokens),
			TotalTokens:  int64(totalTokens),
		}
	}

	return llmResp, nil
}

// parseRerankDocument parses a document field that may arrive as a plain
// string, a {"text": ...} object, null, or be entirely absent. It returns nil
// when the field is missing, null, or malformed.
func parseRerankDocument(raw []byte) *RerankDocument {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}

	// A JSON string (quoted text) carries the document text directly.
	var text string
	if err := json.Unmarshal(trimmed, &text); err == nil {
		return &RerankDocument{Text: text}
	}

	// A JSON object with a "text" member. Treat a missing or null "text" as an
	// absent document rather than fabricating {"text":""}.
	var doc struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal(trimmed, &doc); err != nil || doc.Text == nil {
		return nil
	}
	return &RerankDocument{Text: *doc.Text}
}

// transformEmbeddingResponse handles embedding response transformation.
func (t *OutboundTransformer) transformEmbeddingResponse(
	ctx context.Context,
	httpResp *httpclient.Response,
) (*llm.Response, error) {
	// Unmarshal into Jina embedding response
	var jinaResp EmbeddingResponse
	if err := json.Unmarshal(httpResp.Body, &jinaResp); err != nil {
		return nil, fmt.Errorf("failed to unmarshal embedding response: %w", err)
	}

	// Convert to llm.EmbeddingResponse (without Model field)
	llmEmbeddingResp := llm.EmbeddingResponse{
		Object: jinaResp.Object,
		Data:   make([]llm.EmbeddingData, len(jinaResp.Data)),
	}

	// Convert data
	for i, data := range jinaResp.Data {
		llmEmbeddingResp.Data[i] = llm.EmbeddingData{
			Object:    data.Object,
			Embedding: data.Embedding,
			Index:     data.Index,
		}
	}

	llmResp := &llm.Response{
		RequestType: llm.RequestTypeEmbedding,
		APIFormat:   llm.APIFormatJinaEmbedding,
		Embedding:   &llmEmbeddingResp,
		Model:       jinaResp.Model,
	}

	// Set usage on Response
	if jinaResp.Usage.PromptTokens > 0 || jinaResp.Usage.TotalTokens > 0 {
		llmResp.Usage = &llm.Usage{
			PromptTokens: jinaResp.Usage.PromptTokens,
			TotalTokens:  jinaResp.Usage.TotalTokens,
		}
	}

	return llmResp, nil
}

// TransformStream - Rerank doesn't support streaming.
func (t *OutboundTransformer) TransformStream(
	ctx context.Context,
	req *httpclient.Request,
	stream streams.Stream[*httpclient.StreamEvent],
) (streams.Stream[*llm.Response], error) {
	return nil, fmt.Errorf("rerank does not support streaming")
}

// AggregateStreamChunks - Rerank doesn't support streaming.
func (t *OutboundTransformer) AggregateStreamChunks(
	ctx context.Context, _ *httpclient.Request,
	chunks []*httpclient.StreamEvent,
) ([]byte, llm.ResponseMeta, error) {
	return nil, llm.ResponseMeta{}, fmt.Errorf("rerank does not support streaming")
}

// TransformError transforms HTTP error response to unified error response.
func (t *OutboundTransformer) TransformError(
	ctx context.Context,
	httpErr *httpclient.Error,
) *llm.ResponseError {
	if httpErr == nil {
		return &llm.ResponseError{
			StatusCode: http.StatusInternalServerError,
			Detail: llm.ErrorDetail{
				Message: http.StatusText(http.StatusInternalServerError),
				Type:    "api_error",
			},
		}
	}

	if detail, ok := shared.ParseOpenAIErrorDetail(httpErr.Body); ok {
		return &llm.ResponseError{
			StatusCode: httpErr.StatusCode,
			Detail:     detail,
		}
	}

	var topLevelError struct {
		Message json.RawMessage `json:"message"`
		Detail  json.RawMessage `json:"detail"`
	}
	if err := json.Unmarshal(httpErr.Body, &topLevelError); err == nil {
		topMessage := extractTopLevelErrorMessage(topLevelError.Message)
		if topMessage == "" {
			topMessage = extractTopLevelErrorMessage(topLevelError.Detail)
		}
		if topMessage != "" {
			return &llm.ResponseError{
				StatusCode: httpErr.StatusCode,
				Detail: llm.ErrorDetail{
					Message: topMessage,
					Type:    "api_error",
				},
			}
		}
	}

	// If JSON parsing fails, use upstream status text
	return &llm.ResponseError{
		StatusCode: httpErr.StatusCode,
		Detail: llm.ErrorDetail{
			Message: http.StatusText(httpErr.StatusCode),
			Type:    "api_error",
		},
	}
}

func extractTopLevelErrorMessage(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return s
		}
	}
	if trimmed[0] == '[' {
		var items []struct {
			Msg     string `json:"msg"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(trimmed, &items); err == nil {
			for _, item := range items {
				if item.Msg != "" {
					return item.Msg
				}
				if item.Message != "" {
					return item.Message
				}
			}
		}
	}
	return ""
}
