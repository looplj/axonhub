// 职责: 在同一事务中读取组织余额与分页流水，按调用者权限隐藏敏感字段。
// 关联文件:
//   internal/server/biz/organization_wallet.go
//   internal/server/biz/organization.go
//   internal/server/api/organization.go
// 注意事项: 写入流水前必须先更新组织余额行，以便读写双方使用同一行锁。

package biz

import (
	"context"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/organization"
	"github.com/looplj/axonhub/internal/ent/organizationentry"
)

type OrganizationWallet struct {
	Balance int64                    `json:"balance"`
	Unit    string                   `json:"unit"`
	Entries []*ent.OrganizationEntry `json:"entries"`
}

func (s *OrganizationService) Wallet(ctx context.Context, id, before int) (OrganizationWallet, error) {
	if _, err := s.admin(ctx, id); err != nil {
		return OrganizationWallet{}, err
	}
	caller, _ := contexts.GetUser(ctx)
	var wallet OrganizationWallet
	err := s.RunInTransaction(ctx, func(txctx context.Context) error {
		db := s.entFromContext(txctx)
		var err error
		wallet, err = authz.RunAsHost(txctx, db, "organization-wallet", func(host context.Context) (OrganizationWallet, error) {
			// READ COMMITTED can change snapshots between statements. Writers
			// update this row before appending entries in the same transaction.
			balance := db.Organization.Query().Where(organization.IDEQ(id))
			balance.Modify(lockWalletBalance)
			org, err := balance.Only(host)
			if err != nil {
				return OrganizationWallet{}, err
			}
			q := db.OrganizationEntry.Query().Where(organizationentry.OrganizationIDEQ(id))
			if !caller.IsOwner {
				q.Select(organizationentry.FieldID, organizationentry.FieldOrganizationID, organizationentry.FieldCreatedAt, organizationentry.FieldKind, organizationentry.FieldAmount, organizationentry.FieldBalance)
			}
			if before > 0 {
				q.Where(organizationentry.IDLT(before))
			}
			entries, err := q.Order(ent.Desc(organizationentry.FieldID)).Limit(100).All(host)
			return OrganizationWallet{Balance: org.Balance, Unit: "unit", Entries: entries}, err
		})
		return err
	})
	return wallet, err
}

func lockWalletBalance(q *sql.Selector) {
	if q.Dialect() != dialect.SQLite {
		q.ForUpdate()
	}
}
