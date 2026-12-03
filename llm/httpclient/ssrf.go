// 职责: 校验出站 HTTP URL，并提供防 SSRF 的客户端。
// 关联文件:
//
//	llm/transformer/zai/image.go
//	llm/transformer/modelscope/image.go
//	internal/server/video_storage/worker.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//
// 注意事项:
//
//	allowedHosts 只能来自配置，不能使用上游响应中的值。
package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrResponseBodyTooLarge indicates that a response exceeded the configured limit.
var ErrResponseBodyTooLarge = errors.New("response body exceeds size limit")

// ValidatePublicURL rejects URLs that can target local or private services.
// Hosts in allowedHosts are explicitly trusted, which keeps configured local
// provider deployments and their tests working without trusting arbitrary URLs.
func ValidatePublicURL(ctx context.Context, rawURL string, allowedHosts ...string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("unsupported URL scheme %q", parsed.Scheme)
	}

	host := normalizeHost(parsed.Hostname())
	if host == "" {
		return nil, errors.New("URL host is required")
	}

	if isAllowedHost(host, allowedHosts...) {
		return parsed, nil
	}

	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve URL host %q: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("URL host %q resolved to no addresses", host)
	}

	for _, addr := range ips {
		if !isPublicIP(addr.IP) {
			return nil, fmt.Errorf("URL host %q resolved to a non-public address", host)
		}
	}

	return parsed, nil
}

type ssrfProxyHostContextKey struct{}

type ssrfRoundTripper struct {
	base         http.RoundTripper
	allowedHosts []string
}

func (t *ssrfRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if _, err := ValidatePublicURL(req.Context(), req.URL.String(), t.allowedHosts...); err != nil {
		return nil, fmt.Errorf("unsafe request URL: %w", err)
	}

	// The transport dials the proxy instead of the target host. Carry the
	// configured proxy host to DialContext so a local or private proxy still
	// works while public target validation remains mandatory.
	if transport, ok := t.base.(*http.Transport); ok && transport.Proxy != nil {
		proxyURL, err := transport.Proxy(req)
		if err != nil {
			return nil, fmt.Errorf("resolve proxy: %w", err)
		}
		if proxyURL != nil && proxyURL.Hostname() != "" {
			ctx := context.WithValue(req.Context(), ssrfProxyHostContextKey{}, normalizeHost(proxyURL.Hostname()))
			req = req.WithContext(ctx)
		}
	}

	return t.base.RoundTrip(req)
}

func (t *ssrfRoundTripper) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// NewSSRFSafeClient returns a client that validates every request and redirect
// and connects only to public IPs. allowedHosts is reserved for configured
// provider hosts.
func NewSSRFSafeClient(allowedHosts ...string) *http.Client {
	hosts := append([]string(nil), allowedHosts...)
	transport := protectTransport(defaultSSRFTransport(), hosts...)

	client := &http.Client{Transport: &ssrfRoundTripper{base: transport, allowedHosts: hosts}}
	client.CheckRedirect = safeRedirectCheck(nil, hosts...)

	return client
}

// WithSSRFProtection preserves a caller-provided client, including its proxy
// and TLS settings, and adds request validation plus a safe dialer when the
// underlying transport supports it.
func WithSSRFProtection(client *http.Client, allowedHosts ...string) *http.Client {
	if client == nil {
		return NewSSRFSafeClient(allowedHosts...)
	}

	hosts := append([]string(nil), allowedHosts...)
	protected := *client
	base := client.Transport
	if base == nil {
		base = defaultSSRFTransport()
	}
	if transport, ok := base.(*http.Transport); ok {
		base = protectTransport(transport.Clone(), hosts...)
	}
	protected.Transport = &ssrfRoundTripper{base: base, allowedHosts: hosts}
	protected.CheckRedirect = safeRedirectCheck(client.CheckRedirect, hosts...)

	return &protected
}

func protectTransport(transport *http.Transport, allowedHosts ...string) *http.Transport {
	transport.DialContext = safeDialContext(allowedHosts...)
	transport.DialTLSContext = nil
	transport.DialTLS = nil //nolint:staticcheck // DialTLS must be cleared to prevent bypassing safe DialContext.

	return transport
}

func defaultSSRFTransport() *http.Transport {
	if transport, ok := http.DefaultTransport.(*http.Transport); ok {
		return transport.Clone()
	}

	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// ReadAllLimited reads at most limit bytes and returns an error if the body is
// larger. It is used for untrusted image responses that previously had no cap.
func ReadAllLimited(reader io.Reader, limit int64) ([]byte, error) {
	if limit < 0 {
		return nil, errors.New("response body limit must not be negative")
	}

	body, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, ErrResponseBodyTooLarge
	}

	return body, nil
}

func safeRedirectCheck(previous func(*http.Request, []*http.Request) error, allowedHosts ...string) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if _, err := ValidatePublicURL(req.Context(), req.URL.String(), allowedHosts...); err != nil {
			return fmt.Errorf("unsafe redirect: %w", err)
		}
		if previous != nil {
			return previous(req, via)
		}

		return nil
	}
}

func safeDialContext(allowedHosts ...string) func(context.Context, string, string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}

	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("invalid network address: %w", err)
		}

		normalizedHost := normalizeHost(host)
		proxyHost, _ := ctx.Value(ssrfProxyHostContextKey{}).(string)
		if normalizedHost == proxyHost && proxyHost != "" {
			return dialer.DialContext(ctx, network, address)
		}

		if isAllowedHost(normalizedHost, allowedHosts...) {
			return dialer.DialContext(ctx, network, address)
		}

		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve URL host %q: %w", host, err)
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("URL host %q resolved to no addresses", host)
		}

		for _, addr := range ips {
			if !isPublicIP(addr.IP) {
				return nil, fmt.Errorf("URL host %q resolved to a non-public address", host)
			}
		}

		var lastErr error
		for _, addr := range ips {
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(addr.IP.String(), port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}

		if lastErr == nil {
			return nil, fmt.Errorf("URL host %q resolved to no dialable addresses", host)
		}

		return nil, lastErr
	}
}

func isAllowedHost(host string, allowedHosts ...string) bool {
	host = normalizeHost(host)
	for _, allowed := range allowedHosts {
		if host == normalizeHost(allowed) {
			return true
		}
	}

	return false
}

func normalizeHost(host string) string {
	host = strings.TrimSpace(strings.TrimSuffix(host, "."))
	if host == "" {
		return ""
	}

	if parsed, err := url.Parse(host); err == nil && parsed.Hostname() != "" {
		host = parsed.Hostname()
	} else if parsed, err := url.Parse("http://" + host); err == nil && parsed.Hostname() != "" {
		host = parsed.Hostname()
	}

	return strings.ToLower(strings.TrimSuffix(host, "."))
}

func isPublicIP(ip net.IP) bool {
	if ip == nil || ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return false
	}

	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0, v4[0] >= 224:
			return false
		case v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127:
			return false
		case v4[0] == 192 && v4[1] == 0 && (v4[2] == 0 || v4[2] == 2):
			return false
		case v4[0] == 198 && (v4[1] == 18 || v4[1] == 19):
			return false
		case v4[0] == 198 && v4[1] == 51 && v4[2] == 100:
			return false
		case v4[0] == 203 && v4[1] == 0 && v4[2] == 113:
			return false
		}
	} else if v6 := ip.To16(); v6 != nil &&
		v6[0] == 0x20 && v6[1] == 0x01 && v6[2] == 0x0d && v6[3] == 0xb8 {
		// 2001:db8::/32 is reserved for documentation.
		return false
	}

	return ip.IsGlobalUnicast()
}
