package biz

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm/httpclient"
	mistralvibe "github.com/looplj/axonhub/llm/transformer/mistral/vibe"
	"github.com/looplj/axonhub/llm/transformer/xai/subscription"
)

func TestModelFetcher_getDefaultModelsByType_returns_xAI_subscription_models(t *testing.T) {
	// Given
	fetcher := NewModelFetcher(httpclient.NewHttpClient(), nil)

	// When
	models := fetcher.getDefaultModelsByType(t.Context(), channel.TypeXaiSubscription)

	// Then
	require.Len(t, models, len(subscription.DefaultModels()))
	require.Equal(t, subscription.DefaultModels()[0], models[0].ID)
}

// setupProviderConfMockServer creates a mock HTTP server returning provider conf JSON.
// The callCounter is incremented on each request (if not nil).
func setupProviderConfMockServer(t *testing.T, responseBody string, callCounter *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if callCounter != nil {
			callCounter.Add(1)
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(responseBody))
	}))
}

func TestExtractJSONArray(t *testing.T) {
	tests := []struct {
		name        string
		body        []byte
		target      any
		expectError bool
	}{
		{
			name:        "valid JSON array with data field",
			body:        []byte(`{"data":[{"id":"model1"},{"id":"model2"}]}`),
			target:      &[]ModelIdentify{},
			expectError: false,
		},
		{
			name:        "valid JSON array without object wrapper",
			body:        []byte(`[{"id":"model1"},{"id":"model2"},{"id":"model3"}]`),
			target:      &[]ModelIdentify{},
			expectError: false,
		},
		{
			name:        "JSON array with nested arrays",
			body:        []byte(`{"data":[],"models":[{"name":"models/gemini-pro"}]}`),
			target:      &[]ModelIdentify{},
			expectError: false,
		},
		{
			name:        "no JSON array in body",
			body:        []byte(`{"object":"value"}`),
			target:      &[]ModelIdentify{},
			expectError: true,
		},
		{
			name:        "empty JSON array",
			body:        []byte(`[]`),
			target:      &[]ModelIdentify{},
			expectError: false,
		},
		{
			name:        "JSON array with single element",
			body:        []byte(`[{"id":"single-model"}]`),
			target:      &[]ModelIdentify{},
			expectError: false,
		},
		{
			name:        "complex response with multiple arrays",
			body:        []byte(`{"data":[{"id":"model1"}],"extra":[{"key":"value"}],"models":[]}`),
			target:      &[]ModelIdentify{},
			expectError: false,
		},
		{
			name:        "invalid JSON array structure",
			body:        []byte(`[invalid json]`),
			target:      &[]ModelIdentify{},
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ExtractJSONArray(tt.body, tt.target)

			if tt.expectError {
				if err == nil {
					t.Errorf("extractJSONArray() expected error but got nil")
				}
			} else {
				if err != nil {
					t.Errorf("extractJSONArray() unexpected error: %v", err)
				}
			}
		})
	}
}

func TestExtractJSONArrayWithModelIdentify(t *testing.T) {
	t.Run("extract and verify models", func(t *testing.T) {
		body := []byte(`{"data":[{"id":"gpt-4"},{"id":"gpt-3.5-turbo"},{"id":"claude-3"}]}`)

		var models []ModelIdentify

		err := ExtractJSONArray(body, &models)
		if err != nil {
			t.Fatalf("extractJSONArray() error: %v", err)
		}

		if len(models) != 3 {
			t.Errorf("expected 3 models, got %d", len(models))
		}

		expectedIDs := []string{"gpt-4", "gpt-3.5-turbo", "claude-3"}
		for i, model := range models {
			if model.ID != expectedIDs[i] {
				t.Errorf("model[%d].ID = %q, want %q", i, model.ID, expectedIDs[i])
			}
		}
	})

	t.Run("extract from plain array", func(t *testing.T) {
		body := []byte(`[{"id":"model-a"},{"id":"model-b"}]`)

		var models []ModelIdentify

		err := ExtractJSONArray(body, &models)
		if err != nil {
			t.Fatalf("extractJSONArray() error: %v", err)
		}

		if len(models) != 2 {
			t.Errorf("expected 2 models, got %d", len(models))
		}
	})

	t.Run("extract empty array", func(t *testing.T) {
		body := []byte(`[]`)

		var models []ModelIdentify

		err := ExtractJSONArray(body, &models)
		if err != nil {
			t.Fatalf("extractJSONArray() error: %v", err)
		}

		if len(models) != 0 {
			t.Errorf("expected 0 models, got %d", len(models))
		}
	})
}

func TestExtractJSONArrayWithGeminiModels(t *testing.T) {
	t.Run("extract gemini models array", func(t *testing.T) {
		body := []byte(`{"models":[{"name":"models/gemini-pro","displayName":"Gemini Pro"}]}`)

		var models []GeminiModelResponse

		err := ExtractJSONArray(body, &models)
		if err != nil {
			t.Fatalf("extractJSONArray() error: %v", err)
		}

		if len(models) != 1 {
			t.Errorf("expected 1 model, got %d", len(models))
		}

		if models[0].Name != "models/gemini-pro" {
			t.Errorf("model.Name = %q, want %q", models[0].Name, "models/gemini-pro")
		}
	})
}

func TestModelFetcher_ParseModelPricingResponseRawShapes(t *testing.T) {
	fetcher := NewModelFetcher(nil, nil)
	tests := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "direct array",
			body: `[{"id":"direct-model"}]`,
			want: []string{"direct-model"},
		},
		{
			name: "data and gemini models wrapper",
			body: `{"data":[{"id":"data-model"}],"models":[{"name":"models/gemini-model"}]}`,
			want: []string{"data-model", "gemini-model"},
		},
		{
			name: "regex array fallback",
			body: `invalid envelope: [{"id":"fallback-model"}] trailing content`,
			want: []string{"fallback-model"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			models, err := fetcher.parseModelsResponse(channel.TypeOpenai, []byte(tt.body))
			require.NoError(t, err)
			ids := make([]string, 0, len(models))
			for _, model := range models {
				ids = append(ids, model.ID)
			}
			require.Equal(t, tt.want, ids)
		})
	}
}

func TestModelFetcher_ParseModelPricingResponseSharesDuplicatePricePointer(t *testing.T) {
	fetcher := NewModelFetcher(nil, nil)
	models, err := fetcher.parseModelsResponse(channel.TypeOpenai, []byte(`[
		{"id":"same-model","pricing":{"prompt":"0.0000006"}},
		{"id":"same-model","pricing":{"prompt":"0.0000006"}}
	]`))
	require.NoError(t, err)
	require.Len(t, models, 2)
	require.Same(t, models[0].Pricing, models[1].Pricing)
	require.Len(t, lo.Uniq(models), 1)
}

func TestModelFetcher_ParseModelPricingResponseAttachesExtractedPricing(t *testing.T) {
	fetcher := NewModelFetcher(nil, nil)

	models, err := fetcher.parseModelsResponse(channel.TypeOpenai, []byte(`{"data":[
		{"id":"priced-model","pricing":{"prompt":"0.0000006","completion":"0.0000003"}},
		{"id":"unpriced-model"}
	]}`))
	require.NoError(t, err)
	require.Len(t, models, 2)

	// A supported provider's response with pricing must carry the extracted
	// prices on the model, not just its ID.
	require.NotNil(t, models[0].Pricing)
	require.Len(t, models[0].Pricing.Items, 2)
	require.Equal(t, objects.PriceItemCodeUsage, models[0].Pricing.Items[0].ItemCode)
	require.Equal(t, objects.PricingModeUsagePerUnit, models[0].Pricing.Items[0].Pricing.Mode)
	require.NotNil(t, models[0].Pricing.Items[0].Pricing.UsagePerUnit)
	require.Equal(t, "0.6", models[0].Pricing.Items[0].Pricing.UsagePerUnit.String())
	require.Equal(t, objects.PriceItemCodeCompletion, models[0].Pricing.Items[1].ItemCode)
	require.NotNil(t, models[0].Pricing.Items[1].Pricing.UsagePerUnit)
	require.Equal(t, "0.3", models[0].Pricing.Items[1].Pricing.UsagePerUnit.String())

	// Models without any positive cost stay unpriceable (nil pricing).
	require.Nil(t, models[1].Pricing)
}

func TestPrepareModelsEndpoint(t *testing.T) {
	fetcher := NewModelFetcher(nil, nil)

	tests := []struct {
		name        string
		channelType channel.Type
		baseURL     string
		expectedURL string
		checkHeader bool
		headerKey   string
		headerValue string
	}{
		{
			name:        "Anthropic with /v1 suffix",
			channelType: channel.TypeAnthropic,
			baseURL:     "https://api.anthropic.com/v1",
			expectedURL: "https://api.anthropic.com/v1/models",
			checkHeader: true,
			headerKey:   "Anthropic-Version",
			headerValue: "2023-06-01",
		},
		{
			name:        "Anthropic without /v1 suffix",
			channelType: channel.TypeAnthropic,
			baseURL:     "https://api.anthropic.com",
			expectedURL: "https://api.anthropic.com/v1/models",
			checkHeader: true,
			headerKey:   "Anthropic-Version",
			headerValue: "2023-06-01",
		},
		{
			name:        "Anthropic with /anthropic suffix",
			channelType: channel.TypeAnthropic,
			baseURL:     "https://api.example.com/anthropic",
			expectedURL: "https://api.example.com/v1/models",
			checkHeader: true,
			headerKey:   "Anthropic-Version",
			headerValue: "2023-06-01",
		},
		{
			name:        "Anthropic with /claude suffix",
			channelType: channel.TypeAnthropic,
			baseURL:     "https://api.example.com/claude",
			expectedURL: "https://api.example.com/v1/models",
			checkHeader: true,
			headerKey:   "Anthropic-Version",
			headerValue: "2023-06-01",
		},
		{
			name:        "Anthropic with raw URL marker (#)",
			channelType: channel.TypeAnthropic,
			baseURL:     "https://api.example.com/custom/path#",
			expectedURL: "https://api.example.com/custom/path/models",
			checkHeader: true,
			headerKey:   "Anthropic-Version",
			headerValue: "2023-06-01",
		},
		{
			name:        "ZhipuAnthropic",
			channelType: channel.TypeZhipuAnthropic,
			baseURL:     "https://open.bigmodel.cn/api/anthropic",
			expectedURL: "https://open.bigmodel.cn/api/paas/v4/models",
		},
		{
			name:        "ZaiAnthropic",
			channelType: channel.TypeZaiAnthropic,
			baseURL:     "https://api.zai.ai/anthropic",
			expectedURL: "https://api.zai.ai/paas/v4/models",
		},
		{
			name:        "Zai",
			channelType: channel.TypeZai,
			baseURL:     "https://api.zai.ai/v4",
			expectedURL: "https://api.zai.ai/v4/models",
		},
		{
			name:        "Zhipu",
			channelType: channel.TypeZhipu,
			baseURL:     "https://open.bigmodel.cn/api",
			expectedURL: "https://open.bigmodel.cn/api/v4/models",
		},
		{
			name:        "ZhipuAnthropic with raw URL marker (#)",
			channelType: channel.TypeZhipuAnthropic,
			baseURL:     "https://custom-proxy.example.com/v1#",
			expectedURL: "https://custom-proxy.example.com/v1/models",
		},
		{
			name:        "ZaiAnthropic with raw URL marker (#)",
			channelType: channel.TypeZaiAnthropic,
			baseURL:     "https://custom-proxy.example.com/v1#",
			expectedURL: "https://custom-proxy.example.com/v1/models",
		},
		{
			name:        "ZaiAnthropic with /v1 suffix",
			channelType: channel.TypeZaiAnthropic,
			baseURL:     "https://custom-proxy.example.com/v1",
			expectedURL: "https://custom-proxy.example.com/v1/models",
		},
		{
			name:        "Zai with raw URL marker (#)",
			channelType: channel.TypeZai,
			baseURL:     "https://custom-proxy.example.com/v1#",
			expectedURL: "https://custom-proxy.example.com/v1/models",
		},
		{
			name:        "Zai with /v1 suffix",
			channelType: channel.TypeZai,
			baseURL:     "https://custom-proxy.example.com/v1",
			expectedURL: "https://custom-proxy.example.com/v1/models",
		},
		{
			name:        "Zhipu with raw URL marker on official path",
			channelType: channel.TypeZhipu,
			baseURL:     "https://open.bigmodel.cn/api/paas/v4#",
			expectedURL: "https://open.bigmodel.cn/api/paas/v4/models",
		},
		{
			name:        "DeepseekAnthropic",
			channelType: channel.TypeDeepseekAnthropic,
			baseURL:     "https://api.deepseek.com/anthropic",
			expectedURL: "https://api.deepseek.com/v1/models",
		},
		{
			name:        "MoonshotAnthropic",
			channelType: channel.TypeMoonshotAnthropic,
			baseURL:     "https://api.moonshot.cn/claude",
			expectedURL: "https://api.moonshot.cn/v1/models",
		},
		{
			name:        "OpencodeGoAnthropic with /v1 suffix",
			channelType: channel.TypeOpencodeGoAnthropic,
			baseURL:     "https://opencode.ai/zen/go/v1",
			expectedURL: "https://opencode.ai/zen/go/v1/models",
		},
		{
			name:        "OpencodeGoAnthropic without /v1 suffix",
			channelType: channel.TypeOpencodeGoAnthropic,
			baseURL:     "https://opencode.ai/zen/go",
			expectedURL: "https://opencode.ai/zen/go/v1/models",
		},
		{
			name:        "Opencode Console chat",
			channelType: channel.TypeOpencode,
			baseURL:     "https://opencode.ai/inference/openai/v1",
			expectedURL: "https://opencode.ai/inference/v1/models",
		},
		{
			name:        "Opencode Console responses",
			channelType: channel.TypeOpencodeResponses,
			baseURL:     "https://opencode.ai/inference/openai/v1",
			expectedURL: "https://opencode.ai/inference/v1/models",
		},
		{
			name:        "Opencode Console anthropic",
			channelType: channel.TypeOpencodeAnthropic,
			baseURL:     "https://opencode.ai/inference/anthropic",
			expectedURL: "https://opencode.ai/inference/v1/models",
		},
		{
			name:        "Opencode Console anthropic with /v1 suffix",
			channelType: channel.TypeOpencodeAnthropic,
			baseURL:     "https://opencode.ai/inference/anthropic/v1",
			expectedURL: "https://opencode.ai/inference/v1/models",
		},
		{
			name:        "Opencode Console with raw URL marker",
			channelType: channel.TypeOpencode,
			baseURL:     "https://opencode.ai/inference/openai/v1#",
			expectedURL: "https://opencode.ai/inference/openai/v1/models",
		},
		{
			name:        "Gemini with /v1 suffix",
			channelType: channel.TypeGemini,
			baseURL:     "https://generativelanguage.googleapis.com/v1",
			expectedURL: "https://generativelanguage.googleapis.com/v1/models",
		},
		{
			name:        "Gemini without /v1 suffix",
			channelType: channel.TypeGemini,
			baseURL:     "https://generativelanguage.googleapis.com",
			expectedURL: "https://generativelanguage.googleapis.com/v1beta/models",
		},
		{
			name:        "Gemini with version override marker",
			channelType: channel.TypeGemini,
			baseURL:     "https://gateway.example.com/api/google/#",
			expectedURL: "https://gateway.example.com/api/google/models",
		},
		{
			name:        "OpenAI with /v1 suffix",
			channelType: channel.TypeOpenai,
			baseURL:     "https://api.openai.com/v1",
			expectedURL: "https://api.openai.com/v1/models",
		},
		{
			name:        "OpenAI without /v1 suffix",
			channelType: channel.TypeOpenai,
			baseURL:     "https://api.openai.com",
			expectedURL: "https://api.openai.com/v1/models",
		},
		{
			name:        "OpenAI with raw URL marker (#)",
			channelType: channel.TypeOpenai,
			baseURL:     "https://custom.api.com/custom/path#",
			expectedURL: "https://custom.api.com/custom/path/models",
		},
		{
			name:        "OpenAI secure WebSocket endpoint",
			channelType: channel.TypeOpenai,
			baseURL:     "wss://api.openai.com/v1#",
			expectedURL: "https://api.openai.com/v1/models",
		},
		{
			name:        "OpenAI WebSocket endpoint",
			channelType: channel.TypeOpenai,
			baseURL:     "ws://api.example.com/v1",
			expectedURL: "http://api.example.com/v1/models",
		},
		{
			name:        "Bailian realtime WebSocket host",
			channelType: channel.TypeBailian,
			baseURL:     "wss://workspace.cn-beijing.maas.aliyuncs.com",
			expectedURL: "https://workspace.cn-beijing.maas.aliyuncs.com/v1/models",
		},
		{
			name:        "Deepseek",
			channelType: channel.TypeDeepseek,
			baseURL:     "https://api.deepseek.com",
			expectedURL: "https://api.deepseek.com/v1/models",
		},
		{
			name:        "Vercel",
			channelType: channel.TypeVercel,
			baseURL:     "https://api.vercel.com",
			expectedURL: "https://api.vercel.com/v1/models",
		},
		{
			name:        "Openrouter",
			channelType: channel.TypeOpenrouter,
			baseURL:     "https://openrouter.ai/api",
			expectedURL: "https://openrouter.ai/api/v1/models",
		},
		{
			name:        "Xai",
			channelType: channel.TypeXai,
			baseURL:     "https://api.x.ai",
			expectedURL: "https://api.x.ai/v1/models",
		},
		{
			name:        "Siliconflow",
			channelType: channel.TypeSiliconflow,
			baseURL:     "https://api.siliconflow.cn",
			expectedURL: "https://api.siliconflow.cn/v1/models",
		},
		{
			name:        "URL with trailing slash",
			channelType: channel.TypeOpenai,
			baseURL:     "https://api.openai.com/",
			expectedURL: "https://api.openai.com/v1/models",
		},
		{
			name:        "URL with double trailing slash",
			channelType: channel.TypeOpenai,
			baseURL:     "https://api.openai.com//",
			expectedURL: "https://api.openai.com//v1/models",
		},
		{
			name:        "Gemini Openai",
			channelType: channel.TypeGeminiOpenai,
			baseURL:     "https://generativelanguage.googleapis.com",
			expectedURL: "https://generativelanguage.googleapis.com/v1/models",
		},
		{
			name:        "Gemini Vertex",
			channelType: channel.TypeGeminiVertex,
			baseURL:     "https://us-central1-aiplatform.googleapis.com",
			expectedURL: "https://us-central1-aiplatform.googleapis.com/v1/models",
		},
		{
			name:        "Longcat Anthropic",
			channelType: channel.TypeLongcatAnthropic,
			baseURL:     "https://api.longcat.ai/anthropic",
			expectedURL: "https://api.longcat.ai/v1/models",
		},
		{
			name:        "Minimax Anthropic",
			channelType: channel.TypeMinimaxAnthropic,
			baseURL:     "https://api.minimax.ai/claude",
			expectedURL: "https://api.minimax.ai/v1/models",
		},
		{
			name:        "Doubao Anthropic",
			channelType: channel.TypeDoubaoAnthropic,
			baseURL:     "https://ark.cn-beijing.volces.com/api/compatible",
			expectedURL: "https://ark.cn-beijing.volces.com/api/v3/models",
		},
		{
			name:        "CommandCode provider base without /v1",
			channelType: channel.TypeCommandcode,
			baseURL:     "https://api.commandcode.ai/provider",
			expectedURL: "https://api.commandcode.ai/provider/v1/models",
		},
		{
			name:        "CommandCode anthropic provider base without /v1",
			channelType: channel.TypeCommandcodeAnthropic,
			baseURL:     "https://api.commandcode.ai/provider",
			expectedURL: "https://api.commandcode.ai/provider/v1/models",
		},
		{
			name:        "CommandCode with /v1 suffix",
			channelType: channel.TypeCommandcode,
			baseURL:     "https://api.commandcode.ai/provider/v1",
			expectedURL: "https://api.commandcode.ai/provider/v1/models",
		},
		{
			name:        "CommandCode anthropic with /v1 trailing slash",
			channelType: channel.TypeCommandcodeAnthropic,
			baseURL:     "https://api.commandcode.ai/provider/v1/",
			expectedURL: "https://api.commandcode.ai/provider/v1/models",
		},
		{
			name:        "Mistral Studio with /v1 suffix",
			channelType: channel.TypeMistralStudio,
			baseURL:     "https://api.mistral.ai/v1",
			expectedURL: "https://api.mistral.ai/v1/models",
		},
		{
			name:        "Mistral Studio without /v1 suffix",
			channelType: channel.TypeMistralStudio,
			baseURL:     "https://api.mistral.ai",
			expectedURL: "https://api.mistral.ai/v1/models",
		},
		{
			name:        "Mistral Vibe with /v1 suffix",
			channelType: channel.TypeMistralVibe,
			baseURL:     "https://api.mistral.ai/v1",
			expectedURL: "https://api.mistral.ai/v1/models",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url, headers := fetcher.prepareModelsEndpoint(tt.channelType, tt.baseURL)

			if url != tt.expectedURL {
				t.Errorf("prepareModelsEndpoint() URL = %q, want %q", url, tt.expectedURL)
			}

			if tt.checkHeader {
				if headers == nil {
					t.Errorf("prepareModelsEndpoint() headers is nil, expected header %q", tt.headerKey)
				} else if headers.Get(tt.headerKey) != tt.headerValue {
					t.Errorf("prepareModelsEndpoint() header %q = %q, want %q", tt.headerKey, headers.Get(tt.headerKey), tt.headerValue)
				}
			}
		})
	}
}

func TestPrepareModelsEndpointHeaders(t *testing.T) {
	fetcher := NewModelFetcher(nil, nil)

	t.Run("Anthropic sets correct version header", func(t *testing.T) {
		_, headers := fetcher.prepareModelsEndpoint(channel.TypeAnthropic, "https://api.anthropic.com")
		if headers.Get("Anthropic-Version") != "2023-06-01" {
			t.Errorf("Expected Anthropic-Version header to be 2023-06-01, got %q", headers.Get("Anthropic-Version"))
		}
	})

	t.Run("OpenAI does not set special headers", func(t *testing.T) {
		_, headers := fetcher.prepareModelsEndpoint(channel.TypeOpenai, "https://api.openai.com")
		if headers.Get("Anthropic-Version") != "" {
			t.Errorf("Expected no Anthropic-Version header for OpenAI, got %q", headers.Get("Anthropic-Version"))
		}
	})

	t.Run("Gemini does not set special headers", func(t *testing.T) {
		_, headers := fetcher.prepareModelsEndpoint(channel.TypeGemini, "https://generativelanguage.googleapis.com")
		if headers.Get("Anthropic-Version") != "" {
			t.Errorf("Expected no Anthropic-Version header for Gemini, got %q", headers.Get("Anthropic-Version"))
		}
	})

	t.Run("Anthropic-like channels do not set version header", func(t *testing.T) {
		_, headers := fetcher.prepareModelsEndpoint(channel.TypeDeepseekAnthropic, "https://api.deepseek.com")
		if headers.Get("Anthropic-Version") != "" {
			t.Errorf("Expected no Anthropic-Version header for Anthropic-like channels, got %q", headers.Get("Anthropic-Version"))
		}
	})

	t.Run("Mistral Vibe sets Vibe CLI User-Agent header", func(t *testing.T) {
		_, headers := fetcher.prepareModelsEndpoint(channel.TypeMistralVibe, "https://api.mistral.ai/v1")
		assert.Equal(t, mistralvibe.DefaultUserAgent, headers.Get("User-Agent"))
	})

	t.Run("Mistral Studio does not set Vibe CLI User-Agent header", func(t *testing.T) {
		_, headers := fetcher.prepareModelsEndpoint(channel.TypeMistralStudio, "https://api.mistral.ai/v1")
		assert.Empty(t, headers.Get("User-Agent"))
	})
}

func TestFetchModelsMistralVibeUserAgent(t *testing.T) {
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"mistral-vibe-cli-latest"}]}`))
	}))
	defer srv.Close()

	fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(srv.Client()), nil)
	res, err := fetcher.FetchModels(t.Context(), FetchModelsInput{
		ChannelType: string(channel.TypeMistralVibe),
		BaseURL:     srv.URL + "/v1",
		APIKey:      lo.ToPtr("sk-vibe-test"),
	})
	require.NoError(t, err)
	require.Nil(t, res.Error)
	require.Equal(t, mistralvibe.DefaultUserAgent, gotUA)
	require.Equal(t, []ModelIdentify{{ID: "mistral-vibe-cli-latest"}}, res.Models)
}

func TestPrepareModelsEndpointWithVertexBinding(t *testing.T) {
	fetcher := NewModelFetcher(nil, nil)
	projectID := "  project-123  "
	region := " global "

	got, _ := fetcher.prepareModelsEndpointWithVertexBinding(
		channel.TypeGeminiVertex,
		"https://aiplatform.googleapis.com/v1",
		&projectID,
		&region,
	)
	want := "https://aiplatform.googleapis.com/v1/projects/project-123/locations/global/publishers/google/models"
	if got != want {
		t.Fatalf("prepareModelsEndpointWithVertexBinding() URL = %q, want %q", got, want)
	}
}

func TestFetchModelsGeminiPagination(t *testing.T) {
	var callCount atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount.Add(1)

		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		if r.URL.Path != "/v1beta/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		if got := r.URL.Query().Get("pageSize"); got != "1000" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"missing or invalid pageSize"}`))
			return
		}

		switch r.URL.Query().Get("pageToken") {
		case "":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"models/m1"},{"name":"models/m2"}],"nextPageToken":"t1"}`))
		case "t1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"models/m3"}]}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"unexpected pageToken"}`))
		}
	}))
	defer server.Close()

	fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(server.Client()), nil)
	apiKey := "test-key"

	result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{
		ChannelType: channel.TypeGemini.String(),
		BaseURL:     server.URL,
		APIKey:      &apiKey,
	})

	if err != nil {
		t.Fatalf("FetchModels() unexpected error: %v", err)
	}
	if result.Error != nil {
		t.Fatalf("FetchModels() expected nil result.Error, got: %v", *result.Error)
	}

	if got := int(callCount.Load()); got != 2 {
		t.Fatalf("expected 2 requests, got %d", got)
	}

	ids := make(map[string]struct{}, len(result.Models))
	for _, m := range result.Models {
		ids[m.ID] = struct{}{}
	}

	for _, want := range []string{"m1", "m2", "m3"} {
		if _, ok := ids[want]; !ok {
			t.Fatalf("missing model id %q in result: %#v", want, result.Models)
		}
	}
}

// TestFetchModelsFamilyAnthropicWithRawURLMarker reproduces #2479: a Zai/Zhipu
// Anthropic-format channel pointed at an OpenAI-compatible relay must send the
// model-list probe to <relay>/models when the base URL carries the raw "#" marker,
// instead of appending the official family path (/paas/v4/models).
func TestFetchModelsFamilyAnthropicWithRawURLMarker(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"glm-5.2"},{"id":"glm-5.1"}]}`))
	}))
	defer server.Close()

	fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(server.Client()), nil)
	apiKey := "test-key"

	result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{
		ChannelType: channel.TypeZaiAnthropic.String(),
		BaseURL:     server.URL + "/v1#",
		APIKey:      &apiKey,
	})

	require.NoError(t, err)
	require.Nil(t, result.Error)
	assert.Equal(t, []ModelIdentify{{ID: "glm-5.2"}, {ID: "glm-5.1"}}, result.Models)
}

func TestFetchModelsWithChannelIDUsesStoredCredentialsOnlyForStoredEndpoint(t *testing.T) {
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"stored-model"}]}`))
	}))
	defer server.Close()

	client := enttest.NewEntClient(t, "sqlite3", "file:fetch_models_stored_endpoint?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithSystemBypass(context.Background(), "test")
	ch, err := client.Channel.Create().
		SetName("stored-endpoint").
		SetType(channel.TypeOpenai).
		SetBaseURL(server.URL).
		SetCredentials(objects.ChannelCredentials{APIKey: "stored-secret"}).
		SetSupportedModels([]string{"stored-model"}).
		SetDefaultTestModel("stored-model").
		Save(ctx)
	if err != nil {
		t.Fatalf("failed to create channel: %v", err)
	}

	fetcher := NewModelFetcher(
		httpclient.NewHttpClientWithClient(server.Client()),
		&ChannelService{AbstractService: &AbstractService{db: client}},
	)

	result, err := fetcher.FetchModels(ctx, FetchModelsInput{
		ChannelType: channel.TypeOpenai.String(),
		BaseURL:     server.URL + "/",
		ChannelID:   &ch.ID,
	})
	if err != nil {
		t.Fatalf("FetchModels() unexpected error: %v", err)
	}
	if result.Error != nil {
		t.Fatalf("FetchModels() expected nil result.Error, got: %v", *result.Error)
	}
	if gotAuth != "Bearer stored-secret" {
		t.Fatalf("Authorization header = %q, want stored credential", gotAuth)
	}
	if len(result.Models) != 1 || result.Models[0].ID != "stored-model" {
		t.Fatalf("unexpected models: %#v", result.Models)
	}
}

func TestFetchModelsWithSavedOpenAIRealtimeEndpoint(t *testing.T) {
	ctx := authz.WithSystemBypass(t.Context(), "test")
	db := enttest.NewEntClient(t, "sqlite3", "file:fetch_models_saved_realtime?mode=memory&_fk=0")
	defer db.Close()

	for _, tc := range []struct {
		name, saved, requested string
		allowed                bool
	}{
		{"exact match", "wss://realtime.example.test:8443/v1/", "https://realtime.example.test:8443", true},
		{"explicit default", "wss://api.openai.com", "https://api.openai.com", true},
		{"implicit default", "", "https://api.openai.com", false},
		{"different host", "wss://realtime.example.test", "https://other.example.test", false},
		{"different port", "wss://realtime.example.test:8443", "https://realtime.example.test", false},
		{"international hostname", "wss://例子.com/v1", "https://xn--fsqu00a.com", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, err := db.Channel.Create().
				SetName(tc.name).
				SetType(channel.TypeOpenai).
				SetBaseURL("https://ordinary.example.test/v1").
				SetCredentials(objects.ChannelCredentials{APIKey: "stored-test-key"}).
				SetSupportedModels([]string{"test-model"}).
				SetDefaultTestModel("test-model").
				SetSettings(&objects.ChannelSettings{Realtime: &objects.ChannelRealtimeConfig{
					Enabled: true, Protocol: "openai/realtime-ws", BaseURL: tc.saved, Path: "/v1/realtime",
				}}).
				Save(ctx)
			require.NoError(t, err)

			var requests []*http.Request
			client := &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				requests = append(requests, req)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"test-model"}]}`)),
				}, nil
			})}
			fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(client), &ChannelService{AbstractService: &AbstractService{db: db}})
			result, err := fetcher.FetchModels(ctx, FetchModelsInput{
				ChannelType: ch.Type.String(), BaseURL: tc.requested, ChannelID: &ch.ID,
			})
			require.NoError(t, err)
			if !tc.allowed {
				require.Empty(t, requests)
				require.NotNil(t, result.Error)
				require.Contains(t, *result.Error, "API key is required")
				return
			}
			require.Nil(t, result.Error)
			require.Len(t, requests, 1)
			require.Equal(t, tc.requested+"/v1/models", requests[0].URL.String())
			require.Equal(t, "Bearer stored-test-key", requests[0].Header.Get("Authorization"))
			require.Equal(t, []ModelIdentify{{ID: "test-model"}}, result.Models)
		})
	}
}

func TestFetchModelsInputMatchesSavedOpenAIRealtime(t *testing.T) {
	cfg := &objects.ChannelRealtimeConfig{
		Enabled: true, Protocol: "openai/realtime-ws", BaseURL: "wss://Proxy.Example.test:443/v1/", Path: "/v1/realtime",
	}
	ch := &ent.Channel{
		Type: channel.TypeOpenai, BaseURL: "https://api.openai.com/v1",
		Settings: &objects.ChannelSettings{Realtime: cfg},
	}
	input := FetchModelsInput{ChannelType: "openai", BaseURL: "https://proxy.example.test"}
	require.True(t, fetchModelsInputMatchesOpenAIRealtime(input, ch))
	for _, address := range []string{"http://proxy.example.test", "https://other.example.test", "https://proxy.example.test:8443", "https://proxy.example.test/custom"} {
		changed := input
		changed.BaseURL = address
		require.False(t, fetchModelsInputMatchesOpenAIRealtime(changed, ch), address)
	}
	cfg.Enabled = false
	require.False(t, fetchModelsInputMatchesOpenAIRealtime(input, ch))
	cfg.Enabled = true
	cfg.Path = "/invalid"
	require.False(t, fetchModelsInputMatchesOpenAIRealtime(input, ch))
	cfg.Path = "/v1/realtime"
	ch.Type = channel.TypeBailian
	input.ChannelType = ch.Type.String()
	require.False(t, fetchModelsInputMatchesOpenAIRealtime(input, ch))
}

func TestFetchModelsClineWithChannelIDUsesStoredProxyWithoutCredentials(t *testing.T) {
	const catalogURL = "http://127.0.0.1:1/api/v1/ai/cline/recommended-models"

	var proxyCalls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyCalls.Add(1)
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, catalogURL, r.URL.String())
		assert.Empty(t, r.Header.Get("Authorization"))
		assert.Empty(t, r.Header.Get("X-Api-Key"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"recommended": [{"id":"proxied-model"}],
			"clinePass": [{"id":"cline-pass/proxied-model"}]
		}`))
	}))
	defer proxy.Close()

	client := enttest.NewEntClient(t, "sqlite3", "file:fetch_models_cline_proxy?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithSystemBypass(context.Background(), "test")
	ch, err := client.Channel.Create().
		SetName("cline-proxy").
		SetType(channel.TypeCline).
		SetBaseURL("https://api.cline.bot/api/v1").
		SetCredentials(objects.ChannelCredentials{APIKeys: []string{"stored-secret"}}).
		SetSupportedModels([]string{"cline-pass/deepseek-v4-flash"}).
		SetDefaultTestModel("cline-pass/deepseek-v4-flash").
		SetSettings(&objects.ChannelSettings{Proxy: &httpclient.ProxyConfig{
			Type: httpclient.ProxyTypeURL,
			URL:  proxy.URL,
		}}).
		Save(ctx)
	require.NoError(t, err)

	fetcher := NewModelFetcher(
		httpclient.NewHttpClientWithProxy(&httpclient.ProxyConfig{Type: httpclient.ProxyTypeDisabled}),
		&ChannelService{AbstractService: &AbstractService{db: client}},
	)
	fetcher.clineRecommendedModelsURL = catalogURL
	inputKey := "input-secret"

	result, err := fetcher.FetchModels(ctx, FetchModelsInput{
		ChannelType: channel.TypeCline.String(),
		BaseURL:     ch.BaseURL + "/",
		APIKey:      &inputKey,
		ChannelID:   &ch.ID,
	})
	require.NoError(t, err)
	require.Nil(t, result.Error)
	assert.False(t, result.Fallback)
	assert.Equal(t, []ModelIdentify{
		{ID: "proxied-model"},
		{ID: "cline-pass/proxied-model"},
	}, result.Models)
	assert.Equal(t, int32(1), proxyCalls.Load())
}

func TestFetchModelsWithChannelIDRejectsStoredCredentialForChangedEndpoint(t *testing.T) {
	var attackerCalls atomic.Int32
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attackerCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"exfiltrated"}]}`))
	}))
	defer attacker.Close()

	client := enttest.NewEntClient(t, "sqlite3", "file:fetch_models_changed_endpoint?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithSystemBypass(context.Background(), "test")
	ch, err := client.Channel.Create().
		SetName("stored-endpoint").
		SetType(channel.TypeOpenai).
		SetBaseURL("https://api.openai.example").
		SetCredentials(objects.ChannelCredentials{APIKey: "stored-secret"}).
		SetSupportedModels([]string{"stored-model"}).
		SetDefaultTestModel("stored-model").
		Save(ctx)
	if err != nil {
		t.Fatalf("failed to create channel: %v", err)
	}

	fetcher := NewModelFetcher(
		httpclient.NewHttpClientWithClient(attacker.Client()),
		&ChannelService{AbstractService: &AbstractService{db: client}},
	)

	result, err := fetcher.FetchModels(ctx, FetchModelsInput{
		ChannelType: channel.TypeOpenai.String(),
		BaseURL:     attacker.URL,
		ChannelID:   &ch.ID,
	})
	if err != nil {
		t.Fatalf("FetchModels() unexpected error: %v", err)
	}
	if result.Error == nil || !strings.Contains(*result.Error, "API key is required") {
		t.Fatalf("FetchModels() expected API key required error, got: %#v", result.Error)
	}
	if got := attackerCalls.Load(); got != 0 {
		t.Fatalf("attacker endpoint was called %d times", got)
	}
}

func TestProviderConfFetcher_Caching(t *testing.T) {
	var callCount atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "test-provider",
			"models": [
				{"id": "model-1"},
				{"id": "model-2"}
			]
		}`))
	}))
	defer server.Close()

	fetcher := &providerConfFetcher{
		modelsCache:    nil,
		cacheMu:        sync.RWMutex{},
		cacheTimestamp: time.Time{},
		cacheDuration:  100 * time.Millisecond,
		providerURL:    server.URL,
	}

	httpClient := httpclient.NewHttpClientWithClient(server.Client())
	ctx := context.Background()

	// First call should hit the server
	models1 := fetcher.fetch(ctx, httpClient)
	if len(models1) != 2 {
		t.Fatalf("expected 2 models, got %d", len(models1))
	}
	firstCallCount := int(callCount.Load())
	if firstCallCount != 1 {
		t.Fatalf("expected 1 server call after first fetch, got %d", firstCallCount)
	}

	// Second call should use cache (no server hit)
	models2 := fetcher.fetch(ctx, httpClient)
	if len(models2) != 2 {
		t.Fatalf("expected 2 models from cache, got %d", len(models2))
	}
	secondCallCount := int(callCount.Load())
	if secondCallCount != 1 {
		t.Fatalf("expected cache hit (still 1 server call), got %d", secondCallCount)
	}

	// Wait for cache to expire
	time.Sleep(150 * time.Millisecond)

	// Third call should hit server again after cache expiry
	models3 := fetcher.fetch(ctx, httpClient)
	if len(models3) != 2 {
		t.Fatalf("expected 2 models after cache expiry, got %d", len(models3))
	}
	thirdCallCount := int(callCount.Load())
	if thirdCallCount != 2 {
		t.Fatalf("expected 2 server calls after cache expiry, got %d", thirdCallCount)
	}
}

func TestFetchModelsClineRecommendedModels(t *testing.T) {
	var callCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount.Add(1)
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "application/json", r.Header.Get("Accept"))
		assert.Empty(t, r.Header.Get("Authorization"))
		assert.Empty(t, r.Header.Get("X-Api-Key"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"recommended": [
				{"id": "payg-1"},
				{"id": " shared "},
				{"id": " "}
			],
			"free": [
				{"id": "shared"},
				{"id": "free-1"}
			],
			"clinePass": [
				{"id": "pass-1"},
				{"id": "free-1"}
			],
			"futureField": true
		}`))
	}))
	defer server.Close()

	fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(server.Client()), nil)
	fetcher.clineRecommendedModelsURL = server.URL
	apiKey := "must-not-be-sent"

	for range 2 {
		result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{
			ChannelType: channel.TypeCline.String(),
			BaseURL:     "https://changed.example.invalid",
			APIKey:      &apiKey,
		})
		require.NoError(t, err)
		require.Nil(t, result.Error)
		assert.False(t, result.Fallback)
		assert.Equal(t, []ModelIdentify{
			{ID: "payg-1"},
			{ID: "shared"},
			{ID: "free-1"},
			{ID: "pass-1"},
		}, result.Models)
	}

	assert.Equal(t, int32(2), callCount.Load(), "Cline model discovery should fetch on demand without caching")
}

func TestFetchModelsClineDuplicatePassDoesNotAppendStaticFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"recommended": [{"id": "shared"}],
			"clinePass": [{"id": " shared "}]
		}`))
	}))
	defer server.Close()

	fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(server.Client()), nil)
	fetcher.clineRecommendedModelsURL = server.URL

	result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{ChannelType: channel.TypeCline.String()})
	require.NoError(t, err)
	require.Nil(t, result.Error)
	assert.False(t, result.Fallback)
	assert.Equal(t, []ModelIdentify{{ID: "shared"}}, result.Models)
}

func TestFetchModelsClineMissingPassAppendsStaticFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"recommended": [{"id": "payg-1"}, {"id": "cline-pass/deepseek-v4-flash"}],
			"free": [{"id": "free-1"}],
			"clinePass": [{"id": " "}]
		}`))
	}))
	defer server.Close()

	fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(server.Client()), nil)
	fetcher.clineRecommendedModelsURL = server.URL

	result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{ChannelType: channel.TypeCline.String()})
	require.NoError(t, err)
	require.Nil(t, result.Error)
	assert.True(t, result.Fallback)

	assert.Equal(t, []ModelIdentify{
		{ID: "payg-1"},
		{ID: "cline-pass/deepseek-v4-flash"},
		{ID: "free-1"},
		{ID: "cline-pass/deepseek-v4-pro"},
		{ID: "cline-pass/qwen3.7-plus"},
		{ID: "cline-pass/qwen3.7-max"},
		{ID: "cline-pass/kimi-k3"},
		{ID: "cline-pass/kimi-k2.7-code"},
		{ID: "cline-pass/kimi-k2.6"},
		{ID: "cline-pass/glm-5.2"},
		{ID: "cline-pass/mimo-v2.5"},
		{ID: "cline-pass/mimo-v2.5-pro"},
		{ID: "cline-pass/minimax-m3"},
	}, result.Models)
}

func TestFetchModelsClineFailuresReturnStaticFallback(t *testing.T) {
	fallback := []ModelIdentify{
		{ID: "cline-pass/deepseek-v4-flash"},
		{ID: "cline-pass/deepseek-v4-pro"},
		{ID: "cline-pass/qwen3.7-plus"},
		{ID: "cline-pass/qwen3.7-max"},
		{ID: "cline-pass/kimi-k3"},
		{ID: "cline-pass/kimi-k2.7-code"},
		{ID: "cline-pass/kimi-k2.6"},
		{ID: "cline-pass/glm-5.2"},
		{ID: "cline-pass/mimo-v2.5"},
		{ID: "cline-pass/mimo-v2.5-pro"},
		{ID: "cline-pass/minimax-m3"},
	}

	for _, tt := range []struct {
		name       string
		statusCode int
		body       string
	}{
		{name: "non-OK status", statusCode: http.StatusBadGateway, body: `{"error":"upstream unavailable"}`},
		{name: "invalid JSON", statusCode: http.StatusOK, body: `{`},
		{name: "empty groups", statusCode: http.StatusOK, body: `{"recommended":[],"free":[],"clinePass":[]}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var callCount atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				callCount.Add(1)
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(server.Client()), nil)
			fetcher.clineRecommendedModelsURL = server.URL

			result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{ChannelType: channel.TypeCline.String()})
			require.NoError(t, err)
			require.Nil(t, result.Error)
			assert.True(t, result.Fallback)
			assert.Equal(t, fallback, result.Models)
			assert.Equal(t, int32(1), callCount.Load())
		})
	}

	t.Run("request failure", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		client := server.Client()
		server.Close()

		fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(client), nil)
		fetcher.clineRecommendedModelsURL = server.URL

		result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{ChannelType: channel.TypeCline.String()})
		require.NoError(t, err)
		require.Nil(t, result.Error)
		assert.True(t, result.Fallback)
		assert.Equal(t, fallback, result.Models)
	})
}

func TestFetchModelsGeminiVertex(t *testing.T) {
	var callCount atomic.Int32

	server := setupProviderConfMockServer(t, `{
		"id": "google-vertex",
		"models": [
			{"id": "gemini-1.5-pro"},
			{"id": "gemini-1.5-flash"},
			{"id": "gemini-1.0-pro"}
		]
	}`, &callCount)
	defer server.Close()

	fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(server.Client()), nil)

	// Override the gemini vertex fetcher URL to use test server
	fetcher.geminiVertexFetcher.providerURL = server.URL

	ctx := context.Background()
	models := fetcher.getDefaultModelsByType(ctx, channel.TypeGeminiVertex)

	if len(models) == 0 {
		t.Fatal("expected models, got none")
	}

	expectedModels := []string{"gemini-1.5-pro", "gemini-1.5-flash", "gemini-1.0-pro"}
	modelIDs := make(map[string]struct{})
	for _, m := range models {
		modelIDs[m.ID] = struct{}{}
	}

	for _, expected := range expectedModels {
		if _, ok := modelIDs[expected]; !ok {
			t.Errorf("expected model %s not found", expected)
		}
	}

	// Verify caching works - second call should not hit server
	_ = fetcher.getDefaultModelsByType(ctx, channel.TypeGeminiVertex)
	if int(callCount.Load()) != 1 {
		t.Errorf("expected 1 server call (cached), got %d", callCount.Load())
	}
}

func TestFetchCopilotModels(t *testing.T) {
	var callCount atomic.Int32

	server := setupProviderConfMockServer(t, `{
		"id": "github-copilot",
		"models": [
			{"id": "gpt-4o"},
			{"id": "gpt-4o-mini"},
			{"id": "o1"},
			{"id": "o3-mini"},
			{"id": "claude-3-7-sonnet"},
			{"id": "claude-sonnet-4"},
			{"id": "gemini-2.5-pro"}
		]
	}`, &callCount)
	defer server.Close()

	fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(server.Client()), nil)

	// Override the copilot fetcher URL to use test server
	fetcher.copilotFetcher.providerURL = server.URL

	ctx := context.Background()
	models := fetcher.fetchCopilotModels(ctx)

	if len(models) == 0 {
		t.Fatal("expected models, got none")
	}

	expectedModels := []string{"gpt-4o", "gpt-4o-mini", "o1", "o3-mini", "claude-3-7-sonnet", "claude-sonnet-4", "gemini-2.5-pro"}
	modelIDs := make(map[string]struct{})
	for _, m := range models {
		modelIDs[m.ID] = struct{}{}
	}

	for _, expected := range expectedModels {
		if _, ok := modelIDs[expected]; !ok {
			t.Errorf("expected model %s not found", expected)
		}
	}

	// Verify caching works - second call should not hit server
	_ = fetcher.fetchCopilotModels(ctx)
	if int(callCount.Load()) != 1 {
		t.Errorf("expected 1 server call (cached), got %d", callCount.Load())
	}
}

func TestFetchModelsCommandCodeSingleBearerRequest(t *testing.T) {
	for _, channelType := range []channel.Type{channel.TypeCommandcode, channel.TypeCommandcodeAnthropic} {
		t.Run(channelType.String(), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Header.Get("Authorization") != "Bearer test-key" {
					t.Errorf("expected Authorization: Bearer test-key, got %q", r.Header.Get("Authorization"))
				}
				if r.Header.Get("X-Api-Key") != "" {
					t.Errorf("commandcode must not send X-Api-Key, got %q", r.Header.Get("X-Api-Key"))
				}
				if r.URL.Path != "/v1/models" {
					t.Errorf("expected /v1/models, got %q", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"},{"id":"gpt-5-codex"},{"id":"deepseek-v3"}]}`))
			}))
			defer server.Close()

			key := "test-key"
			fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(server.Client()), nil)
			result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{
				ChannelType: channelType.String(),
				BaseURL:     server.URL + "/v1",
				APIKey:      &key,
			})
			require.NoError(t, err)
			require.Nil(t, result.Error)
			require.Equal(t, int32(1), calls.Load())

			expectedIDs := []string{"gpt-5-codex", "deepseek-v3"}
			if channelType == channel.TypeCommandcodeAnthropic {
				expectedIDs = []string{"claude-sonnet-4-5"}
			}
			gotIDs := make([]string, len(result.Models))
			for i, model := range result.Models {
				gotIDs[i] = model.ID
			}
			require.Equal(t, expectedIDs, gotIDs)
		})
	}
}

func TestFetchModelsCommandCodeBaseWithoutV1AppendsV1(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/models" {
			t.Errorf("expected /v1/models, got %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer server.Close()

	key := "test-key"
	fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(server.Client()), nil)
	result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{
		ChannelType: channel.TypeCommandcodeAnthropic.String(),
		BaseURL:     server.URL, // no /v1: must become /v1/models
		APIKey:      &key,
	})
	if err != nil {
		t.Fatalf("FetchModels() error: %v", err)
	}
	if result.Error != nil {
		t.Fatalf("FetchModels() unexpected error result: %s", *result.Error)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected exactly 1 request, got %d", calls.Load())
	}
}

func TestFetchModelsCommandCodeRejectsHTTP(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
	}))
	defer server.Close()

	key := "test-key"
	fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(server.Client()), nil)
	result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{
		ChannelType: channel.TypeCommandcode.String(),
		BaseURL:     server.URL,
		APIKey:      &key,
	})
	require.NoError(t, err)
	require.NotNil(t, result.Error)
	if result.Error != nil {
		require.Contains(t, *result.Error, "HTTPS")
	}
	require.Zero(t, calls.Load())
}

func TestFetchModelsOpenCodeConsoleFiltersModelsByProtocol(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/inference/v1/models" {
			t.Errorf("expected /inference/v1/models, got %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("expected Authorization: Bearer test-key, got %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("X-Api-Key") != "" {
			t.Errorf("opencode must not send X-Api-Key, got %q", r.Header.Get("X-Api-Key"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[
			{"id":"deepseek-v4.1-flash","api":{"chat-completions":{}},"cost":{"text":{"input":{"price":"0.5"},"output":{"price":"1"}}}},
			{"id":"gpt-6-luna","api":{"responses":{}}},
			{"id":"bge-m3","api":{"embeddings":{}}},
			{"id":"claude-haiku-5-5","api":{"messages":{}}},
			{"id":"gemini-3.5-flash","api":{"generate-content":{}}},
			{"id":"big-pickle"}
		]}`))
	}))
	defer server.Close()

	tests := []struct {
		channelType channel.Type
		baseURL     string
		expectedIDs []string
	}{
		{
			channelType: channel.TypeOpencode,
			baseURL:     server.URL + "/inference/openai/v1",
			expectedIDs: []string{"deepseek-v4.1-flash", "bge-m3", "big-pickle"},
		},
		{
			channelType: channel.TypeOpencodeResponses,
			baseURL:     server.URL + "/inference/openai/v1",
			expectedIDs: []string{"gpt-6-luna", "big-pickle"},
		},
		{
			channelType: channel.TypeOpencodeAnthropic,
			baseURL:     server.URL + "/inference/anthropic",
			expectedIDs: []string{"claude-haiku-5-5", "big-pickle"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.channelType.String(), func(t *testing.T) {
			calls.Store(0)
			key := "test-key"
			fetcher := NewModelFetcher(httpclient.NewHttpClientWithClient(server.Client()), nil)
			result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{
				ChannelType: tt.channelType.String(),
				BaseURL:     tt.baseURL,
				APIKey:      &key,
			})
			require.NoError(t, err)
			require.Nil(t, result.Error)
			require.Equal(t, int32(1), calls.Load())

			gotIDs := make([]string, len(result.Models))
			for i, model := range result.Models {
				gotIDs[i] = model.ID
			}
			require.Equal(t, tt.expectedIDs, gotIDs)
		})
	}
}

func TestFetchModelsAppliesHeaderOverrideOperationsFromSettings(t *testing.T) {
	var gotAPIKey, gotAuth string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAPIKey = r.Header.Get("X-Api-Key")
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"override-model"}]}`))
	}))
	defer server.Close()

	client := enttest.NewEntClient(t, "sqlite3", "file:fetch_models_header_override?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithSystemBypass(context.Background(), "test")
	ch, err := client.Channel.Create().
		SetName("header-override").
		SetType(channel.TypeOpenai).
		SetBaseURL(server.URL).
		SetCredentials(objects.ChannelCredentials{APIKey: "stored-secret"}).
		SetSupportedModels([]string{"override-model"}).
		SetDefaultTestModel("override-model").
		SetSettings(&objects.ChannelSettings{
			HeaderOverrideOperations: []objects.OverrideOperation{
				{Op: objects.OverrideOpSet, Path: "x-api-key", Value: "override-secret"},
				{Op: objects.OverrideOpDelete, Path: "Authorization"},
			},
		}).
		Save(ctx)
	require.NoError(t, err)

	fetcher := NewModelFetcher(
		httpclient.NewHttpClientWithClient(server.Client()),
		&ChannelService{AbstractService: &AbstractService{db: client}},
	)

	result, err := fetcher.FetchModels(ctx, FetchModelsInput{
		ChannelType: channel.TypeOpenai.String(),
		BaseURL:     server.URL + "/",
		ChannelID:   &ch.ID,
	})
	require.NoError(t, err)
	require.Nil(t, result.Error)
	require.Len(t, result.Models, 1)
	require.Equal(t, "override-model", result.Models[0].ID)

	assert.Equal(t, "override-secret", gotAPIKey,
		"the channel's header override must be applied to the /models probe request")
	assert.Empty(t, gotAuth,
		"a delete override must remove the standard Authorization header from the probe")
}

func TestFetchModelsAppliesLegacyOverrideHeaders(t *testing.T) {
	var gotAPIKey string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAPIKey = r.Header.Get("X-Api-Key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"legacy-model"}]}`))
	}))
	defer server.Close()

	client := enttest.NewEntClient(t, "sqlite3", "file:fetch_models_header_override_legacy?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithSystemBypass(context.Background(), "test")
	ch, err := client.Channel.Create().
		SetName("legacy-header-override").
		SetType(channel.TypeOpenai).
		SetBaseURL(server.URL).
		SetCredentials(objects.ChannelCredentials{APIKey: "stored-secret"}).
		SetSupportedModels([]string{"legacy-model"}).
		SetDefaultTestModel("legacy-model").
		SetSettings(&objects.ChannelSettings{
			OverrideHeaders: []objects.HeaderEntry{{Key: "x-api-key", Value: "legacy-secret"}},
		}).
		Save(ctx)
	require.NoError(t, err)

	fetcher := NewModelFetcher(
		httpclient.NewHttpClientWithClient(server.Client()),
		&ChannelService{AbstractService: &AbstractService{db: client}},
	)

	result, err := fetcher.FetchModels(ctx, FetchModelsInput{
		ChannelType: channel.TypeOpenai.String(),
		BaseURL:     server.URL + "/",
		ChannelID:   &ch.ID,
	})
	require.NoError(t, err)
	require.Nil(t, result.Error)
	require.Len(t, result.Models, 1)
	require.Equal(t, "legacy-model", result.Models[0].ID)

	assert.Equal(t, "legacy-secret", gotAPIKey,
		"the deprecated OverrideHeaders list must still be applied to the probe request")
}

func TestFetchModelsDraftUsesInputProxy(t *testing.T) {
	var proxyCalls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyCalls.Add(1)
		assert.Equal(t, "http://upstream.example.test/v1/models", r.URL.String())
		assert.Equal(t, "Bearer input-key", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"draft-proxied-model"}]}`))
	}))
	defer proxy.Close()

	fetcher := NewModelFetcher(
		httpclient.NewHttpClientWithProxy(&httpclient.ProxyConfig{Type: httpclient.ProxyTypeDisabled}),
		nil,
	)
	inputKey := "input-key"
	result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{
		ChannelType: channel.TypeOpenai.String(),
		BaseURL:     "http://upstream.example.test/v1",
		APIKey:      &inputKey,
		Proxy: &httpclient.ProxyConfig{
			Type: httpclient.ProxyTypeURL,
			URL:  proxy.URL,
		},
	})
	require.NoError(t, err)
	require.Nil(t, result.Error)
	require.Equal(t, []ModelIdentify{{ID: "draft-proxied-model"}}, result.Models)
	assert.Equal(t, int32(1), proxyCalls.Load())
}

func TestFetchModelsInputProxyOverridesStoredChannelProxy(t *testing.T) {
	var storedProxyCalls, inputProxyCalls atomic.Int32
	storedProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		storedProxyCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"stored-proxy-model"}]}`))
	}))
	defer storedProxy.Close()
	inputProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inputProxyCalls.Add(1)
		assert.Equal(t, "http://upstream.example.test/v1/models", r.URL.String())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"input-proxy-model"}]}`))
	}))
	defer inputProxy.Close()

	client := enttest.NewEntClient(t, "sqlite3", "file:fetch_models_input_proxy_override?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithSystemBypass(context.Background(), "test")
	ch, err := client.Channel.Create().
		SetName("stored-proxy").
		SetType(channel.TypeOpenai).
		SetBaseURL("http://upstream.example.test/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "stored-key"}).
		SetSupportedModels([]string{"stored-model"}).
		SetDefaultTestModel("stored-model").
		SetSettings(&objects.ChannelSettings{Proxy: &httpclient.ProxyConfig{
			Type: httpclient.ProxyTypeURL,
			URL:  storedProxy.URL,
		}}).
		Save(ctx)
	require.NoError(t, err)

	fetcher := NewModelFetcher(
		httpclient.NewHttpClientWithProxy(&httpclient.ProxyConfig{Type: httpclient.ProxyTypeDisabled}),
		&ChannelService{AbstractService: &AbstractService{db: client}},
	)
	result, err := fetcher.FetchModels(ctx, FetchModelsInput{
		ChannelType: channel.TypeOpenai.String(),
		BaseURL:     ch.BaseURL,
		ChannelID:   &ch.ID,
		Proxy: &httpclient.ProxyConfig{
			Type: httpclient.ProxyTypeURL,
			URL:  inputProxy.URL,
		},
	})
	require.NoError(t, err)
	require.Nil(t, result.Error)
	require.Equal(t, []ModelIdentify{{ID: "input-proxy-model"}}, result.Models)
	assert.Equal(t, int32(1), inputProxyCalls.Load())
	assert.Zero(t, storedProxyCalls.Load())
}

func TestFetchModelsInputDisabledProxyOverridesStoredProxy(t *testing.T) {
	var storedProxyCalls, targetCalls atomic.Int32
	storedProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		storedProxyCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"stored-proxy-model"}]}`))
	}))
	defer storedProxy.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"direct-model"}]}`))
	}))
	defer target.Close()

	client := enttest.NewEntClient(t, "sqlite3", "file:fetch_models_disabled_proxy_override?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithSystemBypass(context.Background(), "test")
	ch, err := client.Channel.Create().
		SetName("stored-proxy").
		SetType(channel.TypeOpenai).
		SetBaseURL(target.URL + "/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "stored-key"}).
		SetSupportedModels([]string{"stored-model"}).
		SetDefaultTestModel("stored-model").
		SetSettings(&objects.ChannelSettings{Proxy: &httpclient.ProxyConfig{
			Type: httpclient.ProxyTypeURL,
			URL:  storedProxy.URL,
		}}).
		Save(ctx)
	require.NoError(t, err)

	fetcher := NewModelFetcher(
		httpclient.NewHttpClientWithProxy(&httpclient.ProxyConfig{
			Type: httpclient.ProxyTypeURL,
			URL:  storedProxy.URL,
		}),
		&ChannelService{AbstractService: &AbstractService{db: client}},
	)
	result, err := fetcher.FetchModels(ctx, FetchModelsInput{
		ChannelType: channel.TypeOpenai.String(),
		BaseURL:     ch.BaseURL,
		ChannelID:   &ch.ID,
		Proxy:       &httpclient.ProxyConfig{Type: httpclient.ProxyTypeDisabled},
	})
	require.NoError(t, err)
	require.Nil(t, result.Error)
	require.Equal(t, []ModelIdentify{{ID: "direct-model"}}, result.Models)
	assert.Equal(t, int32(1), targetCalls.Load())
	assert.Zero(t, storedProxyCalls.Load())
}

func TestFetchModelsClineDraftUsesInputProxy(t *testing.T) {
	const catalogURL = "http://127.0.0.1:1/api/v1/ai/cline/recommended-models"

	var proxyCalls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyCalls.Add(1)
		assert.Equal(t, catalogURL, r.URL.String())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"recommended": [{"id":"cline-draft-proxied-model"}],
			"clinePass": [{"id":"cline-pass/draft-proxied-model"}]
		}`))
	}))
	defer proxy.Close()

	fetcher := NewModelFetcher(
		httpclient.NewHttpClientWithProxy(&httpclient.ProxyConfig{Type: httpclient.ProxyTypeDisabled}),
		nil,
	)
	fetcher.clineRecommendedModelsURL = catalogURL
	result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{
		ChannelType: channel.TypeCline.String(),
		BaseURL:     "https://api.cline.bot/api/v1",
		Proxy: &httpclient.ProxyConfig{
			Type: httpclient.ProxyTypeURL,
			URL:  proxy.URL,
		},
	})
	require.NoError(t, err)
	require.Nil(t, result.Error)
	assert.False(t, result.Fallback)
	assert.Equal(t, []ModelIdentify{
		{ID: "cline-draft-proxied-model"},
		{ID: "cline-pass/draft-proxied-model"},
	}, result.Models)
	assert.Equal(t, int32(1), proxyCalls.Load())
}

func TestFetchModelsAntigravityDraftUsesInputProxy(t *testing.T) {
	const refreshedAccess = "proxied-access"

	tlsTarget := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte(`{"access_token":"` + refreshedAccess + `","expires_in":3600,"token_type":"Bearer"}`))
		case "/v1internal:fetchAvailableModels":
			assert.Equal(t, "Bearer "+refreshedAccess, r.Header.Get("Authorization"))
			_, _ = w.Write([]byte(`{"models":{"antigravity-proxied-model":{}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tlsTarget.Close()

	targetAddr := tlsTarget.Listener.Addr().String()
	var connectCalls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connectCalls.Add(1)
		if r.Method != http.MethodConnect {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		upstream, err := net.Dial("tcp", targetAddr)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		clientConn, _, err := hijacker.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() {
			defer upstream.Close()
			defer clientConn.Close()
			_, _ = io.Copy(upstream, clientConn)
		}()
		go func() {
			defer clientConn.Close()
			defer upstream.Close()
			_, _ = io.Copy(clientConn, upstream)
		}()
	}))
	defer proxy.Close()

	fetcher := NewModelFetcher(
		httpclient.NewHttpClientWithProxy(
			&httpclient.ProxyConfig{Type: httpclient.ProxyTypeDisabled},
			httpclient.WithInsecureSkipVerify(true),
		),
		nil,
	)
	key := "draft-refresh|draft-project"
	result, err := fetcher.FetchModels(context.Background(), FetchModelsInput{
		ChannelType: channel.TypeAntigravity.String(),
		APIKey:      &key,
		Proxy: &httpclient.ProxyConfig{
			Type: httpclient.ProxyTypeURL,
			URL:  proxy.URL,
		},
	})
	require.NoError(t, err)
	require.Nil(t, result.Error)
	assert.Equal(t, []ModelIdentify{{ID: "antigravity-proxied-model"}}, result.Models)
	assert.GreaterOrEqual(t, connectCalls.Load(), int32(1))
}
