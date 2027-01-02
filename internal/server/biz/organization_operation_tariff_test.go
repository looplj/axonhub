// 职责: 验证附加操作的固定 unit tariff 选择与策略校验。
// 关联文件:
//   internal/server/biz/organization_billing.go

package biz

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReservationTariffUsesOperationRateForAdditionalOperations(t *testing.T) {
	p := BillingPolicy{
		Tariffs:          map[string]int64{"model": 11},
		OperationTariffs: map[string]int64{"image": 7, "embedding": 5},
	}
	rate, token, operation, err := reservationTariff(p, "model", "image")
	require.NoError(t, err)
	require.Equal(t, int64(7), rate)
	require.False(t, token)
	require.True(t, operation)

	rate, token, operation, err = reservationTariff(p, "model", "chat")
	require.NoError(t, err)
	require.Equal(t, int64(11), rate)
	require.False(t, token)
	require.False(t, operation)
}

func TestNormalizePolicyRejectsAmbiguousOperationTariffs(t *testing.T) {
	for _, operation := range []string{"", " chat", "chat", "stream_chat"} {
		_, err := normalizePolicy(BillingPolicy{OperationTariffs: map[string]int64{operation: 1}})
		require.Error(t, err, operation)
	}
	_, err := normalizePolicy(BillingPolicy{OperationTariffs: map[string]int64{"image": 0}})
	require.Error(t, err)
}
