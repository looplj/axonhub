package biz

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xredis"
)

func newRequestStickyTestService(
	t *testing.T,
	systemCacheConfig xcache.Config,
	requestCacheConfig xcache.Config,
) (context.Context, *ent.Client, *RequestService) {
	t.Helper()

	client := enttest.NewEntClient(t, "sqlite3", "file:request_sticky_"+time.Now().Format("20060102150405.000000000")+"?mode=memory&_fk=1")
	t.Cleanup(func() { client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	systemService := NewSystemService(SystemServiceParams{
		CacheConfig: systemCacheConfig,
		Ent:         client,
	})
	channelService := NewChannelServiceForTest(client)
	usageLogService := NewUsageLogService(client, systemService, channelService)
	dataStorageService := NewDataStorageService(DataStorageServiceParams{
		SystemService: systemService,
		CacheConfig:   systemCacheConfig,
		Client:        client,
	})

	return ctx, client, NewRequestService(client, requestCacheConfig, systemService, usageLogService, dataStorageService, NewLiveStreamRegistry())
}

func createRequestStickyScope(t *testing.T, ctx context.Context, client *ent.Client) (*ent.Thread, *ent.Trace, *ent.Channel) {
	t.Helper()

	projectEntity, err := client.Project.Create().
		SetName("request-sticky-project").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	threadEntity, err := client.Thread.Create().
		SetProjectID(projectEntity.ID).
		SetThreadID("request-sticky-thread").
		Save(ctx)
	require.NoError(t, err)

	traceEntity, err := client.Trace.Create().
		SetProjectID(projectEntity.ID).
		SetThreadID(threadEntity.ID).
		SetTraceID("request-sticky-trace").
		Save(ctx)
	require.NoError(t, err)

	channelEntity, err := client.Channel.Create().
		SetName("request-sticky-channel").
		SetType(channel.TypeOpenai).
		SetBaseURL("https://example.com/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"gpt-4"}).
		SetDefaultTestModel("gpt-4").
		SetStatus(channel.StatusEnabled).
		Save(ctx)
	require.NoError(t, err)

	return threadEntity, traceEntity, channelEntity
}

func createStickyRequest(
	t *testing.T,
	ctx context.Context,
	client *ent.Client,
	traceID int,
	channelID int,
	status request.Status,
	createdAt time.Time,
) *ent.Request {
	t.Helper()

	req, err := client.Request.Create().
		SetProjectID(1).
		SetTraceID(traceID).
		SetChannelID(channelID).
		SetModelID("gpt-4").
		SetFormat("openai/chat_completions").
		SetRequestBody([]byte(`{"model":"gpt-4"}`)).
		SetStatus(status).
		SetStream(false).
		SetCreatedAt(createdAt).
		Save(ctx)
	require.NoError(t, err)

	return req
}

func TestRequestService_PreviousChannelIsCachedAtSelection(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	ctx, client, service := newRequestStickyTestService(t, cacheConfig, cacheConfig)
	threadEntity, traceEntity, channelEntity := createRequestStickyScope(t, ctx, client)
	req := createStickyRequest(t, ctx, client, traceEntity.ID, channelEntity.ID, request.StatusProcessing, time.Now())

	service.AssignRequestChannel(ctx, req, channelEntity.ID)

	channelID, err := service.GetPreviousChannelID(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Equal(t, channelEntity.ID, channelID)

	channelID, err = service.GetPreviousChannelIDByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Equal(t, channelEntity.ID, channelID)
}

func TestRequestService_PreviousChannelCacheMissDoesNotQueryHistoricalRequests(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	ctx, client, service := newRequestStickyTestService(t, cacheConfig, cacheConfig)
	threadEntity, traceEntity, channelEntity := createRequestStickyScope(t, ctx, client)
	createStickyRequest(t, ctx, client, traceEntity.ID, channelEntity.ID, request.StatusProcessing, time.Now())

	channelID, err := service.GetPreviousChannelID(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Zero(t, channelID)

	channelID, err = service.GetPreviousChannelIDByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Zero(t, channelID)
}

func TestRequestService_PreviousChannelUsesRedisCache(t *testing.T) {
	mr := miniredis.RunT(t)
	systemCacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	requestCacheConfig := xcache.Config{
		Mode: xcache.ModeRedis,
		Redis: xredis.Config{
			Addr: mr.Addr(),
		},
	}
	ctx, client, service := newRequestStickyTestService(t, systemCacheConfig, requestCacheConfig)
	threadEntity, traceEntity, channelEntity := createRequestStickyScope(t, ctx, client)
	req := createStickyRequest(t, ctx, client, traceEntity.ID, channelEntity.ID, request.StatusProcessing, time.Now())

	service.AssignRequestChannel(ctx, req, channelEntity.ID)
	traceKeySuffix := buildPreviousTraceChannelCacheKey(traceEntity.ID)
	threadKeySuffix := buildPreviousThreadChannelCacheKey(threadEntity.ID)
	var traceKey, threadKey string
	for _, key := range mr.Keys() {
		switch {
		case strings.HasSuffix(key, traceKeySuffix):
			traceKey = key
		case strings.HasSuffix(key, threadKeySuffix):
			threadKey = key
		}
	}
	require.NotEmpty(t, traceKey)
	require.NotEmpty(t, threadKey)
	require.Equal(t, 30*time.Minute, mr.TTL(traceKey))
	require.Equal(t, 30*time.Minute, mr.TTL(threadKey))

	channelID, err := service.GetPreviousChannelID(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Equal(t, channelEntity.ID, channelID)
}

func TestRequestService_PreviousChannelCacheClearedOnRequestFailed(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	ctx, client, service := newRequestStickyTestService(t, cacheConfig, cacheConfig)
	threadEntity, traceEntity, channelEntity := createRequestStickyScope(t, ctx, client)
	req := createStickyRequest(t, ctx, client, traceEntity.ID, channelEntity.ID, request.StatusProcessing, time.Now())

	service.AssignRequestChannel(ctx, req, channelEntity.ID)

	// Verify it is cached
	channelID, err := service.GetPreviousChannelID(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Equal(t, channelEntity.ID, channelID)

	channelID, err = service.GetPreviousChannelIDByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Equal(t, channelEntity.ID, channelID)

	// When request is marked failed via UpdateRequestStatusFromError, previous channel cache should be cleared
	require.NoError(t, service.UpdateRequestStatusFromError(ctx, req, errors.New("upstream failed"), nil))

	channelID, err = service.GetPreviousChannelID(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Zero(t, channelID)

	channelID, err = service.GetPreviousChannelIDByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Zero(t, channelID)
}

func TestRequestService_PreviousChannelCacheClearedOnUpdateRequestFinalizedFailed(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	ctx, client, service := newRequestStickyTestService(t, cacheConfig, cacheConfig)
	threadEntity, traceEntity, channelEntity := createRequestStickyScope(t, ctx, client)
	req := createStickyRequest(t, ctx, client, traceEntity.ID, channelEntity.ID, request.StatusProcessing, time.Now())

	service.AssignRequestChannel(ctx, req, channelEntity.ID)

	// Verify it is cached
	channelID, err := service.GetPreviousChannelID(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Equal(t, channelEntity.ID, channelID)

	// When stream completes with StatusFailed via UpdateRequestFinalized (e.g. structured failure event), cache should be cleared
	require.NoError(t, service.UpdateRequestFinalized(ctx, req, request.StatusFailed, "fail-ext", map[string]any{"error": "failed"}, nil, nil))

	channelID, err = service.GetPreviousChannelID(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Zero(t, channelID)

	channelID, err = service.GetPreviousChannelIDByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Zero(t, channelID)
}

func TestRequestService_PreviousChannelCacheNotClearedIfDifferentChannelSelected(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	ctx, client, service := newRequestStickyTestService(t, cacheConfig, cacheConfig)
	threadEntity, traceEntity, channelEntity := createRequestStickyScope(t, ctx, client)
	req := createStickyRequest(t, ctx, client, traceEntity.ID, channelEntity.ID, request.StatusProcessing, time.Now())

	// Simulate that another concurrent/later request in the same thread selected a healthy channel (ID: 999)
	differentChannelID := 999
	service.setPreviousThreadChannelID(ctx, threadEntity.ID, differentChannelID)

	// When older request fails on channelEntity.ID, it should NOT erase the newer healthy channel selection
	require.NoError(t, service.UpdateRequestStatusFromError(ctx, req, errors.New("upstream failed"), nil))

	cachedThreadChannelID, err := service.GetPreviousChannelIDByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Equal(t, differentChannelID, cachedThreadChannelID)
}

func TestRequestService_AssignRequestChannelWithSticky_DisabledChannelPreservesAuditAndExistingAnchor(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	ctx, client, service := newRequestStickyTestService(t, cacheConfig, cacheConfig)
	threadEntity, traceEntity, primaryChannel := createRequestStickyScope(t, ctx, client)

	fallbackChannel, err := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("Fallback Channel").
		SetBaseURL("https://fallback.example.com/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "fallback-key"}).
		SetSupportedModels([]string{"gpt-4"}).
		SetDefaultTestModel("gpt-4").
		SetStatus(channel.StatusEnabled).
		SetSettings(&objects.ChannelSettings{TraceStickyMode: lo.ToPtr(objects.TraceStickyModeDisabled)}).
		Save(ctx)
	require.NoError(t, err)

	// 1. Primary channel writes trace and thread anchors.
	req1 := createStickyRequest(t, ctx, client, traceEntity.ID, 0, request.StatusProcessing, time.Now())
	service.AssignRequestChannelWithSticky(ctx, req1, primaryChannel.ID, true)
	require.Equal(t, primaryChannel.ID, req1.ChannelID)

	// 2. Fallback channel (sticky disabled) records req.ChannelID for audit but does not overwrite anchors.
	req2 := createStickyRequest(t, ctx, client, traceEntity.ID, 0, request.StatusProcessing, time.Now())
	service.AssignRequestChannelWithSticky(ctx, req2, fallbackChannel.ID, false)
	require.Equal(t, fallbackChannel.ID, req2.ChannelID)

	gotTrace, err := service.GetPreviousChannelID(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Equal(t, primaryChannel.ID, gotTrace)

	gotThread, err := service.GetPreviousChannelIDByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Equal(t, primaryChannel.ID, gotThread)

	// 3. Even if the fallback request fails, primary channel's anchors remain intact.
	require.NoError(t, service.UpdateRequestStatusFromError(ctx, req2, errors.New("fallback failed"), nil))

	gotTrace, err = service.GetPreviousChannelID(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Equal(t, primaryChannel.ID, gotTrace)

	gotThread, err = service.GetPreviousChannelIDByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Equal(t, primaryChannel.ID, gotThread)
}

func TestRequestService_RequestScopedTraceStickyDisabledSkipsWriteAndFailureClear(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	ctx, client, service := newRequestStickyTestService(t, cacheConfig, cacheConfig)
	threadEntity, traceEntity, primaryChannel := createRequestStickyScope(t, ctx, client)

	// Establish anchor on primaryChannel.
	req1 := createStickyRequest(t, ctx, client, traceEntity.ID, 0, request.StatusProcessing, time.Now())
	service.AssignRequestChannel(ctx, req1, primaryChannel.ID)

	// Derived request opts out of trace stickiness: records ChannelID, skips anchor write,
	// and does not clear primaryChannel's anchor if the derived request fails on primaryChannel.
	derivedCtx := contexts.WithTraceStickyDisabled(ctx, true)
	derivedReq := createStickyRequest(t, derivedCtx, client, traceEntity.ID, 0, request.StatusProcessing, time.Now())
	service.AssignRequestChannel(derivedCtx, derivedReq, primaryChannel.ID)
	require.Equal(t, primaryChannel.ID, derivedReq.ChannelID)

	require.NoError(t, service.UpdateRequestStatusFromError(derivedCtx, derivedReq, errors.New("derived failed"), nil))

	gotTrace, err := service.GetPreviousChannelID(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Equal(t, primaryChannel.ID, gotTrace)

	gotThread, err := service.GetPreviousChannelIDByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Equal(t, primaryChannel.ID, gotThread)
}
