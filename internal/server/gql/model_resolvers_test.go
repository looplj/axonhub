package gql

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/99designs/gqlgen/client"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/role"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestFetchModelsProxyCredentials(t *testing.T) {
	db := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer db.Close()
	ch := db.Channel.Create().SetName("proxy-preview").SetType(channel.TypeOpenai).
		SetBaseURL("http://models.invalid").SetCredentials(objects.ChannelCredentials{APIKey: "saved"}).
		SetSupportedModels([]string{"test"}).SetDefaultTestModel("test").SaveX(authz.WithTestBypass(t.Context()))
	channels := biz.NewChannelServiceForTest(db)
	defer channels.Stop()
	r := &queryResolver{&Resolver{modelFetcher: biz.NewModelFetcher(httpclient.NewHttpClient(), channels)}}

	var proxyCalls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		proxyCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"proxied"}]}`))
	}))
	defer proxy.Close()

	grants := []string{string(scopes.ScopeReadChannels), string(scopes.ScopeWriteChannels)}
	keyCtx := contexts.WithAPIKey(authz.NewAPIKeyContext(t.Context(), 1, 1), &ent.APIKey{
		ID: 1, ProjectID: 1, Type: apikey.TypeServiceAccount, Scopes: grants,
	})
	userCtx := contexts.WithUser(authz.NewUserContext(t.Context(), 1), &ent.User{ID: 1, Scopes: grants})
	input := biz.FetchModelsInput{
		ChannelID: &ch.ID, ChannelType: ch.Type.String(), BaseURL: ch.BaseURL,
		Proxy: &httpclient.ProxyConfig{Type: httpclient.ProxyTypeURL, URL: proxy.URL},
	}

	for _, typ := range []channel.Type{channel.TypeOpenai, channel.TypeCline, channel.TypeAntigravity, channel.TypeClaudecode} {
		t.Run(typ.String(), func(t *testing.T) {
			preview := input
			preview.ChannelType = typ.String()
			for _, key := range []*string{nil, lo.ToPtr(""), lo.ToPtr("  ")} {
				preview.APIKey = key
				result, err := r.FetchModels(keyCtx, preview)
				require.Nil(t, result)
				var forbidden *xerrors.CodedError
				require.ErrorAs(t, err, &forbidden)
				require.Equal(t, xerrors.ErrCodeForbidden, forbidden.Code)
			}
		})
	}
	require.Zero(t, proxyCalls.Load())

	for _, tc := range []struct {
		name string
		ctx  context.Context
		id   *int
		key  *string
	}{
		{"user with saved credentials", userCtx, &ch.ID, nil},
		{"service account with replacement key", keyCtx, &ch.ID, lo.ToPtr("replacement")},
		{"service account with draft", keyCtx, nil, lo.ToPtr("draft")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preview := input
			preview.ChannelID, preview.APIKey = tc.id, tc.key
			result, err := r.FetchModels(tc.ctx, preview)
			require.NoError(t, err)
			require.Nil(t, result.Error)
			require.Len(t, result.Models, 1)
			require.Equal(t, "proxied", result.Models[0].ID)
		})
	}
}

func TestQueryModels_ProjectAPIKeyManagerCanReadModels(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:query-models-project-access?mode=memory&_fk=1")
	defer client.Close()

	setupCtx := authz.WithTestBypass(context.Background())
	project := client.Project.Create().SetName("query-models-project").SaveX(setupCtx)
	roleEntity := client.Role.Create().
		SetName("Developer").
		SetLevel(role.LevelProject).
		SetProjectID(project.ID).
		SetScopes([]string{"write_api_keys"}).
		SaveX(setupCtx)
	userEntity := client.User.Create().
		SetEmail("query-models-user@example.com").
		SetPassword("password").
		SetStatus(user.StatusActivated).
		SaveX(setupCtx)
	client.UserProject.Create().SetUserID(userEntity.ID).SetProjectID(project.ID).SaveX(setupCtx)
	client.UserRole.Create().SetUserID(userEntity.ID).SetRoleID(roleEntity.ID).SaveX(setupCtx)
	client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("query-models-channel").
		SetCredentials(objects.ChannelCredentials{APIKey: "key"}).
		SetSupportedModels([]string{"project-model"}).
		SetDefaultTestModel("project-model").
		SetStatus(channel.StatusEnabled).
		SaveX(setupCtx)

	userWithEdges := client.User.Query().Where(user.IDEQ(userEntity.ID)).WithRoles().WithProjectUsers().OnlyX(setupCtx)
	ctx := ent.NewContext(context.Background(), client)
	ctx = authz.NewUserContext(ctx, userWithEdges.ID)
	ctx = contexts.WithUser(ctx, userWithEdges)
	ctx = contexts.WithProjectID(ctx, project.ID)

	systemService := biz.NewSystemService(biz.SystemServiceParams{
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
		Ent:         client,
	})
	channelService := biz.NewChannelServiceForTest(client)
	modelService := biz.NewModelService(biz.ModelServiceParams{
		ModelCache: biz.NewModelCacheService(biz.ModelCacheServiceParams{
			Ent: client,
		}),
		ChannelService: channelService,
		SystemService:  systemService,
		Ent:            client,
	})
	resolver := &queryResolver{&Resolver{
		client:         client,
		systemService:  systemService,
		channelService: channelService,
		modelService:   modelService,
	}}

	models, err := resolver.QueryModels(ctx, QueryModelsInput{})
	require.NoError(t, err)
	require.Contains(t, models, &biz.ModelIdentityWithStatus{ID: "project-model", Status: channel.StatusEnabled})
	channels, err := resolver.AllChannelSummarys(ctx, nil)
	require.NoError(t, err)
	require.Len(t, channels, 1)

	pluginCtx, err := authz.DelegatePlugin(ctx, 1, []string{"write_api_keys"})
	require.NoError(t, err)
	pluginModels, err := resolver.QueryModels(pluginCtx, QueryModelsInput{})
	require.NoError(t, err)
	require.Equal(t, models, pluginModels)
	pluginChannels, err := resolver.AllChannelSummarys(pluginCtx, nil)
	require.NoError(t, err)
	require.Len(t, pluginChannels, 1)
	require.Equal(t, channels[0].ID, pluginChannels[0].ID)
	revoked, err := authz.DelegatePlugin(ctx, 2, nil)
	require.NoError(t, err)
	_, err = resolver.QueryModels(revoked, QueryModelsInput{})
	require.Error(t, err)
	_, err = resolver.AllChannelSummarys(revoked, nil)
	require.Error(t, err)

	ctxWithoutProject := ent.NewContext(context.Background(), client)
	ctxWithoutProject = authz.NewUserContext(ctxWithoutProject, userWithEdges.ID)
	ctxWithoutProject = contexts.WithUser(ctxWithoutProject, userWithEdges)
	_, err = resolver.QueryModels(ctxWithoutProject, QueryModelsInput{})
	require.Error(t, err)
}

func TestCreateModelReferencePricesGraphQL(t *testing.T) {
	db := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	t.Cleanup(func() { _ = db.Close() })
	srv := NewGraphqlHandlers(Dependencies{Ent: db, ModelService: biz.NewModelService(biz.ModelServiceParams{Ent: db})})
	api := client.New(srv.Graphql, func(r *client.Request) { r.HTTP = r.HTTP.WithContext(authz.WithTestBypass(r.HTTP.Context())) })
	const create = `mutation Create($input: CreateModelInput!, $edits: [ManualPriceEdit!]) {
		createModel(input:$input, editedPrices:$edits) { missingReferencePrices modelCard { cost { input output } } }
	}`
	input := map[string]any{
		"developer": "dev", "name": "Manual", "modelID": "manual", "icon": "dev", "group": "dev",
		"modelCard": map[string]any{"cost": map[string]float64{"input": 3, "output": 0}},
		"settings":  map[string]any{"associations": []any{}},
	}
	var response struct {
		CreateModel struct {
			MissingReferencePrices []string
			ModelCard              struct {
				Cost struct{ Input, Output float64 }
			}
		}
	}
	edits := []map[string]any{{"field": "cacheRead", "missing": true}, {"field": "cacheWrite", "missing": true}}
	require.NoError(t, api.Post(create, &response, client.Var("input", input), client.Var("edits", edits)))
	require.ElementsMatch(t, []string{"cacheRead", "cacheWrite"}, response.CreateModel.MissingReferencePrices)
	require.Equal(t, 3.0, response.CreateModel.ModelCard.Cost.Input)
	require.Zero(t, response.CreateModel.ModelCard.Cost.Output)
	stored := db.Model.Query().OnlyX(authz.WithTestBypass(t.Context()))
	require.Nil(t, stored.ModelCard.ReferencePrice("cacheWrite"))
	require.Equal(t, 0.0, *stored.ModelCard.ReferencePrice("output"))
	input["modelID"], input["name"] = "legacy", "Legacy"
	require.NoError(t, api.Post(create, &response, client.Var("input", input)))
	require.Empty(t, response.CreateModel.MissingReferencePrices)
	input["modelID"], input["name"] = "invalid", "Invalid"
	err := api.Post(create, &response, client.Var("input", input), client.Var("edits", []map[string]any{{"field": "typo", "missing": true}}))
	require.Error(t, err)
	require.Equal(t, 2, db.Model.Query().CountX(authz.WithTestBypass(t.Context())))
}
