// 职责: 验证 TrustedRouter 渠道的请求地址、应用标识、模型列表和价格解析。
// 关联文件:
//   internal/server/biz/channel_llm.go
//   internal/server/biz/channel_endpoint.go
//   internal/server/biz/model_fetcher.go
//   llm/transformer/trustedrouter/outbound.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package biz

import (
	"testing"

	"github.com/samber/lo"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
)

func TestBuildChannelWithOutbounds_TrustedRouter(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:trustedrouter_outbounds?mode=memory&_fk=0")
	t.Cleanup(func() { client.Close() })
	svc := NewChannelServiceForTest(client)

	chatRequest := func() *llm.Request {
		return &llm.Request{
			Model:     "anthropic/claude-sonnet-5.6",
			MaxTokens: lo.ToPtr(int64(16)),
			Messages: []llm.Message{{
				Role:    "user",
				Content: llm.MessageContent{Content: lo.ToPtr("hello")},
			}},
		}
	}

	tests := []struct {
		name        string
		channelType channel.Type
		baseURL     string
		apiFormat   llm.APIFormat
		request     *llm.Request
		wantURL     string
	}{
		{
			name:        "chat completions",
			channelType: channel.TypeTrustedrouter,
			baseURL:     "https://api.trustedrouter.com/v1",
			apiFormat:   llm.APIFormatOpenAIChatCompletion,
			request:     chatRequest(),
			wantURL:     "https://api.trustedrouter.com/v1/chat/completions",
		},
		{
			name:        "embeddings",
			channelType: channel.TypeTrustedrouter,
			baseURL:     "https://api.trustedrouter.com/v1",
			apiFormat:   llm.APIFormatOpenAIEmbedding,
			request: &llm.Request{
				Model:       "google/gemini-embedding-001",
				RequestType: llm.RequestTypeEmbedding,
				Embedding:   &llm.EmbeddingRequest{Input: llm.EmbeddingInput{String: "hello"}},
			},
			wantURL: "https://api.trustedrouter.com/v1/embeddings",
		},
		{
			name:        "anthropic messages",
			channelType: channel.TypeTrustedrouterAnthropic,
			baseURL:     "https://api.trustedrouter.com",
			apiFormat:   llm.APIFormatAnthropicMessage,
			request:     chatRequest(),
			wantURL:     "https://api.trustedrouter.com/v1/messages",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ch, err := svc.buildChannelWithOutbounds(&ent.Channel{
				ID:          1,
				Name:        "TrustedRouter",
				Type:        tt.channelType,
				BaseURL:     tt.baseURL,
				Credentials: objects.ChannelCredentials{APIKey: "test-key"},
			})
			require.NoError(t, err)

			outbound, err := BuildOutboundByAPIFormat(ch, tt.apiFormat.String())
			require.NoError(t, err)

			request, err := outbound.TransformRequest(t.Context(), tt.request)
			require.NoError(t, err)
			require.Equal(t, tt.wantURL, request.URL)
			require.Equal(t, "AxonHub", request.Headers.Get("X-Title"))
			require.Equal(t, "test-key", request.Auth.APIKey)
		})
	}
}

func TestModelFetcher_TrustedRouterModels(t *testing.T) {
	fetcher := &ModelFetcher{}

	for channelType, baseURL := range map[channel.Type]string{
		channel.TypeTrustedrouter:          "https://api.trustedrouter.com/v1",
		channel.TypeTrustedrouterAnthropic: "https://api.trustedrouter.com",
	} {
		modelsURL, _ := fetcher.prepareModelsEndpoint(channelType, baseURL)
		require.Equal(t, "https://api.trustedrouter.com/v1/models", modelsURL)
	}

	// Trimmed from https://api.trustedrouter.com/v1/models.
	body := []byte(`{"data":[
		{"id":"anthropic/claude-sonnet-5.5","name":"Anthropic: Claude Sonnet 5.5","created":0,"context_length":1000000,
		 "architecture":{"modality":"text+image->text","input_modalities":["text","image"],"output_modalities":["text"]},
		 "pricing":{"prompt":"0.00000211","completion":"0.00001055","input_cache_read":"0.0000001055"}},
		{"id":"z-ai/glm-5.4","pricing":{"prompt":"0.0000007385","completion":"0.000002321","input_cache_read":"0.00000013715"}}
	]}`)

	models, err := fetcher.parseModelsResponse(channel.TypeTrustedrouter, body)
	require.NoError(t, err)
	require.Len(t, models, 2)
	require.Equal(t, "anthropic/claude-sonnet-5.5", models[0].ID)
	require.Equal(t, "z-ai/glm-5.4", models[1].ID)

	require.NotNil(t, models[0].Pricing)
	require.Equal(t, objects.PriceItemCodeUsage, models[0].Pricing.Items[0].ItemCode)
	require.True(t, decimal.RequireFromString("2.11").Equal(*models[0].Pricing.Items[0].Pricing.UsagePerUnit))
}
