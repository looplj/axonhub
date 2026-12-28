// 职责: 验证余额读取的方言锁策略与历史流水分页。
// 关联文件:
//   internal/server/biz/organization_wallet_read.go
//   internal/server/biz/organization_wallet.go

package biz

import (
	"testing"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"
)

func TestOrganizationWalletSnapshot(t *testing.T) {
	for _, d := range []string{dialect.Postgres, dialect.MySQL, dialect.SQLite} {
		q := sql.Dialect(d).Select("balance").From(sql.Table("organizations"))
		lockWalletBalance(q)
		query, _ := q.Query()
		if d == dialect.SQLite {
			require.NotContains(t, query, "FOR UPDATE")
		} else {
			require.Contains(t, query, "FOR UPDATE")
		}
	}
	f := setupOrganizations(t)
	for _, ref := range []string{"a", "b"} {
		_, err := f.service.RecordPayment(f.owner, f.org, UnitPayment{ref, "credit", 5})
		require.NoError(t, err)
	}
	latest, err := f.service.Wallet(f.admin, f.org, 0)
	require.NoError(t, err)
	require.Len(t, latest.Entries, 2)
	require.Equal(t, latest.Balance, latest.Entries[0].Balance)
	older, err := f.service.Wallet(f.admin, f.org, latest.Entries[0].ID)
	require.NoError(t, err)
	require.Len(t, older.Entries, 1)
	require.Equal(t, int64(10), older.Balance)
	require.Equal(t, int64(5), older.Entries[0].Balance)
}
