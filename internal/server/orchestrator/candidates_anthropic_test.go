package orchestrator

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
)

type staticAnthropicCandidateSelector []*ChannelModelsCandidate

func (s staticAnthropicCandidateSelector) Select(context.Context, *llm.Request) ([]*ChannelModelsCandidate, error) {
	return s, nil
}

func TestAnthropicNativeToolsSelector_Select_PreservesDeepSeek(t *testing.T) {
	newCandidate := func(channelType channel.Type) *ChannelModelsCandidate {
		return &ChannelModelsCandidate{
			Channel: &biz.Channel{Channel: &ent.Channel{Type: channelType}},
		}
	}

	direct := newCandidate(channel.TypeAnthropic)
	deepseek := newCandidate(channel.TypeDeepseekAnthropic)
	unsupported := newCandidate(channel.TypeMoonshotAnthropic)
	selector := WithAnthropicNativeToolsSelector(staticAnthropicCandidateSelector{
		direct,
		deepseek,
		unsupported,
	})

	got, err := selector.Select(context.Background(), &llm.Request{
		APIFormat: llm.APIFormatAnthropicMessage,
		Tools:     []llm.Tool{{Type: llm.ToolTypeWebSearch}},
	})
	require.NoError(t, err)
	require.Equal(t, []*ChannelModelsCandidate{direct, deepseek}, got)
}

func TestAnthropicNativeToolsSelector_VercelRespectsEndpointRoutingAndModelProtocols(t *testing.T) {
	vercelNative := &ChannelModelsCandidate{
		Channel: &biz.Channel{Channel: &ent.Channel{Type: channel.TypeVercel}},
	}
	vercelRealtimeOnly := &ChannelModelsCandidate{
		Channel: &biz.Channel{Channel: &ent.Channel{
			Type: channel.TypeVercel,
			Settings: &objects.ChannelSettings{
				Realtime: &objects.ChannelRealtimeConfig{
					Enabled:  true,
					Protocol: llm.APIFormatOpenAIRealtimeWebSocket.String(),
				},
			},
		}},
	}
	vercelForcedChat := &ChannelModelsCandidate{
		Channel: &biz.Channel{Channel: &ent.Channel{
			Type: channel.TypeVercel,
			Settings: &objects.ChannelSettings{
				ModelProtocols: []objects.ModelProtocol{
					{Model: "anthropic/claude-sonnet-5", APIFormats: []string{llm.APIFormatOpenAIChatCompletion.String()}},
				},
			},
		}},
	}
	vercelForcedResponses := &ChannelModelsCandidate{
		Channel: &biz.Channel{Channel: &ent.Channel{
			Type: channel.TypeVercel,
			Settings: &objects.ChannelSettings{
				ModelProtocols: []objects.ModelProtocol{
					{Model: "anthropic/claude-sonnet-5", APIFormats: []string{llm.APIFormatOpenAIResponse.String()}},
				},
			},
		}},
	}
	directAnthropic := &ChannelModelsCandidate{
		Channel: &biz.Channel{Channel: &ent.Channel{Type: channel.TypeAnthropic}},
	}

	selector := WithAnthropicNativeToolsSelector(staticAnthropicCandidateSelector{
		vercelNative,
		vercelRealtimeOnly,
		vercelForcedChat,
		vercelForcedResponses,
		directAnthropic,
	})

	got, err := selector.Select(context.Background(), &llm.Request{
		Model:       "anthropic/claude-sonnet-5",
		RequestType: llm.RequestTypeChat,
		APIFormat:   llm.APIFormatAnthropicMessage,
		Tools:       []llm.Tool{{Type: llm.ToolTypeWebSearch}},
	})
	require.NoError(t, err)
	require.Equal(t, []*ChannelModelsCandidate{vercelNative, directAnthropic}, got)

	// Empty RequestType on Anthropic Messages requests defaults to chat and must still keep TypeVercel.
	gotEmptyType, err := selector.Select(context.Background(), &llm.Request{
		Model:     "anthropic/claude-sonnet-5",
		APIFormat: llm.APIFormatAnthropicMessage,
		Tools:     []llm.Tool{{Type: llm.ToolTypeWebSearch}},
	})
	require.NoError(t, err)
	require.Equal(t, []*ChannelModelsCandidate{vercelNative, directAnthropic}, gotEmptyType)

	// Multi-model candidate where Model A is forced to OpenAI Chat and Model B uses Anthropic Messages:
	// the selector must narrow Models/modelAPIFormats to Model B and update APIFormat to anthropic/messages
	// so the first outbound attempt never silently drops native tools on OpenAI Chat.
	multiModelCh := &biz.Channel{Channel: &ent.Channel{
		Type:            channel.TypeVercel,
		SupportedModels: []string{"openai/gpt-5.4", "anthropic/claude-sonnet-5"},
		Settings: &objects.ChannelSettings{
			ModelProtocols: []objects.ModelProtocol{
				{Model: "openai/gpt-5.4", APIFormats: []string{llm.APIFormatOpenAIChatCompletion.String()}},
				{Model: "anthropic/claude-sonnet-5", APIFormats: []string{llm.APIFormatAnthropicMessage.String()}},
			},
		},
	}}
	populated := populateAPIFormat(context.Background(), []*ChannelModelsCandidate{{
		Channel: multiModelCh,
		Models: []biz.ChannelModelEntry{
			{RequestModel: "smart-alias", ActualModel: "openai/gpt-5.4"},
			{RequestModel: "smart-alias", ActualModel: "anthropic/claude-sonnet-5"},
		},
	}}, &llm.Request{
		Model:       "smart-alias",
		RequestType: llm.RequestTypeChat,
		APIFormat:   llm.APIFormatAnthropicMessage,
		Tools:       []llm.Tool{{Type: llm.ToolTypeWebSearch}},
	})
	require.Len(t, populated, 1)
	require.Equal(t, llm.APIFormatOpenAIChatCompletion.String(), populated[0].APIFormat, "before native tool filtering, first retry model uses chat")

	narrowed, err := WithAnthropicNativeToolsSelector(staticAnthropicCandidateSelector(populated)).Select(context.Background(), &llm.Request{
		Model:       "smart-alias",
		RequestType: llm.RequestTypeChat,
		APIFormat:   llm.APIFormatAnthropicMessage,
		Tools:       []llm.Tool{{Type: llm.ToolTypeWebSearch}},
	})
	require.NoError(t, err)
	require.Len(t, narrowed, 1)
	require.Equal(t, llm.APIFormatAnthropicMessage.String(), narrowed[0].APIFormat)
	require.Equal(t, []biz.ChannelModelEntry{{RequestModel: "smart-alias", ActualModel: "anthropic/claude-sonnet-5"}}, narrowed[0].Models)
	require.Equal(t, []string{llm.APIFormatAnthropicMessage.String()}, narrowed[0].modelAPIFormats)
	// Original candidate slice must stay untouched if fallback is ever needed.
	require.Len(t, populated[0].Models, 2)
}
