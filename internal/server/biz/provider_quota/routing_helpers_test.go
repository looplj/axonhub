package provider_quota

import (
	"math"
	"testing"
	"time"
)

func TestIsBalanceLimit_UsesWindowLabel(t *testing.T) {
	tests := []struct {
		window string
		want   bool
	}{
		{window: QuotaWindowPayAsYouGo, want: true},
		{window: QuotaWindowCredits, want: true},
		{window: "payg", want: false},
		{window: "", want: false},
		{window: QuotaWindow5h, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.window, func(t *testing.T) {
			if got := IsBalanceLimit(QuotaLimitStatus{Window: tt.window}); got != tt.want {
				t.Fatalf("IsBalanceLimit(%q) = %t, want %t", tt.window, got, tt.want)
			}
		})
	}
}

func TestElapsedRatio_RequiresAnActiveWindow(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	start := now.Add(-30 * time.Minute)
	reset := now.Add(30 * time.Minute)

	tests := []struct {
		name      string
		start     *time.Time
		reset     *time.Time
		wantRatio float64
		wantOK    bool
	}{
		{name: "active", start: &start, reset: &reset, wantRatio: 0.5, wantOK: true},
		{name: "missing start", reset: &reset, wantOK: false},
		{name: "missing reset", start: &start, wantOK: false},
		{name: "start at now", start: &now, reset: &reset, wantOK: false},
		{name: "reset at now", start: &start, reset: &now, wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotRatio, gotOK := ElapsedRatio(QuotaLimitStatus{PeriodStart: tt.start, NextResetAt: tt.reset}, now)
			if gotOK != tt.wantOK {
				t.Fatalf("ok = %t, want %t", gotOK, tt.wantOK)
			}
			if gotOK && gotRatio != tt.wantRatio {
				t.Fatalf("ratio = %f, want %f", gotRatio, tt.wantRatio)
			}
		})
	}
}

func TestQuotaPressure(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	start := now.Add(-30 * time.Minute)
	reset := now.Add(30 * time.Minute)

	window := func(typ QuotaLimitType, window, group string, usage float64) QuotaLimitStatus {
		return QuotaLimitStatus{
			Type:              typ,
			Window:            window,
			AvailabilityGroup: group,
			UsageRatio:        usage,
			PeriodStart:       &start,
			NextResetAt:       &reset,
		}
	}

	tests := []struct {
		name         string
		limits       []QuotaLimitStatus
		wantOK       bool
		wantPressure float64
	}{
		{
			name:   "no limits",
			limits: nil,
			wantOK: false,
		},
		{
			name: "balance limits only",
			limits: []QuotaLimitStatus{
				{Type: QuotaLimitTypeToken, Window: QuotaWindowPayAsYouGo, UsageRatio: 0.9, PeriodStart: &start, NextResetAt: &reset},
				{Type: QuotaLimitTypeToken, Window: QuotaWindowCredits, UsageRatio: 0.8, PeriodStart: &start, NextResetAt: &reset},
			},
			wantOK: false,
		},
		{
			name: "window without period data",
			limits: []QuotaLimitStatus{
				{Type: QuotaLimitTypeToken, Window: QuotaWindow5h, UsageRatio: 0.9},
			},
			wantOK: false,
		},
		{
			name: "single window below the line",
			limits: []QuotaLimitStatus{
				window(QuotaLimitTypeToken, QuotaWindow5h, "", 0.3),
			},
			wantOK:       true,
			wantPressure: 0.3 - 0.5,
		},
		{
			name: "ungrouped windows keep the most pressured",
			limits: []QuotaLimitStatus{
				window(QuotaLimitTypeToken, QuotaWindow5h, "", 0.3),
				window(QuotaLimitTypeToken, QuotaWindowDaily, "", 0.8),
			},
			wantOK:       true,
			wantPressure: 0.8 - 0.5,
		},
		{
			name: "availability group keeps its least pressured member",
			limits: []QuotaLimitStatus{
				window(QuotaLimitTypeToken, QuotaWindow5h, "pool", 0.8),
				window(QuotaLimitTypeToken, QuotaWindow5h, "pool", 0.2),
			},
			wantOK:       true,
			wantPressure: 0.2 - 0.5,
		},
		{
			name: "worst group wins across groups",
			limits: []QuotaLimitStatus{
				window(QuotaLimitTypeToken, QuotaWindow5h, "pool", 0.8),
				window(QuotaLimitTypeToken, QuotaWindow5h, "pool", 0.2),
				window(QuotaLimitTypeToken, QuotaWindowDaily, "", 0.9),
			},
			wantOK:       true,
			wantPressure: 0.9 - 0.5,
		},
		{
			name: "other limit types are ignored",
			limits: []QuotaLimitStatus{
				window(QuotaLimitTypeImage, QuotaWindow5h, "", 0.9),
			},
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotPressure, gotOK := QuotaPressure(tt.limits, QuotaLimitTypeToken, now)
			if gotOK != tt.wantOK {
				t.Fatalf("ok = %t, want %t", gotOK, tt.wantOK)
			}
			// Compare with a tolerance: expected values are constant-folded
			// at compile time while the code computes them at runtime, and
			// the two can differ in the last bits.
			if gotOK && math.Abs(gotPressure-tt.wantPressure) > 1e-9 {
				t.Fatalf("pressure = %v, want %v", gotPressure, tt.wantPressure)
			}
		})
	}
}
