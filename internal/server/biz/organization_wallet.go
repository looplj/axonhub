// 职责: 以整数 unit 记录组织收支，并按组织和外部流水号去重。
// 关联文件:
//   internal/ent/schema/organization_entry.go
//   internal/server/biz/organization.go
//   internal/server/api/organization.go
// 注意事项: 调账与流水必须在同一事务提交。仅系统所有者可登记已确认的收支。

package biz

import (
	"context"
	"math"
	"regexp"
	"strings"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/organization"
	"github.com/looplj/axonhub/internal/ent/organizationentry"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

// Lowercase references keep uniqueness consistent across database collations.
var unitReference = regexp.MustCompile(`^[a-z0-9][a-z0-9._:-]{0,95}$`)

type UnitPayment struct {
	Reference string                 `json:"reference"`
	Kind      organizationentry.Kind `json:"kind"`
	Amount    int64                  `json:"amount"`
}

type UnitReceipt struct {
	ID      int    `json:"id"`
	Balance int64  `json:"balance"`
	Unit    string `json:"unit"`
}

func (s *OrganizationService) RecordPayment(ctx context.Context, id int, in UnitPayment) (UnitReceipt, error) {
	actor, err := s.owner(ctx)
	if err != nil {
		return UnitReceipt{}, err
	}
	if in.Amount <= 0 || strings.HasPrefix(in.Reference, "reservation:") || !unitReference.MatchString(in.Reference) || organizationentry.KindValidator(in.Kind) != nil {
		return UnitReceipt{}, xerrors.ValidationError("invalid payment kind, amount or reference")
	}
	var receipt UnitReceipt
	err = s.RunInTransaction(ctx, func(ctx context.Context) error {
		db := s.entFromContext(ctx)
		entry, err := authz.RunAsHost(ctx, db, "organization-payment", func(host context.Context) (*ent.OrganizationEntry, error) {
			previous, err := db.OrganizationEntry.Query().Where(organizationentry.OrganizationIDEQ(id), organizationentry.ReferenceEQ(in.Reference)).Only(host)
			if err == nil {
				if previous.Amount != in.Amount || previous.Kind != in.Kind {
					return nil, xerrors.AlreadyExistsError("payment reference")
				}
				return previous, nil
			}
			if !ent.IsNotFound(err) {
				return nil, err
			}
			org, err := db.Organization.Query().Where(organization.IDEQ(id), organization.ArchivedEQ(false)).Only(host)
			if err != nil {
				return nil, err
			}
			balance := org.Balance
			if in.Kind == organizationentry.KindDebit {
				if in.Amount > balance-org.HeldBalance {
					return nil, xerrors.ValidationError("insufficient unit balance")
				}
				balance -= in.Amount
			} else {
				if in.Amount > math.MaxInt64-balance {
					return nil, xerrors.ValidationError("unit balance overflow")
				}
				balance += in.Amount
			}
			n, err := db.Organization.Update().Where(organization.IDEQ(id), organization.ArchivedEQ(false), organization.BalanceEQ(org.Balance), organization.HeldBalanceEQ(org.HeldBalance)).SetBalance(balance).Save(host)
			if err != nil {
				return nil, err
			}
			if n != 1 {
				return nil, xerrors.NewCodedError(xerrors.ErrCodeAlreadyExists, "balance changed, retry with the same reference")
			}
			return db.OrganizationEntry.Create().SetOrganizationID(id).SetActorID(actor.ID).SetReference(in.Reference).SetKind(in.Kind).SetAmount(in.Amount).SetBalance(balance).Save(host)
		})
		if err != nil {
			return err
		}
		receipt = UnitReceipt{ID: entry.ID, Balance: entry.Balance, Unit: "unit"}
		return nil
	})
	if ent.IsConstraintError(err) {
		return UnitReceipt{}, xerrors.AlreadyExistsError("payment reference")
	}
	if err != nil {
		return UnitReceipt{}, err
	}
	return receipt, nil
}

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
