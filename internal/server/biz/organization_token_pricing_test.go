// 职责: 验证组织 token 报价的边界和权限。
//
// 关联文件:
//
//	internal/server/biz/organization_token_pricing.go
//	internal/server/biz/organization_billing.go
package biz

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTokenTariffQuotes(t *testing.T) {
	tariff := TokenTariff{InputUnit: 2, OutputUnit: 5, MaxTokens: 10}
	maximum, err := tariff.MaximumUnits()
	require.NoError(t, err)
	require.EqualValues(t, 50, maximum)
	quote, err := tariff.QuoteUnits(TokenUsage{Input: 4, Output: 3, Total: 7})
	require.NoError(t, err)
	require.EqualValues(t, 23, quote)
	for _, usage := range []TokenUsage{
		{},
		{Input: -1, Output: 2, Total: 1},
		{Input: 1, Output: 2, Total: 4},
		{Input: 10, Output: 1, Total: 11},
		{Input: maxExactUnits, Output: 1, Total: 1},
	} {
		_, err := tariff.QuoteUnits(usage)
		require.Error(t, err)
	}
	for _, invalid := range []TokenTariff{
		{},
		{InputUnit: -1, OutputUnit: 1, MaxTokens: 1},
		{InputUnit: maxExactUnits, OutputUnit: 1, MaxTokens: 2},
	} {
		_, err := invalid.MaximumUnits()
		require.Error(t, err)
	}
}

func TestOrganizationTokenQuote(t *testing.T) {
	f, _ := setupReservation(t)
	tariff := TokenTariff{InputUnit: 2, OutputUnit: 5, MaxTokens: 10}
	policy := BillingPolicy{TokenTariffs: map[string]TokenTariff{"model": tariff}}
	require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, policy))
	usage := TokenUsage{Input: 4, Output: 3, Total: 7}
	quote, err := f.service.QuoteTokenUnits(f.owner, f.org, "model", usage)
	require.NoError(t, err)
	require.EqualValues(t, 23, quote)
	_, err = f.service.QuoteTokenUnits(f.member, f.org, "model", usage)
	require.Error(t, err)
	policy.Tariffs = map[string]int64{"model": 1}
	require.Error(t, f.service.SetBillingPolicy(f.owner, f.org, policy))
}

func TestOrganizationRecordedUsageQuote(t *testing.T) {
	f, _ := setupReservation(t)
	require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, BillingPolicy{TokenTariffs: map[string]TokenTariff{"model": {InputUnit: 2, OutputUnit: 5, MaxTokens: 10}}}))
	row := f.db.UsageLog.Create().SetProjectID(f.first).SetRequestID(1).SetModelID("model").SetPromptTokens(4).SetCompletionTokens(3).SetTotalTokens(7).SaveX(f.setup)
	units, err := f.service.QuoteRecordedUsage(f.owner, f.org, f.first, row.ID)
	require.NoError(t, err)
	require.EqualValues(t, 23, units)
	_, err = f.service.QuoteRecordedUsage(f.owner, f.org, f.other, row.ID)
	require.Error(t, err)
	_, err = f.service.QuoteRecordedUsage(f.owner, f.org, f.second, row.ID)
	require.Error(t, err)
	_, err = f.service.QuoteRecordedUsage(f.member, f.org, f.first, row.ID)
	require.Error(t, err)
	require.EqualValues(t, 100, f.db.Organization.GetX(f.setup, f.org).Balance)
}
