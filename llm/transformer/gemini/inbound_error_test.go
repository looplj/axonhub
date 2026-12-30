package gemini

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestInboundTransformer_TransformError_RequestBodyTooLarge(t *testing.T) {
	tr := NewInboundTransformer()

	res := tr.TransformError(context.Background(), &llm.ResponseError{
		StatusCode: http.StatusRequestEntityTooLarge,
		Cause:      httpclient.ErrRequestBodyTooLarge,
		Detail: llm.ErrorDetail{
			Message: "failed to read request body: request body too large (limit: 64 MiB)",
			Type:    "request_too_large",
			Code:    "request_too_large",
		},
	})

	require.NotNil(t, res)
	require.Equal(t, http.StatusRequestEntityTooLarge, res.StatusCode)
	require.JSONEq(t, `{"error":{"code":413,"message":"failed to read request body: request body too large (limit: 64 MiB)","status":"INVALID_ARGUMENT"}}`, string(res.Body))
}
