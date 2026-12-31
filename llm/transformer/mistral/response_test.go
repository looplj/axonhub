// 职责: 验证 Mistral 响应拆思考块、删除 p、保留流式用量尾包，以及非流式响应在返回客户端时省略工具调用 index。
// 关联文件:
//   llm/transformer/mistral/response.go
//   llm/transformer/mistral/outbound.go
//   llm/transformer/openai/inbound.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package mistral

import (
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

func TestTransformResponse_SplitsThinkingAndOmitsClientToolIndex(t *testing.T) {
	out := testOutbound(t)
	resp, err := out.TransformResponse(t.Context(), &httpclient.Response{
		StatusCode: 200,
		Body: []byte(`{
			"id":"chatcmpl_1","object":"chat.completion","created":1,"model":"magistral-small-latest",
			"service_tier":"auto",
			"choices":[{"index":0,"finish_reason":"stop","message":{
				"role":"assistant",
				"content":[
					{"type":"thinking","thinking":[{"type":"text","text":"trace"}],"closed":true},
					{"type":"text","text":"visible"}
				],
				"tool_calls":[{"id":"call_1","type":"function","index":3,"function":{"name":"lookup","arguments":"{}"}}]
			}}],
			"usage":{"prompt_tokens":3,"completion_tokens":5,"total_tokens":8,
				"prompt_tokens_details":{"cached_tokens":2},
				"completion_tokens_details":{"reasoning_tokens":4}}
		}`),
	})
	require.NoError(t, err)
	msg := resp.Choices[0].Message
	require.Equal(t, "visible", lo.FromPtr(msg.Content.Content))
	require.Equal(t, "trace", lo.FromPtr(msg.ReasoningContent))
	require.Equal(t, int64(4), resp.Usage.CompletionTokensDetails.ReasoningTokens)
	require.Equal(t, int64(2), resp.Usage.PromptTokensDetails.CachedTokens)
	require.Equal(t, "auto", resp.ServiceTier)

	clientResp, err := openai.NewInboundTransformer().TransformResponse(t.Context(), resp)
	require.NoError(t, err)
	require.Equal(t, "visible", gjson.GetBytes(clientResp.Body, "choices.0.message.content").String())
	require.Equal(t, "trace", gjson.GetBytes(clientResp.Body, "choices.0.message.reasoning_content").String())
	require.Equal(t, "call_1", gjson.GetBytes(clientResp.Body, "choices.0.message.tool_calls.0.id").String())
	require.False(t, gjson.GetBytes(clientResp.Body, "choices.0.message.tool_calls.0.index").Exists())
}

func TestTransformStream_DropsPAndPreservesUsageChunk(t *testing.T) {
	out := testOutbound(t)
	stream, err := out.TransformStream(t.Context(), &httpclient.Request{APIFormat: llm.APIFormatOpenAIChatCompletion.String()}, streams.SliceStream([]*httpclient.StreamEvent{
		{Data: []byte(`{"id":"1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"think"}]}]}}],"p":"drop-me"}`)},
		{Data: []byte(`{"id":"1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":""}],"closed":true},{"type":"text","text":"Hi"}]}}]}`)},
		{Data: []byte(`{"id":"1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]}}]}`)},
		{Data: []byte(`{"id":"1","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":5,"total_tokens":8}}`)},
		{Data: []byte(`[DONE]`)},
	}))
	require.NoError(t, err)
	var (
		contents     []string
		sawToolIndex bool
		finalUsage   *llm.Usage
	)
	for stream.Next() {
		chunk := stream.Current()
		if chunk == nil || chunk == llm.DoneResponse {
			continue
		}
		if chunk.Usage != nil {
			finalUsage = chunk.Usage
		}
		if len(chunk.Choices) == 0 || chunk.Choices[0].Delta == nil {
			continue
		}
		if chunk.Choices[0].Delta.Content.Content != nil {
			contents = append(contents, *chunk.Choices[0].Delta.Content.Content)
		}
		if chunk.Choices[0].Delta.ReasoningContent != nil {
			contents = append(contents, "think:"+*chunk.Choices[0].Delta.ReasoningContent)
		}
		if len(chunk.Choices[0].Delta.ToolCalls) > 0 {
			sawToolIndex = chunk.Choices[0].Delta.ToolCalls[0].Index == 1
		}
	}
	require.NoError(t, stream.Err())
	require.Equal(t, []string{"think:think", "Hi"}, contents)
	require.True(t, sawToolIndex)
	require.NotNil(t, finalUsage)
	require.Equal(t, int64(3), finalUsage.PromptTokens)
	require.Equal(t, int64(5), finalUsage.CompletionTokens)
	require.Equal(t, int64(8), finalUsage.TotalTokens)
}

func TestRewriteResponseBody_DropsP(t *testing.T) {
	body, err := rewriteResponseBody([]byte(`{"choices":[{"delta":{"content":"Hi"},"p":"drop-me"}],"p":"drop-me"}`))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(body, "p").Exists())
	require.False(t, gjson.GetBytes(body, "choices.0.p").Exists())
	require.False(t, gjson.GetBytes(body, "choices.0.delta.p").Exists())
}

func TestAggregateStreamChunks_PreservesThinkingTextAndUsage(t *testing.T) {
	out := testOutbound(t)
	aggregated, meta, err := out.AggregateStreamChunks(
		t.Context(),
		&httpclient.Request{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
		[]*httpclient.StreamEvent{
			{Data: []byte(`{"id":"cmpl_1","object":"chat.completion.chunk","created":10,"model":"magistral-small-latest","choices":[{"index":0,"delta":{"role":"assistant","content":[{"type":"thinking","thinking":[{"type":"text","text":"step 1"}]}]}}],"p":"pad"}`)},
			{Data: []byte(`{"id":"cmpl_1","object":"chat.completion.chunk","created":10,"model":"magistral-small-latest","choices":[{"index":0,"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":" + 2"}],"closed":true},{"type":"text","text":"done"}]},"finish_reason":"stop"}]}`)},
			{Data: []byte(`{"id":"cmpl_1","object":"chat.completion.chunk","created":10,"model":"magistral-small-latest","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":6,"total_tokens":10}}`)},
			{Data: []byte(`[DONE]`)},
		},
	)
	require.NoError(t, err)
	require.Equal(t, "cmpl_1", meta.ID)
	require.Equal(t, "done", gjson.GetBytes(aggregated, "choices.0.message.content").String())
	require.Equal(t, "step 1 + 2", gjson.GetBytes(aggregated, "choices.0.message.reasoning_content").String())
	require.Equal(t, int64(4), gjson.GetBytes(aggregated, "usage.prompt_tokens").Int())
	require.Equal(t, int64(6), gjson.GetBytes(aggregated, "usage.completion_tokens").Int())
}

func TestOutboundTransformer_PassThroughPolicyByFormat(t *testing.T) {
	out := testOutbound(t).(*OutboundTransformer)
	for _, rewrittenFormat := range []llm.APIFormat{
		llm.APIFormatOpenAIChatCompletion,
		llm.APIFormatOpenAIEmbedding,
		llm.APIFormatOpenAIModeration,
		llm.APIFormatOpenAISpeech,
	} {
		req := &httpclient.Request{APIFormat: rewrittenFormat.String()}
		require.Falsef(t, out.AllowPassThroughBody(t.Context(), nil, req), "expected AllowPassThroughBody=false for %s", rewrittenFormat)
		require.Falsef(t, out.AllowPassThroughResponse(t.Context(), nil, req), "expected AllowPassThroughResponse=false for %s", rewrittenFormat)
	}

	transcribeReq := &httpclient.Request{APIFormat: llm.APIFormatOpenAITranscription.String()}
	require.True(t, out.AllowPassThroughBody(t.Context(), nil, transcribeReq))
	require.True(t, out.AllowPassThroughResponse(t.Context(), nil, transcribeReq))
}

func TestTransformResponse_PassesThroughNonChatBinaryPayload(t *testing.T) {
	out := testOutbound(t)
	audioBytes := []byte{0x49, 0x44, 0x33, 0x03, 0x00, 0x00, 0x00, 0x00}
	resp, err := out.TransformResponse(t.Context(), &httpclient.Response{
		StatusCode: 200,
		Request:    &httpclient.Request{APIFormat: llm.APIFormatOpenAISpeech.String()},
		Body:       audioBytes,
	})
	require.NoError(t, err)
	require.NotNil(t, resp.Speech)
	require.Equal(t, audioBytes, resp.Speech.Audio)
}

func TestTransformResponse_NormalizesModelLengthObjectToolArgsAndFlexibleThinking(t *testing.T) {
	out := testOutbound(t)
	resp, err := out.TransformResponse(t.Context(), &httpclient.Response{
		StatusCode: 200,
		Body: []byte(`{
			"id":"cmpl_norm",
			"object":"chat.completion",
			"created":10,
			"model":"mistral-large-4",
			"choices":[{
				"index":0,
				"message":{
					"role":"assistant",
					"content":[
						{"type":"thinking","thinking":["raw step ",{"text":"typeless step "},{"type":"text","text":"typed step"}]},
						{"type":"text","text":"partial"}
					],
					"tool_calls":[{
						"id":"call_obj",
						"type":"function",
						"index":0,
						"function":{"name":"lookup","arguments":{"city": "Paris", "unit": "c"}}
					}]
				},
				"finish_reason":"model_length"
			}]
		}`),
	})
	require.NoError(t, err)
	require.Len(t, resp.Choices, 1)
	require.NotNil(t, resp.Choices[0].FinishReason)
	require.Equal(t, "length", *resp.Choices[0].FinishReason)
	require.NotNil(t, resp.Choices[0].Message.ReasoningContent)
	require.Equal(t, "raw step typeless step typed step", *resp.Choices[0].Message.ReasoningContent)
	require.Equal(t, "partial", *resp.Choices[0].Message.Content.Content)
	require.Len(t, resp.Choices[0].Message.ToolCalls, 1)
	require.Equal(t, `{"city":"Paris","unit":"c"}`, resp.Choices[0].Message.ToolCalls[0].Function.Arguments)
}

func TestAggregateStreamChunks_DropsLiteralNullToolCallIDAndNormalizesModelLength(t *testing.T) {
	out := testOutbound(t)
	aggregated, _, err := out.AggregateStreamChunks(
		t.Context(),
		&httpclient.Request{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
		[]*httpclient.StreamEvent{
			{Data: []byte(`{"id":"cmpl_s","object":"chat.completion.chunk","created":10,"model":"mistral-large-4","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_real","type":"function","function":{"name":"lookup","arguments":"{\"city\":"}}]},"finish_reason":null}]}`)},
			{Data: []byte(`{"id":"cmpl_s","object":"chat.completion.chunk","created":10,"model":"mistral-large-4","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"null","function":{"arguments":"\"Paris\"}"}}]},"finish_reason":"model_length"}]}`)},
			{Data: []byte(`[DONE]`)},
		},
	)
	require.NoError(t, err)
	require.Equal(t, "call_real", gjson.GetBytes(aggregated, "choices.0.message.tool_calls.0.id").String())
	require.Equal(t, `{"city":"Paris"}`, gjson.GetBytes(aggregated, "choices.0.message.tool_calls.0.function.arguments").String())
	require.Equal(t, "length", gjson.GetBytes(aggregated, "choices.0.finish_reason").String())
}

func TestTransformStream_SurfacesMistralAndFastAPIStreamErrors(t *testing.T) {
	out := testOutbound(t)
	req := &httpclient.Request{APIFormat: llm.APIFormatOpenAIChatCompletion.String()}

	for _, tc := range []struct {
		name        string
		event       *httpclient.StreamEvent
		expectedMsg string
		expectedCod string
	}{
		{
			name: "mistral top-level error object",
			event: &httpclient.StreamEvent{
				Data: []byte(`{"object":"error","message":"Vibe budget exhausted.","type":"billing_vibe_budget_exhausted","code":"2304"}`),
			},
			expectedMsg: "Vibe budget exhausted.",
			expectedCod: "2304",
		},
		{
			name: "fastapi detail array error",
			event: &httpclient.StreamEvent{
				Data: []byte(`{"detail":[{"type":"value_error","loc":["body","model"],"msg":"unknown model"}]}`),
			},
			expectedMsg: "unknown model",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream, err := out.TransformStream(t.Context(), req, streams.SliceStream([]*httpclient.StreamEvent{tc.event}))
			require.NoError(t, err)
			for stream.Next() {
			}
			var respErr *llm.ResponseError
			require.ErrorAs(t, stream.Err(), &respErr)
			require.Equal(t, tc.expectedMsg, respErr.Detail.Message)
			if tc.expectedCod != "" {
				require.Equal(t, tc.expectedCod, respErr.Detail.Code)
			}
		})
	}
}
