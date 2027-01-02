// 职责: 把任意状态码映射为 Anthropic 官方错误类型，并生成合规的 Anthropic 错误体。
// 关联文件:
//
//	llm/transformer/anthropic/inbound.go
//	llm/transformer/anthropic/model.go
//	llm/httpclient/request_id.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//
// 注意事项:
//
//	error.type 只能取 Anthropic SDK 判别联合里的官方值；客户端可见的
//	request_id 必须与 Ah-Request-Id 一致，因此优先取 llm 上下文，其次取错误详情。
package anthropic

import (
	"context"
	"net/http"

	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/internal/pkg/xjson"
)

// anthropicOfficialErrorTypes are the values Anthropic's SDK accepts for
// error.type. "request_too_large" is the 413 variant.
var anthropicOfficialErrorTypes = map[string]bool{
	"invalid_request_error": true,
	"authentication_error":  true,
	"billing_error":         true,
	"permission_error":      true,
	"not_found_error":       true,
	"request_too_large":     true,
	"rate_limit_error":      true,
	"timeout_error":         true,
	"api_error":             true,
	"overloaded_error":      true,
}

// canonicalAnthropicErrorType maps an HTTP status to the official error.type.
// current is preserved only when the status carries no stronger meaning and the
// value is already official; vendor-specific values such as upstream_error are
// replaced.
func canonicalAnthropicErrorType(status int, current string) string {
	switch status {
	case http.StatusBadRequest:
		if current == "request_too_large" {
			return current
		}

		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusPaymentRequired:
		return "billing_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound, http.StatusGone:
		return "not_found_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "timeout_error"
	case http.StatusServiceUnavailable, 529:
		return "overloaded_error"
	case http.StatusNotImplemented:
		return "api_error"
	}

	if status >= http.StatusInternalServerError && status <= 599 {
		return "api_error"
	}

	if anthropicOfficialErrorTypes[current] {
		return current
	}

	return "invalid_request_error"
}

// anthropicErrorRequestID returns the client-facing request ID: the gateway ID
// from the request context wins so it always matches Ah-Request-Id.
func anthropicErrorRequestID(ctx context.Context, detailRequestID string) string {
	if requestID := httpclient.RequestIDFromContext(ctx); requestID != "" {
		return requestID
	}

	return detailRequestID
}

// anthropicHTTPError renders one Anthropic error envelope as an HTTP error.
func anthropicHTTPError(ctx context.Context, status int, message, detailType, detailRequestID string) *httpclient.Error {
	if message == "" {
		message = http.StatusText(status)
	}

	return &httpclient.Error{
		StatusCode: status,
		Status:     http.StatusText(status),
		Body: xjson.MustMarshal(&AnthropicError{
			Type:       "error",
			StatusCode: status,
			RequestID:  anthropicErrorRequestID(ctx, detailRequestID),
			Error: ErrorDetail{
				Type:    canonicalAnthropicErrorType(status, detailType),
				Message: message,
			},
		}),
	}
}
