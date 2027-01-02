// 职责: 在 llm 模块的上下文里传递网关请求 ID，供错误与流式编码使用。
// 关联文件:
//
//	llm/httpclient/utils.go
//	llm/transformer/anthropic/inbound.go
//	internal/server/middleware/logging.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//
// 注意事项:
//
//	llm 是独立模块，不能引用 internal/contexts；网关在请求入口把同一个 ID
//	同时写入两处上下文，响应头与错误体因此保持一致。
package httpclient

import "context"

type requestIDContextKey struct{}

// WithRequestID stores the gateway request ID for downstream error envelopes.
func WithRequestID(ctx context.Context, requestID string) context.Context {
	if requestID == "" {
		return ctx
	}

	return context.WithValue(ctx, requestIDContextKey{}, requestID)
}

// RequestIDFromContext returns the gateway request ID stored by the entry layer.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}

	requestID, _ := ctx.Value(requestIDContextKey{}).(string)

	return requestID
}
