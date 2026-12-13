// 职责: 测试出站 URL 校验和防 SSRF 客户端边界。
// 关联文件:
//
//	llm/httpclient/ssrf.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package httpclient

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidatePublicURLRejectsNonPublicAddresses(t *testing.T) {
	tests := []string{
		"http://127.0.0.1",
		"http://10.0.0.1",
		"http://172.16.0.1",
		"http://192.168.1.1",
		"http://100.100.100.200",
		"http://169.254.169.254",
		"http://192.0.2.1",
		"http://198.18.0.1",
		"http://[::1]",
		"http://[2001:db8::1]",
		"http://0.0.0.0",
		"ftp://8.8.8.8",
	}

	for _, rawURL := range tests {
		t.Run(rawURL, func(t *testing.T) {
			_, err := ValidatePublicURL(context.Background(), rawURL)
			require.Error(t, err)
		})
	}
}

func TestValidatePublicURLAcceptsPublicLiteralAddress(t *testing.T) {
	parsed, err := ValidatePublicURL(context.Background(), "http://8.8.8.8/image.png")
	require.NoError(t, err)
	require.Equal(t, "8.8.8.8", parsed.Hostname())
}

func TestNewSSRFSafeClientBlocksPrivateHostWithoutAllowlist(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("unexpected"))
	}))
	defer server.Close()

	response, err := NewSSRFSafeClient().Get(server.URL)
	if response != nil {
		_ = response.Body.Close()
	}
	require.Error(t, err)
}

func TestNewSSRFSafeClientAllowsConfiguredHost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	parsed, err := url.Parse(server.URL)
	require.NoError(t, err)

	response, err := NewSSRFSafeClient(parsed.Hostname()).Get(server.URL)
	require.NoError(t, err)
	defer response.Body.Close()
}

func TestNewSSRFSafeClientBlocksRedirectToPrivateHost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://[::1]/", http.StatusFound)
	}))
	defer server.Close()

	parsed, err := url.Parse(server.URL)
	require.NoError(t, err)

	response, err := NewSSRFSafeClient(parsed.Hostname()).Get(server.URL)
	if response != nil {
		_ = response.Body.Close()
	}
	require.ErrorContains(t, err, "unsafe redirect")
}

func TestWithSSRFProtectionValidatesInitialURL(t *testing.T) {
	called := false
	base := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}

	response, err := WithSSRFProtection(base).Get("http://127.0.0.1/")
	if response != nil {
		_ = response.Body.Close()
	}
	require.Error(t, err)
	require.False(t, called)
}

func TestWithSSRFProtectionRejectsHTTPDomainThroughProxy(t *testing.T) {
	const targetHost = "rebind.test"

	previousLookup := lookupIPAddr
	lookupCalls := 0
	lookupIPAddr = func(context.Context, string) ([]net.IPAddr, error) {
		lookupCalls++

		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	}
	t.Cleanup(func() { lookupIPAddr = previousLookup })

	proxyCalled := false
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyCalled = true
		_, _ = w.Write([]byte(r.URL.Host))
	}))
	defer proxy.Close()

	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)

	base := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	response, err := WithSSRFProtection(base).Get("http://" + targetHost + "/image.png")
	if response != nil {
		_ = response.Body.Close()
	}
	require.ErrorContains(t, err, "HTTP targets cannot be proxied safely")
	require.False(t, proxyCalled)
	require.Equal(t, 1, lookupCalls)
}

func TestWithSSRFProtectionPinsHTTPSProxyTarget(t *testing.T) {
	const targetHost = "rebind.test"

	previousLookup := lookupIPAddr
	lookupIPAddr = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	}
	t.Cleanup(func() { lookupIPAddr = previousLookup })

	targetHosts := make(chan string, 1)
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHosts <- r.Host
		_, _ = w.Write([]byte("ok"))
	}))
	defer target.Close()

	connectHosts := make(chan string, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connectHosts <- r.Host

		upstream, err := net.Dial("tcp", target.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)

			return
		}
		defer upstream.Close()

		hijacker, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijacking unavailable", http.StatusInternalServerError)

			return
		}
		clientConn, _, err := hijacker.Hijack()
		if err != nil {
			return
		}
		defer clientConn.Close()

		_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() { _, _ = io.Copy(upstream, clientConn) }()
		_, _ = io.Copy(clientConn, upstream)
	}))
	defer proxy.Close()

	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)

	targetTransport, ok := target.Client().Transport.(*http.Transport)
	require.True(t, ok)
	tlsConfig := targetTransport.TLSClientConfig.Clone()
	if len(target.Certificate().DNSNames) > 0 {
		tlsConfig.ServerName = target.Certificate().DNSNames[0]
	} else {
		tlsConfig.ServerName = target.Certificate().IPAddresses[0].String()
	}

	base := &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: tlsConfig,
	}}
	response, err := WithSSRFProtection(base).Get("https://" + targetHost + "/image.png")
	require.NoError(t, err)
	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "ok", string(body))
	require.Equal(t, targetHost, <-targetHosts)
	require.Equal(t, "93.184.216.34:443", <-connectHosts)
}

func TestWithSSRFProtectionAllowsConfiguredHostThroughProxy(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.URL.Host))
	}))
	defer proxy.Close()

	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)

	base := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	response, err := WithSSRFProtection(base, "8.8.8.8").Get("http://8.8.8.8/image.png")
	require.NoError(t, err)
	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "8.8.8.8", string(body))
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestReadAllLimitedRejectsOversizedBody(t *testing.T) {
	_, err := ReadAllLimited(strings.NewReader("12345"), 4)
	require.ErrorIs(t, err, ErrResponseBodyTooLarge)

	body, err := ReadAllLimited(strings.NewReader("1234"), 4)
	require.NoError(t, err)
	require.Equal(t, []byte("1234"), body)
}

func TestIsAllowedHostRejectsEmptyHost(t *testing.T) {
	require.False(t, isAllowedHost("", ""))
	require.False(t, isAllowedHost("   ", "   "))
	require.False(t, isAllowedHost(".", "."))
	require.True(t, isAllowedHost("example.com", "", "https://example.com:8443"))
}
