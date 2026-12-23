// 职责: 纯函数计算 Vercel Token Pass 与 Token Pass Plus 的月度额度及 5 小时滚动窗口状态。
// 关联文件:
//   internal/server/biz/provider_quota/vercel_checker.go
//   internal/server/biz/provider_quota/types.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   Token Pass 基础档带 5h window 对象且 granted 为 5，Plus 档 window 为 null 且 granted 为 20；月度额度耗尽时隐藏 5h 窗口。
//   remaining 为 null 或窗口关键字段不可读且未确认耗尽时标记 unreadable，交由上层保持整体 unknown 状态。

package provider_quota

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/samber/lo"
	"github.com/shopspring/decimal"
)

type vercelCreditsWire struct {
	Balance   json.RawMessage `json:"balance"`
	TotalUsed json.RawMessage `json:"total_used"`
	Used      json.RawMessage `json:"used"`
	Plan      *string         `json:"plan"`
	TokenPass json.RawMessage `json:"token_pass"`
}

type vercelTokenPassWire struct {
	Granted   json.RawMessage `json:"granted"`
	Remaining json.RawMessage `json:"remaining"`
	ResetsAt  *string         `json:"resets_at"`
	Window    json.RawMessage `json:"window"`
}

type vercelTokenPassWindowWire struct {
	Limit     json.RawMessage `json:"limit"`
	Used      json.RawMessage `json:"used"`
	StartedAt *string         `json:"started_at"`
	ResetsAt  *string         `json:"resets_at"`
}

type vercelTokenPassEval struct {
	summary    map[string]any
	limits     []QuotaLimitStatus
	status     string
	exhausted  bool
	unreadable bool
}

func evaluateVercelTokenPass(
	tp vercelTokenPassWire,
	keyScope vercelKeyScope,
	modelScope vercelModelScope,
	creditsAvailable bool,
	now time.Time,
) (vercelTokenPassEval, error) {
	allowCreditsFallback := keyScope == vercelKeyScopeStandard &&
		modelScope != vercelModelScopeCreditsOnly &&
		creditsAvailable

	grantedDec, hasGranted := parseVercelDecimal(tp.Granted)
	remainingDec, hasRemaining := parseVercelDecimal(tp.Remaining)
	monthlyResetAt := parseVercelTimestamp(tp.ResetsAt)

	summary := map[string]any{}
	if hasGranted {
		summary["granted"] = grantedDec.String()
	}
	if hasRemaining {
		summary["remaining"] = remainingDec.String()
	} else {
		summary["remaining"] = nil
	}
	if monthlyResetAt != nil {
		summary["resets_at"] = monthlyResetAt.UTC().Format(time.RFC3339)
	}

	hasWindow, winWire, err := decodeOptionalObject[vercelTokenPassWindowWire](tp.Window)
	if err != nil {
		return vercelTokenPassEval{}, fmt.Errorf("failed to parse vercel token_pass.window: %w", err)
	}
	// Vercel /v1/credits reports nominal monthly subscription fee as granted ($5 with
	// non-null 5h window on Token Pass, $20 with window == null on Token Pass Plus),
	// whereas real token capacity across featured models is 1:2; emit tier explicitly.
	if hasWindow {
		summary["tier"] = vercelTierTokenPass
	} else {
		summary["tier"] = vercelTierTokenPassPlus
	}

	var (
		limits         []QuotaLimitStatus
		passExhausted  bool
		passUnreadable bool
		worstReady     = "available"
	)

	monthlyExhausted := hasRemaining && remainingDec.LessThanOrEqual(decimal.Zero)
	if !hasRemaining {
		passUnreadable = true
		summary["monthly_state"] = vercelWindowStateUnavailable
	} else {
		summary["monthly_state"] = vercelWindowStateActive
		monthlyRatio := 0.0
		var periodQuota *float64
		var periodCost *float64

		if hasGranted && grantedDec.IsPositive() {
			usedDec := grantedDec.Sub(remainingDec)
			if usedDec.IsNegative() {
				usedDec = decimal.Zero
			}
			summary["used"] = usedDec.String()
			periodQuota = lo.ToPtr(grantedDec.InexactFloat64())
			periodCost = lo.ToPtr(usedDec.InexactFloat64())
			monthlyRatio = clampUnitRatio(usedDec.Div(grantedDec).InexactFloat64())
		}

		monthlyStatus := "available"
		if monthlyExhausted {
			passExhausted = true
			if allowCreditsFallback {
				monthlyRatio = vercelCreditsFallbackUsageCap
				monthlyStatus = "warning"
				worstReady = "warning"
			} else {
				monthlyRatio = 1.0
				monthlyStatus = "exhausted"
			}
		} else if monthlyRatio >= WarningThresholdRatio {
			monthlyStatus = "warning"
			worstReady = "warning"
		}

		var periodStart *time.Time
		if monthlyResetAt != nil && monthlyResetAt.After(now) {
			candidateStart := PeriodStartFromMonthlyReset(monthlyResetAt)
			if candidateStart != nil && candidateStart.Before(*monthlyResetAt) {
				periodStart = candidateStart
			}
		}

		limits = append(limits, QuotaLimitStatus{
			Type:        QuotaLimitTypeToken,
			Status:      monthlyStatus,
			UsageRatio:  monthlyRatio,
			Ready:       IsReadyStatus(monthlyStatus),
			NextResetAt: monthlyResetAt,
			Window:      QuotaWindowMonthly,
			PeriodStart: periodStart,
			PeriodCost:  periodCost,
			PeriodQuota: periodQuota,
		})
	}

	if hasWindow {
		winSummary := map[string]any{}
		limitDec, hasLimit := parseVercelDecimal(winWire.Limit)
		usedDec, hasUsed := parseVercelDecimal(winWire.Used)
		winStartAt := parseVercelTimestamp(winWire.StartedAt)
		winResetAt := parseVercelTimestamp(winWire.ResetsAt)

		if hasLimit {
			winSummary["limit"] = limitDec.String()
		}
		if hasUsed {
			winSummary["used"] = usedDec.String()
		} else {
			winSummary["used"] = nil
		}
		if winStartAt != nil {
			winSummary["started_at"] = winStartAt.UTC().Format(time.RFC3339)
		}
		if winResetAt != nil {
			winSummary["resets_at"] = winResetAt.UTC().Format(time.RFC3339)
		}

		notStarted := winStartAt == nil && winResetAt == nil && (!hasUsed || usedDec.IsZero())
		switch {
		case monthlyExhausted:
			winSummary["state"] = "suppressed_by_monthly_exhaustion"
		case notStarted && hasLimit && limitDec.IsPositive():
			winSummary["state"] = vercelWindowStateInactive
			periodQuota := lo.ToPtr(limitDec.InexactFloat64())
			periodCost := lo.ToPtr(0.0)
			limits = append([]QuotaLimitStatus{{
				Type:        QuotaLimitTypeToken,
				Status:      "available",
				UsageRatio:  0,
				Ready:       true,
				Window:      QuotaWindow5h,
				PeriodCost:  periodCost,
				PeriodQuota: periodQuota,
			}}, limits...)
		case !hasLimit || !limitDec.IsPositive() || !hasUsed:
			winSummary["state"] = vercelWindowStateUnavailable
			passUnreadable = true
		default:
			winSummary["state"] = vercelWindowStateActive
			winExhausted := usedDec.GreaterThanOrEqual(limitDec)
			rawRatio := usedDec.Div(limitDec).InexactFloat64()
			winRatio := clampUnitRatio(rawRatio)
			winStatus := "available"

			if winExhausted {
				passExhausted = true
				if allowCreditsFallback {
					winRatio = vercelCreditsFallbackUsageCap
					winStatus = "warning"
					worstReady = "warning"
				} else {
					winRatio = 1.0
					winStatus = "exhausted"
				}
			} else if winRatio >= WarningThresholdRatio {
				winStatus = "warning"
				worstReady = "warning"
			}

			var periodStart *time.Time
			if winResetAt != nil && winResetAt.After(now) {
				if winStartAt != nil && winStartAt.Before(*winResetAt) {
					periodStart = winStartAt
				} else if derived := PeriodStartFromReset(winResetAt, 5*time.Hour); derived != nil && derived.Before(*winResetAt) {
					periodStart = derived
				}
			}

			usedFloat := usedDec.InexactFloat64()
			if usedFloat < 0 {
				usedFloat = 0
			}
			limits = append([]QuotaLimitStatus{{
				Type:        QuotaLimitTypeToken,
				Status:      winStatus,
				UsageRatio:  winRatio,
				Ready:       IsReadyStatus(winStatus),
				NextResetAt: winResetAt,
				Window:      QuotaWindow5h,
				PeriodStart: periodStart,
				PeriodCost:  lo.ToPtr(usedFloat),
				PeriodQuota: lo.ToPtr(limitDec.InexactFloat64()),
			}}, limits...)
		}

		summary["window"] = winSummary
	}

	overall := worstReady
	if passExhausted && !allowCreditsFallback {
		overall = "exhausted"
	} else if passUnreadable && !passExhausted {
		overall = "unknown"
	}

	return vercelTokenPassEval{
		summary:    summary,
		limits:     limits,
		status:     overall,
		exhausted:  passExhausted,
		unreadable: passUnreadable,
	}, nil
}

func decodeOptionalObject[T any](raw json.RawMessage) (bool, T, error) {
	var zero T
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false, zero, nil
	}
	if trimmed[0] != '{' {
		return false, zero, fmt.Errorf("expected JSON object or null")
	}

	var out T
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return false, zero, err
	}
	return true, out, nil
}

func parseVercelDecimal(raw json.RawMessage) (decimal.Decimal, bool) {
	str, ok := parseVercelDecimalString(raw)
	if !ok {
		return decimal.Zero, false
	}

	val, err := decimal.NewFromString(str)
	if err != nil {
		return decimal.Zero, false
	}
	return val, true
}

func parseVercelDecimalString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}

	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", false
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return "", false
		}
		if _, err := decimal.NewFromString(s); err != nil {
			return "", false
		}
		return s, true
	}

	s := string(trimmed)
	if _, err := decimal.NewFromString(s); err != nil {
		return "", false
	}
	return s, true
}

func parseVercelTimestamp(raw *string) *time.Time {
	if raw == nil {
		return nil
	}
	s := strings.TrimSpace(*raw)
	if s == "" {
		return nil
	}
	if parsed, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return &parsed
	}
	if parsed, err := time.Parse(time.RFC3339, s); err == nil {
		return &parsed
	}
	return nil
}

func clampUnitRatio(v float64) float64 {
	if !isFiniteRatio(v) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
