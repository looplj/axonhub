// 职责: 验证 Mistral Studio 与 Mistral Vibe 渠道分别装配 mistral 与 mistral/vibe 出站转换器，并使用默认或自定义 chat completions 路径。
// 关联文件:
//
//	internal/server/biz/channel_llm.go
//	internal/server/biz/channel_endpoint.go
//	llm/transformer/mistral/outbound.go
//	llm/transformer/mistral/vibe/outbound.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//	.agents/rules/biz-services.md

package biz

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer/mistral"
	mistralvibe "github.com/looplj/axonhub/llm/transformer/mistral/vibe"
)

func TestMistralStudioChannel_BuildsMistralTransformer(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(context.Background())

	entChannel := client.Channel.Create().
		SetName("Mistral Studio Channel").
		SetType(channel.TypeMistralStudio).
		SetBaseURL("https://api.mistral.ai/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"mistral-small-latest"}).
		SetDefaultTestModel("mistral-small-latest").
		SaveX(ctx)

	built, err := NewChannelServiceForTest(client).buildChannelWithOutbounds(entChannel)
	require.NoError(t, err)
	require.NotNil(t, built)
	require.NotNil(t, built.Outbound)
	_, ok := built.Outbound.(*mistral.OutboundTransformer)
	require.True(t, ok, "TypeMistralStudio should create mistral.OutboundTransformer")

	chatOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIChatCompletion.String())
	require.NoError(t, err)
	require.Same(t, built.Outbound, chatOutbound)

	content := "hello"
	req, err := chatOutbound.TransformRequest(ctx, &llm.Request{
		Model: "mistral-small-latest",
		Messages: []llm.Message{{
			Role:    "user",
			Content: llm.MessageContent{Content: &content},
		}},
	})
	require.NoError(t, err)
	require.Equal(t, "https://api.mistral.ai/v1/chat/completions", req.URL)
	require.False(t, gjson.GetBytes(req.Body, "metadata.call_source").Exists())
}

func TestMistralVibeChannel_BuildsMistralVibeTransformer(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(context.Background())

	entChannel := client.Channel.Create().
		SetName("Mistral Vibe Channel").
		SetType(channel.TypeMistralVibe).
		SetBaseURL("https://api.mistral.ai/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"mistral-large-4-0"}).
		SetDefaultTestModel("mistral-large-4-0").
		SaveX(ctx)

	built, err := NewChannelServiceForTest(client).buildChannelWithOutbounds(entChannel)
	require.NoError(t, err)
	require.NotNil(t, built)
	require.NotNil(t, built.Outbound)
	_, ok := built.Outbound.(*mistralvibe.OutboundTransformer)
	require.True(t, ok, "TypeMistralVibe should create mistral/vibe.OutboundTransformer")

	chatOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIChatCompletion.String())
	require.NoError(t, err)
	require.Same(t, built.Outbound, chatOutbound)

	content := "hello"
	req, err := chatOutbound.TransformRequest(ctx, &llm.Request{
		Model: "mistral-large-4-0",
		Messages: []llm.Message{{
			Role:    "user",
			Content: llm.MessageContent{Content: &content},
		}},
	})
	require.NoError(t, err)
	require.Equal(t, "https://api.mistral.ai/v1/chat/completions", req.URL)
	require.Equal(t, mistralvibe.CallSource, gjson.GetBytes(req.Body, "metadata.call_source").String())
	require.Equal(t, mistralvibe.DefaultUserAgent, req.Headers.Get("User-Agent"))
	require.NotEmpty(t, req.Headers.Get(mistralvibe.AffinityHeader))
}

func TestMistralChannels_UseConfiguredEndpointPath(t *testing.T) {
	for _, chType := range []channel.Type{channel.TypeMistralStudio, channel.TypeMistralVibe} {
		t.Run(string(chType), func(t *testing.T) {
			client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
			defer client.Close()

			ctx := authz.WithTestBypass(context.Background())

			entChannel := client.Channel.Create().
				SetName("Mistral Channel").
				SetType(chType).
				SetBaseURL("https://api.mistral.ai/v1").
				SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
				SetSupportedModels([]string{"mistral-small-latest"}).
				SetDefaultTestModel("mistral-small-latest").
				SetEndpoints([]objects.ChannelEndpoint{{
					APIFormat: llm.APIFormatOpenAIChatCompletion.String(),
					Path:      "/custom/chat/completions",
				}}).
				SaveX(ctx)

			built, err := NewChannelServiceForTest(client).buildChannelWithOutbounds(entChannel)
			require.NoError(t, err)

			chatOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIChatCompletion.String())
			require.NoError(t, err)

			content := "hello"
			req, err := chatOutbound.TransformRequest(ctx, &llm.Request{
				Model: "mistral-small-latest",
				Messages: []llm.Message{{
					Role:    "user",
					Content: llm.MessageContent{Content: &content},
				}},
			})
			require.NoError(t, err)
			require.Equal(t, "https://api.mistral.ai/v1/custom/chat/completions", req.URL)
			if chType == channel.TypeMistralVibe {
				require.Equal(t, mistralvibe.CallSource, gjson.GetBytes(req.Body, "metadata.call_source").String())
			} else {
				require.False(t, gjson.GetBytes(req.Body, "metadata.call_source").Exists())
			}
		})
	}
}

func TestMistralVibeChannel_ResponsesEndpointUsesVibeSimulation(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(context.Background())

	entChannel := client.Channel.Create().
		SetName("Mistral Vibe Responses Channel").
		SetType(channel.TypeMistralVibe).
		SetBaseURL("https://api.mistral.ai/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"mistral-large-4-0"}).
		SetDefaultTestModel("mistral-large-4-0").
		SetEndpoints([]objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
			{APIFormat: llm.APIFormatOpenAIResponse.String()},
		}).
		SaveX(ctx)

	built, err := NewChannelServiceForTest(client).buildChannelWithOutbounds(entChannel)
	require.NoError(t, err)

	responsesOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIResponse.String())
	require.NoError(t, err)
	vibeResp, ok := responsesOutbound.(*mistralvibe.ResponsesOutboundTransformer)
	require.True(t, ok, "TypeMistralVibe openai/responses endpoint should use mistral/vibe.ResponsesOutboundTransformer")

	content := "hello responses"
	req, err := vibeResp.TransformRequest(ctx, &llm.Request{
		Model: "mistral-large-4-0",
		Messages: []llm.Message{{
			Role:    "user",
			Content: llm.MessageContent{Content: &content},
		}},
	})
	require.NoError(t, err)
	require.Equal(t, "https://api.mistral.ai/v1/responses", req.URL)
	require.Equal(t, mistralvibe.CallSource, gjson.GetBytes(req.Body, "metadata.call_source").String())
	require.Equal(t, mistralvibe.DefaultUserAgent, req.Headers.Get("User-Agent"))
	require.NotEmpty(t, req.Headers.Get(mistralvibe.AffinityHeader))
	require.False(t, vibeResp.AllowPassThroughBody(ctx, nil, req))
}
