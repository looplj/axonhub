// 职责: 验证 OpenAI 文本补全流按 choice index 聚合。
// 关联文件:
//   llm/transformer/openai/completion_aggregator.go
//   llm/transformer/openai/completion_inbound.go

package openai

import (
	"encoding/json"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestCompletionInboundAggregateStreamChoices(t *testing.T) {
	transformer := NewCompletionInboundTransformer()

	t.Run("interleaved choices", func(t *testing.T) {
		body, meta, err := transformer.AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Data: []byte(`{"id":"cmpl-1","model":"model","created":10,"choices":[{"index":1,"text":"go"},{"index":0,"text":"hel"}]}`)},
			{Data: []byte(`{"choices":[{"index":0,"text":"lo","finish_reason":"stop"}]}`)},
			{Data: []byte(`{"choices":[{"index":1,"text":"odbye","finish_reason":"length"}]}`)},
			{Data: []byte(`{"choices":[],"usage":{"prompt_tokens":2,"completion_tokens":4,"total_tokens":6}}`)},
			{Data: []byte(`[DONE]`)},
		})
		require.NoError(t, err)
		require.True(t, meta.Completed)
		require.Equal(t, "cmpl-1", meta.ID)
		require.NotNil(t, meta.Usage)
		require.EqualValues(t, 6, meta.Usage.TotalTokens)

		var response llm.Response
		require.NoError(t, json.Unmarshal(body, &response))
		require.NotNil(t, response.Completion)
		require.Equal(t, []llm.CompletionChoice{
			{Index: 0, Text: "hello", FinishReason: lo.ToPtr("stop")},
			{Index: 1, Text: "goodbye", FinishReason: lo.ToPtr("length")},
		}, response.Completion.Choices)
	})

	t.Run("single choice", func(t *testing.T) {
		body, meta, err := transformer.AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Data: []byte(`{"choices":[{"index":0,"text":"hel"}]}`)},
			{Data: []byte(`{"choices":[{"index":0,"text":"lo","finish_reason":"stop"}]}`)},
			{Data: []byte(`[DONE]`)},
		})
		require.NoError(t, err)
		require.True(t, meta.Completed)

		var response llm.Response
		require.NoError(t, json.Unmarshal(body, &response))
		require.NotNil(t, response.Completion)
		require.Equal(t, []llm.CompletionChoice{
			{Index: 0, Text: "hello", FinishReason: lo.ToPtr("stop")},
		}, response.Completion.Choices)
	})

	t.Run("unfinished sparse choice", func(t *testing.T) {
		outbound := &CompletionOutboundTransformer{}
		body, meta, err := outbound.AggregateStreamChunks(t.Context(), nil, []*httpclient.StreamEvent{
			{Data: []byte(`{"choices":[{"index":3,"text":"still generating"}]}`)},
			{Data: []byte(`{"choices":[{"index":0,"text":"finished","finish_reason":"length"}]}`)},
		})
		require.NoError(t, err)
		require.False(t, meta.Completed)

		var response llm.Response
		require.NoError(t, json.Unmarshal(body, &response))
		require.NotNil(t, response.Completion)
		require.Equal(t, []llm.CompletionChoice{
			{Index: 0, Text: "finished", FinishReason: lo.ToPtr("length")},
			{Index: 3, Text: "still generating", FinishReason: lo.ToPtr("stop")},
		}, response.Completion.Choices)
	})

	t.Run("usage only has no choices", func(t *testing.T) {
		body, meta, err := transformer.AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Data: []byte(`{"choices":[],"usage":{"prompt_tokens":2,"completion_tokens":0,"total_tokens":2}}`)},
		})
		require.NoError(t, err)
		require.False(t, meta.Completed)
		require.NotNil(t, meta.Usage)
		require.EqualValues(t, 2, meta.Usage.TotalTokens)

		var response llm.Response
		require.NoError(t, json.Unmarshal(body, &response))
		require.NotNil(t, response.Completion)
		require.Equal(t, []llm.CompletionChoice{}, response.Completion.Choices)
	})
}
