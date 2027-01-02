// 职责: 验证 OpenAI、Anthropic、Responses 与 Gemini 四个核心协议的直通元数据提取和直通出站请求构造。
// 关联文件:
//   llm/transformer/interfaces.go
//   llm/transformer/openai/inbound.go
//   llm/transformer/openai/outbound.go
//   llm/transformer/anthropic/inbound.go
//   llm/transformer/anthropic/outbound.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package transformer_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

func TestPassThroughInbound_ExtractRequestMetadata(t *testing.T) {
	ctx := context.Background()

	t.Run("openai chat", func(t *testing.T) {
		in := openai.NewInboundTransformer()
		meta, err := in.ExtractRequestMetadata(ctx, &httpclient.Request{
			Headers: http.Header{"Content-Type": []string{"application/json"}},
			Body:    []byte(`{"model":"gpt-4o","stream":true,"reasoning_effort":"high","vendor_ext":1}`),
		})
		require.NoError(t, err)
		assert.Equal(t, llm.APIFormatOpenAIChatCompletion, meta.APIFormat)
		assert.Equal(t, llm.RequestTypeChat, meta.RequestType)
		assert.Equal(t, "gpt-4o", meta.Model)
		require.NotNil(t, meta.Stream)
		assert.True(t, *meta.Stream)
		assert.Equal(t, "high", meta.ReasoningEffort)

		_, err = in.ExtractRequestMetadata(ctx, &httpclient.Request{
			Headers: http.Header{"Content-Type": []string{"application/json"}},
			Body:    []byte(`{invalid`),
		})
		require.ErrorIs(t, err, transformer.ErrInvalidRequest)

		_, err = in.ExtractRequestMetadata(ctx, &httpclient.Request{
			Headers: http.Header{"Content-Type": []string{"application/json"}},
			Body:    []byte(`{"messages":[]}`),
		})
		require.ErrorIs(t, err, transformer.ErrInvalidRequest)
	})

	t.Run("anthropic messages", func(t *testing.T) {
		in := anthropic.NewInboundTransformer()
		meta, err := in.ExtractRequestMetadata(ctx, &httpclient.Request{
			Headers: http.Header{"Content-Type": []string{"application/json"}},
			Body:    []byte(`{"model":"claude-3-7-sonnet","stream":false,"output_config":{"effort":"medium"}}`),
		})
		require.NoError(t, err)
		assert.Equal(t, llm.APIFormatAnthropicMessage, meta.APIFormat)
		assert.Equal(t, "claude-3-7-sonnet", meta.Model)
		require.NotNil(t, meta.Stream)
		assert.False(t, *meta.Stream)
		assert.Equal(t, "medium", meta.ReasoningEffort)

		metaBetweenTools, err := in.ExtractRequestMetadata(ctx, &httpclient.Request{
			Headers: http.Header{"Content-Type": []string{"application/json"}},
			Body:    []byte(`{"model":"claude-3-7-sonnet","thinking":{"type":"between_tools"},"output_config":{"effort":"high"}}`),
		})
		require.NoError(t, err)
		assert.Equal(t, llm.ReasoningEffortNone, metaBetweenTools.ReasoningEffort)
	})

	t.Run("openai responses", func(t *testing.T) {
		in := responses.NewInboundTransformer()
		meta, err := in.ExtractRequestMetadata(ctx, &httpclient.Request{
			Headers: http.Header{"Content-Type": []string{"application/json"}},
			Body:    []byte(`{"model":"gpt-5","stream":true,"reasoning":{"effort":"low"}}`),
		})
		require.NoError(t, err)
		assert.Equal(t, llm.APIFormatOpenAIResponse, meta.APIFormat)
		assert.Equal(t, "gpt-5", meta.Model)
		require.NotNil(t, meta.Stream)
		assert.True(t, *meta.Stream)
		assert.Equal(t, "low", meta.ReasoningEffort)

		_, err = in.ExtractRequestMetadata(ctx, &httpclient.Request{
			Headers: http.Header{"Content-Type": []string{"application/json"}},
			Body:    []byte(`{"model":"gpt-5","stream_id":"s1"}`),
		})
		require.Error(t, err)
	})

	t.Run("gemini contents", func(t *testing.T) {
		in := gemini.NewInboundTransformer()
		meta, err := in.ExtractRequestMetadata(ctx, &httpclient.Request{
			Path: "/v1beta/models/gemini-2.5-pro:streamGenerateContent",
			Body: []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
		})
		require.NoError(t, err)
		assert.Equal(t, llm.APIFormatGeminiContents, meta.APIFormat)
		assert.Equal(t, "gemini-2.5-pro", meta.Model)
		require.NotNil(t, meta.Stream)
		assert.True(t, *meta.Stream)
	})
}

func TestPassThroughOutbound_TransformPassThroughRequest(t *testing.T) {
	ctx := context.Background()

	t.Run("anthropic bedrock falls back", func(t *testing.T) {
		raw := &httpclient.Request{Body: []byte(`{"model":"claude","messages":[]}`)}
		cfg := &anthropic.Config{Type: anthropic.PlatformBedrock, BaseURL: "https://example.com"}
		tOut, err := anthropic.NewOutboundTransformerWithConfig(cfg)
		require.NoError(t, err)
		out := tOut.(*anthropic.OutboundTransformer)
		req, err := out.TransformPassThroughRequest(ctx, raw, "claude", lo.ToPtr(false))
		require.NoError(t, err)
		assert.Nil(t, req)
	})

	t.Run("gemini vertex falls back", func(t *testing.T) {
		raw := &httpclient.Request{Body: []byte(`{"contents":[]}`)}
		out, err := gemini.NewOutboundTransformerWithConfig(gemini.Config{
			PlatformType: gemini.PlatformVertex,
			BaseURL:      "https://example.com",
		})
		require.NoError(t, err)
		req, err := out.(transformer.PassThroughOutbound).TransformPassThroughRequest(ctx, raw, "gemini-2.5-pro", lo.ToPtr(false))
		require.NoError(t, err)
		assert.Nil(t, req)
	})

	t.Run("anthropic direct adds legacy web search beta header", func(t *testing.T) {
		raw := &httpclient.Request{Body: []byte(`{"model":"claude","tools":[{"type":"web_search_20250305"}],"messages":[]}`)}
		out, err := anthropic.NewOutboundTransformer("https://api.anthropic.com", "sk-test")
		require.NoError(t, err)
		req, err := out.(transformer.PassThroughOutbound).TransformPassThroughRequest(ctx, raw, "claude", lo.ToPtr(false))
		require.NoError(t, err)
		require.NotNil(t, req)
		assert.Equal(t, "web-search-2025-03-05", req.Headers.Get("Anthropic-Beta"))
	})
}

func buildBenchMessages(count int, chunkLen int) []map[string]any {
	chunk := strings.Repeat("The quick brown fox jumps over the lazy dog. ", (chunkLen/45)+1)
	if len(chunk) > chunkLen {
		chunk = chunk[:chunkLen]
	}

	msgs := make([]map[string]any, 0, count)
	for i := range count {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, map[string]any{
			"role":    role,
			"content": chunk,
		})
	}
	return msgs
}

func buildBenchOpenAITools(count int) []map[string]any {
	tools := make([]map[string]any, 0, count)
	for i := range count {
		tools = append(tools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "tool_" + string(rune('a'+(i%26))),
				"description": "Execute a structured tool call with validated parameters.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query": map[string]any{"type": "string", "description": "Search query string"},
						"limit": map[string]any{"type": "integer", "description": "Maximum number of results"},
					},
					"required": []string{"query"},
				},
			},
		})
	}
	return tools
}

func buildBenchAnthropicTools(count int) []map[string]any {
	tools := make([]map[string]any, 0, count)
	for i := range count {
		tools = append(tools, map[string]any{
			"name":        "tool_" + string(rune('a'+(i%26))),
			"description": "Execute a structured tool call with validated parameters.",
			"input_schema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Search query string"},
					"limit": map[string]any{"type": "integer", "description": "Maximum number of results"},
				},
				"required": []string{"query"},
			},
		})
	}
	return tools
}

func BenchmarkPassThroughRequestPath(b *testing.B) {
	ctx := context.Background()

	sizes := []struct {
		name      string
		msgCount  int
		chunkLen  int
		toolCount int
	}{
		{name: "Small_1KB", msgCount: 2, chunkLen: 400, toolCount: 0},
		{name: "Medium_50KB", msgCount: 20, chunkLen: 2200, toolCount: 10},
		{name: "Large_200KB", msgCount: 40, chunkLen: 4800, toolCount: 20},
	}

	b.Run("OpenAI", func(b *testing.B) {
		in := openai.NewInboundTransformer()
		out, err := openai.NewOutboundTransformer("https://api.openai.com/v1", "sk-bench")
		if err != nil {
			b.Fatal(err)
		}
		ptOut := out.(transformer.PassThroughOutbound)

		for _, sz := range sizes {
			payload := map[string]any{
				"model":    "gpt-4o",
				"messages": buildBenchMessages(sz.msgCount, sz.chunkLen),
			}
			if sz.toolCount > 0 {
				payload["tools"] = buildBenchOpenAITools(sz.toolCount)
			}
			body, err := json.Marshal(payload)
			if err != nil {
				b.Fatal(err)
			}
			rawReq := &httpclient.Request{
				Method:  http.MethodPost,
				Path:    "/v1/chat/completions",
				Headers: http.Header{"Content-Type": []string{"application/json"}},
				Body:    body,
			}

			b.Run(sz.name+"/LegacyRoundTrip", func(b *testing.B) {
				b.SetBytes(int64(len(body)))
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					llmReq, err := in.TransformRequest(ctx, rawReq)
					if err != nil {
						b.Fatal(err)
					}
					llmReq.Model = "gpt-4o-upstream"
					if _, err := out.TransformRequest(ctx, llmReq); err != nil {
						b.Fatal(err)
					}
				}
			})

			b.Run(sz.name+"/DirectPassThrough", func(b *testing.B) {
				b.SetBytes(int64(len(body)))
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					meta, err := in.ExtractRequestMetadata(ctx, rawReq)
					if err != nil {
						b.Fatal(err)
					}
					httpReq, err := ptOut.TransformPassThroughRequest(ctx, rawReq, "gpt-4o-upstream", meta.Stream)
					if err != nil {
						b.Fatal(err)
					}
					if _, err := sjson.SetBytes(httpReq.Body, "model", "gpt-4o-upstream"); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	})

	b.Run("Anthropic", func(b *testing.B) {
		in := anthropic.NewInboundTransformer()
		out, err := anthropic.NewOutboundTransformer("https://api.anthropic.com", "sk-bench")
		if err != nil {
			b.Fatal(err)
		}
		ptOut := out.(transformer.PassThroughOutbound)

		for _, sz := range sizes {
			payload := map[string]any{
				"model":      "claude-3-7-sonnet",
				"max_tokens": 1024,
				"messages":   buildBenchMessages(sz.msgCount, sz.chunkLen),
			}
			if sz.toolCount > 0 {
				payload["tools"] = buildBenchAnthropicTools(sz.toolCount)
			}
			body, err := json.Marshal(payload)
			if err != nil {
				b.Fatal(err)
			}
			rawReq := &httpclient.Request{
				Method:  http.MethodPost,
				Path:    "/v1/messages",
				Headers: http.Header{"Content-Type": []string{"application/json"}},
				Body:    body,
			}

			b.Run(sz.name+"/LegacyRoundTrip", func(b *testing.B) {
				b.SetBytes(int64(len(body)))
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					llmReq, err := in.TransformRequest(ctx, rawReq)
					if err != nil {
						b.Fatal(err)
					}
					llmReq.Model = "claude-3-7-sonnet-upstream"
					if _, err := out.TransformRequest(ctx, llmReq); err != nil {
						b.Fatal(err)
					}
				}
			})

			b.Run(sz.name+"/DirectPassThrough", func(b *testing.B) {
				b.SetBytes(int64(len(body)))
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					meta, err := in.ExtractRequestMetadata(ctx, rawReq)
					if err != nil {
						b.Fatal(err)
					}
					httpReq, err := ptOut.TransformPassThroughRequest(ctx, rawReq, "claude-3-7-sonnet-upstream", meta.Stream)
					if err != nil {
						b.Fatal(err)
					}
					if _, err := sjson.SetBytes(httpReq.Body, "model", "claude-3-7-sonnet-upstream"); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	})
}
