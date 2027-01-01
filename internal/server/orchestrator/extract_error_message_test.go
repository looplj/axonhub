// 职责: 验证 ExtractErrorMessage 解析顶层 message / detail 错误并在非结构化响应时回退到 HTTP 状态摘要。
// 关联文件:
//   internal/server/orchestrator/request_execution.go
//   llm/transformer/mistral/error.go
//   llm/httpclient/errors.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   现有 error.message / errors.0.message / errors.message 查找顺序不能被顶层 message 抢先。
//   未命中任何结构化错误字段时必须回退到 httpErr.Error()，不能把整段 HTML/未知响应体写入执行记录。

package orchestrator

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm/httpclient"
)

func TestExtractErrorMessage_HTTPClientBody(t *testing.T) {
	newHTTPErr := func(body string) *httpclient.Error {
		return &httpclient.Error{
			Method:     "POST",
			URL:        "https://example.com/v1/chat/completions",
			StatusCode: 422,
			Status:     "422 Unprocessable Entity",
			Body:       []byte(body),
		}
	}

	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "prefers error.message over top-level message",
			body: `{"error":{"message":"nested error message"},"message":"top level"}`,
			want: "nested error message",
		},
		{
			name: "top-level string message",
			body: `{"message":"top level"}`,
			want: "top level",
		},
		{
			name: "nested message.detail.0.msg",
			body: `{"message":{"detail":[{"msg":"Extra inputs are not permitted"}]}}`,
			want: "Extra inputs are not permitted",
		},
		{
			name: "top-level detail string",
			body: `{"detail":"Invalid API Key"}`,
			want: "Invalid API Key",
		},
		{
			name: "top-level detail.0.msg",
			body: `{"detail":[{"msg":"bad role"}]}`,
			want: "bad role",
		},
		{
			name: "unknown json body falls back to httpErr.Error",
			body: `{"unexpected":true}`,
			want: "POST - https://example.com/v1/chat/completions with status 422 Unprocessable Entity",
		},
		{
			name: "gateway html body falls back to httpErr.Error",
			body: `<!DOCTYPE html><html><body>502 Bad Gateway</body></html>`,
			want: "POST - https://example.com/v1/chat/completions with status 422 Unprocessable Entity",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, ExtractErrorMessage(newHTTPErr(tt.body)))
		})
	}
}
