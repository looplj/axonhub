package provider_quota

import (
	"testing"
	"time"
)

func TestEvaluateQuotaRouting_DecisionTable(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	windowStart := now.Add(-30 * time.Minute)
	windowReset := now.Add(30 * time.Minute)

	tests := []struct {
		name          string
		limits        []QuotaLimitStatus
		overallStatus string
		limitType     QuotaLimitType
		wantState     RoutingState
		wantReason    string
	}{
		{
			name: "open window under pace",
			limits: []QuotaLimitStatus{{
				Type:        QuotaLimitTypeToken,
				Status:      "available",
				UsageRatio:  0.4,
				Window:      QuotaWindow5h,
				PeriodStart: &windowStart,
				NextResetAt: &windowReset,
			}},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingOpen,
		},
		{
			name: "window over pace and balance positive",
			limits: []QuotaLimitStatus{
				{
					Type:              QuotaLimitTypeToken,
					Status:            "available",
					UsageRatio:        0.8,
					Window:            QuotaWindow5h,
					PeriodStart:       &windowStart,
					NextResetAt:       &windowReset,
					AvailabilityGroup: "funding",
				},
				{
					Type:              QuotaLimitTypeToken,
					Status:            "available",
					Window:            QuotaWindowPayAsYouGo,
					AvailabilityGroup: "funding",
				},
			},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingStickyOnly,
			wantReason:    "window_pressure",
		},
		{
			name: "window exhausted and payg available in same group",
			limits: []QuotaLimitStatus{
				{Type: QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: QuotaWindow5h, AvailabilityGroup: "funding"},
				{Type: QuotaLimitTypeToken, Status: "available", Window: QuotaWindowPayAsYouGo, AvailabilityGroup: "funding"},
			},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingStickyOnly,
			wantReason:    "window_exhausted_balance_fallback",
		},
		{
			name: "window exhausted and another window available in same group",
			limits: []QuotaLimitStatus{
				{Type: QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: QuotaWindow5h, AvailabilityGroup: "funding"},
				{Type: QuotaLimitTypeToken, Status: "available", UsageRatio: 0.2, Window: QuotaWindow7d, AvailabilityGroup: "funding"},
			},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingOpen,
		},
		{
			name: "window group exhausted and separate balance group available",
			limits: []QuotaLimitStatus{
				{Type: QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: QuotaWindow5h, AvailabilityGroup: "window"},
				{Type: QuotaLimitTypeToken, Status: "available", Window: QuotaWindowCredits, AvailabilityGroup: "balance"},
			},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingStickyOnly,
			wantReason:    "window_exhausted_balance_fallback",
		},
		{
			name: "window exhausted and balance exhausted",
			limits: []QuotaLimitStatus{
				{Type: QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: QuotaWindow5h, AvailabilityGroup: "funding"},
				{Type: QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: QuotaWindowPayAsYouGo, AvailabilityGroup: "funding"},
			},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingExhausted,
		},
		{
			name: "balance-only available",
			limits: []QuotaLimitStatus{{
				Type:   QuotaLimitTypeToken,
				Status: "available",
				Window: QuotaWindowCredits,
			}},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingOpen,
		},
		{
			name: "balance-only exhausted",
			limits: []QuotaLimitStatus{{
				Type:       QuotaLimitTypeToken,
				Status:     "exhausted",
				UsageRatio: 1,
				Window:     QuotaWindowCredits,
			}},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingExhausted,
		},
		{
			name: "window without time information",
			limits: []QuotaLimitStatus{{
				Type:       QuotaLimitTypeToken,
				Status:     "available",
				UsageRatio: 0.9,
				Window:     QuotaWindow5h,
			}},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingOpen,
		},
		{
			name: "stale window is not balance",
			limits: []QuotaLimitStatus{{
				Type:   QuotaLimitTypeToken,
				Status: "exhausted",
				Window: QuotaWindow5h,
			}},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingExhausted,
		},
		{
			name: "ratio one is exhausted",
			limits: []QuotaLimitStatus{{
				Type:        QuotaLimitTypeToken,
				Status:      "available",
				UsageRatio:  1,
				Window:      QuotaWindow5h,
				PeriodStart: &windowStart,
				NextResetAt: &windowReset,
			}},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingExhausted,
		},
		{
			name: "ungrouped windows require all windows",
			limits: []QuotaLimitStatus{
				{Type: QuotaLimitTypeToken, Status: "available", UsageRatio: 0.2, Window: QuotaWindow5h},
				{Type: QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: QuotaWindow7d},
			},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingExhausted,
		},
		{
			name: "channel exhausted short-circuits limits",
			limits: []QuotaLimitStatus{{
				Type:   QuotaLimitTypeToken,
				Status: "available",
				Window: QuotaWindow5h,
			}},
			overallStatus: "exhausted",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingExhausted,
		},
		{
			name: "limit type isolation without shared group",
			limits: []QuotaLimitStatus{
				{Type: QuotaLimitTypeImage, Status: "exhausted", UsageRatio: 1, Window: QuotaWindow5h},
				{Type: QuotaLimitTypeToken, Status: "available", Window: QuotaWindow5h},
			},
			overallStatus: "available",
			limitType:     QuotaLimitTypeImage,
			wantState:     RoutingExhausted,
		},
		{
			name: "cross type or group inclusion",
			limits: []QuotaLimitStatus{
				{Type: QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: QuotaWindow5h, AvailabilityGroup: "funding"},
				{Type: QuotaLimitTypeSubscriptionCycle, Status: "available", Window: QuotaWindowCycle, AvailabilityGroup: "funding"},
			},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingOpen,
		},
		{
			name:          "unknown and no data is neutral",
			overallStatus: "unknown",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingUnknown,
		},
		{
			// Members of one availability group are alternatives: one key ahead
			// of pace with one key open must not throttle the channel.
			name: "grouped windows: one member ahead, one open",
			limits: []QuotaLimitStatus{
				{
					Type:              QuotaLimitTypeToken,
					Status:            "available",
					UsageRatio:        0.9,
					Window:            QuotaWindow5h,
					PeriodStart:       &windowStart,
					NextResetAt:       &windowReset,
					AvailabilityGroup: "api_key_accounts",
				},
				{
					Type:              QuotaLimitTypeToken,
					Status:            "available",
					UsageRatio:        0.4,
					Window:            QuotaWindow5h,
					PeriodStart:       &windowStart,
					NextResetAt:       &windowReset,
					AvailabilityGroup: "api_key_accounts",
				},
			},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingOpen,
		},
		{
			// Every non-exhausted, non-balance member ahead of pace leaves no
			// open alternative in the group.
			name: "grouped windows: all members ahead",
			limits: []QuotaLimitStatus{
				{
					Type:              QuotaLimitTypeToken,
					Status:            "available",
					UsageRatio:        0.9,
					Window:            QuotaWindow5h,
					PeriodStart:       &windowStart,
					NextResetAt:       &windowReset,
					AvailabilityGroup: "api_key_accounts",
				},
				{
					Type:              QuotaLimitTypeToken,
					Status:            "available",
					UsageRatio:        0.8,
					Window:            QuotaWindow5h,
					PeriodStart:       &windowStart,
					NextResetAt:       &windowReset,
					AvailabilityGroup: "api_key_accounts",
				},
			},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingStickyOnly,
			wantReason:    "window_pressure",
		},
		{
			// A single key keeps the AND between its own windows: one window
			// ahead of pace is already window pressure.
			name: "single key's own windows stay ANDed",
			limits: []QuotaLimitStatus{
				{
					Type:        QuotaLimitTypeToken,
					Status:      "available",
					UsageRatio:  0.2,
					Window:      QuotaWindowWeekly,
					PeriodStart: &windowStart,
					NextResetAt: &windowReset,
				},
				{
					Type:        QuotaLimitTypeToken,
					Status:      "available",
					UsageRatio:  0.9,
					Window:      QuotaWindow5h,
					PeriodStart: &windowStart,
					NextResetAt: &windowReset,
				},
			},
			overallStatus: "available",
			limitType:     QuotaLimitTypeToken,
			wantState:     RoutingStickyOnly,
			wantReason:    "window_pressure",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotState, gotReason := EvaluateQuotaRouting(tt.limits, tt.overallStatus, tt.limitType, now)
			if gotState != tt.wantState {
				t.Fatalf("state = %q, want %q (reason %q)", gotState, tt.wantState, gotReason)
			}
			if gotReason != tt.wantReason {
				t.Fatalf("reason = %q, want %q", gotReason, tt.wantReason)
			}
		})
	}
}

func TestEvaluateQuotaRoutingWithReset_StaleExhaustedWindows(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	pastReset := now.Add(-time.Minute)
	futureReset := now.Add(time.Hour)

	tests := []struct {
		name               string
		providerType       string
		limits             []QuotaLimitStatus
		overallStatus      string
		overallNextResetAt *time.Time
		wantState          RoutingState
		wantReason         string
	}{
		{
			name:         "codex single exhausted window reset elapsed",
			providerType: "codex",
			limits: []QuotaLimitStatus{{
				Type:        QuotaLimitTypeToken,
				Status:      "exhausted",
				UsageRatio:  1,
				Window:      QuotaWindow5h,
				NextResetAt: &pastReset,
			}},
			overallStatus:      "exhausted",
			overallNextResetAt: &pastReset,
			wantState:          RoutingOpen,
		},
		{
			name:         "codex exhausted window reset still in future",
			providerType: "codex",
			limits: []QuotaLimitStatus{{
				Type:        QuotaLimitTypeToken,
				Status:      "exhausted",
				UsageRatio:  1,
				Window:      QuotaWindow5h,
				NextResetAt: &futureReset,
			}},
			overallStatus:      "exhausted",
			overallNextResetAt: &futureReset,
			wantState:          RoutingExhausted,
		},
		{
			name:         "codex five hour reset elapsed but seven day still exhausted",
			providerType: "codex",
			limits: []QuotaLimitStatus{
				{
					Type:        QuotaLimitTypeToken,
					Status:      "exhausted",
					UsageRatio:  1,
					Window:      QuotaWindow5h,
					NextResetAt: &pastReset,
				},
				{
					Type:        QuotaLimitTypeToken,
					Status:      "exhausted",
					UsageRatio:  1,
					Window:      QuotaWindow7d,
					NextResetAt: &futureReset,
				},
			},
			overallStatus:      "exhausted",
			overallNextResetAt: &pastReset,
			wantState:          RoutingExhausted,
		},
		{
			name:         "codex five hour reset elapsed with seven day still available",
			providerType: "codex",
			limits: []QuotaLimitStatus{
				{
					Type:        QuotaLimitTypeToken,
					Status:      "exhausted",
					UsageRatio:  1,
					Window:      QuotaWindow5h,
					NextResetAt: &pastReset,
				},
				{
					Type:        QuotaLimitTypeToken,
					Status:      "available",
					UsageRatio:  0.2,
					Window:      QuotaWindow7d,
					NextResetAt: &futureReset,
				},
			},
			overallStatus:      "exhausted",
			overallNextResetAt: &pastReset,
			wantState:          RoutingOpen,
		},
		{
			name:         "codex missing reset keeps exhausted window protected",
			providerType: "codex",
			limits: []QuotaLimitStatus{{
				Type:       QuotaLimitTypeToken,
				Status:     "exhausted",
				UsageRatio: 1,
				Window:     QuotaWindow5h,
			}},
			overallStatus: "exhausted",
			wantState:     RoutingExhausted,
		},
		{
			name:         "codex expired overall reset cannot override exhausted window without reset",
			providerType: "codex",
			limits: []QuotaLimitStatus{{
				Type:       QuotaLimitTypeToken,
				Status:     "exhausted",
				UsageRatio: 1,
				Window:     QuotaWindow5h,
			}},
			overallStatus:      "exhausted",
			overallNextResetAt: &pastReset,
			wantState:          RoutingExhausted,
		},
		{
			name:         "expired overall reset without exhausted window stays exhausted",
			providerType: "codex",
			limits: []QuotaLimitStatus{{
				Type:        QuotaLimitTypeToken,
				Status:      "available",
				UsageRatio:  0.2,
				Window:      QuotaWindow7d,
				NextResetAt: &futureReset,
			}},
			overallStatus:      "exhausted",
			overallNextResetAt: &pastReset,
			wantState:          RoutingExhausted,
		},
		{
			name:         "codex denied below limits with expired overall reset stays exhausted",
			providerType: "codex",
			limits: []QuotaLimitStatus{
				{
					Type:        QuotaLimitTypeToken,
					Status:      "available",
					UsageRatio:  0,
					Window:      QuotaWindow5h,
					NextResetAt: &pastReset,
				},
				{
					Type:        QuotaLimitTypeToken,
					Status:      "available",
					UsageRatio:  0.36,
					Window:      QuotaWindow7d,
					NextResetAt: &pastReset,
				},
			},
			overallStatus:      "exhausted",
			overallNextResetAt: &pastReset,
			wantState:          RoutingExhausted,
		},
		{
			name:         "codex exhausted window reset evidence works without overall reset",
			providerType: "codex",
			limits: []QuotaLimitStatus{{
				Type:        QuotaLimitTypeToken,
				Status:      "exhausted",
				UsageRatio:  1,
				Window:      QuotaWindow5h,
				NextResetAt: &pastReset,
			}},
			overallStatus: "exhausted",
			wantState:     RoutingOpen,
		},
		{
			name:         "codex now equal to reset time counts as elapsed",
			providerType: "codex",
			limits: []QuotaLimitStatus{{
				Type:        QuotaLimitTypeToken,
				Status:      "exhausted",
				UsageRatio:  1,
				Window:      QuotaWindow5h,
				NextResetAt: &now,
			}},
			overallStatus:      "exhausted",
			overallNextResetAt: &now,
			wantState:          RoutingOpen,
		},
		{
			name:         "claudecode both windows reset elapsed",
			providerType: "claudecode",
			limits: []QuotaLimitStatus{
				{
					Type:        QuotaLimitTypeToken,
					Status:      "exhausted",
					UsageRatio:  1,
					Window:      QuotaWindow5h,
					NextResetAt: &pastReset,
				},
				{
					Type:        QuotaLimitTypeToken,
					Status:      "exhausted",
					UsageRatio:  1,
					Window:      QuotaWindow7d,
					NextResetAt: &pastReset,
				},
			},
			overallStatus:      "exhausted",
			overallNextResetAt: &pastReset,
			wantState:          RoutingOpen,
		},
		{
			name:         "zenmux banned with healthy windows and elapsed resets stays exhausted",
			providerType: "zenmux",
			limits: []QuotaLimitStatus{
				{
					Type:        QuotaLimitTypeToken,
					Status:      "available",
					UsageRatio:  0.2,
					Window:      QuotaWindow5h,
					NextResetAt: &pastReset,
				},
				{
					Type:        QuotaLimitTypeToken,
					Status:      "available",
					UsageRatio:  0.3,
					Window:      QuotaWindow7d,
					NextResetAt: &pastReset,
				},
			},
			overallStatus:      "exhausted",
			overallNextResetAt: &pastReset,
			wantState:          RoutingExhausted,
		},
		{
			name:         "zenmux exhausted window reset elapsed stays exhausted",
			providerType: "zenmux",
			limits: []QuotaLimitStatus{{
				Type:        QuotaLimitTypeToken,
				Status:      "exhausted",
				UsageRatio:  1,
				Window:      QuotaWindow5h,
				NextResetAt: &pastReset,
			}},
			overallStatus:      "exhausted",
			overallNextResetAt: &pastReset,
			wantState:          RoutingExhausted,
		},
		{
			name:         "nanogpt inactive with elapsed windows stays exhausted",
			providerType: "nanogpt",
			limits: []QuotaLimitStatus{
				{
					Type:        QuotaLimitTypeToken,
					Status:      "exhausted",
					UsageRatio:  1,
					Window:      QuotaWindowDaily,
					NextResetAt: &pastReset,
				},
				{
					Type:        QuotaLimitTypeToken,
					Status:      "exhausted",
					UsageRatio:  1,
					Window:      QuotaWindowWeekly,
					NextResetAt: &pastReset,
				},
			},
			overallStatus:      "exhausted",
			overallNextResetAt: &pastReset,
			wantState:          RoutingExhausted,
		},
		{
			name:         "commandcode monthly borrowed short window reset stays exhausted",
			providerType: "commandcode",
			limits: []QuotaLimitStatus{
				{
					Type:        QuotaLimitTypeSubscriptionCycle,
					Status:      "available",
					UsageRatio:  0.1,
					Window:      QuotaWindow5h,
					NextResetAt: &pastReset,
				},
				{
					Type:        QuotaLimitTypeSubscriptionCycle,
					Status:      "available",
					UsageRatio:  0.2,
					Window:      QuotaWindowWeekly,
					NextResetAt: &futureReset,
				},
				{
					Type:        QuotaLimitTypeSubscriptionCycle,
					Status:      "exhausted",
					UsageRatio:  1,
					Window:      QuotaWindowMonthly,
					NextResetAt: &pastReset,
				},
			},
			overallStatus:      "exhausted",
			overallNextResetAt: &pastReset,
			wantState:          RoutingExhausted,
		},
		{
			name:         "apertis suspended cycle with elapsed cycle end stays exhausted",
			providerType: "apertis",
			limits: []QuotaLimitStatus{
				{
					Type:              QuotaLimitTypeToken,
					Status:            "exhausted",
					UsageRatio:        1,
					Window:            QuotaWindowPayAsYouGo,
					NextResetAt:       &pastReset,
					AvailabilityGroup: "apertis_capacity",
				},
				{
					Type:              QuotaLimitTypeSubscriptionCycle,
					Status:            "exhausted",
					UsageRatio:        0.5,
					Window:            QuotaWindowCycle,
					NextResetAt:       &pastReset,
					AvailabilityGroup: "apertis_capacity",
				},
			},
			overallStatus:      "exhausted",
			overallNextResetAt: &pastReset,
			wantState:          RoutingExhausted,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotState, gotReason := EvaluateQuotaRoutingWithReset(
				tt.limits,
				tt.overallStatus,
				tt.overallNextResetAt,
				tt.providerType,
				QuotaLimitTypeToken,
				now,
			)
			if gotState != tt.wantState {
				t.Fatalf("state = %q, want %q (reason %q)", gotState, tt.wantState, gotReason)
			}
			if gotReason != tt.wantReason {
				t.Fatalf("reason = %q, want %q", gotReason, tt.wantReason)
			}
		})
	}
}

func TestEvaluateQuotaRoutingWithReset_OllamaMultiWindowCreditsBackpressure(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	pastReset := now.Add(-time.Minute)
	futureReset := now.Add(time.Hour)

	sessionExhausted := func(reset *time.Time) QuotaLimitStatus {
		return QuotaLimitStatus{
			Type:        QuotaLimitTypeToken,
			Status:      "exhausted",
			UsageRatio:  1,
			Window:      QuotaWindow5h,
			NextResetAt: reset,
		}
	}
	weeklyExhausted := func(reset *time.Time) QuotaLimitStatus {
		return QuotaLimitStatus{
			Type:        QuotaLimitTypeToken,
			Status:      "exhausted",
			UsageRatio:  1,
			Window:      QuotaWindowWeekly,
			NextResetAt: reset,
		}
	}
	credits := func(status string, usage float64) QuotaLimitStatus {
		return QuotaLimitStatus{
			Type:       QuotaLimitTypeToken,
			Status:     status,
			UsageRatio: usage,
			Window:     QuotaWindowCredits,
		}
	}

	tests := []struct {
		name          string
		limits        []QuotaLimitStatus
		overallStatus string
		wantState     RoutingState
		wantReason    string
	}{
		{
			name: "five hour elapsed while weekly still exhausted and credits available",
			limits: []QuotaLimitStatus{
				sessionExhausted(&pastReset),
				weeklyExhausted(&futureReset),
				credits("available", 0),
			},
			overallStatus: "available",
			wantState:     RoutingStickyOnly,
			wantReason:    "window_exhausted_balance_fallback",
		},
		{
			name: "weekly elapsed while five hour still exhausted and credits available",
			limits: []QuotaLimitStatus{
				sessionExhausted(&futureReset),
				weeklyExhausted(&pastReset),
				credits("available", 0),
			},
			overallStatus: "available",
			wantState:     RoutingStickyOnly,
			wantReason:    "window_exhausted_balance_fallback",
		},
		{
			name: "both windows elapsed with credits available",
			limits: []QuotaLimitStatus{
				sessionExhausted(&pastReset),
				weeklyExhausted(&pastReset),
				credits("available", 0),
			},
			overallStatus: "available",
			wantState:     RoutingOpen,
		},
		{
			name: "five hour elapsed weekly still exhausted and credits unavailable",
			limits: []QuotaLimitStatus{
				sessionExhausted(&pastReset),
				weeklyExhausted(&futureReset),
				credits("exhausted", 1),
			},
			overallStatus: "available",
			wantState:     RoutingExhausted,
		},
		{
			name: "five hour elapsed weekly still exhausted without credits",
			limits: []QuotaLimitStatus{
				sessionExhausted(&pastReset),
				weeklyExhausted(&futureReset),
			},
			overallStatus: "exhausted",
			wantState:     RoutingExhausted,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotState, gotReason := EvaluateQuotaRoutingWithReset(
				tt.limits,
				tt.overallStatus,
				nil,
				"ollama",
				QuotaLimitTypeToken,
				now,
			)
			if gotState != tt.wantState {
				t.Fatalf("state = %q, want %q (reason %q)", gotState, tt.wantState, gotReason)
			}
			if gotReason != tt.wantReason {
				t.Fatalf("reason = %q, want %q", gotReason, tt.wantReason)
			}
		})
	}
}
