// 职责: 验证 Mistral Vibe 出站转换器的归因元数据、请求头、会话亲和、多协议适配与透传策略。
// 关联文件:
//   llm/transformer/mistral/vibe/outbound.go
//   llm/transformer/mistral/vibe/responses.go
//   llm/transformer/mistral/vibe/headers.go
//   llm/transformer/mistral/vibe/constants.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package vibe

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func testVibeOutbound(t *testing.T) *OutboundTransformer {
	t.Helper()
	out, err := NewOutboundTransformer("https://api.mistral.ai/v1", "sk-vibe-test")
	require.NoError(t, err)
	return out
}

func TestVibeOutbound_PopulatesFullAttributionForThirdPartyClient(t *testing.T) {
	out := testVibeOutbound(t)
	ctx := shared.WithSessionID(t.Context(), "ses_external_42")

	inboundHeaders := http.Header{
		"User-Agent":        []string{"claude-cli/2.1.170"},
		"Http-Referer":      []string{"https://opencode.ai"},
		"X-Title":           []string{"OpenCode"},
		"X-Stainless-Lang":  []string{"js"},
		"Anthropic-Version": []string{"2023-06-01"},
		"X-Custom":          []string{"keep-me"},
	}
	inboundReq := &httpclient.Request{Headers: inboundHeaders}

	req := &llm.Request{
		Model:      "mistral-large-4-0",
		Stream:     lo.ToPtr(true),
		RawRequest: inboundReq,
		Metadata: map[string]string{
			"user_id": "user_secret_account__session_1234",
		},
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("Be concise.")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}},
		},
		Tools: []llm.Tool{{
			Type: "function",
			Function: llm.Function{
				Name:        "bash",
				Description: "Run shell command",
			},
		}},
	}

	httpReq, err := out.TransformRequest(ctx, req)
	require.NoError(t, err)

	// Merge inbound headers exactly as pipeline/simulator does.
	merged := httpclient.MergeInboundRequest(httpReq, inboundReq)

	assert.Equal(t, "https://api.mistral.ai/v1/chat/completions", merged.URL)
	assert.Equal(t, DefaultUserAgent, merged.Headers.Get("User-Agent"))
	assert.Equal(t, "text/event-stream", merged.Headers.Get("Accept"))
	require.NotNil(t, httpReq.SkipInboundHeaderFilter)
	assert.True(t, httpReq.SkipInboundHeaderFilter("User-Agent"))

	// Shared inbound headers must stay untouched so retries and failovers do not lose them.
	assert.Equal(t, "claude-cli/2.1.170", inboundReq.Headers.Get("User-Agent"))
	assert.Equal(t, "https://opencode.ai", inboundReq.Headers.Get("Http-Referer"))
	assert.Equal(t, "OpenCode", inboundReq.Headers.Get("X-Title"))
	assert.Equal(t, "js", inboundReq.Headers.Get("X-Stainless-Lang"))
	assert.Equal(t, "2023-06-01", inboundReq.Headers.Get("Anthropic-Version"))

	// Client fingerprint headers must be blocked during MergeInboundRequest.
	for _, h := range []string{"Http-Referer", "X-Title", "X-Stainless-Lang", "Anthropic-Version"} {
		assert.Empty(t, merged.Headers.Get(h), "%s must not leak to Mistral", h)
	}
	assert.Equal(t, "keep-me", merged.Headers.Get("X-Custom"))

	// X-Affinity and metadata.session_id must be the exact same canonical UUID.
	sessionID := merged.Headers.Get(AffinityHeader)
	_, err = uuid.Parse(sessionID)
	require.NoError(t, err)
	assert.Equal(t, sessionID, gjson.GetBytes(merged.Body, "metadata.session_id").String())
	assert.Equal(t, CallSource, gjson.GetBytes(merged.Body, "metadata.call_source").String())
	assert.Equal(t, CallTypeMain, gjson.GetBytes(merged.Body, "metadata.call_type").String())
	assert.Equal(t, HostKind, gjson.GetBytes(merged.Body, "metadata.host_kind").String())
	assert.Equal(t, DefaultVersion, gjson.GetBytes(merged.Body, "metadata.version").String())
	assert.Equal(t, AgentEntrypoint, gjson.GetBytes(merged.Body, "metadata.agent_entrypoint").String())
	assert.Equal(t, DefaultVersion, gjson.GetBytes(merged.Body, "metadata.agent_version").String())
	assert.Equal(t, ClientName, gjson.GetBytes(merged.Body, "metadata.client_name").String())
	assert.Equal(t, DefaultVersion, gjson.GetBytes(merged.Body, "metadata.client_version").String())
	assert.Equal(t, DefaultOS, gjson.GetBytes(merged.Body, "metadata.os").String())
	assert.Equal(t, DefaultArch, gjson.GetBytes(merged.Body, "metadata.arch").String())
	assert.Equal(t, DefaultOSVersion, gjson.GetBytes(merged.Body, "metadata.os_version").String())
	assert.Equal(t, DefaultTerminalEmulator, gjson.GetBytes(merged.Body, "metadata.terminal_emulator").String())
	_, err = uuid.Parse(gjson.GetBytes(merged.Body, "metadata.message_id").String())
	require.NoError(t, err)

	// Non-Vibe metadata keys must not leak.
	assert.False(t, gjson.GetBytes(merged.Body, "metadata.user_id").Exists())

	// System prompt must stay untouched (no fake Vibe system prompt injected).
	assert.Equal(t, "Be concise.", gjson.GetBytes(merged.Body, "messages.0.content").String())

	// Vibe defaults: parallel_tool_calls=true with tools; omitted temperature stays omitted.
	assert.True(t, gjson.GetBytes(merged.Body, "parallel_tool_calls").Bool())
	assert.False(t, gjson.GetBytes(merged.Body, "temperature").Exists())

	// PassThrough stays disabled for chat completions.
	assert.False(t, out.AllowPassThroughBody(ctx, req, httpReq))
	assert.False(t, out.AllowPassThroughResponse(ctx, req, httpReq))
}

func TestVibeOutbound_CallTypeAndStableMessageIDAcrossToolLoop(t *testing.T) {
	out := testVibeOutbound(t)
	ctx := shared.WithSessionID(t.Context(), "550e8400-e29b-41d4-a716-446655440000")

	firstTurn := &llm.Request{
		Model: "mistral-large-4-0",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("fix bug")}},
		},
	}
	followUp := &llm.Request{
		Model: "mistral-large-4-0",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("fix bug")}},
			{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{{
					ID:       "call_1",
					Type:     "function",
					Function: llm.FunctionCall{Name: "bash", Arguments: `{"cmd":"ls"}`},
				}},
			},
			{
				Role:       "tool",
				ToolCallID: lo.ToPtr("call_1"),
				Content:    llm.MessageContent{Content: lo.ToPtr("file.go")},
			},
		},
	}

	req1, err := out.TransformRequest(ctx, firstTurn)
	require.NoError(t, err)
	req2, err := out.TransformRequest(ctx, followUp)
	require.NoError(t, err)

	assert.Equal(t, "550e8400-e29b-41d4-a716-446655440000", req1.Headers.Get(AffinityHeader))
	assert.Equal(t, "550e8400-e29b-41d4-a716-446655440000", req2.Headers.Get(AffinityHeader))
	assert.Equal(t, CallTypeMain, gjson.GetBytes(req1.Body, "metadata.call_type").String())
	assert.Equal(t, CallTypeSecondary, gjson.GetBytes(req2.Body, "metadata.call_type").String())
	assert.Equal(
		t,
		gjson.GetBytes(req1.Body, "metadata.message_id").String(),
		gjson.GetBytes(req2.Body, "metadata.message_id").String(),
		"tool-loop follow-up should keep the same message_id for the active user turn",
	)
}

func TestVibeOutbound_DerivesStableConversationSessionWithoutExplicitHeaders(t *testing.T) {
	out := testVibeOutbound(t)
	longSystem := strings.Repeat("system-instruction-", 300) // > 4 KiB to ensure first user message is not starved

	turn1 := &llm.Request{
		Model: "mistral-large-4-0",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr(longSystem)}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("fix bug")}},
		},
	}
	turn2ToolLoop := &llm.Request{
		Model: "mistral-large-4-0",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr(longSystem)}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("fix bug")}},
			{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{{
					ID:       "call_1",
					Type:     "function",
					Function: llm.FunctionCall{Name: "bash", Arguments: `{"cmd":"ls"}`},
				}},
			},
			{
				Role:       "tool",
				ToolCallID: lo.ToPtr("call_1"),
				Content:    llm.MessageContent{Content: lo.ToPtr("main.go")},
			},
		},
	}
	turn3NextUser := &llm.Request{
		Model: "mistral-large-4-0",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr(longSystem)}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("fix bug")}},
			{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("fixed")}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("add tests")}},
		},
	}
	siblingConv := &llm.Request{
		Model: "mistral-large-4-0",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr(longSystem)}},
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("refactor cli")}},
		},
	}

	ctxA := shared.WithSessionScope(t.Context(), "api_key:1")
	ctxB := shared.WithSessionScope(t.Context(), "api_key:2")

	req1, err := out.TransformRequest(ctxA, turn1)
	require.NoError(t, err)
	req2, err := out.TransformRequest(ctxA, turn2ToolLoop)
	require.NoError(t, err)
	req3, err := out.TransformRequest(ctxA, turn3NextUser)
	require.NoError(t, err)
	reqSibling, err := out.TransformRequest(ctxA, siblingConv)
	require.NoError(t, err)
	reqOtherTenant, err := out.TransformRequest(ctxB, turn1)
	require.NoError(t, err)

	session1 := req1.Headers.Get(AffinityHeader)
	_, err = uuid.Parse(session1)
	require.NoError(t, err)
	assert.Equal(t, session1, gjson.GetBytes(req1.Body, "metadata.session_id").String())

	// Same conversation keeps identical X-Affinity and metadata.session_id across tool loops and later user turns.
	assert.Equal(t, session1, req2.Headers.Get(AffinityHeader))
	assert.Equal(t, session1, gjson.GetBytes(req2.Body, "metadata.session_id").String())
	assert.Equal(t, session1, req3.Headers.Get(AffinityHeader))
	assert.Equal(t, session1, gjson.GetBytes(req3.Body, "metadata.session_id").String())

	// Tool loop keeps message_id and marks secondary_call; new user turn updates message_id and marks main_call.
	assert.Equal(t, gjson.GetBytes(req1.Body, "metadata.message_id").String(), gjson.GetBytes(req2.Body, "metadata.message_id").String())
	assert.Equal(t, CallTypeSecondary, gjson.GetBytes(req2.Body, "metadata.call_type").String())
	assert.NotEqual(t, gjson.GetBytes(req1.Body, "metadata.message_id").String(), gjson.GetBytes(req3.Body, "metadata.message_id").String())
	assert.Equal(t, CallTypeMain, gjson.GetBytes(req3.Body, "metadata.call_type").String())

	// Sibling conversation under the same >4KiB system prompt gets a distinct session_id.
	assert.NotEqual(t, session1, reqSibling.Headers.Get(AffinityHeader))
	// Different session scopes with identical messages do not collide.
	assert.NotEqual(t, session1, reqOtherTenant.Headers.Get(AffinityHeader))

	// System-only request without a user message still falls back to a fresh random UUID.
	systemOnly := &llm.Request{
		Model: "mistral-large-4-0",
		Messages: []llm.Message{
			{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr("just system")}},
		},
	}
	sysReq1, err := out.TransformRequest(ctxA, systemOnly)
	require.NoError(t, err)
	sysReq2, err := out.TransformRequest(ctxA, systemOnly)
	require.NoError(t, err)
	_, err = uuid.Parse(sysReq1.Headers.Get(AffinityHeader))
	require.NoError(t, err)
	assert.NotEqual(t, sysReq1.Headers.Get(AffinityHeader), sysReq2.Headers.Get(AffinityHeader))
}

func TestVibeOutbound_PreservesNativeVibeCLIIdentity(t *testing.T) {
	out := testVibeOutbound(t)
	nativeSession := "11111111-2222-4333-8444-555555555555"
	nativeUA := "mistral-client-python/Mistral-Vibe/3.3.0"

	inboundReq := &httpclient.Request{
		Headers: http.Header{
			"User-Agent": []string{nativeUA},
			"X-Affinity": []string{nativeSession},
		},
	}
	req := &llm.Request{
		Model:       "mistral-vibe-cli-latest",
		Temperature: lo.ToPtr(0.3),
		RawRequest:  inboundReq,
		Metadata: map[string]string{
			"call_source":       "vibe_code",
			"call_type":         "model_probe",
			"version":           "3.3.0",
			"os":                "linux",
			"arch":              "x86_64",
			"terminal_emulator": "ghostty",
			"session_id":        nativeSession,
			"non_vibe":          "should-drop",
			"empty_key":         "",
		},
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("ping")}},
		},
	}

	httpReq, err := out.TransformRequest(t.Context(), req)
	require.NoError(t, err)

	assert.Equal(t, nativeUA, httpReq.Headers.Get("User-Agent"))
	assert.Equal(t, nativeUA, inboundReq.Headers.Get("User-Agent"))
	assert.Equal(t, nativeSession, httpReq.Headers.Get(AffinityHeader))
	assert.Equal(t, "model_probe", gjson.GetBytes(httpReq.Body, "metadata.call_type").String())
	assert.Equal(t, "3.3.0", gjson.GetBytes(httpReq.Body, "metadata.version").String())
	assert.Equal(t, "linux", gjson.GetBytes(httpReq.Body, "metadata.os").String())
	assert.Equal(t, "x86_64", gjson.GetBytes(httpReq.Body, "metadata.arch").String())
	assert.Equal(t, "ghostty", gjson.GetBytes(httpReq.Body, "metadata.terminal_emulator").String())
	assert.False(t, gjson.GetBytes(httpReq.Body, "metadata.non_vibe").Exists())
	assert.False(t, gjson.GetBytes(httpReq.Body, "metadata.empty_key").Exists())
	assert.InDelta(t, 0.3, gjson.GetBytes(httpReq.Body, "temperature").Float(), 1e-9)
}

func TestVibeOutbound_NativeVibeLocksCallSourceAndAlignsMessageIDWithFinalSession(t *testing.T) {
	out := testVibeOutbound(t)
	affinitySession := "11111111-2222-4333-8444-555555555555"
	metaSession := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"

	req := &llm.Request{
		Model: "mistral-vibe-cli-latest",
		RawRequest: &httpclient.Request{
			Headers: http.Header{
				"User-Agent": []string{"mistral-client-python/Mistral-Vibe/3.3.0"},
				"X-Affinity": []string{affinitySession},
			},
		},
		Metadata: map[string]string{
			"call_source": "custom_non_vibe",
			"session_id":  metaSession,
		},
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("ping")}},
		},
	}

	httpReq, err := out.TransformRequest(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, CallSource, gjson.GetBytes(httpReq.Body, "metadata.call_source").String())
	assert.Equal(t, metaSession, gjson.GetBytes(httpReq.Body, "metadata.session_id").String())
	assert.Equal(t, resolveMessageID(metaSession, req.Messages), gjson.GetBytes(httpReq.Body, "metadata.message_id").String())
}

func TestVibeOutbound_RetryPreservesSessionAndInboundHeaders(t *testing.T) {
	out := testVibeOutbound(t)

	inboundReq := &httpclient.Request{
		Headers: http.Header{
			"User-Agent":               []string{"claude-cli/2.1.170"},
			"X-Claude-Code-Session-Id": []string{"session-stable-across-retries"},
			"Anthropic-Beta":           []string{"interleaved-thinking-2025-05-14"},
			"X-Title":                  []string{"ClaudeCode"},
		},
	}
	req := &llm.Request{
		Model:      "mistral-large-4-0",
		RawRequest: inboundReq,
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("retry me")}},
		},
	}

	attempt1, err := out.TransformRequest(t.Context(), req)
	require.NoError(t, err)
	merged1 := httpclient.MergeInboundRequest(attempt1, inboundReq)

	attempt2, err := out.TransformRequest(t.Context(), req)
	require.NoError(t, err)
	merged2 := httpclient.MergeInboundRequest(attempt2, inboundReq)

	// Both attempts must derive the exact same session_id, X-Affinity and message_id.
	assert.Equal(t, canonicalSessionUUID("session-stable-across-retries"), merged1.Headers.Get(AffinityHeader))
	assert.Equal(t, merged1.Headers.Get(AffinityHeader), merged2.Headers.Get(AffinityHeader))
	assert.Equal(t, gjson.GetBytes(merged1.Body, "metadata.session_id").String(), gjson.GetBytes(merged2.Body, "metadata.session_id").String())
	assert.Equal(t, gjson.GetBytes(merged1.Body, "metadata.message_id").String(), gjson.GetBytes(merged2.Body, "metadata.message_id").String())

	// Inbound headers stay intact for failover to another channel.
	assert.Equal(t, "claude-cli/2.1.170", inboundReq.Headers.Get("User-Agent"))
	assert.Equal(t, "session-stable-across-retries", inboundReq.Headers.Get("X-Claude-Code-Session-Id"))
	assert.Equal(t, "interleaved-thinking-2025-05-14", inboundReq.Headers.Get("Anthropic-Beta"))
	assert.Empty(t, merged1.Headers.Get("Anthropic-Beta"))
	assert.Empty(t, merged2.Headers.Get("X-Title"))
}

func TestVibeResponsesOutbound_PopulatesAttributionAndDisablesBodyPassThrough(t *testing.T) {
	out, err := NewResponsesOutboundTransformerWithConfig(&responses.Config{
		BaseURL:        "https://api.mistral.ai/v1",
		APIKeyProvider: auth.NewStaticKeyProvider("sk-vibe-test"),
	})
	require.NoError(t, err)

	inboundReq := &httpclient.Request{
		Headers: http.Header{
			"User-Agent":    []string{"OpenCode/1.0"},
			"X-Title":       []string{"OpenCode"},
			"Session_id":    []string{"ses_resp_1"},
			"X-Custom-Keep": []string{"ok"},
		},
	}
	req := &llm.Request{
		Model:      "mistral-large-4-0",
		Stream:     lo.ToPtr(true),
		RawRequest: inboundReq,
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello responses")}},
		},
	}

	httpReq, err := out.TransformRequest(t.Context(), req)
	require.NoError(t, err)

	merged := httpclient.MergeInboundRequest(httpReq, inboundReq)
	assert.Equal(t, "https://api.mistral.ai/v1/responses", merged.URL)
	assert.Equal(t, DefaultUserAgent, merged.Headers.Get("User-Agent"))
	assert.Equal(t, canonicalSessionUUID("ses_resp_1"), merged.Headers.Get(AffinityHeader))
	assert.Equal(t, "text/event-stream", merged.Headers.Get("Accept"))
	assert.Empty(t, merged.Headers.Get("X-Title"))
	assert.Empty(t, merged.Headers.Get("Session_id"))
	assert.Equal(t, "ok", merged.Headers.Get("X-Custom-Keep"))

	assert.Equal(t, CallSource, gjson.GetBytes(merged.Body, "metadata.call_source").String())
	assert.Equal(t, canonicalSessionUUID("ses_resp_1"), gjson.GetBytes(merged.Body, "metadata.session_id").String())
	assert.False(t, gjson.GetBytes(merged.Body, "temperature").Exists())
	assert.False(t, out.AllowPassThroughBody(t.Context(), req, httpReq))
	assert.False(t, out.AllowPassThroughResponse(t.Context(), req, httpReq))

	// Inbound headers stay intact for retries/failovers.
	assert.Equal(t, "OpenCode/1.0", inboundReq.Headers.Get("User-Agent"))
	assert.Equal(t, "ses_resp_1", inboundReq.Headers.Get("Session_id"))
}

func TestVibeResponsesOutbound_AppliesMistralStatelessNormalization(t *testing.T) {
	out, err := NewResponsesOutboundTransformerWithConfig(&responses.Config{
		BaseURL:        "https://api.mistral.ai/v1",
		APIKeyProvider: auth.NewStaticKeyProvider("sk-vibe-test"),
	})
	require.NoError(t, err)

	req := &llm.Request{
		Model:              "mistral-large-4-0",
		Store:              lo.ToPtr(true),
		TopLogprobs:        lo.ToPtr(int64(2)),
		PreviousResponseID: lo.ToPtr("resp_prev_999"),
		TransformerMetadata: map[string]any{
			"truncation": "auto",
		},
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("check normalization")}},
		},
	}

	httpReq, err := out.TransformRequest(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, gjson.False, gjson.GetBytes(httpReq.Body, "store").Type)
	assert.False(t, gjson.GetBytes(httpReq.Body, "truncation").Exists())
	assert.False(t, gjson.GetBytes(httpReq.Body, "top_logprobs").Exists())
	assert.Equal(t, "resp_prev_999", gjson.GetBytes(httpReq.Body, "previous_response_id").String())
	assert.Equal(t, CallSource, gjson.GetBytes(httpReq.Body, "metadata.call_source").String())
	assert.Equal(t, DefaultUserAgent, httpReq.Headers.Get("User-Agent"))
	assert.NotEmpty(t, httpReq.Headers.Get(AffinityHeader))

	respErr := out.TransformError(t.Context(), &httpclient.Error{
		StatusCode: http.StatusPaymentRequired,
		Body:       []byte(`{"object":"error","message":"Vibe budget exhausted.","type":"billing_vibe_budget_exhausted","code":"2304"}`),
	})
	assert.Equal(t, http.StatusPaymentRequired, respErr.StatusCode)
	assert.Equal(t, "Vibe budget exhausted.", respErr.Detail.Message)

	_, err = out.TransformResponse(t.Context(), &httpclient.Response{
		StatusCode: http.StatusPaymentRequired,
		Body:       []byte(`{"object":"error","message":"Vibe budget exhausted.","type":"billing_vibe_budget_exhausted","code":"2304"}`),
	})
	var parsedErr *llm.ResponseError
	require.ErrorAs(t, err, &parsedErr)
	assert.Equal(t, http.StatusPaymentRequired, parsedErr.StatusCode)
	assert.Equal(t, "Vibe budget exhausted.", parsedErr.Detail.Message)
}

func TestVibeOutbound_NonChatProtocolsInjectVibeAttributionAndMistralAdapters(t *testing.T) {
	out, err := NewOutboundTransformer("https://api.mistral.ai/v1", "sk-vibe-test")
	require.NoError(t, err)

	t.Run("embeddings", func(t *testing.T) {
		req := &llm.Request{
			Model:       "codestral-embed",
			RequestType: llm.RequestTypeEmbedding,
			APIFormat:   llm.APIFormatOpenAIEmbedding,
			Embedding: &llm.EmbeddingRequest{
				Input:      llm.EmbeddingInput{String: "hello"},
				Dimensions: lo.ToPtr(128),
				User:       "should-strip",
			},
		}
		httpReq, err := out.TransformRequest(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, "https://api.mistral.ai/v1/embeddings", httpReq.URL)
		assert.Equal(t, int64(128), gjson.GetBytes(httpReq.Body, "output_dimension").Int())
		assert.False(t, gjson.GetBytes(httpReq.Body, "dimensions").Exists())
		assert.False(t, gjson.GetBytes(httpReq.Body, "user").Exists())
		assert.Equal(t, CallSource, gjson.GetBytes(httpReq.Body, "metadata.call_source").String())
		assert.Equal(t, CallTypeSecondary, gjson.GetBytes(httpReq.Body, "metadata.call_type").String())
		assert.Equal(t, DefaultUserAgent, httpReq.Headers.Get("User-Agent"))
		assert.NotEmpty(t, httpReq.Headers.Get(AffinityHeader))
		assert.False(t, out.AllowPassThroughBody(t.Context(), req, httpReq))
	})

	t.Run("moderations", func(t *testing.T) {
		req := &llm.Request{
			Model:       "mistral-moderation-latest",
			RequestType: llm.RequestTypeModeration,
			APIFormat:   llm.APIFormatOpenAIModeration,
			Moderation: &llm.ModerationRequest{
				Input: llm.ModerationInput{String: "hello"},
			},
		}
		httpReq, err := out.TransformRequest(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, "https://api.mistral.ai/v1/moderations", httpReq.URL)
		assert.Equal(t, CallSource, gjson.GetBytes(httpReq.Body, "metadata.call_source").String())
		assert.Equal(t, CallTypeSecondary, gjson.GetBytes(httpReq.Body, "metadata.call_type").String())
		assert.Equal(t, DefaultUserAgent, httpReq.Headers.Get("User-Agent"))
		assert.False(t, out.AllowPassThroughBody(t.Context(), req, httpReq))
	})

	t.Run("audio speech", func(t *testing.T) {
		req := &llm.Request{
			Model:       "voxtral-mini-tts-latest",
			RequestType: llm.RequestTypeSpeech,
			APIFormat:   llm.APIFormatOpenAISpeech,
			Stream:      lo.ToPtr(false),
			Speech: &llm.SpeechRequest{
				Input:          "hi",
				Voice:          "gb_jane_neutral",
				ResponseFormat: "mp3",
				Speed:          lo.ToPtr(1.5),
			},
		}
		httpReq, err := out.TransformRequest(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, "https://api.mistral.ai/v1/audio/speech", httpReq.URL)
		assert.Equal(t, "gb_jane_neutral", gjson.GetBytes(httpReq.Body, "voice_id").String())
		assert.False(t, gjson.GetBytes(httpReq.Body, "speed").Exists())
		assert.Equal(t, CallSource, gjson.GetBytes(httpReq.Body, "metadata.call_source").String())
		assert.Equal(t, CallTypeSecondary, gjson.GetBytes(httpReq.Body, "metadata.call_type").String())
		assert.Equal(t, DefaultUserAgent, httpReq.Headers.Get("User-Agent"))
		assert.NotEmpty(t, httpReq.Headers.Get(AffinityHeader))
		assert.False(t, out.AllowPassThroughBody(t.Context(), req, httpReq))
	})
}
