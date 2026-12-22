// 职责: 验证 Responses 错误体始终包含 message/type/param/code。
// 关联文件:
//
//	llm/transformer/openai/responses/inbound.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package responses

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
)

func TestInboundTransformer_TransformErrorKeepsResponsesFields(t *testing.T) {
	result := NewInboundTransformer().TransformError(context.Background(), &llm.ResponseError{
		StatusCode: http.StatusBadRequest,
		Detail:     llm.ErrorDetail{Message: "bad input", Type: "invalid_request_error"},
	})

	require.Equal(t, http.StatusBadRequest, result.StatusCode)
	require.Equal(t, "bad input", gjson.GetBytes(result.Body, "error.message").String())
	require.Equal(t, "invalid_request_error", gjson.GetBytes(result.Body, "error.type").String())
	require.True(t, gjson.GetBytes(result.Body, "error.param").Exists(), "param must be present on the wire")
	require.True(t, gjson.GetBytes(result.Body, "error.code").Exists(), "code must be present on the wire")
}
