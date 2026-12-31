package jina

import (
	"encoding/json"

	"github.com/looplj/axonhub/llm"
)

type RerankRequest struct {
	Model           string   `json:"model"`
	Query           string   `json:"query"`
	Documents       []string `json:"documents"`
	TopN            *int     `json:"top_n,omitempty"`
	ReturnDocuments *bool    `json:"return_documents,omitempty"`
}

type RerankResponse struct {
	Model   string         `json:"model"`
	Object  string         `json:"object"`
	Results []RerankResult `json:"results"`
	// Data is the Voyage AI-style rerank data array. It is only present on
	// responses from providers that use the Voyage "data" container (e.g.
	// Voyage routes through mixed channels) instead of the standard Jina
	// "results" array. transformRerankResponse prefers Results and only falls
	// back to Data when Results is empty.
	Data  []RerankDataItem `json:"data,omitempty"`
	Usage *RerankUsage     `json:"usage,omitempty"`
}

// RerankDataItem is a single Voyage AI-style rerank data row. The Document is
// captured as raw JSON because Voyage may return it as a plain string, a
// {"text": ...} object, null, or omit it entirely.
type RerankDataItem struct {
	Index          int             `json:"index"`
	RelevanceScore float64         `json:"relevance_score"`
	Document       json.RawMessage `json:"document"`
}

type RerankResult struct {
	Index          int     `json:"index"`
	RelevanceScore float64 `json:"relevance_score"`

	// Document is the original document text (optional, can be omitted to save bandwidth).
	Document *RerankDocument `json:"document,omitempty"`
}

type RerankDocument struct {
	Text string `json:"text"`
}

type RerankUsage struct {
	PromptTokens int      `json:"prompt_tokens"`
	TotalTokens  int      `json:"total_tokens"`
	Cost         *float64 `json:"cost,omitempty"`
}

type EmbeddingRequest struct {
	Input          llm.EmbeddingInput `json:"input"`
	Model          string             `json:"model"`
	Task           string             `json:"task,omitempty"`
	EncodingFormat string             `json:"encoding_format,omitempty"`
	Dimensions     *int               `json:"dimensions,omitempty"`
	User           string             `json:"user,omitempty"`
}

type EmbeddingResponse struct {
	Object string          `json:"object"`
	Data   []EmbeddingData `json:"data"`
	Model  string          `json:"model"`
	Usage  EmbeddingUsage  `json:"usage"`
}

type EmbeddingData struct {
	Object    string        `json:"object"`
	Embedding llm.Embedding `json:"embedding"`
	Index     int           `json:"index"`
}

type EmbeddingUsage struct {
	PromptTokens int64    `json:"prompt_tokens"`
	TotalTokens  int64    `json:"total_tokens"`
	Cost         *float64 `json:"cost,omitempty"`
}
