// 职责: 定义组织计费策略的固定时间窗口额度及其验证规则。
// 关联文件:
//   internal/server/biz/organization_billing.go
//   internal/server/biz/organization_window_quota_test.go
// 注意事项: 窗口按 Unix 秒对齐；未结束的预留跨窗口占额。组用量按当前成员分组归属，
// 因此成员换组时，其历史结算与预留一并转入新组。

package biz

import (
	"time"

	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

type QuotaScope string

const (
	QuotaOrganization QuotaScope = "organization"
	QuotaGroup        QuotaScope = "group"
	QuotaUser         QuotaScope = "user"
)

// WindowQuota adds a fixed window to the existing cumulative limits. A user
// quota applies independently to every user; a group quota covers the members
// currently assigned to GroupID. Zero windows means no additional limits.
type WindowQuota struct {
	Scope         QuotaScope `json:"scope"`
	GroupID       string     `json:"groupID,omitempty"`
	WindowSeconds int64      `json:"windowSeconds"`
	Limit         int64      `json:"limit"`
}

func validateWindowQuotas(quotas []WindowQuota, groups map[string]bool) error {
	type key struct {
		scope   QuotaScope
		group   string
		seconds int64
	}
	seen := make(map[key]bool, len(quotas))
	for _, q := range quotas {
		if q.WindowSeconds <= 0 || q.WindowSeconds > 365*24*60*60 || q.Limit <= 0 || q.Limit > 1<<53-1 {
			return xerrors.ValidationError("invalid window quota duration or limit")
		}
		switch q.Scope {
		case QuotaOrganization, QuotaUser:
			if q.GroupID != "" {
				return xerrors.ValidationError("unexpected window quota group")
			}
		case QuotaGroup:
			if q.GroupID == "" || !groups[q.GroupID] {
				return xerrors.ValidationError("unknown window quota group")
			}
		default:
			return xerrors.ValidationError("invalid window quota scope")
		}
		k := key{q.Scope, q.GroupID, q.WindowSeconds}
		if seen[k] {
			return xerrors.ValidationError("duplicate window quota")
		}
		seen[k] = true
	}
	return nil
}

type windowUsage struct {
	quota                 WindowQuota
	start, end, remaining int64
}

func applicableWindows(quotas []WindowQuota, group string, now time.Time) []windowUsage {
	var windows []windowUsage
	for _, q := range quotas {
		if q.Scope == QuotaGroup && q.GroupID != group {
			continue
		}
		// Normalize the remainder for dates before the Unix epoch as well.
		seconds := now.Unix()
		remainder := seconds % q.WindowSeconds
		if remainder < 0 {
			remainder += q.WindowSeconds
		}
		start := seconds - remainder
		windows = append(windows, windowUsage{quota: q, start: start, end: start + q.WindowSeconds, remaining: q.Limit})
	}
	return windows
}
