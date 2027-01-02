// 职责: 为组织提供 unit 额度策略、成员访问组和请求级预留结算。
// 关联文件:
//   internal/ent/schema/organization.go
//   internal/ent/schema/organization_reservation.go
//   internal/server/biz/organization_wallet.go
//   internal/server/api/organization.go
//   internal/server/biz/project.go
//   internal/server/biz/organization_token_pricing.go
// 注意事项: 预留先占用 held_balance，只有结算才写入收支流水。所有金额均为非负整数 unit。派发前重新校验当前权限与额度，并拒绝复用外部事务。

package biz

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"entgo.io/ent/dialect"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/organizationentry"
	"github.com/looplj/axonhub/internal/ent/organizationproject"
	"github.com/looplj/axonhub/internal/ent/organizationreservation"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/ent/userproject"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/scopes"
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
	EnableInference   bool                   `json:"enableInference,omitempty"`
	OrganizationLimit int64                  `json:"organizationLimit,omitempty"`
	MemberCountLimit  int                    `json:"memberCountLimit,omitempty"`
	OverdraftLimit    int64                  `json:"overdraftLimit,omitempty"`
	OverdraftUsed     int64                  `json:"overdraftUsed,omitempty"`
	ModelGrants       []string               `json:"modelGrants"`
	Tariffs           map[string]int64       `json:"tariffs"`
	OperationTariffs  map[string]int64       `json:"operationTariffs,omitempty"`
	TokenTariffs      map[string]TokenTariff `json:"tokenTariffs,omitempty"`
	Groups            []AccessGroup          `json:"accessGroups"`
	MemberLimits      []MemberLimit          `json:"memberLimits"`
	WindowQuotas      []WindowQuota          `json:"windowQuotas,omitempty"`
}
type ReservationInput struct {
	OrganizationID, ProjectID, UserID, APIKeyID int
	ReservationID, Model, Operation, Principal  string
}

const operationQuotaScope = "operation_flat_v1"

func normalizePolicy(p BillingPolicy) (BillingPolicy, error) {
	if p.MemberCountLimit < 0 {
		return BillingPolicy{}, xerrors.ValidationError("invalid member count limit")
	}
	if p.OrganizationLimit < 0 || p.OrganizationLimit > 1<<53-1 || p.OverdraftLimit < 0 || p.OverdraftLimit > 1<<53-1 || p.OverdraftUsed < 0 || p.OverdraftUsed > p.OverdraftLimit {
		return BillingPolicy{}, xerrors.ValidationError("invalid organization or overdraft limit")
	}
	if len(p.ModelGrants) > 1000 {
		return BillingPolicy{}, xerrors.ValidationError("too many model grants")
	}
	models := make(map[string]bool, len(p.ModelGrants))
	for _, model := range p.ModelGrants {
		if strings.TrimSpace(model) == "" || strings.TrimSpace(model) != model || models[model] {
			return BillingPolicy{}, xerrors.ValidationError("invalid or duplicate model grant")
		}
		models[model] = true
	}
	if p.Tariffs == nil {
		p.Tariffs = map[string]int64{}
	}
	seen := map[string]bool{}
	for id, amount := range p.Tariffs {
		if strings.TrimSpace(id) == "" || amount <= 0 || amount > 1<<53-1 {
			return BillingPolicy{}, xerrors.ValidationError("tariffs must have positive exact unit amounts")
		}
	}
	for operation, amount := range p.OperationTariffs {
		if strings.TrimSpace(operation) == "" || strings.TrimSpace(operation) != operation || operation == "chat" || operation == "stream_chat" || amount <= 0 || amount > 1<<53-1 {
			return BillingPolicy{}, xerrors.ValidationError("operation tariffs must have positive exact unit amounts")
		}
	}
	for model, tariff := range p.TokenTariffs {
		if strings.TrimSpace(model) == "" || p.Tariffs[model] != 0 || !tariff.valid() {
			return BillingPolicy{}, xerrors.ValidationError("invalid or ambiguous token tariff")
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
		if m.UserID <= 0 || m.Limit < 0 || m.Limit > 1<<53-1 || (m.GroupID != "" && !seen[m.GroupID]) {
			return BillingPolicy{}, xerrors.ValidationError("invalid member limit")
		}
		if memberLimitUsers[m.UserID] {
			return BillingPolicy{}, xerrors.ValidationError("member limits must have unique users")
		}
		memberLimitUsers[m.UserID] = true
	}
	if err := validateWindowQuotas(p.WindowQuotas, seen); err != nil {
		return BillingPolicy{}, err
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
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// reservationTariff keeps legacy model tariffs as the default and applies a
// flat operation tariff only to operations outside token-priced chat calls.
func reservationTariff(p BillingPolicy, model, operation string) (int64, bool, bool, error) {
	if operation != "chat" && operation != "stream_chat" {
		if rate, ok := p.OperationTariffs[operation]; ok {
			return rate, false, true, nil
		}
	}
	rate := p.Tariffs[model]
	if tariff, ok := p.TokenTariffs[model]; ok {
		if operation != "chat" && operation != "stream_chat" {
			return 0, false, false, xerrors.ValidationError("token tariff requires chat")
		}
		maximum, err := tariff.MaximumUnits()
		if err != nil {
			return 0, false, false, err
		}
		return maximum, true, false, nil
	}
	return rate, false, false, nil
}

func (s *OrganizationService) SetBillingPolicy(ctx context.Context, id int, p BillingPolicy) error {
	if _, nested := s.entFromContext(ctx).Driver().(dialect.Tx); nested || ent.TxFromContext(ctx) != nil {
		return xerrors.ValidationError("billing policy requires an independent transaction")
	}
	p, err := normalizePolicy(p)
	if err != nil {
		return err
	}
	if _, err := s.owner(ctx); err != nil {
		return err
	}
	return s.withWallet(ctx, id, func(host context.Context, db *ent.Client, org *ent.Organization) error {
		if org.Archived {
			return xerrors.ForbiddenError("archived organization")
		}
		var current BillingPolicy
		if err := decodeBillingPolicy(org.BillingPolicy, &current); err != nil {
			return err
		}
		rows, err := db.OrganizationReservation.Query().Where(
			organizationreservation.OrganizationIDEQ(id),
			organizationreservation.QuotaScopeEQ(tokenQuotaScope),
			organizationreservation.StatusNotIn(organizationreservation.StatusSettled, organizationreservation.StatusReleased),
		).Select(organizationreservation.FieldModel).All(host)
		if err != nil {
			return err
		}
		for _, row := range rows {
			before, ok := current.TokenTariffs[row.Model]
			after, exists := p.TokenTariffs[row.Model]
			if !ok || !exists || before != after {
				return xerrors.ValidationError("token tariff has outstanding reservations")
			}
		}
		p.OverdraftUsed = current.OverdraftUsed
		if p.OverdraftLimit < p.OverdraftUsed {
			return xerrors.ValidationError("overdraft limit is below outstanding debt")
		}
		if p.MemberCountLimit > 0 {
			count, err := organizationMemberCount(host, db, id, 0)
			if err != nil {
				return err
			}
			if count > p.MemberCountLimit {
				return xerrors.ValidationError("member count exceeds limit")
			}
		}
		raw, err := mapBillingPolicy(p)
		if err != nil {
			return err
		}
		return db.Organization.UpdateOneID(id).SetBillingPolicy(raw).Exec(host)
	})
}

func mapBillingPolicy(p BillingPolicy) (map[string]any, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	var raw map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	err = dec.Decode(&raw)
	return raw, err
}

// Serialize holds and quota reads on the same organization before reading any reservations.
func (s *OrganizationService) withWallet(ctx context.Context, id int, fn func(context.Context, *ent.Client, *ent.Organization) error) error {
	return s.RunInTransaction(ctx, func(tx context.Context) error {
		db := s.entFromContext(tx)
		_, err := authz.RunAsHost(tx, db, "organization-accounting", func(host context.Context) (struct{}, error) {
			org, err := db.Organization.UpdateOneID(id).AddHeldBalance(0).Save(host)
			if err != nil {
				return struct{}{}, err
			}
			return struct{}{}, fn(host, db, org)
		})
		return err
	})
}

func reservationByID(ctx context.Context, db *ent.Client, org int, id string) (*ent.OrganizationReservation, error) {
	return db.OrganizationReservation.Query().Where(organizationreservation.OrganizationIDEQ(org), organizationreservation.ReservationIDEQ(id)).Only(ctx)
}

func verifyMember(ctx context.Context, db *ent.Client, in ReservationInput) error {
	projects, err := LockLiveProjects(ctx, db, []int{in.ProjectID}, project.StatusEQ(project.StatusActive))
	if err != nil {
		return err
	}
	if len(projects) != 1 {
		return xerrors.ForbiddenError("inactive project")
	}
	actor, err := db.User.Query().Where(user.IDEQ(in.UserID), user.StatusEQ(user.StatusActivated), user.DeletedAtEQ(0)).WithProjectUsers().WithRoles().Only(ctx)
	if err != nil {
		return err
	}
	if in.Principal != "service_account" && !scopes.EffectiveProjectScope(ctx, actor, in.ProjectID, scopes.ScopeWriteRequests) && !scopes.EffectiveSystemScope(ctx, actor, scopes.ScopeWriteRequests) {
		return xerrors.ForbiddenError("request permission required")
	}
	if in.APIKeyID != 0 {
		key, err := db.APIKey.Query().Where(apikey.IDEQ(in.APIKeyID), apikey.ProjectIDEQ(in.ProjectID), apikey.UserIDEQ(in.UserID), apikey.StatusEQ(apikey.StatusEnabled), apikey.DeletedAtEQ(0)).Select(apikey.FieldID, apikey.FieldType, apikey.FieldScopes).Only(ctx)
		if err != nil {
			return err
		}
		if string(key.Type) != in.Principal || key.Type == apikey.TypeNoauth || !slices.Contains(key.Scopes, string(scopes.ScopeWriteRequests)) {
			return xerrors.ForbiddenError("invalid key attribution")
		}
	} else if in.Principal != "user" {
		return xerrors.ForbiddenError("missing key")
	}
	linked, err := db.OrganizationProject.Query().Where(organizationproject.OrganizationIDEQ(in.OrganizationID), organizationproject.ProjectIDEQ(in.ProjectID)).Exist(ctx)
	if err != nil {
		return err
	}
	if !linked {
		return xerrors.ForbiddenError("unlinked project")
	}
	member, err := db.UserProject.Query().Where(userproject.UserIDEQ(in.UserID), userproject.ProjectIDEQ(in.ProjectID)).Exist(ctx)
	if err != nil {
		return err
	}
	if !member && in.Principal != "service_account" {
		return xerrors.ForbiddenError("project membership required")
	}
	return nil
}

func (s *OrganizationService) Reserve(ctx context.Context, in ReservationInput) (*ent.OrganizationReservation, error) {
	actor, err := s.actor(ctx)
	if err != nil {
		return nil, err
	}
	in.UserID, in.Principal, in.APIKeyID = actor.ID, "user", 0
	return s.reserveForUser(ctx, in)
}

func (s *OrganizationService) reserveForUser(ctx context.Context, in ReservationInput) (*ent.OrganizationReservation, error) {
	// Do not admit or dispatch from a transaction with an older consistent-read snapshot.
	if _, nested := s.entFromContext(ctx).Driver().(dialect.Tx); nested || ent.TxFromContext(ctx) != nil {
		return nil, xerrors.ValidationError("reservation requires an independent transaction")
	}
	if !unitReference.MatchString(in.ReservationID) || strings.TrimSpace(in.Operation) == "" || in.UserID <= 0 {
		return nil, xerrors.ValidationError("invalid reservation")
	}
	var row *ent.OrganizationReservation
	err := s.withWallet(ctx, in.OrganizationID, func(host context.Context, db *ent.Client, o *ent.Organization) error {
		if o.Archived {
			return xerrors.ForbiddenError("archived organization")
		}
		if err := verifyMember(host, db, in); err != nil {
			return err
		}
		var p BillingPolicy
		if err := decodeBillingPolicy(o.BillingPolicy, &p); err != nil {
			return err
		}
		if _, err := normalizePolicy(p); err != nil {
			return err
		}
		if err := checkOrganizationModelGrant(p, in.Model); err != nil {
			return err
		}
		existing, err := reservationByID(host, db, o.ID, in.ReservationID)
		if err == nil {
			if existing.MemberID != in.UserID || existing.ProjectID != in.ProjectID || existing.APIKeyID != in.APIKeyID || existing.Model != in.Model || existing.Operation != in.Operation || existing.Principal != in.Principal {
				return xerrors.AlreadyExistsError("reservation terms")
			}
			row = existing
			return nil
		}
		if !ent.IsNotFound(err) {
			return err
		}
		// A portable restore retains the immutable debit even without a live reservation.
		charged, err := db.OrganizationEntry.Query().Where(organizationentry.OrganizationIDEQ(o.ID),
			organizationentry.ReferenceEQ(ReservationDebitReference(in.ReservationID))).Exist(host)
		if err != nil {
			return err
		}
		if charged {
			return xerrors.AlreadyExistsError("settled reservation")
		}
		rate, tokenPriced, operationPriced, err := reservationTariff(p, in.Model, in.Operation)
		if err != nil {
			return err
		}
		available := o.Balance + (p.OverdraftLimit - p.OverdraftUsed) - o.HeldBalance
		if rate <= 0 || available < rate {
			return xerrors.ValidationError("missing tariff or insufficient units")
		}
		if err := checkQuota(host, db, in, p, rate); err != nil {
			return err
		}
		scope := "member"
		if p.OrganizationLimit > 0 {
			scope = "organization+member"
		}
		if tokenPriced {
			scope = tokenQuotaScope
		} else if operationPriced {
			scope = operationQuotaScope
		}
		if err := db.Organization.UpdateOneID(o.ID).AddHeldBalance(rate).Exec(host); err != nil {
			return err
		}
		row, err = db.OrganizationReservation.Create().SetOrganizationID(o.ID).SetReservationID(in.ReservationID).SetProjectID(in.ProjectID).SetMemberID(in.UserID).SetAPIKeyID(in.APIKeyID).SetPrincipal(in.Principal).SetModel(in.Model).SetOperation(in.Operation).SetQuotaScope(scope).SetPriceSnapshot(rate).SetAmount(rate).SetDispatchBefore(time.Now().UTC().Add(time.Minute)).Save(host)
		return err
	})
	if err != nil {
		return nil, err
	}
	return row, nil
}

func (s *OrganizationService) StartReservation(ctx context.Context, in ReservationInput) error {
	// Do not admit or dispatch from a transaction with an older consistent-read snapshot.
	if _, nested := s.entFromContext(ctx).Driver().(dialect.Tx); nested || ent.TxFromContext(ctx) != nil {
		return xerrors.ValidationError("reservation requires an independent transaction")
	}
	return s.withWallet(ctx, in.OrganizationID, func(host context.Context, db *ent.Client, o *ent.Organization) error {
		r, err := reservationByID(host, db, o.ID, in.ReservationID)
		if err != nil {
			return err
		}
		if o.Archived || r.MemberID != in.UserID || r.ProjectID != in.ProjectID || r.Model != in.Model || r.APIKeyID != in.APIKeyID || r.Principal != in.Principal || r.Operation != in.Operation || r.PriceSnapshot <= 0 || r.Status != organizationreservation.StatusPending || r.DispatchBefore == nil || !time.Now().Before(*r.DispatchBefore) {
			return xerrors.ForbiddenError("dispatch denied")
		}
		if err := verifyMember(host, db, in); err != nil {
			return err
		}
		var current BillingPolicy
		if err := decodeBillingPolicy(o.BillingPolicy, &current); err != nil {
			return err
		}
		if _, err := normalizePolicy(current); err != nil {
			return err
		}
		if err := checkOrganizationModelGrant(current, in.Model); err != nil {
			return err
		}
		if r.QuotaScope == tokenQuotaScope {
			tariff, ok := current.TokenTariffs[in.Model]
			maximum, err := tariff.MaximumUnits()
			if !ok || err != nil || maximum != r.Amount || r.PriceSnapshot != maximum ||
				(in.Operation != "chat" && in.Operation != "stream_chat") {
				return xerrors.ForbiddenError("token tariff unavailable")
			}
		} else if r.QuotaScope == operationQuotaScope {
			operationRate, ok := current.OperationTariffs[in.Operation]
			if !ok || in.Operation == "chat" || in.Operation == "stream_chat" || operationRate != r.Amount || r.PriceSnapshot != operationRate {
				return xerrors.ForbiddenError("operation tariff unavailable")
			}
		} else if current.Tariffs[in.Model] <= 0 {
			return xerrors.ForbiddenError("tariff removed")
		}
		if err := checkQuota(host, db, in, current, 0); err != nil {
			return err
		}
		if r.DispatchBefore == nil || !time.Now().Before(*r.DispatchBefore) {
			return xerrors.ForbiddenError("dispatch denied")
		}
		return db.OrganizationReservation.UpdateOne(r).Where(organizationreservation.StatusEQ(organizationreservation.StatusPending)).SetStatus(organizationreservation.StatusStarted).Exec(host)
	})
}

func (s *OrganizationService) Release(ctx context.Context, org int, id string) error {
	return s.finishReservation(ctx, org, id, false)
}

func (s *OrganizationService) Settle(ctx context.Context, org int, id string) error {
	return s.finishReservation(ctx, org, id, true)
}

func (s *OrganizationService) finishReservation(ctx context.Context, org int, id string, charge bool) error {
	return s.withWallet(ctx, org, func(host context.Context, db *ent.Client, o *ent.Organization) error {
		r, err := reservationByID(host, db, org, id)
		if err != nil {
			return err
		}
		target := organizationreservation.StatusReleased
		if charge {
			target = organizationreservation.StatusSettled
		}
		if r.Status == target {
			return nil
		}
		if r.Amount <= 0 || r.PriceSnapshot != r.Amount || o.HeldBalance < r.Amount {
			return xerrors.ValidationError("invalid wallet state")
		}
		amount := int64(0)
		if charge {
			if r.Status != organizationreservation.StatusStarted || r.ProviderEvidence == "" || r.Outcome != "success" {
				return xerrors.ValidationError("missing successful execution")
			}
			amount = r.PriceSnapshot
			if r.QuotaScope == tokenQuotaScope {
				if r.SettledAmount <= 0 || r.SettledAmount > r.Amount {
					return xerrors.ValidationError("missing valid token charge")
				}
				amount = r.SettledAmount
			}
		} else if r.Status != organizationreservation.StatusPending &&
			(r.Status != organizationreservation.StatusStarted || r.ProviderEvidence == "" || r.Outcome != "unbilled") {
			return xerrors.ValidationError("unsafe release")
		}
		if err := db.OrganizationReservation.UpdateOne(r).Where(organizationreservation.StatusEQ(r.Status)).SetStatus(target).SetSettledAmount(amount).Exec(host); err != nil {
			return err
		}
		newBalance := o.Balance
		var debtAdded int64
		var policy BillingPolicy
		if err := decodeBillingPolicy(o.BillingPolicy, &policy); err != nil {
			return err
		}
		if charge {
			newBalance = o.Balance - amount
			if newBalance < 0 {
				debtAdded = -newBalance
				newBalance = 0
			}
			if debtAdded > policy.OverdraftLimit-policy.OverdraftUsed {
				return xerrors.ValidationError("overdraft limit exceeded")
			}
			policy.OverdraftUsed += debtAdded
		}
		update := db.Organization.UpdateOneID(org).SetHeldBalance(o.HeldBalance - r.Amount).SetBalance(newBalance)
		if charge && debtAdded > 0 {
			raw, err := mapBillingPolicy(policy)
			if err != nil {
				return err
			}
			update.SetBillingPolicy(raw)
		}
		if err := update.Exec(host); err != nil {
			return err
		}
		if !charge {
			return nil
		}
		return db.OrganizationEntry.Create().SetOrganizationID(org).SetActorID(r.MemberID).SetReference(ReservationDebitReference(id)).SetKind("debit").SetAmount(amount).SetBalance(newBalance).Exec(host)
	})
}

// ReserveForKey derives both member and service-account ownership from the authenticated key.
func (s *OrganizationService) ReserveForKey(ctx context.Context, in ReservationInput) (*ent.OrganizationReservation, error) {
	key, ok := contexts.GetAPIKey(ctx)
	pid, selected := contexts.GetProjectID(ctx)
	principal, authenticated := authz.GetPrincipal(ctx)
	if !authenticated || !principal.IsAPIKey() || principal.APIKeyID == nil || !ok || key == nil || *principal.APIKeyID != key.ID || (principal.ProjectID != nil && *principal.ProjectID != pid) || key.ID <= 0 || !selected || pid != in.ProjectID || key.ProjectID != pid {
		return nil, xerrors.ForbiddenError("invalid project key")
	}
	in.APIKeyID, in.UserID, in.Principal = key.ID, key.UserID, string(key.Type)
	return s.reserveForUser(ctx, in)
}

// ReservationDebitReference identifies a completed request across portable restores.
func ReservationDebitReference(id string) string {
	digest := sha256.Sum256([]byte(id))
	return "reservation:" + hex.EncodeToString(digest[:])
}

// Settled usage is recorded once in the ledger. Only outstanding holds still
// depend on reservation rows, which are local to the running instance.
func accountUsage(ctx context.Context, db *ent.Client, in ReservationInput, allMembers bool, consume func(int, int64, time.Time, bool) error) error {
	const batch = 500
	for cursor := 0; ; {
		query := db.OrganizationEntry.Query().Where(organizationentry.OrganizationIDEQ(in.OrganizationID),
			organizationentry.KindEQ(organizationentry.KindDebit), organizationentry.ReferenceHasPrefix("reservation:"), organizationentry.IDGT(cursor))
		if !allMembers {
			query.Where(organizationentry.ActorIDEQ(in.UserID))
		}
		rows, err := query.Select(organizationentry.FieldID, organizationentry.FieldActorID, organizationentry.FieldAmount, organizationentry.FieldCreatedAt).Order(ent.Asc(organizationentry.FieldID)).Limit(batch).All(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err := consume(row.ActorID, row.Amount, row.CreatedAt, false); err != nil {
				return err
			}
			cursor = row.ID
		}
		if len(rows) < batch {
			break
		}
	}
	for cursor := 0; ; {
		query := db.OrganizationReservation.Query().Where(organizationreservation.OrganizationIDEQ(in.OrganizationID),
			organizationreservation.StatusNotIn(organizationreservation.StatusSettled, organizationreservation.StatusReleased), organizationreservation.IDGT(cursor))
		if !allMembers {
			query.Where(organizationreservation.MemberIDEQ(in.UserID))
		}
		rows, err := query.Select(organizationreservation.FieldID, organizationreservation.FieldMemberID, organizationreservation.FieldAmount, organizationreservation.FieldCreatedAt).Order(ent.Asc(organizationreservation.FieldID)).Limit(batch).All(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err := consume(row.MemberID, row.Amount, row.CreatedAt, true); err != nil {
				return err
			}
			cursor = row.ID
		}
		if len(rows) < batch {
			return nil
		}
	}
}

// Admission includes the new hold. At dispatch it is already in the aggregate.
func checkQuota(ctx context.Context, db *ent.Client, in ReservationInput, policy BillingPolicy, rate int64) error {
	return checkQuotaAt(ctx, db, in, policy, rate, time.Now().UTC())
}

func checkQuotaAt(ctx context.Context, db *ent.Client, in ReservationInput, policy BillingPolicy, rate int64, now time.Time) error {
	var limit int64
	groupID := ""
	memberGroups := make(map[int]string, len(policy.MemberLimits))
	for _, member := range policy.MemberLimits {
		memberGroups[member.UserID] = member.GroupID
		if member.UserID == in.UserID {
			limit, groupID = member.Limit, member.GroupID
		}
	}
	if len(policy.Groups) != 0 && !slices.ContainsFunc(policy.Groups, func(group AccessGroup) bool {
		return group.ID == groupID && slices.Contains(group.Models, in.Model)
	}) {
		return xerrors.ForbiddenError("model access denied")
	}
	windows := applicableWindows(policy.WindowQuotas, groupID, now)
	if limit == 0 && policy.OrganizationLimit == 0 && len(windows) == 0 {
		return nil
	}
	allMembers := policy.OrganizationLimit > 0 || slices.ContainsFunc(windows, func(w windowUsage) bool {
		return w.quota.Scope != QuotaUser
	})
	orgRemaining, memberRemaining := policy.OrganizationLimit, limit
	if err := accountUsage(ctx, db, in, allMembers, func(memberID int, charge int64, at time.Time, hold bool) error {
		if charge < 0 {
			return xerrors.ValidationError("invalid charge")
		}
		if policy.OrganizationLimit > 0 {
			if charge > orgRemaining {
				return xerrors.ValidationError("organization quota exceeded")
			}
			orgRemaining -= charge
		}
		if limit > 0 && memberID == in.UserID {
			if charge > memberRemaining {
				return xerrors.ValidationError("member quota exceeded")
			}
			memberRemaining -= charge
		}
		for i := range windows {
			w := &windows[i]
			if w.quota.Scope == QuotaUser && memberID != in.UserID ||
				w.quota.Scope == QuotaGroup && memberGroups[memberID] != w.quota.GroupID ||
				!hold && (at.Unix() < w.start || at.Unix() >= w.end) {
				continue
			}
			if charge > w.remaining {
				return xerrors.ValidationError(string(w.quota.Scope) + " window quota exceeded")
			}
			w.remaining -= charge
		}
		return nil
	}); err != nil {
		return err
	}
	if policy.OrganizationLimit > 0 && rate > orgRemaining {
		return xerrors.ValidationError("organization quota exceeded")
	}
	if limit > 0 && rate > memberRemaining {
		return xerrors.ValidationError("member quota exceeded")
	}
	for _, w := range windows {
		if rate > w.remaining {
			return xerrors.ValidationError(string(w.quota.Scope) + " window quota exceeded")
		}
	}
	return nil
}

// A nil grant list leaves model access unrestricted. An empty list denies all models.
func checkOrganizationModelGrant(policy BillingPolicy, model string) error {
	if policy.ModelGrants != nil && !slices.Contains(policy.ModelGrants, model) {
		return xerrors.ForbiddenError("model access denied")
	}
	return nil
}
