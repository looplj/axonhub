// 职责: 验证 Gemini Decisions 请求校验、端点路径和错误处理。
// 关联文件:
//
//	llm/transformer/gemini/decisions.go
package gemini

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

func TestDecisionsRejectInvalidPayloads(t *testing.T) {
	in := DecisionsInbound{}
	for _, body := range []string{
		`{"model":"judge","model":"other","input":"test","questions":{"q":{"type":"noul","instructions":"ok?"}}}`,
		`{"input":"test","questions":{"q":{"type":"noul","instructions":"ok?"}}}`,
		`{"model":"judge","input":"test","questions":[{"type":"noul","instructions":"ok?"}]}`,
		`{"model":"judge","input":"","questions":{"q":{"type":"noul","instructions":"ok?"}}}`,
		`{"model":"judge","input":"test","questions":{}}`,
		`{"model":"judge","input":"test","questions":{"q":{"type":"noul"}}}`,
		`{"model":"judge","input":"test","questions":{"q":{"type":"noul","instructions":"ok?"}},"stream":true}`,
		`{"model":"judge","input":"test","questions":{"q":{"type":"noul","instructions":"ok?"}}}{}`,
	} {
		_, err := in.TransformRequest(t.Context(), &httpclient.Request{Body: []byte(body)})
		require.ErrorIs(t, err, transformer.ErrInvalidRequest, body)
		require.Equal(t, http.StatusBadRequest, in.TransformError(t.Context(), err).StatusCode)
	}
}

func TestDecisionsBlockedResponse(t *testing.T) {
	out := NewDecisionsOutbound("", "", auth.NewStaticKeyProvider("test"))
	for _, body := range []string{`{"prompt_feedback":{"block_reason":"SAFETY"}}`, `{"answers":{},"prompt_feedback":{"block_reason":"SAFETY"}}`} {
		resp, err := out.TransformResponse(t.Context(), &httpclient.Response{StatusCode: 200, Body: []byte(body)})
		require.NoError(t, err)
		require.Len(t, resp.Choices, 1)
		require.Equal(t, "content_filter", *resp.Choices[0].FinishReason)
		raw, err := (DecisionsInbound{}).TransformResponse(t.Context(), resp)
		require.NoError(t, err)
		require.Equal(t, body, string(raw.Body))
	}
	empty, err := out.TransformResponse(t.Context(), &httpclient.Response{StatusCode: 200, Body: []byte(`{"answers":{}}`)})
	require.NoError(t, err)
	require.Empty(t, empty.Choices)
	_, err = out.TransformResponse(t.Context(), &httpclient.Response{StatusCode: 200, Body: []byte(`{}`)})
	require.ErrorIs(t, err, transformer.ErrInvalidResponse)
}

func TestDecisionsNativeBlocksAndErrors(t *testing.T) {
	ctx := t.Context()
	in := DecisionsInbound{}
	body := []byte(`{"model":"gemini-decision-1","input":{"type":"text","text":"fact"},"questions":{"q0":{"type":"noul","instructions":[{"type":"text","text":"true?"}]}}}`)
	req, err := in.TransformRequest(ctx, &httpclient.Request{Body: body})
	require.NoError(t, err)
	for _, tc := range []struct{ base, path, want string }{
		{"", "", DefaultBaseURL + "/v1beta/decisions"},
		{"https://example.test/v1beta/", "", "https://example.test/v1beta/decisions"},
		{"https://example.test", "/custom", "https://example.test/custom"},
		{"https://example.test/native##", "", "https://example.test/native"},
	} {
		out := NewDecisionsOutbound(tc.base, tc.path, auth.NewStaticKeyProvider("test"))
		raw, err := out.TransformRequest(ctx, req)
		require.NoError(t, err)
		require.Equal(t, tc.want, raw.URL)
		require.JSONEq(t, string(body), string(raw.Body))
	}
	out := NewDecisionsOutbound("", "", auth.NewStaticKeyProvider("test"))
	_, err = out.TransformResponse(ctx, &httpclient.Response{StatusCode: http.StatusOK, Body: []byte(`{"answers":[]}`)})
	require.ErrorIs(t, err, transformer.ErrInvalidResponse)
	_, err = out.TransformResponse(ctx, &httpclient.Response{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"quota"}}`)})
	mapped := in.TransformError(ctx, err)
	require.Equal(t, http.StatusTooManyRequests, mapped.StatusCode)
	require.Contains(t, string(mapped.Body), "quota")
}
