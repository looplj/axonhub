// 职责: 验证 Jina rerank 和 embedding 入站错误返回正确的状态码。
// 关联文件:
//   llm/transformer/jina/rerank_inbound.go
//   llm/transformer/jina/embedding_inbound.go

package jina

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

func TestInboundTransformers_TransformError_Status(t *testing.T) {
	ctx := context.Background()

	inbounds := map[string]transformer.Inbound{
		"rerank":    NewRerankInboundTransformer(),
		"embedding": NewEmbeddingInboundTransformer(),
	}

	for name, inbound := range inbounds {
		t.Run(name, func(t *testing.T) {
			_, reqErr := inbound.TransformRequest(ctx, &httpclient.Request{
				Headers: http.Header{"Content-Type": []string{"application/json"}},
				Body:    []byte(`{}`),
			})
			require.Error(t, reqErr)

			got := inbound.TransformError(ctx, reqErr)
			require.Equal(t, http.StatusBadRequest, got.StatusCode)
			require.Contains(t, string(got.Body), "model is required")

			got = inbound.TransformError(ctx, fmt.Errorf("%w: missing-model", transformer.ErrInvalidModel))
			require.Equal(t, http.StatusUnprocessableEntity, got.StatusCode)
			require.Contains(t, string(got.Body), "missing-model")

			got = inbound.TransformError(ctx, &llm.ResponseError{
				StatusCode: http.StatusTooManyRequests,
				Detail:     llm.ErrorDetail{Message: "slow down", Type: "rate_limit_error"},
			})
			require.Equal(t, http.StatusTooManyRequests, got.StatusCode)
			require.Contains(t, string(got.Body), "slow down")
		})
	}
}
