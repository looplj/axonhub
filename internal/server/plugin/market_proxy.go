// 职责: 解析插件市场请求使用的代理配置（显式配置、环境变量与系统代理）。
// 关联文件:
//   internal/server/plugin/market.go
//   internal/server/plugin/manager.go
//   internal/server/plugin/market_proxy_windows.go
//   internal/server/plugin/market_proxy_other.go
//   conf/conf.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   仅作用于插件市场请求，不修改 http.DefaultTransport 或上游模型渠道流量。
//   Windows 系统代理解析失败时静默回退直连，避免损坏的注册表项阻断插件市场。

package plugin

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/http/httpproxy"
)

// Config holds optional plugin subsystem configuration.
type Config struct {
	// MarketProxy is an optional proxy URL (http, https, socks5, socks5h)
	// used exclusively for Plugin Market catalog and package fetches.
	// When empty, Plugin Market falls back to HTTP(S)_PROXY/NO_PROXY
	// environment variables, then OS system proxy settings, then direct.
	MarketProxy string `conf:"market_proxy" yaml:"market_proxy" json:"market_proxy"`
}

// Validate validates plugin configuration values.
func (c Config) Validate() error {
	_, err := parseMarketProxyURL(c.MarketProxy)
	return err
}

type systemProxySettings struct {
	Enabled  bool
	Server   string
	Override string
}

func parseMarketProxyURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, errors.New("plugin.market_proxy must be a valid URL")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("plugin.market_proxy must use http, https, socks5, or socks5h scheme")
	}
	if parsed.Host == "" || parsed.Hostname() == "" {
		return nil, errors.New("plugin.market_proxy must include a host")
	}
	return parsed, nil
}

func (m *Manager) marketProxyFunc() func(*http.Request) (*url.URL, error) {
	readSystem := m.marketSystemProxy
	if readSystem == nil {
		readSystem = readSystemProxy
	}
	return buildMarketProxyFunc(m.marketProxy, readSystem)
}

func buildMarketProxyFunc(explicit *url.URL, readSystem func() (systemProxySettings, bool)) func(*http.Request) (*url.URL, error) {
	if explicit != nil {
		return http.ProxyURL(explicit)
	}
	return func(req *http.Request) (*url.URL, error) {
		if req == nil || req.URL == nil {
			return nil, nil
		}
		envCfg := httpproxy.FromEnvironment()
		if hasEnvProxyForScheme(envCfg, req.URL.Scheme) {
			return envCfg.ProxyFunc()(req.URL)
		}
		// NO_PROXY set on its own still means a direct connection for the hosts
		// it names, so it is honoured before the system proxy is consulted.
		if envBypassesProxy(envCfg, req.URL) {
			return nil, nil
		}
		if readSystem != nil {
			if settings, ok := readSystem(); ok && settings.Enabled {
				return resolveSystemProxy(req.URL, settings), nil
			}
		}
		return nil, nil
	}
}

func hasEnvProxyForScheme(cfg *httpproxy.Config, scheme string) bool {
	if cfg == nil {
		return false
	}
	switch strings.ToLower(scheme) {
	case "https":
		return strings.TrimSpace(cfg.HTTPSProxy) != ""
	case "http":
		return strings.TrimSpace(cfg.HTTPProxy) != ""
	default:
		return strings.TrimSpace(cfg.HTTPSProxy) != "" || strings.TrimSpace(cfg.HTTPProxy) != ""
	}
}

// envBypassesProxy reports whether NO_PROXY (or no_proxy) names target. The
// environment's own bypass rules are evaluated with a stand-in proxy, so they
// match exactly as net/http would match them.
func envBypassesProxy(cfg *httpproxy.Config, target *url.URL) bool {
	if cfg == nil || strings.TrimSpace(cfg.NoProxy) == "" {
		return false
	}
	probe := &httpproxy.Config{
		HTTPProxy:  "http://no-proxy-probe.invalid",
		HTTPSProxy: "http://no-proxy-probe.invalid",
		NoProxy:    cfg.NoProxy,
	}
	proxy, err := probe.ProxyFunc()(target)
	return err == nil && proxy == nil
}

func resolveSystemProxy(target *url.URL, settings systemProxySettings) *url.URL {
	if target == nil || !settings.Enabled || strings.TrimSpace(settings.Server) == "" {
		return nil
	}
	if matchesSystemProxyOverride(target.Hostname(), settings.Override) {
		return nil
	}
	return parseSystemProxyServer(settings.Server, target.Scheme)
}

// parseSystemProxyServer parses Windows Internet Settings ProxyServer strings.
// Formats:
//   - Single server: "127.0.0.1:7890" or "http://127.0.0.1:7890"
//   - Per-scheme map: "http=127.0.0.1:7890;https=127.0.0.1:7890;socks=127.0.0.1:7891"
func parseSystemProxyServer(server, targetScheme string) *url.URL {
	server = strings.TrimSpace(server)
	if server == "" {
		return nil
	}

	if !strings.Contains(server, "=") {
		return parseSystemProxyEntry(server, "http")
	}

	entries := map[string]string{}
	for part := range strings.SplitSeq(server, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, val, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)
		if key != "" && val != "" {
			entries[key] = val
		}
	}

	scheme := strings.ToLower(targetScheme)
	if val, ok := entries[scheme]; ok {
		return parseSystemProxyEntry(val, "http")
	}
	if val, ok := entries["socks"]; ok {
		return parseSystemProxyEntry(val, "socks5")
	}
	return nil
}

func parseSystemProxyEntry(raw, defaultScheme string) *url.URL {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if !strings.Contains(raw, "://") {
		raw = defaultScheme + "://" + raw
	}
	parsed, err := parseMarketProxyURL(raw)
	if err != nil {
		return nil
	}
	return parsed
}

func matchesSystemProxyOverride(host, override string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" || strings.TrimSpace(override) == "" {
		return false
	}
	for token := range strings.SplitSeq(override, ";") {
		pattern := strings.ToLower(strings.TrimSpace(token))
		if pattern == "" {
			continue
		}
		if pattern == "<local>" {
			if !strings.Contains(host, ".") {
				return true
			}
			if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
				return true
			}
			continue
		}
		if idx := strings.Index(pattern, "://"); idx >= 0 {
			pattern = pattern[idx+3:]
		}
		if matchWildcard(pattern, host) {
			return true
		}
	}
	return false
}

func matchWildcard(pattern, value string) bool {
	pIdx, vIdx := 0, 0
	starIdx, matchIdx := -1, 0
	for vIdx < len(value) {
		if pIdx < len(pattern) && pattern[pIdx] == value[vIdx] {
			pIdx++
			vIdx++
		} else if pIdx < len(pattern) && pattern[pIdx] == '*' {
			starIdx = pIdx
			matchIdx = vIdx
			pIdx++
		} else if starIdx != -1 {
			pIdx = starIdx + 1
			matchIdx++
			vIdx = matchIdx
		} else {
			return false
		}
	}
	for pIdx < len(pattern) && pattern[pIdx] == '*' {
		pIdx++
	}
	return pIdx == len(pattern)
}
