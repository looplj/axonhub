// 职责: 验证 Interactions 的渠道路由和 Vertex 凭证资源绑定。
// 关联文件:
//
//	internal/server/biz/channel_interactions.go
//	internal/server/biz/channel_llm.go
package biz

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer/interactions"
)

// This smoke test uses the production credential resolver, including its OAuth
// token cache, rather than the SDK token source used by the LLM module tests.
func TestInteractionsLiveChannel(t *testing.T) {
	if os.Getenv("AXONHUB_INTERACTIONS_LIVE") != "1" {
		t.Skip("set AXONHUB_INTERACTIONS_LIVE=1 to run billable integration tests")
	}
	for _, kind := range []channel.Type{channel.TypeGemini, channel.TypeGeminiVertex} {
		t.Run(string(kind), func(t *testing.T) {
			client := enttest.NewEntClient(t, "sqlite3", "file:interactions-live?mode=memory&_fk=0")
			defer client.Close()
			ctx := contexts.EnsureContainer(authz.WithTestBypass(t.Context()))
			base := "https://generativelanguage.googleapis.com"
			var credentials objects.ChannelCredentials
			if kind == channel.TypeGeminiVertex {
				base = "https://aiplatform.googleapis.com/v1"
				data, err := os.ReadFile(os.Getenv("AXONHUB_VERTEX_SA_FILE"))
				require.NoError(t, err)
				credentials.VertexServiceAccounts = []objects.GCPCredential{{JSONData: string(data), ProjectID: os.Getenv("AXONHUB_VERTEX_PROJECT"), Region: "global"}}
			} else {
				data, err := os.ReadFile(os.Getenv("AXONHUB_GEMINI_API_KEY_FILE"))
				require.NoError(t, err)
				credentials.APIKey = strings.TrimSpace(string(data))
			}
			const model = "gemini-3.8-flash"
			entry := client.Channel.Create().SetName("live").SetType(kind).SetBaseURL(base).
				SetCredentials(credentials).SetSupportedModels([]string{model}).SetDefaultTestModel(model).
				SetEndpoints([]objects.ChannelEndpoint{{APIFormat: llm.APIFormatGeminiInteractions.String()}}).SaveX(ctx)
			built, err := NewChannelServiceForTest(client).buildChannelWithOutbounds(entry)
			require.NoError(t, err)
			out, err := BuildOutboundByAPIFormat(built, llm.APIFormatGeminiInteractions.String())
			require.NoError(t, err)
			h, err := out.TransformRequest(ctx, vertexChatRequest(model))
			require.NoError(t, err)
			if kind == channel.TypeGeminiVertex {
				require.Equal(t, "bearer", h.Auth.Type)
			}
			response, err := built.HTTPClient.Do(ctx, h)
			if err != nil {
				t.Fatalf("live channel HTTP failure (%T)", err)
			}
			r, err := out.TransformResponse(ctx, response)
			require.NoError(t, err)
			require.NotEmpty(t, r.Choices)
			require.NotNil(t, r.Usage)
			wire, err := interactions.NewInboundTransformer().TransformResponse(ctx, r)
			require.NoError(t, err)
			require.True(t, json.Valid(wire.Body))
		})
	}
}

func TestVertexInteractionsRoot(t *testing.T) {
	for _, tc := range []struct{ root, want string }{
		{"https://aiplatform.googleapis.com/v1/projects/p/locations/global", "https://aiplatform.googleapis.com/v1beta1/projects/p/locations/global"},
		{"https://aiplatform.googleapis.com/v1/projects/p/locations/us", "https://aiplatform.us.rep.googleapis.com/v1beta1/projects/p/locations/us"},
		{"https://aiplatform.googleapis.com/v1beta1/projects/p/locations/eu", "https://aiplatform.eu.rep.googleapis.com/v1beta1/projects/p/locations/eu"},
		{"https://proxy.example/google/v1/projects/p/locations/global", "https://proxy.example/google/v1beta1/projects/p/locations/global"},
		{"https://proxy.example/v1/projects/p/locations/global", "https://proxy.example/v1beta1/projects/p/locations/global"},
		{"https://aiplatform.googleapis.com/v1/projects/p/locations/us-central1", ""},
		{"https://aiplatform.googleapis.com/v1", ""},
	} {
		t.Run(tc.root, func(t *testing.T) {
			got, err := vertexInteractionsRoot(tc.root)
			if tc.want == "" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.want, got)
			}
		})
	}
}

func TestInteractionsChannelEndpointRouting(t *testing.T) {
	for _, kind := range []channel.Type{channel.TypeGemini, channel.TypeGeminiVertex} {
		t.Run(string(kind), func(t *testing.T) {
			client := enttest.NewEntClient(t, "sqlite3", "file:interactions?mode=memory&_fk=0")
			defer client.Close()
			ctx := contexts.EnsureContainer(authz.WithTestBypass(t.Context()))
			credentials := objects.ChannelCredentials{APIKey: "developer-key"}
			baseURL := "https://generativelanguage.googleapis.com"
			wantURL := baseURL + "/v1beta/interactions"
			wantKey := "developer-key"
			if kind == channel.TypeGeminiVertex {
				credentials = objects.ChannelCredentials{VertexAPIKeys: []objects.VertexAPIKey{{APIKey: "vertex-key", ProjectID: "test-project", Region: "global"}}}
				baseURL = "https://aiplatform.googleapis.com/v1"
				wantURL = "https://aiplatform.googleapis.com/v1beta1/projects/test-project/locations/global/interactions"
				wantKey = "vertex-key"
			}
			entity := client.Channel.Create().SetName("interactions").SetType(kind).SetBaseURL(baseURL).
				SetCredentials(credentials).SetSupportedModels([]string{"gemini-3.8-flash"}).SetDefaultTestModel("gemini-3.8-flash").
				SetEndpoints([]objects.ChannelEndpoint{{APIFormat: llm.APIFormatGeminiInteractions.String()}}).SaveX(ctx)
			svc := NewChannelServiceForTest(client)
			built, err := svc.buildChannelWithOutbounds(entity)
			require.NoError(t, err)
			out, err := BuildOutboundByAPIFormat(built, llm.APIFormatGeminiInteractions.String())
			require.NoError(t, err)
			req, err := out.TransformRequest(ctx, vertexChatRequest("gemini-3.8-flash"))
			require.NoError(t, err)
			require.Equal(t, wantURL, req.URL)
			require.Equal(t, wantKey, req.Auth.APIKey)
			var body map[string]any
			require.NoError(t, json.Unmarshal(req.Body, &body))
			require.Equal(t, false, body["store"])
		})
	}
}
