package biz

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer/doubao"
	"github.com/looplj/axonhub/llm/transformer/openai"
	zenmuxtransformer "github.com/looplj/axonhub/llm/transformer/zenmux"
)

type videoServiceFixture struct {
	client  *ent.Client
	ctx     context.Context
	service *VideoService
	channel *ent.Channel
}

func newVideoServiceFixture(t *testing.T, channelType channel.Type, baseURL string) videoServiceFixture {
	t.Helper()

	client := enttest.NewEntClient(t, "sqlite3", "file:"+strings.ReplaceAll(t.Name(), "/", "_")+"?mode=memory&_fk=0")
	t.Cleanup(func() { client.Close() })
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	channelCreate := client.Channel.Create().
		SetName(t.Name()).
		SetType(channelType).
		SetBaseURL(baseURL).
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"video-model"}).
		SetDefaultTestModel("video-model")
	if isZenmuxChannelType(channelType) {
		channelCreate.SetEndpoints([]objects.ChannelEndpoint{{APIFormat: llm.APIFormatZenmuxVideo.String()}})
	}
	channelEntity, err := channelCreate.Save(ctx)
	require.NoError(t, err)

	channelService := NewChannelServiceForTest(client)
	requestService := &RequestService{AbstractService: &AbstractService{db: client}}

	return videoServiceFixture{
		client:  client,
		ctx:     ctx,
		service: NewVideoService(channelService, requestService),
		channel: channelEntity,
	}
}

func (f videoServiceFixture) createTask(t *testing.T, format, externalID string) *ent.Request {
	return f.createTaskInProject(t, 1, format, externalID)
}

func (f videoServiceFixture) createTaskInProject(t *testing.T, projectID int, format, externalID string) *ent.Request {
	t.Helper()

	task, err := f.client.Request.Create().
		SetProjectID(projectID).
		SetModelID("video-model").
		SetFormat(format).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(request.StatusProcessing).
		SetChannelID(f.channel.ID).
		SetExternalID(externalID).
		Save(f.ctx)
	require.NoError(t, err)

	return task
}

func TestVideoService_ExternalIDLookupRespectsAPIKeyProjectScope(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"task","object":"video","status":"queued"}`))
	}))
	t.Cleanup(server.Close)

	fixture := newVideoServiceFixture(t, channel.TypeZenmux, server.URL)
	fixture.service.ChannelService.httpClient = httpclient.NewHttpClientWithClient(server.Client())
	fixture.service.RequestService.SystemService = NewSystemService(SystemServiceParams{Ent: fixture.client, CacheConfig: xcache.Config{Mode: xcache.ModeMemory}})
	projectOneTask := fixture.createTaskInProject(t, 1, llm.APIFormatOpenAIVideo.String(), "project-one-task")
	projectTwoTask := fixture.createTaskInProject(t, 2, llm.APIFormatOpenAIVideo.String(), "project-two-task")
	fixture.createExecution(t, projectOneTask, llm.APIFormatZenmuxVideo.String(), "project-one-task")
	fixture.createExecution(t, projectTwoTask, llm.APIFormatZenmuxVideo.String(), "project-two-task")

	keyOne, err := fixture.client.APIKey.Create().
		SetName("project-one-key").
		SetKey("project-one-secret").
		SetType(apikey.TypeServiceAccount).
		SetProjectID(1).
		SetScopes([]string{string(scopes.ScopeWriteRequests)}).
		Save(fixture.ctx)
	require.NoError(t, err)
	keyTwo, err := fixture.client.APIKey.Create().
		SetName("project-two-key").
		SetKey("project-two-secret").
		SetType(apikey.TypeServiceAccount).
		SetProjectID(2).
		SetScopes([]string{string(scopes.ScopeWriteRequests)}).
		Save(fixture.ctx)
	require.NoError(t, err)

	projectOneCtx := contexts.WithAPIKey(contexts.WithProjectID(fixture.ctx, 1), keyOne)
	projectTwoCtx := contexts.WithAPIKey(contexts.WithProjectID(fixture.ctx, 2), keyTwo)

	_, err = fixture.service.GetTaskByExternalID(projectOneCtx, "project-one-task")
	require.NoError(t, err)

	_, err = fixture.service.GetTaskByExternalID(projectTwoCtx, "project-two-task")
	require.NoError(t, err)

	_, err = fixture.service.GetTaskByExternalID(projectOneCtx, "project-two-task")
	require.Error(t, err)
	_, err = fixture.service.GetTaskByExternalID(projectTwoCtx, "project-one-task")
	require.Error(t, err)
	require.Error(t, fixture.service.DeleteTaskByExternalID(projectOneCtx, "project-two-task"))
	require.Error(t, fixture.service.DeleteTaskByExternalID(projectTwoCtx, "project-one-task"))
}

func TestVideoService_InteractionsConversationIsNotVideoTask(t *testing.T) {
	fixture := newVideoServiceFixture(t, channel.TypeZenmux, "https://example.invalid")
	task := fixture.createTask(t, llm.APIFormatGeminiInteractions.String(), "conversation-id")
	_, err := fixture.client.Request.UpdateOneID(task.ID).SetResponseBody(objects.JSONRawMessage(`{"object":"interaction","status":"completed"}`)).Save(fixture.ctx)
	require.NoError(t, err)
	ctx := contexts.WithProjectID(fixture.ctx, 1)
	_, err = fixture.service.GetTaskByExternalID(ctx, task.ExternalID)
	require.True(t, ent.IsNotFound(err), "conversation IDs must never be polled as video tasks: %v", err)
	err = fixture.service.DeleteTaskByExternalID(ctx, task.ExternalID)
	require.True(t, ent.IsNotFound(err), "conversation IDs must never delete provider state: %v", err)
}

func TestVideoService_InteractionsTaskWithoutBodyRetention(t *testing.T) {
	fixture := newVideoServiceFixture(t, channel.TypeZenmux, "https://example.invalid")
	format := llm.APIFormatGeminiInteractions.String()
	task := fixture.createTask(t, format, VideoTaskExternalID(format, "provider-id"))
	fixture.createExecution(t, task, llm.APIFormatZenmuxVideo.String(), "provider-id")
	loaded, _, _, err := fixture.service.loadTask(fixture.ctx, task.ID)
	require.NoError(t, err)
	require.Equal(t, "provider-id", videoProviderID(loaded))
}

func TestInteractionsVideoCredentialSelection(t *testing.T) {
	index, suffix := 2, "beta"
	exec := &ent.RequestExecution{ChannelAPIKeyIndex: &index, ChannelAPIKeySuffix: &suffix}
	ref, err := interactionTaskCredential([]string{"key-alpha", "key-beta"}, exec)
	require.NoError(t, err)
	require.Equal(t, "key-beta", ref)
	_, err = interactionTaskCredential([]string{"key-beta", "key-alpha"}, exec)
	require.Error(t, err)
	exec.ChannelAPIKeyIndex = nil
	_, err = interactionTaskCredential([]string{"key-alpha", "key-beta"}, exec)
	require.Error(t, err)
	ref, err = interactionTaskCredential([]string{"key-beta"}, exec)
	require.NoError(t, err)
	require.Equal(t, "key-beta", ref)
}

func (f videoServiceFixture) createExecution(t *testing.T, task *ent.Request, format, externalID string) {
	t.Helper()

	_, err := f.client.RequestExecution.Create().
		SetRequestID(task.ID).
		SetChannelID(f.channel.ID).
		SetModelID("video-model").
		SetFormat(format).
		SetExternalID(externalID).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		SetStatus(requestexecution.StatusCompleted).
		Save(f.ctx)
	require.NoError(t, err)
}

func TestVideoService_LoadTask_UsesLatestAssociatedExecutionFormatAcrossRetries(t *testing.T) {
	fixture := newVideoServiceFixture(t, channel.TypeZenmux, "https://zenmux.example.invalid/api/v1")
	task := fixture.createTask(t, llm.APIFormatOpenAIVideo.String(), "native-task")
	fixture.createExecution(t, task, llm.APIFormatOpenAIVideo.String(), "openai-task")
	fixture.createExecution(t, task, llm.APIFormatZenmuxVideo.String(), "native-task")

	loaded, _, outbound, err := fixture.service.loadTask(fixture.ctx, task.ID)

	require.NoError(t, err)
	require.Equal(t, llm.APIFormatOpenAIVideo.String(), loaded.Format, "public request format remains storage-compatible")
	require.IsType(t, &zenmuxtransformer.OutboundTransformer{}, outbound)
}

func TestVideoService_LoadTask_SkipsNewerExecutionWithoutProviderTaskAssociation(t *testing.T) {
	fixture := newVideoServiceFixture(t, channel.TypeZenmux, "https://zenmux.example.invalid/api/v1")
	task := fixture.createTask(t, llm.APIFormatOpenAIVideo.String(), "native-task")
	fixture.createExecution(t, task, llm.APIFormatZenmuxVideo.String(), "native-task")
	fixture.createExecution(t, task, llm.APIFormatOpenAIVideo.String(), "")

	_, _, outbound, err := fixture.service.loadTask(fixture.ctx, task.ID)

	require.NoError(t, err)
	require.IsType(t, &zenmuxtransformer.OutboundTransformer{}, outbound)
}

func TestVideoService_LoadTask_UsesPersistedOpenAIVideoFormatOnZenMuxChannel(t *testing.T) {
	fixture := newVideoServiceFixture(t, channel.TypeZenmux, "https://zenmux.example.invalid/api/v1")
	task := fixture.createTask(t, llm.APIFormatOpenAIVideo.String(), "openai-task")
	fixture.createExecution(t, task, llm.APIFormatZenmuxVideo.String(), "old-native-task")
	fixture.createExecution(t, task, llm.APIFormatOpenAIVideo.String(), "openai-task")

	_, _, outbound, err := fixture.service.loadTask(fixture.ctx, task.ID)

	require.NoError(t, err)
	require.IsType(t, &openai.OutboundTransformer{}, outbound)
}

func TestVideoService_LoadTask_RejectsAssociatedNonVideoExecutionFormat(t *testing.T) {
	fixture := newVideoServiceFixture(t, channel.TypeZenmux, "https://zenmux.example.invalid/api/v1")
	task := fixture.createTask(t, llm.APIFormatOpenAIVideo.String(), "native-task")
	fixture.createExecution(t, task, llm.APIFormatOpenAIChatCompletion.String(), "native-task")

	_, _, _, err := fixture.service.loadTask(fixture.ctx, task.ID)

	require.ErrorIs(t, err, ErrInternal)
	require.ErrorContains(t, err, "does not support video task operations")
}

func TestVideoService_LoadTask_UsesLegacyChannelFallbackWithoutPersistedExecutionFormat(t *testing.T) {
	tests := []struct {
		name          string
		channelType   channel.Type
		requestFormat llm.APIFormat
		wantOutbound  any
	}{
		{name: "ZenMux legacy OpenAI video", channelType: channel.TypeZenmux, requestFormat: llm.APIFormatOpenAIVideo, wantOutbound: &openai.OutboundTransformer{}},
		{name: "Doubao legacy Seedance video", channelType: channel.TypeDoubao, requestFormat: llm.APIFormatSeedanceVideo, wantOutbound: &doubao.OutboundTransformer{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newVideoServiceFixture(t, tt.channelType, "https://video.example.invalid")
			task := fixture.createTask(t, tt.requestFormat.String(), "legacy-task")
			fixture.createExecution(t, task, "", "legacy-task")

			_, _, outbound, err := fixture.service.loadTask(fixture.ctx, task.ID)

			require.NoError(t, err)
			require.IsType(t, tt.wantOutbound, outbound)
		})
	}
}

func TestVideoService_DeleteTask_CancelsZenMuxTaskLocallyWithoutUpstreamDelete(t *testing.T) {
	var upstreamCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	fixture := newVideoServiceFixture(t, channel.TypeZenmux, server.URL)
	fixture.service.ChannelService.httpClient = httpclient.NewHttpClientWithClient(server.Client())
	task := fixture.createTask(t, llm.APIFormatOpenAIVideo.String(), "native-task")
	fixture.createExecution(t, task, llm.APIFormatZenmuxVideo.String(), "native-task")

	err := fixture.service.DeleteTask(fixture.ctx, task.ID)

	require.NoError(t, err)
	require.Zero(t, upstreamCalls.Load())

	updated, err := fixture.client.Request.Get(fixture.ctx, task.ID)
	require.NoError(t, err)
	require.Equal(t, request.StatusCanceled, updated.Status)
}

func TestVideoService_DeleteTask_PreservesZenMuxHoldUntilCompletion(t *testing.T) {
	fixture := newVideoServiceFixture(t, channel.TypeZenmux, "https://example.invalid")
	task := fixture.client.Request.Create().SetProjectID(1).SetModelID("video-model").SetFormat(llm.APIFormatOpenAIVideo.String()).SetRequestBody(objects.JSONRawMessage("{}")).SetStatus(request.StatusProcessing).SetChannelID(fixture.channel.ID).SetExternalID("native-task").SetCreatedAt(time.Now().UTC().Add(-3 * time.Hour)).SaveX(fixture.ctx)
	fixture.createExecution(t, task, llm.APIFormatZenmuxVideo.String(), "native-task")
	org := fixture.client.Organization.Create().SetName("video").SetBalance(10).SetHeldBalance(5).SaveX(fixture.ctx)
	fixture.client.OrganizationReservation.Create().SetReservationID(fmt.Sprintf("gateway:request:%d", task.ID)).SetOrganizationID(org.ID).SetProjectID(task.ProjectID).SetMemberID(1).SetModel("video").SetAmount(5).SaveX(fixture.ctx)
	fixture.service.RequestService.SetOrganizationService(NewOrganizationService(fixture.client, nil))

	require.ErrorIs(t, fixture.service.DeleteTask(fixture.ctx, task.ID), zenmuxtransformer.ErrVideoTaskDeleteUnsupported)
	svc := fixture.service.RequestService
	require.NoError(t, svc.ClearStaleProcessingOnStartup(fixture.ctx))
	require.Equal(t, request.StatusProcessing, fixture.client.Request.GetX(fixture.ctx, task.ID).Status)
	require.Equal(t, int64(5), fixture.client.Organization.GetX(fixture.ctx, org.ID).HeldBalance)
	require.NoError(t, svc.UpdateRequestStatus(fixture.ctx, task.ID, mapVideoStatusToRequestStatus("succeeded")))
	wallet := fixture.client.Organization.GetX(fixture.ctx, org.ID)
	require.Zero(t, wallet.HeldBalance)
	require.Equal(t, int64(5), wallet.Balance)
	require.Equal(t, request.StatusCanceled, mapVideoStatusToRequestStatus("cancelled"))
}

func TestVideoService_GetContentByExternalID(t *testing.T) {
	mp4Bytes := []byte("\x00\x00\x00\x18ftypmp42video-payload")

	t.Run("streams content, forwards safe headers, and enforces project isolation", func(t *testing.T) {
		var gotMethod, gotPath, gotQuery, gotAuth, gotRange, gotCookie string

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotQuery = r.URL.RawQuery
			gotAuth = r.Header.Get("Authorization")
			gotRange = r.Header.Get("Range")
			gotCookie = r.Header.Get("Cookie")
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Disposition", `attachment; filename="video_abc.mp4"`)
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(mp4Bytes)
			}
		}))
		t.Cleanup(server.Close)

		fixture := newVideoServiceFixture(t, channel.TypeOpenai, server.URL+"/v1")
		fixture.service.ChannelService.httpClient = httpclient.NewHttpClientWithClient(server.Client())
		task := fixture.createTaskInProject(t, 1, llm.APIFormatOpenAIVideo.String(), "video_abc")
		fixture.createExecution(t, task, llm.APIFormatOpenAIVideo.String(), "video_abc")

		ctxProject1 := contexts.WithProjectID(fixture.ctx, 1)
		ctxProject2 := contexts.WithProjectID(fixture.ctx, 2)

		resp, err := fixture.service.GetContentByExternalID(ctxProject1, "video_abc", VideoContentOptions{
			Method:  http.MethodGet,
			Variant: "video",
			Headers: http.Header{
				"Range":  []string{"bytes=0-10"},
				"Cookie": []string{"secret=1"},
			},
		})
		require.NoError(t, err)
		body, readErr := io.ReadAll(resp.Body)
		require.NoError(t, resp.Body.Close())
		require.NoError(t, readErr)

		require.Equal(t, http.MethodGet, gotMethod)
		require.Equal(t, "/v1/videos/video_abc/content", gotPath)
		require.Equal(t, "variant=video", gotQuery)
		require.Equal(t, "Bearer test-key", gotAuth)
		require.Equal(t, "bytes=0-10", gotRange)
		require.Empty(t, gotCookie, "sensitive client headers must not be forwarded to upstream")
		require.Equal(t, mp4Bytes, body)

		// HEAD request preserves method
		headResp, err := fixture.service.GetContentByExternalID(ctxProject1, "video_abc", VideoContentOptions{
			Method: http.MethodHead,
		})
		require.NoError(t, err)
		require.NoError(t, headResp.Body.Close())
		require.Equal(t, http.MethodHead, gotMethod)

		// Cross-project access must fail with NotFound
		crossResp, err := fixture.service.GetContentByExternalID(ctxProject2, "video_abc", VideoContentOptions{})
		if crossResp != nil {
			_ = crossResp.Body.Close()
		}
		require.True(t, ent.IsNotFound(err))
	})

	t.Run("returns ErrVideoContentUnsupported for channels without content endpoint", func(t *testing.T) {
		fixture := newVideoServiceFixture(t, channel.TypeDoubao, "https://ark.example.invalid/api/v3")
		task := fixture.createTaskInProject(t, 1, llm.APIFormatSeedanceVideo.String(), "cgt_123")
		fixture.createExecution(t, task, llm.APIFormatSeedanceVideo.String(), "cgt_123")

		ctx := contexts.WithProjectID(fixture.ctx, 1)
		unsupResp, err := fixture.service.GetContentByExternalID(ctx, "cgt_123", VideoContentOptions{})
		if unsupResp != nil {
			_ = unsupResp.Body.Close()
		}
		require.ErrorIs(t, err, ErrVideoContentUnsupported)
	})
}
