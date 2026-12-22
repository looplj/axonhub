// 职责: 覆盖 OpenCode Console 渠道的默认端点、outbound 路由、Bearer 认证与会话头传递。
// 关联文件:
//
//	internal/server/biz/channel_llm.go
//	internal/server/biz/channel_endpoint.go
//	llm/transformer/anthropic/outbound.go
//	llm/transformer/opencode/headers.go
//
// 注意事项:
//
//	OpenCode Console 的 OpenAI 兼容与 Anthropic 端点都要求 Bearer 认证并携带 x-opencode-session。
package biz

import (
	"context"
	"net/http"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer/opencode"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func TestOpenCodeConsoleChannel_DefaultEndpoints(t *testing.T) {
	require.Equal(t, []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
		{APIFormat: llm.APIFormatOpenAIResponse.String()},
		{APIFormat: llm.APIFormatOpenAIEmbedding.String()},
	}, DefaultEndpointsForChannelType(channel.TypeOpencode))
	require.Equal(t, []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatOpenAIResponse.String()},
	}, DefaultEndpointsForChannelType(channel.TypeOpencodeResponses))
	require.Equal(t, []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatAnthropicMessage.String()},
	}, DefaultEndpointsForChannelType(channel.TypeOpencodeAnthropic))
}

func TestOpenCodeConsoleChannel_BuildsOutbounds(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:channel_llm_opencode?mode=memory&_fk=0")
	t.Cleanup(func() { client.Close() })

	svc := NewChannelServiceForTest(client)
	ctx := shared.WithSessionID(context.Background(), "session-123")

	newChannel := func(typ channel.Type, baseURL string) *ent.Channel {
		return &ent.Channel{
			ID:          1,
			Name:        "OpenCode Console",
			Type:        typ,
			BaseURL:     baseURL,
			Credentials: objects.ChannelCredentials{APIKey: "oc-test-key"},
		}
	}

	chatRequest := func(model string) *llm.Request {
		return &llm.Request{
			Model: model,
			Messages: []llm.Message{{
				Role:    "user",
				Content: llm.MessageContent{Content: lo.ToPtr("Hello")},
			}},
		}
	}

	t.Run("opencode exposes chat, responses, and embedding endpoints with Bearer auth", func(t *testing.T) {
		ch, err := svc.buildChannelWithOutbounds(newChannel(channel.TypeOpencode, "https://opencode.ai/inference/openai/v1"))
		require.NoError(t, err)
		require.Len(t, ch.Outbounds, 3)

		chatOutbound := ch.Outbounds[llm.APIFormatOpenAIChatCompletion.String()]
		require.NotNil(t, chatOutbound)

		chatReq, err := chatOutbound.TransformRequest(ctx, chatRequest("deepseek-v4.1-flash"))
		require.NoError(t, err)
		require.Equal(t, "https://opencode.ai/inference/openai/v1/chat/completions", chatReq.URL)
		require.NotNil(t, chatReq.Auth)
		require.Equal(t, httpclient.AuthTypeBearer, chatReq.Auth.Type)
		require.Equal(t, "oc-test-key", chatReq.Auth.APIKey)
		require.Equal(t, "session-123", chatReq.Headers.Get(opencode.SessionHeader))

		responsesOutbound := ch.Outbounds[llm.APIFormatOpenAIResponse.String()]
		require.NotNil(t, responsesOutbound)
		require.NotSame(t, chatOutbound, responsesOutbound)

		responsesReq, err := responsesOutbound.TransformRequest(ctx, chatRequest("gpt-6-luna"))
		require.NoError(t, err)
		require.Equal(t, "https://opencode.ai/inference/openai/v1/responses", responsesReq.URL)
		require.NotNil(t, responsesReq.Auth)
		require.Equal(t, httpclient.AuthTypeBearer, responsesReq.Auth.Type)
		require.Equal(t, "session-123", responsesReq.Headers.Get(opencode.SessionHeader))

		embeddingOutbound := ch.Outbounds[llm.APIFormatOpenAIEmbedding.String()]
		require.NotNil(t, embeddingOutbound)

		embeddingReq, err := embeddingOutbound.TransformRequest(ctx, &llm.Request{
			Model:       "bge-m3",
			RequestType: llm.RequestTypeEmbedding,
			APIFormat:   llm.APIFormatOpenAIEmbedding,
			Embedding: &llm.EmbeddingRequest{
				Input: llm.EmbeddingInput{String: "hello"},
			},
		})
		require.NoError(t, err)
		require.Equal(t, "https://opencode.ai/inference/openai/v1/embeddings", embeddingReq.URL)
		require.NotNil(t, embeddingReq.Auth)
		require.Equal(t, httpclient.AuthTypeBearer, embeddingReq.Auth.Type)
		require.Equal(t, "session-123", embeddingReq.Headers.Get(opencode.SessionHeader))
	})

	t.Run("explicit x-opencode-session header takes precedence", func(t *testing.T) {
		ch, err := svc.buildChannelWithOutbounds(newChannel(channel.TypeOpencode, "https://opencode.ai/inference/openai/v1"))
		require.NoError(t, err)

		request := chatRequest("deepseek-v4.1-flash")
		request.RawRequest = &httpclient.Request{
			Headers: http.Header{opencode.SessionHeader: []string{"client-session"}},
		}

		httpReq, err := ch.Outbound.TransformRequest(ctx, request)
		require.NoError(t, err)
		require.Equal(t, "client-session", httpReq.Headers.Get(opencode.SessionHeader))
	})

	t.Run("opencode_responses uses the Responses endpoint and Bearer auth", func(t *testing.T) {
		ch, err := svc.buildChannelWithOutbounds(newChannel(channel.TypeOpencodeResponses, "https://opencode.ai/inference/openai/v1"))
		require.NoError(t, err)
		require.Len(t, ch.Outbounds, 1)

		outbound := ch.Outbounds[llm.APIFormatOpenAIResponse.String()]
		require.NotNil(t, outbound)

		httpReq, err := outbound.TransformRequest(ctx, chatRequest("gpt-6-luna"))
		require.NoError(t, err)
		require.Equal(t, "https://opencode.ai/inference/openai/v1/responses", httpReq.URL)
		require.NotNil(t, httpReq.Auth)
		require.Equal(t, httpclient.AuthTypeBearer, httpReq.Auth.Type)
		require.Equal(t, "oc-test-key", httpReq.Auth.APIKey)
		require.Equal(t, "session-123", httpReq.Headers.Get(opencode.SessionHeader))
	})

	t.Run("opencode_anthropic uses Bearer auth and preserves the messages endpoint", func(t *testing.T) {
		for _, baseURL := range []string{
			"https://opencode.ai/inference/anthropic",
			"https://opencode.ai/inference/anthropic/v1",
		} {
			ch, err := svc.buildChannelWithOutbounds(newChannel(channel.TypeOpencodeAnthropic, baseURL))
			require.NoError(t, err)
			require.Len(t, ch.Outbounds, 1)

			outbound := ch.Outbounds[llm.APIFormatAnthropicMessage.String()]
			require.NotNil(t, outbound)

			request := chatRequest("claude-haiku-5-5")
			request.MaxTokens = lo.ToPtr(int64(16))

			httpReq, err := outbound.TransformRequest(ctx, request)
			require.NoError(t, err)
			require.Equal(t, "https://opencode.ai/inference/anthropic/v1/messages", httpReq.URL)
			require.NotNil(t, httpReq.Auth)
			require.Equal(t, httpclient.AuthTypeBearer, httpReq.Auth.Type)
			require.Equal(t, "oc-test-key", httpReq.Auth.APIKey)
			require.Empty(t, httpReq.Auth.HeaderKey)
			require.Equal(t, "session-123", httpReq.Headers.Get(opencode.SessionHeader))
		}
	})

	t.Run("opencode chat channels opting into an Anthropic endpoint use Bearer auth", func(t *testing.T) {
		c := newChannel(channel.TypeOpencode, "https://opencode.ai/inference/openai/v1")
		c.Endpoints = []objects.ChannelEndpoint{{
			APIFormat: llm.APIFormatAnthropicMessage.String(),
			BaseURL:   "https://opencode.ai/inference/anthropic",
		}}

		ch, err := svc.buildChannelWithOutbounds(c)
		require.NoError(t, err)

		outbound := ch.Outbounds[llm.APIFormatAnthropicMessage.String()]
		require.NotNil(t, outbound)

		request := chatRequest("claude-haiku-5-5")
		request.MaxTokens = lo.ToPtr(int64(16))

		httpReq, err := outbound.TransformRequest(ctx, request)
		require.NoError(t, err)
		require.Equal(t, "https://opencode.ai/inference/anthropic/v1/messages", httpReq.URL)
		require.NotNil(t, httpReq.Auth)
		require.Equal(t, httpclient.AuthTypeBearer, httpReq.Auth.Type)
		require.Equal(t, "session-123", httpReq.Headers.Get(opencode.SessionHeader))
	})

	t.Run("opencode channel types require an enabled API key", func(t *testing.T) {
		for _, typ := range []channel.Type{channel.TypeOpencode, channel.TypeOpencodeResponses, channel.TypeOpencodeAnthropic} {
			c := newChannel(typ, "https://opencode.ai/inference/openai/v1")
			c.Credentials = objects.ChannelCredentials{}
			_, err := svc.buildChannelWithOutbounds(c)
			require.ErrorContains(t, err, "missing api key")
		}
	})
}
