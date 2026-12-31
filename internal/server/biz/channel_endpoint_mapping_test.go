package biz

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
)

func TestDefaultEndpointsForChannelType_UseLLMAPIFormatValues(t *testing.T) {
	tests := []struct {
		name     string
		typ      channel.Type
		expected []string
	}{
		{
			name: "openai defaults to chat completions",
			typ:  channel.TypeOpenai,
			expected: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
				llm.APIFormatOpenAIEmbedding.String(),
				llm.APIFormatOpenAIImageGeneration.String(),
				llm.APIFormatOpenAIImageEdit.String(),
				llm.APIFormatOpenAIImageVariation.String(),
				llm.APIFormatOpenAIVideo.String(),
				llm.APIFormatOpenAIModeration.String(),
				llm.APIFormatOpenAISpeech.String(),
				llm.APIFormatOpenAITranscription.String(),
				llm.APIFormatOpenAITranslation.String(),
			},
		},
		{
			name: "atlascloud keeps openai-compatible built-in endpoints",
			typ:  channel.TypeAtlascloud,
			expected: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
				llm.APIFormatOpenAIEmbedding.String(),
				llm.APIFormatOpenAIImageGeneration.String(),
				llm.APIFormatOpenAIImageEdit.String(),
				llm.APIFormatOpenAIImageVariation.String(),
				llm.APIFormatOpenAIVideo.String(),
				llm.APIFormatOpenAIModeration.String(),
			},
		},
		{
			name: "qiniu exposes openai chat completions",
			typ:  channel.TypeQiniu,
			expected: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
			},
		},
		{
			name: "qiniu anthropic exposes anthropic messages",
			typ:  channel.TypeQiniuAnthropic,
			expected: []string{
				llm.APIFormatAnthropicMessage.String(),
			},
		},
		{
			name: "vercel keeps openai-compatible built-in endpoints for compatibility",
			typ:  channel.TypeVercel,
			expected: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
				llm.APIFormatOpenAIEmbedding.String(),
				llm.APIFormatOpenAIImageGeneration.String(),
				llm.APIFormatOpenAIImageEdit.String(),
				llm.APIFormatOpenAIImageVariation.String(),
				llm.APIFormatOpenAIVideo.String(),
				llm.APIFormatOpenAIModeration.String(),
			},
		},
		{
			name: "github models keeps openai-compatible built-in endpoints for compatibility",
			typ:  channel.TypeGithub,
			expected: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
				llm.APIFormatOpenAIEmbedding.String(),
				llm.APIFormatOpenAIImageGeneration.String(),
				llm.APIFormatOpenAIImageEdit.String(),
				llm.APIFormatOpenAIImageVariation.String(),
				llm.APIFormatOpenAIVideo.String(),
				llm.APIFormatOpenAIModeration.String(),
			},
		},
		{
			name:     "cline exposes chat only",
			typ:      channel.TypeCline,
			expected: []string{llm.APIFormatOpenAIChatCompletion.String()},
		},
		{
			name: "mistral studio exposes verified openai protocols",
			typ:  channel.TypeMistralStudio,
			expected: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
				llm.APIFormatOpenAIResponse.String(),
				llm.APIFormatOpenAIEmbedding.String(),
				llm.APIFormatOpenAIModeration.String(),
				llm.APIFormatOpenAISpeech.String(),
			},
		},
		{
			name:     "mistral vibe exposes chat only",
			typ:      channel.TypeMistralVibe,
			expected: []string{llm.APIFormatOpenAIChatCompletion.String()},
		},
		{
			name: "minimax exposes chat and image generation",
			typ:  channel.TypeMinimax,
			expected: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
				llm.APIFormatOpenAIImageGeneration.String(),
			},
		},
		{
			name:     "xiaomi exposes chat only",
			typ:      channel.TypeXiaomi,
			expected: []string{llm.APIFormatOpenAIChatCompletion.String()},
		},
		{
			name:     "nanogpt responses defaults to responses only",
			typ:      channel.TypeNanogptResponses,
			expected: []string{llm.APIFormatOpenAIResponse.String()},
		},
		{
			name:     "bailian responses defaults to responses only",
			typ:      channel.TypeBailianResponses,
			expected: []string{llm.APIFormatOpenAIResponse.String()},
		},
		{
			name: "xai api key exposes chat and responses",
			typ:  channel.TypeXai,
			expected: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
				llm.APIFormatOpenAIResponse.String(),
			},
		},
		{
			name:     "xai responses defaults to responses only",
			typ:      channel.TypeXaiResponses,
			expected: []string{llm.APIFormatOpenAIResponse.String()},
		},
		{
			name:     "xai subscription defaults to responses",
			typ:      channel.TypeXaiSubscription,
			expected: []string{llm.APIFormatOpenAIResponse.String()},
		},
		{
			name: "codex exposes HTTP and WS responses, alpha search, plus image generation and edit",
			typ:  channel.TypeCodex,
			expected: []string{
				llm.APIFormatOpenAIResponse.String(),
				llm.APIFormatOpenAIResponseWebSocket.String(),
				llm.APIFormatOpenAIAlphaSearch.String(),
				llm.APIFormatOpenAIImageGeneration.String(),
				llm.APIFormatOpenAIImageEdit.String(),
			},
		},
		{
			name:     "fenno defaults to responses only",
			typ:      channel.TypeFenno,
			expected: []string{llm.APIFormatOpenAIResponse.String()},
		},
		{
			name:     "jina exposes rerank and embedding",
			typ:      channel.TypeJina,
			expected: []string{llm.APIFormatJinaRerank.String(), llm.APIFormatJinaEmbedding.String()},
		},
		{
			name: "gemini exposes contents and embeddings",
			typ:  channel.TypeGemini,
			expected: []string{
				llm.APIFormatGeminiContents.String(),
				llm.APIFormatGeminiEmbedding.String(),
			},
		},
		{
			name: "nanogpt exposes chat plus delegated openai capability endpoints",
			typ:  channel.TypeNanogpt,
			expected: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
				llm.APIFormatOpenAIEmbedding.String(),
				llm.APIFormatOpenAIImageGeneration.String(),
				llm.APIFormatOpenAIImageEdit.String(),
				llm.APIFormatOpenAIImageVariation.String(),
				llm.APIFormatOpenAIVideo.String(),
				llm.APIFormatOpenAIModeration.String(),
				llm.APIFormatOpenAISpeech.String(),
				llm.APIFormatOpenAITranscription.String(),
				llm.APIFormatOpenAITranslation.String(),
			},
		},
		{
			name: "doubao exposes chat and seedance video",
			typ:  channel.TypeDoubao,
			expected: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
				llm.APIFormatSeedanceVideo.String(),
			},
		},
		{
			name:     "commandcode defaults to openai chat completions",
			typ:      channel.TypeCommandcode,
			expected: []string{llm.APIFormatOpenAIChatCompletion.String()},
		},
		{
			name:     "commandcode anthropic defaults to anthropic messages",
			typ:      channel.TypeCommandcodeAnthropic,
			expected: []string{llm.APIFormatAnthropicMessage.String()},
		},
		{
			name: "quicksilverpro exposes chat, image generation, speech, and transcription",
			typ:  channel.TypeQuicksilverpro,
			expected: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
				llm.APIFormatOpenAIImageGeneration.String(),
				llm.APIFormatOpenAISpeech.String(),
				llm.APIFormatOpenAITranscription.String(),
			},
		},
		{
			name:     "quicksilverpro anthropic defaults to anthropic messages",
			typ:      channel.TypeQuicksilverproAnthropic,
			expected: []string{llm.APIFormatAnthropicMessage.String()},
		},
		{
			name: "modelscope exposes chat and the native async image format",
			typ:  channel.TypeModelscope,
			expected: []string{
				llm.APIFormatOpenAIChatCompletion.String(),
				llm.APIFormatModelScopeImage.String(),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			endpoints := DefaultEndpointsForChannelType(tt.typ)
			require.Len(t, endpoints, len(tt.expected))

			actual := make([]string, 0, len(endpoints))
			for _, endpoint := range endpoints {
				actual = append(actual, endpoint.APIFormat)
			}

			require.Equal(t, tt.expected, actual)
		})
	}
}

func TestValidateEndpoints(t *testing.T) {
	t.Run("empty api_format returns error", func(t *testing.T) {
		err := ValidateEndpoints([]objects.ChannelEndpoint{{APIFormat: ""}})
		require.Error(t, err)
		require.Contains(t, err.Error(), "api_format is required")
	})

	t.Run("unsupported api_format returns error", func(t *testing.T) {
		err := ValidateEndpoints([]objects.ChannelEndpoint{{APIFormat: "unknown/format"}})
		require.Error(t, err)
		require.Contains(t, err.Error(), "unsupported api_format")
	})

	t.Run("duplicate api_format returns error", func(t *testing.T) {
		err := ValidateEndpoints([]objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
			{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "duplicate api_format")
	})

	t.Run("path must start with slash", func(t *testing.T) {
		err := ValidateEndpoints([]objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatOpenAIChatCompletion.String(), Path: "v1/chat"},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "path must start with '/'")
	})

	t.Run("path must not be a full URL", func(t *testing.T) {
		err := ValidateEndpoints([]objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatOpenAIChatCompletion.String(), Path: "https://example.com/v1"},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "path must not be a full URL")
	})

	t.Run("websocket transport only supports responses", func(t *testing.T) {
		err := ValidateEndpoints([]objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatOpenAIChatCompletion.String(), Transport: objects.ChannelEndpointTransportWebSocket},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "websocket transport only supports")
	})

	t.Run("websocket responses endpoint passes validation", func(t *testing.T) {
		err := ValidateEndpoints([]objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatOpenAIResponse.String(), Transport: objects.ChannelEndpointTransportWebSocket},
		})
		require.NoError(t, err)
	})

	t.Run("websocket compact responses endpoint returns error", func(t *testing.T) {
		err := ValidateEndpoints([]objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatOpenAIResponseCompact.String(), Transport: objects.ChannelEndpointTransportWebSocket},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "websocket transport only supports")
	})

	t.Run("websocket compact responses base url returns error", func(t *testing.T) {
		err := ValidateEndpoints([]objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatOpenAIResponseCompact.String(), BaseURL: "wss://api.openai.com/v1"},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "websocket transport only supports")
	})

	t.Run("valid endpoints pass validation", func(t *testing.T) {
		err := ValidateEndpoints([]objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
			{APIFormat: llm.APIFormatGeminiContents.String(), Path: "/custom/gemini"},
		})
		require.NoError(t, err)
	})

	t.Run("Zenmux video endpoint is supported", func(t *testing.T) {
		format := llm.APIFormatZenmuxVideo.String()

		_, supported := SupportedAPIFormats[format]
		require.True(t, supported)
		require.NoError(t, ValidateEndpoints([]objects.ChannelEndpoint{{APIFormat: format}}))
	})

	t.Run("empty endpoints list passes validation", func(t *testing.T) {
		err := ValidateEndpoints(nil)
		require.NoError(t, err)
	})
}

func TestPrimaryEndpointTransport(t *testing.T) {
	t.Run("infers websocket from primary base url", func(t *testing.T) {
		transport := primaryEndpointTransport(&ent.Channel{
			BaseURL: "wss://api.openai.com/v1#",
		}, llm.APIFormatOpenAIResponse.String())

		require.Equal(t, objects.ChannelEndpointTransportWebSocket, transport)
	})

	t.Run("uses matching endpoint transport override", func(t *testing.T) {
		transport := primaryEndpointTransport(&ent.Channel{
			BaseURL: "https://api.openai.com/v1",
			Endpoints: []objects.ChannelEndpoint{
				{APIFormat: llm.APIFormatOpenAIResponse.String(), Transport: objects.ChannelEndpointTransportWebSocket},
			},
		}, llm.APIFormatOpenAIResponse.String())

		require.Equal(t, objects.ChannelEndpointTransportWebSocket, transport)
	})
}

func TestResolveEndpoints_MergesDefaultsAndUserOverrides(t *testing.T) {
	ch := &Channel{
		Channel: &ent.Channel{
			Type: channel.TypeOpenai,
			Endpoints: []objects.ChannelEndpoint{
				{APIFormat: llm.APIFormatOpenAIChatCompletion.String(), Path: "/v1/custom/chat"},
				{APIFormat: llm.APIFormatGeminiContents.String(), Path: "/v1/gemini"},
			},
		},
	}

	endpoints := ch.ResolveEndpoints()
	require.Equal(t, []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatOpenAIChatCompletion.String(), Path: "/v1/custom/chat"},
		{APIFormat: llm.APIFormatOpenAIEmbedding.String()},
		{APIFormat: llm.APIFormatOpenAIImageGeneration.String()},
		{APIFormat: llm.APIFormatOpenAIImageEdit.String()},
		{APIFormat: llm.APIFormatOpenAIImageVariation.String()},
		{APIFormat: llm.APIFormatOpenAIVideo.String()},
		{APIFormat: llm.APIFormatOpenAIModeration.String()},
		{APIFormat: llm.APIFormatOpenAISpeech.String()},
		{APIFormat: llm.APIFormatOpenAITranscription.String()},
		{APIFormat: llm.APIFormatOpenAITranslation.String()},
		{APIFormat: llm.APIFormatGeminiContents.String(), Path: "/v1/gemini"},
	}, endpoints)
}

func TestSupportedAPIFormats_UsesLLMAPIFormatValues(t *testing.T) {
	formats := []string{
		llm.APIFormatOpenAIChatCompletion.String(),
		llm.APIFormatOpenAICompletion.String(),
		llm.APIFormatOpenAIResponse.String(),
		llm.APIFormatOpenAIResponseCompact.String(),
		llm.APIFormatOpenAIEmbedding.String(),
		llm.APIFormatOpenAIImageGeneration.String(),
		llm.APIFormatOpenAIImageEdit.String(),
		llm.APIFormatOpenAIImageVariation.String(),
		llm.APIFormatOpenAIVideo.String(),
		llm.APIFormatOpenAISpeech.String(),
		llm.APIFormatOpenAITranscription.String(),
		llm.APIFormatOpenAITranslation.String(),
		llm.APIFormatOpenAIModeration.String(),
		llm.APIFormatOpenAIAlphaSearch.String(),
		llm.APIFormatAnthropicMessage.String(),
		llm.APIFormatGeminiContents.String(),
		llm.APIFormatGeminiEmbedding.String(),
		llm.APIFormatJinaRerank.String(),
		llm.APIFormatJinaEmbedding.String(),
	}

	for _, format := range formats {
		_, ok := SupportedAPIFormats[format]
		require.Truef(t, ok, "expected %s to be supported", format)
	}
}
