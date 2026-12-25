package httpclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tmaxmax/go-sse"
)

func TestHttpClientImpl_Do_DoesNotLogSecrets(t *testing.T) {
	// Given
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	target := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_token":"response-secret"}`))
	}))
	t.Cleanup(target.Close)
	var proxied atomic.Bool
	proxy := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		proxied.Store(true)
		require.Equal(t, "Basic "+base64.StdEncoding.EncodeToString([]byte("proxy-user:proxy-secret")), request.Header.Get("Proxy-Authorization"))
		forward, err := http.NewRequestWithContext(request.Context(), request.Method, target.URL+request.URL.RequestURI(), request.Body)
		if err != nil {
			writer.WriteHeader(http.StatusBadGateway)
			return
		}
		forward.Header = request.Header.Clone()
		forward.Header.Del("Proxy-Authorization")
		response, err := http.DefaultClient.Do(forward)
		if err != nil {
			writer.WriteHeader(http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		for name, values := range response.Header {
			for _, value := range values {
				writer.Header().Add(name, value)
			}
		}
		writer.WriteHeader(response.StatusCode)
		body, _ := io.ReadAll(response.Body)
		_, _ = writer.Write(body)
	}))
	t.Cleanup(proxy.Close)
	client := NewHttpClientWithClient(&http.Client{Transport: &http.Transport{
		Proxy: getProxyFunc(&ProxyConfig{Type: ProxyTypeURL, URL: proxy.URL + "?key=proxy-query-secret", Username: "proxy-user", Password: "proxy-secret"}),
	}})
	request := &Request{
		Method:      http.MethodPost,
		URL:         target.URL + "/oauth/token?key=query-secret",
		ContentType: "application/x-www-form-urlencoded",
		Body:        []byte("refresh_token=request-secret"),
		JSONBody:    []byte(`{"access_token":"json-secret"}`),
		Auth:        &AuthConfig{Type: AuthTypeBearer, APIKey: "auth-secret"},
	}

	// When
	_, err := client.Do(t.Context(), request)

	// Then
	require.NoError(t, err)
	require.True(t, proxied.Load(), "request should have traversed the proxy")
	output := logs.String()
	for _, secret := range []string{"request-secret", "json-secret", "auth-secret", "proxy-user", "proxy-secret", "proxy-query-secret", "response-secret", "query-secret"} {
		require.NotContains(t, output, secret)
	}
	require.Contains(t, output, "use custom proxy")
	require.Contains(t, output, "execute http request")
	require.Contains(t, output, "body_size")
	require.Contains(t, output, "/oauth/token")
	require.NotContains(t, output, "key=query-secret")
}

func TestHttpClientImpl_DoFailed_DoesNotLogSecrets(t *testing.T) {
	// Given
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusBadRequest)
		_, _ = writer.Write([]byte(`{"error":"auth-secret rejected"}`))
	}))
	t.Cleanup(server.Close)
	client := NewHttpClientWithClient(server.Client())
	request := &Request{
		Method:      http.MethodPost,
		URL:         server.URL + "/fail?key=fail-query-secret",
		ContentType: "application/json",
		Body:        []byte(`{"refresh_token":"fail-request-secret"}`),
	}

	// When
	_, err := client.Do(t.Context(), request)

	// Then
	require.Error(t, err)
	output := logs.String()
	for _, secret := range []string{"fail-request-secret", "auth-secret", "fail-query-secret"} {
		require.NotContains(t, output, secret)
	}
	require.Contains(t, output, "/fail")
}

func TestHttpClientImpl_DoStream_DoesNotLogSecrets(t *testing.T) {
	// Given
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = writer.Write([]byte(`data: {"access_token":"stream-secret"}\n\n`))
	}))
	t.Cleanup(server.Close)
	client := NewHttpClientWithClient(server.Client())
	request := &Request{
		Method: http.MethodPost,
		URL:    server.URL + "/stream?key=stream-query-secret",
		Body:   []byte(`{"refresh_token":"stream-request-secret"}`),
	}

	// When
	stream, err := client.DoStream(t.Context(), request)

	// Then
	require.NoError(t, err)
	t.Cleanup(func() { _ = stream.Close() })
	output := logs.String()
	for _, secret := range []string{"stream-request-secret", "stream-secret", "stream-query-secret"} {
		require.NotContains(t, output, secret)
	}
	require.Contains(t, output, "/stream")
}

func TestHttpClientImpl_Do(t *testing.T) {
	tests := []struct {
		name           string
		request        *Request
		serverResponse func(w http.ResponseWriter, r *http.Request)
		wantErr        bool
		wantErrReg     *regexp.Regexp
		validate       func(*Response) bool
	}{
		{
			name: "successful request",
			request: &Request{
				Method: http.MethodPost,
				Headers: http.Header{
					"Content-Type": []string{"application/json"},
				},
				Body: []byte(`{"test": "data"}`),
			},
			serverResponse: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"response": "success"}`))
			},
			wantErr: false,
			validate: func(resp *Response) bool {
				return resp.StatusCode == http.StatusOK &&
					string(resp.Body) == `{"response": "success"}`
			},
		},
		{
			name: "request with authentication",
			request: &Request{
				Method: http.MethodPost,
				Headers: http.Header{
					"Content-Type": []string{"application/json"},
				},
				Body: []byte(`{"test": "data"}`),
				Auth: &AuthConfig{
					Type:   "bearer",
					APIKey: "test-token",
				},
			},
			serverResponse: func(w http.ResponseWriter, r *http.Request) {
				auth := r.Header.Get("Authorization")
				if auth != "Bearer test-token" {
					w.WriteHeader(http.StatusUnauthorized)
					w.Write([]byte(`{"error": "unauthorized"}`))

					return
				}

				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"response": "authenticated"}`))
			},
			wantErr: false,
			validate: func(resp *Response) bool {
				return resp.StatusCode == http.StatusOK &&
					string(resp.Body) == `{"response": "authenticated"}`
			},
		},
		{
			name: "HTTP error response",
			request: &Request{
				Method: http.MethodPost,
				Headers: http.Header{
					"Content-Type": []string{"application/json"},
				},
				Body: []byte(`{"test": "data"}`),
			},
			serverResponse: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"error": "bad request"}`))
			},
			wantErr:    true,
			wantErrReg: regexp.MustCompile("POST - http://127.0.0.1:\\d+ with status 400 Bad Request"),
			validate: func(resp *Response) bool {
				return resp == nil
			},
		},
		{
			name: "request with query parameters",
			request: &Request{
				Method: http.MethodGet,
				Query: url.Values{
					"param1": []string{"value1"},
					"param2": []string{"value2"},
				},
			},
			serverResponse: func(w http.ResponseWriter, r *http.Request) {
				// Verify query parameters
				if r.URL.Query().Get("param1") != "value1" || r.URL.Query().Get("param2") != "value2" {
					w.WriteHeader(http.StatusBadRequest)
					w.Write([]byte(`{"error": "missing query parameters"}`))

					return
				}

				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"query_params": "received"}`))
			},
			wantErr: false,
			validate: func(resp *Response) bool {
				return resp.StatusCode == http.StatusOK &&
					string(resp.Body) == `{"query_params": "received"}`
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create test server
			server := httptest.NewServer(http.HandlerFunc(tt.serverResponse))
			defer server.Close()

			// Update request URL to point to test server
			tt.request.URL = server.URL

			// Create client
			client := NewHttpClient()

			// Execute request
			result, err := client.Do(t.Context(), tt.request)

			if tt.wantErr {
				require.Error(t, err)

				if tt.wantErrReg != nil && !tt.wantErrReg.MatchString(err.Error()) {
					t.Errorf("Do() error = %v, want error containing %v", err, tt.wantErrReg)
				}

				return
			}

			require.NoError(t, err)
			require.NotNil(t, result)

			if tt.validate != nil && !tt.validate(result) {
				t.Errorf("Do() validation failed for result: %+v", result)
			}
		})
	}
}

func TestHttpClientImpl_DoStream(t *testing.T) {
	tests := []struct {
		name            string
		request         *Request
		serverResponse  func(w http.ResponseWriter, r *http.Request)
		wantErr         bool
		wantErrContains string
		validate        func(stream StreamDecoder) bool
	}{
		{
			name: "successful streaming request",
			request: &Request{
				Method: http.MethodPost,
				Headers: http.Header{
					"Content-Type": []string{"application/json"},
				},
				Body: []byte(`{"stream": true}`),
			},
			serverResponse: func(w http.ResponseWriter, r *http.Request) {
				// Check streaming headers
				if r.Header.Get("Accept") != "text/event-stream" {
					t.Errorf(
						"Expected Accept header to be text/event-stream, got %s",
						r.Header.Get("Accept"),
					)
				}

				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Cache-Control", "no-cache")
				w.Header().Set("Connection", "keep-alive")
				w.Header().Set(ReasoningIncludedHeader, "true")
				w.Header().Set("Set-Cookie", "secret=1")
				w.WriteHeader(http.StatusOK)

				// Write SSE events
				flusher, ok := w.(http.Flusher)
				if !ok {
					t.Error("ResponseWriter does not support flushing")
					return
				}

				events := []string{
					"data: {\"id\": \"1\", \"content\": \"Hello\"}\n\n",
					"data: {\"id\": \"2\", \"content\": \"World\"}\n\n",
					"data: [DONE]\n\n",
				}

				for _, event := range events {
					fmt.Fprint(w, event)
					flusher.Flush()
					time.Sleep(10 * time.Millisecond) // Small delay between events
				}
			},
			wantErr: false,
			validate: func(stream StreamDecoder) bool {
				headers := GetResponseHeaders(stream)
				return headers.Get(ReasoningIncludedHeader) == "true" && headers.Get("Set-Cookie") == ""
			},
		},
		{
			name: "HTTP error in streaming request",
			request: &Request{
				Method: http.MethodPost,
				Headers: http.Header{
					"Content-Type": []string{"application/json"},
				},
				Body: []byte(`{"stream": true}`),
			},
			serverResponse: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				w.Write([]byte(`{"error": "unauthorized"}`))
			},
			wantErr: true,
			validate: func(stream StreamDecoder) bool {
				return stream == nil
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create test server
			server := httptest.NewServer(http.HandlerFunc(tt.serverResponse))
			defer server.Close()

			// Update request URL to point to test server
			tt.request.URL = server.URL

			// Create client
			client := NewHttpClient()

			// Execute streaming request
			result, err := client.DoStream(t.Context(), tt.request)

			if tt.wantErr {
				require.ErrorContains(t, err, tt.wantErrContains)
				return
			}

			require.NoError(t, err)
			require.NotNil(t, result)

			if tt.validate != nil && !tt.validate(result) {
				t.Errorf("DoStream() validation failed for result: %+v", result)
			}

			// Clean up stream
			if result != nil {
				result.Close()
			}
		})
	}
}

func TestNewHttpClient_WithInsecureSkipVerify_PreservesDefaultTransportSettings(t *testing.T) {
	hc := NewHttpClient(WithInsecureSkipVerify(true))

	tr, ok := hc.GetNativeClient().Transport.(*http.Transport)
	require.True(t, ok)
	require.NotNil(t, tr.Proxy)
	require.NotNil(t, tr.TLSClientConfig)
	require.True(t, tr.TLSClientConfig.InsecureSkipVerify)
}

func TestHttpClient_HTTP2HealthCheck(t *testing.T) {
	tests := []struct {
		name   string
		client *HttpClient
	}{
		{
			name:   "NewHttpClient",
			client: NewHttpClient(),
		},
		{
			name:   "NewHttpClientWithProxy",
			client: NewHttpClientWithProxy(&ProxyConfig{Type: ProxyTypeDisabled}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer tt.client.CloseIdleConnections()

			tr, ok := tt.client.GetNativeClient().Transport.(*http.Transport)
			require.True(t, ok)
			require.NotNil(t, tr.HTTP2)
			require.Equal(t, 30*time.Second, tr.HTTP2.SendPingTimeout)
			require.Equal(t, 15*time.Second, tr.HTTP2.PingTimeout)
		})
	}
}

func TestNewHttpClientWithProxy_RejectsHTTPSDowngrade(t *testing.T) {
	client := NewHttpClientWithProxy(nil, WithInsecureSkipVerify(true)).WithRejectHTTPSDowngrade().WithProxy(nil)
	previous := httptest.NewRequest(http.MethodGet, "https://example.com", nil)
	next := httptest.NewRequest(http.MethodGet, "http://example.com", nil)
	err := client.GetNativeClient().CheckRedirect(next, []*http.Request{previous})

	require.ErrorContains(t, err, "refusing HTTPS to HTTP redirect")
}

type proxyConnectionIDContextKey struct{}

func TestNewHttpClientWithProxy_ConnectionReuse(t *testing.T) {
	tests := []struct {
		name                    string
		disableConnectionReuse  bool
		wantDistinctConnections int
	}{
		{
			name:                    "reuses proxy connection by default",
			wantDistinctConnections: 1,
		},
		{
			name:                    "uses a new proxy connection for every request when disabled",
			disableConnectionReuse:  true,
			wantDistinctConnections: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var nextConnectionID atomic.Int64
			var connectionIDsMu sync.Mutex
			connectionIDs := make([]int64, 0, 2)

			proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				connectionID, ok := r.Context().Value(proxyConnectionIDContextKey{}).(int64)
				require.True(t, ok)

				connectionIDsMu.Lock()
				connectionIDs = append(connectionIDs, connectionID)
				connectionIDsMu.Unlock()

				w.Header().Set("Content-Type", "application/json")
				_, err := w.Write([]byte(`{"ok":true}`))
				require.NoError(t, err)
			}))
			proxy.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
				return context.WithValue(ctx, proxyConnectionIDContextKey{}, nextConnectionID.Add(1))
			}
			proxy.Start()
			defer proxy.Close()

			client := NewHttpClientWithProxy(&ProxyConfig{
				Type:                   ProxyTypeURL,
				URL:                    proxy.URL,
				DisableConnectionReuse: tt.disableConnectionReuse,
			})
			defer client.GetNativeClient().CloseIdleConnections()
			transport, ok := client.GetNativeClient().Transport.(*http.Transport)
			require.True(t, ok)
			require.Equal(t, tt.disableConnectionReuse, transport.DisableKeepAlives)
			require.Equal(t, !tt.disableConnectionReuse, transport.ForceAttemptHTTP2)

			for range 2 {
				_, err := client.Do(t.Context(), &Request{
					Method: http.MethodGet,
					URL:    "http://upstream.example/test",
				})
				require.NoError(t, err)
			}

			connectionIDsMu.Lock()
			defer connectionIDsMu.Unlock()

			require.Len(t, connectionIDs, 2)
			require.Len(t, map[int64]struct{}{
				connectionIDs[0]: {},
				connectionIDs[1]: {},
			}, tt.wantDistinctConnections)
		})
	}
}

func TestNewHttpClientWithProxy_DisableConnectionReuseOnlyAppliesToURLProxy(t *testing.T) {
	for _, proxyType := range []ProxyType{ProxyTypeDisabled, ProxyTypeEnvironment} {
		t.Run(string(proxyType), func(t *testing.T) {
			client := NewHttpClientWithProxy(&ProxyConfig{
				Type:                   proxyType,
				DisableConnectionReuse: true,
			})
			defer client.CloseIdleConnections()

			transport, ok := client.GetNativeClient().Transport.(*http.Transport)
			require.True(t, ok)
			require.False(t, transport.DisableKeepAlives)
			require.True(t, transport.ForceAttemptHTTP2)
		})
	}
}

func TestHttpClientImpl_buildHttpRequest(t *testing.T) {
	client := &HttpClient{
		client: &http.Client{Timeout: 5 * time.Second},
	}

	tests := []struct {
		name        string
		request     *Request
		wantErr     bool
		errContains string
		validate    func(*http.Request) bool
	}{
		{
			name: "basic request",
			request: &Request{
				Method: http.MethodPost,
				URL:    "https://api.example.com/test",
				Headers: http.Header{
					"Content-Type": []string{"application/json"},
				},
				Body: []byte(`{"test": "data"}`),
			},
			wantErr: false,
			validate: func(req *http.Request) bool {
				return req.Method == http.MethodPost &&
					req.URL.String() == "https://api.example.com/test" &&
					req.Header.Get("Content-Type") == "application/json"
			},
		},
		{
			name: "request with bearer auth",
			request: &Request{
				Method: http.MethodPost,
				URL:    "https://api.example.com/test",
				Auth: &AuthConfig{
					Type:   "bearer",
					APIKey: "test-token",
				},
			},
			wantErr: false,
			validate: func(req *http.Request) bool {
				return req.Header.Get("Authorization") == "Bearer test-token"
			},
		},
		{
			name: "request with api_key auth",
			request: &Request{
				Method: http.MethodPost,
				URL:    "https://api.example.com/test",
				Auth: &AuthConfig{
					Type:      "api_key",
					APIKey:    "test-key",
					HeaderKey: "X-API-Key",
				},
			},
			wantErr: false,
			validate: func(req *http.Request) bool {
				return req.Header.Get("X-Api-Key") == "test-key"
			},
		},
		{
			name: "invalid URL",
			request: &Request{
				Method: http.MethodPost,
				URL:    "://invalid-url",
			},
			wantErr:     true,
			errContains: "",
		},
		{
			name: "request with query parameters",
			request: &Request{
				Method: http.MethodGet,
				URL:    "https://api.example.com/test",
				Query: url.Values{
					"param1": []string{"value1"},
					"param2": []string{"value2"},
				},
			},
			wantErr: false,
			validate: func(req *http.Request) bool {
				return req.Method == http.MethodGet &&
					req.URL.String() == "https://api.example.com/test?param1=value1&param2=value2"
			},
		},
		{
			name: "request with query parameters and existing query in URL",
			request: &Request{
				Method: http.MethodGet,
				URL:    "https://api.example.com/test?existing=param",
				Query: url.Values{
					"new1": []string{"value1"},
					"new2": []string{"value2"},
				},
			},
			wantErr: false,
			validate: func(req *http.Request) bool {
				return req.Method == http.MethodGet &&
					req.URL.RawQuery == "existing=param&new1=value1&new2=value2"
			},
		},
		{
			name: "request with multiple values for same query parameter",
			request: &Request{
				Method: http.MethodGet,
				URL:    "https://api.example.com/test",
				Query: url.Values{
					"tags":   []string{"tag1", "tag2", "tag3"},
					"filter": []string{"active"},
				},
			},
			wantErr: false,
			validate: func(req *http.Request) bool {
				return req.Method == http.MethodGet &&
					req.URL.RawQuery == "filter=active&tags=tag1&tags=tag2&tags=tag3"
			},
		},
		{
			name: "request with empty query parameters",
			request: &Request{
				Method: http.MethodGet,
				URL:    "https://api.example.com/test",
				Query:  url.Values{},
			},
			wantErr: false,
			validate: func(req *http.Request) bool {
				return req.Method == http.MethodGet &&
					req.URL.String() == "https://api.example.com/test"
			},
		},
		{
			name: "request with nil query parameters",
			request: &Request{
				Method: http.MethodGet,
				URL:    "https://api.example.com/test",
				Query:  nil,
			},
			wantErr: false,
			validate: func(req *http.Request) bool {
				return req.Method == http.MethodGet &&
					req.URL.String() == "https://api.example.com/test"
			},
		},
		{
			name: "request with URL-encoded query parameters",
			request: &Request{
				Method: http.MethodGet,
				URL:    "https://api.example.com/test",
				Query: url.Values{
					"search": []string{"hello world"},
					"filter": []string{"status=active&priority=high"},
				},
			},
			wantErr: false,
			validate: func(req *http.Request) bool {
				return req.Method == http.MethodGet &&
					req.URL.RawQuery == "filter=status%3Dactive%26priority%3Dhigh&search=hello+world"
			},
		},
		{
			name: "request with query parameters and body",
			request: &Request{
				Method: http.MethodPost,
				URL:    "https://api.example.com/test",
				Query: url.Values{
					"version": []string{"v1"},
					"format":  []string{"json"},
				},
				Headers: http.Header{
					"Content-Type": []string{"application/json"},
				},
				Body: []byte(`{"data": "test"}`),
			},
			wantErr: false,
			validate: func(req *http.Request) bool {
				return req.Method == http.MethodPost &&
					req.URL.RawQuery == "format=json&version=v1" &&
					req.Header.Get("Content-Type") == "application/json"
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := client.BuildHttpRequest(t.Context(), tt.request)

			if tt.wantErr {
				require.ErrorContains(t, err, tt.errContains)
				return
			}

			require.NoError(t, err)
			require.NotNil(t, result)

			if tt.validate != nil && !tt.validate(result) {
				t.Errorf("buildHttpRequest() validation failed for result: %+v", result)
			}
		})
	}
}

func Test_applyAuth(t *testing.T) {
	tests := []struct {
		name          string
		auth          *AuthConfig
		wantErr       bool
		wantErrString string
		validate      func(*http.Request) bool
	}{
		{
			name: "bearer auth",
			auth: &AuthConfig{
				Type:   "bearer",
				APIKey: "test-token",
			},
			wantErr: false,
			validate: func(req *http.Request) bool {
				return req.Header.Get("Authorization") == "Bearer test-token"
			},
		},
		{
			name: "api_key auth",
			auth: &AuthConfig{
				Type:      "api_key",
				APIKey:    "test-key",
				HeaderKey: "X-API-Key",
			},
			wantErr: false,
			validate: func(req *http.Request) bool {
				return req.Header.Get("X-Api-Key") == "test-key"
			},
		},
		{
			name: "bearer auth without token",
			auth: &AuthConfig{
				Type: "bearer",
			},
			wantErr:       true,
			wantErrString: "bearer token is required",
		},
		{
			name: "api_key auth without header key",
			auth: &AuthConfig{
				Type:   "api_key",
				APIKey: "test-key",
			},
			wantErr:       true,
			wantErrString: "header key is required",
		},
		{
			name: "unsupported auth type",
			auth: &AuthConfig{
				Type: "oauth",
			},
			wantErr:       true,
			wantErrString: "unsupported auth type",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, "https://example.com", nil)
			err := applyAuth(req.Header, tt.auth)

			if tt.wantErr {
				require.ErrorContains(t, err, tt.wantErrString)
				return
			}

			require.NoError(t, err)

			if tt.validate != nil && !tt.validate(req) {
				t.Errorf("applyAuth() validation failed for request: %+v", req.Header)
			}
		})
	}
}

func TestHttpClientImpl_extractHeaders(t *testing.T) {
	client := &HttpClient{}

	headers := http.Header{
		"Content-Type":  []string{"application/json"},
		"Authorization": []string{"Bearer token"},
		"X-Custom":      []string{"value1", "value2"}, // Multiple values
		"Empty-Header":  []string{},                   // Empty values
	}

	result := client.extractHeaders(headers)

	expected := map[string]string{
		"Content-Type":  "application/json",
		"Authorization": "Bearer token",
		"X-Custom":      "value1", // Should take first value
	}

	for key, expectedValue := range expected {
		if result[key] != expectedValue {
			t.Errorf("extractHeaders() key %s = %v, want %v", key, result[key], expectedValue)
		}
	}

	// Empty-Header should not be in result
	if _, exists := result["Empty-Header"]; exists {
		t.Errorf("extractHeaders() should not include headers with empty values")
	}
}

func TestHttpClientImpl_DoRaw(t *testing.T) {
	t.Run("streams binary body without buffering", func(t *testing.T) {
		payload := []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2'}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "*/*", r.Header.Get("Accept"))
			require.Equal(t, "Bearer test-secret", r.Header.Get("Authorization"))
			require.Equal(t, "bytes=0-11", r.Header.Get("Range"))
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload)
		}))
		defer server.Close()

		client := NewHttpClientWithClient(server.Client())
		resp, err := client.DoRaw(t.Context(), &Request{
			Method: http.MethodGet,
			URL:    server.URL + "/v1/videos/vid_1/content",
			Headers: http.Header{
				"Accept": []string{"*/*"},
				"Range":  []string{"bytes=0-11"},
			},
			Auth: &AuthConfig{Type: AuthTypeBearer, APIKey: "test-secret"},
		})
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		require.Equal(t, http.StatusPartialContent, resp.StatusCode)
		require.Equal(t, "video/mp4", resp.Header.Get("Content-Type"))
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, payload, body)
	})

	t.Run("returns httpclient.Error on 4xx/5xx", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"detail":"not completed"}`))
		}))
		defer server.Close()

		client := NewHttpClientWithClient(server.Client())
		resp, err := client.DoRaw(t.Context(), &Request{
			Method:  http.MethodGet,
			URL:     server.URL + "/v1/videos/vid_1/content",
			Headers: http.Header{"Accept": []string{"*/*"}},
		})
		if resp != nil {
			_ = resp.Body.Close()
		}
		require.Nil(t, resp)

		var httpErr *Error
		require.ErrorAs(t, err, &httpErr)
		require.Equal(t, http.StatusConflict, httpErr.StatusCode)
		require.JSONEq(t, `{"detail":"not completed"}`, string(httpErr.Body))
	})
}

// Test SSE Stream implementation.
func TestSSEStream(t *testing.T) {
	// Create a mock response body with SSE data
	sseData := `data: {"id": "1", "content": "Hello"}

data: {"id": "2", "content": "World"}

data: [DONE]

`
	body := io.NopCloser(strings.NewReader(sseData))

	stream := &defaultSSEDecoder{
		ctx:       t.Context(),
		sseStream: sse.NewStream(body),
	}

	// Test that we can close the stream
	err := stream.Close()
	if err != nil {
		t.Errorf("Close() unexpected error = %v", err)
	}

	// Test that closing again doesn't error
	err = stream.Close()
	if err != nil {
		t.Errorf("Close() second call unexpected error = %v", err)
	}

	// Test Current() and Err() methods
	if stream.Current() != nil {
		t.Errorf("Current() should return nil when no event has been read")
	}

	if stream.Err() != nil {
		t.Errorf("Err() should return nil initially")
	}
}

// TestBuildHttpRequest_UserAgentPassThrough tests the User-Agent handling with pass-through settings.
func TestBuildHttpRequest_UserAgentPassThrough(t *testing.T) {
	client := &HttpClient{
		client: &http.Client{Timeout: 5 * time.Second},
	}

	tests := []struct {
		name          string
		request       *Request
		wantUserAgent string
	}{
		{
			name: "existing_ua_is_preserved",
			request: &Request{
				Method: http.MethodPost,
				URL:    "https://api.example.com/test",
				Headers: http.Header{
					"User-Agent": []string{"ClientUserAgent/1.0"},
				},
			},
			wantUserAgent: "ClientUserAgent/1.0",
		},
		{
			name: "another_existing_ua_is_preserved",
			request: &Request{
				Method: http.MethodPost,
				URL:    "https://api.example.com/test",
				Headers: http.Header{
					"User-Agent": []string{"ExistingClient/2.0"},
				},
			},
			wantUserAgent: "ExistingClient/2.0",
		},
		{
			name: "no_ua_set_uses_default",
			request: &Request{
				Method: http.MethodPost,
				URL:    "https://api.example.com/test",
			},
			wantUserAgent: "axonhub/1.0",
		},
		{
			name: "third_existing_ua_is_preserved",
			request: &Request{
				Method: http.MethodPost,
				URL:    "https://api.example.com/test",
				Headers: http.Header{
					"User-Agent": []string{"PassedThrough/3.0"},
				},
			},
			wantUserAgent: "PassedThrough/3.0",
		},
		{
			name: "empty_ua_uses_default",
			request: &Request{
				Method: http.MethodPost,
				URL:    "https://api.example.com/test",
			},
			wantUserAgent: "axonhub/1.0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := client.BuildHttpRequest(t.Context(), tt.request)
			require.NoError(t, err)
			require.NotNil(t, result)

			ua := result.Header.Get("User-Agent")
			require.Equal(t, tt.wantUserAgent, ua)
		})
	}
}
