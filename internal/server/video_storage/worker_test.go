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
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/datastorage"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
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

func TestProcessOnePreservesExistingFileWhenTypeFsWriteFails(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=1")
	defer client.Close()

	ctx := ent.NewContext(t.Context(), client)
	ctx = authz.WithTestBypass(ctx)

	dir := t.TempDir()
	ds, err := client.DataStorage.Create().
		SetName("video-fs-storage").
		SetDescription("video fs storage").
		SetPrimary(false).
		SetType(datastorage.TypeFs).
		SetSettings(&objects.DataStorageSettings{Directory: &dir}).
		SetStatus(datastorage.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	cacheConfig := xcache.Config{
		Mode: xcache.ModeMemory,
		Memory: xcache.MemoryConfig{
			Expiration:      5 * time.Minute,
			CleanupInterval: 10 * time.Minute,
		},
	}
	dataStorageService := biz.NewDataStorageService(biz.DataStorageServiceParams{
		SystemService: biz.NewSystemService(biz.SystemServiceParams{
			CacheConfig: cacheConfig,
			Ent:         client,
		}),
		CacheConfig: cacheConfig,
		Client:      client,
	})

	// Stream a partial body with a larger Content-Length so the reader fails
	// after some bytes have been written to the temp file.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()

		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 1024\r\n\r\npartial video")
		_ = buf.Flush()
	}))
	defer server.Close()

	ch, err := client.Channel.Create().
		SetType(channel.TypeOpenaiFake).
		SetName("video-provider").
		SetStatus(channel.StatusEnabled).
		SetBaseURL(server.URL).
		SetSupportedModels([]string{"video-model"}).
		SetDefaultTestModel("video-model").
		SetCredentials(objects.ChannelCredentials{}).
		Save(ctx)
	require.NoError(t, err)

	responseBody, err := json.Marshal(llm.VideoResponse{VideoURL: server.URL + "/video.mp4"})
	require.NoError(t, err)

	req, err := client.Request.Create().
		SetProjectID(1).
		SetModelID("video-model").
		SetFormat(string(llm.APIFormatOpenAIVideo)).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetResponseBody(objects.JSONRawMessage(responseBody)).
		SetStatus(request.StatusCompleted).
		SetChannelID(ch.ID).
		Save(ctx)
	require.NoError(t, err)

	worker := &Worker{
		ent:                client,
		dataStorageService: dataStorageService,
	}

	key := GenerateVideoKey(req.ProjectID, req.ID, "video.mp4")
	require.NoError(t, dataStorageService.SaveData(ctx, ds, key, []byte("complete video")))

	err = worker.processOne(ctx, ds, req)
	require.Error(t, err)
	require.ErrorContains(t, err, "failed to save video to storage")

	got, err := dataStorageService.LoadData(ctx, ds, key)
	require.NoError(t, err)
	require.Equal(t, "complete video", string(got))

	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			require.False(t, strings.HasPrefix(d.Name(), ".tmp-"), "leftover temp file: %s", path)
		}

		return nil
	})
	require.NoError(t, err)
}
