package biz

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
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

	service.AssignRequestChannel(ctx, req, channelEntity.ID, "upstream-model")

	channelID, upstreamModelID, err := service.GetPreviousRouting(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Equal(t, channelEntity.ID, channelID)
	require.Equal(t, "upstream-model", upstreamModelID)

	channelID, upstreamModelID, err = service.GetPreviousRoutingByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Equal(t, channelEntity.ID, channelID)
	require.Equal(t, "upstream-model", upstreamModelID)
}

func TestRequestService_PreviousChannelCacheMissDoesNotQueryHistoricalRequests(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	ctx, client, service := newRequestStickyTestService(t, cacheConfig, cacheConfig)
	threadEntity, traceEntity, channelEntity := createRequestStickyScope(t, ctx, client)
	createStickyRequest(t, ctx, client, traceEntity.ID, channelEntity.ID, request.StatusProcessing, time.Now())

	channelID, upstreamModelID, err := service.GetPreviousRouting(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Zero(t, channelID)
	require.Empty(t, upstreamModelID)

	channelID, upstreamModelID, err = service.GetPreviousRoutingByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Zero(t, channelID)
	require.Empty(t, upstreamModelID)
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

	service.AssignRequestChannel(ctx, req, channelEntity.ID, "upstream-model")
	// 缓存键带类型前缀(NewRedisStoreWithDefaultPrefix),按后缀解析真实键再断言。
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

	channelID, upstreamModelID, err := service.GetPreviousRouting(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Equal(t, channelEntity.ID, channelID)
	require.Equal(t, "upstream-model", upstreamModelID)
}

func TestRequestService_PreviousChannelCacheClearedOnRequestFailed(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	ctx, client, service := newRequestStickyTestService(t, cacheConfig, cacheConfig)
	threadEntity, traceEntity, channelEntity := createRequestStickyScope(t, ctx, client)
	req := createStickyRequest(t, ctx, client, traceEntity.ID, channelEntity.ID, request.StatusProcessing, time.Now())

	service.AssignRequestChannel(ctx, req, channelEntity.ID, "")

	// Verify it is cached
	channelID, _, err := service.GetPreviousRouting(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Equal(t, channelEntity.ID, channelID)

	channelID, _, err = service.GetPreviousRoutingByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Equal(t, channelEntity.ID, channelID)

	// When request is marked failed via UpdateRequestStatusFromError, previous channel cache should be cleared
	require.NoError(t, service.UpdateRequestStatusFromError(ctx, req, errors.New("upstream failed"), nil))

	channelID, _, err = service.GetPreviousRouting(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Zero(t, channelID)

	channelID, _, err = service.GetPreviousRoutingByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Zero(t, channelID)
}

func TestRequestService_PreviousChannelCacheClearedOnUpdateRequestFinalizedFailed(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	ctx, client, service := newRequestStickyTestService(t, cacheConfig, cacheConfig)
	threadEntity, traceEntity, channelEntity := createRequestStickyScope(t, ctx, client)
	req := createStickyRequest(t, ctx, client, traceEntity.ID, channelEntity.ID, request.StatusProcessing, time.Now())

	service.AssignRequestChannel(ctx, req, channelEntity.ID, "")

	// Verify it is cached
	channelID, _, err := service.GetPreviousRouting(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Equal(t, channelEntity.ID, channelID)

	// When stream completes with StatusFailed via UpdateRequestFinalized (e.g. structured failure event), cache should be cleared
	require.NoError(t, service.UpdateRequestFinalized(ctx, req, request.StatusFailed, "fail-ext", map[string]any{"error": "failed"}, nil, nil))

	channelID, _, err = service.GetPreviousRouting(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Zero(t, channelID)

	channelID, _, err = service.GetPreviousRoutingByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Zero(t, channelID)
}

func TestRequestService_PreviousRoutingIgnoresLegacyIntegerEntries(t *testing.T) {
	// A previous release cached bare channel ID integers under the v1 keys.
	// The routing entry (channel plus upstream model) must live under its own
	// key so neither release can read or overwrite the other's format during
	// an upgrade or a rollback.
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

	legacyTraceKey := fmt.Sprintf("axonhub:routing:previous-channel:v1:trace:%d", traceEntity.ID)
	legacyThreadKey := fmt.Sprintf("axonhub:routing:previous-channel:v1:thread:%d", threadEntity.ID)
	mr.Set(legacyTraceKey, "42")
	mr.Set(legacyThreadKey, "42")

	service.AssignRequestChannel(ctx, req, channelEntity.ID, "upstream-model")

	// The new entry is readable under its own key.
	channelID, upstreamModelID, err := service.GetPreviousRouting(ctx, traceEntity.ID)
	require.NoError(t, err)
	require.Equal(t, channelEntity.ID, channelID)
	require.Equal(t, "upstream-model", upstreamModelID)

	// The legacy entries are left exactly as the previous release wrote them.
	legacyTrace, err := mr.Get(legacyTraceKey)
	require.NoError(t, err)
	require.Equal(t, "42", legacyTrace)
	legacyThread, err := mr.Get(legacyThreadKey)
	require.NoError(t, err)
	require.Equal(t, "42", legacyThread)

	// Clearing the routing on failure never touches the legacy entries either.
	require.NoError(t, service.UpdateRequestStatusFromError(ctx, req, errors.New("upstream failed"), nil))
	legacyTrace, err = mr.Get(legacyTraceKey)
	require.NoError(t, err)
	require.Equal(t, "42", legacyTrace)
	legacyThread, err = mr.Get(legacyThreadKey)
	require.NoError(t, err)
	require.Equal(t, "42", legacyThread)
}

func TestRequestService_PreviousChannelCacheNotClearedIfDifferentChannelSelected(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}
	ctx, client, service := newRequestStickyTestService(t, cacheConfig, cacheConfig)
	threadEntity, traceEntity, channelEntity := createRequestStickyScope(t, ctx, client)
	req := createStickyRequest(t, ctx, client, traceEntity.ID, channelEntity.ID, request.StatusProcessing, time.Now())

	// Simulate that another concurrent/later request in the same thread selected a healthy channel (ID: 999)
	differentChannelID := 999
	service.setPreviousThreadRouting(ctx, threadEntity.ID, previousRoutingEntry{ChannelID: differentChannelID})

	// When older request fails on channelEntity.ID, it should NOT erase the newer healthy channel selection
	require.NoError(t, service.UpdateRequestStatusFromError(ctx, req, errors.New("upstream failed"), nil))

	cachedThreadChannelID, _, err := service.GetPreviousRoutingByThread(ctx, threadEntity.ID)
	require.NoError(t, err)
	require.Equal(t, differentChannelID, cachedThreadChannelID)
}
