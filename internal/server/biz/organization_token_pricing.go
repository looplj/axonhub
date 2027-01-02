// 职责: 校验组织的按 token 计价策略并提供管理员报价。
//
// 关联文件:
//
//	internal/server/biz/organization_billing.go
//	internal/server/api/organization.go
//	internal/ent/schema/usage_log.go
//
// 注意事项:
//
//	金额使用精确整数 unit。总 token 数必须与输入和输出之和一致。
package biz

import (
	"context"
	"slices"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent/usagelog"

	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

const maxExactUnits int64 = 1<<53 - 1

// TokenTariff prices each input and output token in integer units.
// MaxTokens bounds the sum of input and output tokens for a reservation.
type TokenTariff struct {
	InputUnit  int64 `json:"inputUnit"`
	OutputUnit int64 `json:"outputUnit"`
	MaxTokens  int64 `json:"maxTokens"`
}

// TokenUsage describes the complete token counts reported for one operation.
type TokenUsage struct {
	Input  int64 `json:"input"`
	Output int64 `json:"output"`
	Total  int64 `json:"total"`
}

func (t TokenTariff) valid() bool {
	if t.InputUnit <= 0 || t.OutputUnit <= 0 || t.MaxTokens <= 0 {
		return false
	}
	highest := max(t.InputUnit, t.OutputUnit)
	return highest <= maxExactUnits && t.MaxTokens <= maxExactUnits/highest
}

// MaximumUnits returns the conservative hold required for this tariff.
func (t TokenTariff) MaximumUnits() (int64, error) {
	if !t.valid() {
		return 0, xerrors.ValidationError("invalid token tariff")
	}
	return max(t.InputUnit, t.OutputUnit) * t.MaxTokens, nil
}

// QuoteUnits rejects incomplete, inconsistent, and out-of-bound usage.
func (t TokenTariff) QuoteUnits(usage TokenUsage) (int64, error) {
	if !t.valid() || usage.Input < 0 || usage.Output < 0 || usage.Total <= 0 ||
		usage.Total > t.MaxTokens || usage.Input > usage.Total || usage.Output != usage.Total-usage.Input {
		return 0, xerrors.ValidationError("invalid token usage or tariff")
	}
	return usage.Input*t.InputUnit + usage.Output*t.OutputUnit, nil
}

// QuoteTokenUnits lets an organization administrator preview a configured tariff.
func (s *OrganizationService) QuoteTokenUnits(ctx context.Context, org int, model string, usage TokenUsage) (int64, error) {
	policy, err := s.BillingPolicy(ctx, org)
	if err != nil {
		return 0, err
	}
	tariff, ok := policy.TokenTariffs[model]
	if !ok {
		return 0, xerrors.ValidationError("missing token tariff")
	}
	return tariff.QuoteUnits(usage)
}

// QuoteRecordedUsage previews the current tariff without mutating the wallet.
// Never take the model or reported token counts from the HTTP caller.
func (s *OrganizationService) QuoteRecordedUsage(ctx context.Context, org, projectID, usageID int) (int64, error) {
	access, err := s.admin(ctx, org)
	if err != nil {
		return 0, err
	}
	if !slices.Contains(access.ProjectIDs, projectID) {
		return 0, xerrors.ForbiddenError("project is outside organization")
	}
	row, err := s.entFromContext(ctx).UsageLog.Query().Where(usagelog.ProjectIDEQ(projectID), usagelog.IDEQ(usageID)).
		Select(usagelog.FieldModelID, usagelog.FieldPromptTokens, usagelog.FieldCompletionTokens, usagelog.FieldTotalTokens).
		Only(contexts.WithProjectUser(ctx, projectID))
	if err != nil {
		return 0, err
	}
	return s.QuoteTokenUnits(ctx, org, row.ModelID, TokenUsage{Input: row.PromptTokens, Output: row.CompletionTokens, Total: row.TotalTokens})
}
