package openai

import (
	"context"
	"net/http"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func TransformOpenAIError(ctx context.Context, rawErr *httpclient.Error) *llm.ResponseError {
	_ = ctx

	if rawErr == nil {
		return &llm.ResponseError{
			StatusCode: http.StatusInternalServerError,
			Detail: llm.ErrorDetail{
				Message: http.StatusText(http.StatusInternalServerError),
				Type:    "api_error",
			},
		}
	}

	if detail, ok := shared.ParseOpenAIErrorDetail(rawErr.Body); ok {
		return &llm.ResponseError{
			StatusCode: rawErr.StatusCode,
			Detail:     detail,
		}
	}

	return &llm.ResponseError{
		StatusCode: rawErr.StatusCode,
		Detail: llm.ErrorDetail{
			Message: http.StatusText(rawErr.StatusCode),
			Type:    "api_error",
		},
	}
}
