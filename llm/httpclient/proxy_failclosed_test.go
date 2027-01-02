// 职责: 验证未知代理类型会拒绝请求，并保留已支持类型的行为。
// 关联文件:
//
//	llm/httpclient/client.go
//	llm/httpclient/proxy.go
//
// 注意事项:
//
//	不发起网络请求；清空代理环境变量以隔离环境回退。

package httpclient

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestGetProxyFuncRejectsUnknownType(t *testing.T) {
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy"} {
		t.Setenv(name, "")
	}

	req := &http.Request{URL: &url.URL{Scheme: "https", Host: "chatgpt.com"}}
	for _, proxyType := range []ProxyType{"URL", "Url", "DISABLED", "garbage", ""} {
		t.Run(fmt.Sprintf("%q", proxyType), func(t *testing.T) {
			proxyURL, err := getProxyFunc(&ProxyConfig{Type: proxyType})(req)
			if proxyURL != nil || err == nil || !strings.Contains(err.Error(), "invalid proxy type "+fmt.Sprintf("%q", proxyType)) {
				t.Fatalf("getProxyFunc for type %q = (%v, %v); want no proxy URL and an invalid proxy type error", proxyType, proxyURL, err)
			}
		})
	}
}

func TestGetProxyFuncSupportedTypes(t *testing.T) {
	req := &http.Request{URL: &url.URL{Scheme: "https", Host: "chatgpt.com"}}

	t.Run("disabled", func(t *testing.T) {
		proxyURL, err := getProxyFunc(&ProxyConfig{Type: ProxyTypeDisabled})(req)
		if proxyURL != nil || err != nil {
			t.Fatalf("disabled proxy = (%v, %v); want (nil, nil)", proxyURL, err)
		}
	})

	t.Run("environment", func(t *testing.T) {
		if getProxyFunc(&ProxyConfig{Type: ProxyTypeEnvironment}) == nil {
			t.Fatal("environment proxy callback is nil")
		}
	})

	t.Run("url", func(t *testing.T) {
		const want = "http://proxy.example:8080"
		proxyURL, err := getProxyFunc(&ProxyConfig{Type: ProxyTypeURL, URL: want})(req)
		if err != nil || proxyURL == nil || proxyURL.String() != want {
			t.Fatalf("explicit proxy = (%v, %v); want (%q, nil)", proxyURL, err, want)
		}
	})

	t.Run("missing URL", func(t *testing.T) {
		proxyURL, err := getProxyFunc(&ProxyConfig{Type: ProxyTypeURL})(req)
		if proxyURL != nil || err == nil || !strings.Contains(err.Error(), "proxy URL is required") {
			t.Fatalf("missing proxy URL = (%v, %v); want no proxy URL and a required URL error", proxyURL, err)
		}
	})

	t.Run("nil config", func(t *testing.T) {
		if getProxyFunc(nil) == nil {
			t.Fatal("default proxy callback is nil")
		}
	})
}
