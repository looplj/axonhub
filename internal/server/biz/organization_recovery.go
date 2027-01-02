// 职责: 保存请求凭据摘要并在中断后恢复组织预留。
// 关联文件:
//   internal/server/biz/organization_billing.go
//   internal/ent/schema/organization_reservation.go
// 注意事项: 无法确定上游结果时保留冻结额度，禁止再次派发。

package biz

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	r "github.com/looplj/axonhub/internal/ent/organizationreservation"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

// checkpoint runs only for evidence verified by the gateway or a system owner.
func (s *OrganizationService) checkpoint(ctx context.Context, org int, id, outcome, proof string, operator bool) error {
	if strings.TrimSpace(proof) == "" || (outcome != "success" && outcome != "unbilled") {
		return xerrors.ValidationError("invalid evidence")
	}
	digest := sha256.Sum256([]byte(proof))
	fingerprint := hex.EncodeToString(digest[:])
	conflict := false
	err := s.withWallet(ctx, org, func(host context.Context, db *ent.Client, _ *ent.Organization) error {
		row, err := reservationByID(host, db, org, id)
		if err != nil {
			return err
		}
		if row.ProviderEvidence == fingerprint && row.Outcome == outcome && row.Status != r.StatusReview {
			return nil
		}
		if row.QuotaScope == tokenQuotaScope && outcome == "success" {
			return xerrors.ValidationError("token success requires verified usage")
		}
		if operator && row.Status == r.StatusReview {
			return db.OrganizationReservation.UpdateOne(row).SetStatus(r.StatusStarted).SetProviderEvidence(fingerprint).SetOutcome(outcome).Exec(host)
		}
		if row.Status != r.StatusStarted || operator {
			return xerrors.ValidationError("unexpected evidence state")
		}
		if row.ProviderEvidence != "" {
			conflict = true
			return db.OrganizationReservation.UpdateOne(row).SetStatus(r.StatusReview).Exec(host)
		}
		return db.OrganizationReservation.UpdateOne(row).SetProviderEvidence(fingerprint).SetOutcome(outcome).Exec(host)
	})
	if err == nil && conflict {
		return xerrors.ValidationError("conflicting evidence")
	}
	return err
}

func (s *OrganizationService) ResolveReservation(ctx context.Context, org int, id, outcome, proof string) error {
	if _, err := s.owner(ctx); err != nil {
		return err
	}
	if err := s.checkpoint(ctx, org, id, outcome, proof, true); err != nil {
		return err
	}
	return s.RecoverReservation(ctx, org, id)
}

// RecoverReservation never sends provider traffic. Call again after transient errors.
func (s *OrganizationService) RecoverReservation(ctx context.Context, org int, id string) error {
	return s.withWallet(ctx, org, func(host context.Context, db *ent.Client, _ *ent.Organization) error {
		row, err := reservationByID(host, db, org, id)
		if err != nil {
			return err
		}
		switch row.Status {
		case r.StatusSettled, r.StatusReleased, r.StatusReview:
			return nil
		case r.StatusPending:
			if row.DispatchBefore != nil {
				if time.Now().Before(*row.DispatchBefore) {
					return nil
				}
				if row.PriceSnapshot == row.Amount && row.Amount > 0 {
					return s.Release(host, org, id)
				}
			}
		case r.StatusStarted:
			if row.QuotaScope == tokenQuotaScope && row.ProviderEvidence == "" {
				// Keep a live request open after the admission deadline. A terminal
				// request with no evidence is moved to review for manual recovery.
				parts := strings.Split(row.ReservationID, ":")
				if len(parts) >= 3 {
					if requestID, parseErr := strconv.Atoi(parts[2]); parseErr == nil && requestID > 0 {
						if req, getErr := db.Request.Get(host, requestID); getErr == nil && (req.Status == request.StatusProcessing || req.Status == request.StatusQueued) {
							return nil
						}
					}
				}
			}
			if row.ProviderEvidence != "" {
				switch row.Outcome {
				case "success":
					return s.Settle(host, org, id)
				case "unbilled":
					return s.Release(host, org, id)
				}
			}
			if row.DispatchBefore != nil && time.Now().Before(*row.DispatchBefore) {
				return nil
			}
		}
		return db.OrganizationReservation.UpdateOne(row).SetStatus(r.StatusReview).Exec(host)
	})
}

// ReconcileOrganization processes one bounded page. Restart at zero for a new pass.
func (s *OrganizationService) ReconcileOrganization(ctx context.Context, org, after int) (int, error) {
	if _, err := s.owner(ctx); err != nil {
		return 0, err
	}
	db := s.entFromContext(ctx)
	rows, err := authz.RunAsHost(ctx, db, "organization-reconciliation", func(host context.Context) ([]*ent.OrganizationReservation, error) {
		return db.OrganizationReservation.Query().Where(r.OrganizationIDEQ(org), r.IDGT(after), r.StatusIn(r.StatusPending, r.StatusStarted)).Order(ent.Asc(r.FieldID)).Limit(100).All(host)
	})
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		if err := s.RecoverReservation(ctx, org, row.ReservationID); err != nil {
			return after, err
		}
		after = row.ID
	}
	return after, nil
}

// ReservationReview exposes only the retained digest, never the underlying proof.
type ReservationReview struct {
	ID                     int       `json:"id"`
	ReservationID          string    `json:"reservation_id"`
	ProjectID              int       `json:"project_id"`
	MemberID               int       `json:"member_id"`
	APIKeyID               int       `json:"api_key_id,omitempty"`
	Amount                 int64     `json:"amount"`
	Model                  string    `json:"model"`
	Operation              string    `json:"operation,omitempty"`
	UpdatedAt              time.Time `json:"updated_at"`
	Outcome                string    `json:"outcome,omitempty"`
	ProviderEvidenceDigest string    `json:"provider_evidence_digest,omitempty"`
}

// ReservationReviews lists only holds that require an operator decision.
func (s *OrganizationService) ReservationReviews(ctx context.Context, org, after int) ([]ReservationReview, error) {
	if _, err := s.owner(ctx); err != nil {
		return nil, err
	}
	return organizationRead(ctx, s, "organization-reviews", func(host context.Context, db *ent.Client) ([]ReservationReview, error) {
		rows, err := db.OrganizationReservation.Query().
			Where(r.OrganizationIDEQ(org), r.StatusEQ(r.StatusReview), r.IDGT(after)).
			Select(r.FieldID, r.FieldReservationID, r.FieldProjectID, r.FieldMemberID, r.FieldAPIKeyID,
				r.FieldAmount, r.FieldModel, r.FieldOperation, r.FieldUpdatedAt, r.FieldOutcome, r.FieldProviderEvidence).
			Order(ent.Asc(r.FieldID)).Limit(100).All(host)
		if err != nil {
			return nil, err
		}
		reviews := make([]ReservationReview, 0, len(rows))
		for _, row := range rows {
			item := ReservationReview{
				ID: row.ID, ReservationID: row.ReservationID, ProjectID: row.ProjectID, MemberID: row.MemberID,
				APIKeyID: row.APIKeyID, Amount: row.Amount, Model: row.Model, Operation: row.Operation,
				UpdatedAt: row.UpdatedAt, Outcome: row.Outcome,
			}
			if digest, err := hex.DecodeString(row.ProviderEvidence); err == nil && len(digest) == sha256.Size {
				item.ProviderEvidenceDigest = row.ProviderEvidence
			}
			reviews = append(reviews, item)
		}
		return reviews, nil
	})
}
