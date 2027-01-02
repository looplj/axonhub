// 职责: 验证插件市场代理配置解析、优先级回退、系统代理规则及端到端代理路由。
// 关联文件:
//   internal/server/plugin/market_proxy.go
//   internal/server/plugin/market.go
//   internal/server/plugin/manager.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package plugin

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/pkg/xcache"
)

// clearProxyEnv empties every proxy variable httpproxy.FromEnvironment reads,
// in both cases, so a developer's own settings cannot change the result.
func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"} {
		t.Setenv(name, "")
	}
}

func TestParseMarketProxyURL(t *testing.T) {
	t.Run("empty returns nil", func(t *testing.T) {
		parsed, err := parseMarketProxyURL("   ")
		require.NoError(t, err)
		require.Nil(t, parsed)
	})

	for _, raw := range []string{
		"http://127.0.0.1:7890",
		"https://proxy.example.com:8443",
		"socks5://127.0.0.1:1080",
		"socks5h://user:pass@127.0.0.1:1080",
	} {
		t.Run("valid "+raw, func(t *testing.T) {
			parsed, err := parseMarketProxyURL(raw)
			require.NoError(t, err)
			require.NotNil(t, parsed)
		})
	}

	for _, raw := range []string{
		"ftp://127.0.0.1:21",
		"127.0.0.1:7890",
		"http://",
		"http://:7890",
		"://bad",
	} {
		t.Run("invalid "+raw, func(t *testing.T) {
			_, err := parseMarketProxyURL(raw)
			require.Error(t, err)
		})
	}
}

func TestMarketProxyPrecedence(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, MarketIndexURL, nil)
	require.NoError(t, err)

	explicit, err := parseMarketProxyURL("http://127.0.0.1:9001")
	require.NoError(t, err)

	sysEnabled := func() (systemProxySettings, bool) {
		return systemProxySettings{
			Enabled:  true,
			Server:   "127.0.0.1:7890",
			Override: "localhost;127.*;<local>",
		}, true
	}

	t.Run("explicit overrides env and system", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9002")
		t.Setenv("NO_PROXY", "")

		fn := buildMarketProxyFunc(explicit, sysEnabled)
		got, err := fn(req)
		require.NoError(t, err)
		require.Equal(t, "http://127.0.0.1:9001", got.String())
	})

	t.Run("env overrides system", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9002")
		t.Setenv("NO_PROXY", "")

		fn := buildMarketProxyFunc(nil, sysEnabled)
		got, err := fn(req)
		require.NoError(t, err)
		require.Equal(t, "http://127.0.0.1:9002", got.String())
	})

	t.Run("env NO_PROXY bypasses without falling back to system", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9002")
		t.Setenv("NO_PROXY", "githubusercontent.com")

		fn := buildMarketProxyFunc(nil, sysEnabled)
		got, err := fn(req)
		require.NoError(t, err)
		require.Nil(t, got)
	})

	t.Run("env NO_PROXY alone bypasses the system proxy", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("NO_PROXY", "githubusercontent.com")

		fn := buildMarketProxyFunc(nil, sysEnabled)
		got, err := fn(req)
		require.NoError(t, err)
		require.Nil(t, got)
	})

	t.Run("env NO_PROXY for another host keeps the system proxy", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("NO_PROXY", "example.com")

		fn := buildMarketProxyFunc(nil, sysEnabled)
		got, err := fn(req)
		require.NoError(t, err)
		require.Equal(t, "http://127.0.0.1:7890", got.String())
	})

	t.Run("system proxy used when explicit and env are unset", func(t *testing.T) {
		clearProxyEnv(t)

		fn := buildMarketProxyFunc(nil, sysEnabled)
		got, err := fn(req)
		require.NoError(t, err)
		require.Equal(t, "http://127.0.0.1:7890", got.String())
	})

	t.Run("direct when system proxy disabled", func(t *testing.T) {
		clearProxyEnv(t)

		fn := buildMarketProxyFunc(nil, func() (systemProxySettings, bool) {
			return systemProxySettings{Enabled: false, Server: "127.0.0.1:7890"}, false
		})
		got, err := fn(req)
		require.NoError(t, err)
		require.Nil(t, got)
	})
}

func TestParseSystemProxyServer(t *testing.T) {
	tests := []struct {
		name   string
		server string
		scheme string
		want   string
	}{
		{
			name:   "bare host port defaults to http",
			server: "127.0.0.1:7890",
			scheme: "https",
			want:   "http://127.0.0.1:7890",
		},
		{
			name:   "explicit scheme preserved",
			server: "socks5://127.0.0.1:7891",
			scheme: "https",
			want:   "socks5://127.0.0.1:7891",
		},
		{
			name:   "per-scheme map selects https",
			server: "http=127.0.0.1:7890;https=127.0.0.1:7891;socks=127.0.0.1:7892",
			scheme: "https",
			want:   "http://127.0.0.1:7891",
		},
		{
			name:   "per-scheme map falls back to socks",
			server: "http=127.0.0.1:7890;socks=127.0.0.1:7892",
			scheme: "https",
			want:   "socks5://127.0.0.1:7892",
		},
		{
			name:   "malformed returns nil",
			server: "ftp://127.0.0.1:21",
			scheme: "https",
			want:   "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseSystemProxyServer(tc.server, tc.scheme)
			if tc.want == "" {
				require.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			require.Equal(t, tc.want, got.String())
		})
	}
}

func TestMatchesSystemProxyOverride(t *testing.T) {
	override := "localhost;127.*;*.local;raw.githubusercontent.com;<local>"
	require.True(t, matchesSystemProxyOverride("localhost", override))
	require.True(t, matchesSystemProxyOverride("intranet", override))
	require.True(t, matchesSystemProxyOverride("127.0.0.1", override))
	require.True(t, matchesSystemProxyOverride("::1", override))
	require.True(t, matchesSystemProxyOverride("api.local", override))
	require.True(t, matchesSystemProxyOverride("RAW.GITHUBUSERCONTENT.COM", override))
	require.False(t, matchesSystemProxyOverride("github.com", override))
}

func TestMarketClientUsesConfiguredProxyWithoutMutatingDefaultTransport(t *testing.T) {
	var proxyHits atomic.Int32
	var seenHost atomic.Value
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		seenHost.Store(r.Host)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxyServer.Close)

	defaultTransportBefore := http.DefaultTransport

	db := newPluginDB(t)
	manager, err := NewManager(ManagerParams{
		Client: db,
		Cache:  xcache.Config{Mode: xcache.ModeMemory},
		Config: Config{MarketProxy: proxyServer.URL},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Stop(pluginCtx()) })

	_, err = manager.MarketCatalog(pluginCtx())
	require.Error(t, err)
	require.Equal(t, int32(1), proxyHits.Load())

	expectedTarget, parseErr := url.Parse(MarketIndexURL)
	require.NoError(t, parseErr)
	require.Equal(t, expectedTarget.Host+":443", seenHost.Load())
	require.Same(t, defaultTransportBefore, http.DefaultTransport)
}

func TestMarketClientUsesSystemProxyFallback(t *testing.T) {
	clearProxyEnv(t)

	var proxyHits atomic.Int32
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxyServer.Close)

	proxyURL, err := url.Parse(proxyServer.URL)
	require.NoError(t, err)

	db := newPluginDB(t)
	manager := newTestManager(t, db)
	manager.marketSystemProxy = func() (systemProxySettings, bool) {
		return systemProxySettings{
			Enabled: true,
			Server:  proxyURL.Host,
		}, true
	}

	_, err = manager.MarketCatalog(pluginCtx())
	require.Error(t, err)
	require.Equal(t, int32(1), proxyHits.Load())
}

func TestNewManagerRejectsInvalidMarketProxy(t *testing.T) {
	db := newPluginDB(t)
	_, err := NewManager(ManagerParams{
		Client: db,
		Cache:  xcache.Config{Mode: xcache.ModeMemory},
		Config: Config{MarketProxy: "ftp://127.0.0.1:21"},
	})
	require.ErrorContains(t, err, "plugin.market_proxy")
}
