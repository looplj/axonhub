// 职责: 验证 Jina Rerank 出站转换对 Voyage AI data 数组、Cohere/Vercel 响应与结构化错误的兼容。
// 关联文件:
//
//	llm/transformer/jina/model.go
//	llm/transformer/jina/outbound.go
//	llm/transformer/jina/rerank_inbound.go
//
// 注意事项:
//
//	标准 results 优先于 Voyage data；两者都缺失时保持空结果，交由空响应检测处理。
package jina

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
)

func newRerankOutboundForTest(t *testing.T) *OutboundTransformer {
	t.Helper()

	outbound, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL:        "https://api.voyageai.com/v1",
		APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
	})
	require.NoError(t, err)

	return outbound
}

func newRerankHTTPResponseForTest(body string) *httpclient.Response {
	return &httpclient.Response{
		StatusCode: http.StatusOK,
		Headers: http.Header{
			"Content-Type": []string{"application/json"},
		},
		Body: []byte(body),
		Request: &httpclient.Request{
			APIFormat: string(llm.APIFormatJinaRerank),
		},
	}
}

func TestRerankTransformResponse_StandardJina(t *testing.T) {
	outbound := newRerankOutboundForTest(t)

	body := `{
		"model": "jina-reranker-v2-base-multilingual",
		"object": "list",
		"results": [
			{"index": 0, "relevance_score": 0.98, "document": {"text": "alpha"}},
			{"index": 1, "relevance_score": 0.31, "document": {"text": "beta"}}
		],
		"usage": {"prompt_tokens": 12, "total_tokens": 12}
	}`

	llmResp, err := outbound.TransformResponse(context.Background(), newRerankHTTPResponseForTest(body))
	require.NoError(t, err)
	require.NotNil(t, llmResp)
	require.Equal(t, llm.RequestTypeRerank, llmResp.RequestType)
	require.Equal(t, llm.APIFormatJinaRerank, llmResp.APIFormat)
	require.Equal(t, "jina-reranker-v2-base-multilingual", llmResp.Model)
	require.NotNil(t, llmResp.Rerank)
	require.Equal(t, "list", llmResp.Rerank.Object)
	require.Len(t, llmResp.Rerank.Results, 2)

	require.Equal(t, 0, llmResp.Rerank.Results[0].Index)
	require.InDelta(t, 0.98, llmResp.Rerank.Results[0].RelevanceScore, 1e-9)
	require.NotNil(t, llmResp.Rerank.Results[0].Document)
	require.Equal(t, "alpha", llmResp.Rerank.Results[0].Document.Text)

	require.Equal(t, 1, llmResp.Rerank.Results[1].Index)
	require.InDelta(t, 0.31, llmResp.Rerank.Results[1].RelevanceScore, 1e-9)
	require.Equal(t, "beta", llmResp.Rerank.Results[1].Document.Text)

	require.NotNil(t, llmResp.Usage)
	require.Equal(t, int64(12), llmResp.Usage.PromptTokens)
	require.Equal(t, int64(12), llmResp.Usage.TotalTokens)
}

func TestRerankTransformResponse_VoyageData(t *testing.T) {
	outbound := newRerankOutboundForTest(t)

	// Voyage AI returns the reranked rows under "data" and only reports
	// total_tokens in usage. The document may be a string, a {"text": ...}
	// object, null, or missing entirely.
	body := `{
		"object": "list",
		"model": "rerank-2.5",
		"data": [
			{"index": 0, "relevance_score": 0.95, "document": "alpha"},
			{"index": 1, "relevance_score": 0.42, "document": {"text": "beta"}},
			{"index": 2, "relevance_score": 0.08, "document": null},
			{"index": 3, "relevance_score": 0.01}
		],
		"usage": {"total_tokens": 26}
	}`

	llmResp, err := outbound.TransformResponse(context.Background(), newRerankHTTPResponseForTest(body))
	require.NoError(t, err)
	require.NotNil(t, llmResp)
	require.Equal(t, "rerank-2.5", llmResp.Model)
	require.NotNil(t, llmResp.Rerank)
	require.Equal(t, "list", llmResp.Rerank.Object)
	require.Len(t, llmResp.Rerank.Results, 4)

	require.Equal(t, 0, llmResp.Rerank.Results[0].Index)
	require.InDelta(t, 0.95, llmResp.Rerank.Results[0].RelevanceScore, 1e-9)
	require.NotNil(t, llmResp.Rerank.Results[0].Document)
	require.Equal(t, "alpha", llmResp.Rerank.Results[0].Document.Text)

	require.Equal(t, 1, llmResp.Rerank.Results[1].Index)
	require.InDelta(t, 0.42, llmResp.Rerank.Results[1].RelevanceScore, 1e-9)
	require.NotNil(t, llmResp.Rerank.Results[1].Document)
	require.Equal(t, "beta", llmResp.Rerank.Results[1].Document.Text)

	require.Nil(t, llmResp.Rerank.Results[2].Document)
	require.Nil(t, llmResp.Rerank.Results[3].Document)

	// Voyage reports only total_tokens; for rerank the total is the input
	// count, so it must also populate PromptTokens for cost accounting.
	require.NotNil(t, llmResp.Usage)
	require.Equal(t, int64(26), llmResp.Usage.PromptTokens)
	require.Equal(t, int64(26), llmResp.Usage.TotalTokens)
}

func TestRerankTransformResponse_PreservesExplicitPromptTokens(t *testing.T) {
	outbound := newRerankOutboundForTest(t)

	// When the upstream reports a distinct prompt_tokens value, it must not
	// be overwritten by the total_tokens fallback.
	body := `{
		"object": "list",
		"model": "rerank-2.5",
		"data": [
			{"index": 0, "relevance_score": 0.5, "document": "alpha"},
			{"index": 1, "relevance_score": 0.1, "document": "beta"}
		],
		"usage": {"prompt_tokens": 30, "total_tokens": 30}
	}`

	llmResp, err := outbound.TransformResponse(context.Background(), newRerankHTTPResponseForTest(body))
	require.NoError(t, err)
	require.NotNil(t, llmResp)
	require.NotNil(t, llmResp.Usage)
	require.Equal(t, int64(30), llmResp.Usage.PromptTokens)
	require.Equal(t, int64(30), llmResp.Usage.TotalTokens)
}

func TestRerankTransformResponse_MalformedDocumentValue(t *testing.T) {
	outbound := newRerankOutboundForTest(t)

	// A non-string, non-object document value, and objects without a textual
	// "text" member, must not fail the whole response nor fabricate an empty
	// document; they are treated as absent.
	body := `{
		"object": "list",
		"model": "rerank-2.5",
		"data": [
			{"index": 0, "relevance_score": 0.5, "document": 123},
			{"index": 1, "relevance_score": 0.5, "document": [1, 2]},
			{"index": 2, "relevance_score": 0.5, "document": {}},
			{"index": 3, "relevance_score": 0.5, "document": {"text": null}},
			{"index": 4, "relevance_score": 0.5, "document": {"other": "x"}},
			{"index": 5, "relevance_score": 0.5, "document": {"text": ""}}
		]
	}`

	llmResp, err := outbound.TransformResponse(context.Background(), newRerankHTTPResponseForTest(body))
	require.NoError(t, err)
	require.Len(t, llmResp.Rerank.Results, 6)
	require.Nil(t, llmResp.Rerank.Results[0].Document)
	require.Nil(t, llmResp.Rerank.Results[1].Document)
	require.Nil(t, llmResp.Rerank.Results[2].Document)
	require.Nil(t, llmResp.Rerank.Results[3].Document)
	require.Nil(t, llmResp.Rerank.Results[4].Document)
	// An explicit empty string is a valid document and must be preserved.
	require.NotNil(t, llmResp.Rerank.Results[5].Document)
	require.Equal(t, "", llmResp.Rerank.Results[5].Document.Text)
}

func TestRerankTransformResponse_PreferResultsOverData(t *testing.T) {
	outbound := newRerankOutboundForTest(t)

	body := `{
		"object": "list",
		"model": "rerank-2.5",
		"results": [{"index": 1, "relevance_score": 0.77, "document": {"text": "from-results"}}],
		"data": [{"index": 9, "relevance_score": 0.11, "document": "from-data"}],
		"usage": {"prompt_tokens": 3, "total_tokens": 5}
	}`

	llmResp, err := outbound.TransformResponse(context.Background(), newRerankHTTPResponseForTest(body))
	require.NoError(t, err)
	require.Len(t, llmResp.Rerank.Results, 1)
	require.Equal(t, 1, llmResp.Rerank.Results[0].Index)
	require.Equal(t, "from-results", llmResp.Rerank.Results[0].Document.Text)
	require.Equal(t, int64(3), llmResp.Usage.PromptTokens)
	require.Equal(t, int64(5), llmResp.Usage.TotalTokens)
}

func TestRerankTransformResponse_EmptyResults(t *testing.T) {
	outbound := newRerankOutboundForTest(t)

	cases := map[string]string{
		"empty results array": `{"model":"m","object":"list","results":[],"usage":{"total_tokens":5}}`,
		"empty data array":    `{"model":"m","object":"list","data":[],"usage":{"total_tokens":5}}`,
		"neither array":       `{"model":"m","object":"list","usage":{"total_tokens":5}}`,
		"empty object":        `{}`,
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			llmResp, err := outbound.TransformResponse(context.Background(), newRerankHTTPResponseForTest(body))
			require.NoError(t, err)
			require.NotNil(t, llmResp)
			require.NotNil(t, llmResp.Rerank)
			// Empty results must stay empty so upstream empty-response
			// detection can retry; they must never be faked as success.
			require.Empty(t, llmResp.Rerank.Results)
		})
	}
}

func TestRerankTransformResponse_InvalidJSON(t *testing.T) {
	outbound := newRerankOutboundForTest(t)

	_, err := outbound.TransformResponse(context.Background(), newRerankHTTPResponseForTest(`{"results": [`))
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to unmarshal rerank response")
}

func TestRerankTransformResponse_EmptyBody(t *testing.T) {
	outbound := newRerankOutboundForTest(t)

	httpResp := newRerankHTTPResponseForTest("")
	httpResp.Body = nil

	_, err := outbound.TransformResponse(context.Background(), httpResp)
	require.Error(t, err)
	require.Contains(t, err.Error(), "response body is empty")
}

func TestRerankTransformResponse_VoyageEndToEnd(t *testing.T) {
	outbound := newRerankOutboundForTest(t)
	inbound := NewRerankInboundTransformer()

	voyageBody := `{
		"object": "list",
		"model": "rerank-2.5",
		"data": [
			{"index": 0, "relevance_score": 0.91, "document": "alpha"},
			{"index": 1, "relevance_score": 0.13, "document": "beta"}
		],
		"usage": {"total_tokens": 18}
	}`

	llmResp, err := outbound.TransformResponse(context.Background(), newRerankHTTPResponseForTest(voyageBody))
	require.NoError(t, err)

	// The inbound transformer is shared by /v1/rerank and /jina/v1/rerank,
	// so this exercises the exact response the client receives from both.
	httpResp, err := inbound.TransformResponse(context.Background(), llmResp)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, httpResp.StatusCode)

	var raw map[string]any
	require.NoError(t, json.Unmarshal(httpResp.Body, &raw))
	require.Contains(t, raw, "results")
	require.NotContains(t, raw, "data")
	require.Equal(t, "list", raw["object"])
	require.Equal(t, "rerank-2.5", raw["model"])

	var jinaResp RerankResponse
	require.NoError(t, json.Unmarshal(httpResp.Body, &jinaResp))
	require.Len(t, jinaResp.Results, 2)
	require.Equal(t, "alpha", jinaResp.Results[0].Document.Text)
	require.Equal(t, "beta", jinaResp.Results[1].Document.Text)
	require.NotNil(t, jinaResp.Usage)
	require.Equal(t, 18, jinaResp.Usage.TotalTokens)
}

func TestRerankTransformResponse_VercelCohereCompatibleAndErrors(t *testing.T) {
	outbound, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL:        "https://ai-gateway.vercel.sh/v1",
		APIKeyProvider: auth.NewStaticKeyProvider("vck-test"),
	})
	require.NoError(t, err)

	topN := 2
	retDocs := true
	req, err := outbound.TransformRequest(context.Background(), &llm.Request{
		Model:       "cohere/rerank-v3.5",
		RequestType: llm.RequestTypeRerank,
		APIFormat:   llm.APIFormatJinaRerank,
		Rerank: &llm.RerankRequest{
			Query:           "capital of the US",
			Documents:       []string{"Carson City", "Washington, D.C."},
			TopN:            &topN,
			ReturnDocuments: &retDocs,
		},
	})
	require.NoError(t, err)
	require.Equal(t, "https://ai-gateway.vercel.sh/v1/rerank", req.URL)

	cohereBody := `{
		"id": "gen_01JXYZ",
		"results": [
			{"index": 1, "relevance_score": 0.999071, "document": {"text": "Washington, D.C."}},
			{"index": 0, "relevance_score": 0.32713}
		],
		"meta": {
			"api_version": {"version": "2"},
			"billed_units": {"search_units": 1}
		}
	}`
	resp, err := outbound.TransformResponse(context.Background(), newRerankHTTPResponseForTest(cohereBody))
	require.NoError(t, err)
	require.Len(t, resp.Rerank.Results, 2)
	require.Equal(t, 1, resp.Rerank.Results[0].Index)
	require.NotNil(t, resp.Rerank.Results[0].Document)
	require.Equal(t, "Washington, D.C.", resp.Rerank.Results[0].Document.Text)
	require.Nil(t, resp.Rerank.Results[1].Document)
	require.Nil(t, resp.Usage)

	structuredErr := outbound.TransformError(context.Background(), &httpclient.Error{
		StatusCode: http.StatusBadRequest,
		Body:       []byte(`{"error":{"message":"Invalid rerank parameter","type":"invalid_request_error","param":{"field":"top_n"},"code":400}}`),
	})
	require.Equal(t, "Invalid rerank parameter", structuredErr.Detail.Message)
	require.Equal(t, `{"field":"top_n"}`, structuredErr.Detail.Param)
	require.Equal(t, "400", structuredErr.Detail.Code)

	cohereErr := outbound.TransformError(context.Background(), &httpclient.Error{
		StatusCode: http.StatusUnauthorized,
		Body:       []byte(`{"message":"invalid api token"}`),
	})
	require.Equal(t, "invalid api token", cohereErr.Detail.Message)

	fastAPIWithError := outbound.TransformError(context.Background(), &httpclient.Error{
		StatusCode: http.StatusUnprocessableEntity,
		Body:       []byte(`{"error":{"message":"validation failed","type":"invalid_request_error"},"detail":[{"loc":["body","top_n"],"msg":"value is not a valid integer"}]}`),
	})
	require.Equal(t, "validation failed", fastAPIWithError.Detail.Message)
	require.Equal(t, "invalid_request_error", fastAPIWithError.Detail.Type)

	fastAPIArrayOnly := outbound.TransformError(context.Background(), &httpclient.Error{
		StatusCode: http.StatusUnprocessableEntity,
		Body:       []byte(`{"detail":[{"loc":["body","top_n"],"msg":"value is not a valid integer"}]}`),
	})
	require.Equal(t, "value is not a valid integer", fastAPIArrayOnly.Detail.Message)
}
