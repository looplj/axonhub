package httpclient

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultRetryAfterSeconds is the default cooldown duration when Retry-After header is missing or invalid.
	DefaultRetryAfterSeconds = 60

	// MaxRetryAfterDuration is the maximum cooldown duration to prevent channels from being unavailable for too long.
	MaxRetryAfterDuration = 5 * time.Minute
)

func IsNotFoundErr(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.StatusCode == http.StatusNotFound
}

func IsRateLimitErr(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.StatusCode == http.StatusTooManyRequests
}

// HasRetryAfterHeader returns true if the error is a 429 rate limit error with a Retry-After header.
func HasRetryAfterHeader(err error) bool {
	var httpErr *Error
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusTooManyRequests {
		return false
	}

	return httpErr.Headers != nil && httpErr.Headers.Get("Retry-After") != ""
}

// ParseRetryAfter parses the Retry-After header from a 429 error according to RFC 7231.
// Returns (duration, true) if the error is a 429 rate limit error, (0, false) otherwise.
// If Retry-After header is missing or invalid, returns DefaultRetryAfterSeconds.
// The duration is capped at MaxRetryAfterDuration.
func ParseRetryAfter(err error) (time.Duration, bool) {
	var httpErr *Error
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusTooManyRequests {
		return 0, false
	}

	value := httpErr.Headers.Get("Retry-After")
	if value == "" {
		return DefaultRetryAfterSeconds * time.Second, true
	}

	// 1. Try to parse as integer seconds (delta-seconds)
	if value[0] != '+' {
		if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
			if seconds <= 0 {
				return 0, true
			}

			maxSeconds := int64(MaxRetryAfterDuration / time.Second)
			if seconds > maxSeconds {
				return MaxRetryAfterDuration, true
			}

			return time.Duration(seconds) * time.Second, true
		} else if errors.Is(err, strconv.ErrRange) {
			if value[0] == '-' && isASCIIUnsignedDigits(value[1:]) {
				return 0, true
			}
			if isASCIIUnsignedDigits(value) {
				return MaxRetryAfterDuration, true
			}
		}
	}

	// 2. Try to parse as HTTP-date
	if t, err := http.ParseTime(value); err == nil {
		duration := time.Until(t)
		if duration <= 0 {
			return 0, true
		}

		return min(duration, MaxRetryAfterDuration), true
	}

	// 3. Failed to parse, use default
	return DefaultRetryAfterSeconds * time.Second, true
}

func isASCIIUnsignedDigits(value string) bool {
	if value == "" {
		return false
	}

	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}

	return true
}

type Error struct {
	Method     string      `json:"method"`
	URL        string      `json:"url"`
	StatusCode int         `json:"status_code"`
	Status     string      `json:"status"`
	Body       []byte      `json:"body"`
	Headers    http.Header `json:"-"` // HTTP response headers (not serialized)
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s - %s with status %s", e.Method, e.URL, e.Status)
}

// RetryAfterStatus classifies the outcome of parsing an upstream Retry-After header.
type RetryAfterStatus string

const (
	RetryAfterOK           RetryAfterStatus = "ok"
	RetryAfterAbsent       RetryAfterStatus = "absent"
	RetryAfterInvalid      RetryAfterStatus = "invalid"
	RetryAfterPast         RetryAfterStatus = "past"
	RetryAfterNotRateLimit RetryAfterStatus = "not_rate_limit"
)

// ParseRetryAfterDuration parses the Retry-After header from a 429 error relative
// to now, distinguishing absent, invalid, and past/non-positive values without
// falling back to a default duration. When maxDuration > 0, valid positive
// durations (including huge integer seconds that would overflow time.Duration)
// are clamped to maxDuration.
func ParseRetryAfterDuration(err error, now time.Time, maxDuration time.Duration) (time.Duration, RetryAfterStatus) {
	var httpErr *Error
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusTooManyRequests {
		return 0, RetryAfterNotRateLimit
	}

	if httpErr.Headers == nil {
		return 0, RetryAfterAbsent
	}

	raw := strings.TrimSpace(httpErr.Headers.Get("Retry-After"))
	if raw == "" {
		return 0, RetryAfterAbsent
	}

	// 1. Try RFC 7231 delay-seconds (digits only, reject leading '+').
	if !strings.HasPrefix(raw, "+") {
		seconds, parseErr := strconv.ParseInt(raw, 10, 64)
		if parseErr == nil {
			if seconds <= 0 {
				return 0, RetryAfterPast
			}

			return clampRetryAfterSeconds(seconds, maxDuration), RetryAfterOK
		}

		if errors.Is(parseErr, strconv.ErrRange) {
			if isAllASCIIUnsignedDigits(raw) {
				if maxDuration > 0 {
					return maxDuration, RetryAfterOK
				}
				return time.Duration(math.MaxInt64), RetryAfterOK
			}
			if strings.HasPrefix(raw, "-") && isAllASCIIUnsignedDigits(raw[1:]) {
				return 0, RetryAfterPast
			}
		}
	}

	// 2. Try HTTP-date.
	if t, parseErr := http.ParseTime(raw); parseErr == nil {
		duration := t.Sub(now)
		if duration <= 0 {
			return 0, RetryAfterPast
		}
		if maxDuration > 0 && duration > maxDuration {
			return maxDuration, RetryAfterOK
		}
		return duration, RetryAfterOK
	}

	return 0, RetryAfterInvalid
}

func clampRetryAfterSeconds(seconds int64, maxDuration time.Duration) time.Duration {
	if maxDuration > 0 {
		maxSeconds := int64(maxDuration / time.Second)
		if seconds > maxSeconds {
			return maxDuration
		}
		return time.Duration(seconds) * time.Second
	}

	const maxInt64Seconds = math.MaxInt64 / int64(time.Second)
	if seconds > maxInt64Seconds {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(seconds) * time.Second
}

func isAllASCIIUnsignedDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
