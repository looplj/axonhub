package orchestrator

import (
	"sync"
	"time"
)

// ChannelRequestTracker tracks per-channel request and token counts
// within fixed natural-minute buckets for rate limiting.
// It also manages cooldown periods for channels that received 429 errors.
type ChannelRequestTracker struct {
	mu        sync.RWMutex
	counters  map[int]*rateLimitWindow // channelID -> window
	cooldowns map[int]time.Time        // channelID -> cooldown expiration time
}

type rateLimitWindow struct {
	requests    int64
	tokens      int64
	windowStart time.Time
}

// NewChannelRequestTracker creates a new rate limit tracker.
func NewChannelRequestTracker() *ChannelRequestTracker {
	return &ChannelRequestTracker{
		counters:  make(map[int]*rateLimitWindow),
		cooldowns: make(map[int]time.Time),
	}
}

// getOrResetWindow returns the current window for a channel, resetting if expired.
func (t *ChannelRequestTracker) getOrResetWindow(channelID int) *rateLimitWindow {
	now := time.Now()
	windowStart := now.Truncate(time.Minute)

	w, ok := t.counters[channelID]
	if !ok || w.windowStart != windowStart {
		w = &rateLimitWindow{windowStart: windowStart}
		t.counters[channelID] = w
	}

	return w
}

// TryAcquireRequest atomically checks and consumes one request slot for a
// channel in the current fixed minute bucket. A non-positive limit means the
// caller has no RPM limit configured, so no slot is consumed.
func (t *ChannelRequestTracker) TryAcquireRequest(channelID int, limit int64) bool {
	if limit <= 0 {
		return true
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	w := t.getOrResetWindow(channelID)
	if w.requests >= limit {
		return false
	}

	w.requests++

	return true
}

// TryAcquireTokens atomically checks that a token reservation fits in the
// channel's TPM limit for the current fixed minute bucket and adds it to the
// counter. A non-positive limit means no TPM limit is configured, so no
// reservation is made. A reservation that would push the counter past the
// limit is rejected, which keeps concurrent admissions inside the limit.
func (t *ChannelRequestTracker) TryAcquireTokens(channelID int, tokens, limit int64) bool {
	if limit <= 0 {
		return true
	}
	if tokens < 0 {
		tokens = 0
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	w := t.getOrResetWindow(channelID)
	if w.tokens >= limit || w.tokens+tokens > limit {
		return false
	}

	w.tokens += tokens

	return true
}

// AdjustTokens adds a signed delta to a channel's token count, used to settle
// a reservation against the actual usage. The count never drops below zero.
func (t *ChannelRequestTracker) AdjustTokens(channelID int, delta int64) {
	if delta == 0 {
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	w := t.getOrResetWindow(channelID)
	w.tokens += delta
	if w.tokens < 0 {
		w.tokens = 0
	}
}

// AddTokens adds token count for a channel.
func (t *ChannelRequestTracker) AddTokens(channelID int, tokens int64) {
	if tokens <= 0 {
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	w := t.getOrResetWindow(channelID)
	w.tokens += tokens
}

// GetRequestCount returns the current request count for a channel in the current window.
func (t *ChannelRequestTracker) GetRequestCount(channelID int) int64 {
	t.mu.RLock()
	defer t.mu.RUnlock()

	w, ok := t.counters[channelID]
	if !ok {
		return 0
	}

	windowStart := time.Now().Truncate(time.Minute)
	if w.windowStart != windowStart {
		return 0
	}

	return w.requests
}

// GetTokenCount returns the current token count for a channel in the current window.
func (t *ChannelRequestTracker) GetTokenCount(channelID int) int64 {
	t.mu.RLock()
	defer t.mu.RUnlock()

	w, ok := t.counters[channelID]
	if !ok {
		return 0
	}

	windowStart := time.Now().Truncate(time.Minute)
	if w.windowStart != windowStart {
		return 0
	}

	return w.tokens
}

// SetCooldown sets a cooldown period for a channel until the specified time.
// It only extends the cooldown; a shorter value will not overwrite an existing longer one.
func (t *ChannelRequestTracker) SetCooldown(channelID int, until time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if existing, ok := t.cooldowns[channelID]; ok && existing.After(until) {
		return
	}

	t.cooldowns[channelID] = until
}

// IsCoolingDown checks if a channel is currently in a cooldown period.
// It also performs lazy cleanup by removing expired cooldown entries.
func (t *ChannelRequestTracker) IsCoolingDown(channelID int) bool {
	_, ok := t.GetCooldownUntil(channelID)
	return ok
}

// GetCooldownUntil returns the cooldown expiration time for a channel.
// Returns false if the channel is not in cooldown or the cooldown has expired.
func (t *ChannelRequestTracker) GetCooldownUntil(channelID int) (time.Time, bool) {
	t.mu.RLock()
	until, ok := t.cooldowns[channelID]
	t.mu.RUnlock()

	if !ok {
		return time.Time{}, false
	}

	// Check if cooldown has expired
	now := time.Now()
	if now.After(until) {
		t.clearExpiredCooldown(channelID, until, now)
		return time.Time{}, false
	}

	return until, true
}

// clearExpiredCooldown removes an expired cooldown entry only if it still matches
// the value observed by the caller, preventing races with newer SetCooldown writes.
func (t *ChannelRequestTracker) clearExpiredCooldown(channelID int, observedUntil, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()

	currentUntil, ok := t.cooldowns[channelID]
	if !ok {
		return
	}

	if currentUntil.Equal(observedUntil) && now.After(currentUntil) {
		delete(t.cooldowns, channelID)
	}
}
