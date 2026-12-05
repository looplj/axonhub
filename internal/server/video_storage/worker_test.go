// 职责: 测试视频下载的大小限制和配置主机访问边界。
// 关联文件:
//
//	internal/server/video_storage/worker.go
//	internal/objects/channel.go
//	internal/ent/schema/channel.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package video_storage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
)

func TestMaxBytesReadCloserAllowsExactLimit(t *testing.T) {
	reader := &maxBytesReadCloser{
		ReadCloser: io.NopCloser(strings.NewReader("1234")),
		remaining:  4,
	}

	body, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.Equal(t, "1234", string(body))
}

func TestMaxBytesReadCloserRejectsOverLimit(t *testing.T) {
	reader := &maxBytesReadCloser{
		ReadCloser: io.NopCloser(strings.NewReader("12345")),
		remaining:  4,
	}

	_, err := io.ReadAll(reader)
	require.ErrorIs(t, err, errVideoTooLarge)
}

func TestOpenVideoStreamAllowsConfiguredPrivateHost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("video"))
	}))
	defer server.Close()

	body, filename, err := openVideoStream(context.Background(), server.URL+"/video.mp4", server.Listener.Addr().String())
	require.NoError(t, err)
	defer body.Close()

	content, err := io.ReadAll(body)
	require.NoError(t, err)
	require.Equal(t, "video", string(content))
	require.Equal(t, "video.mp4", filename)
}

func TestOpenVideoStreamAllowsEndpointProviderHost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("video"))
	}))
	defer server.Close()

	ch := &ent.Channel{
		Endpoints: []objects.ChannelEndpoint{{
			APIFormat: "openai/video",
			BaseURL:   server.URL,
		}},
	}

	body, filename, err := openVideoStream(context.Background(), server.URL+"/video.mp4", channelProviderHosts(ch)...)
	require.NoError(t, err)
	defer body.Close()

	content, err := io.ReadAll(body)
	require.NoError(t, err)
	require.Equal(t, "video", string(content))
	require.Equal(t, "video.mp4", filename)
}

func TestOpenVideoStreamRejectsPrivateHostWithoutAllowlist(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("video"))
	}))
	defer server.Close()

	_, _, err := openVideoStream(context.Background(), server.URL+"/video.mp4")
	require.Error(t, err)
}
