package objects

import (
	"fmt"
	"io"

	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

// CodexCreditPolicy applies only after the subscription quota is exhausted.
// The zero value keeps pre-policy channels opted out.
type CodexCreditPolicy string

const (
	CodexCreditDisabled         CodexCreditPolicy = ""
	CodexCreditFallbackOnly     CodexCreditPolicy = "fallback_only"
	CodexCreditContinuationOnly CodexCreditPolicy = "continuation_only"
	CodexCreditAlways           CodexCreditPolicy = "always"
)

func (p CodexCreditPolicy) MarshalGQL(w io.Writer) {
	switch p {
	case CodexCreditFallbackOnly:
		_, _ = io.WriteString(w, `"FALLBACK_ONLY"`)
	case CodexCreditContinuationOnly:
		_, _ = io.WriteString(w, `"CONTINUATION_ONLY"`)
	case CodexCreditAlways:
		_, _ = io.WriteString(w, `"ALWAYS"`)
	default:
		_, _ = io.WriteString(w, `"DISABLED"`)
	}
}

func (p *CodexCreditPolicy) UnmarshalGQL(value any) error {
	switch value {
	case "DISABLED":
		*p = CodexCreditDisabled
	case "FALLBACK_ONLY":
		*p = CodexCreditFallbackOnly
	case "CONTINUATION_ONLY":
		*p = CodexCreditContinuationOnly
	case "ALWAYS":
		*p = CodexCreditAlways
	default:
		return xerrors.ValidationError(fmt.Sprintf("invalid CodexCreditPolicy: %v", value))
	}
	return nil
}

type QuotaRoutingMode string

const (
	QuotaRoutingModeIgnoreQuota       QuotaRoutingMode = "ignore_quota"
	QuotaRoutingModeRemoveOnExhausted QuotaRoutingMode = "remove_on_exhausted"
	QuotaRoutingModeBackpressure      QuotaRoutingMode = "backpressure"
)

func (m QuotaRoutingMode) MarshalGQL(w io.Writer) {
	var value string
	switch m {
	case QuotaRoutingModeIgnoreQuota:
		value = "IGNORE_QUOTA"
	case QuotaRoutingModeRemoveOnExhausted:
		value = "REMOVE_ON_EXHAUSTED"
	case QuotaRoutingModeBackpressure:
		value = "BACKPRESSURE"
	default:
		if m == "" {
			value = "INHERIT"
		} else {
			value = "REMOVE_ON_EXHAUSTED"
		}
	}

	_, _ = io.WriteString(w, `"`+value+`"`)
}

func (m *QuotaRoutingMode) UnmarshalGQL(value any) error {
	str, ok := value.(string)
	if !ok {
		return fmt.Errorf("QuotaRoutingMode must be a string")
	}

	switch str {
	case "INHERIT":
		*m = ""
	case "IGNORE_QUOTA":
		*m = QuotaRoutingModeIgnoreQuota
	case "REMOVE_ON_EXHAUSTED":
		*m = QuotaRoutingModeRemoveOnExhausted
	case "BACKPRESSURE":
		*m = QuotaRoutingModeBackpressure
	default:
		return fmt.Errorf("invalid QuotaRoutingMode: %s", str)
	}

	return nil
}
