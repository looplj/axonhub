package gql

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/99designs/gqlgen/client"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestNormalizeFetchModelsProxy(t *testing.T) {
	proxy, err := normalizeFetchModelsProxy(nil)
	require.NoError(t, err)
	require.Nil(t, proxy)

	for _, tc := range []struct {
		input    string
		expected httpclient.ProxyType
	}{
		{"disabled", httpclient.ProxyTypeDisabled},
		{"DISABLED", httpclient.ProxyTypeDisabled},
		{"Disabled", httpclient.ProxyTypeDisabled},
		{"environment", httpclient.ProxyTypeEnvironment},
		{"ENVIRONMENT", httpclient.ProxyTypeEnvironment},
		{" url ", httpclient.ProxyTypeURL},
		{"URL", httpclient.ProxyTypeURL},
	} {
		t.Run(tc.input, func(t *testing.T) {
			original := &httpclient.ProxyConfig{
				Type:                   httpclient.ProxyType(tc.input),
				URL:                    "http://proxy.example.test:8080",
				Username:               "user",
				Password:               "pass",
				DisableConnectionReuse: true,
			}
			normalized, err := normalizeFetchModelsProxy(original)
			require.NoError(t, err)
			require.Equal(t, tc.expected, normalized.Type)
			require.Equal(t, original.URL, normalized.URL)
			require.Equal(t, original.Username, normalized.Username)
			require.Equal(t, original.Password, normalized.Password)
			require.Equal(t, original.DisableConnectionReuse, normalized.DisableConnectionReuse)
			require.Equal(t, httpclient.ProxyType(tc.input), original.Type, "must not mutate the caller's config")
		})
	}

	for _, invalid := range []string{"", "proxy", "socks5", "direct"} {
		t.Run("invalid "+invalid, func(t *testing.T) {
			normalized, err := normalizeFetchModelsProxy(&httpclient.ProxyConfig{Type: httpclient.ProxyType(invalid)})
			require.Nil(t, normalized)
			var coded *xerrors.CodedError
			require.ErrorAs(t, err, &coded)
			require.Equal(t, xerrors.ErrCodeInvalidInput, coded.Code)
		})
	}
}

func TestFetchModelsGraphQLProxyTypes(t *testing.T) {
	db := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	t.Cleanup(func() { _ = db.Close() })

	newModelsServer := func(modelID string) (*httptest.Server, *atomic.Int32) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"` + modelID + `"}]}`))
		}))
		t.Cleanup(srv.Close)
		return srv, &calls
	}

	target, targetCalls := newModelsServer("direct")
	savedProxy, savedProxyCalls := newModelsServer("saved-proxy")

	setupCtx := authz.WithTestBypass(t.Context())
	ch := db.Channel.Create().
		SetName("graphql-proxy-preview").
		SetType(channel.TypeOpenai).
		SetBaseURL(target.URL).
		SetCredentials(objects.ChannelCredentials{APIKey: "saved"}).
		SetSettings(&objects.ChannelSettings{Proxy: &httpclient.ProxyConfig{Type: httpclient.ProxyTypeURL, URL: savedProxy.URL}}).
		SetSupportedModels([]string{"test"}).
		SetDefaultTestModel("test").
		SaveX(setupCtx)
	channels := biz.NewChannelServiceForTest(db)
	t.Cleanup(channels.Stop)

	srv := NewGraphqlHandlers(Dependencies{
		Ent:            db,
		ChannelService: channels,
		HttpClient:     httpclient.NewHttpClient(),
	})
	api := client.New(srv.Graphql, func(r *client.Request) {
		r.HTTP = r.HTTP.WithContext(authz.WithTestBypass(r.HTTP.Context()))
	})

	const query = `query FetchModels($input: FetchModelsInput!) {
		fetchModels(input: $input) { models { id } error }
	}`
	type response struct {
		FetchModels struct {
			Models []struct {
				ID string `json:"id"`
			} `json:"models"`
			Error *string `json:"error"`
		} `json:"fetchModels"`
	}
	fetch := func(t *testing.T, input map[string]any) response {
		t.Helper()
		var resp response
		require.NoError(t, api.Post(query, &resp, client.Var("input", input)))
		require.Nil(t, resp.FetchModels.Error)
		require.Len(t, resp.FetchModels.Models, 1)
		return resp
	}

	channelGUID := "gid://axonhub/Channel/" + strconv.Itoa(ch.ID)

	for _, proxyType := range []string{"URL", "url", "Url"} {
		t.Run("explicit "+proxyType, func(t *testing.T) {
			proxySrv, proxyCalls := newModelsServer("proxied")
			targetBefore, savedBefore := targetCalls.Load(), savedProxyCalls.Load()

			resp := fetch(t, map[string]any{
				"proxy":       map[string]any{"type": proxyType, "url": proxySrv.URL},
				"channelType": "openai",
				"baseURL":     target.URL,
				"apiKey":      "draft",
			})
			require.Equal(t, "proxied", resp.FetchModels.Models[0].ID)
			require.Equal(t, int32(1), proxyCalls.Load())
			require.Equal(t, targetBefore, targetCalls.Load())
			require.Equal(t, savedBefore, savedProxyCalls.Load())
		})
	}

	for _, proxyType := range []string{"DISABLED", "disabled", "Disabled"} {
		t.Run("explicit "+proxyType, func(t *testing.T) {
			targetBefore, savedBefore := targetCalls.Load(), savedProxyCalls.Load()

			resp := fetch(t, map[string]any{
				"proxy":       map[string]any{"type": proxyType},
				"channelType": "openai",
				"baseURL":     target.URL,
				"apiKey":      "draft",
				"channelID":   channelGUID,
			})
			require.Equal(t, "direct", resp.FetchModels.Models[0].ID)
			require.Equal(t, targetBefore+1, targetCalls.Load())
			require.Equal(t, savedBefore, savedProxyCalls.Load())
		})
	}

	for _, proxyType := range []string{"ENVIRONMENT", "environment", "Environment"} {
		t.Run("explicit "+proxyType, func(t *testing.T) {
			targetBefore, savedBefore := targetCalls.Load(), savedProxyCalls.Load()

			resp := fetch(t, map[string]any{
				"proxy":       map[string]any{"type": proxyType},
				"channelType": "openai",
				"baseURL":     target.URL,
				"apiKey":      "draft",
				"channelID":   channelGUID,
			})
			require.Equal(t, "direct", resp.FetchModels.Models[0].ID)
			require.Equal(t, targetBefore+1, targetCalls.Load())
			require.Equal(t, savedBefore, savedProxyCalls.Load())
		})
	}

	t.Run("omitted proxy falls back to saved channel proxy", func(t *testing.T) {
		targetBefore, savedBefore := targetCalls.Load(), savedProxyCalls.Load()

		resp := fetch(t, map[string]any{
			"channelType": "openai",
			"baseURL":     target.URL,
			"channelID":   channelGUID,
		})
		require.Equal(t, "saved-proxy", resp.FetchModels.Models[0].ID)
		require.Equal(t, targetBefore, targetCalls.Load())
		require.Equal(t, savedBefore+1, savedProxyCalls.Load())
	})

	t.Run("unknown enum is rejected before the resolver", func(t *testing.T) {
		targetBefore, savedBefore := targetCalls.Load(), savedProxyCalls.Load()

		var resp response
		err := api.Post(query, &resp, client.Var("input", map[string]any{
			"proxy":       map[string]any{"type": "PROXY"},
			"channelType": "openai",
			"baseURL":     target.URL,
			"apiKey":      "draft",
		}))
		require.Error(t, err)
		require.Contains(t, err.Error(), "ProxyType")
		require.Equal(t, targetBefore, targetCalls.Load())
		require.Equal(t, savedBefore, savedProxyCalls.Load())
	})
}

func TestFetchModelsRejectsUnknownProxyType(t *testing.T) {
	db := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	t.Cleanup(func() { _ = db.Close() })
	channels := biz.NewChannelServiceForTest(db)
	t.Cleanup(channels.Stop)
	var calls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"id":"direct"}]}`))
	}))
	defer target.Close()

	r := &queryResolver{&Resolver{modelFetcher: biz.NewModelFetcher(httpclient.NewHttpClient(), channels)}}
	result, err := r.FetchModels(authz.WithTestBypass(t.Context()), biz.FetchModelsInput{
		Proxy:       &httpclient.ProxyConfig{Type: "PROXY"},
		ChannelType: "openai",
		BaseURL:     target.URL,
		APIKey:      lo.ToPtr("draft"),
	})
	require.Nil(t, result)
	var coded *xerrors.CodedError
	require.ErrorAs(t, err, &coded)
	require.Equal(t, xerrors.ErrCodeInvalidInput, coded.Code)
	require.Zero(t, calls.Load())
}
