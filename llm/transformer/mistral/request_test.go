// 职责: 验证 Mistral 出站请求改写：字段改名、不支持字段剔除、思考块转换与原生报文透传。
// 关联文件:
//   llm/transformer/mistral/request.go
//   llm/transformer/mistral/outbound.go
//   llm/transformer/openai/inbound.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package mistral

import (
	"net/http"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

func TestTransformRequest_RenamesAndFillsTopP(t *testing.T) {
	out := testOutbound(t)
	maxCompletion := int64(32)
	seed := int64(7)
	temperature := 0.0
	body := transformBody(t, out, &llm.Request{
		Model:               "ministral-3b-2512",
		MaxCompletionTokens: &maxCompletion,
		Seed:                &seed,
		Temperature:         &temperature,
		ReasoningEffort:     "low",
		Messages:            []llm.Message{userText("hello")},
	})

	require.Equal(t, int64(32), gjson.GetBytes(body, "max_tokens").Int())
	require.False(t, gjson.GetBytes(body, "max_completion_tokens").Exists())
	require.Equal(t, int64(7), gjson.GetBytes(body, "random_seed").Int())
	require.False(t, gjson.GetBytes(body, "seed").Exists())
	require.Equal(t, float64(1), gjson.GetBytes(body, "top_p").Float())
	require.Equal(t, "low", gjson.GetBytes(body, "reasoning_effort").String())
	require.Equal(t, float64(0), gjson.GetBytes(body, "temperature").Float())
}

func TestTransformRequest_NormalizesGreedyTopP(t *testing.T) {
	out := testOutbound(t)

	greedyWithSubOneTopP := transformBody(t, out, &llm.Request{
		Model:       "ministral-3b-2512",
		Temperature: lo.ToPtr(0.0),
		TopP:        lo.ToPtr(0.9),
		Messages:    []llm.Message{userText("hello")},
	})
	require.Equal(t, float64(0), gjson.GetBytes(greedyWithSubOneTopP, "temperature").Float())
	require.Equal(t, float64(1), gjson.GetBytes(greedyWithSubOneTopP, "top_p").Float())

	nonGreedyPreservesTopP := transformBody(t, out, &llm.Request{
		Model:       "ministral-3b-2512",
		Temperature: lo.ToPtr(0.2),
		TopP:        lo.ToPtr(0.9),
		Messages:    []llm.Message{userText("hello")},
	})
	require.InDelta(t, 0.2, gjson.GetBytes(nonGreedyPreservesTopP, "temperature").Float(), 1e-9)
	require.InDelta(t, 0.9, gjson.GetBytes(nonGreedyPreservesTopP, "top_p").Float(), 1e-9)
}

func TestTransformRequest_DropsUnsupportedOpenAIFieldsAndNonToolNames(t *testing.T) {
	out := testOutbound(t)
	name := "alice"
	toolName := "lookup"
	body := transformBody(t, out, &llm.Request{
		Model:       "ministral-3b-2512",
		User:        &name,
		LogitBias:   map[string]int64{"11": 1},
		Store:       lo.ToPtr(true),
		Modalities:  []string{"text"},
		ServiceTier: lo.ToPtr("flex"),
		Messages: []llm.Message{
			{Role: "developer", Name: &name, Content: llm.MessageContent{Content: lo.ToPtr("rules")}},
			{Role: "user", Name: &name, Content: llm.MessageContent{Content: lo.ToPtr("hello")}},
			{Role: "tool", Name: &toolName, ToolCallID: lo.ToPtr("call_1"), Content: llm.MessageContent{Content: lo.ToPtr("ok")}},
		},
	})

	for _, key := range []string{"user", "logit_bias", "store", "service_tier"} {
		require.False(t, gjson.GetBytes(body, key).Exists(), key)
	}
	require.Equal(t, "text", gjson.GetBytes(body, "modalities.0").String())

	for _, tier := range []string{"auto", "standard_only", "priority", "fast"} {
		tierBody := transformBody(t, out, &llm.Request{
			Model:       "ministral-3b-2512",
			ServiceTier: lo.ToPtr(tier),
			Messages:    []llm.Message{userText("hello")},
		})
		require.Equal(t, tier, gjson.GetBytes(tierBody, "service_tier").String())
	}
	require.Equal(t, "system", gjson.GetBytes(body, "messages.0.role").String())
	require.False(t, gjson.GetBytes(body, "messages.0.name").Exists())
	require.False(t, gjson.GetBytes(body, "messages.1.name").Exists())
	require.Equal(t, "lookup", gjson.GetBytes(body, "messages.2.name").String())
	require.Equal(t, "call_1", gjson.GetBytes(body, "messages.2.tool_call_id").String())
}

func TestTransformRequest_MergesSystemAndDeveloper(t *testing.T) {
	out := testOutbound(t)
	body := transformBody(t, out, &llm.Request{
		Model: "ministral-3b-2512",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("base")}},
			{Role: "developer", Content: llm.MessageContent{Content: lo.ToPtr("rules")}},
			userText("hello"),
		},
	})

	require.Equal(t, int64(2), gjson.GetBytes(body, "messages.#").Int())
	require.Equal(t, "system", gjson.GetBytes(body, "messages.0.role").String())
	require.Equal(t, "base\n\nrules", gjson.GetBytes(body, "messages.0.content").String())
	require.Equal(t, "user", gjson.GetBytes(body, "messages.1.role").String())
	require.Equal(t, "hello", gjson.GetBytes(body, "messages.1.content").String())
}

func TestTransformRequest_ThinkingFromInboundNativeBlocksAndReasoningContent(t *testing.T) {
	in := openai.NewInboundTransformer()
	out := testOutbound(t)

	rawBody := []byte(`{
		"model":"magistral-small-latest",
		"messages":[
			{"role":"user","content":"question"},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":[{"type":"text","text":"kept"}],"closed":true},
				{"type":"text","text":"answer"}
			]},
			{"role":"assistant","content":"plain","reasoning_content":"from text"},
			{"role":"user","content":""}
		]
	}`)
	llmReq, err := in.TransformRequest(t.Context(), jsonHTTPRequest(rawBody))
	require.NoError(t, err)
	llmReq.RawRequest = jsonHTTPRequest(rawBody)

	body := transformBody(t, out, llmReq)

	require.Equal(t, "thinking", gjson.GetBytes(body, "messages.1.content.0.type").String())
	require.Equal(t, "kept", gjson.GetBytes(body, "messages.1.content.0.thinking.0.text").String())
	require.True(t, gjson.GetBytes(body, "messages.1.content.0.closed").Bool())
	require.Equal(t, "answer", gjson.GetBytes(body, "messages.1.content.1.text").String())
	require.False(t, gjson.GetBytes(body, "messages.1.reasoning_content").Exists())
	require.False(t, gjson.GetBytes(body, "messages.1.reasoning").Exists())

	require.Equal(t, "from text", gjson.GetBytes(body, "messages.2.content.0.thinking.0.text").String())
	require.Equal(t, "plain", gjson.GetBytes(body, "messages.2.content.1.text").String())
	require.Equal(t, "", gjson.GetBytes(body, "messages.3.content").String())
	require.False(t, gjson.GetBytes(body, "messages.3.content.0.type").Exists())
}

func TestTransformRequest_SkipsRawMessagePairingWhenMessagesInjected(t *testing.T) {
	out := testOutbound(t)
	body := transformBody(t, out, &llm.Request{
		Model: "ministral-3b-2512",
		Messages: []llm.Message{
			userText("injected prompt"),
			userText("hello"),
			{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("answer")}},
		},
		RawRequest: &httpclient.Request{Body: []byte(`{
			"messages":[
				{"role":"user","content":"hello"},
				{"role":"assistant","content":"answer","prefix":true}
			]
		}`)},
	})

	require.False(t, gjson.GetBytes(body, "messages.1.prefix").Exists())
	require.False(t, gjson.GetBytes(body, "messages.2.prefix").Exists())
}

func TestTransformRequest_IgnoresNonChatRawRequestAndMiddlewareStrippedThinking(t *testing.T) {
	out := testOutbound(t)

	// Non-chat inbound raw body (e.g. Anthropic) must not leak allowlisted fields or message attributes.
	anthropicBody := transformBody(t, out, &llm.Request{
		Model:     "ministral-3b-2512",
		APIFormat: llm.APIFormatAnthropicMessage,
		Messages: []llm.Message{
			userText("hello"),
			{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("answer")}},
		},
		RawRequest: &httpclient.Request{
			APIFormat: llm.APIFormatAnthropicMessage.String(),
			Body: []byte(`{
				"safe_prompt":true,
				"n":2,
				"messages":[
					{"role":"user","content":"hello"},
					{"role":"assistant","content":"answer","prefix":true}
				]
			}`),
		},
	})
	require.False(t, gjson.GetBytes(anthropicBody, "safe_prompt").Exists())
	require.False(t, gjson.GetBytes(anthropicBody, "n").Exists())
	require.False(t, gjson.GetBytes(anthropicBody, "messages.1.prefix").Exists())

	// If middleware stripped the thinking part from the parsed message, do not replay raw thinking blocks.
	strippedBody := transformBody(t, out, &llm.Request{
		Model:     "magistral-small-latest",
		APIFormat: llm.APIFormatOpenAIChatCompletion,
		Messages: []llm.Message{
			userText("question"),
			{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("redacted answer")}},
		},
		RawRequest: &httpclient.Request{
			APIFormat: llm.APIFormatOpenAIChatCompletion.String(),
			Body: []byte(`{
				"messages":[
					{"role":"user","content":"question"},
					{"role":"assistant","content":[
						{"type":"thinking","thinking":[{"type":"text","text":"secret"}],"closed":true},
						{"type":"text","text":"answer"}
					]}
				]
			}`),
		},
	})
	require.Equal(t, "redacted answer", gjson.GetBytes(strippedBody, "messages.1.content").String())
}

func TestTransformRequest_CopiesAllowlistedRawFields(t *testing.T) {
	out := testOutbound(t)
	req := &llm.Request{
		Model:    "ministral-3b-2512",
		Messages: []llm.Message{userText("hello")},
		RawRequest: &httpclient.Request{Body: []byte(`{
			"model":"ministral-3b-2512",
			"safe_prompt":true,
			"guardrails":[],
			"prediction":{"type":"content","content":"hi"},
			"repetition_penalty":1.1,
			"n":2,
			"unknown_extra":1,
			"messages":[{"role":"user","content":"hello"}]
		}`)},
	}
	body := transformBody(t, out, req)
	require.True(t, gjson.GetBytes(body, "safe_prompt").Bool())
	require.True(t, gjson.GetBytes(body, "guardrails").IsArray())
	require.Equal(t, "content", gjson.GetBytes(body, "prediction.type").String())
	require.Equal(t, 1.1, gjson.GetBytes(body, "repetition_penalty").Float())
	require.Equal(t, int64(2), gjson.GetBytes(body, "n").Int())
	require.False(t, gjson.GetBytes(body, "unknown_extra").Exists())
}

func TestTransformRequest_KeepsExistingMaxTokensAndRandomSeed(t *testing.T) {
	out := testOutbound(t)
	maxTokens := int64(8)
	maxCompletion := int64(32)
	seed := int64(7)
	body := transformBody(t, out, &llm.Request{
		Model:               "ministral-3b-2512",
		MaxTokens:           &maxTokens,
		MaxCompletionTokens: &maxCompletion,
		Seed:                &seed,
		Messages:            []llm.Message{userText("hello")},
		RawRequest: &httpclient.Request{Body: []byte(`{
			"model":"ministral-3b-2512",
			"random_seed":9,
			"messages":[{"role":"user","content":"hello"}]
		}`)},
	})
	require.Equal(t, int64(8), gjson.GetBytes(body, "max_tokens").Int())
	require.False(t, gjson.GetBytes(body, "max_completion_tokens").Exists())
	require.Equal(t, int64(9), gjson.GetBytes(body, "random_seed").Int())
	require.False(t, gjson.GetBytes(body, "seed").Exists())
}

func TestTransformRequest_ForwardsImageObjectAndPrefix(t *testing.T) {
	out := testOutbound(t)
	body := transformBody(t, out, &llm.Request{
		Model: "ministral-3b-2512",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{{
				Type:     "image_url",
				ImageURL: &llm.ImageURL{URL: "https://example.com/a.png"},
			}}}},
			{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("answer")}},
		},
		RawRequest: &httpclient.Request{Body: []byte(`{
			"messages":[
				{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]},
				{"role":"assistant","content":"answer","prefix":true}
			]
		}`)},
	})
	require.Equal(t, "https://example.com/a.png", gjson.GetBytes(body, "messages.0.content.0.image_url.url").String())
	require.True(t, gjson.GetBytes(body, "messages.0.content.0.image_url").IsObject())
	require.True(t, gjson.GetBytes(body, "messages.1.prefix").Bool())
}

func TestTransformRequest_ForwardsStringImageURL(t *testing.T) {
	in := openai.NewInboundTransformer()
	out := testOutbound(t)
	rawBody := []byte(`{
		"model":"ministral-3b-2512",
		"messages":[
			{"role":"user","content":[{"type":"image_url","image_url":"https://example.com/a.png"}]}
		]
	}`)
	llmReq, err := in.TransformRequest(t.Context(), jsonHTTPRequest(rawBody))
	require.NoError(t, err)
	llmReq.RawRequest = jsonHTTPRequest(rawBody)

	body := transformBody(t, out, llmReq)
	imageURL := gjson.GetBytes(body, "messages.0.content.0.image_url")
	require.Equal(t, gjson.String, imageURL.Type)
	require.Equal(t, "https://example.com/a.png", imageURL.String())

	// Preserve middleware URL rewrites while retaining the string wire shape.
	llmReq.Messages[0].Content.MultipleContent[0].ImageURL.URL = "https://cdn.example.com/rewritten.png"
	rewrittenBody := transformBody(t, out, llmReq)
	rewrittenURL := gjson.GetBytes(rewrittenBody, "messages.0.content.0.image_url")
	require.Equal(t, gjson.String, rewrittenURL.Type)
	require.Equal(t, "https://cdn.example.com/rewritten.png", rewrittenURL.String())
}

func TestRewriteRequestBody_DropsOverrideInjectedKeysAndStringifiesToolArgs(t *testing.T) {
	body, err := rewriteRequestBody([]byte(`{
		"model":"ministral-3b-2512",
		"safety_identifier":"alice",
		"verbosity":"high",
		"thinking":{"type":"enabled"},
		"reasoning_budget":128,
		"reasoning_summary":"auto",
		"messages":[{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","index":2,"function":{"name":"lookup","arguments":{"q":"x"}}}]}]
	}`), []llm.Message{{Role: "assistant"}}, nil)
	require.NoError(t, err)
	for _, key := range []string{"safety_identifier", "verbosity", "thinking", "reasoning_budget", "reasoning_summary"} {
		require.False(t, gjson.GetBytes(body, key).Exists(), key)
	}
	require.Equal(t, `{"q":"x"}`, gjson.GetBytes(body, "messages.0.tool_calls.0.function.arguments").String())
	require.Equal(t, int64(2), gjson.GetBytes(body, "messages.0.tool_calls.0.index").Int())
}

func testOutbound(t *testing.T) transformer.Outbound {
	t.Helper()
	out, err := NewOutboundTransformer("https://api.mistral.ai/v1", "test-key")
	require.NoError(t, err)
	return out
}

func userText(text string) llm.Message {
	return llm.Message{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr(text)}}
}

func jsonHTTPRequest(body []byte) *httpclient.Request {
	return &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    body,
	}
}

func transformBody(t *testing.T, out transformer.Outbound, req *llm.Request) []byte {
	t.Helper()
	httpReq, err := out.TransformRequest(t.Context(), req)
	require.NoError(t, err)
	return httpReq.Body
}

func TestTransformRequest_ImageURLShapeAlignmentAfterInPlacePruning(t *testing.T) {
	out := testOutbound(t)
	raw := []byte(`{
		"model":"mistral-small-2603",
		"messages":[{
			"role":"user",
			"content":[
				{"type":"image_url","image_url":"https://example.com/pruned-string.png"},
				{"type":"image_url","image_url":{"url":"https://example.com/kept-object.png"}},
				{"type":"image_url","image_url":"https://example.com/kept-string.png"}
			]
		}]
	}`)

	body := transformBody(t, out, &llm.Request{
		Model:      "mistral-small-2603",
		APIFormat:  llm.APIFormatOpenAIChatCompletion,
		RawRequest: jsonHTTPRequest(raw),
		Messages: []llm.Message{{
			Role: "user",
			Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{
				{Type: "text", Text: lo.ToPtr("[Image removed: earlier image omitted]")},
				{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/kept-object.png"}},
				{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/kept-string.png"}},
			}},
		}},
	})

	require.Equal(t, "text", gjson.GetBytes(body, "messages.0.content.0.type").String())
	require.Equal(t, gjson.JSON, gjson.GetBytes(body, "messages.0.content.1.image_url").Type)
	require.Equal(t, "https://example.com/kept-object.png", gjson.GetBytes(body, "messages.0.content.1.image_url.url").String())
	require.Equal(t, gjson.String, gjson.GetBytes(body, "messages.0.content.2.image_url").Type)
	require.Equal(t, "https://example.com/kept-string.png", gjson.GetBytes(body, "messages.0.content.2.image_url").String())
}

func TestTransformRequest_ImageURLShapeFallbackPreservesTrailingStringsAfterObjectAndUnmatchedParts(t *testing.T) {
	out := testOutbound(t)
	raw := []byte(`{
		"model":"mistral-small-2603",
		"messages":[{
			"role":"user",
			"content":[
				{"type":"image_url","image_url":{"url":"https://example.com/obj.png"}},
				{"type":"image_url","image_url":"https://example.com/rewritten-orig.png"},
				{"type":"image_url","image_url":"https://example.com/trailing-string.png"}
			]
		}]
	}`)

	// len(rawParts) != len(contentParts) triggers URL-matching fallback.
	body := transformBody(t, out, &llm.Request{
		Model:      "mistral-small-2603",
		APIFormat:  llm.APIFormatOpenAIChatCompletion,
		RawRequest: jsonHTTPRequest(raw),
		Messages: []llm.Message{{
			Role: "user",
			Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{
				{Type: "text", Text: lo.ToPtr("injected prefix")},
				{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/obj.png"}},
				{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/rewritten-new.png"}},
				{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/trailing-string.png"}},
			}},
		}},
	})

	// Object stays object, unmatched rewritten URL stays object, and trailing string is still restored to string.
	require.Equal(t, gjson.JSON, gjson.GetBytes(body, "messages.0.content.1.image_url").Type)
	require.Equal(t, "https://example.com/obj.png", gjson.GetBytes(body, "messages.0.content.1.image_url.url").String())
	require.Equal(t, gjson.JSON, gjson.GetBytes(body, "messages.0.content.2.image_url").Type)
	require.Equal(t, "https://example.com/rewritten-new.png", gjson.GetBytes(body, "messages.0.content.2.image_url.url").String())
	require.Equal(t, gjson.String, gjson.GetBytes(body, "messages.0.content.3.image_url").Type)
	require.Equal(t, "https://example.com/trailing-string.png", gjson.GetBytes(body, "messages.0.content.3.image_url").String())
}

func TestTransformRequest_SanitizesMetadataAndSetsAcceptHeader(t *testing.T) {
	out := testOutbound(t)

	nonStreamReq, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:    "ministral-3b-2512",
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
		Metadata: map[string]string{"empty": "", "kept": "value"},
	})
	require.NoError(t, err)
	require.Equal(t, "application/json", nonStreamReq.Headers.Get("Accept"))
	require.False(t, gjson.GetBytes(nonStreamReq.Body, "metadata.empty").Exists())
	require.Equal(t, "value", gjson.GetBytes(nonStreamReq.Body, "metadata.kept").String())

	allEmptyReq, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:    "ministral-3b-2512",
		Stream:   lo.ToPtr(true),
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
		Metadata: map[string]string{"user_id": ""},
	})
	require.NoError(t, err)
	require.Equal(t, "text/event-stream", allEmptyReq.Headers.Get("Accept"))
	require.False(t, gjson.GetBytes(allEmptyReq.Body, "metadata").Exists())
}

func TestTransformRequest_StudioStripsVibeCallSource(t *testing.T) {
	out := testOutbound(t)

	withSibling, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:    "ministral-3b-2512",
		Messages: []llm.Message{userText("hi")},
		Metadata: map[string]string{
			"call_source": "vibe_code",
			"trace_id":    "trace-1",
		},
	})
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(withSibling.Body, "metadata.call_source").Exists())
	require.Equal(t, "trace-1", gjson.GetBytes(withSibling.Body, "metadata.trace_id").String())

	onlyVibe, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:    "ministral-3b-2512",
		Messages: []llm.Message{userText("hi")},
		Metadata: map[string]string{
			"call_source": "VIBE_CODE",
		},
	})
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(onlyVibe.Body, "metadata").Exists())

	customCallSource, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:    "ministral-3b-2512",
		Messages: []llm.Message{userText("hi")},
		Metadata: map[string]string{
			"call_source": "custom_app",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "custom_app", gjson.GetBytes(customCallSource.Body, "metadata.call_source").String())
}
