// 职责: 基于数据库租约的 scheduler 选主，保证同一时刻只有一个实例执行全局后台任务。
// 关联文件:
//
//	internal/server/scheduler/scheduler.go
//	internal/server/scheduler/fx_module.go
//	internal/server/scheduler/leader_test.go
//	internal/ent/schema/scheduler_lease.go
//
// 注意事项:
//
//	Start 必须脱离 fx OnStart 的短期 context；IsLeader 依赖本地缓存截止时间。
package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/schedulerlease"
	"github.com/looplj/axonhub/internal/log"
)

const (
	defaultLeaderLeaseTTL = 30 * time.Second
	defaultLeaderRenew    = 10 * time.Second
	defaultLeaderRetry    = 5 * time.Second
)

// DBLeader elects a single scheduler leader using a row in scheduler_leases.
// The row carries an owner, a monotonically increasing epoch and a lease
// deadline. Every scheduler tick checks IsLeader before running; a leader that
// cannot renew its lease stops running tasks immediately.
type DBLeader struct {
	client        *ent.Client
	name          string
	owner         string
	ttl           time.Duration
	renewInterval time.Duration
	retryInterval time.Duration

	mu          sync.RWMutex
	leader      bool
	leaderUntil time.Time
	epoch       int64
	stopped     bool
	cancel      context.CancelFunc
	done        chan struct{}
	stopOnce    sync.Once
}

// NewDBLeader creates a DB-backed leader elector. name is the lease row key,
// owner must be unique per live process.
func NewDBLeader(client *ent.Client, name, owner string, ttl time.Duration) *DBLeader {
	if ttl <= 0 {
		ttl = defaultLeaderLeaseTTL
	}
	return &DBLeader{
		client:        client,
		name:          name,
		owner:         owner,
		ttl:           ttl,
		renewInterval: ttl / 3,
		retryInterval: ttl / 6,
	}
}

// NewOwnerID returns a process-unique owner identifier suitable for storing in
// the lease row. The random suffix prevents two processes on the same host or
// in a restart from being mistaken for the previous lock holder.
func NewOwnerID() string {
	host, _ := os.Hostname()
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%s:%d:%d", host, os.Getpid(), time.Now().UnixNano())
	}
	return fmt.Sprintf("%s:%d:%s", host, os.Getpid(), hex.EncodeToString(b[:]))
}

func (l *DBLeader) Name() string            { return l.name }
func (l *DBLeader) Owner() string           { return l.owner }
func (l *DBLeader) LeaseTTL() time.Duration { return l.ttl }

// IsLeader reports the last known leadership state. It is safe to call from
// any goroutine.
func (l *DBLeader) IsLeader() bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.leader && !l.stopped && time.Now().Before(l.leaderUntil)
}

// Start launches the background acquire/renew loop. Calling Start more than
// once is a no-op.
func (l *DBLeader) Start(ctx context.Context) {
	l.mu.Lock()
	if l.done != nil || l.stopped {
		l.mu.Unlock()
		return
	}
	// The fx OnStart context is cancelled once startup completes. The lease
	// loop must outlive it, so use an independent background context that only
	// Stop cancels.
	runCtx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	l.done = make(chan struct{})
	done := l.done
	l.mu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				log.Error(context.Background(), "scheduler: leader loop panicked", log.Any("panic", r))
			}
		}()
		l.loop(runCtx)
	}()
}

// Stop cancels the acquire/renew loop, best-effort releases the lease and waits
// for the loop to exit. It must not be called before Start.
func (l *DBLeader) Stop(ctx context.Context) {
	l.stopOnce.Do(func() {
		l.mu.Lock()
		l.stopped = true
		l.leader = false
		cancel := l.cancel
		done := l.done
		l.mu.Unlock()

		if cancel != nil {
			cancel()
		}
		if done != nil {
			select {
			case <-done:
			case <-ctx.Done():
			}
		}

		releaseCtx, cancelRelease := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelRelease()
		if err := l.release(releaseCtx); err != nil {
			log.Warn(releaseCtx, "scheduler: failed to release leader lease", log.Cause(err))
		}
	})
}

func (l *DBLeader) loop(ctx context.Context) {
	attempt := func() time.Duration {
		wasLeader := l.IsLeader()
		defer func() {
			if nowLeader := l.IsLeader(); nowLeader != wasLeader {
				l.mu.RLock()
				epoch := l.epoch
				l.mu.RUnlock()
				if nowLeader {
					log.Info(ctx, "scheduler: acquired leadership",
						log.String("name", l.name), log.String("owner", l.owner), log.Int64("epoch", epoch))
				} else {
					log.Info(ctx, "scheduler: lost leadership",
						log.String("name", l.name), log.String("owner", l.owner), log.Int64("epoch", epoch))
				}
			}
		}()
		ok, err := l.tryAcquireOrRenew(ctx)
		if err != nil {
			if ctx.Err() == nil {
				log.Warn(ctx, "scheduler: leader lease error", log.String("name", l.name), log.Cause(err))
			}
			// Do not keep running tasks on an unconfirmed lease.
			l.setLeader(false, 0, time.Time{})
			return l.retryInterval
		}
		if ok {
			return l.renewInterval
		}
		l.setLeader(false, 0, time.Time{})
		return l.retryInterval
	}

	wait := time.Duration(0)
	for {
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		wait = attempt()
	}
}

// tryAcquireOrRenew returns true when this process holds the lease after the
// operation. It uses conditional updates for both renewal and takeover so two
// instances cannot both believe they won the same expired lease.
func (l *DBLeader) tryAcquireOrRenew(ctx context.Context) (bool, error) {
	ctx = authz.WithSystemBypass(ctx, "scheduler-leader-lease")
	now := time.Now().UnixMilli()
	until := now + l.ttl.Milliseconds()

	l.mu.RLock()
	epoch := l.epoch
	l.mu.RUnlock()

	// Renew while we still hold an unexpired lease. The owner+epoch predicate
	// makes a stale process's renewal fail after another process took over.
	if epoch > 0 {
		n, err := l.client.SchedulerLease.Update().
			Where(
				schedulerlease.NameEQ(l.name),
				schedulerlease.OwnerEQ(l.owner),
				schedulerlease.EpochEQ(epoch),
				schedulerlease.LeaseUntilGT(now),
			).
			SetLeaseUntil(until).
			Save(ctx)
		if err != nil {
			return false, err
		}
		if n == 1 {
			l.setLeader(true, epoch, time.UnixMilli(until))
			return true, nil
		}
	}

	// Take over an expired lease. A single conditional UPDATE is atomic on all
	// supported databases; only one contender can see one affected row.
	n, err := l.client.SchedulerLease.Update().
		Where(
			schedulerlease.NameEQ(l.name),
			schedulerlease.LeaseUntilLTE(now),
		).
		SetOwner(l.owner).
		SetLeaseUntil(until).
		AddEpoch(1).
		Save(ctx)
	if err != nil {
		return false, err
	}
	if n == 1 {
		row, err := l.client.SchedulerLease.Query().
			Where(schedulerlease.NameEQ(l.name)).
			Only(ctx)
		if err != nil {
			return false, err
		}
		isLeader := row.Owner == l.owner
		var leaseUntil time.Time
		if isLeader {
			leaseUntil = time.UnixMilli(until)
		}
		l.setLeader(isLeader, row.Epoch, leaseUntil)
		return isLeader, nil
	}

	// No row exists yet. The unique index on name makes the create race-safe;
	// a losing create sees a constraint error and simply remains a follower.
	row, err := l.client.SchedulerLease.Create().
		SetName(l.name).
		SetOwner(l.owner).
		SetEpoch(1).
		SetLeaseUntil(until).
		Save(ctx)
	if err == nil {
		l.setLeader(true, row.Epoch, time.UnixMilli(until))
		return true, nil
	}
	if ent.IsConstraintError(err) {
		l.setLeader(false, 0, time.Time{})
		return false, nil
	}
	return false, err
}

func (l *DBLeader) release(ctx context.Context) error {
	ctx = authz.WithSystemBypass(ctx, "scheduler-leader-release")
	l.mu.RLock()
	epoch := l.epoch
	l.mu.RUnlock()
	if epoch <= 0 {
		return nil
	}
	_, err := l.client.SchedulerLease.Update().
		Where(
			schedulerlease.NameEQ(l.name),
			schedulerlease.OwnerEQ(l.owner),
			schedulerlease.EpochEQ(epoch),
		).
		SetOwner("").
		SetLeaseUntil(0).
		Save(ctx)
	l.setLeader(false, 0, time.Time{})
	return err
}

func (l *DBLeader) setLeader(leader bool, epoch int64, until time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		l.leader = false
		l.leaderUntil = time.Time{}
		return
	}
	if epoch > 0 {
		l.epoch = epoch
	}
	l.leader = leader
	if leader {
		l.leaderUntil = until
	} else {
		l.leaderUntil = time.Time{}
	}
}
