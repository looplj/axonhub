// 职责: 验证 OpenCode Console 各渠道同步到的模型会路由到匹配的 outbound 端点。
// 关联文件:
//
//	internal/server/biz/model_fetcher.go
//	internal/server/biz/channel_llm.go
//	internal/server/orchestrator/select_endpoints.go
//
// 注意事项:
//
//	opencode 仅同步 chat-completions/embeddings 模型，responses-only 模型只应落在 opencode_responses 渠道。
//
//nolint:exhaustruct_v5 // Test fixtures intentionally set only fields relevant to routing scenarios.
package orchestrator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestOpenCodeConsoleSyncedModelsRouteToMatchingEndpoints(t *testing.T) {
	ctx, client := setupTest(t)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inference/v1/models" {
			t.Errorf("expected /inference/v1/models, got %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("expected Authorization: Bearer test-key, got %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[
			{"id":"deepseek-v4.1-flash","api":{"chat-completions":{}}},
			{"id":"bge-m3","api":{"embeddings":{}}},
			{"id":"gpt-6-luna","api":{"responses":{}}},
			{"id":"claude-haiku-5-5","api":{"messages":{}}}
		]}`))
	}))
	defer server.Close()

	fetcher := biz.NewModelFetcher(httpclient.NewHttpClientWithClient(server.Client()), nil)
	fetchModelIDs := func(channelType channel.Type, baseURL string) []string {
		key := "test-key"
		result, err := fetcher.FetchModels(context.Background(), biz.FetchModelsInput{
			ChannelType: channelType.String(),
			BaseURL:     baseURL,
			APIKey:      &key,
		})
		require.NoError(t, err)
		require.Nil(t, result.Error)

		ids := make([]string, len(result.Models))
		for i, model := range result.Models {
			ids[i] = model.ID
		}
		return ids
	}

	opencodeModels := fetchModelIDs(channel.TypeOpencode, server.URL+"/inference/openai/v1")
	require.Equal(t, []string{"deepseek-v4.1-flash", "bge-m3"}, opencodeModels)
	require.NotContains(t, opencodeModels, "gpt-6-luna")

	responsesModels := fetchModelIDs(channel.TypeOpencodeResponses, server.URL+"/inference/openai/v1")
	require.Equal(t, []string{"gpt-6-luna"}, responsesModels)

	anthropicModels := fetchModelIDs(channel.TypeOpencodeAnthropic, server.URL+"/inference/anthropic")
	require.Equal(t, []string{"claude-haiku-5-5"}, anthropicModels)

	createChannel := func(typ channel.Type, name, baseURL string, models []string) *ent.Channel {
		created, err := client.Channel.Create().
			SetType(typ).
			SetName(name).
			SetBaseURL(baseURL).
			SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
			SetSupportedModels(models).
			SetDefaultTestModel(models[0]).
			SetStatus(channel.StatusEnabled).
			Save(ctx)
		require.NoError(t, err)
		return created
	}

	opencodeChannel := createChannel(channel.TypeOpencode, "OpenCode Console", "https://opencode.ai/inference/openai/v1", opencodeModels)
	responsesChannel := createChannel(channel.TypeOpencodeResponses, "OpenCode Console Responses", "https://opencode.ai/inference/openai/v1", responsesModels)
	anthropicChannel := createChannel(channel.TypeOpencodeAnthropic, "OpenCode Console Anthropic", "https://opencode.ai/inference/anthropic", anthropicModels)

	channelService := newTestChannelServiceForChannels(client)
	systemService := newTestSystemService(client)
	requestService := newTestRequestServiceForChannels(client, systemService)
	selector := newTestLoadBalancedSelector(channelService, client, systemService, requestService)

	messages := []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("Hi")}}}
	cases := []struct {
		name            string
		request         *llm.Request
		wantChannelID   int
		wantChannelType channel.Type
		wantAPIFormat   string
		wantURL         string
	}{
		{
			name: "chat-completions synced model routes to chat endpoint",
			request: &llm.Request{
				Model:       "deepseek-v4.1-flash",
				RequestType: llm.RequestTypeChat,
				APIFormat:   llm.APIFormatOpenAIChatCompletion,
				Messages:    messages,
			},
			wantChannelID:   opencodeChannel.ID,
			wantChannelType: channel.TypeOpencode,
			wantAPIFormat:   llm.APIFormatOpenAIChatCompletion.String(),
			wantURL:         "https://opencode.ai/inference/openai/v1/chat/completions",
		},
		{
			name: "embedding synced model routes to embeddings endpoint",
			request: &llm.Request{
				Model:       "bge-m3",
				RequestType: llm.RequestTypeEmbedding,
				APIFormat:   llm.APIFormatOpenAIEmbedding,
				Embedding:   &llm.EmbeddingRequest{Input: llm.EmbeddingInput{String: "Hi"}},
			},
			wantChannelID:   opencodeChannel.ID,
			wantChannelType: channel.TypeOpencode,
			wantAPIFormat:   llm.APIFormatOpenAIEmbedding.String(),
			wantURL:         "https://opencode.ai/inference/openai/v1/embeddings",
		},
		{
			name: "responses inbound request for chat-only model stays on chat endpoint",
			request: &llm.Request{
				Model:       "deepseek-v4.1-flash",
				RequestType: llm.RequestTypeChat,
				APIFormat:   llm.APIFormatOpenAIResponse,
				Messages:    messages,
			},
			wantChannelID:   opencodeChannel.ID,
			wantChannelType: channel.TypeOpencode,
			wantAPIFormat:   llm.APIFormatOpenAIChatCompletion.String(),
			wantURL:         "https://opencode.ai/inference/openai/v1/chat/completions",
		},
		{
			name: "responses synced model routes to responses endpoint",
			request: &llm.Request{
				Model:       "gpt-6-luna",
				RequestType: llm.RequestTypeChat,
				APIFormat:   llm.APIFormatOpenAIResponse,
				Messages:    messages,
			},
			wantChannelID:   responsesChannel.ID,
			wantChannelType: channel.TypeOpencodeResponses,
			wantAPIFormat:   llm.APIFormatOpenAIResponse.String(),
			wantURL:         "https://opencode.ai/inference/openai/v1/responses",
		},
		{
			name: "chat inbound request for responses-only model stays on responses channel",
			request: &llm.Request{
				Model:       "gpt-6-luna",
				RequestType: llm.RequestTypeChat,
				APIFormat:   llm.APIFormatOpenAIChatCompletion,
				Messages:    messages,
			},
			wantChannelID:   responsesChannel.ID,
			wantChannelType: channel.TypeOpencodeResponses,
			wantAPIFormat:   llm.APIFormatOpenAIResponse.String(),
			wantURL:         "https://opencode.ai/inference/openai/v1/responses",
		},
		{
			name: "anthropic synced model routes to messages endpoint",
			request: &llm.Request{
				Model:       "claude-haiku-5-5",
				RequestType: llm.RequestTypeChat,
				APIFormat:   llm.APIFormatAnthropicMessage,
				MaxTokens:   lo.ToPtr(int64(16)),
				Messages:    messages,
			},
			wantChannelID:   anthropicChannel.ID,
			wantChannelType: channel.TypeOpencodeAnthropic,
			wantAPIFormat:   llm.APIFormatAnthropicMessage.String(),
			wantURL:         "https://opencode.ai/inference/anthropic/v1/messages",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			selected, err := selector.Select(ctx, tc.request)
			require.NoError(t, err)
			require.Len(t, selected, 1)

			candidate := selected[0]
			require.Equal(t, tc.wantChannelType, candidate.Channel.Type)
			require.Equal(t, tc.wantChannelID, candidate.Channel.ID)
			require.Equal(t, tc.wantAPIFormat, candidate.APIFormat)

			outbound := selectOutboundForCandidate(candidate)
			require.NotNil(t, outbound)

			httpReq, err := outbound.TransformRequest(ctx, tc.request)
			require.NoError(t, err)
			require.Equal(t, tc.wantURL, httpReq.URL)
		})
	}
}
