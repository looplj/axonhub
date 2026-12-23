// 职责: 验证单一 Vercel AI Gateway 渠道的多协议内置出站、WebSocket 传输、TypeSafe 根路径对齐与模型目录拉取。
// 关联文件:
//   internal/server/biz/channel_llm.go
//   internal/server/biz/channel_endpoint.go
//   internal/server/biz/model_fetcher_vercel.go
//   internal/server/biz/model_pricing_extractor.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md

package biz

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/jina"
	"github.com/looplj/axonhub/llm/transformer/openai/decisions"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/looplj/axonhub/llm/transformer/typesafe"
	verceltransformer "github.com/looplj/axonhub/llm/transformer/vercel"
)

func TestVercelChannel_BuildMultiProtocolOutbounds(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(context.Background())
	svc := NewChannelServiceForTest(client)

	t.Run("default peer endpoints cover Chat, Responses, Anthropic Messages, Decisions, and Rerank", func(t *testing.T) {
		ch := client.Channel.Create().
			SetName("Vercel Unified").
			SetType(channel.TypeVercel).
			SetCredentials(objects.ChannelCredentials{APIKey: "test-token"}).
			SetSupportedModels([]string{"zai/glm-5.3", "cohere/rerank-v3.5", "typesafe-ai/jev"}).
			SetDefaultTestModel("zai/glm-5.3").
			SaveX(ctx)

		built, err := svc.buildChannelWithOutbounds(ch)
		require.NoError(t, err)
		t.Cleanup(func() { stopChannelOutbounds(built) })

		_, ok := built.Outbound.(*verceltransformer.OutboundTransformer)
		require.True(t, ok)
		require.True(t, ch.Type.SupportsAnthropicNativeTools())

		chatReq, err := built.Outbound.TransformRequest(ctx, &llm.Request{
			Model: "zai/glm-5.3",
			Messages: []llm.Message{
				{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("")}},
			},
		})
		require.NoError(t, err)
		require.Equal(t, "https://ai-gateway.vercel.sh/v1/chat/completions", chatReq.URL)
		require.Contains(t, string(chatReq.Body), `[{"type":"text","text":""}]`)

		respOut, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIResponse.String())
		require.NoError(t, err)
		_, ok = respOut.(*responses.OutboundTransformer)
		require.True(t, ok)

		anthOutRaw, err := BuildOutboundByAPIFormat(built, llm.APIFormatAnthropicMessage.String())
		require.NoError(t, err)
		anthOut, ok := anthOutRaw.(*anthropic.OutboundTransformer)
		require.True(t, ok)
		require.Equal(t, anthropic.PlatformVercel, anthOut.GetConfig().Type)

		anthReq, err := anthOut.TransformRequest(ctx, &llm.Request{
			Model:     "zai/glm-5.3",
			MaxTokens: lo.ToPtr(int64(128)),
			Messages: []llm.Message{
				{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
			},
		})
		require.NoError(t, err)
		require.Equal(t, "https://ai-gateway.vercel.sh/v1/messages", anthReq.URL)
		require.NotNil(t, anthReq.Auth)
		require.Equal(t, httpclient.AuthTypeBearer, anthReq.Auth.Type)
		require.Equal(t, "test-token", anthReq.Auth.APIKey)

		decOutRaw, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIDecisions.String())
		require.NoError(t, err)
		_, ok = decOutRaw.(*decisions.OutboundTransformer)
		require.True(t, ok)

		rerankOutRaw, err := BuildOutboundByAPIFormat(built, llm.APIFormatJinaRerank.String())
		require.NoError(t, err)
		rerankOut, ok := rerankOutRaw.(*jina.OutboundTransformer)
		require.True(t, ok)
		rerankReq, err := rerankOut.TransformRequest(ctx, &llm.Request{
			Model:       "cohere/rerank-v3.5",
			RequestType: llm.RequestTypeRerank,
			APIFormat:   llm.APIFormatJinaRerank,
			Rerank: &llm.RerankRequest{
				Query:     "capital of US",
				Documents: []string{"Carson City", "Washington, D.C."},
			},
		})
		require.NoError(t, err)
		require.Equal(t, "https://ai-gateway.vercel.sh/v1/rerank", rerankReq.URL)
	})

	t.Run("custom Responses WebSocket transport on single vercel channel", func(t *testing.T) {
		wsCh := client.Channel.Create().
			SetName("Vercel Responses WS").
			SetType(channel.TypeVercel).
			SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
			SetSupportedModels([]string{"openai/gpt-5.4-nano"}).
			SetDefaultTestModel("openai/gpt-5.4-nano").
			SetEndpoints([]objects.ChannelEndpoint{
				{
					APIFormat: llm.APIFormatOpenAIResponse.String(),
					Transport: objects.ChannelEndpointTransportWebSocket,
				},
			}).
			SaveX(ctx)

		builtWS, err := svc.buildChannelWithOutbounds(wsCh)
		require.NoError(t, err)
		t.Cleanup(func() { stopChannelOutbounds(builtWS) })

		wsOut, err := BuildOutboundByAPIFormat(builtWS, llm.APIFormatOpenAIResponse.String())
		require.NoError(t, err)
		custom, ok := wsOut.(pipeline.ChannelCustomizedExecutor)
		require.True(t, ok)
		_, isWSExec := custom.CustomizeExecutor(nil).(*responses.WebSocketExecutor)
		require.True(t, isWSExec)
	})

	t.Run("opt-in TypeSafe System One aligns /v1 base URL to /typesafe/v1 while respecting external overrides", func(t *testing.T) {
		cases := []struct {
			name       string
			channelURL string
			ep         objects.ChannelEndpoint
			wantURL    string
		}{
			{
				name:       "default channel URL without custom endpoint URL",
				channelURL: "https://ai-gateway.vercel.sh/v1",
				ep:         objects.ChannelEndpoint{APIFormat: llm.APIFormatTypeSafeSystemOne.String()},
				wantURL:    "https://ai-gateway.vercel.sh/typesafe/v1/systemone",
			},
			{
				name:       "coding-agent surface channel URL replaces suffix cleanly",
				channelURL: "https://ai-gateway.vercel.sh/claude-code/v1",
				ep:         objects.ChannelEndpoint{APIFormat: llm.APIFormatTypeSafeSystemOne.String()},
				wantURL:    "https://ai-gateway.vercel.sh/typesafe/v1/systemone",
			},
			{
				name:       "custom Vercel relay /v1 URL with trailing slash mismatch in endpoint URL",
				channelURL: "https://vercel-proxy.example.com/gw/v1",
				ep: objects.ChannelEndpoint{
					APIFormat: llm.APIFormatTypeSafeSystemOne.String(),
					BaseURL:   "https://vercel-proxy.example.com/gw/v1/",
				},
				wantURL: "https://vercel-proxy.example.com/gw/typesafe/v1/systemone",
			},
			{
				name:       "explicit official /typesafe endpoint URL",
				channelURL: "https://ai-gateway.vercel.sh/v1",
				ep: objects.ChannelEndpoint{
					APIFormat: llm.APIFormatTypeSafeSystemOne.String(),
					BaseURL:   "https://ai-gateway.vercel.sh/typesafe",
				},
				wantURL: "https://ai-gateway.vercel.sh/typesafe/v1/systemone",
			},
			{
				name:       "explicit external TypeSafe upstream URL is preserved",
				channelURL: "https://ai-gateway.vercel.sh/v1",
				ep: objects.ChannelEndpoint{
					APIFormat: llm.APIFormatTypeSafeSystemOne.String(),
					BaseURL:   "https://api.typesafe.ai/v1",
				},
				wantURL: "https://api.typesafe.ai/v1/systemone",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				tsCh := client.Channel.Create().
					SetName("Vercel TypeSafe " + tc.name).
					SetType(channel.TypeVercel).
					SetBaseURL(tc.channelURL).
					SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
					SetSupportedModels([]string{"typesafe-ai/jev"}).
					SetDefaultTestModel("typesafe-ai/jev").
					SetEndpoints([]objects.ChannelEndpoint{tc.ep}).
					SaveX(ctx)

				built, err := svc.buildChannelWithOutbounds(tsCh)
				require.NoError(t, err)
				t.Cleanup(func() { stopChannelOutbounds(built) })

				tsOutRaw, err := BuildOutboundByAPIFormat(built, llm.APIFormatTypeSafeSystemOne.String())
				require.NoError(t, err)
				tsOut, ok := tsOutRaw.(*typesafe.OutboundTransformer)
				require.True(t, ok)

				req, err := tsOut.TransformRequest(ctx, &llm.Request{
					Model:       "typesafe-ai/jev",
					RequestType: llm.RequestTypeSystemOne,
					APIFormat:   llm.APIFormatTypeSafeSystemOne,
					SystemOne: &llm.SystemOneRequest{
						State: "double charge",
						Questions: map[string]llm.SystemOneQuestion{
							"refund": {Type: "noul", Instructions: "refund?"},
						},
					},
				})
				require.NoError(t, err)
				require.Equal(t, tc.wantURL, req.URL)
			})
		}
	})
}

func TestModelFetcher_Vercel(t *testing.T) {
	t.Run("filters ineligible models via include_availability and extracts pricing", func(t *testing.T) {
		hc := httpclient.NewHttpClientWithClient(&http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "Bearer test-key", req.Header.Get("Authorization"))
				require.Equal(t, "https://ai-gateway.vercel.sh/v1/models?include_availability", req.URL.String())
				body := `{"data":[
					{"id":"zai/glm-5.3","type":"language","token_pass":true,"pricing":{"input":"0.0000014","output":"0.0000044"},"model_eligibility":{"status":"eligible"}},
					{"id":"openai/text-embedding-3-small","type":"embedding","model_eligibility":{"status":"eligible"}},
					{"id":"cohere/rerank-v3.5","type":"reranking","model_eligibility":{"status":"eligible"}},
					{"id":"anthropic/claude-opus-4.6-fast","type":"language","model_eligibility":{"status":"ineligible","reason":"byok_required"}},
					{"id":"openai/gpt-5.4","type":"language","model_eligibility":{"status":"ineligible","reason":"token_pass_key_scope"}}
				]}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			}),
		})

		fetcher := NewModelFetcher(hc, nil)
		res, err := fetcher.FetchModels(context.Background(), FetchModelsInput{
			ChannelType: channel.TypeVercel.String(),
			BaseURL:     "https://ai-gateway.vercel.sh/v1",
			APIKey:      lo.ToPtr("test-key"),
		})
		require.NoError(t, err)
		require.Nil(t, res.Error)
		require.Equal(t, []string{"zai/glm-5.3", "openai/text-embedding-3-small", "cohere/rerank-v3.5"}, lo.Map(res.Models, func(m ModelIdentify, _ int) string {
			return m.ID
		}))
		require.NotNil(t, res.Models[0].Pricing)
	})

	t.Run("falls back to coding-agent models on 429 for Token Pass-scoped key", func(t *testing.T) {
		hc := httpclient.NewHttpClientWithClient(&http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.String() {
				case "https://ai-gateway.vercel.sh/v1/models?include_availability":
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Header:     http.Header{"Retry-After": {"60"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited"}}`)),
					}, nil
				case "https://ai-gateway.vercel.sh/coding-agent/v1/models":
					body := `{"data":[
						{"id":"zai/glm-5.3","type":"language","token_pass":true},
						{"id":"deepseek/deepseek-v4.1-flash","type":"language","token_pass":true}
					]}`
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(body)),
					}, nil
				default:
					t.Fatalf("unexpected URL: %s", req.URL.String())
					return nil, nil
				}
			}),
		})

		fetcher := NewModelFetcher(hc, nil)
		res, err := fetcher.FetchModels(context.Background(), FetchModelsInput{
			ChannelType: channel.TypeVercel.String(),
			BaseURL:     "https://ai-gateway.vercel.sh/v1",
			APIKey:      lo.ToPtr("scoped-key"),
		})
		require.NoError(t, err)
		require.Nil(t, res.Error)
		require.Equal(t, []string{"zai/glm-5.3", "deepseek/deepseek-v4.1-flash"}, lo.Map(res.Models, func(m ModelIdentify, _ int) string {
			return m.ID
		}))
	})

	t.Run("returns empty list when coding-agent catalog is empty on unsubscribed scoped key and marks periodic 429 fallback", func(t *testing.T) {
		emptyHC := httpclient.NewHttpClientWithClient(&http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.String() {
				case "https://ai-gateway.vercel.sh/v1/models?include_availability":
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited"}}`)),
					}, nil
				case "https://ai-gateway.vercel.sh/coding-agent/v1/models":
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"data":[]}`)),
					}, nil
				default:
					t.Fatalf("must not fall back to plain /v1/models when coding-agent returns empty: %s", req.URL.String())
					return nil, nil
				}
			}),
		})
		emptyRes, err := NewModelFetcher(emptyHC, nil).FetchModels(context.Background(), FetchModelsInput{
			ChannelType: channel.TypeVercel.String(),
			BaseURL:     "https://ai-gateway.vercel.sh/v1",
			APIKey:      lo.ToPtr("unsubscribed-scoped-key"),
		})
		require.NoError(t, err)
		require.Empty(t, emptyRes.Models)

		std429HC := httpclient.NewHttpClientWithClient(&http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.String() {
				case "https://ai-gateway.vercel.sh/v1/models?include_availability":
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited"}}`)),
					}, nil
				case "https://ai-gateway.vercel.sh/coding-agent/v1/models":
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"zai/glm-5.3","token_pass":true},{"id":"openai/gpt-5.4","token_pass":false}]}`)),
					}, nil
				case "https://ai-gateway.vercel.sh/v1/models":
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"zai/glm-5.3"},{"id":"openai/gpt-5.4"}]}`)),
					}, nil
				default:
					t.Fatalf("unexpected URL: %s", req.URL.String())
					return nil, nil
				}
			}),
		})
		periodicRes, err := NewModelFetcher(std429HC, nil).fetchModels(context.Background(), FetchModelsInput{
			ChannelType: channel.TypeVercel.String(),
			BaseURL:     "https://ai-gateway.vercel.sh/v1",
			APIKey:      lo.ToPtr("std-key"),
		}, syncModelsPeriodically)
		require.NoError(t, err)
		require.True(t, periodicRes.Fallback)
		require.NotNil(t, periodicRes.FallbackReason)
		require.Equal(t, catalogUnavailable, *periodicRes.FallbackReason)

		manualSyncRes, err := NewModelFetcher(std429HC, nil).fetchModels(context.Background(), FetchModelsInput{
			ChannelType: channel.TypeVercel.String(),
			BaseURL:     "https://ai-gateway.vercel.sh/v1",
			APIKey:      lo.ToPtr("std-key"),
		}, syncModelsNow)
		require.NoError(t, err)
		require.True(t, manualSyncRes.Fallback, "manual SyncChannelModels must also skip overwriting DB when 429 degrades to unfiltered /v1/models")

		previewRes, err := NewModelFetcher(std429HC, nil).FetchModels(context.Background(), FetchModelsInput{
			ChannelType: channel.TypeVercel.String(),
			BaseURL:     "https://ai-gateway.vercel.sh/v1",
			APIKey:      lo.ToPtr("std-key"),
		})
		require.NoError(t, err)
		require.False(t, previewRes.Fallback, "interactive previewModels still displays models in the picker without fallback banner")

		// Malformed 200 JSON envelopes ({}, {"data":null}, {"error":"temporary"}) on coding-agent
		// or primary /v1/models must NEVER be treated as an authoritative empty catalog.
		for _, badBody := range []string{`{}`, `{"data":null}`, `{"error":"temporary"}`} {
			badHC := httpclient.NewHttpClientWithClient(&http.Client{
				Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					switch req.URL.String() {
					case "https://ai-gateway.vercel.sh/v1/models?include_availability":
						return &http.Response{
							StatusCode: http.StatusTooManyRequests,
							Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited"}}`)),
						}, nil
					case "https://ai-gateway.vercel.sh/coding-agent/v1/models":
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(badBody)),
						}, nil
					case "https://ai-gateway.vercel.sh/v1/models":
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(badBody)),
						}, nil
					default:
						t.Fatalf("unexpected URL: %s", req.URL.String())
						return nil, nil
					}
				}),
			})
			badRes, fetchErr := NewModelFetcher(badHC, nil).fetchModels(context.Background(), FetchModelsInput{
				ChannelType: channel.TypeVercel.String(),
				BaseURL:     "https://ai-gateway.vercel.sh/v1",
				APIKey:      lo.ToPtr("std-key"),
			}, syncModelsNow)
			require.NoError(t, fetchErr)
			require.NotNil(t, badRes.Error, "malformed 200 body %s must produce a fetch error instead of wiping synced models", badBody)
		}

		insecureRes, err := NewModelFetcher(std429HC, nil).FetchModels(context.Background(), FetchModelsInput{
			ChannelType: channel.TypeVercel.String(),
			BaseURL:     "http://ai-gateway.vercel.sh/v1",
			APIKey:      lo.ToPtr("std-key"),
		})
		require.NoError(t, err)
		require.NotNil(t, insecureRes.Error)
		require.Contains(t, *insecureRes.Error, "HTTPS")
	})
}

func TestVercelChannel_ModelSyncRejectsMalformedItemsAndPreservesSQLiteConfig(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:vercel_model_sync_strict?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	var (
		availStatus atomic.Int32
		availBody   atomic.Value
		caBody      atomic.Value
	)
	availStatus.Store(http.StatusOK)
	availBody.Store(`{"data":[{}]}`)
	caBody.Store(`{"data":[{}]}`)

	hc := httpclient.NewHttpClientWithClient(&http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.String() {
			case "https://ai-gateway.vercel.sh/v1/models?include_availability":
				return &http.Response{
					StatusCode: int(availStatus.Load()),
					Body:       io.NopCloser(strings.NewReader(availBody.Load().(string))),
				}, nil
			case "https://ai-gateway.vercel.sh/coding-agent/v1/models",
				"https://ai-gateway.vercel.sh/v1/models":
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(caBody.Load().(string))),
				}, nil
			default:
				t.Fatalf("unexpected URL: %s", req.URL.String())
				return nil, nil
			}
		}),
	})

	svc := NewChannelServiceForTest(client)
	svc.httpClient = hc

	ch := client.Channel.Create().
		SetName("Vercel Sync Strict").
		SetType(channel.TypeVercel).
		SetBaseURL("https://ai-gateway.vercel.sh/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "vck_sync_test"}).
		SetSupportedModels([]string{"pass", "paid"}).
		SetManualModels([]string{"pass"}).
		SetDefaultTestModel("pass").
		SetAutoSyncSupportedModels(true).
		SetSettings(&objects.ChannelSettings{
			ModelProtocols: []objects.ModelProtocol{
				{Model: "paid", APIFormats: []string{llm.APIFormatOpenAIResponse.String()}},
			},
		}).
		SaveX(ctx)

	malformedPayloads := []string{
		`{}`,
		`{"data":null}`,
		`{"error":"temporary"}`,
		`{"data":[{}]}`,
		`{"data":[null]}`,
		`{"data":[{"id":""}]}`,
		`{"data":[{"id":"   "}]}`,
		`{"data":[{"name":"unexpected"}]}`,
		`{"data":[{"id":"pass","token_pass":true},{}]}`,
		`{"data":[{"id":"pass","token_pass":true,"model_eligibility":{"status":"bogus"}}]}`,
	}

	for _, payload := range malformedPayloads {
		// 1. Direct HTTP 200 on ?include_availability
		availStatus.Store(http.StatusOK)
		availBody.Store(payload)
		caBody.Store(payload)

		res, err := svc.syncChannelModelsForChannel(ctx, ch, nil, syncModelsNow)
		require.Error(t, err, "malformed availability payload %s must fail sync", payload)
		require.Nil(t, res)

		reloaded := client.Channel.GetX(ctx, ch.ID)
		require.Equal(t, []string{"pass", "paid"}, reloaded.SupportedModels, "SupportedModels must stay untouched on %s", payload)
		require.NotNil(t, reloaded.Settings)
		require.Len(t, reloaded.Settings.ModelProtocols, 1, "ModelProtocols for paid must survive %s", payload)
		require.Equal(t, "paid", reloaded.Settings.ModelProtocols[0].Model)

		// 2. HTTP 429 on ?include_availability -> HTTP 200 on /coding-agent/v1/models
		availStatus.Store(http.StatusTooManyRequests)
		availBody.Store(`{"error":{"message":"rate limited"}}`)
		caBody.Store(payload)

		res429, err429 := svc.syncChannelModelsForChannel(ctx, ch, nil, syncModelsNow)
		require.Error(t, err429, "malformed coding-agent payload %s after 429 must fail sync", payload)
		require.Nil(t, res429)

		reloaded429 := client.Channel.GetX(ctx, ch.ID)
		require.Equal(t, []string{"pass", "paid"}, reloaded429.SupportedModels)
		require.Len(t, reloaded429.Settings.ModelProtocols, 1)
	}

	// Valid availability catalog with an explicit ineligible entry updates cleanly.
	availStatus.Store(http.StatusOK)
	availBody.Store(`{"data":[
		{"id":"pass","token_pass":true,"model_eligibility":{"status":"eligible"}},
		{"id":"paid","token_pass":false,"model_eligibility":{"status":"eligible"}},
		{"id":"new-model","token_pass":false,"model_eligibility":{"status":"eligible"}},
		{"id":"blocked-fast","token_pass":false,"model_eligibility":{"status":"ineligible"}}
	]}`)
	validRes, err := svc.syncChannelModelsForChannel(ctx, ch, nil, syncModelsNow)
	require.NoError(t, err)
	require.NotNil(t, validRes)

	afterValid := client.Channel.GetX(ctx, ch.ID)
	require.ElementsMatch(t, []string{"pass", "paid", "new-model"}, afterValid.SupportedModels)
	require.Len(t, afterValid.Settings.ModelProtocols, 1)

	// Legitimate empty catalog `{"data":[]}` on /coding-agent/v1/models (unsubscribed scoped key) remains supported.
	availStatus.Store(http.StatusTooManyRequests)
	availBody.Store(`{"error":{"message":"rate limited"}}`)
	caBody.Store(`{"data":[]}`)
	emptyScopedRes, err := svc.syncChannelModelsForChannel(ctx, afterValid, nil, syncModelsNow)
	require.NoError(t, err)
	require.NotNil(t, emptyScopedRes)
	afterEmptyScoped := client.Channel.GetX(ctx, ch.ID)
	require.Equal(t, []string{"pass"}, afterEmptyScoped.SupportedModels)
}

func TestVercelChannel_QuotaReconcileRequiresSemanticAdmissionToRecover(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:vercel_admission_recovery?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	svc := NewChannelServiceForTest(client)
	fixedNow := time.Date(2026, 4, 17, 12, 0, 0, 0, time.UTC)

	var availBody atomic.Value
	availBody.Store(`{"request_context_availability":{"http":{"status":"unavailable","reason":"payment_method_required"}},"data":[]}`)

	newTransport := func() *httpclient.HttpClient {
		return httpclient.NewHttpClientWithClient(&http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.String() {
				case "https://ai-gateway.vercel.sh/v1/credits":
					if req.Header.Get("Authorization") == "Bearer vck_pass_parked" {
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(`{"balance":"12.00","token_pass":{"granted":"5","remaining":"5","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0","started_at":null,"resets_at":null}}}`)),
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"balance":"12.00","total_used":"0"}`)),
					}, nil
				case "https://ai-gateway.vercel.sh/coding-agent/v1/models":
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"zai/glm-5.3","token_pass":true},{"id":"openai/gpt-5.4","token_pass":false}]}`)),
					}, nil
				case "https://ai-gateway.vercel.sh/v1/models?include_availability":
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(availBody.Load().(string))),
					}, nil
				case "https://api.vercel.com/v1/user":
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"user":{"uid":"usr_1","defaultTeamId":null,"softBlock":null}}`)),
					}, nil
				default:
					t.Fatalf("unexpected URL: %s", req.URL.String())
					return nil, nil
				}
			}),
		})
	}

	ch := client.Channel.Create().
		SetName("Vercel Admission Gate").
		SetType(channel.TypeVercel).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://ai-gateway.vercel.sh/v1").
		SetSupportedModels([]string{"zai/glm-5.3", "openai/gpt-5.4"}).
		SetDefaultTestModel("zai/glm-5.3").
		SetCredentials(objects.ChannelCredentials{APIKeys: []string{"vck_credits_parked", "vck_pass_parked"}}).
		SaveX(ctx)

	// Poll 1: Both keys observe explicit `unavailable` (`payment_method_required`) and get parked by ReconcileQuotaKeys.
	checker1 := provider_quota.NewVercelQuotaChecker(newTransport())
	q1, err := checker1.CheckQuota(ctx, ch)
	require.NoError(t, err)
	reconciled, err := svc.ReconcileQuotaKeys(ctx, ch, q1.APIKeyQuotas)
	require.NoError(t, err)
	require.Len(t, reconciled.DisabledAPIKeys, 2)
	require.Equal(t, channel.StatusDisabled, reconciled.Status)

	nonRecoveringHTTP200Bodies := []struct {
		name string
		body string
	}{
		{name: "missing_request_context_availability", body: `{"data":[]}`},
		{name: "missing_admission_with_models", body: `{"data":[{"id":"openai/gpt-5.4"}]}`},
		{name: "invalid_json", body: `{"request_context_availability":`},
		{name: "null_status", body: `{"request_context_availability":{"http":{"status":null}},"data":[{"id":"openai/gpt-5.4"}]}`},
		{name: "unknown_status", body: `{"request_context_availability":{"http":{"status":"degraded"}},"data":[{"id":"openai/gpt-5.4"}]}`},
		{name: "explicit_unavailable", body: `{"request_context_availability":{"http":{"status":"unavailable","reason":"payment_method_required"}},"data":[]}`},
	}

	for _, tc := range nonRecoveringHTTP200Bodies {
		t.Run(tc.name, func(t *testing.T) {
			availBody.Store(tc.body)
			// Fresh checker simulates cold cache / service restart.
			restartedChecker := provider_quota.NewVercelQuotaChecker(newTransport())
			snapshot := client.Channel.GetX(ctx, ch.ID)
			qPoll, pollErr := restartedChecker.CheckQuota(ctx, snapshot)
			require.NoError(t, pollErr)

			direct := reconcileQuotaKeyDisables(snapshot, qPoll.APIKeyQuotas, true, fixedNow)
			require.Len(t, direct.keys, 2, "HTTP 200 case %s must NOT release parked keys despite $12 Credits and $5 Token Pass", tc.name)
			require.Empty(t, direct.quotaFreed)

			persisted, recErr := svc.ReconcileQuotaKeys(ctx, snapshot, qPoll.APIKeyQuotas)
			require.NoError(t, recErr)
			require.Len(t, persisted.DisabledAPIKeys, 2)
			require.Equal(t, channel.StatusDisabled, persisted.Status)
		})
	}

	// Explicit semantic `available` unparks both keys and re-enables the channel.
	availBody.Store(`{"request_context_availability":{"http":{"status":"available"}},"data":[{"id":"zai/glm-5.3","token_pass":true,"model_eligibility":{"status":"eligible"}},{"id":"openai/gpt-5.4","token_pass":false,"model_eligibility":{"status":"eligible"}}]}`)
	recoverChecker := provider_quota.NewVercelQuotaChecker(newTransport())
	snapshotBeforeRecover := client.Channel.GetX(ctx, ch.ID)
	qRecovered, err := recoverChecker.CheckQuota(ctx, snapshotBeforeRecover)
	require.NoError(t, err)

	afterRecover, err := svc.ReconcileQuotaKeys(ctx, snapshotBeforeRecover, qRecovered.APIKeyQuotas)
	require.NoError(t, err)
	require.Empty(t, afterRecover.DisabledAPIKeys)
	require.Equal(t, channel.StatusEnabled, afterRecover.Status)

	// Compatible third-party proxy without request_context_availability:
	// - HTTP 200 `{"data":[]}` (0 callable models) still blocks premature unpark;
	// - HTTP 200 `{"data":[{"id":"openai/gpt-5.4"}]}` (>=1 callable model, never admission-blocked) allows balance recovery.
	var proxyModelsBody atomic.Value
	proxyModelsBody.Store(`{"data":[]}`)
	proxyHC := httpclient.NewHttpClientWithClient(&http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.String() {
			case "https://compat-vercel-proxy.internal/v1/credits":
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"balance":"10.00"}`)),
				}, nil
			case "https://compat-vercel-proxy.internal/coding-agent/v1/models":
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Body:       io.NopCloser(strings.NewReader(`not found`)),
				}, nil
			case "https://compat-vercel-proxy.internal/v1/models?include_availability":
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(proxyModelsBody.Load().(string))),
				}, nil
			default:
				t.Fatalf("unexpected proxy URL: %s", req.URL.String())
				return nil, nil
			}
		}),
	})
	proxyCh := &ent.Channel{
		ID:              999,
		Name:            "Compat Proxy",
		Type:            channel.TypeVercel,
		BaseURL:         "https://compat-vercel-proxy.internal/v1",
		Credentials:     objects.ChannelCredentials{APIKey: "proxy_key_1"},
		DisabledAPIKeys: []objects.DisabledAPIKey{{Key: "proxy_key_1", QuotaDisabled: true, DisabledAt: fixedNow}},
	}
	proxyChecker := provider_quota.NewVercelQuotaChecker(proxyHC)

	qProxyEmpty, err := proxyChecker.CheckQuota(ctx, proxyCh)
	require.NoError(t, err)
	resProxyEmpty := reconcileQuotaKeyDisables(proxyCh, qProxyEmpty.APIKeyQuotas, true, fixedNow)
	require.Len(t, resProxyEmpty.keys, 1, "empty data:[] on proxy must not release parked key")

	proxyModelsBody.Store(`{"data":[{"id":"openai/gpt-5.4"}]}`)
	qProxyCallable, err := proxyChecker.CheckQuota(ctx, proxyCh)
	require.NoError(t, err)
	resProxyCallable := reconcileQuotaKeyDisables(proxyCh, qProxyCallable.APIKeyQuotas, true, fixedNow)
	require.Empty(t, resProxyCallable.keys, "compatible proxy with valid callable catalog and positive balance recovers")
}

func TestVercelChannel_ModelEligibleAPIKeySelectionAcrossAllStrategies(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:vercel_model_key_select?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	fixedNow := time.Date(2026, 4, 17, 12, 0, 0, 0, time.UTC)

	const (
		keyPassZeroCredits = "vck_pass_zero_credits"
		keyPaidCredits     = "vck_paid_with_credits"
		modelPass          = "zai/glm-5.3"
		modelPaid          = "openai/gpt-5.4"
	)

	hc := httpclient.NewHttpClientWithClient(&http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			authHeader := req.Header.Get("Authorization")
			switch req.URL.String() {
			case "https://ai-gateway.vercel.sh/v1/credits":
				if authHeader == "Bearer "+keyPassZeroCredits {
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"balance":"0","token_pass":{"granted":"5","remaining":"5","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0","started_at":null,"resets_at":null}}}`)),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"balance":"12.00","total_used":"1.00"}`)),
				}, nil
			case "https://ai-gateway.vercel.sh/coding-agent/v1/models":
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"zai/glm-5.3","token_pass":true},{"id":"openai/gpt-5.4","token_pass":false}]}`)),
				}, nil
			case "https://ai-gateway.vercel.sh/v1/models?include_availability":
				return &http.Response{
					StatusCode: http.StatusOK,
					Body: io.NopCloser(strings.NewReader(`{
						"request_context_availability":{"http":{"status":"available"}},
						"data":[
							{"id":"zai/glm-5.3","token_pass":true,"model_eligibility":{"status":"eligible"}},
							{"id":"openai/gpt-5.4","token_pass":false,"model_eligibility":{"status":"eligible"}}
						]
					}`)),
				}, nil
			case "https://api.vercel.com/v1/user":
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"user":{"uid":"usr_1","defaultTeamId":null,"softBlock":null}}`)),
				}, nil
			default:
				t.Fatalf("unexpected URL: %s", req.URL.String())
				return nil, nil
			}
		}),
	})

	strategies := []string{
		objects.APIKeyStrategyPriority,
		objects.APIKeyStrategyFixed,
		objects.APIKeyStrategySticky,
		objects.APIKeyStrategyRoundRobin,
		objects.APIKeyStrategyRoundRobinSuccess,
		objects.APIKeyStrategyRandom,
	}

	for idx, strategy := range strategies {
		t.Run("direct_7_step_"+strategy, func(t *testing.T) {
			svc := NewChannelServiceForTest(client)
			svc.httpClient = hc

			entCh := &ent.Channel{
				ID:              100 + idx,
				Name:            "Vercel Mixed " + strategy,
				Type:            channel.TypeVercel,
				SupportedModels: []string{modelPass, modelPaid},
				Credentials:     objects.ChannelCredentials{APIKeys: []string{keyPassZeroCredits, keyPaidCredits}},
				Settings: &objects.ChannelSettings{
					APIKeyStrategy: lo.ToPtr(strategy),
				},
			}

			// Step 1-4: CheckQuota -> FilterLimitsForModel -> EvaluateQuotaRouting -> reconcileQuotaKeyDisables
			checker := provider_quota.NewVercelQuotaChecker(hc)
			quota, err := checker.CheckQuota(ctx, entCh)
			require.NoError(t, err)

			paidRouting, _ := provider_quota.EvaluateQuotaRouting(
				provider_quota.FilterLimitsForModel(quota.Limits, modelPaid),
				quota.Status,
				provider_quota.QuotaLimitTypeToken,
				fixedNow,
			)
			require.Equal(t, provider_quota.RoutingOpen, paidRouting)

			rec := reconcileQuotaKeyDisables(entCh, quota.APIKeyQuotas, true, fixedNow)
			require.Empty(t, rec.keys, "neither key should be globally disabled")
			entCh.DisabledAPIKeys = rec.keys

			// Step 5: buildChannelWithOutbounds
			built, err := svc.buildChannelWithOutbounds(entCh)
			require.NoError(t, err)
			t.Cleanup(func() { stopChannelOutbounds(built) })

			// For Fixed/Sticky/RoundRobinSuccess, first exercise `pass` so any cursor or sticky cache
			// has an opportunity to bind to keyPassZeroCredits, then verify `paid` STILL selects keyPaidCredits!
			traceCtx := contexts.WithTrace(ctx, &ent.Trace{TraceID: fmt.Sprintf("trace-pass-then-paid-%s", strategy)})
			if strategy == objects.APIKeyStrategyPriority || strategy == objects.APIKeyStrategyFixed {
				passReq, passErr := built.Outbound.TransformRequest(traceCtx, &llm.Request{
					Model:    modelPass,
					Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
				})
				require.NoError(t, passErr)
				require.Equal(t, keyPassZeroCredits, passReq.Auth.APIKey, "Token Pass model should remain able to use first key under %s", strategy)
			}

			// Step 6-7: TransformRequest on `paid` across Chat, Responses, and Anthropic Messages
			iterations := 6
			if strategy == objects.APIKeyStrategyRandom {
				iterations = 24
			}
			for iter := range iterations {
				reqCtx := traceCtx
				if iter%2 == 1 {
					reqCtx = ctx
				}
				chatHTTP, chatErr := built.Outbound.TransformRequest(reqCtx, &llm.Request{
					Model:    modelPaid,
					Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}}},
				})
				require.NoError(t, chatErr)
				require.NotNil(t, chatHTTP.Auth)
				require.Equal(t, keyPaidCredits, chatHTTP.Auth.APIKey, "Chat paid model must pick funded key under %s (iter %d)", strategy, iter)

				respOut := built.Outbounds[llm.APIFormatOpenAIResponse.String()]
				require.NotNil(t, respOut)
				respHTTP, respErr := respOut.TransformRequest(reqCtx, &llm.Request{
					Model:    modelPaid,
					Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}}},
				})
				require.NoError(t, respErr)
				require.Equal(t, keyPaidCredits, respHTTP.Auth.APIKey, "Responses paid model must pick funded key under %s", strategy)

				anthOut := built.Outbounds[llm.APIFormatAnthropicMessage.String()]
				require.NotNil(t, anthOut)
				anthHTTP, anthErr := anthOut.TransformRequest(reqCtx, &llm.Request{
					Model:     modelPaid,
					MaxTokens: lo.ToPtr(int64(64)),
					Messages:  []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}}},
				})
				require.NoError(t, anthErr)
				require.Equal(t, keyPaidCredits, anthHTTP.Auth.APIKey, "Anthropic Messages paid model must pick funded key under %s", strategy)
			}

			// Explicit key override (channel key test) must bypass model-level quota filtering.
			overrideBuilt, err := svc.buildChannelWithOutbounds(entCh, keyPassZeroCredits)
			require.NoError(t, err)
			t.Cleanup(func() { stopChannelOutbounds(overrideBuilt) })
			overrideHTTP, err := overrideBuilt.Outbound.TransformRequest(ctx, &llm.Request{
				Model:    modelPaid,
				Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("test override")}}},
			})
			require.NoError(t, err)
			require.Equal(t, keyPassZeroCredits, overrideHTTP.Auth.APIKey)
		})
	}

	t.Run("persisted_ProviderQuotaStatus_edge_and_no_eligible_key_error", func(t *testing.T) {
		// Verify Tier 2 (persisted ProviderQuotaStatus edge on a fresh ChannelService after restart)
		// and clean ErrNoEligibleAPIKey when zero keys can serve the paid model.
		savedCh := client.Channel.Create().
			SetName("Vercel Persisted Quota Edge").
			SetType(channel.TypeVercel).
			SetBaseURL("https://unused-after-restart.example/v1").
			SetSupportedModels([]string{modelPass, modelPaid}).
			SetDefaultTestModel(modelPass).
			SetCredentials(objects.ChannelCredentials{APIKeys: []string{keyPassZeroCredits, keyPaidCredits}}).
			SetSettings(&objects.ChannelSettings{APIKeyStrategy: lo.ToPtr(objects.APIKeyStrategyPriority)}).
			SaveX(ctx)

		quotaPayload := (&ProviderQuotaService{}).mergeLimitsIntoQuotaData(provider_quota.QuotaData{
			Status:       "available",
			ProviderType: "vercel",
			Ready:        true,
			APIKeyQuotas: []provider_quota.APIKeyQuota{
				{
					Key:   keyPassZeroCredits,
					Ref:   provider_quota.APIKeyQuotaRef(keyPassZeroCredits),
					Index: 1,
					Data: provider_quota.QuotaData{
						Status: "available",
						Ready:  true,
						Limits: []provider_quota.QuotaLimitStatus{
							{Type: provider_quota.QuotaLimitTypeToken, Status: "available", Ready: true, Window: provider_quota.QuotaWindowMonthly, Models: []string{modelPass}},
							{Type: provider_quota.QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Ready: false, Window: provider_quota.QuotaWindowCredits, ExcludeModels: []string{modelPass}},
						},
					},
				},
				{
					Key:   keyPaidCredits,
					Ref:   provider_quota.APIKeyQuotaRef(keyPaidCredits),
					Index: 2,
					Data: provider_quota.QuotaData{
						Status: "available",
						Ready:  true,
					},
				},
			},
		})
		client.ProviderQuotaStatus.Create().
			SetChannelID(savedCh.ID).
			SetProviderType(providerquotastatus.ProviderTypeVercel).
			SetStatus(providerquotastatus.StatusAvailable).
			SetReady(true).
			SetQuotaData(quotaPayload).
			SetNextCheckAt(fixedNow.Add(10 * time.Minute)).
			SaveX(ctx)

		restartedSvc := NewChannelServiceForTest(client)
		loadedWithEdge, err := client.Channel.Query().
			Where(channel.IDEQ(savedCh.ID)).
			WithProviderQuotaStatus().
			Only(ctx)
		require.NoError(t, err)

		builtFromEdge, err := restartedSvc.buildChannelWithOutbounds(loadedWithEdge)
		require.NoError(t, err)
		t.Cleanup(func() { stopChannelOutbounds(builtFromEdge) })

		paidHTTP, err := builtFromEdge.Outbound.TransformRequest(ctx, &llm.Request{
			Model:    modelPaid,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}}},
		})
		require.NoError(t, err)
		require.Equal(t, keyPaidCredits, paidHTTP.Auth.APIKey)

		// Single or multi-key channel where zero enabled keys can serve modelPaid returns ErrNoEligibleAPIKey.
		onlyPassEntity := *loadedWithEdge
		onlyPassEntity.Credentials = objects.ChannelCredentials{APIKeys: []string{keyPassZeroCredits}}
		builtOnlyPass, err := restartedSvc.buildChannelWithOutbounds(&onlyPassEntity)
		require.NoError(t, err)
		t.Cleanup(func() { stopChannelOutbounds(builtOnlyPass) })
		require.False(t, builtOnlyPass.HasEligibleAPIKeyForModel(modelPaid))
		require.True(t, builtOnlyPass.HasEligibleAPIKeyForModel(modelPass))

		_, err = builtOnlyPass.Outbound.TransformRequest(ctx, &llm.Request{
			Model:    modelPaid,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}}},
		})
		require.ErrorIs(t, err, auth.ErrNoEligibleAPIKey)
	})
}

func TestVercelChannel_AdmissionBlockSurvivesConsecutiveUnknownPollsAndRestart(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:vercel_admission_latch?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	fixedNow := time.Date(2026, 4, 17, 12, 0, 0, 0, time.UTC)

	var (
		availStatus atomic.Int32
		availBody   atomic.Value
		creditsUSD  atomic.Value
	)
	availStatus.Store(http.StatusOK)
	availBody.Store(`{"request_context_availability":{"http":{"status":"unavailable","reason":"payment_method_required"}},"data":[]}`)
	creditsUSD.Store("12.00")

	newGatewayClient := func() *httpclient.HttpClient {
		return httpclient.NewHttpClientWithClient(&http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.String() {
				case "https://compat-gateway.example/v1/credits":
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(fmt.Sprintf(`{"balance":%q}`, creditsUSD.Load().(string)))),
					}, nil
				case "https://compat-gateway.example/coding-agent/v1/models":
					return &http.Response{
						StatusCode: http.StatusNotFound,
						Body:       io.NopCloser(strings.NewReader(`not found`)),
					}, nil
				case "https://compat-gateway.example/v1/models?include_availability":
					return &http.Response{
						StatusCode: int(availStatus.Load()),
						Body:       io.NopCloser(strings.NewReader(availBody.Load().(string))),
					}, nil
				default:
					t.Fatalf("unexpected URL: %s", req.URL.String())
					return nil, nil
				}
			}),
		})
	}

	svc := NewChannelServiceForTest(client)
	quotaSvc := &ProviderQuotaService{}

	ch := client.Channel.Create().
		SetName("Compat Gateway Admission Latch").
		SetType(channel.TypeVercel).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://compat-gateway.example/v1").
		SetSupportedModels([]string{"openai/gpt-5.4"}).
		SetDefaultTestModel("openai/gpt-5.4").
		SetCredentials(objects.ChannelCredentials{APIKey: "compat_key_admission"}).
		SaveX(ctx)

	runPoll := func(checker *provider_quota.VercelQuotaChecker) *ent.Channel {
		t.Helper()
		loaded, err := client.Channel.Query().
			Where(channel.IDEQ(ch.ID)).
			WithProviderQuotaStatus().
			Only(ctx)
		require.NoError(t, err)

		q, err := checker.CheckQuota(ctx, loaded)
		require.NoError(t, err)

		updatedCh, err := svc.ReconcileQuotaKeys(ctx, loaded, q.APIKeyQuotas)
		require.NoError(t, err)

		refreshedAccounts := refreshAPIKeyQuotaOwnership(updatedCh, q.APIKeyQuotas)
		q.APIKeyQuotas = refreshedAccounts
		payload := quotaSvc.mergeLimitsIntoQuotaData(q)

		existing, err := client.ProviderQuotaStatus.Query().
			Where(providerquotastatus.ChannelIDEQ(ch.ID)).
			Only(ctx)
		if ent.IsNotFound(err) {
			client.ProviderQuotaStatus.Create().
				SetChannelID(ch.ID).
				SetProviderType(providerquotastatus.ProviderTypeVercel).
				SetStatus(providerquotastatus.Status(q.Status)).
				SetReady(q.Ready).
				SetQuotaData(payload).
				SetNextCheckAt(fixedNow.Add(10 * time.Minute)).
				SaveX(ctx)
		} else {
			require.NoError(t, err)
			client.ProviderQuotaStatus.UpdateOneID(existing.ID).
				SetStatus(providerquotastatus.Status(q.Status)).
				SetReady(q.Ready).
				SetQuotaData(payload).
				SaveX(ctx)
		}
		return client.Channel.GetX(ctx, ch.ID)
	}

	// Poll 1: Explicit account_unavailable (payment_method_required) despite $12 Credits -> parked with QuotaAdmissionBlocked.
	checker1 := provider_quota.NewVercelQuotaChecker(newGatewayClient())
	afterPoll1 := runPoll(checker1)
	require.Len(t, afterPoll1.DisabledAPIKeys, 1)
	require.True(t, afterPoll1.DisabledAPIKeys[0].QuotaDisabled)
	require.True(t, afterPoll1.DisabledAPIKeys[0].QuotaAdmissionBlocked)

	// Poll 2: HTTP 200 `{}` (missing admission info) -> status becomes admission_unverified_while_disabled, latch MUST survive.
	availStatus.Store(http.StatusOK)
	availBody.Store(`{}`)
	afterPoll2 := runPoll(checker1)
	require.Len(t, afterPoll2.DisabledAPIKeys, 1)
	require.True(t, afterPoll2.DisabledAPIKeys[0].QuotaAdmissionBlocked)

	// Poll 3: HTTP 429 -> latch STILL survives.
	availStatus.Store(http.StatusTooManyRequests)
	availBody.Store(`{"error":"rate_limited"}`)
	afterPoll3 := runPoll(checker1)
	require.Len(t, afterPoll3.DisabledAPIKeys, 1)

	// Poll 4: Simulate full service restart (brand-new VercelQuotaChecker with cold caches);
	// upstream returns HTTP 200 with a valid callable model catalog but NO request_context_availability.
	// Key MUST stay parked because original disable was an account admission block!
	availStatus.Store(http.StatusOK)
	availBody.Store(`{"data":[{"id":"openai/gpt-5.4"}]}`)
	restartedChecker := provider_quota.NewVercelQuotaChecker(newGatewayClient())
	afterRestart := runPoll(restartedChecker)
	require.Len(t, afterRestart.DisabledAPIKeys, 1, "admission-blocked key must NOT unpark after restart without explicit available")
	require.Equal(t, channel.StatusDisabled, afterRestart.Status)

	// Also verify standalone struct path (without ProviderQuotaStatus edge) preserves latch via DisabledAPIKeys.
	edgeFreeCh := &ent.Channel{
		ID:              ch.ID,
		Name:            ch.Name,
		Type:            channel.TypeVercel,
		BaseURL:         ch.BaseURL,
		SupportedModels: ch.SupportedModels,
		Credentials:     ch.Credentials,
		DisabledAPIKeys: afterRestart.DisabledAPIKeys,
	}
	coldChecker := provider_quota.NewVercelQuotaChecker(newGatewayClient())
	qEdgeFree, err := coldChecker.CheckQuota(ctx, edgeFreeCh)
	require.NoError(t, err)
	recEdgeFree := reconcileQuotaKeyDisables(edgeFreeCh, qEdgeFree.APIKeyQuotas, true, fixedNow)
	require.Len(t, recEdgeFree.keys, 1, "DisabledAPIKeys.QuotaAdmissionBlocked alone must block premature proxy unpark")

	// Poll 5: Explicit semantic `available` finally releases the admission-blocked key.
	availBody.Store(`{"request_context_availability":{"http":{"status":"available"}},"data":[{"id":"openai/gpt-5.4","model_eligibility":{"status":"eligible"}}]}`)
	afterAvailable := runPoll(restartedChecker)
	require.Empty(t, afterAvailable.DisabledAPIKeys)
	require.Equal(t, channel.StatusEnabled, afterAvailable.Status)

	// Contrast: A genuine non-admission third-party proxy parked for $0 Credits exhaustion (never admission-blocked)
	// MUST still recover after `$0 -> unknown ({}) -> restart -> $12 + valid callable catalog`.
	var proxyCredits atomic.Value
	var proxyAvail atomic.Value
	proxyCredits.Store("0")
	proxyAvail.Store(`{"data":[{"id":"openai/gpt-5.4"}]}`)
	pureProxyHC := httpclient.NewHttpClientWithClient(&http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.String() {
			case "https://pure-proxy.example/v1/credits":
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(fmt.Sprintf(`{"balance":%q}`, proxyCredits.Load().(string)))),
				}, nil
			case "https://pure-proxy.example/coding-agent/v1/models":
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`not found`))}, nil
			case "https://pure-proxy.example/v1/models?include_availability":
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(proxyAvail.Load().(string))),
				}, nil
			default:
				t.Fatalf("unexpected URL: %s", req.URL.String())
				return nil, nil
			}
		}),
	})
	pureProxyCh := &ent.Channel{
		ID:              777,
		Name:            "Pure Proxy Balance Recovery",
		Type:            channel.TypeVercel,
		BaseURL:         "https://pure-proxy.example/v1",
		SupportedModels: []string{"openai/gpt-5.4"},
		Credentials:     objects.ChannelCredentials{APIKey: "pure_proxy_key"},
	}
	pChecker1 := provider_quota.NewVercelQuotaChecker(pureProxyHC)
	qp1, err := pChecker1.CheckQuota(ctx, pureProxyCh)
	require.NoError(t, err)
	recP1 := reconcileQuotaKeyDisables(pureProxyCh, qp1.APIKeyQuotas, true, fixedNow)
	require.Len(t, recP1.keys, 1)
	require.False(t, recP1.keys[0].QuotaAdmissionBlocked, "ordinary $0 balance exhaustion must not set QuotaAdmissionBlocked")
	pureProxyCh.DisabledAPIKeys = recP1.keys

	// Interstitial malformed `{}` poll keeps it parked.
	proxyCredits.Store("12.00")
	proxyAvail.Store(`{}`)
	qp2, err := pChecker1.CheckQuota(ctx, pureProxyCh)
	require.NoError(t, err)
	recP2 := reconcileQuotaKeyDisables(pureProxyCh, qp2.APIKeyQuotas, true, fixedNow)
	require.Len(t, recP2.keys, 1)
	pureProxyCh.DisabledAPIKeys = recP2.keys

	// Restart + valid catalog recovers cleanly.
	proxyAvail.Store(`{"data":[{"id":"openai/gpt-5.4"}]}`)
	pChecker2 := provider_quota.NewVercelQuotaChecker(pureProxyHC)
	qp3, err := pChecker2.CheckQuota(ctx, pureProxyCh)
	require.NoError(t, err)
	recP3 := reconcileQuotaKeyDisables(pureProxyCh, qp3.APIKeyQuotas, true, fixedNow)
	require.Empty(t, recP3.keys, "non-admission proxy recovers once balance is positive and catalog is valid")
}

func TestVercelChannel_DegradedCatalogRefreshNeverSendsPaidModelToZeroCreditsKey(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:vercel_degraded_catalog_refresh?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	fixedNow := time.Date(2026, 4, 17, 12, 0, 0, 0, time.UTC)

	const (
		keyZeroCredits = "vck_zero_credits_primary"
		keyFunded      = "vck_funded_backup"
		modelPass      = "zai/glm-5.3"
		modelPaid      = "openai/gpt-5.4"
	)

	var degradeCatalog atomic.Bool
	gatewayHC := httpclient.NewHttpClientWithClient(&http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
			if req.URL.Host == "api.vercel.com" {
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"forbidden"}}`)),
				}, nil
			}
			switch req.URL.Path {
			case "/v1/credits":
				bal := "0"
				if key == keyFunded {
					bal = "15.00"
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body: io.NopCloser(strings.NewReader(fmt.Sprintf(
						`{"balance":%q,"token_pass":{"granted":"5","remaining":"4.5","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0.1","started_at":"2099-01-01T00:00:00Z","resets_at":"2099-01-01T05:00:00Z"}}}`,
						bal,
					))),
				}, nil
			case "/coding-agent/v1/models":
				if degradeCatalog.Load() {
					return &http.Response{
						StatusCode: http.StatusBadGateway,
						Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"bad gateway"}}`)),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"zai/glm-5.3","token_pass":true},{"id":"openai/gpt-5.4","token_pass":false}]}`)),
				}, nil
			case "/v1/models":
				if degradeCatalog.Load() {
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited"}}`)),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body: io.NopCloser(strings.NewReader(
						`{"request_context_availability":{"http":{"status":"available"}},"data":[{"id":"zai/glm-5.3","token_pass":true,"model_eligibility":{"status":"eligible"}},{"id":"openai/gpt-5.4","model_eligibility":{"status":"eligible"}}]}`,
					)),
				}, nil
			default:
				t.Fatalf("unexpected URL: %s", req.URL.String())
				return nil, nil
			}
		}),
	})

	mockSysSvc := &SystemService{
		AbstractService: &AbstractService{db: client},
		Cache:           xcache.NewFromConfig[ent.System](xcache.Config{Mode: xcache.ModeMemory}),
	}
	modelCache := NewModelCacheService(ModelCacheServiceParams{Ent: client})
	t.Cleanup(modelCache.Stop)
	svc := NewChannelService(ChannelServiceParams{
		ModelCache:      modelCache,
		CacheConfig:     xcache.Config{Mode: xcache.ModeMemory},
		Ent:             client,
		SystemService:   mockSysSvc,
		WebhookNotifier: NewWebhookNotifier(mockSysSvc, gatewayHC),
		HttpClient:      gatewayHC,
	})
	t.Cleanup(svc.Stop)

	checker1 := provider_quota.NewVercelQuotaChecker(gatewayHC)
	quotaSvc := &ProviderQuotaService{
		AbstractService:    &AbstractService{db: client},
		WebhookNotifier:    NewWebhookNotifier(mockSysSvc, gatewayHC),
		quotaKeyReconciler: svc,
		checkers:           map[string]provider_quota.QuotaChecker{"vercel": checker1},
	}

	entCh := client.Channel.Create().
		SetName("Vercel Degraded Refresh Priority").
		SetType(channel.TypeVercel).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://ai-gateway.vercel.sh/v1").
		SetSupportedModels([]string{modelPass, modelPaid}).
		SetDefaultTestModel(modelPass).
		SetCredentials(objects.ChannelCredentials{APIKeys: []string{keyZeroCredits, keyFunded}}).
		SetSettings(&objects.ChannelSettings{APIKeyStrategy: lo.ToPtr(objects.APIKeyStrategyPriority)}).
		SaveX(ctx)

	pollAndSave := func(checker provider_quota.QuotaChecker, at time.Time) {
		t.Helper()
		snap := client.Channel.Query().Where(channel.IDEQ(entCh.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		q, qErr := checker.CheckQuota(ctx, snap)
		require.NoError(t, qErr)
		quotaSvc.reconcileAndSaveQuotaStatus(ctx, snap, "vercel", "", q, at, false, resolveQuotaCASBaseline(snap, nil))
		require.NoError(t, svc.enabledChannelsCache.Load(ctx, true))
	}
	selectedKeyFor := func(model string) string {
		t.Helper()
		serving := svc.GetEnabledChannel(entCh.ID)
		require.NotNil(t, serving)
		req, rErr := serving.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
			Model:    model,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
		})
		require.NoError(t, rErr)
		return req.Auth.APIKey
	}

	// 1. Healthy poll: Pass model uses primary zero-Credits key; paid model fails over to funded backup key.
	pollAndSave(checker1, fixedNow)
	require.Equal(t, keyZeroCredits, selectedKeyFor(modelPass))
	require.Equal(t, keyFunded, selectedKeyFor(modelPaid))

	// 2. Degraded poll (/coding-agent 502 + include_availability 429) on warm checker:
	// paid model MUST STILL select keyFunded!
	degradeCatalog.Store(true)
	pollAndSave(checker1, fixedNow.Add(time.Minute))
	require.Equal(t, keyZeroCredits, selectedKeyFor(modelPass))
	require.Equal(t, keyFunded, selectedKeyFor(modelPaid))

	// 3. Degraded poll on a brand-new cold checker after simulated restart:
	// persisted ProviderQuotaStatus model list + carriedModelEligibility MUST STILL keep paid model on keyFunded!
	checker2 := provider_quota.NewVercelQuotaChecker(gatewayHC)
	pollAndSave(checker2, fixedNow.Add(2*time.Minute))
	require.Equal(t, keyZeroCredits, selectedKeyFor(modelPass))
	require.Equal(t, keyFunded, selectedKeyFor(modelPaid))
}

func TestVercelChannel_DegradedCatalogPerKeyIsolationAndColdStartUnknownPriority(t *testing.T) {
	t.Run("distinct_per_key_catalogs_never_cross_contaminate_in_memory_or_after_restart", func(t *testing.T) {
		client := enttest.NewEntClient(t, "sqlite3", "file:vercel_per_key_catalog_isolation?mode=memory&_fk=0")
		t.Cleanup(func() { _ = client.Close() })

		ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
		fixedNow := time.Date(2026, 4, 17, 12, 0, 0, 0, time.UTC)

		const (
			keyZero   = "vck_zero_narrow_pass"
			keyFunded = "vck_funded_wide_pass"
			modelPass = "pass"
			modelPaid = "paid"
		)

		var degradeZeroCatalog atomic.Bool
		gatewayHC := httpclient.NewHttpClientWithClient(&http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
				switch req.URL.Path {
				case "/v1/credits":
					bal := "0"
					if key == keyFunded {
						bal = "12.00"
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Body: io.NopCloser(strings.NewReader(fmt.Sprintf(
							`{"balance":%q,"token_pass":{"granted":"5","remaining":"4.5","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0.1","started_at":"2099-01-01T00:00:00Z","resets_at":"2099-01-01T05:00:00Z"}}}`,
							bal,
						))),
					}, nil
				case "/coding-agent/v1/models":
					if key == keyZero && degradeZeroCatalog.Load() {
						return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader(`{"error":"bad gateway"}`))}, nil
					}
					if key == keyFunded {
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"pass","token_pass":true},{"id":"paid","token_pass":true}]}`)),
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"pass","token_pass":true},{"id":"paid","token_pass":false}]}`)),
					}, nil
				case "/v1/models":
					if key == keyZero && degradeZeroCatalog.Load() {
						return &http.Response{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(strings.NewReader(`{"error":"rate limited"}`))}, nil
					}
					if key == keyFunded {
						return &http.Response{
							StatusCode: http.StatusOK,
							Body: io.NopCloser(strings.NewReader(
								`{"request_context_availability":{"http":{"status":"available"}},"data":[{"id":"pass","token_pass":true,"model_eligibility":{"status":"eligible"}},{"id":"paid","token_pass":true,"model_eligibility":{"status":"eligible"}}]}`,
							)),
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Body: io.NopCloser(strings.NewReader(
							`{"request_context_availability":{"http":{"status":"available"}},"data":[{"id":"pass","token_pass":true,"model_eligibility":{"status":"eligible"}},{"id":"paid","token_pass":false,"model_eligibility":{"status":"eligible"}}]}`,
						)),
					}, nil
				default:
					t.Fatalf("unexpected URL: %s", req.URL.String())
					return nil, nil
				}
			}),
		})

		mockSysSvc := &SystemService{
			AbstractService: &AbstractService{db: client},
			Cache:           xcache.NewFromConfig[ent.System](xcache.Config{Mode: xcache.ModeMemory}),
		}
		modelCache := NewModelCacheService(ModelCacheServiceParams{Ent: client})
		t.Cleanup(modelCache.Stop)
		svc := NewChannelService(ChannelServiceParams{
			ModelCache:      modelCache,
			CacheConfig:     xcache.Config{Mode: xcache.ModeMemory},
			Ent:             client,
			SystemService:   mockSysSvc,
			WebhookNotifier: NewWebhookNotifier(mockSysSvc, gatewayHC),
			HttpClient:      gatewayHC,
		})
		t.Cleanup(svc.Stop)

		checker1 := provider_quota.NewVercelQuotaChecker(gatewayHC)
		quotaSvc := &ProviderQuotaService{
			AbstractService:    &AbstractService{db: client},
			WebhookNotifier:    NewWebhookNotifier(mockSysSvc, gatewayHC),
			quotaKeyReconciler: svc,
			checkers:           map[string]provider_quota.QuotaChecker{"vercel": checker1},
		}

		entCh := client.Channel.Create().
			SetName("Compatible Gateway Distinct Per-Key Catalogs").
			SetType(channel.TypeVercel).
			SetStatus(channel.StatusEnabled).
			SetBaseURL("https://compat-gateway.example/v1").
			SetSupportedModels([]string{modelPass, modelPaid}).
			SetDefaultTestModel(modelPass).
			SetCredentials(objects.ChannelCredentials{APIKeys: []string{keyZero, keyFunded}}).
			SetSettings(&objects.ChannelSettings{APIKeyStrategy: lo.ToPtr(objects.APIKeyStrategyPriority)}).
			SaveX(ctx)

		poll := func(checker provider_quota.QuotaChecker, at time.Time) provider_quota.QuotaData {
			t.Helper()
			snap := client.Channel.Query().Where(channel.IDEQ(entCh.ID)).WithProviderQuotaStatus().OnlyX(ctx)
			q, qErr := checker.CheckQuota(ctx, snap)
			require.NoError(t, qErr)
			quotaSvc.reconcileAndSaveQuotaStatus(ctx, snap, "vercel", "", q, at, false, resolveQuotaCASBaseline(snap, nil))
			require.NoError(t, svc.enabledChannelsCache.Load(ctx, true))
			return q
		}
		pick := func(model string) string {
			t.Helper()
			serving := svc.GetEnabledChannel(entCh.ID)
			require.NotNil(t, serving)
			req, rErr := serving.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
				Model:    model,
				Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
			})
			require.NoError(t, rErr)
			return req.Auth.APIKey
		}

		// 1. Healthy poll: keyZero only covers [pass]; keyFunded covers [pass, paid].
		q1 := poll(checker1, fixedNow)
		require.Equal(t, []string{modelPass}, q1.APIKeyQuotas[0].Data.RawData["token_pass_models"])
		require.Equal(t, []string{modelPaid, modelPass}, q1.APIKeyQuotas[1].Data.RawData["token_pass_models"])
		require.Equal(t, keyZero, pick(modelPass))
		require.Equal(t, keyFunded, pick(modelPaid))

		// 2. Degraded poll on keyZero (in-memory cache): keyZero must NOT inherit keyFunded's [paid, pass]!
		degradeZeroCatalog.Store(true)
		q2 := poll(checker1, fixedNow.Add(time.Minute))
		require.Equal(t, []string{modelPass}, q2.APIKeyQuotas[0].Data.RawData["token_pass_models"])
		require.Equal(t, keyZero, pick(modelPass))
		require.Equal(t, keyFunded, pick(modelPaid), "in-memory cache recovery must not widen keyZero's Token Pass models from sibling keyFunded")

		// 3. Simulated restart (cold checker reading persisted DB): keyZero must STILL only cover [pass]!
		checker2 := provider_quota.NewVercelQuotaChecker(gatewayHC)
		q3 := poll(checker2, fixedNow.Add(2*time.Minute))
		require.Equal(t, []string{modelPass}, q3.APIKeyQuotas[0].Data.RawData["token_pass_models"])
		require.Equal(t, keyZero, pick(modelPass))
		require.Equal(t, keyFunded, pick(modelPaid), "persisted DB recovery must not merge sibling keyFunded's Token Pass models into keyZero")
	})

	t.Run("cold_start_unknown_key_does_not_preempt_confirmed_sibling_and_falls_back_when_no_confirmed_key_exists", func(t *testing.T) {
		provider_quota.ClearObservedAccountModelLimitsForTest()
		client := enttest.NewEntClient(t, "sqlite3", "file:vercel_cold_start_unknown_priority?mode=memory&_fk=0")
		t.Cleanup(func() { _ = client.Close() })

		ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
		fixedNow := time.Date(2026, 4, 17, 12, 0, 0, 0, time.UTC)

		const (
			keyZero   = "vck_cold_zero_primary"
			keyFunded = "vck_cold_funded_backup"
			modelPass = "pass"
			modelPaid = "paid"
		)

		var (
			degradeZeroCatalog atomic.Bool
			fundedBalance      atomic.Value
		)
		degradeZeroCatalog.Store(true)
		fundedBalance.Store("12.00")

		gatewayHC := httpclient.NewHttpClientWithClient(&http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
				switch req.URL.Path {
				case "/v1/credits":
					bal := "0"
					if key == keyFunded {
						bal = fundedBalance.Load().(string)
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Body: io.NopCloser(strings.NewReader(fmt.Sprintf(
							`{"balance":%q,"token_pass":{"granted":"5","remaining":"4.5","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0.1","started_at":"2099-01-01T00:00:00Z","resets_at":"2099-01-01T05:00:00Z"}}}`,
							bal,
						))),
					}, nil
				case "/coding-agent/v1/models":
					if key == keyZero && degradeZeroCatalog.Load() {
						return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader(`{"error":"bad gateway"}`))}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"pass","token_pass":true},{"id":"paid","token_pass":false}]}`)),
					}, nil
				case "/v1/models":
					if key == keyZero && degradeZeroCatalog.Load() {
						return &http.Response{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(strings.NewReader(`{"error":"rate limited"}`))}, nil
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Body: io.NopCloser(strings.NewReader(
							`{"request_context_availability":{"http":{"status":"available"}},"data":[{"id":"pass","token_pass":true,"model_eligibility":{"status":"eligible"}},{"id":"paid","token_pass":false,"model_eligibility":{"status":"eligible"}}]}`,
						)),
					}, nil
				default:
					t.Fatalf("unexpected URL: %s", req.URL.String())
					return nil, nil
				}
			}),
		})

		mockSysSvc := &SystemService{
			AbstractService: &AbstractService{db: client},
			Cache:           xcache.NewFromConfig[ent.System](xcache.Config{Mode: xcache.ModeMemory}),
		}
		modelCache := NewModelCacheService(ModelCacheServiceParams{Ent: client})
		t.Cleanup(modelCache.Stop)
		svc := NewChannelService(ChannelServiceParams{
			ModelCache:      modelCache,
			CacheConfig:     xcache.Config{Mode: xcache.ModeMemory},
			Ent:             client,
			SystemService:   mockSysSvc,
			WebhookNotifier: NewWebhookNotifier(mockSysSvc, gatewayHC),
			HttpClient:      gatewayHC,
		})
		t.Cleanup(svc.Stop)

		checker := provider_quota.NewVercelQuotaChecker(gatewayHC)
		quotaSvc := &ProviderQuotaService{
			AbstractService:    &AbstractService{db: client},
			WebhookNotifier:    NewWebhookNotifier(mockSysSvc, gatewayHC),
			quotaKeyReconciler: svc,
			checkers:           map[string]provider_quota.QuotaChecker{"vercel": checker},
		}

		entCh := client.Channel.Create().
			SetName("Cold Start Unknown Priority").
			SetType(channel.TypeVercel).
			SetStatus(channel.StatusEnabled).
			SetBaseURL("https://cold-start-priority.example/v1").
			SetSupportedModels([]string{modelPass, modelPaid}).
			SetDefaultTestModel(modelPass).
			SetCredentials(objects.ChannelCredentials{APIKeys: []string{keyZero, keyFunded}}).
			SetSettings(&objects.ChannelSettings{APIKeyStrategy: lo.ToPtr(objects.APIKeyStrategyPriority)}).
			SaveX(ctx)

		// 1. Cold start: keyZero returns unknown (both catalogs failed, zero cache, zero DB), keyFunded is confirmed available ($12).
		snap1 := client.Channel.Query().Where(channel.IDEQ(entCh.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		qCold, err := checker.CheckQuota(ctx, snap1)
		require.NoError(t, err)
		require.Equal(t, "unknown", qCold.APIKeyQuotas[0].Data.Status)
		require.Equal(t, "available", qCold.APIKeyQuotas[1].Data.Status)

		// Tier 3 (direct unreconciled build right after CheckQuota) MUST prefer confirmed keyFunded over unknown keyZero!
		directBuilt, err := svc.buildChannelWithOutbounds(snap1)
		require.NoError(t, err)
		t.Cleanup(func() { stopChannelOutbounds(directBuilt) })
		directPaidReq, err := directBuilt.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
			Model:    modelPaid,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
		})
		require.NoError(t, err)
		require.Equal(t, keyFunded, directPaidReq.Auth.APIKey, "Tier 3 direct build must prefer confirmed keyFunded over cold-start unknown keyZero")

		// Tier 1 (reconciled serving cache) MUST also prefer confirmed keyFunded!
		quotaSvc.reconcileAndSaveQuotaStatus(ctx, snap1, "vercel", "", qCold, fixedNow, false, resolveQuotaCASBaseline(snap1, nil))
		require.NoError(t, svc.enabledChannelsCache.Load(ctx, true))
		serving1 := svc.GetEnabledChannel(entCh.ID)
		require.NotNil(t, serving1)
		tier1PaidReq, err := serving1.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
			Model:    modelPaid,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
		})
		require.NoError(t, err)
		require.Equal(t, keyFunded, tier1PaidReq.Auth.APIKey, "Tier 1 serving cache must prefer confirmed keyFunded over cold-start unknown keyZero")

		// Tier 2 (brand-new ChannelService reading persisted DB edge) MUST also prefer confirmed keyFunded!
		provider_quota.ClearObservedAccountModelLimitsForTest()
		restartedSvc := NewChannelServiceForTest(client)
		t.Cleanup(restartedSvc.Stop)
		dbBuilt, err := restartedSvc.GetChannel(ctx, entCh.ID)
		require.NoError(t, err)
		t.Cleanup(func() { stopChannelOutbounds(dbBuilt) })
		tier2PaidReq, err := dbBuilt.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
			Model:    modelPaid,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
		})
		require.NoError(t, err)
		require.Equal(t, keyFunded, tier2PaidReq.Auth.APIKey, "Tier 2 persisted DB edge must prefer confirmed keyFunded over cold-start unknown keyZero")

		// 2. Fallback check: if keyFunded ALSO exhausts Credits ($0, confirmed ineligible for paid)
		// while keyZero is still cold-start unknown, zero confirmed-eligible keys exist for paid,
		// so selection must fall back to keyZero rather than globally disabling unknown keys!
		fundedBalance.Store("0")
		snap2 := client.Channel.Query().Where(channel.IDEQ(entCh.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		qNoConfirmedPaid, err := checker.CheckQuota(ctx, snap2)
		require.NoError(t, err)
		quotaSvc.reconcileAndSaveQuotaStatus(ctx, snap2, "vercel", "", qNoConfirmedPaid, fixedNow.Add(time.Minute), false, resolveQuotaCASBaseline(snap2, nil))
		require.NoError(t, svc.enabledChannelsCache.Load(ctx, true))

		serving2 := svc.GetEnabledChannel(entCh.ID)
		require.NotNil(t, serving2)
		fallbackPaidReq, err := serving2.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
			Model:    modelPaid,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
		})
		require.NoError(t, err)
		require.Equal(t, keyZero, fallbackPaidReq.Auth.APIKey, "when no confirmed-eligible key exists for paid, unknown keyZero must remain available as fallback")

		// 3. Recovery check: once keyFunded is replenished ($12) and keyZero's catalog recovers,
		// keyZero becomes confirmed eligible for pass (Priority #1) while paid stays on keyFunded!
		fundedBalance.Store("12.00")
		degradeZeroCatalog.Store(false)
		snap3 := client.Channel.Query().Where(channel.IDEQ(entCh.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		qRecovered, err := checker.CheckQuota(ctx, snap3)
		require.NoError(t, err)
		quotaSvc.reconcileAndSaveQuotaStatus(ctx, snap3, "vercel", "", qRecovered, fixedNow.Add(2*time.Minute), false, resolveQuotaCASBaseline(snap3, nil))
		require.NoError(t, svc.enabledChannelsCache.Load(ctx, true))

		serving3 := svc.GetEnabledChannel(entCh.ID)
		require.NotNil(t, serving3)
		recPassReq, err := serving3.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
			Model:    modelPass,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
		})
		require.NoError(t, err)
		require.Equal(t, keyZero, recPassReq.Auth.APIKey, "recovered keyZero must reclaim Priority #1 for Token Pass model")

		recPaidReq, err := serving3.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
			Model:    modelPaid,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
		})
		require.NoError(t, err)
		require.Equal(t, keyFunded, recPaidReq.Auth.APIKey, "paid model must still route to funded keyFunded")
	})
}
