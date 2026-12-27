package orchestrator

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestNewChannelRequestTracker(t *testing.T) {
	tracker := NewChannelRequestTracker()
	assert.NotNil(t, tracker)
	assert.NotNil(t, tracker.counters)
}

func TestChannelRequestTracker_TryAcquireRequestIncrementsCount(t *testing.T) {
	tracker := NewChannelRequestTracker()

	assert.True(t, tracker.TryAcquireRequest(1, 10))
	assert.True(t, tracker.TryAcquireRequest(1, 10))
	assert.True(t, tracker.TryAcquireRequest(1, 10))

	assert.Equal(t, int64(3), tracker.GetRequestCount(1))
}

func TestChannelRequestTracker_TryAcquireRequestRejectsWhenLimitReached(t *testing.T) {
	tracker := NewChannelRequestTracker()

	assert.True(t, tracker.TryAcquireRequest(1, 2))
	assert.True(t, tracker.TryAcquireRequest(1, 2))
	assert.False(t, tracker.TryAcquireRequest(1, 2))

	assert.Equal(t, int64(2), tracker.GetRequestCount(1))
}

func TestChannelRequestTracker_AddTokens(t *testing.T) {
	tracker := NewChannelRequestTracker()

	tracker.AddTokens(1, 100)
	tracker.AddTokens(1, 200)

	assert.Equal(t, int64(300), tracker.GetTokenCount(1))
}

func TestChannelRequestTracker_AddTokens_IgnoresNonPositive(t *testing.T) {
	tracker := NewChannelRequestTracker()

	tracker.AddTokens(1, 0)
	tracker.AddTokens(1, -10)

	assert.Equal(t, int64(0), tracker.GetTokenCount(1))
}

func TestChannelRequestTracker_GetRequestCount_UnknownChannel(t *testing.T) {
	tracker := NewChannelRequestTracker()
	assert.Equal(t, int64(0), tracker.GetRequestCount(999))
}

func TestChannelRequestTracker_GetTokenCount_UnknownChannel(t *testing.T) {
	tracker := NewChannelRequestTracker()
	assert.Equal(t, int64(0), tracker.GetTokenCount(999))
}

func TestChannelRequestTracker_MultipleChannels(t *testing.T) {
	tracker := NewChannelRequestTracker()

	assert.True(t, tracker.TryAcquireRequest(1, 10))
	assert.True(t, tracker.TryAcquireRequest(1, 10))
	assert.True(t, tracker.TryAcquireRequest(2, 10))
	tracker.AddTokens(1, 100)
	tracker.AddTokens(2, 500)

	assert.Equal(t, int64(2), tracker.GetRequestCount(1))
	assert.Equal(t, int64(1), tracker.GetRequestCount(2))
	assert.Equal(t, int64(100), tracker.GetTokenCount(1))
	assert.Equal(t, int64(500), tracker.GetTokenCount(2))
}

func TestChannelRequestTracker_WindowReset(t *testing.T) {
	tracker := NewChannelRequestTracker()

	// Manually insert a window that belongs to a past minute
	tracker.mu.Lock()
	tracker.counters[1] = &rateLimitWindow{
		requests:    10,
		tokens:      500,
		windowStart: time.Now().Truncate(time.Minute).Add(-time.Minute),
	}
	tracker.mu.Unlock()

	// Reads should return 0 because the window is expired
	assert.Equal(t, int64(0), tracker.GetRequestCount(1))
	assert.Equal(t, int64(0), tracker.GetTokenCount(1))

	// Writes should create a new window
	assert.True(t, tracker.TryAcquireRequest(1, 10))
	assert.Equal(t, int64(1), tracker.GetRequestCount(1))
	assert.Equal(t, int64(0), tracker.GetTokenCount(1))
}

func TestChannelRequestTracker_WindowReset_AddTokens(t *testing.T) {
	tracker := NewChannelRequestTracker()

	// Manually insert a window that belongs to a past minute
	tracker.mu.Lock()
	tracker.counters[1] = &rateLimitWindow{
		requests:    10,
		tokens:      500,
		windowStart: time.Now().Truncate(time.Minute).Add(-time.Minute),
	}
	tracker.mu.Unlock()

	tracker.AddTokens(1, 200)
	assert.Equal(t, int64(200), tracker.GetTokenCount(1))
	// Requests should have been reset too since AddTokens creates a new window
	assert.Equal(t, int64(0), tracker.GetRequestCount(1))
}

func TestChannelRequestTracker_Concurrent(t *testing.T) {
	tracker := NewChannelRequestTracker()

	const (
		goroutines      = 100
		opsPerGoroutine = 100
	)

	var wg sync.WaitGroup
	wg.Add(goroutines * 2)

	// Concurrent TryAcquireRequest
	for range goroutines {
		go func() {
			defer wg.Done()

			for range opsPerGoroutine {
				tracker.TryAcquireRequest(1, int64(goroutines*opsPerGoroutine))
			}
		}()
	}

	// Concurrent AddTokens
	for range goroutines {
		go func() {
			defer wg.Done()

			for range opsPerGoroutine {
				tracker.AddTokens(1, 10)
			}
		}()
	}

	wg.Wait()

	assert.Equal(t, int64(goroutines*opsPerGoroutine), tracker.GetRequestCount(1))
	assert.Equal(t, int64(goroutines*opsPerGoroutine*10), tracker.GetTokenCount(1))
}

func TestChannelRequestTracker_ConcurrentReadWrite(t *testing.T) {
	tracker := NewChannelRequestTracker()

	var wg sync.WaitGroup
	wg.Add(3)

	// Writer
	go func() {
		defer wg.Done()

		for range 1000 {
			tracker.TryAcquireRequest(1, 1000)
		}
	}()

	// Reader 1
	go func() {
		defer wg.Done()

		for range 1000 {
			_ = tracker.GetRequestCount(1)
		}
	}()

	// Reader 2
	go func() {
		defer wg.Done()

		for range 1000 {
			_ = tracker.GetTokenCount(1)
		}
	}()

	wg.Wait()

	assert.Equal(t, int64(1000), tracker.GetRequestCount(1))
}

func TestChannelRequestTracker_TryAcquireRequestStrictlyCapsConcurrentBurst(t *testing.T) {
	tracker := NewChannelRequestTracker()

	const (
		channelID  = 42
		limit      = int64(2)
		goroutines = 50
	)

	start := make(chan struct{})
	var successes atomic.Int64
	var wg sync.WaitGroup
	wg.Add(goroutines)

	for range goroutines {
		go func() {
			defer wg.Done()
			<-start

			if tracker.TryAcquireRequest(channelID, limit) {
				successes.Add(1)
			}
		}()
	}

	close(start)
	wg.Wait()

	assert.Equal(t, limit, successes.Load())
	assert.Equal(t, limit, tracker.GetRequestCount(channelID))
}

func TestChannelRequestTracker_TryAcquireRequestResetsExpiredWindow(t *testing.T) {
	tracker := NewChannelRequestTracker()

	tracker.mu.Lock()
	tracker.counters[1] = &rateLimitWindow{
		requests:    10,
		tokens:      500,
		windowStart: time.Now().Truncate(time.Minute).Add(-time.Minute),
	}
	tracker.mu.Unlock()

	assert.True(t, tracker.TryAcquireRequest(1, 1))
	assert.Equal(t, int64(1), tracker.GetRequestCount(1))
	assert.Equal(t, int64(0), tracker.GetTokenCount(1))
}

// ========== Cooldown Tests ==========

func TestChannelRequestTracker_SetCooldown(t *testing.T) {
	tracker := NewChannelRequestTracker()

	// Set cooldown for 30 seconds from now
	until := time.Now().Add(30 * time.Second)
	tracker.SetCooldown(1, until)

	assert.True(t, tracker.IsCoolingDown(1))
	assert.False(t, tracker.IsCoolingDown(2))
}

func TestChannelRequestTracker_IsCoolingDown_NotSet(t *testing.T) {
	tracker := NewChannelRequestTracker()

	// No cooldown set
	assert.False(t, tracker.IsCoolingDown(1))
}

func TestChannelRequestTracker_IsCoolingDown_Expired(t *testing.T) {
	tracker := NewChannelRequestTracker()

	// Set cooldown in the past (expired)
	tracker.mu.Lock()
	tracker.cooldowns[1] = time.Now().Add(-10 * time.Second)
	tracker.mu.Unlock()

	// Should return false and clean up
	assert.False(t, tracker.IsCoolingDown(1))

	// Verify entry was deleted
	tracker.mu.RLock()
	_, exists := tracker.cooldowns[1]
	tracker.mu.RUnlock()
	assert.False(t, exists)
}

func TestChannelRequestTracker_GetCooldownUntil(t *testing.T) {
	tracker := NewChannelRequestTracker()

	// No cooldown set
	_, ok := tracker.GetCooldownUntil(1)
	assert.False(t, ok)

	// Set cooldown
	until := time.Now().Add(30 * time.Second)
	tracker.SetCooldown(1, until)

	// Get cooldown time
	gotUntil, ok := tracker.GetCooldownUntil(1)
	assert.True(t, ok)
	assert.Equal(t, until, gotUntil)
}

func TestChannelRequestTracker_GetCooldownUntil_Expired(t *testing.T) {
	tracker := NewChannelRequestTracker()

	// Set cooldown in the past (expired)
	tracker.mu.Lock()
	tracker.cooldowns[1] = time.Now().Add(-10 * time.Second)
	tracker.mu.Unlock()

	// Should return false and clean up
	_, ok := tracker.GetCooldownUntil(1)
	assert.False(t, ok)

	// Verify entry was deleted
	tracker.mu.RLock()
	_, exists := tracker.cooldowns[1]
	tracker.mu.RUnlock()
	assert.False(t, exists)
}

func TestChannelRequestTracker_ClearExpiredCooldown_DoesNotDeleteNewerValue(t *testing.T) {
	tracker := NewChannelRequestTracker()

	expiredUntil := time.Now().Add(-10 * time.Second)
	newUntil := time.Now().Add(30 * time.Second)
	now := time.Now()

	tracker.mu.Lock()
	tracker.cooldowns[1] = expiredUntil
	tracker.mu.Unlock()

	tracker.SetCooldown(1, newUntil)
	tracker.clearExpiredCooldown(1, expiredUntil, now)

	gotUntil, ok := tracker.GetCooldownUntil(1)
	assert.True(t, ok)
	assert.Equal(t, newUntil, gotUntil)
}

func TestChannelRequestTracker_MultipleChannels_Cooldown(t *testing.T) {
	tracker := NewChannelRequestTracker()

	now := time.Now()
	tracker.SetCooldown(1, now.Add(10*time.Second))
	tracker.SetCooldown(2, now.Add(20*time.Second))
	tracker.SetCooldown(3, now.Add(30*time.Second))

	assert.True(t, tracker.IsCoolingDown(1))
	assert.True(t, tracker.IsCoolingDown(2))
	assert.True(t, tracker.IsCoolingDown(3))

	// Channel 4 not in cooldown
	assert.False(t, tracker.IsCoolingDown(4))
}

func TestChannelRequestTracker_Cooldown_Concurrent(t *testing.T) {
	tracker := NewChannelRequestTracker()

	const goroutines = 100

	var wg sync.WaitGroup
	wg.Add(goroutines)

	now := time.Now()

	// Concurrent SetCooldown
	for i := range goroutines {
		go func(channelID int) {
			defer wg.Done()

			tracker.SetCooldown(channelID, now.Add(30*time.Second))
		}(i)
	}

	wg.Wait()

	// All channels should be in cooldown
	for i := range goroutines {
		assert.True(t, tracker.IsCoolingDown(i))
	}
}

func TestChannelRequestTracker_Cooldown_ConcurrentReadWrite(t *testing.T) {
	tracker := NewChannelRequestTracker()

	const ops = 1000

	var wg sync.WaitGroup
	wg.Add(ops * 2)

	now := time.Now()

	// Writer: SetCooldown
	for range ops {
		go func() {
			defer wg.Done()

			tracker.SetCooldown(1, now.Add(30*time.Second))
		}()
	}

	// Reader: IsCoolingDown
	for range ops {
		go func() {
			defer wg.Done()

			_ = tracker.IsCoolingDown(1)
		}()
	}

	wg.Wait()

	// Should still be in cooldown
	assert.True(t, tracker.IsCoolingDown(1))
}

func TestChannelRequestTracker_TryAcquireTokensReservesWithinLimit(t *testing.T) {
	tracker := NewChannelRequestTracker()

	assert.True(t, tracker.TryAcquireTokens(1, 400, 1000))
	assert.True(t, tracker.TryAcquireTokens(1, 600, 1000))
	assert.Equal(t, int64(1000), tracker.GetTokenCount(1))

	// The next reservation would pass the limit, so it is rejected and adds nothing.
	assert.False(t, tracker.TryAcquireTokens(1, 1, 1000))
	assert.Equal(t, int64(1000), tracker.GetTokenCount(1))

	// A full reservation that fits exactly is accepted.
	tracker2 := NewChannelRequestTracker()
	assert.True(t, tracker2.TryAcquireTokens(2, 1000, 1000))
	assert.False(t, tracker2.TryAcquireTokens(2, 0, 1000), "a full channel rejects even an empty reservation")
}

func TestChannelRequestTracker_TryAcquireTokensNoLimitBypasses(t *testing.T) {
	tracker := NewChannelRequestTracker()
	assert.True(t, tracker.TryAcquireTokens(1, 500, 0))
	assert.True(t, tracker.TryAcquireTokens(1, 500, -1))
	assert.Equal(t, int64(0), tracker.GetTokenCount(1))
}

func TestChannelRequestTracker_AdjustTokensSettlesAndClamps(t *testing.T) {
	tracker := NewChannelRequestTracker()
	assert.True(t, tracker.TryAcquireTokens(1, 1000, 10000))

	// Actual usage lower than the reservation releases the difference.
	tracker.AdjustTokens(1, 700-1000)
	assert.Equal(t, int64(700), tracker.GetTokenCount(1))

	// Actual usage higher than the reservation adds the difference.
	tracker.AdjustTokens(1, 1500-700)
	assert.Equal(t, int64(1500), tracker.GetTokenCount(1))

	// Releasing more than counted never goes below zero.
	tracker.AdjustTokens(1, -5000)
	assert.Equal(t, int64(0), tracker.GetTokenCount(1))
}

func TestChannelRequestTracker_TryAcquireTokensIsAtomicUnderBurst(t *testing.T) {
	tracker := NewChannelRequestTracker()
	const (
		limit     = int64(10000)
		estimate  = int64(1000)
		requests  = 40
		wantAllow = int(limit / estimate)
	)

	var (
		allowed atomic.Int64
		wg      sync.WaitGroup
		start   = make(chan struct{})
	)
	for range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if tracker.TryAcquireTokens(1, estimate, limit) {
				allowed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	assert.Equal(t, int64(wantAllow), allowed.Load())
	assert.Equal(t, limit, tracker.GetTokenCount(1))
}
