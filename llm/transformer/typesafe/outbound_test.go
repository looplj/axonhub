package typesafe

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestOutboundTransformer_TransformRequest(t *testing.T) {
	cfg := &Config{
		BaseURL:        "https://api.typesafe.ai/v1",
		APIKeyProvider: auth.NewStaticKeyProvider("sk-test-typesafe-key"),
	}
	outbound, err := NewOutboundTransformerWithConfig(cfg)
	require.NoError(t, err)

	ctx := context.Background()
	llmReq := &llm.Request{
		Model:       "jev-latest",
		RequestType: llm.RequestTypeSystemOne,
		APIFormat:   llm.APIFormatTypeSafeSystemOne,
		SystemOne: &llm.SystemOneRequest{
			State: "Sample state",
			Questions: map[string]llm.SystemOneQuestion{
				"check": {Type: "noul", Instructions: "True?"},
			},
		},
	}

	httpReq, err := outbound.TransformRequest(ctx, llmReq)
	require.NoError(t, err)
	require.Equal(t, http.MethodPost, httpReq.Method)
	require.Equal(t, "https://api.typesafe.ai/v1/systemone", httpReq.URL)
	require.Equal(t, "sk-test-typesafe-key", httpReq.Auth.APIKey)
	require.Contains(t, string(httpReq.Body), `"state":"Sample state"`)
}

func TestOutboundTransformer_TransformResponse(t *testing.T) {
	cfg := &Config{
		BaseURL:        "https://api.typesafe.ai/v1",
		APIKeyProvider: auth.NewStaticKeyProvider("sk-test-typesafe-key"),
	}
	outbound, err := NewOutboundTransformerWithConfig(cfg)
	require.NoError(t, err)

	ctx := context.Background()
	rawResp := []byte(`{
		"model": "jev-latest",
		"answers": {
			"check": {
				"type": "noul",
				"noul": 0.945
			}
		},
		"usage": {
			"input_tokens": 120,
			"output_tokens": 0
		}
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       rawResp,
		Request: &httpclient.Request{
			APIFormat: string(llm.APIFormatTypeSafeSystemOne),
		},
	}

	llmResp, err := outbound.TransformResponse(ctx, httpResp)
	require.NoError(t, err)
	require.Equal(t, "jev-latest", llmResp.Model)
	require.Equal(t, llm.RequestTypeSystemOne, llmResp.RequestType)
	require.NotNil(t, llmResp.SystemOne)
	require.NotNil(t, llmResp.Usage)
	require.Equal(t, int64(120), llmResp.Usage.PromptTokens)
	require.Equal(t, int64(0), llmResp.Usage.CompletionTokens)
}

func TestOutboundTransformer_TransformResponse_NumericPrecision(t *testing.T) {
	cfg := &Config{
		BaseURL:        "https://api.typesafe.ai/v1",
		APIKeyProvider: auth.NewStaticKeyProvider("sk-test-typesafe-key"),
	}
	outbound, err := NewOutboundTransformerWithConfig(cfg)
	require.NoError(t, err)

	ctx := context.Background()
	// JSON containing 64-bit snowflake in extra/legend and exact probabilities
	rawResp := []byte(`{
		"model": "jev-latest",
		"answers": {
			"quality": {
				"type": "score",
				"score": 4.5,
				"probabilities": {"1": 0.05, "2": 0.95},
				"legend": {"level_id": 9007199254740999}
			}
		},
		"usage": {
			"input_tokens": 100,
			"output_tokens": 0
		}
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       rawResp,
		Request: &httpclient.Request{
			APIFormat: string(llm.APIFormatTypeSafeSystemOne),
		},
	}

	llmResp, err := outbound.TransformResponse(ctx, httpResp)
	require.NoError(t, err)
	require.NotNil(t, llmResp.SystemOne)
	ans := llmResp.SystemOne.Answers["quality"]
	require.Equal(t, "score", ans.Type)
	require.NotNil(t, ans.Score)
	require.Equal(t, 4.5, *ans.Score)

	// Check that probabilities and legend preserve string/exact representation
	probs, ok := ans.Probabilities.(map[string]any)
	require.True(t, ok)
	require.Equal(t, "0.95", fmt.Sprintf("%v", probs["2"]))

	legend, ok := ans.Legend.(map[string]any)
	require.True(t, ok)
	require.Equal(t, "9007199254740999", fmt.Sprintf("%v", legend["level_id"]))
}

func TestOutboundTransformer_TransformError_PreservesCause(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.typesafe.ai/v1", "sk-test")
	require.NoError(t, err)

	ctx := context.Background()
	origHttpErr := &httpclient.Error{
		StatusCode: http.StatusTooManyRequests,
		Status:     "429 Too Many Requests",
		Body:       []byte(`{"error":{"message":"RPM limit exceeded","type":"rate_limit_error","code":"rate_limit"}}`),
	}

	respErr := outbound.TransformError(ctx, origHttpErr)
	require.NotNil(t, respErr)
	require.Equal(t, http.StatusTooManyRequests, respErr.StatusCode)
	require.Equal(t, "RPM limit exceeded", respErr.Detail.Message)
	require.Equal(t, origHttpErr, respErr.Cause)

	// Verify errors.As properly unwraps and extracts origHttpErr
	var targetHttpErr *httpclient.Error
	require.True(t, errors.As(respErr, &targetHttpErr))
	require.Equal(t, http.StatusTooManyRequests, targetHttpErr.StatusCode)
}

func TestOutboundTransformer_TransformResponse_InvalidJSON(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.typesafe.ai/v1", "sk-test")
	require.NoError(t, err)

	ctx := context.Background()
	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       []byte(`{"model": "jev-latest"} trailing malformed data`),
		Request: &httpclient.Request{
			APIFormat: string(llm.APIFormatTypeSafeSystemOne),
		},
	}

	_, err = outbound.TransformResponse(ctx, httpResp)
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid json")
}

func TestOutboundTransformer_TransformResponse_CloudflareEnvelope(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.typesafe.ai/v1", "sk-test")
	require.NoError(t, err)

	ctx := context.Background()
	rawResp := []byte(`{
		"result": {
			"model": "clef-flash",
			"answers": {
				"approve": {
					"type": "noul",
					"noul": 0.9328
				}
			},
			"usage": {
				"input_tokens": 158,
				"output_tokens": 0
			}
		},
		"success": true,
		"errors": [],
		"messages": []
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       rawResp,
		Request: &httpclient.Request{
			APIFormat: string(llm.APIFormatTypeSafeSystemOne),
		},
	}

	llmResp, err := outbound.TransformResponse(ctx, httpResp)
	require.NoError(t, err)
	require.Equal(t, "clef-flash", llmResp.Model)
	require.NotNil(t, llmResp.SystemOne)
	require.NotNil(t, llmResp.Usage)
	require.Equal(t, int64(158), llmResp.Usage.PromptTokens)

	ans, ok := llmResp.SystemOne.Answers["approve"]
	require.True(t, ok)
	require.Equal(t, "noul", ans.Type)
	require.NotNil(t, ans.Noul)
	require.InDelta(t, 0.9328, *ans.Noul, 1e-9)
}

func TestOutboundTransformer_TransformResponse_CloudflareEnvelopeFailure(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.typesafe.ai/v1", "sk-test")
	require.NoError(t, err)

	ctx := context.Background()
	rawResp := []byte(`{
		"result": null,
		"success": false,
		"errors": [{"code": 7000, "message": "No route for that URI"}],
		"messages": []
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       rawResp,
		Request: &httpclient.Request{
			APIFormat: string(llm.APIFormatTypeSafeSystemOne),
		},
	}

	_, err = outbound.TransformResponse(ctx, httpResp)
	require.Error(t, err)

	var respErr *llm.ResponseError
	require.True(t, errors.As(err, &respErr))
	require.Equal(t, http.StatusBadGateway, respErr.StatusCode)
	require.Contains(t, respErr.Detail.Message, "No route for that URI")
}

func TestOutboundTransformer_TransformResponse_CloudflareEnvelopeMissingResult(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.typesafe.ai/v1", "sk-test")
	require.NoError(t, err)

	ctx := context.Background()
	rawResp := []byte(`{"success": true, "errors": [], "messages": []}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       rawResp,
		Request: &httpclient.Request{
			APIFormat: string(llm.APIFormatTypeSafeSystemOne),
		},
	}

	_, err = outbound.TransformResponse(ctx, httpResp)
	require.Error(t, err)

	var respErr *llm.ResponseError
	require.True(t, errors.As(err, &respErr))
	require.Equal(t, http.StatusBadGateway, respErr.StatusCode)
	require.Contains(t, respErr.Detail.Message, "result")
}

// envelopeResponse wraps a raw body in the response the transformer receives, so
// each envelope shape can be exercised without repeating the same boilerplate.
func envelopeResponse(t *testing.T, body string) *httpclient.Response {
	t.Helper()

	return &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       []byte(body),
		Request: &httpclient.Request{
			APIFormat: string(llm.APIFormatTypeSafeSystemOne),
		},
	}
}

func TestOutboundTransformer_TransformResponse_CloudflareEnvelopeErrorShapes(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.typesafe.ai/v1", "sk-test")
	require.NoError(t, err)

	tests := []struct {
		name    string
		body    string
		wantMsg string
	}{
		{
			name:    "string error",
			body:    `{"success": false, "result": null, "error": "upstream boom"}`,
			wantMsg: "upstream boom",
		},
		{
			name:    "error object with message",
			body:    `{"success": false, "result": null, "error": {"code": 7000, "message": "object boom"}}`,
			wantMsg: "object boom",
		},
		{
			name:    "error object with detail",
			body:    `{"success": false, "result": null, "error": {"detail": "detail boom"}}`,
			wantMsg: "detail boom",
		},
		{
			name:    "errors array of objects",
			body:    `{"success": false, "result": null, "errors": [{"message": "first"}, {"message": "second"}]}`,
			wantMsg: "first; second",
		},
		{
			name:    "messages array",
			body:    `{"success": false, "result": null, "messages": ["msg one", "msg two"]}`,
			wantMsg: "msg one; msg two",
		},
		{
			name:    "no error text falls back to a generic message",
			body:    `{"success": false, "result": null, "errors": [], "messages": []}`,
			wantMsg: "upstream request failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := outbound.TransformResponse(context.Background(), envelopeResponse(t, tt.body))
			require.Error(t, err)

			var respErr *llm.ResponseError
			require.True(t, errors.As(err, &respErr))
			require.Equal(t, http.StatusBadGateway, respErr.StatusCode)
			require.Equal(t, tt.wantMsg, respErr.Detail.Message)
		})
	}
}

func TestOutboundTransformer_TransformResponse_CloudflareEnvelopeMalformed(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.typesafe.ai/v1", "sk-test")
	require.NoError(t, err)

	tests := []struct {
		name    string
		body    string
		wantMsg string
	}{
		{
			name: "null success is an envelope, not a plain response",
			body: `{"success": null, "result": {"model": "clef-flash",
				"answers": {"approve": {"type": "noul", "noul": 0.9328}}}}`,
			wantMsg: "systemone response envelope has an invalid success flag",
		},
		{
			name:    "non-boolean success",
			body:    `{"success": "yes", "result": {"model": "clef-flash"}}`,
			wantMsg: "systemone response envelope has an invalid success flag",
		},
		{
			name:    "empty result object",
			body:    `{"success": true, "result": {"model": "", "answers": null}}`,
			wantMsg: "systemone response envelope result is empty",
		},
		{
			name:    "result without systemone fields",
			body:    `{"success": true, "result": {"unexpected": true}}`,
			wantMsg: "systemone response envelope result is empty",
		},
		{
			name:    "null result",
			body:    `{"success": true, "result": null}`,
			wantMsg: "systemone response envelope is missing result",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := outbound.TransformResponse(context.Background(), envelopeResponse(t, tt.body))
			require.Error(t, err)

			var respErr *llm.ResponseError
			require.True(t, errors.As(err, &respErr))
			require.Equal(t, http.StatusBadGateway, respErr.StatusCode)
			require.Equal(t, tt.wantMsg, respErr.Detail.Message)
		})
	}
}

func TestOutboundTransformer_TransformError_StructuredParamAndNumericCode(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://ai-gateway.vercel.sh/typesafe/v1", "vck-test")
	require.NoError(t, err)

	respErr := outbound.TransformError(context.Background(), &httpclient.Error{
		StatusCode: http.StatusBadRequest,
		Body:       []byte(`{"error":{"message":"Invalid question criteria","type":"invalid_request_error","param":{"question":"department"},"code":400}}`),
	})
	require.Equal(t, http.StatusBadRequest, respErr.StatusCode)
	require.Equal(t, "Invalid question criteria", respErr.Detail.Message)
	require.Equal(t, `{"question":"department"}`, respErr.Detail.Param)
	require.Equal(t, "400", respErr.Detail.Code)
}
