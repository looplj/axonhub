// 职责: 验证 Mistral 上游错误正文解析及结构化 ErrorMessage 提取边界。
// 关联文件:
//   llm/transformer/mistral/error.go
//   llm/transformer/mistral/outbound.go
//   llm/httpclient/errors.go
//   llm/model.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package mistral

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestTransformError_Bodies(t *testing.T) {
	out := testOutbound(t)
	tests := []struct {
		name       string
		status     int
		body       string
		wantDetail llm.ErrorDetail
	}{
		{
			name:   "nested string message",
			status: 400,
			body:   `{"error":{"message":"Logprobs are not enabled for this model","type":"invalid_request_error","code":"400","param":"logprobs"}}`,
			wantDetail: llm.ErrorDetail{
				Message: "Logprobs are not enabled for this model",
				Type:    "invalid_request_error",
				Code:    "400",
				Param:   "logprobs",
			},
		},
		{
			name:   "numeric error code normalized to string",
			status: 400,
			body:   `{"error":{"message":"Logprobs are not enabled for this model","type":"invalid_request_error","code":400,"param":"logprobs"}}`,
			wantDetail: llm.ErrorDetail{
				Message: "Logprobs are not enabled for this model",
				Type:    "invalid_request_error",
				Code:    "400",
				Param:   "logprobs",
			},
		},
		{
			name:   "object message reads sibling type code param",
			status: 422,
			body:   `{"object":"error","message":{"detail":[{"type":"extra_forbidden","loc":["body","user"],"msg":"Extra inputs are not permitted","input":"probe"}]},"type":"invalid_request_error","param":"user","code":"extra_forbidden","raw_status_code":422}`,
			wantDetail: llm.ErrorDetail{
				Message: "Extra inputs are not permitted",
				Type:    "invalid_request_error",
				Code:    "extra_forbidden",
				Param:   "user",
			},
		},
		{
			name:   "object message falls back to nested type code param",
			status: 422,
			body:   `{"object":"error","message":{"detail":[{"msg":"Extra inputs are not permitted","loc":["body","user"]}],"type":"validation_error","param":"user","code":"extra_forbidden"}}`,
			wantDetail: llm.ErrorDetail{
				Message: "Extra inputs are not permitted",
				Type:    "validation_error",
				Code:    "extra_forbidden",
				Param:   "user",
			},
		},
		{
			name:   "top-level detail string",
			status: 401,
			body:   `{"detail":"Invalid API Key"}`,
			wantDetail: llm.ErrorDetail{
				Message: "Invalid API Key",
			},
		},
		{
			name:   "top-level detail msg",
			status: 422,
			body:   `{"detail":[{"msg":"Input tag 'developer' found using 'role' does not match any of the expected tags"}]}`,
			wantDetail: llm.ErrorDetail{
				Message: "Input tag 'developer' found using 'role' does not match any of the expected tags",
			},
		},
		{
			name:   "fallback raw body",
			status: 500,
			body:   `{"unexpected":true}`,
			wantDetail: llm.ErrorDetail{
				Message: `{"unexpected":true}`,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := out.TransformError(t.Context(), &httpclient.Error{
				StatusCode: tt.status,
				Body:       []byte(tt.body),
			})
			require.Equal(t, tt.status, got.StatusCode)
			require.Equal(t, tt.wantDetail, got.Detail)
		})
	}
}

func TestTransformError_NilError(t *testing.T) {
	out := testOutbound(t)
	got := out.TransformError(t.Context(), nil)
	require.Equal(t, http.StatusInternalServerError, got.StatusCode)
	require.Equal(t, http.StatusText(http.StatusInternalServerError), got.Detail.Message)
}

func TestErrorMessage_OnlyReturnsStructuredMessage(t *testing.T) {
	require.Equal(t, "Extra inputs are not permitted", ErrorMessage([]byte(`{"message":{"detail":[{"msg":"Extra inputs are not permitted"}]}}`)))
	require.Equal(t, "Invalid API Key", ErrorMessage([]byte(`{"detail":"Invalid API Key"}`)))
	require.Equal(t, "bad role", ErrorMessage([]byte(`{"detail":[{"msg":"bad role"}]}`)))
	require.Empty(t, ErrorMessage([]byte(`{"unexpected":true}`)))
	require.Empty(t, ErrorMessage([]byte(`<html>502 Bad Gateway</html>`)))
}
