// 职责: 验证异步视频任务提交后不会因响应解析失败而重复创建。
// 关联文件:
//
//	llm/pipeline/pipeline.go
//	llm/transformer/interactions/outbound.go
package pipeline_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer/interactions"
)

type retryInteractions struct {
	*interactions.OutboundTransformer
}

func (*retryInteractions) CanRetry(error) bool                   { return true }
func (*retryInteractions) PrepareForRetry(context.Context) error { return nil }
func (*retryInteractions) HasMoreChannels() bool                 { return true }
func (*retryInteractions) NextChannel(context.Context) error     { return nil }

func TestInteractionsVideoRetryAfterRejection(t *testing.T) {
	var submissions atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if submissions.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"quota"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"status":"in_progress","id":"accepted"}`)
	}))
	t.Cleanup(server.Close)
	out, err := interactions.NewOutboundTransformerWithConfig(interactions.Config{BaseURL: server.URL})
	require.NoError(t, err)
	p := pipeline.NewFactory(httpclient.NewHttpClientWithClient(server.Client())).Pipeline(
		interactions.NewInboundTransformer(), &retryInteractions{out}, pipeline.WithRetry(0, 1, 0),
	)
	result, err := p.Process(t.Context(), &httpclient.Request{Method: http.MethodPost, Body: []byte(`{"model":"m","input":"roll a ball","background":true,"response_format":{"type":"video"}}`)})
	require.NoError(t, err)
	require.Contains(t, string(result.Response.Body), `"id":"accepted"`)
	require.EqualValues(t, 2, submissions.Load())
}

func TestInteractionsVideoCreateNeverReplayedAfterAmbiguousResponse(t *testing.T) {
	var submissions atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		submissions.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"in_progress","id":`)
	}))
	t.Cleanup(server.Close)
	out, err := interactions.NewOutboundTransformerWithConfig(interactions.Config{BaseURL: server.URL})
	require.NoError(t, err)
	p := pipeline.NewFactory(httpclient.NewHttpClientWithClient(server.Client())).Pipeline(
		interactions.NewInboundTransformer(), &retryInteractions{out}, pipeline.WithRetry(2, 2, 0),
	)
	_, err = p.Process(t.Context(), &httpclient.Request{Method: http.MethodPost, Body: []byte(`{"model":"m","input":"roll a ball","background":true,"response_format":{"type":"video"}}`)})
	require.ErrorContains(t, err, "video task submission outcome unknown")
	require.EqualValues(t, 1, submissions.Load())
}
