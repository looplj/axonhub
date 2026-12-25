// 职责: 固定 Gemini 错误信封的状态映射、整数 code 与 details 数组形状。
// 关联文件:
//
//	llm/transformer/gemini/inbound.go
//	llm/transformer/gemini/model.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package gemini

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
)

func TestInboundTransformer_TransformErrorStatusMapping(t *testing.T) {
	transformer := NewInboundTransformer()

	tests := []struct {
		status     int
		wantStatus string
	}{
		{status: http.StatusBadRequest, wantStatus: "INVALID_ARGUMENT"},
		{status: http.StatusUnauthorized, wantStatus: "UNAUTHENTICATED"},
		{status: http.StatusPaymentRequired, wantStatus: "FAILED_PRECONDITION"},
		{status: http.StatusForbidden, wantStatus: "PERMISSION_DENIED"},
		{status: http.StatusNotFound, wantStatus: "NOT_FOUND"},
		{status: http.StatusGone, wantStatus: "NOT_FOUND"},
		{status: http.StatusRequestEntityTooLarge, wantStatus: "INVALID_ARGUMENT"},
		{status: http.StatusTooManyRequests, wantStatus: "RESOURCE_EXHAUSTED"},
		{status: http.StatusInternalServerError, wantStatus: "INTERNAL"},
		{status: http.StatusBadGateway, wantStatus: "UNAVAILABLE"},
		{status: http.StatusServiceUnavailable, wantStatus: "UNAVAILABLE"},
		{status: http.StatusGatewayTimeout, wantStatus: "DEADLINE_EXCEEDED"},
	}

	for _, tt := range tests {
		result := transformer.TransformError(context.Background(), &llm.ResponseError{
			StatusCode: tt.status,
			Detail:     llm.ErrorDetail{Message: "boom", Type: "upstream_error"},
		})

		require.Equal(t, tt.status, result.StatusCode)
		require.Equal(t, gjson.Number, gjson.GetBytes(result.Body, "error.code").Type)
		require.EqualValues(t, tt.status, gjson.GetBytes(result.Body, "error.code").Int())
		require.Equal(t, tt.wantStatus, gjson.GetBytes(result.Body, "error.status").String())

		var body struct {
			Error struct {
				Details []json.RawMessage `json:"details"`
			} `json:"error"`
		}
		require.NoError(t, json.Unmarshal(result.Body, &body))
		require.NotNil(t, body.Error.Details)
	}
}

func TestInboundTransformer_TransformErrorInvalidStatus(t *testing.T) {
	result := NewInboundTransformer().TransformError(context.Background(), &llm.ResponseError{
		StatusCode: 0,
		Detail:     llm.ErrorDetail{Message: "boom", Type: "upstream_error"},
	})

	require.Equal(t, http.StatusInternalServerError, result.StatusCode)
	require.EqualValues(t, http.StatusInternalServerError, gjson.GetBytes(result.Body, "error.code").Int())
	require.Equal(t, "INTERNAL", gjson.GetBytes(result.Body, "error.status").String())
}
