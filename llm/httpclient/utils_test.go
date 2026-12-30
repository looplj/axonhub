package httpclient

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadHTTPRequest_NoContentEncoding(t *testing.T) {
	body := []byte(`{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	got, err := ReadHTTPRequest(req)
	require.NoError(t, err)
	assert.Equal(t, body, got.Body)
	assert.Equal(t, "", got.Headers.Get("Content-Encoding"))
}

func TestReadHTTPRequest_UserAgent(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(nil))
	req.Header.Set("User-Agent", "axonhub-test/1.0")

	got, err := ReadHTTPRequest(req)
	require.NoError(t, err)
	assert.Equal(t, "axonhub-test/1.0", got.UserAgent)
}

func TestReadHTTPRequest_IdentityEncoding(t *testing.T) {
	body := []byte(`{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "identity")

	got, err := ReadHTTPRequest(req)
	require.NoError(t, err)
	assert.Equal(t, body, got.Body)
	assert.Equal(t, "identity", got.Headers.Get("Content-Encoding"))
}

func TestReadHTTPRequest_GzipEncoding(t *testing.T) {
	originalBody := []byte(`{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)

	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	_, err := writer.Write(originalBody)
	require.NoError(t, err)
	writer.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(buf.Bytes()))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")

	got, err := ReadHTTPRequest(req)
	require.NoError(t, err)
	assert.Equal(t, originalBody, got.Body)
	assert.Equal(t, "", got.Headers.Get("Content-Encoding"))
	assert.Equal(t, "", got.Headers.Get("Content-Length"))
}

func TestReadHTTPRequest_GzipEncodingXGzip(t *testing.T) {
	originalBody := []byte(`{"model":"gpt-4"}`)

	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	_, err := writer.Write(originalBody)
	require.NoError(t, err)
	writer.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(buf.Bytes()))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "x-gzip")

	got, err := ReadHTTPRequest(req)
	require.NoError(t, err)
	assert.Equal(t, originalBody, got.Body)
	assert.Equal(t, "", got.Headers.Get("Content-Encoding"))
}

func TestReadHTTPRequest_DeflateEncoding(t *testing.T) {
	originalBody := []byte(`{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)

	var buf bytes.Buffer
	writer, err := flate.NewWriter(&buf, flate.DefaultCompression)
	require.NoError(t, err)
	_, err = writer.Write(originalBody)
	require.NoError(t, err)
	writer.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(buf.Bytes()))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "deflate")

	got, err := ReadHTTPRequest(req)
	require.NoError(t, err)
	assert.Equal(t, originalBody, got.Body)
	assert.Equal(t, "", got.Headers.Get("Content-Encoding"))
	assert.Equal(t, "", got.Headers.Get("Content-Length"))
}

func TestReadHTTPRequest_DeflateZlibEncoding(t *testing.T) {
	originalBody := []byte(`{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)

	var buf bytes.Buffer
	writer := zlib.NewWriter(&buf)
	_, err := writer.Write(originalBody)
	require.NoError(t, err)
	writer.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(buf.Bytes()))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "deflate")

	got, err := ReadHTTPRequest(req)
	require.NoError(t, err)
	assert.Equal(t, originalBody, got.Body)
	assert.Equal(t, "", got.Headers.Get("Content-Encoding"))
	assert.Equal(t, "", got.Headers.Get("Content-Length"))
}

func TestReadHTTPRequest_ZstdEncoding(t *testing.T) {
	originalBody := []byte(`{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)

	encoder, err := zstd.NewWriter(nil)
	require.NoError(t, err)
	compressedBody := encoder.EncodeAll(originalBody, nil)
	encoder.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(compressedBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "zstd")

	got, err := ReadHTTPRequest(req)
	require.NoError(t, err)
	assert.Equal(t, originalBody, got.Body)
	assert.Equal(t, "", got.Headers.Get("Content-Encoding"))
	assert.Equal(t, "", got.Headers.Get("Content-Length"))
}

func TestReadHTTPRequest_EncodingCaseInsensitive(t *testing.T) {
	tests := []struct {
		name     string
		encoding string
		compress func(t *testing.T, body []byte) []byte
	}{
		{
			name:     "gzip uppercase",
			encoding: "GZIP",
			compress: func(t *testing.T, body []byte) []byte {
				var buf bytes.Buffer
				writer := gzip.NewWriter(&buf)
				_, err := writer.Write(body)
				require.NoError(t, err)
				writer.Close()
				return buf.Bytes()
			},
		},
		{
			name:     "deflate uppercase",
			encoding: "DEFLATE",
			compress: func(t *testing.T, body []byte) []byte {
				var buf bytes.Buffer
				writer, err := flate.NewWriter(&buf, flate.DefaultCompression)
				require.NoError(t, err)
				_, err = writer.Write(body)
				require.NoError(t, err)
				writer.Close()
				return buf.Bytes()
			},
		},
		{
			name:     "zstd with spaces",
			encoding: "  ZSTD  ",
			compress: func(t *testing.T, body []byte) []byte {
				encoder, err := zstd.NewWriter(nil)
				require.NoError(t, err)
				compressed := encoder.EncodeAll(body, nil)
				encoder.Close()
				return compressed
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			originalBody := []byte(`{"model":"gpt-4"}`)
			compressedBody := tt.compress(t, originalBody)

			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(compressedBody))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Content-Encoding", tt.encoding)

			got, err := ReadHTTPRequest(req)
			require.NoError(t, err)
			assert.Equal(t, originalBody, got.Body)
		})
	}
}

func TestReadHTTPRequest_UnsupportedContentEncoding(t *testing.T) {
	body := []byte(`{"model":"gpt-4"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "br")

	_, err := ReadHTTPRequest(req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported content encoding")
}

func TestReadHTTPRequest_InvalidGzipData(t *testing.T) {
	invalidData := []byte("this is not valid gzip compressed data")
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(invalidData))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")

	_, err := ReadHTTPRequest(req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create gzip reader")
}

func TestReadHTTPRequest_InvalidDeflateData(t *testing.T) {
	invalidData := []byte("this is not valid deflate compressed data")
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(invalidData))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "deflate")

	_, err := ReadHTTPRequest(req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to decompress deflate body")
}

func TestReadHTTPRequest_InvalidZstdData(t *testing.T) {
	invalidData := []byte("this is not valid zstd compressed data")
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(invalidData))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "zstd")

	_, err := ReadHTTPRequest(req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to decode zstd compressed body")
}

func TestReadHTTPRequest_EmptyBody(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Content-Type", "application/json")

	got, err := ReadHTTPRequest(req)
	require.NoError(t, err)
	assert.Empty(t, got.Body)
}

func TestReadHTTPRequest_EmptyBodyWithContentEncoding(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "zstd")

	got, err := ReadHTTPRequest(req)
	require.NoError(t, err)
	assert.Empty(t, got.Body)
}

func TestReadHTTPRequest_RejectsOversizedRawBody(t *testing.T) {
	originalLimit := MaxRequestBodySize()
	SetMaxRequestBodySize(32)
	t.Cleanup(func() { SetMaxRequestBodySize(originalLimit) })

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(bytes.Repeat([]byte("a"), 33)))

	_, err := ReadHTTPRequest(req)

	require.ErrorIs(t, err, ErrRequestBodyTooLarge)
	assert.Contains(t, err.Error(), "limit: 32 bytes")
}

func TestReadHTTPRequest_RejectsOversizedDecodedBody(t *testing.T) {
	originalLimit := MaxRequestBodySize()
	SetMaxRequestBodySize(32)
	t.Cleanup(func() { SetMaxRequestBodySize(originalLimit) })

	originalBody := bytes.Repeat([]byte("a"), 33)
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err := writer.Write(originalBody)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(compressed.Bytes()))
	req.Header.Set("Content-Encoding", "gzip")

	_, err = ReadHTTPRequest(req)

	require.ErrorIs(t, err, ErrRequestBodyTooLarge)
	assert.Contains(t, err.Error(), "limit: 32 bytes")
}

func TestReadHTTPRequest_CustomLimitAllowsAndEnforcesRawAndCompressed(t *testing.T) {
	originalLimit := MaxRequestBodySize()
	t.Cleanup(func() { SetMaxRequestBodySize(originalLimit) })

	// Default is 64 MiB and non-positive values reset to default.
	SetMaxRequestBodySize(128)
	require.Equal(t, 128, MaxRequestBodySize())
	SetMaxRequestBodySize(0)
	require.Equal(t, DefaultMaxRequestBodySize, MaxRequestBodySize())
	SetMaxRequestBodySize(-10)
	require.Equal(t, DefaultMaxRequestBodySize, MaxRequestBodySize())

	SetMaxRequestBodySize(1024)
	require.Equal(t, 1024, MaxRequestBodySize())

	exact := bytes.Repeat([]byte("x"), 1024)
	oversized := bytes.Repeat([]byte("x"), 1025)

	// Exact raw body succeeds.
	got, err := ReadHTTPRequest(httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(exact)))
	require.NoError(t, err)
	require.Equal(t, exact, got.Body)

	// Oversized raw body fails with formatted KiB limit.
	_, err = ReadHTTPRequest(httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(oversized)))
	require.ErrorIs(t, err, ErrRequestBodyTooLarge)
	assert.Contains(t, err.Error(), "limit: 1 KiB")

	// Zstd compressed exact body succeeds and oversized zstd body fails.
	encoder, err := zstd.NewWriter(nil)
	require.NoError(t, err)
	t.Cleanup(func() { encoder.Close() })

	zstdExact := encoder.EncodeAll(exact, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(zstdExact))
	req.Header.Set("Content-Encoding", "zstd")
	got, err = ReadHTTPRequest(req)
	require.NoError(t, err)
	require.Equal(t, exact, got.Body)

	zstdOversized := encoder.EncodeAll(oversized, nil)
	req = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(zstdOversized))
	req.Header.Set("Content-Encoding", "zstd")
	_, err = ReadHTTPRequest(req)
	require.ErrorIs(t, err, ErrRequestBodyTooLarge)
	assert.Contains(t, err.Error(), "limit: 1 KiB")

	// Deflate compressed oversized body fails.
	var deflateBuf bytes.Buffer
	flateWriter, err := flate.NewWriter(&deflateBuf, flate.DefaultCompression)
	require.NoError(t, err)
	_, err = flateWriter.Write(oversized)
	require.NoError(t, err)
	require.NoError(t, flateWriter.Close())
	req = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(deflateBuf.Bytes()))
	req.Header.Set("Content-Encoding", "deflate")
	_, err = ReadHTTPRequest(req)
	require.ErrorIs(t, err, ErrRequestBodyTooLarge)
	assert.Contains(t, err.Error(), "limit: 1 KiB")
}

func TestReadHTTPRequestWithLimit(t *testing.T) {
	originalLimit := MaxRequestBodySize()
	SetMaxRequestBodySize(16)
	t.Cleanup(func() { SetMaxRequestBodySize(originalLimit) })

	payload := bytes.Repeat([]byte("b"), 48)
	got, err := ReadHTTPRequestWithLimit(httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(payload)), 64)
	require.NoError(t, err)
	require.Equal(t, payload, got.Body)

	// Non-positive limit falls back to the configured global limit (16 bytes).
	_, err = ReadHTTPRequestWithLimit(httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(payload)), 0)
	require.ErrorIs(t, err, ErrRequestBodyTooLarge)
	assert.Contains(t, err.Error(), "limit: 16 bytes")
}

func TestZstdDecoderOptions(t *testing.T) {
	assert.Nil(t, zstdDecoderOptions(DefaultMaxRequestBodySize))
	assert.Nil(t, zstdDecoderOptions(zstd.MaxWindowSize))

	// Limits above zstd.MaxWindowSize (512 MiB) return a valid decoder option.
	for _, limit := range []int{zstd.MaxWindowSize + 1, maxZstdDecoderMaxWindow, maxZstdDecoderMaxWindow * 2} {
		opts := zstdDecoderOptions(limit)
		require.Len(t, opts, 1)

		dec, err := zstd.NewReader(nil, opts...)
		require.NoError(t, err)
		dec.Close()
	}
}

func TestFormatByteSize(t *testing.T) {
	assert.Equal(t, "64 MiB", formatByteSize(64*1024*1024))
	assert.Equal(t, "1 GiB", formatByteSize(1024*1024*1024))
	assert.Equal(t, "256 KiB", formatByteSize(256*1024))
	assert.Equal(t, "500 bytes", formatByteSize(500))
}

func TestDecodeRequestBody_NoEncoding(t *testing.T) {
	body := []byte(`{"test":"data"}`)
	headers := http.Header{}

	got, err := decodeRequestBody(body, headers)
	require.NoError(t, err)
	assert.Equal(t, body, got)
}

func TestDecodeRequestBody_IdentityEncoding(t *testing.T) {
	body := []byte(`{"test":"data"}`)
	headers := http.Header{}
	headers.Set("Content-Encoding", "identity")

	got, err := decodeRequestBody(body, headers)
	require.NoError(t, err)
	assert.Equal(t, body, got)
}

func TestDecodeRequestBody_GzipEncoding(t *testing.T) {
	originalBody := []byte(`{"test":"data"}`)

	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	_, err := writer.Write(originalBody)
	require.NoError(t, err)
	writer.Close()

	headers := http.Header{}
	headers.Set("Content-Encoding", "gzip")
	headers.Set("Content-Length", "100")

	got, err := decodeRequestBody(buf.Bytes(), headers)
	require.NoError(t, err)
	assert.Equal(t, originalBody, got)
	assert.Equal(t, "", headers.Get("Content-Encoding"))
	assert.Equal(t, "", headers.Get("Content-Length"))
}

func TestDecodeRequestBody_DeflateEncoding(t *testing.T) {
	originalBody := []byte(`{"test":"data"}`)

	var buf bytes.Buffer
	writer, err := flate.NewWriter(&buf, flate.DefaultCompression)
	require.NoError(t, err)
	_, err = writer.Write(originalBody)
	require.NoError(t, err)
	writer.Close()

	headers := http.Header{}
	headers.Set("Content-Encoding", "deflate")

	got, err := decodeRequestBody(buf.Bytes(), headers)
	require.NoError(t, err)
	assert.Equal(t, originalBody, got)
	assert.Equal(t, "", headers.Get("Content-Encoding"))
}

func TestDecodeRequestBody_ZstdEncoding(t *testing.T) {
	originalBody := []byte(`{"test":"data"}`)

	encoder, err := zstd.NewWriter(nil)
	require.NoError(t, err)
	compressedBody := encoder.EncodeAll(originalBody, nil)
	encoder.Close()

	headers := http.Header{}
	headers.Set("Content-Encoding", "zstd")

	got, err := decodeRequestBody(compressedBody, headers)
	require.NoError(t, err)
	assert.Equal(t, originalBody, got)
	assert.Equal(t, "", headers.Get("Content-Encoding"))
}

func TestMergeHTTPHeaders_AcceptNotOverridden(t *testing.T) {
	// The transformer-owned Accept (e.g. */* for TTS binary audio) must not be
	// overridden by the inbound client's Accept.
	dest := http.Header{}
	dest.Set("Accept", "*/*")
	dest.Set("Content-Type", "application/json")

	src := http.Header{}
	src.Set("Accept", "text/event-stream")
	src.Set("X-Custom", "client-value")

	merged := MergeHTTPHeaders(dest, src)
	assert.Equal(t, "*/*", merged.Get("Accept"))
	assert.Equal(t, "client-value", merged.Get("X-Custom"))
}

func TestMergeHTTPHeaders_UserAgentNotMerged(t *testing.T) {
	// The User-Agent identifies the client (e.g. codex_cli_rs/...); merging it
	// into the outbound request would clobber a provider-required UA set by the
	// outbound transformer (e.g. GitHubCopilotChat for Copilot channels) before
	// the pass-through middleware can apply the configured policy.
	dest := http.Header{}
	dest.Set("User-Agent", "GitHubCopilotChat/0.26.7")

	src := http.Header{}
	src.Set("User-Agent", "codex_cli_rs/1.2.3")
	src.Set("X-Custom", "client-value")

	merged := MergeHTTPHeaders(dest, src)
	assert.Equal(t, "GitHubCopilotChat/0.26.7", merged.Get("User-Agent"))
	assert.Equal(t, "client-value", merged.Get("X-Custom"))

	// A transformer that set no UA must not receive the client UA either; the
	// pass-through middleware owns client-UA forwarding.
	emptyDest := http.Header{}

	merged = MergeHTTPHeaders(emptyDest, src)
	assert.Empty(t, merged.Get("User-Agent"))
}

func TestMergeHTTPHeaders_BlocksAxonHubHeadersAndKeepsUserCustomHeaders(t *testing.T) {
	dest := http.Header{}
	src := http.Header{
		"aH-kInD":      {"responses"},
		"aH-tRaCe-Id":  {"trace-id"},
		"aH-tHrEaD-Id": {"thread-id"},
	}
	src.Set("X-Trace-Id", "custom-trace-id")
	src.Set("X-Thread-Id", "custom-thread-id")
	src.Set("X-Custom", "custom-value")

	merged := MergeHTTPHeaders(dest, src)
	assert.NotContains(t, merged, "aH-kInD")
	assert.NotContains(t, merged, "aH-tRaCe-Id")
	assert.NotContains(t, merged, "aH-tHrEaD-Id")
	assert.Equal(t, "custom-trace-id", merged.Get("X-Trace-Id"))
	assert.Equal(t, "custom-thread-id", merged.Get("X-Thread-Id"))
	assert.Equal(t, "custom-value", merged.Get("X-Custom"))
}

func TestMergeInboundRequest_SkipInboundHeaderFilter(t *testing.T) {
	srcHeaders := http.Header{
		"X-Title":         []string{"OpenCode"},
		"x-stainless-os":  []string{"linux"},
		"X-Custom-Header": []string{"keep-me"},
	}
	src := &Request{Headers: srcHeaders}
	dest := &Request{
		Headers: http.Header{"User-Agent": []string{"mistral-client-python/Mistral-Vibe/3.2.1"}},
		SkipInboundHeaderFilter: func(canonicalKey string) bool {
			return canonicalKey == "X-Title" || canonicalKey == "X-Stainless-Os"
		},
	}

	merged := MergeInboundRequest(dest, src)
	assert.Empty(t, merged.Headers.Get("X-Title"))
	assert.Empty(t, merged.Headers.Get("X-Stainless-Os"))
	assert.Equal(t, "keep-me", merged.Headers.Get("X-Custom-Header"))
	assert.Equal(t, "mistral-client-python/Mistral-Vibe/3.2.1", merged.Headers.Get("User-Agent"))

	// Source inbound headers must not be mutated.
	assert.Equal(t, []string{"OpenCode"}, srcHeaders["X-Title"])
	assert.Equal(t, []string{"linux"}, srcHeaders["x-stainless-os"])
}

func TestMergeHTTPHeaders_NilDestAndCanonicalKeys(t *testing.T) {
	src := http.Header{
		"x-custom-header": []string{"val1"},
		"Authorization":   []string{"Bearer secret"},
	}
	merged := MergeHTTPHeaders(nil, src)
	assert.Equal(t, "val1", merged.Get("X-Custom-Header"))
	assert.Empty(t, merged.Get("Authorization"))
}
