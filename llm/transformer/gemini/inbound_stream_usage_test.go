// 职责: 验证 Gemini 流式响应在最后一个块保留 usageMetadata，且三个必需计数为零时仍输出。
// 关联文件:
//
//	llm/transformer/gemini/inbound_stream.go
//	llm/transformer/gemini/model.go
//	llm/transformer/gemini/inbound_stream_test.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package gemini

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

func TestInboundTransformer_TransformStream_EmitsFinalUsageChunk(t *testing.T) {
	transformer := NewInboundTransformer()

	responses := []*llm.Response{
		{
			ID:     "chatcmpl-usage-partial",
			Model:  "gemini-2.5-pro",
			Object: "chat.completion.chunk",
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{Role: "assistant"},
			}},
			Usage:         &llm.Usage{PromptTokens: 12, CompletionTokens: 1, TotalTokens: 13},
			UsageEvidence: llm.AccountingEvidenceUnavailable,
		},
		{
			ID:     "chatcmpl-usage-1",
			Model:  "gemini-2.5-pro",
			Object: "chat.completion.chunk",
			Choices: []llm.Choice{{
				Index:        0,
				Delta:        &llm.Message{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
				FinishReason: lo.ToPtr("stop"),
			}},
		},
		{
			ID:     "chatcmpl-usage-2",
			Model:  "gemini-2.5-pro",
			Object: "chat.completion.chunk",
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{Role: "assistant"},
			}},
			Usage:         &llm.Usage{PromptTokens: 12, CompletionTokens: 0, TotalTokens: 12},
			UsageEvidence: llm.AccountingEvidenceExplicitFinal,
		},
	}

	outputStream, err := transformer.TransformStream(context.Background(), streams.SliceStream(responses))
	require.NoError(t, err)

	var results []*httpclient.StreamEvent
	for outputStream.Next() {
		results = append(results, outputStream.Current())
	}
	require.NoError(t, outputStream.Err())
	require.Len(t, results, 2, "partial usage must be dropped and the final usage chunk emitted")

	var usageChunk map[string]any
	require.NoError(t, json.Unmarshal(results[1].Data, &usageChunk))
	usage, ok := usageChunk["usageMetadata"].(map[string]any)
	require.True(t, ok, "final chunk must carry usageMetadata: %s", results[1].Data)
	require.Equal(t, float64(12), usage["promptTokenCount"])
	require.Equal(t, float64(0), usage["candidatesTokenCount"])
	require.Equal(t, float64(12), usage["totalTokenCount"])
	require.Empty(t, usageChunk["candidates"], "a usage-only chunk must not invent an empty candidate")
}
