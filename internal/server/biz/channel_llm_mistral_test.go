// 职责: 验证 Mistral 渠道装配出 mistral.OutboundTransformer，并使用默认或自定义 chat completions 路径。
// 关联文件:
// internal/server/biz/channel_llm.go
// internal/server/biz/channel_endpoint.go
// llm/transformer/mistral/outbound.go
// 遵循的 Rules:
// .agents/rules/go-general.md
// .agents/rules/biz-services.md

package biz

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer/mistral"
)

func TestMistralChannel_BuildsMistralTransformer(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(context.Background())

	entChannel := client.Channel.Create().
		SetName("Mistral Channel").
		SetType(channel.TypeMistral).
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
	require.True(t, ok, "TypeMistral should create mistral.OutboundTransformer")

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
}

func TestMistralChannel_UsesConfiguredEndpointPath(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(context.Background())

	entChannel := client.Channel.Create().
		SetName("Mistral Channel").
		SetType(channel.TypeMistral).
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
}
