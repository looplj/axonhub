package httpclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/looplj/axonhub/llm/streams"
)

// MaxErrorBodySize is the maximum number of bytes read from an upstream error
// response body. Error bodies beyond this size are truncated to prevent OOM
// from pathological upstream responses that echo large request payloads in
// validation error messages, producing response bodies of 1+ GB.
const MaxErrorBodySize = 1 << 20 // 1 MB

// HttpClient implements the HttpClient interface.
type HttpClient struct {
	client               *http.Client
	proxyConfig          *ProxyConfig
	opts                 []ClientOption
	rejectHTTPSDowngrade bool
}

// ClientOption configures an HttpClient.
type ClientOption func(*clientOptions)

type clientOptions struct {
	insecureSkipVerify   bool
	rejectHTTPSDowngrade bool
}

// WithInsecureSkipVerify disables TLS certificate verification.
func WithInsecureSkipVerify(skip bool) ClientOption {
	return func(o *clientOptions) {
		o.insecureSkipVerify = skip
	}
}

// WithRejectHTTPSDowngrade rejects redirects from HTTPS to HTTP.
func WithRejectHTTPSDowngrade(reject bool) ClientOption {
	return func(o *clientOptions) {
		o.rejectHTTPSDowngrade = reject
	}
}

// NewHttpClientWithProxy creates a new HTTP client with proxy configuration.
func NewHttpClientWithProxy(proxyConfig *ProxyConfig, opts ...ClientOption) *HttpClient {
	var options clientOptions
	for _, opt := range opts {
		opt(&options)
	}
	disableConnectionReuse := proxyConfig != nil &&
		proxyConfig.Type == ProxyTypeURL &&
		proxyConfig.DisableConnectionReuse

	transport := &http.Transport{
		Proxy:             getProxyFunc(proxyConfig),
		DisableKeepAlives: disableConnectionReuse,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     !disableConnectionReuse,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	applyHTTP2HealthCheck(transport)

	if options.insecureSkipVerify {
		transport.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: true, //nolint:gosec // User-configured option for self-signed certificates
		}
	}

	client := &http.Client{Transport: transport}
	if options.rejectHTTPSDowngrade {
		client.CheckRedirect = rejectHTTPSDowngrade
	}

	return &HttpClient{
		client:               client,
		proxyConfig:          proxyConfig,
		opts:                 opts,
		rejectHTTPSDowngrade: options.rejectHTTPSDowngrade,
	}
}

// WithProxy returns a new HttpClient that uses the given proxy configuration,
// while preserving all other options (e.g., InsecureSkipVerify) from the original client.
func (hc *HttpClient) WithProxy(proxyConfig *ProxyConfig) *HttpClient {
	opts := append([]ClientOption(nil), hc.opts...)
	if hc.rejectHTTPSDowngrade {
		opts = append(opts, WithRejectHTTPSDowngrade(true))
	}
	return NewHttpClientWithProxy(proxyConfig, opts...)
}

// WithRejectHTTPSDowngrade returns a client that preserves all current options
// and rejects redirects that would send a request from HTTPS to HTTP.
func (hc *HttpClient) WithRejectHTTPSDowngrade() *HttpClient {
	client := *hc.client
	previousCheckRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := rejectHTTPSDowngrade(req, via); err != nil {
			return err
		}
		if previousCheckRedirect != nil {
			return previousCheckRedirect(req, via)
		}
		return nil
	}
	return &HttpClient{
		client:               &client,
		proxyConfig:          hc.proxyConfig,
		opts:                 hc.opts,
		rejectHTTPSDowngrade: true,
	}
}

// WithRejectRedirects returns a client that refuses every redirect.
func (hc *HttpClient) WithRejectRedirects() *HttpClient {
	client := *hc.client
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return fmt.Errorf("refusing redirect for credential-bearing request")
	}
	return &HttpClient{
		client:               &client,
		proxyConfig:          hc.proxyConfig,
		opts:                 hc.opts,
		rejectHTTPSDowngrade: hc.rejectHTTPSDowngrade,
	}
}

func rejectHTTPSDowngrade(req *http.Request, via []*http.Request) error {
	if len(via) > 0 && via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme == "http" {
		return fmt.Errorf("refusing HTTPS to HTTP redirect")
	}
	return nil
}

// GetNativeClient returns the underlying *http.Client for advanced use cases.
func (hc *HttpClient) GetNativeClient() *http.Client {
	return hc.client
}

// CloseIdleConnections closes idle connections held by the underlying HTTP transport.
func (hc *HttpClient) CloseIdleConnections() {
	hc.client.CloseIdleConnections()
}

func (hc *HttpClient) ProxyFunc() func(*http.Request) (*url.URL, error) {
	if hc == nil {
		return http.ProxyFromEnvironment
	}

	return getProxyFunc(hc.proxyConfig)
}

// getProxyFunc returns a proxy function based on the proxy configuration.
func getProxyFunc(config *ProxyConfig) func(*http.Request) (*url.URL, error) {
	// Handle nil config (backward compatibility) - default to environment
	if config == nil {
		return http.ProxyFromEnvironment
	}

	switch config.Type {
	case ProxyTypeDisabled:
		// No proxy - direct connection
		return func(*http.Request) (*url.URL, error) {
			return nil, nil
		}

	case ProxyTypeEnvironment:
		// Use environment variables (HTTP_PROXY, HTTPS_PROXY, NO_PROXY)
		return http.ProxyFromEnvironment

	case ProxyTypeURL:
		// Use configured URL with optional authentication
		if config.URL == "" {
			return func(*http.Request) (*url.URL, error) {
				return nil, errors.New("proxy URL is required when type is 'url'")
			}
		}

		proxyURL, err := url.Parse(config.URL)
		if err != nil {
			return func(_ *http.Request) (*url.URL, error) {
				return nil, fmt.Errorf("invalid proxy URL: %w", err)
			}
		}

		if config.Username != "" && config.Password != "" {
			proxyURL.User = url.UserPassword(config.Username, config.Password)
		}

		slog.DebugContext(context.Background(), "use custom proxy", slog.String("proxy_url", urlForLog(proxyURL)))

		return http.ProxyURL(proxyURL)

	default:
		// Unknown type - fail closed: never fall back to environment or direct dial.
		return func(*http.Request) (*url.URL, error) {
			return nil, fmt.Errorf("invalid proxy type %q (expected %q, %q, or %q); refusing fallback to environment or direct", config.Type, ProxyTypeDisabled, ProxyTypeEnvironment, ProxyTypeURL)
		}
	}
}

// applyHTTP2HealthCheck enables HTTP/2 ping health checks. net/http disables
// them by default, so a connection blackholed by a NAT or route change keeps
// serving new streams instead of being replaced.
func applyHTTP2HealthCheck(transport *http.Transport) {
	if transport.HTTP2 == nil {
		transport.HTTP2 = &http.HTTP2Config{}
	}

	transport.HTTP2.SendPingTimeout = 30 * time.Second
	transport.HTTP2.PingTimeout = 15 * time.Second
}

// NewHttpClient creates a new HTTP client.
func NewHttpClient(opts ...ClientOption) *HttpClient {
	var options clientOptions
	for _, opt := range opts {
		opt(&options)
	}

	transport := defaultHTTPTransport()
	applyHTTP2HealthCheck(transport)

	if options.insecureSkipVerify {
		if transport.TLSClientConfig == nil {
			transport.TLSClientConfig = &tls.Config{}
		} else {
			transport.TLSClientConfig = transport.TLSClientConfig.Clone()
		}

		transport.TLSClientConfig.InsecureSkipVerify = true //nolint:gosec // User-configured option for self-signed certificates
	}

	return &HttpClient{
		client: &http.Client{Transport: transport},
		opts:   opts,
	}
}

func defaultHTTPTransport() *http.Transport {
	if defaultTransport, ok := http.DefaultTransport.(*http.Transport); ok {
		return defaultTransport.Clone()
	}

	// Fall back to a transport close to http.DefaultTransport when it has been replaced.
	return &http.Transport{
		Proxy: getProxyFunc(nil),
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// NewHttpClientWithClient creates a new HTTP client with a custom http.Client.
func NewHttpClientWithClient(client *http.Client) *HttpClient {
	return &HttpClient{
		client: client,
	}
}

// Do executes the HTTP request.
func (hc *HttpClient) Do(ctx context.Context, request *Request) (*Response, error) {
	rawReq, err := hc.BuildHttpRequest(ctx, request)
	if err != nil {
		return nil, fmt.Errorf("failed to build HTTP request: %w", err)
	}
	slog.DebugContext(ctx, "execute http request",
		slog.String("method", rawReq.Method),
		slog.String("url", urlForLog(rawReq.URL)),
		slog.Int("body_size", len(request.Body)))

	// Only set the default Accept when the transformer did not specify one
	// (e.g. TTS sets Accept: */* to receive binary audio).
	if rawReq.Header.Get("Accept") == "" {
		rawReq.Header.Set("Accept", "application/json")
	}

	rawResp, err := hc.client.Do(rawReq)
	if rawResp != nil {
		request.ObserveResponseHeaders(ctx, rawResp.Header)
	}
	if err != nil {
		return nil, fmt.Errorf("HTTP request failed: %w", err)
	}

	defer func() {
		err := rawResp.Body.Close()
		if err != nil {
			slog.WarnContext(ctx, "failed to close HTTP response body", slog.Any("error", err))
		}
	}()

	var body []byte
	// Cap error response bodies at 1 MB to prevent OOM from pathological
	// upstream error bodies (e.g., vLLM echoing multi-MB input in validation
	// errors). Successful responses are read in full because they are
	// typically small JSON payloads.
	if rawResp.StatusCode >= 400 {
		body, err = io.ReadAll(io.LimitReader(rawResp.Body, MaxErrorBodySize))
		if err != nil {
			return nil, fmt.Errorf("failed to read error response body: %w", err)
		}

		if slog.Default().Enabled(ctx, slog.LevelDebug) {
			slog.DebugContext(ctx, "HTTP request failed",
				slog.String("method", rawReq.Method),
				slog.String("url", urlForLog(rawReq.URL)),
				slog.Int("status_code", rawResp.StatusCode),
				slog.Int("body_size", len(body)))
		}

		return nil, &Error{
			Method:     rawReq.Method,
			URL:        rawReq.URL.String(),
			StatusCode: rawResp.StatusCode,
			Status:     rawResp.Status,
			Body:       body,
			Headers:    rawResp.Header,
		}
	}

	body, err = io.ReadAll(rawResp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	if slog.Default().Enabled(ctx, slog.LevelDebug) {
		slog.DebugContext(ctx, "HTTP request success",
			slog.String("method", rawReq.Method),
			slog.String("url", urlForLog(rawReq.URL)),
			slog.Int("status_code", rawResp.StatusCode),
			slog.Int("body_size", len(body)))
	}

	// Build generic response
	response := &Response{
		StatusCode:  rawResp.StatusCode,
		Headers:     rawResp.Header,
		Body:        body,
		RawResponse: rawResp,
		Stream:      nil,
		Request:     request,
		RawRequest:  rawReq,
	}

	return response, nil
}

// DoRaw executes the HTTP request and returns the raw *http.Response on non-error
// status codes (< 400) without buffering the response body into memory.
// Callers are responsible for closing the returned response body.
// On error responses (status >= 400), the body is read up to MaxErrorBodySize,
// closed, and returned as *Error.
func (hc *HttpClient) DoRaw(ctx context.Context, request *Request) (*http.Response, error) {
	rawReq, err := hc.BuildHttpRequest(ctx, request)
	if err != nil {
		return nil, fmt.Errorf("failed to build HTTP request: %w", err)
	}

	slog.DebugContext(ctx, "execute raw http request",
		slog.String("method", rawReq.Method),
		slog.String("url", urlForLog(rawReq.URL)),
		slog.Int("body_size", len(request.Body)))

	if rawReq.Header.Get("Accept") == "" {
		rawReq.Header.Set("Accept", "application/json")
	}

	rawResp, err := hc.client.Do(rawReq)
	if rawResp != nil {
		request.ObserveResponseHeaders(ctx, rawResp.Header)
	}

	if err != nil {
		if rawResp != nil && rawResp.Body != nil {
			_ = rawResp.Body.Close()
		}

		return nil, fmt.Errorf("HTTP request failed: %w", err)
	}

	if rawResp.StatusCode >= http.StatusBadRequest {
		body, readErr := io.ReadAll(io.LimitReader(rawResp.Body, MaxErrorBodySize))
		if closeErr := rawResp.Body.Close(); closeErr != nil {
			slog.WarnContext(ctx, "failed to close HTTP response body", slog.Any("error", closeErr))
		}

		if readErr != nil {
			return nil, fmt.Errorf("failed to read error response body: %w", readErr)
		}

		if slog.Default().Enabled(ctx, slog.LevelDebug) {
			slog.DebugContext(ctx, "raw HTTP request failed",
				slog.String("method", rawReq.Method),
				slog.String("url", urlForLog(rawReq.URL)),
				slog.Int("status_code", rawResp.StatusCode),
				slog.Int("body_size", len(body)))
		}

		return nil, &Error{
			Method:     rawReq.Method,
			URL:        rawReq.URL.String(),
			StatusCode: rawResp.StatusCode,
			Status:     rawResp.Status,
			Body:       body,
			Headers:    rawResp.Header,
		}
	}

	if slog.Default().Enabled(ctx, slog.LevelDebug) {
		slog.DebugContext(ctx, "raw HTTP request success",
			slog.String("method", rawReq.Method),
			slog.String("url", urlForLog(rawReq.URL)),
			slog.Int("status_code", rawResp.StatusCode))
	}

	return rawResp, nil
}

// DoStream executes a streaming HTTP request using Server-Sent Events.
func (hc *HttpClient) DoStream(ctx context.Context, request *Request) (streams.Stream[*StreamEvent], error) {
	rawReq, err := hc.BuildHttpRequest(ctx, request)
	if err != nil {
		return nil, fmt.Errorf("failed to build HTTP request: %w", err)
	}
	slog.DebugContext(ctx, "execute stream request",
		slog.String("method", rawReq.Method),
		slog.String("url", urlForLog(rawReq.URL)),
		slog.Int("body_size", len(request.Body)))

	// Add streaming headers. Force SSE Accept unless the outbound transformer
	// explicitly opted into a non-JSON Accept (e.g. "*/*" for binary TTS chunks),
	// so chat-style outbounds whose default Accept is application/json still
	// negotiate SSE for streaming requests.
	accept := rawReq.Header.Get("Accept")
	if accept == "" || strings.EqualFold(accept, "application/json") {
		rawReq.Header.Set("Accept", "text/event-stream")
	}
	rawReq.Header.Set("Cache-Control", "no-cache")
	rawReq.Header.Set("Connection", "keep-alive")

	// Start at upstream request initiation, before waiting for headers.
	streamCtx, activity, stop := NewStreamIdleContext(ctx)
	rawReq = rawReq.WithContext(streamCtx)
	streamOwned := false
	defer func() {
		if !streamOwned {
			stop()
		}
	}()

	rawResp, err := hc.client.Do(rawReq)
	if rawResp != nil {
		// Stop counting upstream wait as soon as response headers arrive.
		activity()
		SetStreamIdleWaiting(streamCtx, false)
		request.ObserveResponseHeaders(ctx, rawResp.Header)
	}
	if err != nil {
		if cause := StreamContextError(streamCtx); cause != nil {
			err = cause
		}
		return nil, fmt.Errorf("HTTP stream request failed: %w", err)
	}

	rawResp.Body = &streamActivityReader{ReadCloser: rawResp.Body, ctx: streamCtx, activity: activity}

	// Check for HTTP errors before creating stream
	if rawResp.StatusCode >= 400 {
		defer func() {
			err := rawResp.Body.Close()
			if err != nil {
				slog.WarnContext(ctx, "failed to close HTTP response body", slog.Any("error", err))
			}
		}()

		// Read error body for streaming requests
		body, err := io.ReadAll(io.LimitReader(rawResp.Body, MaxErrorBodySize))
		if err != nil {
			return nil, err
		}

		if slog.Default().Enabled(ctx, slog.LevelDebug) {
			slog.DebugContext(ctx, "HTTP stream request failed",
				slog.String("method", rawReq.Method),
				slog.String("url", urlForLog(rawReq.URL)),
				slog.Int("status_code", rawResp.StatusCode),
				slog.Int("body_size", len(body)))
		}

		return nil, &Error{
			Method:     rawReq.Method,
			URL:        rawReq.URL.String(),
			StatusCode: rawResp.StatusCode,
			Status:     rawResp.Status,
			Body:       body,
			Headers:    rawResp.Header,
		}
	}

	decoderFactory := request.StreamDecoder
	if decoderFactory == nil {
		contentType := rawResp.Header.Get("Content-Type")
		var exists bool
		if contentType == "" {
			contentType = "text/event-stream" // Default to SSE
		}

		// Try to get a registered decoder for the content type
		decoderFactory, exists = GetDecoder(contentType)
		if !exists {
			if mediaType, _, err := mime.ParseMediaType(contentType); err == nil {
				decoderFactory, exists = GetDecoder(mediaType)
			}
		}
		if !exists {
			slog.DebugContext(ctx, "no decoder found for content type, using default SSE", slog.String("content_type", contentType))
			decoderFactory = NewDefaultSSEDecoder
		}
	}

	stream := decoderFactory(streamCtx, rawResp.Body)
	responseHeaders := make(http.Header)
	if value := rawResp.Header.Get("X-Codex-Turn-State"); value != "" {
		responseHeaders.Set("X-Codex-Turn-State", value)
	}
	first := true
	stream = streams.Map(stream, func(event *StreamEvent) *StreamEvent {
		if event != nil && first {
			event.Headers = responseHeaders
			first = false
		}
		return event
	})

	stream = &idleTimeoutStream{Stream: stream, ctx: streamCtx, stop: stop}
	streamOwned = true
	return WithResponseHeaders(stream, MergeForwardResponseHeaders(nil, rawResp.Header)), nil
}

func urlForLog(value *url.URL) string {
	if value == nil {
		return ""
	}
	redacted := *value
	redacted.User = nil
	redacted.RawQuery = ""
	redacted.ForceQuery = false
	redacted.Fragment = ""
	return redacted.String()
}

// BuildHttpRequest builds an HTTP request from Request.
func BuildHttpRequest(
	ctx context.Context,
	request *Request,
) (*http.Request, error) {
	var body io.Reader
	if len(request.Body) > 0 {
		body = bytes.NewReader(request.Body)
	}

	httpReq, err := http.NewRequestWithContext(ctx, request.Method, request.URL, body)
	if err != nil {
		return nil, err
	}

	httpReq.Header = request.Headers
	if httpReq.Header == nil {
		httpReq.Header = make(http.Header)
	}
	// Handle User-Agent header - only set default if not already present
	if httpReq.Header.Get("User-Agent") == "" {
		// No User-Agent set, use default
		httpReq.Header.Set("User-Agent", "axonhub/1.0")
	}

	for k := range libManagedHeaders {
		httpReq.Header.Del(k)
	}

	// Set Content-Type header if specified in request
	if request.ContentType != "" {
		httpReq.Header.Set("Content-Type", request.ContentType)
	}

	if request.Auth != nil {
		err = applyAuth(httpReq.Header, request.Auth)
		if err != nil {
			return nil, fmt.Errorf("failed to apply authentication: %w", err)
		}
	}

	if len(request.Query) > 0 {
		if httpReq.URL.RawQuery != "" {
			httpReq.URL.RawQuery += "&"
		}

		httpReq.URL.RawQuery += request.Query.Encode()
	}

	return httpReq, nil
}

// BuildHttpRequest builds an HTTP request from Request.
func (hc *HttpClient) BuildHttpRequest(
	ctx context.Context,
	request *Request,
) (*http.Request, error) {
	return BuildHttpRequest(ctx, request)
}

// applyAuth applies authentication to the HTTP request.
func applyAuth(headers http.Header, auth *AuthConfig) error {
	switch auth.Type {
	case "bearer":
		if auth.APIKey == "" {
			return fmt.Errorf("bearer token is required")
		}

		headers.Set("Authorization", "Bearer "+auth.APIKey)
	case "api_key":
		if auth.HeaderKey == "" {
			return fmt.Errorf("header key is required")
		}

		headers.Set(auth.HeaderKey, auth.APIKey)
	default:
		return fmt.Errorf("unsupported auth type: %s", auth.Type)
	}

	return nil
}

// extractHeaders extracts headers from HTTP response.
func (hc *HttpClient) extractHeaders(headers http.Header) map[string]string {
	result := make(map[string]string)

	for key, values := range headers {
		if len(values) > 0 {
			result[key] = values[0] // Take the first value
		}
	}

	return result
}
