// 职责: 验证 pipeline 在流式请求降级为非流式上游时的假流转换、各协议 SSE 合成、重试与超时行为。
// 关联文件:
//
//	llm/pipeline/auto_stream.go
//	llm/pipeline/pipeline.go
//	llm/transformer/gemini/inbound_stream.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package pipeline_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

type downgradeOutboundWrapper struct {
	transformer.Outbound
	downgrade func(req *llm.Request) bool
}

func (w *downgradeOutboundWrapper) TransformRequest(ctx context.Context, req *llm.Request) (*httpclient.Request, error) {
	if w.downgrade != nil && w.downgrade(req) {
		req.Stream = lo.ToPtr(false)
		req.StreamOptions = nil
	}
	return w.Outbound.TransformRequest(ctx, req)
}

type funcExecutor struct {
	do       func(ctx context.Context, req *httpclient.Request) (*httpclient.Response, error)
	doStream func(ctx context.Context, req *httpclient.Request) (streams.Stream[*httpclient.StreamEvent], error)
}

func (e *funcExecutor) Do(ctx context.Context, req *httpclient.Request) (*httpclient.Response, error) {
	if e.do == nil {
		return nil, http.ErrNotSupported
	}
	return e.do(ctx, req)
}

func (e *funcExecutor) DoStream(ctx context.Context, req *httpclient.Request) (streams.Stream[*httpclient.StreamEvent], error) {
	if e.doStream == nil {
		return nil, http.ErrNotSupported
	}
	return e.doStream(ctx, req)
}

func collectStreamEvents(t *testing.T, s streams.Stream[*httpclient.StreamEvent]) []*httpclient.StreamEvent {
	t.Helper()
	defer func() { _ = s.Close() }()

	var events []*httpclient.StreamEvent
	for s.Next() {
		events = append(events, s.Current())
	}
	require.NoError(t, s.Err())
	return events
}

func TestPipeline_AutoStreamFromNonStream_GeminiNativeLossless(t *testing.T) {
	geminiOut, err := gemini.NewOutboundTransformer("https://example.com/v1beta", "test-key")
	require.NoError(t, err)

	outbound := &downgradeOutboundWrapper{
		Outbound:  geminiOut,
		downgrade: func(req *llm.Request) bool { return true },
	}

	rawUpstreamJSON := `{
  "candidates": [
    {
      "content": {
        "role": "model",
        "parts": [
          {
            "text": "Hello from non-stream!",
            "thoughtSignature": "SIG_RAW_PRESERVED_123"
          }
        ]
      },
      "finishReason": "STOP"
    }
  ],
  "usageMetadata": {
    "promptTokenCount": 12,
    "candidatesTokenCount": 5,
    "totalTokenCount": 17,
    "thoughtsTokenCount": 3
  },
  "modelVersion": "gemini-4-neon",
  "customProviderField": "must-survive"
}`

	var capturedURL string
	exec := &funcExecutor{
		do: func(_ context.Context, req *httpclient.Request) (*httpclient.Response, error) {
			capturedURL = req.URL
			return &httpclient.Response{
				StatusCode: http.StatusOK,
				Headers:    http.Header{"Content-Type": []string{"application/json"}},
				Body:       []byte(rawUpstreamJSON),
				Request:    req,
			}, nil
		},
	}

	pipe := pipeline.NewFactory(exec).Pipeline(gemini.NewInboundTransformer(), outbound)
	result, err := pipe.Process(t.Context(), &httpclient.Request{
		Path:    "/v1beta/models/gemini-4-neon:streamGenerateContent",
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
	})
	require.NoError(t, err)
	require.True(t, result.Stream)
	require.NotNil(t, result.EventStream)
	require.Equal(t, "https://example.com/v1beta/models/gemini-4-neon:generateContent", capturedURL)

	events := collectStreamEvents(t, result.EventStream)
	require.Len(t, events, 1)
	require.NotContains(t, string(events[0].Data), "\n", "SSE payload must be compact single-line JSON")
	require.Contains(t, string(events[0].Data), `"thoughtSignature":"SIG_RAW_PRESERVED_123"`)
	require.Contains(t, string(events[0].Data), `"customProviderField":"must-survive"`)
	require.Contains(t, string(events[0].Data), `"thoughtsTokenCount":3`)
}

func TestPipeline_AutoStreamFromNonStream_OpenAIChatWithMultiToolCalls(t *testing.T) {
	oaiOut, err := openai.NewOutboundTransformer("https://example.com/v1", "test-key")
	require.NoError(t, err)

	outbound := &downgradeOutboundWrapper{
		Outbound:  oaiOut,
		downgrade: func(req *llm.Request) bool { return true },
	}

	var seenBody map[string]any
	exec := &funcExecutor{
		do: func(_ context.Context, req *httpclient.Request) (*httpclient.Response, error) {
			require.NoError(t, json.Unmarshal(req.Body, &seenBody))
			return &httpclient.Response{
				StatusCode: http.StatusOK,
				Headers:    http.Header{"Content-Type": []string{"application/json"}},
				Body: []byte(`{
					"id": "chatcmpl-1",
					"object": "chat.completion",
					"created": 1700000000,
					"model": "gpt-4o",
					"choices": [{
						"index": 0,
						"message": {
							"role": "assistant",
							"reasoning_content": "thinking...",
							"content": "Calling tools",
							"tool_calls": [
								{"id": "call_1", "type": "function", "function": {"name": "get_weather", "arguments": "{\"city\":\"Tokyo\"}"}},
								{"id": "call_2", "type": "function", "function": {"name": "get_time", "arguments": "{\"tz\":\"JST\"}"}}
							]
						},
						"finish_reason": "tool_calls"
					}],
					"usage": {"prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30}
				}`),
				Request: req,
			}, nil
		},
	}

	pipe := pipeline.NewFactory(exec).Pipeline(openai.NewInboundTransformer(), outbound)
	result, err := pipe.Process(t.Context(), &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(`{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`),
	})
	require.NoError(t, err)
	require.True(t, result.Stream)
	require.Equal(t, false, seenBody["stream"])
	require.Nil(t, seenBody["stream_options"])

	events := collectStreamEvents(t, result.EventStream)
	require.GreaterOrEqual(t, len(events), 5)
	require.Equal(t, "[DONE]", string(events[len(events)-1].Data))

	// Aggregate back through OpenAI inbound aggregator to verify full streaming contract fidelity.
	aggregated, meta, err := openai.NewInboundTransformer().AggregateStreamChunks(t.Context(), events)
	require.NoError(t, err)
	require.Equal(t, "chatcmpl-1", meta.ID)
	require.NotNil(t, meta.Usage)
	require.Equal(t, int64(30), meta.Usage.TotalTokens)

	var resp openai.Response
	require.NoError(t, json.Unmarshal(aggregated, &resp))
	require.Len(t, resp.Choices, 1)
	require.Equal(t, "Calling tools", lo.FromPtr(resp.Choices[0].Message.Content.Content))
	require.Equal(t, "thinking...", lo.FromPtr(resp.Choices[0].Message.ReasoningContent))
	require.Len(t, resp.Choices[0].Message.ToolCalls, 2)
	require.Equal(t, "get_weather", resp.Choices[0].Message.ToolCalls[0].Function.Name)
	require.Equal(t, "get_time", resp.Choices[0].Message.ToolCalls[1].Function.Name)
}

func TestPipeline_AutoStreamFromNonStream_AnthropicAndResponsesInbound(t *testing.T) {
	geminiOut, err := gemini.NewOutboundTransformer("https://example.com/v1beta", "test-key")
	require.NoError(t, err)
	outbound := &downgradeOutboundWrapper{
		Outbound:  geminiOut,
		downgrade: func(req *llm.Request) bool { return true },
	}

	geminiBody := []byte(`{
		"candidates": [{
			"content": {
				"role": "model",
				"parts": [{"text": "Hello cross-protocol!"}]
			},
			"finishReason": "STOP"
		}],
		"usageMetadata": {"promptTokenCount": 5, "candidatesTokenCount": 4, "totalTokenCount": 9},
		"modelVersion": "gemini-4-neon",
		"responseId": "resp_1"
	}`)

	exec := &funcExecutor{
		do: func(_ context.Context, req *httpclient.Request) (*httpclient.Response, error) {
			return &httpclient.Response{
				StatusCode: http.StatusOK,
				Headers:    http.Header{"Content-Type": []string{"application/json"}},
				Body:       geminiBody,
				Request:    req,
			}, nil
		},
	}

	t.Run("anthropic inbound", func(t *testing.T) {
		pipe := pipeline.NewFactory(exec).Pipeline(anthropic.NewInboundTransformer(), outbound)
		result, err := pipe.Process(t.Context(), &httpclient.Request{
			Headers: http.Header{"Content-Type": []string{"application/json"}},
			Body:    []byte(`{"model":"gemini-4-neon","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		})
		require.NoError(t, err)
		require.True(t, result.Stream)

		events := collectStreamEvents(t, result.EventStream)
		types := lo.Map(events, func(e *httpclient.StreamEvent, _ int) string { return e.Type })
		require.Contains(t, types, "message_start")
		require.Contains(t, types, "content_block_delta")
		require.Contains(t, types, "message_stop")
	})

	t.Run("openai responses inbound", func(t *testing.T) {
		pipe := pipeline.NewFactory(exec).Pipeline(responses.NewInboundTransformer(), outbound)
		result, err := pipe.Process(t.Context(), &httpclient.Request{
			Headers: http.Header{"Content-Type": []string{"application/json"}},
			Body:    []byte(`{"model":"gemini-4-neon","stream":true,"input":"hi"}`),
		})
		require.NoError(t, err)
		require.True(t, result.Stream)

		events := collectStreamEvents(t, result.EventStream)
		types := lo.Map(events, func(e *httpclient.StreamEvent, _ int) string { return e.Type })
		require.Contains(t, types, "response.created")
		require.Contains(t, types, "response.output_text.delta")
		require.Contains(t, types, "response.completed")
	})
}

func TestPipeline_AutoStreamFromNonStream_UsesNonStreamTimeout(t *testing.T) {
	oaiOut, err := openai.NewOutboundTransformer("https://example.com/v1", "test-key")
	require.NoError(t, err)
	outbound := &downgradeOutboundWrapper{
		Outbound:  oaiOut,
		downgrade: func(req *llm.Request) bool { return true },
	}

	exec := &funcExecutor{
		do: func(ctx context.Context, req *httpclient.Request) (*httpclient.Response, error) {
			select {
			case <-time.After(40 * time.Millisecond):
				return &httpclient.Response{
					StatusCode: http.StatusOK,
					Headers:    http.Header{"Content-Type": []string{"application/json"}},
					Body:       []byte(`{"id":"ok","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`),
					Request:    req,
				}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}

	// streamFirstEventTimeout is shorter than the upstream latency (10ms < 40ms),
	// while nonStreamTimeout is generous (200ms). Auto-stream must use nonStreamTimeout.
	pipe := pipeline.NewFactory(exec).Pipeline(
		openai.NewInboundTransformer(),
		outbound,
		pipeline.WithResponseTimeouts(10*time.Millisecond, 200*time.Millisecond),
	)
	result, err := pipe.Process(t.Context(), &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
	})
	require.NoError(t, err)
	require.True(t, result.Stream)
	events := collectStreamEvents(t, result.EventStream)
	require.NotEmpty(t, events)

	// When nonStreamTimeout itself expires, ErrNonStreamResponseTimeout is returned.
	timeoutPipe := pipeline.NewFactory(exec).Pipeline(
		openai.NewInboundTransformer(),
		outbound,
		pipeline.WithResponseTimeouts(200*time.Millisecond, 15*time.Millisecond),
	)
	_, err = timeoutPipe.Process(t.Context(), &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
	})
	require.ErrorIs(t, err, pipeline.ErrNonStreamResponseTimeout)
}

type retrySwitchingOutbound struct {
	transformer.Outbound
	attempt         int
	seenStream      []bool
	seenIncludeUsed []bool
}

func (r *retrySwitchingOutbound) TransformRequest(ctx context.Context, req *llm.Request) (*httpclient.Request, error) {
	r.attempt++
	if r.attempt == 1 {
		// First channel forbids streaming.
		req.Stream = lo.ToPtr(false)
		req.StreamOptions = nil
	}
	r.seenStream = append(r.seenStream, req.Stream != nil && *req.Stream)
	r.seenIncludeUsed = append(r.seenIncludeUsed, req.StreamOptions != nil && req.StreamOptions.IncludeUsage)
	return r.Outbound.TransformRequest(ctx, req)
}

func (r *retrySwitchingOutbound) HasMoreChannels() bool             { return r.attempt < 2 }
func (r *retrySwitchingOutbound) NextChannel(context.Context) error { return nil }

func TestPipeline_AutoStreamFromNonStream_RestoresStreamOptionsOnFailover(t *testing.T) {
	oaiOut, err := openai.NewOutboundTransformer("https://example.com/v1", "test-key")
	require.NoError(t, err)
	outbound := &retrySwitchingOutbound{Outbound: oaiOut}

	exec := &funcExecutor{
		do: func(_ context.Context, _ *httpclient.Request) (*httpclient.Response, error) {
			return nil, &httpclient.Error{
				StatusCode: http.StatusServiceUnavailable,
				Body:       []byte(`{"error":{"message":"unavailable"}}`),
			}
		},
		doStream: func(_ context.Context, _ *httpclient.Request) (streams.Stream[*httpclient.StreamEvent], error) {
			return streams.SliceStream([]*httpclient.StreamEvent{
				{Data: []byte(`{"id":"ok","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}]}`)},
				{Data: []byte(`[DONE]`)},
			}), nil
		},
	}

	pipe := pipeline.NewFactory(exec).Pipeline(
		openai.NewInboundTransformer(),
		outbound,
		pipeline.WithRetry(1, 0, 0),
	)
	result, err := pipe.Process(t.Context(), &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(`{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`),
	})
	require.NoError(t, err)
	require.True(t, result.Stream)
	require.Equal(t, []bool{false, true}, outbound.seenStream)
	require.Equal(t, []bool{false, true}, outbound.seenIncludeUsed)

	events := collectStreamEvents(t, result.EventStream)
	require.Len(t, events, 2)
}
