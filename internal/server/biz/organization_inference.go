// 职责: 将已选模型和原生请求终态关联到组织的固定 unit 预留。
// 关联文件:
//   internal/server/biz/organization_billing.go
//   internal/server/biz/organization_recovery.go
//   internal/server/biz/request.go
//   internal/server/orchestrator/request_execution.go
//   internal/server/orchestrator/realtime.go
// 注意事项: 派发后不能根据客户端断开或超时推断上游未计费。

package biz

import (
	"context"
	"fmt"
	"time"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/organizationproject"
	r "github.com/looplj/axonhub/internal/ent/organizationreservation"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

func legacyGatewayReference(req *ent.Request) string {
	return fmt.Sprintf("gateway:%d:%d", req.ProjectID, req.ID)
}

// A fresh database can reuse both counters after a portable restore. Include
// the immutable request creation time at the database's timestamp precision.
func gatewayReference(req *ent.Request) string {
	return fmt.Sprintf("%s:%d", legacyGatewayReference(req), req.CreatedAt.UnixMicro())
}

// BeginOrganizationOperation runs after native selection and before transport dispatch.
func (s *RequestService) BeginOrganizationOperation(ctx context.Context, req *ent.Request, model, operation string) (bool, error) {
	organizations := s.organizations
	if organizations == nil || req == nil || req.ProjectID <= 0 {
		return false, nil
	}

	org, err := organizationRead(ctx, organizations, "organization-admission", func(host context.Context, db *ent.Client) (int, error) {
		link, err := db.OrganizationProject.Query().Where(organizationproject.ProjectIDEQ(req.ProjectID)).Only(host)
		if ent.IsNotFound(err) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		o, err := db.Organization.Get(host, link.OrganizationID)
		if err != nil {
			return 0, err
		}
		var policy BillingPolicy
		if err := decodeBillingPolicy(o.BillingPolicy, &policy); err != nil {
			return 0, err
		}
		if err := checkOrganizationModelGrant(policy, model); err != nil {
			return 0, err
		}
		if !policy.EnableInference {
			return 0, nil
		}
		if o.Archived {
			return 0, xerrors.ForbiddenError("archived organization")
		}
		// An in-flight operation created before the identity change must not dispatch twice.
		legacy, err := db.OrganizationReservation.Query().Where(r.OrganizationIDEQ(o.ID), r.ReservationIDEQ(legacyGatewayReference(req))).Exist(host)
		if err != nil {
			return 0, err
		}
		if legacy {
			return 0, xerrors.AlreadyExistsError("gateway reservation")
		}
		return o.ID, nil
	})
	if err != nil || org == 0 {
		return false, err
	}
	switch operation {
	case "chat", "stream_chat", "speech", "transcription", "translation", "video", "realtime", "realtime_translation", "image", "embedding", "moderation":
	default:
		return false, xerrors.ForbiddenError("unsupported organization operation")
	}
	if req.ID <= 0 || model == "" {
		return false, xerrors.ValidationError("missing dispatch attribution")
	}
	in := ReservationInput{OrganizationID: org, ProjectID: req.ProjectID, ReservationID: gatewayReference(req), Model: model, Operation: operation}
	var row *ent.OrganizationReservation
	if req.APIKeyID > 0 {
		key, ok := contexts.GetAPIKey(ctx)
		if !ok || key.ID != req.APIKeyID || (req.UserID != nil && *req.UserID != key.UserID) {
			return false, xerrors.ForbiddenError("request attribution mismatch")
		}
		row, err = organizations.ReserveForKey(ctx, in)
	} else {
		row, err = organizations.Reserve(ctx, in)
	}
	if err != nil {
		return false, err
	}
	if row.APIKeyID != req.APIKeyID || (req.UserID != nil && *req.UserID != row.MemberID) {
		return false, xerrors.ForbiddenError("request attribution mismatch")
	}
	in.UserID, in.Principal, in.APIKeyID = row.MemberID, row.Principal, row.APIKeyID
	if err = organizations.StartReservation(ctx, in); err != nil {
		// A concurrent dispatch may have won. Only pending reservations can be canceled here.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if row.Status == r.StatusPending {
			_ = organizations.Release(cleanup, org, row.ReservationID)
		}
		return false, err
	}
	return true, nil
}

// finishOperation is called only after persistence of a native terminal event.
func (s *RequestService) finishOperation(ctx context.Context, req *ent.Request, status request.Status, external string, confirmed bool) error {
	if s.organizations == nil || req == nil || req.ProjectID <= 0 || !isTerminalRequestStatus(status) {
		return nil
	}

	id := gatewayReference(req)
	row, err := organizationRead(ctx, s.organizations, "organization-terminal", func(host context.Context, db *ent.Client) (*ent.OrganizationReservation, error) {
		q := db.OrganizationReservation.Query().Where(
			r.ProjectIDEQ(req.ProjectID), r.ReservationIDIn(id, legacyGatewayReference(req)), r.APIKeyIDEQ(req.APIKeyID),
		)
		if req.UserID != nil {
			q.Where(r.MemberIDEQ(*req.UserID))
		}
		return q.Only(host)
	})
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	id = row.ReservationID
	if row.Status == r.StatusReleased || row.Status == r.StatusSettled {
		return nil
	}
	if status == request.StatusCompleted && row.QuotaScope == tokenQuotaScope {
		ready, err := s.organizations.checkpointTokenUsage(ctx, row.OrganizationID, id, req, external)
		if err != nil || !ready {
			return err
		}
		return s.organizations.Settle(ctx, row.OrganizationID, id)
	}
	if status == request.StatusCompleted && (row.Operation == "chat" || row.Operation == "stream_chat") {
		confirmed, err = organizationRead(ctx, s.organizations, "organization-usage", func(host context.Context, db *ent.Client) (bool, error) {
			return db.UsageLog.Query().Where(usagelog.ProjectIDEQ(req.ProjectID), usagelog.RequestIDEQ(req.ID), usagelog.APIKeyIDEQ(req.APIKeyID), usagelog.ModelIDEQ(row.Model), usagelog.TotalTokensGT(0)).Exist(host)
		})
		if err != nil {
			return err
		}
	}
	if status != request.StatusCompleted || !confirmed {
		return s.organizations.withWallet(ctx, row.OrganizationID, func(host context.Context, db *ent.Client, _ *ent.Organization) error {
			_, err := db.OrganizationReservation.Update().Where(r.IDEQ(row.ID), r.OrganizationIDEQ(row.OrganizationID), r.StatusEQ(r.StatusStarted), r.OutcomeIsNil()).SetStatus(r.StatusReview).Save(host)
			return err
		})
	}
	proof := fmt.Sprintf("%s:%s:%d:%s", id, row.Operation, req.ChannelID, external)
	if err := s.organizations.checkpoint(ctx, row.OrganizationID, id, "success", proof, false); err != nil {
		return err
	}
	return s.organizations.Settle(ctx, row.OrganizationID, id)
}
