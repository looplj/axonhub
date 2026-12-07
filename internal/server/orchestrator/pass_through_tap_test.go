// 职责: 验证 tap 提取只读取透传所需的元数据，且直接流按录制顺序输出原始事件。
// 关联文件:
//   internal/server/orchestrator/pass_through_tap.go
//   internal/server/orchestrator/pass_through.go
//   internal/server/orchestrator/outbound.go
//   internal/server/orchestrator/inbound.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   tap 的输出是近似值，测试只断言它提取到的字段，不假设它能重建完整响应。

package orchestrator

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

func tapEvent(eventType, data string) *httpclient.StreamEvent {
	return &httpclient.StreamEvent{Type: eventType, Data: []byte(data)}
}

func TestExtractTapResponse(t *testing.T) {
	t.Run("done marker", func(t *testing.T) {
		resp, err := extractTapResponse(llm.APIFormatOpenAIChatCompletion, tapEvent("", "[DONE]"))
		require.NoError(t, err)
		require.Equal(t, llm.DoneResponse, resp)
	})

	t.Run("error event", func(t *testing.T) {
		resp, err := extractTapResponse(llm.APIFormatOpenAIChatCompletion, tapEvent("error", `{"error":{"message":"boom","type":"overloaded_error","code":"x"}}`))
		require.Nil(t, resp)

		var respErr *llm.ResponseError
		require.ErrorAs(t, err, &respErr)
		require.Equal(t, "boom", respErr.Detail.Message)
		require.Equal(t, "overloaded_error", respErr.Detail.Type)
	})

	t.Run("error payload without event type", func(t *testing.T) {
		_, err := extractTapResponse(llm.APIFormatAnthropicMessage, tapEvent("", `{"type":"error","error":{"message":"bad"}}`))
		require.Error(t, err)
	})

	t.Run("empty and non-object payloads stay inert", func(t *testing.T) {
		resp, err := extractTapResponse(llm.APIFormatOpenAIChatCompletion, tapEvent("", ""))
		require.NoError(t, err)
		require.Equal(t, &llm.Response{}, resp)

		resp, err = extractTapResponse(llm.APIFormatOpenAIChatCompletion, tapEvent("", "not json"))
		require.NoError(t, err)
		require.Equal(t, &llm.Response{}, resp)
	})

	t.Run("openai chat", func(t *testing.T) {
		resp, err := extractTapResponse(llm.APIFormatOpenAIChatCompletion, tapEvent("", `{"id":"chat-1","model":"gpt-5",`+
			`"usage":{"prompt_tokens":3,"completion_tokens":5,"total_tokens":8},`+
			`"choices":[{"index":0,"delta":{"content":"hi","reasoning_content":"think","tool_calls":[{"id":"call-1"}]},"finish_reason":"stop"}]}`))
		require.NoError(t, err)
		require.Equal(t, "chat-1", resp.ID)
		require.Equal(t, "gpt-5", resp.Model)
		require.Equal(t, int64(8), resp.Usage.TotalTokens)
		require.Len(t, resp.Choices, 1)
		require.Equal(t, "hi", *resp.Choices[0].Delta.Content.Content)
		require.Equal(t, "think", *resp.Choices[0].Delta.ReasoningContent)
		require.Len(t, resp.Choices[0].Delta.ToolCalls, 1)
		require.Equal(t, "stop", *resp.Choices[0].FinishReason)
	})

	t.Run("anthropic", func(t *testing.T) {
		start, err := extractTapResponse(llm.APIFormatAnthropicMessage, tapEvent("message_start",
			`{"message":{"id":"msg-1","model":"claude","usage":{"input_tokens":10,"output_tokens":0}}}`))
		require.NoError(t, err)
		require.Equal(t, "msg-1", start.ID)
		require.Equal(t, int64(10), start.Usage.PromptTokens)

		delta, err := extractTapResponse(llm.APIFormatAnthropicMessage, tapEvent("content_block_delta",
			`{"delta":{"type":"thinking_delta","thinking":"hmm"}}`))
		require.NoError(t, err)
		require.Equal(t, "hmm", *delta.Choices[0].Delta.ReasoningContent)

		toolDelta, err := extractTapResponse(llm.APIFormatAnthropicMessage, tapEvent("content_block_delta",
			`{"delta":{"type":"input_json_delta","partial_json":"{\"a\":1}"}}`))
		require.NoError(t, err)
		require.Equal(t, `{"a":1}`, toolDelta.Choices[0].Delta.ToolCalls[0].Function.Arguments)

		stop, err := extractTapResponse(llm.APIFormatAnthropicMessage, tapEvent("message_delta",
			`{"delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":10,"output_tokens":4}}`))
		require.NoError(t, err)
		require.Equal(t, "end_turn", *stop.Choices[0].FinishReason)
		require.Equal(t, int64(4), stop.Usage.CompletionTokens)

		done, err := extractTapResponse(llm.APIFormatAnthropicMessage, tapEvent("message_stop", `{}`))
		require.NoError(t, err)
		require.Equal(t, llm.DoneResponse, done)
	})

	t.Run("responses", func(t *testing.T) {
		completed, err := extractTapResponse(llm.APIFormatOpenAIResponse, tapEvent("response.completed",
			`{"response":{"id":"resp-1","model":"gpt-5","usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`))
		require.NoError(t, err)
		require.Equal(t, "resp-1", completed.ID)
		require.Equal(t, "stop", *completed.Choices[0].FinishReason)

		reasoning, err := extractTapResponse(llm.APIFormatOpenAIResponse, tapEvent("response.reasoning_summary_text.delta",
			`{"delta":"thinking"}`))
		require.NoError(t, err)
		require.Equal(t, "thinking", *reasoning.Choices[0].Delta.ReasoningContent)

		text, err := extractTapResponse(llm.APIFormatOpenAIResponse, tapEvent("response.output_text.delta", `{"delta":"hello"}`))
		require.NoError(t, err)
		require.Equal(t, "hello", *text.Choices[0].Delta.Content.Content)
	})

	t.Run("gemini", func(t *testing.T) {
		resp, err := extractTapResponse(llm.APIFormatGeminiContents, tapEvent("", `{"responseId":"resp-2","modelVersion":"gemini",`+
			`"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3},`+
			`"candidates":[{"index":0,"finishReason":"STOP","content":{"parts":[{"text":"hi"},{"text":"think","thought":true}]}}]}`))
		require.NoError(t, err)
		require.Equal(t, "resp-2", resp.ID)
		require.Equal(t, int64(3), resp.Usage.TotalTokens)
		require.Equal(t, "STOP", *resp.Choices[0].FinishReason)
		require.Equal(t, "think", *resp.Choices[0].Delta.ReasoningContent)
	})
}

func TestDirectRawPassThroughStreamReplaysRecordedEvents(t *testing.T) {
	rawEvents := []*httpclient.StreamEvent{
		tapEvent("message_start", `{"message":{"id":"msg-1","model":"claude"}}`),
		tapEvent("ping", `{}`),
		tapEvent("content_block_delta", `{"delta":{"type":"text_delta","text":"hi"}}`),
		tapEvent("message_stop", `{}`),
	}

	recorder := &rawEventRecorder{source: streams.SliceStream(rawEvents)}
	stream := newDirectRawPassThroughStream(newPassThroughTapStream(recorder, llm.APIFormatAnthropicMessage), recorder)

	var replayed []*httpclient.StreamEvent
	for stream.Next() {
		replayed = append(replayed, stream.Current())
	}

	require.NoError(t, stream.Err())
	require.NoError(t, stream.Close())
	require.Equal(t, rawEvents, replayed)
}

func TestDirectPassThroughStreamEnabled(t *testing.T) {
	t.Setenv("AXONHUB_DIRECT_PASS_THROUGH_STREAM_ENABLED", "")
	require.False(t, directPassThroughStreamEnabled())

	t.Setenv("AXONHUB_DIRECT_PASS_THROUGH_STREAM_ENABLED", "true")
	require.True(t, directPassThroughStreamEnabled())

	t.Setenv("AXONHUB_DIRECT_PASS_THROUGH_STREAM_ENABLED", "TRUE")
	require.True(t, directPassThroughStreamEnabled())

	t.Setenv("AXONHUB_DIRECT_PASS_THROUGH_STREAM_ENABLED", "1")
	require.False(t, directPassThroughStreamEnabled())
}
