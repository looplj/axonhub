// 职责: 验证 OpenAI Chat 与 Responses 错误体始终包含 message/type/param/code，并覆盖 usage-only Chat 分块。
// 关联文件:
//
//	llm/transformer/openai/inbound.go
//	llm/transformer/openai/model.go
//	llm/transformer/openai/responses/inbound.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
)

func TestInboundTransformer_TransformErrorKeepsOpenAIFields(t *testing.T) {
	result := NewInboundTransformer().TransformError(context.Background(), &llm.ResponseError{
		StatusCode: http.StatusTooManyRequests,
		Detail:     llm.ErrorDetail{Message: "slow down", Type: "rate_limit_error"},
	})

	require.Equal(t, http.StatusTooManyRequests, result.StatusCode)
	require.Equal(t, "slow down", gjson.GetBytes(result.Body, "error.message").String())
	require.Equal(t, "rate_limit_error", gjson.GetBytes(result.Body, "error.type").String())
	require.True(t, gjson.GetBytes(result.Body, "error.param").Exists(), "param must be present on the wire")
	require.True(t, gjson.GetBytes(result.Body, "error.code").Exists(), "code must be present on the wire")
}

func TestInboundTransformer_TransformStreamChunkUsageOnlyChoicesEmpty(t *testing.T) {
	chunk := &llm.Response{
		ID:     "chatcmpl-usage-1",
		Object: "chat.completion.chunk",
		Model:  "gpt-test",
		Choices: []llm.Choice{{
			Index: 0,
			Delta: &llm.Message{},
		}},
		Usage: &llm.Usage{PromptTokens: 12, CompletionTokens: 0, TotalTokens: 12},
	}

	event, err := NewInboundTransformer().TransformStreamChunk(context.Background(), chunk)
	require.NoError(t, err)
	require.NotNil(t, event)

	var body struct {
		Choices []json.RawMessage `json:"choices"`
		Usage   map[string]any    `json:"usage"`
	}
	require.NoError(t, json.Unmarshal(event.Data, &body))
	require.NotNil(t, body.Choices)
	require.Empty(t, body.Choices, "usage-only chunk must have an empty choices array")
	require.NotNil(t, body.Usage)
}
