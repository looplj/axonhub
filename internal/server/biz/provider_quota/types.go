package provider_quota

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/looplj/axonhub/internal/ent"
)

// QuotaChecker checks quota status for a provider.
type QuotaChecker interface {
	// CheckQuota makes a minimal API request to get quota information and returns parsed quota data
	CheckQuota(ctx context.Context, channel *ent.Channel) (QuotaData, error)
	// SupportsChannel returns true if this checker supports the channel
	SupportsChannel(channel *ent.Channel) bool
}

// ErrInvalidCredentials marks provider credentials that can no longer produce
// a trustworthy quota response, so cached quota data must not be used.
var ErrInvalidCredentials = errors.New("provider quota credentials are invalid")

// ErrResetUnsupported is returned when a provider checker does not implement Resetter.
var ErrResetUnsupported = errors.New("provider quota reset is not supported")

// Reset is a provider-agnostic quota reset that can be consumed.
type Reset struct {
	Clears      []string `json:"clears,omitempty"`
	Recommended bool     `json:"recommended,omitempty"`
	Remaining   *int     `json:"remaining,omitempty"`
	Redeemable  *bool    `json:"redeemable,omitempty"`
	// UnavailableReason explains why Redeemable is false; empty when redeemable or unknown.
	UnavailableReason string `json:"unavailableReason,omitempty"`
	// UpstreamReason is the provider's own short reason code, kept for display.
	UpstreamReason string     `json:"upstreamReason,omitempty"`
	ID             string     `json:"id"`
	Status         string     `json:"status"`
	Type           string     `json:"type,omitempty"`
	GrantedAt      *time.Time `json:"grantedAt,omitempty"`
	ExpiresAt      *time.Time `json:"expiresAt,omitempty"`
	Title          string     `json:"title,omitempty"`
}

// ResetList describes a provider's optional reset capability and current resets.
type ResetList struct {
	IneligibleReason string     `json:"ineligibleReason,omitempty"`
	Eligible         *bool      `json:"eligible,omitempty"`
	CooldownUntil    *time.Time `json:"cooldownUntil,omitempty"`
	// WindowModels maps a reset window to the model whose weekly limit it clears.
	WindowModels map[string]string `json:"windowModels,omitempty"`
	Supported    bool              `json:"supported"`
	Resets       []Reset           `json:"resets"`
	Error        string            `json:"error,omitempty"`
}

// Resetter is an optional capability implemented by quota providers that can
// list and consume provider-managed quota resets.
type Resetter interface {
	ListResets(ctx context.Context, channel *ent.Channel) (ResetList, error)
	Reset(ctx context.Context, channel *ent.Channel) error
}

// SelectiveResetter can redeem a specific provider grant without changing the default reset behavior.
type SelectiveResetter interface {
	ResetSelected(ctx context.Context, channel *ent.Channel, resetID string) error
}

type QuotaLimitType string

const (
	QuotaLimitTypeImage             QuotaLimitType = "image"
	QuotaLimitTypeToken             QuotaLimitType = "token"
	QuotaLimitTypeSubscriptionCycle QuotaLimitType = "subscription_cycle"
	// QuotaLimitTypeSearch marks counters for capabilities AxonHub does not
	// route (Synthetic's hourly search requests). No request modality maps to
	// it, so EvaluateQuotaRouting/EffectiveStatus already ignore it, and
	// normalization.go keeps it out of the channel status and channel reset:
	// it is listed for the operator, never enforced.
	QuotaLimitTypeSearch QuotaLimitType = "search"
	// QuotaLimitTypeFreeEnergy marks provider promo allowances (NeuralWatt's
	// daily free energy). Like QuotaLimitTypeSearch, no request modality maps
	// to it: it is listed for the operator, never enforced — routing/
	// EffectiveStatus skip it and normalization.go keeps it out of the
	// channel status and the overall NextResetAt via displayOnlyLimitTypes.
	QuotaLimitTypeFreeEnergy QuotaLimitType = "free_energy"
)

// ApertisDefaultBaseURL is the default base URL for the Apertis API.
const ApertisDefaultBaseURL = "https://api.apertis.ai"

// ZenmuxDefaultBaseURL is the default base URL for the ZenMux API.
const ZenmuxDefaultBaseURL = "https://zenmux.ai"

type QuotaLimitStatus struct {
	Type        QuotaLimitType `json:"type"`
	Status      string         `json:"status"`
	UsageRatio  float64        `json:"usage_ratio"`
	Ready       bool           `json:"ready"`
	NextResetAt *time.Time     `json:"next_reset_at"`

	// AvailabilityGroup identifies alternative capacity sources that should be
	// aggregated with OR semantics for routing decisions.
	AvailabilityGroup string `json:"availability_group,omitempty"`

	// Window identifies the limit window this status describes ("5h", "7d",
	// "weekly", ...). Providers report several limits of the same
	// QuotaLimitType, so this is what tells them apart in the UI.
	Window string `json:"window,omitempty"`

	// Account identifies the credential a limit belongs to when one channel
	// draws from several accounts (one API key per account). It is a display
	// label and never holds a credential.
	Account string `json:"account,omitempty"`

	// PeriodStart is the beginning of the window UsageRatio covers. Checkers
	// fill it whenever the window length is known (either reported by the
	// provider or fixed by the plan); it is what makes the usage-log cost
	// aggregation below possible.
	PeriodStart *time.Time `json:"period_start,omitempty"`

	// PeriodCost is the money spent in the period on this channel: either the
	// cost accumulated in [PeriodStart, now) according to AxonHub usage logs
	// (filled by the quota service) or the provider's own figure for the
	// period (Synthetic's weekly credits), set by the checker.
	PeriodCost *float64 `json:"period_cost,omitempty"`

	// PeriodQuota is the total money quota of the period: either derived from
	// PeriodCost and UsageRatio (see EstimatePeriodQuota) or reported directly
	// by providers that bill in money (Synthetic's maxCredits).
	PeriodQuota *float64 `json:"period_quota,omitempty"`

	// Models restricts this limit to an explicit case-insensitive set of actual
	// model IDs when non-empty (e.g. Token Pass-eligible models on a mixed channel).
	Models []string `json:"models,omitempty"`

	// ExcludeModels restricts this limit to models NOT in the case-insensitive
	// set when non-empty (e.g. non-Token-Pass paid models gated by Credits).
	ExcludeModels []string `json:"exclude_models,omitempty"`
}

// QuotaData is the unified quota data structure.
type QuotaData struct {
	Status       string             `json:"status"` // available, warning, exhausted, unknown
	ProviderType string             `json:"provider_type"`
	RawData      map[string]any     `json:"raw_data"`
	NextResetAt  *time.Time         `json:"next_reset_at"` // Next quota reset timestamp
	Ready        bool               `json:"ready"`         // True if status is available or warning
	Limits       []QuotaLimitStatus `json:"limits"`
	Balances     []QuotaBalance     `json:"balances,omitempty"`
	Resets       *ResetList         `json:"resets,omitempty"`

	// APIKeyQuotas is the per-credential view of a channel that draws from
	// several independent quota accounts (one API key per account). It is an
	// in-process result serialized explicitly by the quota service under
	// provider-agnostic keys; JSON marshaling never emits it directly, so a
	// checker payload cannot leak a credential.
	APIKeyQuotas []APIKeyQuota `json:"-"`
}

// APIKeyQuota is one provider-reported quota result for a single configured
// API key of a channel.
//
// It exists because a channel may carry several keys that belong to different
// quota accounts: the channel status has to OR them for routing, and each
// individual disable has to be attributable to the provider observation that
// produced it.
type APIKeyQuota struct {
	Key           string    `json:"-"` // exact configured key; never persisted/exported
	Ref           string    `json:"-"` // full SHA-256 hex digest of Key
	Index         int       `json:"-"` // one-based position in GetAllAPIKeys()
	Suffix        string    `json:"-"` // last four runes only if length > 4
	Disabled      bool      `json:"-"`
	QuotaDisabled bool      `json:"-"`
	ErrorCode     string    `json:"-"` // "check_failed" when fetch fails; empty otherwise
	ObservationID string    `json:"-"` // unique identifier assigned once when the upstream observation arrives
	ObservedAt    time.Time `json:"-"` // wall-clock instant assigned once when the upstream observation arrives
	Data          QuotaData `json:"-"` // one key's normalized result; no nested APIKeyQuotas
}

// QuotaBalance is a provider-reported account amount that is not a usage
// window, such as a prepaid credit balance. The UI renders it as money instead
// of a percentage bar.
type QuotaBalance struct {
	// Account labels the credential an amount belongs to when one channel
	// draws from several accounts (the same role as QuotaLimitStatus.Account).
	// It is a display label and never holds a credential.
	Account  string   `json:"account,omitempty"`
	Currency string   `json:"currency,omitempty"`
	Total    float64  `json:"total"`
	Granted  *float64 `json:"granted,omitempty"`
	ToppedUp *float64 `json:"topped_up,omitempty"`
}

// WarningThresholdRatio is the usage ratio at which a channel transitions to "warning" status.
const WarningThresholdRatio = 0.8

// Well-known limit window identifiers. Providers name their windows
// differently; these are the normalized labels the UI renders.
const (
	QuotaWindow5h         = "5h"
	QuotaWindow7d         = "7d"
	QuotaWindow30d        = "30d"
	QuotaWindowDaily      = "daily"
	QuotaWindowWeekly     = "weekly"
	QuotaWindowMonthly    = "monthly"
	QuotaWindowPrimary    = "primary"
	QuotaWindowSecondary  = "secondary"
	QuotaWindowPayAsYouGo = "pay_as_you_go"
	QuotaWindowCredits    = "credits"
	QuotaWindowCycle      = "cycle"
)

// EstimatePeriodQuota derives the total money quota of a limit period from the
// cost already spent in it: a period that cost `periodCost` while the provider
// reports `usageRatio` of the quota consumed is worth periodCost/usageRatio in
// total. It reports false when the inputs cannot support an estimate.
func EstimatePeriodQuota(periodCost float64, usageRatio float64) (float64, bool) {
	if periodCost <= 0 || math.IsNaN(periodCost) || math.IsInf(periodCost, 0) ||
		usageRatio <= 0 || math.IsNaN(usageRatio) || math.IsInf(usageRatio, 0) {
		return 0, false
	}

	total := periodCost / usageRatio
	if math.IsNaN(total) || math.IsInf(total, 0) {
		return 0, false
	}

	return total, true
}

// FillPeriodQuota recomputes PeriodQuota from PeriodCost and UsageRatio,
// clearing it when no estimate can be made.
func (l *QuotaLimitStatus) FillPeriodQuota() {
	l.PeriodQuota = nil

	if l.PeriodCost == nil {
		return
	}

	if quota, ok := EstimatePeriodQuota(*l.PeriodCost, l.UsageRatio); ok {
		l.PeriodQuota = &quota
	}
}

// FillPeriodQuotas refreshes the period quota estimate of every limit.
func (d *QuotaData) FillPeriodQuotas() {
	for i := range d.Limits {
		d.Limits[i].FillPeriodQuota()
	}
}

// NormalizeQuotaWindowLabel maps a window length onto a well-known window
// label, returning "" when the length matches none of them.
func NormalizeQuotaWindowLabel(window time.Duration) string {
	switch window {
	case 5 * time.Hour:
		return QuotaWindow5h
	case 24 * time.Hour:
		return QuotaWindowDaily
	case 7 * 24 * time.Hour:
		return QuotaWindow7d
	case 30 * 24 * time.Hour:
		return QuotaWindow30d
	default:
		return ""
	}
}

// PeriodStartFromReset returns the start of the window that ends at
// nextResetAt and lasts for window. It returns nil when either input is
// missing, which is the signal that no period cost can be aggregated.
func PeriodStartFromReset(nextResetAt *time.Time, window time.Duration) *time.Time {
	if nextResetAt == nil || window <= 0 {
		return nil
	}

	start := nextResetAt.Add(-window)

	return &start
}

// PeriodStartFromMonthlyReset returns the start of the month-long window that
// ends at nextResetAt. The reset day is clamped to the previous month's last
// day because time.Time.AddDate normalizes invalid dates forward.
func PeriodStartFromMonthlyReset(nextResetAt *time.Time) *time.Time {
	if nextResetAt == nil {
		return nil
	}

	year, month, day := nextResetAt.Date()
	lastDayOfPreviousMonth := time.Date(year, month, 0, 0, 0, 0, 0, nextResetAt.Location()).Day()
	if day > lastDayOfPreviousMonth {
		day = lastDayOfPreviousMonth
	}

	start := time.Date(
		year,
		month-1,
		day,
		nextResetAt.Hour(),
		nextResetAt.Minute(),
		nextResetAt.Second(),
		nextResetAt.Nanosecond(),
		nextResetAt.Location(),
	)

	return &start
}

func RequestModality(isImageRequest bool) QuotaLimitType {
	if isImageRequest {
		return QuotaLimitTypeImage
	}
	return QuotaLimitTypeToken
}

func IsReadyStatus(status string) bool {
	return status == "available" || status == "warning"
}

func NewTokenLimitStatus(status string, usageRatio float64, nextResetAt *time.Time) QuotaLimitStatus {
	return QuotaLimitStatus{
		Type:        QuotaLimitTypeToken,
		Status:      status,
		UsageRatio:  usageRatio,
		Ready:       IsReadyStatus(status),
		NextResetAt: nextResetAt,
	}
}

// WithWindow labels a limit with its window identifier and derives the period
// start from the limit's reset time. A zero window length only sets the label,
// which is the right behavior for windows whose length the provider does not
// report.
func (l QuotaLimitStatus) WithWindow(name string, window time.Duration) QuotaLimitStatus {
	l.Window = name
	l.PeriodStart = PeriodStartFromReset(l.NextResetAt, window)

	return l
}
