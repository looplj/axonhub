package httpclient

import (
	"errors"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestIsNotFoundErr(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "404 error",
			err:      &Error{StatusCode: http.StatusNotFound},
			expected: true,
		},
		{
			name:     "500 error",
			err:      &Error{StatusCode: http.StatusInternalServerError},
			expected: false,
		},
		{
			name:     "429 error",
			err:      &Error{StatusCode: http.StatusTooManyRequests},
			expected: false,
		},
		{
			name:     "other error",
			err:      assert.AnError,
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, IsNotFoundErr(tt.err))
		})
	}
}

func TestIsRateLimitErr(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "429 error",
			err:      &Error{StatusCode: http.StatusTooManyRequests},
			expected: true,
		},
		{
			name:     "500 error",
			err:      &Error{StatusCode: http.StatusInternalServerError},
			expected: false,
		},
		{
			name:     "404 error",
			err:      &Error{StatusCode: http.StatusNotFound},
			expected: false,
		},
		{
			name:     "other error",
			err:      assert.AnError,
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, IsRateLimitErr(tt.err))
		})
	}
}

func TestHasRetryAfterHeader(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "429 with Retry-After header",
			err:      &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{"30"}}},
			expected: true,
		},
		{
			name:     "429 without Retry-After header",
			err:      &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{}},
			expected: false,
		},
		{
			name:     "429 with nil headers",
			err:      &Error{StatusCode: http.StatusTooManyRequests},
			expected: false,
		},
		{
			name:     "500 with Retry-After header",
			err:      &Error{StatusCode: http.StatusInternalServerError, Headers: http.Header{"Retry-After": []string{"30"}}},
			expected: false,
		},
		{
			name:     "other error",
			err:      assert.AnError,
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, HasRetryAfterHeader(tt.err))
		})
	}
}

func TestParseRetryAfter(t *testing.T) {
	t.Run("not a 429 error", func(t *testing.T) {
		err := &Error{StatusCode: http.StatusInternalServerError}
		duration, ok := ParseRetryAfter(err)
		assert.False(t, ok)
		assert.Equal(t, time.Duration(0), duration)
	})

	t.Run("other error type", func(t *testing.T) {
		duration, ok := ParseRetryAfter(assert.AnError)
		assert.False(t, ok)
		assert.Equal(t, time.Duration(0), duration)
	})
}

func TestParseRetryAfter_IntegerSeconds(t *testing.T) {
	tests := []struct {
		name     string
		value    string
		expected time.Duration
	}{
		{
			name:     "30 seconds",
			value:    "30",
			expected: 30 * time.Second,
		},
		{
			name:     "60 seconds",
			value:    "60",
			expected: 60 * time.Second,
		},
		{
			name:     "120 seconds",
			expected: 120 * time.Second,
			value:    "120",
		},
		{
			name:     "0 seconds - retry immediately",
			value:    "0",
			expected: 0,
		},
		{
			name:     "negative seconds - retry immediately",
			value:    "-30",
			expected: 0,
		},
		{
			name:     "negative seconds exceeding int64 - retry immediately",
			value:    "-9223372036854775809",
			expected: 0,
		},
		{
			name:     "seconds exceeding duration multiplication",
			value:    "9223372037",
			expected: MaxRetryAfterDuration,
		},
		{
			name:     "max int64 seconds",
			value:    "9223372036854775807",
			expected: MaxRetryAfterDuration,
		},
		{
			name:     "seconds exceeding int64",
			value:    "9999999999999999999",
			expected: MaxRetryAfterDuration,
		},
		{
			name:     "seconds exceeding uint64",
			value:    "18446744073709551616",
			expected: MaxRetryAfterDuration,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := &Error{
				StatusCode: http.StatusTooManyRequests,
				Headers:    http.Header{"Retry-After": []string{tt.value}},
			}
			result, ok := ParseRetryAfter(err)
			assert.True(t, ok)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestParseRetryAfter_HTTPDate(t *testing.T) {
	// Use a future date
	futureTime := time.Now().Add(45 * time.Second)
	httpDate := futureTime.UTC().Format(http.TimeFormat)

	err := &Error{
		StatusCode: http.StatusTooManyRequests,
		Headers:    http.Header{"Retry-After": []string{httpDate}},
	}
	result, ok := ParseRetryAfter(err)

	assert.True(t, ok)
	// Should be approximately 45 seconds (allow 1 second tolerance)
	assert.WithinDuration(t, time.Now().Add(45*time.Second), time.Now().Add(result), 1*time.Second)
}

func TestParseRetryAfter_HTTPDate_Past(t *testing.T) {
	// Use a past date
	pastTime := time.Now().Add(-10 * time.Second)
	httpDate := pastTime.UTC().Format(http.TimeFormat)

	err := &Error{
		StatusCode: http.StatusTooManyRequests,
		Headers:    http.Header{"Retry-After": []string{httpDate}},
	}
	result, ok := ParseRetryAfter(err)

	assert.True(t, ok)
	// Past date means retry immediately
	assert.Equal(t, time.Duration(0), result)
}

func TestParseRetryAfter_Empty(t *testing.T) {
	err := &Error{
		StatusCode: http.StatusTooManyRequests,
		Headers:    http.Header{},
	}
	result, ok := ParseRetryAfter(err)

	assert.True(t, ok)
	// Should use default
	assert.Equal(t, DefaultRetryAfterSeconds*time.Second, result)
}

func TestParseRetryAfter_InvalidFormat(t *testing.T) {
	tests := []struct {
		name  string
		value string
	}{
		{
			name:  "invalid string",
			value: "invalid",
		},
		{
			name:  "malformed date",
			value: "not-a-date",
		},
		{
			name:  "leading plus sign",
			value: "+30",
		},
		{
			name:  "overflowing integer with leading plus sign",
			value: "+9999999999999999999",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := &Error{
				StatusCode: http.StatusTooManyRequests,
				Headers:    http.Header{"Retry-After": []string{tt.value}},
			}
			result, ok := ParseRetryAfter(err)

			assert.True(t, ok)
			// Should use default
			assert.Equal(t, DefaultRetryAfterSeconds*time.Second, result)
		})
	}
}

func TestParseRetryAfter_MaxCooldownCap(t *testing.T) {
	// Test with value exceeding max cooldown (5 minutes)
	err := &Error{
		StatusCode: http.StatusTooManyRequests,
		Headers:    http.Header{"Retry-After": []string{"86400"}}, // 24 hours
	}
	result, ok := ParseRetryAfter(err)

	assert.True(t, ok)
	// Should be capped at MaxRetryAfterDuration
	assert.Equal(t, MaxRetryAfterDuration, result)
}

func TestParseRetryAfter_HTTPDate_MaxCooldownCap(t *testing.T) {
	// Use a date far in the future (1 year)
	futureTime := time.Now().Add(365 * 24 * time.Hour)
	httpDate := futureTime.UTC().Format(http.TimeFormat)

	err := &Error{
		StatusCode: http.StatusTooManyRequests,
		Headers:    http.Header{"Retry-After": []string{httpDate}},
	}
	result, ok := ParseRetryAfter(err)

	assert.True(t, ok)
	// Should be capped at MaxRetryAfterDuration
	assert.Equal(t, MaxRetryAfterDuration, result)
}

func TestError_Error(t *testing.T) {
	err := &Error{
		Method:     "POST",
		URL:        "https://api.example.com/v1/chat",
		StatusCode: http.StatusTooManyRequests,
		Status:     "429 Too Many Requests",
	}
	assert.Equal(t, "POST - https://api.example.com/v1/chat with status 429 Too Many Requests", err.Error())
}

func TestParseRetryAfterDuration(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	maxCap := 6 * time.Hour

	tests := []struct {
		name           string
		err            error
		expectedDur    time.Duration
		expectedStatus RetryAfterStatus
	}{
		{
			name:           "non-httpclient error",
			err:            errors.New("boom"),
			expectedDur:    0,
			expectedStatus: RetryAfterNotRateLimit,
		},
		{
			name:           "non-429 status",
			err:            &Error{StatusCode: http.StatusInternalServerError, Headers: http.Header{"Retry-After": []string{"120"}}},
			expectedDur:    0,
			expectedStatus: RetryAfterNotRateLimit,
		},
		{
			name:           "missing header",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{}},
			expectedDur:    0,
			expectedStatus: RetryAfterAbsent,
		},
		{
			name:           "blank header",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{"   "}}},
			expectedDur:    0,
			expectedStatus: RetryAfterAbsent,
		},
		{
			name:           "valid delta seconds under cap",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{"7200"}}},
			expectedDur:    2 * time.Hour,
			expectedStatus: RetryAfterOK,
		},
		{
			name:           "delta seconds above cap clamped",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{"86400"}}},
			expectedDur:    maxCap,
			expectedStatus: RetryAfterOK,
		},
		{
			name:           "delta seconds multiplication overflow clamped safely",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{"9223372037"}}},
			expectedDur:    maxCap,
			expectedStatus: RetryAfterOK,
		},
		{
			name:           "delta seconds beyond int64 max clamped safely",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{"999999999999999999999999"}}},
			expectedDur:    maxCap,
			expectedStatus: RetryAfterOK,
		},
		{
			name:           "zero seconds treated as past",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{"0"}}},
			expectedDur:    0,
			expectedStatus: RetryAfterPast,
		},
		{
			name:           "negative seconds treated as past",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{"-30"}}},
			expectedDur:    0,
			expectedStatus: RetryAfterPast,
		},
		{
			name:           "negative overflow treated as past",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{"-9223372036854775809"}}},
			expectedDur:    0,
			expectedStatus: RetryAfterPast,
		},
		{
			name:           "leading plus rejected as invalid",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{"+30"}}},
			expectedDur:    0,
			expectedStatus: RetryAfterInvalid,
		},
		{
			name:           "garbage header invalid",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{"soon"}}},
			expectedDur:    0,
			expectedStatus: RetryAfterInvalid,
		},
		{
			name:           "valid future HTTP-date under cap",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{now.Add(90 * time.Minute).Format(http.TimeFormat)}}},
			expectedDur:    90 * time.Minute,
			expectedStatus: RetryAfterOK,
		},
		{
			name:           "future HTTP-date over cap clamped",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{now.Add(48 * time.Hour).Format(http.TimeFormat)}}},
			expectedDur:    maxCap,
			expectedStatus: RetryAfterOK,
		},
		{
			name:           "past HTTP-date treated as past",
			err:            &Error{StatusCode: http.StatusTooManyRequests, Headers: http.Header{"Retry-After": []string{now.Add(-time.Minute).Format(http.TimeFormat)}}},
			expectedDur:    0,
			expectedStatus: RetryAfterPast,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dur, status := ParseRetryAfterDuration(tt.err, now, maxCap)
			assert.Equal(t, tt.expectedStatus, status)
			assert.Equal(t, tt.expectedDur, dur)
		})
	}
}

func TestClampRetryAfterSeconds(t *testing.T) {
	const maxInt64Seconds = math.MaxInt64 / int64(time.Second)

	tests := []struct {
		name        string
		seconds     int64
		maxDuration time.Duration
		expected    time.Duration
	}{
		{
			name:        "equal to whole-second cap keeps exact seconds",
			seconds:     10,
			maxDuration: 10 * time.Second,
			expected:    10 * time.Second,
		},
		{
			name:        "one second before cap is unchanged",
			seconds:     9,
			maxDuration: 10 * time.Second,
			expected:    9 * time.Second,
		},
		{
			name:        "one second after cap is clamped",
			seconds:     11,
			maxDuration: 10 * time.Second,
			expected:    10 * time.Second,
		},
		{
			name:        "equal to floored sub-second cap does not inflate to cap",
			seconds:     2,
			maxDuration: 2900 * time.Millisecond,
			expected:    2 * time.Second,
		},
		{
			name:        "one second after floored sub-second cap clamps to cap",
			seconds:     3,
			maxDuration: 2900 * time.Millisecond,
			expected:    2900 * time.Millisecond,
		},
		{
			name:        "no cap allows exact max int64 seconds",
			seconds:     maxInt64Seconds,
			maxDuration: 0,
			expected:    9223372036000000000,
		},
		{
			name:        "no cap clamps seconds beyond max int64 to max duration",
			seconds:     maxInt64Seconds + 1,
			maxDuration: 0,
			expected:    time.Duration(math.MaxInt64),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, clampRetryAfterSeconds(tt.seconds, tt.maxDuration))
		})
	}
}

func TestParseRetryAfterDuration_NoCap(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	err := &Error{
		StatusCode: http.StatusTooManyRequests,
		Headers:    http.Header{"Retry-After": []string{"9223372037"}},
	}

	dur, status := ParseRetryAfterDuration(err, now, 0)
	assert.Equal(t, RetryAfterOK, status)
	assert.Equal(t, time.Duration(math.MaxInt64), dur)
}
