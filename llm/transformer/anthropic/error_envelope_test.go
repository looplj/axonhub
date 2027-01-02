// 职责: 验证 Anthropic 错误体只使用官方 error.type 取值，顶层 type 恒为 error，并正确映射状态码。
// 关联文件:
//
//	llm/transformer/anthropic/inbound.go
//	llm/transformer/anthropic/model.go
//	llm/transformer/transformer.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package anthropic

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	transformer "github.com/looplj/axonhub/llm/transformer"
)

func TestInboundTransformer_TransformError_OfficialEnvelope(t *testing.T) {
	inbound := NewInboundTransformer()

	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantType   string
	}{
		{
			name: "vendor type on server error",
			err: &llm.ResponseError{
				StatusCode: http.StatusInternalServerError,
				Detail:     llm.ErrorDetail{Message: "boom", Type: "upstream_error", RequestID: "upstream-1"},
			},
			wantStatus: http.StatusInternalServerError,
			wantType:   "api_error",
		},
		{
			name: "service unavailable is overloaded",
			err: &llm.ResponseError{
				StatusCode: http.StatusServiceUnavailable,
				Detail:     llm.ErrorDetail{Message: "busy", Type: "upstream_error"},
			},
			wantStatus: http.StatusServiceUnavailable,
			wantType:   "overloaded_error",
		},
		{
			name: "rate limit",
			err: &llm.ResponseError{
				StatusCode: http.StatusTooManyRequests,
				Detail:     llm.ErrorDetail{Message: "slow down", Type: "upstream_error"},
			},
			wantStatus: http.StatusTooManyRequests,
			wantType:   "rate_limit_error",
		},
		{
			name: "payment required",
			err: &llm.ResponseError{
				StatusCode: http.StatusPaymentRequired,
				Detail:     llm.ErrorDetail{Message: "billing", Type: "upstream_error"},
			},
			wantStatus: http.StatusPaymentRequired,
			wantType:   "billing_error",
		},
		{
			name: "request too large",
			err: &llm.ResponseError{
				StatusCode: http.StatusRequestEntityTooLarge,
				Detail:     llm.ErrorDetail{Message: "too large", Type: "request_too_large"},
			},
			wantStatus: http.StatusRequestEntityTooLarge,
			wantType:   "request_too_large",
		},
		{
			name:       "invalid model",
			err:        transformer.ErrInvalidModel,
			wantStatus: http.StatusNotFound,
			wantType:   "not_found_error",
		},
		{
			name:       "plain error",
			err:        context.DeadlineExceeded,
			wantStatus: http.StatusInternalServerError,
			wantType:   "api_error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := inbound.TransformError(context.Background(), tt.err)
			require.Equal(t, tt.wantStatus, result.StatusCode)
			require.Equal(t, "error", gjson.GetBytes(result.Body, "type").String())
			require.Equal(t, tt.wantType, gjson.GetBytes(result.Body, "error.type").String())
			require.True(t, gjson.GetBytes(result.Body, "request_id").Exists())
		})
	}
}

func TestInboundTransformer_TransformError_UsesGatewayRequestID(t *testing.T) {
	ctx := httpclient.WithRequestID(context.Background(), "gw-request-1")
	err := &llm.ResponseError{
		StatusCode: http.StatusInternalServerError,
		Detail:     llm.ErrorDetail{Message: "boom", Type: "upstream_error", RequestID: "upstream-1"},
	}

	result := NewInboundTransformer().TransformError(ctx, err)
	require.Equal(t, "error", gjson.GetBytes(result.Body, "type").String())
	require.Equal(t, "gw-request-1", gjson.GetBytes(result.Body, "request_id").String())
}
