// 职责: 验证积分续接须同时命中粘性绑定和当前调用者最近一轮的成功记录。
// 关联文件:
//   internal/server/biz/request_channel_binding.go
//   internal/server/biz/request.go

package biz

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

func TestRequestService_HasCompletedChannelBinding(t *testing.T) {
	cache := xcache.Config{Mode: xcache.ModeMemory}
	ctx, client, svc := newRequestStickyTestService(t, cache, cache)
	thread, tr, ch := createRequestStickyScope(t, ctx, client)
	key := client.APIKey.Create().SetKey("owner").SetName("owner").SetProjectID(tr.ProjectID).SaveX(ctx)
	other := client.APIKey.Create().SetKey("other").SetName("other").SetProjectID(tr.ProjectID).SaveX(ctx)
	bound := func(k *ent.APIKey, trace *ent.Trace) context.Context {
		return contexts.WithTrace(contexts.WithAPIKey(contexts.WithProjectID(ctx, tr.ProjectID), k), trace)
	}
	add := func(k *ent.APIKey, status request.Status, when time.Time) *ent.Request {
		t.Helper()
		return client.Request.Create().SetAPIKeyID(k.ID).SetProjectID(tr.ProjectID).SetTraceID(tr.ID).
			SetChannelID(ch.ID).SetModelID("test").SetRequestBody([]byte("{}")).SetStatus(status).
			SetStream(false).SetCreatedAt(when).SaveX(ctx)
	}
	check := func(call context.Context, channelID int, want bool) {
		t.Helper()
		matched, err := svc.HasCompletedChannelBinding(call, channelID)
		require.NoError(t, err)
		require.Equal(t, want, matched)
	}

	// Neither an unexpired selection with a stale row nor a success without
	// a current selection can grant a continuation.
	old := add(key, request.StatusCompleted, time.Now().Add(-31*time.Minute))
	svc.AssignRequestChannel(bound(key, tr), old, ch.ID)
	check(bound(key, tr), ch.ID, false)
	svc.clearPreviousChannelForRequest(bound(key, tr), old)
	now := time.Now()
	first := add(key, request.StatusCompleted, now)
	check(bound(key, tr), ch.ID, false)
	svc.AssignRequestChannel(bound(key, tr), first, ch.ID)
	check(bound(key, tr), ch.ID, true)
	canceled, cancel := context.WithCancel(bound(key, tr))
	cancel()
	matched, err := svc.HasCompletedChannelBinding(canceled, ch.ID)
	require.False(t, matched)
	require.ErrorIs(t, err, context.Canceled)
	coded, ok := xerrors.IsCodedError(err)
	require.True(t, ok)
	require.Equal(t, xerrors.ErrCodeInternalServerError, coded.Code)

	check(bound(other, tr), ch.ID, false)
	check(bound(nil, tr), ch.ID, false)
	check(contexts.WithProjectID(bound(key, tr), tr.ProjectID+1), ch.ID, false)
	svc.setPreviousTraceChannelID(ctx, tr.ID, ch.ID+1)
	check(bound(key, tr), ch.ID+1, false)
	svc.setPreviousTraceChannelID(ctx, tr.ID, ch.ID)

	newTrace := client.Trace.Create().SetProjectID(tr.ProjectID).SetThreadID(thread.ID).SetTraceID("new").SaveX(ctx)
	check(bound(key, newTrace), ch.ID, true)
	check(contexts.WithThread(bound(key, nil), thread), ch.ID, true)
	check(bound(other, newTrace), ch.ID, false)
	check(bound(key, nil), ch.ID, false)

	// Simulate an overlapping request and statuses that leave the ordinary
	// cache intact. Ties in creation time must favor the newest request ID.
	for _, status := range []request.Status{request.StatusProcessing, request.StatusCanceled, request.StatusFailed} {
		add(key, status, now)
		check(bound(key, tr), ch.ID, false)
		check(bound(key, newTrace), ch.ID, false)
	}
	add(other, request.StatusCompleted, now)
	check(bound(key, tr), ch.ID, false)
	check(bound(other, tr), ch.ID, true)
}
