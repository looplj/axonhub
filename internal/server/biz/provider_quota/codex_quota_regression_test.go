package provider_quota

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
)

func TestCodexQuotaChecker_CreditsLeaveSubscriptionUnchanged(t *testing.T) {
	t.Parallel()

	const plan = `"rate_limit":{"allowed":false,"limit_reached":true,"primary_window":{"used_percent":100,"reset_at":4102444800}}`
	checker := &CodexQuotaChecker{}
	withoutCredits, err := checker.parseResponse([]byte(`{` + plan + `}`))
	require.NoError(t, err)
	require.NotContains(t, withoutCredits.RawData, "credits")
	require.Equal(t, "exhausted", withoutCredits.Status)
	require.False(t, withoutCredits.Ready)

	for _, tc := range []struct {
		name    string
		credits string
		want    map[string]any
	}{
		{"null", `null`, nil},
		{"invalid shape", `[]`, nil},
		{"missing balance", `{"has_credits":true}`, map[string]any{"has_credits": true}},
		{"null balance", `{"has_credits":false,"balance":null}`, map[string]any{"has_credits": false}},
		{"unlimited", `{"unlimited":true,"balance":null}`, map[string]any{"unlimited": true}},
		{"zero", `{"has_credits":false,"unlimited":false,"balance":0}`, map[string]any{"has_credits": false, "unlimited": false, "balance": "0"}},
		{"tiny decimal", `{"balance":0.0000000000000000123456789}`, map[string]any{"balance": "0.0000000000000000123456789"}},
		{"tiny exponent", `{"balance":1e-325}`, map[string]any{"balance": "1e-325"}},
		{"quoted exponent", `{"balance":"9.999999999999999999e-5"}`, map[string]any{"balance": "9.999999999999999999e-5"}},
		{"signed zero", `{"balance":"-0.0000"}`, map[string]any{"balance": "-0.0000"}},
		{"invalid fields", `{"has_credits":null,"unlimited":"true","balance":"unknown"}`, map[string]any{}},
		{"invalid balance", `{"has_credits":true,"balance":{"account_id":"private"}}`, map[string]any{"has_credits": true}},
		{
			"only credit fields",
			`{"has_credits":true,"unlimited":false,"balance":"12.3456","account_id":"private","history":[1]}`,
			map[string]any{"has_credits": true, "unlimited": false, "balance": "12.3456"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			quota, err := checker.parseResponse([]byte(`{` + plan + `,"credits":` + tc.credits + `}`))
			require.NoError(t, err)
			if tc.want == nil {
				require.NotContains(t, quota.RawData, "credits")
			} else {
				require.Equal(t, tc.want, quota.RawData["credits"])
			}
			delete(quota.RawData, "credits")
			require.Equal(t, withoutCredits, quota)
		})
	}
}

func TestCodexCreditsUsable(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		credits string
		usable  bool
	}{
		{"absent", `null`, false},
		{"invalid", `[]`, false},
		{"unknown balance", `{"has_credits":true}`, false},
		{"null balance", `{"has_credits":true,"balance":null}`, false},
		{"invalid balance", `{"has_credits":true,"balance":"NaN"}`, false},
		{"unknown flag", `{"balance":"1.5"}`, false},
		{"contradictory flag", `{"has_credits":false,"balance":"1.5"}`, false},
		{"zero", `{"has_credits":true,"balance":"0"}`, false},
		{"signed zero", `{"has_credits":true,"balance":-0.0000e5}`, false},
		{"negative", `{"has_credits":true,"balance":"-0.0001"}`, false},
		{"positive", `{"has_credits":true,"unlimited":false,"balance":"12.3456"}`, true},
		{"tiny numeric", `{"has_credits":true,"balance":1e-325}`, true},
		{"tiny quoted", `{"has_credits":true,"balance":"1.000000001e-325"}`, true},
		{"unlimited", `{"unlimited":true}`, true},
		{"unlimited null balance", `{"unlimited":true,"has_credits":true,"balance":null}`, true},
		{"contradictory unlimited", `{"unlimited":true,"has_credits":false}`, false},
		{"unlimited malformed balance", `{"unlimited":true,"balance":"broken"}`, false},
		{"unlimited malformed flag", `{"unlimited":true,"has_credits":"false"}`, false},
		{"finite malformed flag", `{"unlimited":"true","has_credits":true,"balance":"1"}`, false},
		{"unlimited zero", `{"unlimited":true,"balance":"0"}`, false},
		{"unlimited negative", `{"unlimited":true,"balance":"-1"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			quota, err := (&CodexQuotaChecker{}).parseResponse([]byte(`{"credits":` + tc.credits + `}`))
			require.NoError(t, err)
			require.Equal(t, tc.usable, CodexCreditsUsable(quota.RawData))
		})
	}
}

func TestCodexQuotaChecker_ReportedExhaustionKeepsWeeklyUsage(t *testing.T) {
	t.Parallel()

	// The reported rate_limit in #2608 exhausts the five-hour window only.
	body := []byte(`{
		"plan_type": "plus",
		"rate_limit": {
			"allowed": false,
			"limit_reached": true,
			"primary_window": {
				"limit_window_seconds": 18000,
				"reset_after_seconds": 65,
				"reset_at": 1791129646,
				"used_percent": 100
			},
			"secondary_window": {
				"limit_window_seconds": 604800,
				"reset_after_seconds": 529934,
				"reset_at": 1791659515,
				"used_percent": 36
			}
		}
	}`)

	quota, err := (&CodexQuotaChecker{}).parseResponse(body)
	require.NoError(t, err)
	require.Len(t, quota.Limits, 2)
	require.Equal(t, QuotaWindow5h, quota.Limits[0].Window)
	require.Equal(t, "exhausted", quota.Limits[0].Status)
	require.False(t, quota.Limits[0].Ready)
	require.Equal(t, float64(1), quota.Limits[0].UsageRatio)
	require.Equal(t, QuotaWindow7d, quota.Limits[1].Window)
	require.Equal(t, "available", quota.Limits[1].Status)
	require.True(t, quota.Limits[1].Ready)
	require.InDelta(t, 0.36, quota.Limits[1].UsageRatio, 1e-9)
	require.Equal(t, "exhausted", quota.Status)
	require.False(t, quota.Ready)
}

func TestCodexQuotaChecker_DeniedRequestsPreserveEachWindow(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name             string
		allowed          bool
		limitReached     bool
		primaryPercent   float64
		primaryStatus    string
		secondaryPercent float64
		secondaryStatus  string
	}{
		{"weekly exhausted", false, true, 10, "available", 100, "exhausted"},
		{"warning window", false, true, 90, "warning", 100, "exhausted"},
		{"denied below limits", false, false, 0, "available", 36, "available"},
		{"limit reached flag", true, true, 25, "available", 36, "available"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body, err := json.Marshal(map[string]any{
				"rate_limit": map[string]any{
					"allowed":       tc.allowed,
					"limit_reached": tc.limitReached,
					"primary_window": map[string]any{
						"used_percent":         tc.primaryPercent,
						"limit_window_seconds": 18000,
					},
					"secondary_window": map[string]any{
						"used_percent":         tc.secondaryPercent,
						"limit_window_seconds": 604800,
					},
				},
			})
			require.NoError(t, err)

			quota, err := (&CodexQuotaChecker{}).parseResponse(body)
			require.NoError(t, err)
			require.Len(t, quota.Limits, 2)
			require.InDelta(t, tc.primaryPercent/100, quota.Limits[0].UsageRatio, 1e-9)
			require.Equal(t, tc.primaryStatus, quota.Limits[0].Status)
			require.Equal(t, IsReadyStatus(tc.primaryStatus), quota.Limits[0].Ready)
			require.InDelta(t, tc.secondaryPercent/100, quota.Limits[1].UsageRatio, 1e-9)
			require.Equal(t, tc.secondaryStatus, quota.Limits[1].Status)
			require.Equal(t, IsReadyStatus(tc.secondaryStatus), quota.Limits[1].Ready)
			require.Equal(t, "exhausted", quota.Status)
			require.False(t, quota.Ready)

			status, ready := EffectiveStatus(quota.Limits, providerquotastatus.Status(quota.Status), quota.Ready, QuotaLimitTypeToken)
			require.Equal(t, providerquotastatus.StatusExhausted, status)
			require.False(t, ready)
			state, reason := EvaluateQuotaRouting(quota.Limits, quota.Status, QuotaLimitTypeToken, time.Now())
			require.Equal(t, RoutingExhausted, state)
			require.Empty(t, reason)
		})
	}
}

func TestCodexQuotaChecker_ExhaustedWindowWithoutUsageReportsZeroRemaining(t *testing.T) {
	t.Parallel()

	resetAt := time.Date(2099, 9, 13, 12, 0, 0, 0, time.UTC)
	body := []byte(`{
		"rate_limit": {
			"allowed": false,
			"primary_window": {
				"reset_at": ` + strconv.FormatInt(resetAt.Unix(), 10) + `,
				"limit_window_seconds": 604800
			}
		}
	}`)

	checker := &CodexQuotaChecker{}

	quota, err := checker.parseResponse(body)

	require.NoError(t, err)
	require.Len(t, quota.Limits, 1)
	require.Equal(t, QuotaWindow7d, quota.Limits[0].Window)
	require.Equal(t, "exhausted", quota.Limits[0].Status)
	require.False(t, quota.Limits[0].Ready)
	require.Equal(t, float64(1), quota.Limits[0].UsageRatio)
	require.Equal(t, "exhausted", quota.Status)
	require.False(t, quota.Ready)
	require.True(t, quota.NextResetAt.Equal(resetAt))
	require.True(t, quota.Limits[0].PeriodStart.Equal(resetAt.Add(-7*24*time.Hour)))
}
