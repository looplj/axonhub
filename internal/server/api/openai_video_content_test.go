package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func setupOpenAIVideoContentTest(
	t *testing.T,
	chType channel.Type,
	baseURL string,
	upstreamClient *http.Client,
	taskFormat llm.APIFormat,
	execFormat llm.APIFormat,
	externalID string,
) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)

	client := enttest.NewEntClient(t, "sqlite3", "file:"+strings.ReplaceAll(t.Name(), "/", "_")+"?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	ch, err := client.Channel.Create().
		SetName(t.Name()).
		SetType(chType).
		SetBaseURL(baseURL).
		SetCredentials(objects.ChannelCredentials{APIKey: "sk-upstream"}).
		SetSupportedModels([]string{"video-model"}).
		SetDefaultTestModel("video-model").
		Save(ctx)
	require.NoError(t, err)

	task, err := client.Request.Create().
		SetProjectID(1).
		SetModelID("video-model").
		SetFormat(taskFormat.String()).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusCompleted).
		SetChannelID(ch.ID).
		SetExternalID(externalID).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.RequestExecution.Create().
		SetRequestID(task.ID).
		SetChannelID(ch.ID).
		SetModelID("video-model").
		SetFormat(execFormat.String()).
		SetExternalID(externalID).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(requestexecution.StatusCompleted).
		Save(ctx)
	require.NoError(t, err)

	httpCli := httpclient.NewHttpClient()
	if upstreamClient != nil {
		httpCli = httpclient.NewHttpClientWithClient(upstreamClient)
	}
	sysSvc := biz.NewSystemService(biz.SystemServiceParams{
		Ent:         client,
		CacheConfig: xcache.Config{Mode: xcache.ModeMemory},
	})
	channelService := biz.NewChannelService(biz.ChannelServiceParams{
		ModelCache:    biz.NewModelCacheService(biz.ModelCacheServiceParams{Ent: client}),
		CacheConfig:   xcache.Config{Mode: xcache.ModeMemory},
		Ent:           client,
		SystemService: sysSvc,
		HttpClient:    httpCli,
	})
	channelService.SetEnabledChannelsForTest([]*biz.Channel{})
	requestService := &biz.RequestService{AbstractService: &biz.AbstractService{}}
	videoService := biz.NewVideoService(channelService, requestService)
	handlers := &OpenAIHandlers{VideoService: videoService}

	router := gin.New()
	router.Use(middleware.Recovery())
	router.Use(func(c *gin.Context) {
		reqCtx := authz.WithTestBypass(ent.NewContext(c.Request.Context(), client))
		reqCtx = contexts.WithProjectID(reqCtx, 1)
		c.Request = c.Request.WithContext(reqCtx)
		c.Next()
	})
	router.GET("/v1/videos/:id/content", handlers.GetVideoContent)
	router.HEAD("/v1/videos/:id/content", handlers.GetVideoContent)

	return router
}

func TestOpenAIHandlers_GetVideoContent(t *testing.T) {
	mp4Payload := []byte("\x00\x00\x00\x18ftypmp42test-mp4-bytes")

	t.Run("streams mp4 and forwards variant and range", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "/v1/videos/video_ok/content", r.URL.Path)
			require.Equal(t, "Bearer sk-upstream", r.Header.Get("Authorization"))

			if r.URL.Query().Get("variant") == "thumbnail" && r.Header.Get("Range") == "bytes=0-3" {
				w.Header().Set("Content-Type", "image/webp")
				w.Header().Set("Content-Range", "bytes 0-3/12")
				w.Header().Set("Accept-Ranges", "bytes")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write([]byte("RIFF"))
				return
			}

			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Disposition", `attachment; filename="video_ok.mp4"`)
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(mp4Payload)
			}
		}))
		t.Cleanup(server.Close)

		router := setupOpenAIVideoContentTest(
			t,
			channel.TypeOpenai,
			server.URL+"/v1",
			server.Client(),
			llm.APIFormatOpenAIVideo,
			llm.APIFormatOpenAIVideo,
			"video_ok",
		)

		// GET full MP4
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/videos/video_ok/content", nil))
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "video/mp4", w.Header().Get("Content-Type"))
		require.Equal(t, `attachment; filename="video_ok.mp4"`, w.Header().Get("Content-Disposition"))
		require.Equal(t, mp4Payload, w.Body.Bytes())

		// HEAD
		wHead := httptest.NewRecorder()
		router.ServeHTTP(wHead, httptest.NewRequest(http.MethodHead, "/v1/videos/video_ok/content", nil))
		require.Equal(t, http.StatusOK, wHead.Code)
		require.Equal(t, "video/mp4", wHead.Header().Get("Content-Type"))
		require.Empty(t, wHead.Body.Bytes())

		// Partial range + variant
		reqRange := httptest.NewRequest(http.MethodGet, "/v1/videos/video_ok/content?variant=thumbnail", nil)
		reqRange.Header.Set("Range", "bytes=0-3")
		wRange := httptest.NewRecorder()
		router.ServeHTTP(wRange, reqRange)
		require.Equal(t, http.StatusPartialContent, wRange.Code)
		require.Equal(t, "image/webp", wRange.Header().Get("Content-Type"))
		require.Equal(t, "bytes 0-3/12", wRange.Header().Get("Content-Range"))
		require.Equal(t, []byte("RIFF"), wRange.Body.Bytes())

		// Non-existent task returns 404
		w404 := httptest.NewRecorder()
		router.ServeHTTP(w404, httptest.NewRequest(http.MethodGet, "/v1/videos/video_missing/content", nil))
		require.Equal(t, http.StatusNotFound, w404.Code)
	})

	t.Run("preserves upstream error status and JSON body", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"detail":"Video job is 'in_progress', not completed"}`))
		}))
		t.Cleanup(server.Close)

		router := setupOpenAIVideoContentTest(
			t,
			channel.TypeOpenai,
			server.URL+"/v1",
			server.Client(),
			llm.APIFormatOpenAIVideo,
			llm.APIFormatOpenAIVideo,
			"video_pending",
		)

		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/videos/video_pending/content", nil))
		require.Equal(t, http.StatusConflict, w.Code)
		require.JSONEq(t, `{"detail":"Video job is 'in_progress', not completed"}`, w.Body.String())
	})

	t.Run("preserves Content-Range header on 416 Range Not Satisfiable", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Range", "bytes */1024")
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid range"}}`))
		}))
		t.Cleanup(server.Close)

		router := setupOpenAIVideoContentTest(
			t,
			channel.TypeOpenai,
			server.URL+"/v1",
			server.Client(),
			llm.APIFormatOpenAIVideo,
			llm.APIFormatOpenAIVideo,
			"video_416",
		)

		req := httptest.NewRequest(http.MethodGet, "/v1/videos/video_416/content", nil)
		req.Header.Set("Range", "bytes=2048-")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusRequestedRangeNotSatisfiable, w.Code)
		require.Equal(t, "bytes */1024", w.Header().Get("Content-Range"))
		require.Equal(t, "bytes", w.Header().Get("Accept-Ranges"))
	})

	t.Run("aborts downstream transfer on mid-stream upstream failure", func(t *testing.T) {
		chunk := strings.Repeat("a", 8192)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hj, ok := w.(http.Hijacker)
			require.True(t, ok)
			conn, rw, err := hj.Hijack()
			require.NoError(t, err)
			_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: video/mp4\r\nTransfer-Encoding: chunked\r\n\r\n2000\r\n" + chunk + "\r\n")
			_ = rw.Flush()
			_ = conn.Close()
		}))
		t.Cleanup(upstream.Close)

		router := setupOpenAIVideoContentTest(
			t,
			channel.TypeOpenai,
			upstream.URL+"/v1",
			upstream.Client(),
			llm.APIFormatOpenAIVideo,
			llm.APIFormatOpenAIVideo,
			"video_truncated",
		)

		frontend := httptest.NewServer(router)
		t.Cleanup(frontend.Close)

		resp, err := frontend.Client().Get(frontend.URL + "/v1/videos/video_truncated/content")
		if err != nil {
			return
		}
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode)

		_, readErr := io.ReadAll(resp.Body)
		require.Error(t, readErr, "truncated upstream chunked stream must fail downstream read")
	})

	t.Run("returns 501 when channel does not support content download", func(t *testing.T) {
		router := setupOpenAIVideoContentTest(
			t,
			channel.TypeDoubao,
			"https://ark.example.invalid/api/v3",
			nil,
			llm.APIFormatSeedanceVideo,
			llm.APIFormatSeedanceVideo,
			"cgt_unsupported",
		)

		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/videos/cgt_unsupported/content", nil))
		require.Equal(t, http.StatusNotImplemented, w.Code)
	})
}
