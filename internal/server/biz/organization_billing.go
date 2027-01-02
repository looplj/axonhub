// 职责: 为组织提供 unit 额度策略、成员访问组和请求级预留结算。
// 关联文件:
//   internal/ent/schema/organization.go
//   internal/ent/schema/organization_reservation.go
//   internal/server/biz/organization_wallet.go
//   internal/server/api/organization.go
// 注意事项: 预留先占用 held_balance，只有结算才写入收支流水。所有金额均为非负整数 unit。

package biz

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"entgo.io/ent/dialect/sql"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/organization"
	"github.com/looplj/axonhub/internal/ent/organizationproject"
	"github.com/looplj/axonhub/internal/ent/organizationreservation"
	"github.com/looplj/axonhub/internal/ent/userproject"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

type AccessGroup struct {
	ID     string   `json:"id"`
	Models []string `json:"models,omitempty"`
}
type MemberLimit struct {
	UserID  int    `json:"userID"`
	GroupID string `json:"groupID"`
	Limit   int64  `json:"limit"`
}
type BillingPolicy struct {
	Tariffs      map[string]int64 `json:"tariffs"`
	Groups       []AccessGroup    `json:"accessGroups"`
	MemberLimits []MemberLimit    `json:"memberLimits"`
}
type ReservationInput struct {
	OrganizationID int    `json:"-"`
	ReservationID  string `json:"reservationID"`
	UserID         int    `json:"userID"`
	ProjectID      int    `json:"projectID"`
	Model          string `json:"model"`
	Amount         int64  `json:"amount"`
}
type ReservationResult struct {
	ID     string `json:"reservationID"`
	Status string `json:"status"`
	Amount int64  `json:"amount"`
	Unit   string `json:"unit"`
}

func normalizePolicy(p BillingPolicy) (BillingPolicy, error) {
	if p.Tariffs == nil {
		p.Tariffs = map[string]int64{}
	}
	seen := map[string]bool{}
	for id, amount := range p.Tariffs {
		if strings.TrimSpace(id) == "" || amount < 0 {
			return BillingPolicy{}, xerrors.ValidationError("tariffs must have non-negative unit amounts")
		}
	}
	for _, g := range p.Groups {
		if g.ID == "" || seen[g.ID] {
			return BillingPolicy{}, xerrors.ValidationError("access group IDs must be unique")
		}
		seen[g.ID] = true
	}
	memberLimitUsers := map[int]bool{}
	for _, m := range p.MemberLimits {
		if m.UserID <= 0 || m.Limit < 0 || (m.GroupID != "" && !seen[m.GroupID]) {
			return BillingPolicy{}, xerrors.ValidationError("invalid member limit")
		}
		if memberLimitUsers[m.UserID] {
			return BillingPolicy{}, xerrors.ValidationError("member limits must have unique users")
		}
		memberLimitUsers[m.UserID] = true
	}
	return p, nil
}

func (s *OrganizationService) BillingPolicy(ctx context.Context, id int) (BillingPolicy, error) {
	if _, err := s.admin(ctx, id); err != nil {
		return BillingPolicy{}, err
	}
	db := s.entFromContext(ctx)
	org, err := authz.RunAsHost(ctx, db, "organization-billing-read", func(host context.Context) (*ent.Organization, error) { return db.Organization.Get(host, id) })
	if err != nil {
		return BillingPolicy{}, err
	}
	var p BillingPolicy
	if len(org.BillingPolicy) > 0 {
		if err := decodeBillingPolicy(org.BillingPolicy, &p); err != nil {
			return BillingPolicy{}, xerrors.ValidationError("invalid billing policy")
		}
	}
	return normalizePolicy(p)
}

func decodeBillingPolicy(raw map[string]any, out *BillingPolicy) error {
	// Ent scans untyped JSON numbers as float64. Read older objects directly.
	if encoded, ok := raw["policyV1"].(string); ok {
		return json.Unmarshal([]byte(encoded), out)
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (s *OrganizationService) SetBillingPolicy(ctx context.Context, id int, p BillingPolicy) error {
	if _, err := s.owner(ctx); err != nil {
		return err
	}
	p, err := normalizePolicy(p)
	if err != nil {
		return err
	}
	// Reservations require positive units. Keep legacy zero tariffs readable for correction.
	for _, rate := range p.Tariffs {
		if rate == 0 {
			return xerrors.ValidationError("tariffs must have positive unit amounts")
		}
	}
	return s.RunInTransaction(ctx, func(ctx context.Context) error {
		db := s.entFromContext(ctx)
		_, runErr := authz.RunAsHost(ctx, db, "organization-billing-write", func(host context.Context) (struct{}, error) {
			org, err := db.Organization.Get(host, id)
			if err != nil {
				return struct{}{}, err
			}
			_ = org
			raw, err := mapBillingPolicy(p)
			if err != nil {
				return struct{}{}, err
			}
			_, err = db.Organization.UpdateOneID(id).SetBillingPolicy(raw).Save(host)
			return struct{}{}, err
		})
		return runErr
	})
}

func mapBillingPolicy(p BillingPolicy) (map[string]any, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	return map[string]any{"policyV1": string(b)}, nil
}

func (s *OrganizationService) Reserve(ctx context.Context, in ReservationInput) (ReservationResult, error) {
	if strings.HasPrefix(in.ReservationID, "gateway:") {
		return ReservationResult{}, xerrors.ValidationError("reserved reservation ID prefix")
	}
	actor, err := s.actor(ctx)
	if err != nil {
		return ReservationResult{}, err
	}
	if in.UserID == 0 {
		in.UserID = actor.ID
	}
	if in.UserID != actor.ID {
		return ReservationResult{}, xerrors.ForbiddenError("a user may reserve only their own member quota")
	}
	return s.reserveForUser(ctx, in)
}

// ReserveForUser is used by the authenticated request pipeline after the API key has been resolved.
func (s *OrganizationService) ReserveForUser(ctx context.Context, in ReservationInput) (ReservationResult, error) {
	return s.reserveForUser(ctx, in)
}

func (s *OrganizationService) reserveForUser(ctx context.Context, in ReservationInput) (ReservationResult, error) {
	if in.OrganizationID <= 0 || in.ReservationID == "" || in.ProjectID <= 0 || strings.TrimSpace(in.Model) == "" || in.Amount <= 0 {
		return ReservationResult{}, xerrors.ValidationError("invalid reservation")
	}
	var out ReservationResult
	err := s.RunInTransaction(ctx, func(ctx context.Context) error {
		db := s.entFromContext(ctx)
		_, runErr := authz.RunAsHost(ctx, db, "organization-reserve", func(host context.Context) (struct{}, error) {
			existing, e := db.OrganizationReservation.Query().Where(organizationreservation.ReservationIDEQ(in.ReservationID)).Only(host)
			if e == nil {
				if existing.OrganizationID != in.OrganizationID || existing.MemberID != in.UserID || existing.ProjectID != in.ProjectID || existing.Model != in.Model || existing.Amount != in.Amount {
					return struct{}{}, xerrors.AlreadyExistsError("reservation ID with different terms")
				}
				out = ReservationResult{existing.ReservationID, string(existing.Status), existing.Amount, "unit"}
				return struct{}{}, nil
			}
			if !ent.IsNotFound(e) {
				return struct{}{}, e
			}
			o, e := db.Organization.Query().Where(organization.IDEQ(in.OrganizationID), organization.ArchivedEQ(false)).Only(host)
			if e != nil {
				return struct{}{}, e
			}
			if !db.OrganizationProject.Query().Where(organizationproject.OrganizationIDEQ(o.ID), organizationproject.ProjectIDEQ(in.ProjectID)).ExistX(host) {
				return struct{}{}, xerrors.NotFoundError("organization project")
			}
			if !db.UserProject.Query().Where(userproject.UserIDEQ(in.UserID), userproject.ProjectIDEQ(in.ProjectID)).ExistX(host) {
				return struct{}{}, xerrors.ForbiddenError("organization member is not assigned to the project")
			}
			if o.Balance-o.HeldBalance < in.Amount {
				return struct{}{}, xerrors.ValidationError("insufficient available unit balance")
			}
			p := BillingPolicy{}
			if len(o.BillingPolicy) > 0 {
				if e = decodeBillingPolicy(o.BillingPolicy, &p); e != nil {
					return struct{}{}, e
				}
			}
			if rate, ok := p.Tariffs[in.Model]; ok && rate > 0 && in.Amount < rate {
				return struct{}{}, xerrors.ValidationError("reservation is below the configured tariff")
			}
			if len(p.Groups) > 0 {
				allowed := false
				for _, limit := range p.MemberLimits {
					if limit.UserID == in.UserID {
						for _, group := range p.Groups {
							if group.ID == limit.GroupID {
								for _, model := range group.Models {
									if model == in.Model {
										allowed = true
									}
								}
							}
						}
					}
				}
				if !allowed {
					return struct{}{}, xerrors.ForbiddenError("model is outside the member access group")
				}
			}
			var memberLimit int64
			for _, m := range p.MemberLimits {
				if m.UserID == in.UserID && m.Limit > 0 && (memberLimit == 0 || m.Limit < memberLimit) {
					memberLimit = m.Limit
				}
			}
			if memberLimit > 0 {
				var totals []int64
				e := db.OrganizationReservation.Query().Where(
					organizationreservation.OrganizationIDEQ(o.ID),
					organizationreservation.MemberIDEQ(in.UserID),
					organizationreservation.StatusIn(organizationreservation.StatusPending, organizationreservation.StatusSettled),
				).Aggregate(func(*sql.Selector) string {
					return "COALESCE(SUM(CASE WHEN status = 'pending' THEN amount ELSE settled_amount END), 0)"
				}).Scan(host, &totals)
				if e != nil {
					return struct{}{}, e
				}
				used := totals[0]
				if used > memberLimit-in.Amount {
					return struct{}{}, xerrors.ValidationError("member credit limit exceeded")
				}
			}
			if _, e = db.Organization.UpdateOneID(o.ID).Where(organization.BalanceEQ(o.Balance), organization.HeldBalanceEQ(o.HeldBalance)).AddHeldBalance(in.Amount).Save(host); e != nil {
				return struct{}{}, e
			}
			r, e := db.OrganizationReservation.Create().SetReservationID(in.ReservationID).SetOrganizationID(o.ID).SetMemberID(in.UserID).SetProjectID(in.ProjectID).SetModel(in.Model).SetAmount(in.Amount).Save(host)
			if e != nil {
				return struct{}{}, e
			}
			out = ReservationResult{r.ReservationID, string(r.Status), r.Amount, "unit"}
			return struct{}{}, nil
		})
		return runErr
	})
	if ent.IsConstraintError(err) {
		return ReservationResult{}, xerrors.AlreadyExistsError("reservation ID")
	}
	return out, err
}

func (s *OrganizationService) Settle(ctx context.Context, reservationID string, amount int64) error {
	return s.finishReservation(ctx, reservationID, amount, organizationreservation.StatusSettled)
}

func (s *OrganizationService) Release(ctx context.Context, reservationID string) error {
	return s.finishReservation(ctx, reservationID, 0, organizationreservation.StatusReleased)
}

// FinishForUser lets the member that created a public reservation close it.
func (s *OrganizationService) FinishForUser(ctx context.Context, reservationID string, amount int64, release bool) error {
	actor, err := s.actor(ctx)
	if err != nil {
		return err
	}
	if strings.HasPrefix(reservationID, "gateway:") {
		return xerrors.ForbiddenError("gateway reservations can only be finished by the gateway")
	}
	db := s.entFromContext(ctx)
	reservation, err := authz.RunAsHost(ctx, db, "organization-reservation-owner", func(host context.Context) (*ent.OrganizationReservation, error) {
		return db.OrganizationReservation.Query().Where(organizationreservation.ReservationIDEQ(reservationID)).Only(host)
	})
	if err != nil {
		return err
	}
	if reservation.MemberID != actor.ID {
		return xerrors.ForbiddenError("reservation owner required")
	}
	if release {
		return s.Release(ctx, reservationID)
	}
	return s.Settle(ctx, reservationID, amount)
}

func (s *OrganizationService) finishReservation(ctx context.Context, id string, amount int64, status organizationreservation.Status) error {
	var err error
	for range 3 {
		err = s.finishReservationOnce(ctx, id, amount, status)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return err
}

func (s *OrganizationService) finishReservationOnce(ctx context.Context, id string, amount int64, status organizationreservation.Status) error {
	if id == "" || amount < -1 {
		return xerrors.ValidationError("invalid reservation settlement")
	}
	return s.RunInTransaction(ctx, func(ctx context.Context) error {
		db := s.entFromContext(ctx)
		_, runErr := authz.RunAsHost(ctx, db, "organization-reservation-finish", func(host context.Context) (struct{}, error) {
			r, e := db.OrganizationReservation.Query().Where(organizationreservation.ReservationIDEQ(id)).Only(host)
			if ent.IsNotFound(e) {
				return struct{}{}, nil
			}
			if e != nil {
				return struct{}{}, e
			}
			if r.Status != organizationreservation.StatusPending {
				return struct{}{}, nil
			}
			if amount == -1 {
				amount = r.Amount
			}
			if status == organizationreservation.StatusSettled && amount > r.Amount {
				return struct{}{}, xerrors.ValidationError("settlement exceeds reservation")
			}
			o, e := db.Organization.Get(host, r.OrganizationID)
			if e != nil {
				return struct{}{}, e
			}
			if status == organizationreservation.StatusSettled && amount > o.Balance {
				return struct{}{}, xerrors.ValidationError("settlement exceeds available balance")
			}
			n, e := db.OrganizationReservation.Update().Where(organizationreservation.IDEQ(r.ID), organizationreservation.StatusEQ(organizationreservation.StatusPending)).SetStatus(status).SetSettledAmount(amount).Save(host)
			if e != nil {
				return struct{}{}, e
			}
			if n != 1 {
				return struct{}{}, nil
			}
			update := db.Organization.UpdateOneID(o.ID).Where(organization.HeldBalanceEQ(o.HeldBalance), organization.BalanceEQ(o.Balance)).SetHeldBalance(o.HeldBalance - r.Amount)
			if status == organizationreservation.StatusSettled && amount > 0 {
				update.SetBalance(o.Balance - amount)
			}
			if _, e = update.Save(host); e != nil {
				return struct{}{}, e
			}
			if status == organizationreservation.StatusSettled && amount > 0 {
				_, e = db.OrganizationEntry.Create().SetOrganizationID(o.ID).SetActorID(r.MemberID).SetReference(reservationReference(r.ReservationID)).SetKind("debit").SetAmount(amount).SetBalance(o.Balance - amount).Save(host)
				if e != nil {
					return struct{}{}, e
				}
			}
			return struct{}{}, nil
		})
		return runErr
	})
}

func reservationReference(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "reservation:" + hex.EncodeToString(sum[:])
}
