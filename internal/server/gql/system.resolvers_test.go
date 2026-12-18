package gql

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/gc"
)

func setupTestSystemMutationResolver(t *testing.T) (*mutationResolver, context.Context, *ent.Client) {
	t.Helper()

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=1")
	systemService := &biz.SystemService{
		Cache: xcache.NewFromConfig[ent.System](xcache.Config{Mode: xcache.ModeMemory}),
	}

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	resolver := &mutationResolver{&Resolver{systemService: systemService}}
	return resolver, ctx, client
}

func TestStoragePolicyDiscardBase64MediaGraphQL(t *testing.T) {
	resolver, ctx, client := setupTestSystemMutationResolver(t)
	defer client.Close()

	_, err := client.System.Create().SetKey(biz.SystemKeyStoragePolicy).
		SetValue(`{"store_request_body":true}`).Save(ctx)
	require.NoError(t, err)

	server := handler.NewDefaultServer(NewExecutableSchema(Config{Resolvers: resolver.Resolver}))
	query := `query { storagePolicy { storeRequestBody discardBase64Media } }`
	for _, step := range []struct {
		name     string
		query    string
		expected string
	}{
		{"legacy value defaults to false", query, `{"data":{"storagePolicy":{"storeRequestBody":true,"discardBase64Media":false}}}`},
		{"enable", `mutation { updateStoragePolicy(input:{storeRequestBody:true,discardBase64Media:true}) }`, `{"data":{"updateStoragePolicy":true}}`},
		{"enabled value round trips", query, `{"data":{"storagePolicy":{"storeRequestBody":true,"discardBase64Media":true}}}`},
		{"legacy client disables body storage", `mutation { updateStoragePolicy(input:{storeRequestBody:false}) }`, `{"data":{"updateStoragePolicy":true}}`},
		{"preference survives disabled body storage", query, `{"data":{"storagePolicy":{"storeRequestBody":false,"discardBase64Media":true}}}`},
		{"explicit false clears preference", `mutation { updateStoragePolicy(input:{storeRequestBody:true,discardBase64Media:false}) }`, `{"data":{"updateStoragePolicy":true}}`},
		{"cleared value round trips", query, `{"data":{"storagePolicy":{"storeRequestBody":true,"discardBase64Media":false}}}`},
	} {
		t.Run(step.name, func(t *testing.T) {
			payload, err := json.Marshal(map[string]string{"query": step.query})
			require.NoError(t, err)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/graphql", strings.NewReader(string(payload)))
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, req)
			require.Equal(t, http.StatusOK, response.Code)
			require.JSONEq(t, step.expected, response.Body.String())
		})
	}
}

func TestStoragePolicyZstdGraphQL(t *testing.T) {
	db := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer db.Close()
	system := biz.NewSystemService(biz.SystemServiceParams{Ent: db, RequestBodyZstd: true, CacheConfig: xcache.Config{Mode: xcache.ModeMemory}})
	server := handler.NewDefaultServer(NewExecutableSchema(Config{Resolvers: &Resolver{client: db, systemService: system}}))
	execute := func(query string, scopes ...string) map[string]any {
		t.Helper()
		payload, err := json.Marshal(map[string]string{"query": query})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/admin/graphql", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		ctx := authz.NewUserContext(ent.NewContext(req.Context(), db), 123)
		ctx = contexts.WithUser(ctx, &ent.User{ID: 123, Scopes: scopes})
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, req.WithContext(ctx))
		var result map[string]any
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result), recorder.Body.String())
		return result
	}
	read := `{ storagePolicy { requestBodyZstd } }`
	assertRead := func(want bool) {
		t.Helper()
		result := execute(read, "read_settings")
		require.NotContains(t, result, "errors")
		require.Equal(t, map[string]any{"storagePolicy": map[string]any{"requestBodyZstd": want}}, result["data"])
	}
	mutation := func(input string) string {
		return `mutation { updateStoragePolicy(input:` + input + `) }`
	}
	assertRead(true)
	require.Contains(t, execute(read, "write_settings"), "errors")
	writeFalse := mutation(`{requestBodyZstd:false}`)
	require.Contains(t, execute(writeFalse, "read_settings"), "errors")
	assertRead(true)
	for _, input := range []string{`{requestBodyZstd:false}`, `{storeRequestBody:true}`, `{requestBodyZstd:null}`} {
		result := execute(mutation(input), "write_settings")
		require.NotContains(t, result, "errors")
		require.Equal(t, map[string]any{"updateStoragePolicy": true}, result["data"])
		assertRead(false)
	}
	require.NotContains(t, execute(mutation(`{requestBodyZstd:true}`), "write_settings"), "errors")
	assertRead(true)
}

func TestMutationResolver_TriggerGcCleanupUsesFreshTransactions(t *testing.T) {
	resolver, ctx, client := setupTestSystemMutationResolver(t)
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	resolver.gcWorker = &gc.Worker{Ent: client, SystemService: resolver.systemService}

	project, err := client.Project.Create().SetName("manual cleanup").Save(ctx)
	require.NoError(t, err)

	var requestID int
	// synctest.Test waits for the cleanup goroutine to exit before returning.
	synctest.Test(t, func(t *testing.T) {
		old, err := client.Request.Create().
			SetProjectID(project.ID).
			SetCreatedAt(time.Now().AddDate(0, 0, -7)).
			SetModelID("test-model").
			SetFormat("openai/chat_completions").
			SetSource(request.SourceAPI).
			SetStatus(request.StatusCompleted).
			SetRequestBody(objects.JSONRawMessage(`{"prompt":"expired"}`)).
			SetResponseBody(objects.JSONRawMessage(`{"answer":"expired"}`)).
			Save(ctx)
		require.NoError(t, err)
		requestID = old.ID

		// Reproduce the context the background job sees after GraphQL commits.
		callerCtx := contexts.WithUser(ctx, &ent.User{ID: 1, IsOwner: true})
		txCtx, tx, err := client.OpenTx(callerCtx)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())

		ok, err := resolver.TriggerGcCleanup(txCtx, gc.TriggerGcCleanupInput{
			RequestBodiesCleanupDays:  3,
			ResponseBodiesCleanupDays: 3,
		})
		require.NoError(t, err)
		require.True(t, ok)
	})

	row, err := client.Request.Get(ctx, requestID)
	require.NoError(t, err)
	require.JSONEq(t, `{}`, string(row.RequestBody))
	require.JSONEq(t, `{}`, string(row.ResponseBody))
}

func TestMutationResolver_UpdateSystemChannelSettings_MergesAutoSyncWithoutOverwritingProbe(t *testing.T) {
	resolver, ctx, client := setupTestSystemMutationResolver(t)
	defer client.Close()

	err := resolver.systemService.SetChannelSetting(ctx, biz.SystemChannelSettings{
		Probe: biz.ChannelProbeSetting{
			Enabled:   true,
			Frequency: biz.ProbeFrequency5Min,
		},
		AutoSync: biz.ChannelModelAutoSyncSetting{
			Frequency: biz.AutoSyncFrequencyOneHour,
		},
	})
	require.NoError(t, err)

	ok, err := resolver.UpdateSystemChannelSettings(ctx, biz.UpdateSystemChannelSettings{
		AutoSync: &biz.ChannelModelAutoSyncSetting{
			Frequency: biz.AutoSyncFrequencySixHours,
		},
	})
	require.NoError(t, err)
	require.True(t, ok)

	setting, err := resolver.systemService.ChannelSetting(ctx)
	require.NoError(t, err)
	require.True(t, setting.Probe.Enabled)
	require.Equal(t, biz.ProbeFrequency5Min, setting.Probe.Frequency)
	require.Equal(t, biz.AutoSyncFrequencySixHours, setting.AutoSync.Frequency)
}

func TestMutationResolver_UpdateProviderQuotaCollectionSettings_MergesProviders(t *testing.T) {
	resolver, ctx, client := setupTestSystemMutationResolver(t)
	defer client.Close()

	require.NoError(t, resolver.systemService.UpdateProviderQuotaCollectionSettings(ctx, nil, []biz.ProviderQuotaCollectionProvider{
		{Provider: "codex", Enabled: false},
	}))

	ok, err := resolver.UpdateProviderQuotaCollectionSettings(ctx, UpdateProviderQuotaCollectionSettingsInput{
		Providers: []*ProviderQuotaCollectionProviderInput{
			{Provider: "minimax", Enabled: false},
		},
	})
	require.NoError(t, err)
	require.True(t, ok)

	settings, err := resolver.systemService.ProviderQuotaCollectionSettings(ctx)
	require.NoError(t, err)
	require.False(t, settings.Providers["codex"])
	require.False(t, settings.Providers["minimax"])
	require.True(t, settings.Providers["zhipu"])
}

func TestMutationResolver_UpdateProviderQuotaCollectionSettings_RejectsInvalidProviders(t *testing.T) {
	resolver, ctx, client := setupTestSystemMutationResolver(t)
	defer client.Close()

	_, err := resolver.UpdateProviderQuotaCollectionSettings(ctx, UpdateProviderQuotaCollectionSettingsInput{
		Providers: []*ProviderQuotaCollectionProviderInput{
			{Provider: "unsupported", Enabled: false},
		},
	})
	require.ErrorContains(t, err, "unsupported provider quota type")

	_, err = resolver.UpdateProviderQuotaCollectionSettings(ctx, UpdateProviderQuotaCollectionSettingsInput{
		Providers: []*ProviderQuotaCollectionProviderInput{
			{Provider: "minimax", Enabled: false},
			{Provider: "minimax", Enabled: true},
		},
	})
	require.ErrorContains(t, err, "duplicate provider quota type")
}

func TestMutationResolver_UpdateSystemChannelSettings_MergesProbeWithoutOverwritingAutoSync(t *testing.T) {
	resolver, ctx, client := setupTestSystemMutationResolver(t)
	defer client.Close()

	err := resolver.systemService.SetChannelSetting(ctx, biz.SystemChannelSettings{
		Probe: biz.ChannelProbeSetting{
			Enabled:   true,
			Frequency: biz.ProbeFrequency5Min,
		},
		AutoSync: biz.ChannelModelAutoSyncSetting{
			Frequency: biz.AutoSyncFrequencySixHours,
		},
	})
	require.NoError(t, err)

	ok, err := resolver.UpdateSystemChannelSettings(ctx, biz.UpdateSystemChannelSettings{
		Probe: &biz.ChannelProbeSetting{
			Enabled:   false,
			Frequency: biz.ProbeFrequency1Hour,
		},
	})
	require.NoError(t, err)
	require.True(t, ok)

	setting, err := resolver.systemService.ChannelSetting(ctx)
	require.NoError(t, err)
	require.False(t, setting.Probe.Enabled)
	require.Equal(t, biz.ProbeFrequency1Hour, setting.Probe.Frequency)
	require.Equal(t, biz.AutoSyncFrequencySixHours, setting.AutoSync.Frequency)
}

func TestMutationResolver_UpdateSystemChannelSettings_MergesPrompts(t *testing.T) {
	resolver, ctx, client := setupTestSystemMutationResolver(t)
	defer client.Close()

	err := resolver.systemService.SetChannelSetting(ctx, biz.SystemChannelSettings{
		Probe: biz.ChannelProbeSetting{
			Enabled:   true,
			Frequency: biz.ProbeFrequency5Min,
		},
		AutoSync: biz.ChannelModelAutoSyncSetting{
			Frequency: biz.AutoSyncFrequencyOneHour,
		},
		TestSystemPrompt: "initial system",
		TestUserPrompt:   "initial user",
	})
	require.NoError(t, err)

	userPrompt := "updated user"
	ok, err := resolver.UpdateSystemChannelSettings(ctx, biz.UpdateSystemChannelSettings{
		TestUserPrompt: &userPrompt,
	})
	require.NoError(t, err)
	require.True(t, ok)

	setting, err := resolver.systemService.ChannelSetting(ctx)
	require.NoError(t, err)
	require.Equal(t, "initial system", setting.TestSystemPrompt)
	require.Equal(t, "updated user", setting.TestUserPrompt)
	require.True(t, setting.Probe.Enabled)
	require.Equal(t, biz.AutoSyncFrequencyOneHour, setting.AutoSync.Frequency)

	emptyPrompt := ""
	ok, err = resolver.UpdateSystemChannelSettings(ctx, biz.UpdateSystemChannelSettings{
		TestSystemPrompt: &emptyPrompt,
	})
	require.NoError(t, err)
	require.True(t, ok)

	setting, err = resolver.systemService.ChannelSetting(ctx)
	require.NoError(t, err)
	require.Equal(t, "You are a helpful assistant.", setting.TestSystemPrompt)
	require.Equal(t, "updated user", setting.TestUserPrompt)
}

func TestMutationResolver_UpdateQuotaRoutingSettings_RoundTrips(t *testing.T) {
	resolver, ctx, client := setupTestSystemMutationResolver(t)
	defer client.Close()

	mode := objects.QuotaRoutingModeBackpressure
	ok, err := resolver.UpdateQuotaRoutingSettings(ctx, UpdateQuotaRoutingSettingsInput{DefaultMode: &mode})
	require.NoError(t, err)
	require.True(t, ok)

	settings, err := resolver.systemService.QuotaRoutingSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, objects.QuotaRoutingModeBackpressure, settings.DefaultMode)

	ok, err = resolver.UpdateQuotaRoutingSettings(ctx, UpdateQuotaRoutingSettingsInput{})
	require.NoError(t, err)
	require.True(t, ok)
	settings, err = resolver.systemService.QuotaRoutingSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, objects.QuotaRoutingModeBackpressure, settings.DefaultMode)
}

func TestMutationResolver_UpdateQuotaRoutingSettings_RejectsUnauthorizedCaller(t *testing.T) {
	resolver, _, client := setupTestSystemMutationResolver(t)
	defer client.Close()

	_, err := resolver.UpdateQuotaRoutingSettings(context.Background(), UpdateQuotaRoutingSettingsInput{})
	require.ErrorContains(t, err, "permission denied: requires write_settings scope")
}

func TestUpdateQuotaRoutingSettingsInput_RejectsInvalidEnum(t *testing.T) {
	ec := &executionContext{}

	_, err := ec.unmarshalInputUpdateQuotaRoutingSettingsInput(context.Background(), map[string]any{
		"defaultMode": "INVALID_MODE",
	})
	require.Error(t, err)
}

func TestSystemSchema_DoesNotExposeQuotaEnforcementAPI(t *testing.T) {
	schema, err := os.ReadFile("system.graphql")
	require.NoError(t, err)
	require.NotContains(t, string(schema), "QuotaEnforcementMode")
	require.NotContains(t, string(schema), "QuotaEnforcementSettings")
}

func TestUpdateSystemChannelSettingsInput_PromptPresence(t *testing.T) {
	ec := &executionContext{}

	tests := []struct {
		name           string
		input          map[string]any
		expectedSystem *string
		expectedUser   *string
	}{
		{name: "omitted", input: map[string]any{}},
		{name: "null", input: map[string]any{"testSystemPrompt": nil, "testUserPrompt": nil}},
		{
			name:           "empty",
			input:          map[string]any{"testSystemPrompt": "", "testUserPrompt": " "},
			expectedSystem: lo.ToPtr(""),
			expectedUser:   lo.ToPtr(" "),
		},
		{
			name:           "value",
			input:          map[string]any{"testSystemPrompt": "custom system", "testUserPrompt": "custom user"},
			expectedSystem: lo.ToPtr("custom system"),
			expectedUser:   lo.ToPtr("custom user"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input, err := ec.unmarshalInputUpdateSystemChannelSettingsInput(t.Context(), tt.input)
			require.NoError(t, err)
			require.Equal(t, tt.expectedSystem, input.TestSystemPrompt)
			require.Equal(t, tt.expectedUser, input.TestUserPrompt)
		})
	}
}
