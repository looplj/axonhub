package scheduler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"github.com/stretchr/testify/require"
	"github.com/zhenzou/executors"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/schedulerlease"
)

func TestDBLeader_AcquiresRenewsAndFencesStaleHolder(t *testing.T) {
	client := enttest.Open(t, dialect.SQLite, "file:scheduler-leader-test?mode=memory&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	leader1 := NewDBLeader(client, "scheduler", "owner-1", time.Second)
	leader2 := NewDBLeader(client, "scheduler", "owner-2", time.Second)

	ok, err := leader1.tryAcquireOrRenew(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, leader1.IsLeader())

	row := client.SchedulerLease.Query().Where(schedulerlease.NameEQ("scheduler")).OnlyX(ctx)
	require.Equal(t, "owner-1", row.Owner)
	require.EqualValues(t, 1, row.Epoch)

	// Renewal keeps the epoch and the leader.
	ok, err = leader1.tryAcquireOrRenew(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	row = client.SchedulerLease.Query().Where(schedulerlease.NameEQ("scheduler")).OnlyX(ctx)
	require.EqualValues(t, 1, row.Epoch)

	// A second live owner cannot take an unexpired lease.
	ok, err = leader2.tryAcquireOrRenew(ctx)
	require.NoError(t, err)
	require.False(t, ok)
	require.False(t, leader2.IsLeader())

	// Expire the lease; the second owner takes over with a new epoch.
	client.SchedulerLease.Update().
		Where(schedulerlease.NameEQ("scheduler")).
		SetLeaseUntil(1).
		SaveX(ctx)
	ok, err = leader2.tryAcquireOrRenew(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	row = client.SchedulerLease.Query().Where(schedulerlease.NameEQ("scheduler")).OnlyX(ctx)
	require.Equal(t, "owner-2", row.Owner)
	require.EqualValues(t, 2, row.Epoch)

	// The stale holder's renewal/acquire must not succeed after takeover.
	ok, err = leader1.tryAcquireOrRenew(ctx)
	require.NoError(t, err)
	require.False(t, ok)

	// Once the locally recorded deadline passes, leadership is dropped even
	// before the next renewal attempt (e.g. after a long process pause).
	leader2.mu.Lock()
	leader2.leaderUntil = time.Now().Add(-time.Second)
	leader2.mu.Unlock()
	require.False(t, leader2.IsLeader())
}

func TestScheduler_IsLeaderDefaultsToTrueAndFollowsLeader(t *testing.T) {
	require.True(t, New(nil).IsLeader())

	leader := NewDBLeader(nil, "scheduler", "owner-1", time.Second)
	scheduler := New(nil)
	scheduler.SetLeader(leader)
	require.False(t, scheduler.IsLeader())

	leader.mu.Lock()
	leader.leader = true
	leader.leaderUntil = time.Now().Add(time.Minute)
	leader.mu.Unlock()
	require.True(t, scheduler.IsLeader())
}

func TestScheduler_SkipsTasksWithoutLeadership(t *testing.T) {
	ctx := context.Background()
	exec := executors.NewPoolScheduleExecutor()
	t.Cleanup(func() { _ = exec.Shutdown(ctx) })

	scheduler := New(exec)
	leader := NewDBLeader(nil, "scheduler", "owner-1", time.Hour)
	scheduler.SetLeader(leader)

	var runs atomic.Int32
	require.NoError(t, scheduler.Register(ctx, TaskSpec{Name: "leader-gated", FixRate: 20 * time.Millisecond}, func(context.Context) {
		runs.Add(1)
	}))

	time.Sleep(120 * time.Millisecond)
	require.Zero(t, runs.Load())

	leader.mu.Lock()
	leader.leader = true
	leader.leaderUntil = time.Now().Add(time.Minute)
	leader.mu.Unlock()
	require.Eventually(t, func() bool { return runs.Load() > 0 }, 2*time.Second, 20*time.Millisecond)
}
