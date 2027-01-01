//nolint:exhaustruct_v5 // Test fixtures intentionally set only fields relevant to each scenario.
package orchestrator

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/mistral"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func TestApplyTransformOptions_ReplaceDeveloperRoleWithSystem(t *testing.T) {
	developerContent := "dev"
	userContent := "hi"
	req := &llm.Request{
		Model: "test-model",
		Messages: []llm.Message{
			{Role: "developer", Content: llm.MessageContent{Content: &developerContent}},
			{Role: "user", Content: llm.MessageContent{Content: &userContent}},
		},
	}

	settings := &objects.ChannelSettings{
		TransformOptions: objects.TransformOptions{
			ReplaceDeveloperRoleWithSystem: true,
		},
	}

	result := applyTransformOptions(req, settings)

	require.NotSame(t, req, result)
	require.Equal(t, "system", result.Messages[0].Role)
	require.Equal(t, "user", result.Messages[1].Role)
}

func TestApplyTransformOptions_KeepDeveloperRoleWhenDisabled(t *testing.T) {
	developerContent := "dev"
	req := &llm.Request{
		Model: "test-model",
		Messages: []llm.Message{
			{Role: "developer", Content: llm.MessageContent{Content: &developerContent}},
		},
	}

	settings := &objects.ChannelSettings{
		TransformOptions: objects.TransformOptions{
			ReplaceDeveloperRoleWithSystem: false,
		},
	}

	result := applyTransformOptions(req, settings)

	require.Same(t, req, result)
	require.Equal(t, "developer", result.Messages[0].Role)
}

func TestApplyTransformOptions_NilSettings(t *testing.T) {
	req := &llm.Request{Model: "test-model"}

	result := applyTransformOptions(req, nil)

	require.Same(t, req, result)
}

func TestApplyTransformOptions_ForceArrayInstructions(t *testing.T) {
	req := &llm.Request{Model: "test-model"}

	settings := &objects.ChannelSettings{
		TransformOptions: objects.TransformOptions{
			ForceArrayInstructions: true,
		},
	}

	result := applyTransformOptions(req, settings)

	require.NotSame(t, req, result)
	require.Equal(t, lo.ToPtr(true), result.TransformOptions.ArrayInstructions)
}

func TestApplyTransformOptions_ForceArrayInputs(t *testing.T) {
	req := &llm.Request{Model: "test-model"}

	settings := &objects.ChannelSettings{
		TransformOptions: objects.TransformOptions{
			ForceArrayInputs: true,
		},
	}

	result := applyTransformOptions(req, settings)

	require.NotSame(t, req, result)
	require.Equal(t, lo.ToPtr(true), result.TransformOptions.ArrayInputs)
}

func TestApplyModelDefaultMaxTokens(t *testing.T) {
	candidate := &ChannelModelsCandidate{DefaultMaxTokens: 131072}

	t.Run("sets default for anthropic when client omitted an output cap", func(t *testing.T) {
		req := &llm.Request{Model: "glm-5.3"}

		result := applyModelDefaultMaxTokens(req, candidate, llm.APIFormatAnthropicMessage)

		require.NotSame(t, req, result)
		require.Equal(t, lo.ToPtr(int64(131072)), result.TransformOptions.DefaultMaxTokens)
		require.Nil(t, req.TransformOptions.DefaultMaxTokens)
	})

	t.Run("does not apply to openai outbound", func(t *testing.T) {
		req := &llm.Request{Model: "glm-5.3"}

		result := applyModelDefaultMaxTokens(req, candidate, llm.APIFormatOpenAIChatCompletion)

		require.Same(t, req, result)
		require.Nil(t, result.TransformOptions.DefaultMaxTokens)
	})

	t.Run("keeps client max_tokens", func(t *testing.T) {
		req := &llm.Request{Model: "glm-5.3", MaxTokens: lo.ToPtr(int64(1024))}

		result := applyModelDefaultMaxTokens(req, candidate, llm.APIFormatAnthropicMessage)

		require.Same(t, req, result)
		require.Nil(t, result.TransformOptions.DefaultMaxTokens)
	})

	t.Run("keeps client max_completion_tokens", func(t *testing.T) {
		req := &llm.Request{Model: "glm-5.3", MaxCompletionTokens: lo.ToPtr(int64(2048))}

		result := applyModelDefaultMaxTokens(req, candidate, llm.APIFormatAnthropicMessage)

		require.Same(t, req, result)
	})

	t.Run("skips missing or non-positive model limit", func(t *testing.T) {
		req := &llm.Request{Model: "glm-5.3"}

		require.Same(t, req, applyModelDefaultMaxTokens(req, nil, llm.APIFormatAnthropicMessage))
		require.Same(t, req, applyModelDefaultMaxTokens(req, &ChannelModelsCandidate{}, llm.APIFormatAnthropicMessage))
	})
}

func TestApplyReasoningEffortMapping(t *testing.T) {
	settings := &objects.ChannelSettings{TransformOptions: objects.TransformOptions{
		ReasoningEffortMapping: []llm.ReasoningEffortMapping{
			{From: "xhigh", To: "max"},
			{From: "max", To: "high"},
		},
	}}

	t.Run("maps the unified request effort", func(t *testing.T) {
		req := &llm.Request{Model: "test-model", ReasoningEffort: "xhigh"}

		result := applyReasoningEffortMapping(req, settings)

		require.NotSame(t, req, result)
		require.Equal(t, "max", result.ReasoningEffort)
	})

	t.Run("first matching entry wins", func(t *testing.T) {
		req := &llm.Request{Model: "test-model", ReasoningEffort: "max"}

		result := applyReasoningEffortMapping(req, settings)

		require.Equal(t, "high", result.ReasoningEffort)
	})

	t.Run("unmapped effort keeps the same request", func(t *testing.T) {
		req := &llm.Request{Model: "test-model", ReasoningEffort: "low"}

		result := applyReasoningEffortMapping(req, settings)

		require.Same(t, req, result)
	})

	t.Run("empty effort keeps the same request", func(t *testing.T) {
		req := &llm.Request{Model: "test-model"}

		result := applyReasoningEffortMapping(req, settings)

		require.Same(t, req, result)
	})

	t.Run("empty mapping keeps the original request", func(t *testing.T) {
		req := &llm.Request{Model: "test-model", ReasoningEffort: "xhigh"}

		result := applyReasoningEffortMapping(req, &objects.ChannelSettings{})

		require.Same(t, req, result)
	})

	t.Run("nil settings keeps the original request", func(t *testing.T) {
		req := &llm.Request{Model: "test-model", ReasoningEffort: "xhigh"}

		result := applyReasoningEffortMapping(req, nil)

		require.Same(t, req, result)
	})

	t.Run("syncs the anthropic output_config effort metadata", func(t *testing.T) {
		req := &llm.Request{
			Model:           "test-model",
			ReasoningEffort: "max",
			TransformerMetadata: map[string]any{
				anthropic.TransformerMetadataKeyOutputConfigEffort: "max",
				anthropic.TransformerMetadataKeyThinkingType:       "adaptive",
			},
		}

		result := applyReasoningEffortMapping(req, settings)

		require.Equal(t, "high", result.ReasoningEffort)
		// The outbound transformer rebuilds output_config.effort from this marker;
		// keeping the original "max" would bypass the mapping entirely.
		require.Equal(t, "high", result.TransformerMetadata[anthropic.TransformerMetadataKeyOutputConfigEffort])
		require.Equal(t, "adaptive", result.TransformerMetadata[anthropic.TransformerMetadataKeyThinkingType])
	})

	t.Run("maps the native effort of between_tools and keeps the unified effort at none", func(t *testing.T) {
		req := &llm.Request{
			Model:           "test-model",
			ReasoningEffort: llm.ReasoningEffortNone,
			TransformerMetadata: map[string]any{
				anthropic.TransformerMetadataKeyOutputConfigEffort: "max",
				anthropic.TransformerMetadataKeyThinkingType:       "between_tools",
			},
		}

		result := applyReasoningEffortMapping(req, settings)

		require.NotSame(t, req, result)
		require.Equal(t, llm.ReasoningEffortNone, result.ReasoningEffort)
		require.Equal(t, "high", result.TransformerMetadata[anthropic.TransformerMetadataKeyOutputConfigEffort])
		require.Equal(t, "max", req.TransformerMetadata[anthropic.TransformerMetadataKeyOutputConfigEffort])
	})

	t.Run("mapping does not mutate the original request metadata", func(t *testing.T) {
		metadata := map[string]any{
			anthropic.TransformerMetadataKeyOutputConfigEffort: "max",
		}
		req := &llm.Request{
			Model:               "test-model",
			ReasoningEffort:     "max",
			TransformerMetadata: metadata,
		}

		result := applyReasoningEffortMapping(req, settings)

		require.Equal(t, "high", result.ReasoningEffort)
		require.Equal(t, "high", result.TransformerMetadata[anthropic.TransformerMetadataKeyOutputConfigEffort])
		// The shallow request copy shares the map with the original request; the
		// sync must clone before writing.
		require.Equal(t, "max", req.TransformerMetadata[anthropic.TransformerMetadataKeyOutputConfigEffort])
	})

	t.Run("no anthropic metadata marker keeps metadata untouched", func(t *testing.T) {
		req := &llm.Request{Model: "test-model", ReasoningEffort: "xhigh"}

		result := applyReasoningEffortMapping(req, settings)

		require.Equal(t, "max", result.ReasoningEffort)
		require.Nil(t, result.TransformerMetadata)
	})
}

func TestReplaceDeveloperRoleWithSystem(t *testing.T) {
	tests := []struct {
		name     string
		messages []llm.Message
		expected []string
	}{
		{
			name:     "empty messages",
			messages: []llm.Message{},
			expected: []string{},
		},
		{
			name: "developer role replaced",
			messages: []llm.Message{
				{Role: "developer"},
				{Role: "user"},
			},
			expected: []string{"system", "user"},
		},
		{
			name: "Developer case insensitive",
			messages: []llm.Message{
				{Role: "Developer"},
				{Role: "DEVELOPER"},
			},
			expected: []string{"system", "system"},
		},
		{
			name: "no developer role",
			messages: []llm.Message{
				{Role: "system"},
				{Role: "user"},
			},
			expected: []string{"system", "user"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := replaceDeveloperRoleWithSystem(tt.messages)
			for i, role := range tt.expected {
				require.Equal(t, role, result[i].Role)
			}
		})
	}
}

func TestApplyTransformOptions_ForceArrayStop(t *testing.T) {
	stop := "</block>"
	req := &llm.Request{
		Model: "test-model",
		Stop:  &llm.Stop{Stop: &stop},
	}

	settings := &objects.ChannelSettings{
		TransformOptions: objects.TransformOptions{
			ForceArrayStop: true,
		},
	}

	result := applyTransformOptions(req, settings)

	require.NotSame(t, req, result)
	require.Nil(t, result.Stop.Stop)
	require.Equal(t, []string{"</block>"}, result.Stop.MultipleStop)
	// The original request must stay untouched: the Stop pointer is replaced on
	// the shallow copy, never mutated in place.
	require.Equal(t, "</block>", *req.Stop.Stop)
}

func TestApplyTransformOptions_ForceArrayStopDisabled(t *testing.T) {
	stop := "</block>"
	req := &llm.Request{
		Model: "test-model",
		Stop:  &llm.Stop{Stop: &stop},
	}

	settings := &objects.ChannelSettings{
		TransformOptions: objects.TransformOptions{
			ForceArrayStop: false,
		},
	}

	result := applyTransformOptions(req, settings)

	require.Same(t, req, result)
	require.Equal(t, "</block>", *result.Stop.Stop)
	require.Empty(t, result.Stop.MultipleStop)
}

func TestApplyTransformOptions_ForceArrayStopCompletion(t *testing.T) {
	stop := "</block>"
	req := &llm.Request{
		Model: "test-model",
		Completion: &llm.CompletionRequest{
			Stop: &llm.Stop{Stop: &stop},
		},
	}

	settings := &objects.ChannelSettings{
		TransformOptions: objects.TransformOptions{
			ForceArrayStop: true,
		},
	}

	result := applyTransformOptions(req, settings)

	require.NotSame(t, req, result)
	require.NotSame(t, req.Completion, result.Completion)
	require.Nil(t, result.Completion.Stop.Stop)
	require.Equal(t, []string{"</block>"}, result.Completion.Stop.MultipleStop)
	// The original completion request must stay untouched.
	require.Equal(t, "</block>", *req.Completion.Stop.Stop)
}

func makeScreenshotLoopMessages(turns int) []llm.Message {
	msgs := make([]llm.Message, 0, turns*2)
	for i := 1; i <= turns; i++ {
		if i > 1 {
			msgs = append(msgs, llm.Message{
				Role:    "assistant",
				Content: llm.MessageContent{Content: lo.ToPtr("ok")},
			})
		}
		role := "user"
		var toolCallID *string
		var name *string
		if i > 1 && i%2 == 0 {
			role = "tool"
			toolCallID = lo.ToPtr("call_1")
			name = lo.ToPtr("screenshot")
		}
		msgs = append(msgs, llm.Message{
			Role:       role,
			ToolCallID: toolCallID,
			Name:       name,
			Content: llm.MessageContent{
				MultipleContent: []llm.MessageContentPart{
					{Type: "text", Text: lo.ToPtr("step")},
					{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/img-" + string(rune('0'+i)) + ".png"}},
				},
			},
		})
	}
	return msgs
}

func collectPruneStats(messages []llm.Message) (keptURLs []string, placeholders int) {
	for _, msg := range messages {
		for _, part := range msg.Content.MultipleContent {
			switch part.Type {
			case "image_url":
				if part.ImageURL != nil {
					keptURLs = append(keptURLs, part.ImageURL.URL)
				}
			case "text":
				if lo.FromPtr(part.Text) == prunedImagePlaceholderText {
					placeholders++
				}
			}
		}
	}
	return keptURLs, placeholders
}

func TestApplyTransformOptions_ImagePruning(t *testing.T) {
	t.Run("no-op when MaxImages is unset or total images within limit", func(t *testing.T) {
		req := &llm.Request{Model: "gpt-4o", Messages: makeScreenshotLoopMessages(4)}

		res1, pruned1 := applyTransformOptionsWithStatus(req, &objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{ImagePruneBatchSize: lo.ToPtr(5)},
		})
		require.Same(t, req, res1)
		require.False(t, pruned1)

		res2, pruned2 := applyTransformOptionsWithStatus(req, &objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{MaxImages: lo.ToPtr(4)},
		})
		require.Same(t, req, res2)
		require.False(t, pruned2)
	})

	t.Run("sliding window prunes oldest user and tool images without mutating original and preserves CacheControl", func(t *testing.T) {
		msgs := makeScreenshotLoopMessages(5)
		cc := &llm.CacheControl{Type: "ephemeral"}
		msgs[0].Content.MultipleContent[1].CacheControl = cc
		req := &llm.Request{Model: "claude-sonnet-4-5", Messages: msgs}

		res, pruned := applyTransformOptionsWithStatus(req, &objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{
				MaxImages:           lo.ToPtr(3),
				ImagePruneBatchSize: lo.ToPtr(1),
			},
		})
		require.True(t, pruned)
		require.NotSame(t, req, res)

		kept, placeholders := collectPruneStats(res.Messages)
		require.Equal(t, []string{
			"https://example.com/img-3.png",
			"https://example.com/img-4.png",
			"https://example.com/img-5.png",
		}, kept)
		require.Equal(t, 2, placeholders)
		require.Equal(t, cc, res.Messages[0].Content.MultipleContent[1].CacheControl)

		// Original request messages must remain untouched for multi-channel retries.
		origKept, origPlaceholders := collectPruneStats(req.Messages)
		require.Len(t, origKept, 5)
		require.Zero(t, origPlaceholders)
	})

	t.Run("unset batch size defaults to max(1, maxImages/4)", func(t *testing.T) {
		require.Equal(t, 1, defaultImagePruneBatchSize(3))
		require.Equal(t, 2, defaultImagePruneBatchSize(8))
		require.Equal(t, 5, defaultImagePruneBatchSize(20))

		// MaxImages=8 with nil ImagePruneBatchSize -> auto batch size 2:
		// 9 images (excess=1) drops 2 oldest historical images, leaving 7.
		req := &llm.Request{Model: "mistral-small-2603", Messages: makeScreenshotLoopMessages(9)}
		res, pruned := applyTransformOptionsWithStatus(req, &objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{MaxImages: lo.ToPtr(8)},
		})
		require.True(t, pruned)
		kept, placeholders := collectPruneStats(res.Messages)
		require.Len(t, kept, 7)
		require.Equal(t, 2, placeholders)

		// Explicit batch size 1 overrides auto batching and drops only 1 image.
		resSingle, prunedSingle := applyTransformOptionsWithStatus(req, &objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{
				MaxImages:           lo.ToPtr(8),
				ImagePruneBatchSize: lo.ToPtr(1),
			},
		})
		require.True(t, prunedSingle)
		keptSingle, phSingle := collectPruneStats(resSingle.Messages)
		require.Len(t, keptSingle, 8)
		require.Equal(t, 1, phSingle)
	})

	t.Run("quantized batch size preserves prefix verbatim across consecutive image turns", func(t *testing.T) {
		settings := &objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{
				MaxImages:           lo.ToPtr(5),
				ImagePruneBatchSize: lo.ToPtr(2),
			},
		}

		res5, pruned5 := applyTransformOptionsWithStatus(&llm.Request{Model: "mistral-small-2603", Messages: makeScreenshotLoopMessages(5)}, settings)
		require.False(t, pruned5)
		kept5, ph5 := collectPruneStats(res5.Messages)
		require.Len(t, kept5, 5)
		require.Zero(t, ph5)

		res6, pruned6 := applyTransformOptionsWithStatus(&llm.Request{Model: "mistral-small-2603", Messages: makeScreenshotLoopMessages(6)}, settings)
		require.True(t, pruned6)
		kept6, ph6 := collectPruneStats(res6.Messages)
		require.Equal(t, []string{
			"https://example.com/img-3.png",
			"https://example.com/img-4.png",
			"https://example.com/img-5.png",
			"https://example.com/img-6.png",
		}, kept6)
		require.Equal(t, 2, ph6)

		res7, pruned7 := applyTransformOptionsWithStatus(&llm.Request{Model: "mistral-small-2603", Messages: makeScreenshotLoopMessages(7)}, settings)
		require.True(t, pruned7)
		kept7, ph7 := collectPruneStats(res7.Messages)
		require.Equal(t, []string{
			"https://example.com/img-3.png",
			"https://example.com/img-4.png",
			"https://example.com/img-5.png",
			"https://example.com/img-6.png",
			"https://example.com/img-7.png",
		}, kept7)
		require.Equal(t, 2, ph7)
		// Every message from turn 6 matches turn 7 verbatim (prompt-cache prefix stability).
		b6, err := json.Marshal(res6.Messages)
		require.NoError(t, err)
		b7, err := json.Marshal(res7.Messages[:len(res6.Messages)])
		require.NoError(t, err)
		require.JSONEq(t, string(b6), string(b7))

		res8, pruned8 := applyTransformOptionsWithStatus(&llm.Request{Model: "mistral-small-2603", Messages: makeScreenshotLoopMessages(8)}, settings)
		require.True(t, pruned8)
		kept8, ph8 := collectPruneStats(res8.Messages)
		require.Equal(t, []string{
			"https://example.com/img-5.png",
			"https://example.com/img-6.png",
			"https://example.com/img-7.png",
			"https://example.com/img-8.png",
		}, kept8)
		require.Equal(t, 4, ph8)
	})

	t.Run("protects current turn when single turn exceeds MaxImages and clamps batch drop to historical count", func(t *testing.T) {
		curParts := make([]llm.MessageContentPart, 4)
		for i := range curParts {
			curParts[i] = llm.MessageContentPart{
				Type:     "image_url",
				ImageURL: &llm.ImageURL{URL: "https://example.com/cur-" + string(rune('1'+i)) + ".png"},
			}
		}

		// Single-turn > MaxImages: untouched.
		singleReq := &llm.Request{
			Model:    "mistral-small-2603",
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{MultipleContent: curParts}}},
		}
		singleRes, singlePruned := applyTransformOptionsWithStatus(singleReq, &objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{MaxImages: lo.ToPtr(3)},
		})
		require.False(t, singlePruned)
		require.Same(t, singleReq, singleRes)

		// 2 historical + 4 current with MaxImages=5, batch=4 -> clamps drop to 2 so all 4 current images survive.
		mixedReq := &llm.Request{
			Model: "mistral-small-2603",
			Messages: []llm.Message{
				{Role: "user", Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{
					{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/old-1.png"}},
					{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/old-2.png"}},
				}}},
				{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("noted")}},
				{Role: "user", Content: llm.MessageContent{MultipleContent: curParts}},
			},
		}
		mixedRes, mixedPruned := applyTransformOptionsWithStatus(mixedReq, &objects.ChannelSettings{
			TransformOptions: objects.TransformOptions{MaxImages: lo.ToPtr(5), ImagePruneBatchSize: lo.ToPtr(4)},
		})
		require.True(t, mixedPruned)
		kept, ph := collectPruneStats(mixedRes.Messages)
		require.Equal(t, []string{
			"https://example.com/cur-1.png",
			"https://example.com/cur-2.png",
			"https://example.com/cur-3.png",
			"https://example.com/cur-4.png",
		}, kept)
		require.Equal(t, 2, ph)
	})

	t.Run("works end-to-end across Mistral and OpenAI channels and skips body pass-through when pruned", func(t *testing.T) {
		settings := &objects.ChannelSettings{
			PassThroughBody: lo.ToPtr(true),
			TransformOptions: objects.TransformOptions{
				MaxImages:           lo.ToPtr(2),
				ImagePruneBatchSize: lo.ToPtr(2),
			},
		}
		input := &llm.Request{
			Model:     "mistral-small-2603",
			APIFormat: llm.APIFormatOpenAIChatCompletion,
			RawRequest: &httpclient.Request{
				APIFormat: string(llm.APIFormatOpenAIChatCompletion),
				Body:      []byte(`{"model":"mistral-small-2603","messages":[{"role":"user","content":[{"type":"image_url","image_url":"https://example.com/1.png"},{"type":"image_url","image_url":{"url":"https://example.com/2.png"}}]},{"role":"assistant","content":"ok"},{"role":"user","content":[{"type":"image_url","image_url":"https://example.com/3.png"}]}]}`),
			},
			Messages: []llm.Message{
				{Role: "user", Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{
					{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/1.png"}},
					{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/2.png"}},
				}}},
				{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("ok")}},
				{Role: "user", Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{
					{Type: "image_url", ImageURL: &llm.ImageURL{URL: "https://example.com/3.png"}},
				}}},
			},
		}

		prunedReq, pruned := applyTransformOptionsWithStatus(input, settings)
		require.True(t, pruned)

		// Mistral outbound preserves string image_url shape on kept image 3.
		mistralOut, err := mistral.NewOutboundTransformer("https://api.mistral.ai/v1", "sk-test")
		require.NoError(t, err)
		mistralHTTP, err := mistralOut.TransformRequest(t.Context(), prunedReq)
		require.NoError(t, err)
		require.Equal(t, "text", gjson.GetBytes(mistralHTTP.Body, "messages.0.content.0.type").String())
		require.Equal(t, "text", gjson.GetBytes(mistralHTTP.Body, "messages.0.content.1.type").String())
		require.Equal(t, gjson.String, gjson.GetBytes(mistralHTTP.Body, "messages.2.content.0.image_url").Type)
		require.Equal(t, "https://example.com/3.png", gjson.GetBytes(mistralHTTP.Body, "messages.2.content.0.image_url").String())

		// OpenAI outbound with PassThroughBody=true must keep pruned body when SkipRequestBodyPassThrough is set.
		openaiOut, err := openai.NewOutboundTransformer("https://api.openai.com/v1", "sk-test")
		require.NoError(t, err)
		openaiHTTP, err := openaiOut.TransformRequest(t.Context(), prunedReq)
		require.NoError(t, err)
		state := &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{
				Channel: &biz.Channel{
					Channel: &ent.Channel{ID: 1, Name: "openai", Settings: settings},
				},
			},
			LlmRequest:                 prunedReq,
			SkipRequestBodyPassThrough: pruned,
		}
		outbound := &PersistentOutboundTransformer{wrapped: openaiOut, state: state}
		finalReq, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(context.Background(), openaiHTTP)
		require.NoError(t, err)
		require.False(t, state.PassThroughApplied)
		require.Equal(t, "text", gjson.GetBytes(finalReq.Body, "messages.0.content.0.type").String())
		require.Equal(t, "text", gjson.GetBytes(finalReq.Body, "messages.0.content.1.type").String())
		require.Equal(t, "image_url", gjson.GetBytes(finalReq.Body, "messages.2.content.0.type").String())
	})
}

func TestPruneHistoricalImages_ResponsesContinuationWire(t *testing.T) {
	frames := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		frames <- body
		w.Header().Set("Content-Type", "application/json")
		_, err = w.Write([]byte(`{"id":"resp_next","object":"response","status":"completed","model":"mistral-small-2603","output":[]}`))
		if err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)

	ctx := shared.WithResponsesAttempt(shared.WithSessionScope(t.Context(), "api_key:1:project:1"), &shared.ResponsesAttempt{})
	store := newResponsesSessionStore()
	turn1 := []byte(`{"model":"mistral-small-2603","input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.com/1.png"},{"type":"input_image","image_url":"https://example.com/2.png"}]}]}`)
	store.record(ctx, turn1, []byte(`{"id":"resp_prev","status":"completed","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"seen"}]}]}`))

	outbound, err := mistral.NewResponsesOutboundTransformerWithConfig(&responses.Config{
		BaseURL:        server.URL,
		APIKeyProvider: auth.NewStaticKeyProvider("sk-test"),
	})
	require.NoError(t, err)

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "mistral-responses",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
				TransformOptions: objects.TransformOptions{
					MaxImages:           lo.ToPtr(2),
					ImagePruneBatchSize: lo.ToPtr(2),
				},
			},
		},
		Outbound: outbound,
	}
	candidate := &ChannelModelsCandidate{
		Channel:   channel,
		APIFormat: llm.APIFormatOpenAIResponse.String(),
		Models:    []biz.ChannelModelEntry{{RequestModel: "mistral-small-2603", ActualModel: "mistral-small-2603"}},
	}

	turn2 := []byte(`{"model":"mistral-small-2603","previous_response_id":"resp_prev","input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.com/3.png"}]}]}`)
	state := &PersistenceState{
		ChannelModelsCandidates: []*ChannelModelsCandidate{candidate},
		ResponsesContinuation:   newResponsesContinuation(store, turn2),
	}
	inbound, persistent := NewPersistentTransformers(state, responses.NewInboundTransformer())
	pipe := pipeline.NewFactory(httpclient.NewHttpClientWithClient(server.Client())).Pipeline(
		inbound,
		persistent,
		pipeline.WithRetry(2, 2, 0),
		pipeline.WithMiddlewares(
			applyPassThroughRequestBody(persistent, nil),
			applyResponsesTransportRequestBody(persistent),
			applyResponsesContinuationBody(persistent),
			verifyResponsesAttempt(persistent),
			finalizeTransportRequest(persistent),
			captureResponsesProvider(persistent),
		),
	)

	_, err = pipe.Process(ctx, &httpclient.Request{
		APIFormat: llm.APIFormatOpenAIResponse.String(),
		Body:      turn2,
		JSONBody:  turn2,
		Headers:   make(http.Header),
	})
	require.NoError(t, err)

	sent := <-frames
	require.False(t, gjson.GetBytes(sent, "previous_response_id").Exists())
	require.NotContains(t, string(sent), "https://example.com/1.png")
	require.NotContains(t, string(sent), "https://example.com/2.png")
	require.Contains(t, string(sent), "https://example.com/3.png")
	require.Contains(t, string(sent), prunedImagePlaceholderText)
}
