// 职责: 按组织汇总项目成员及指定时间区间内的用量。
// 关联文件:
//   internal/server/biz/organization.go
//   internal/server/api/organization.go
//   internal/ent/schema/usage_log.go
//   internal/ent/schema/user_project.go
// 注意事项: 每个项目分别执行原生隐私策略，不向客户端返回用户凭据。

package biz

import (
	"context"
	"slices"
	"time"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	r "github.com/looplj/axonhub/internal/ent/organizationreservation"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/ent/userproject"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

type OrganizationMember struct {
	UserID          int   `json:"userID"`
	ProjectIDs      []int `json:"projectIDs"`
	OwnedProjectIDs []int `json:"ownedProjectIDs"`
}

func (s *OrganizationService) Members(ctx context.Context, id, after int) ([]OrganizationMember, error) {
	a, err := s.admin(ctx, id)
	if err != nil {
		return nil, err
	}
	db := s.entFromContext(ctx)
	members := map[int]*OrganizationMember{}
	var ids []int
	const page = 100
	for _, pid := range a.ProjectIDs {
		rows, err := db.UserProject.Query().Where(userproject.ProjectIDEQ(pid), userproject.HasUserWith(user.IDGT(after), user.DeletedAtEQ(0))).Order(ent.Asc(userproject.FieldUserID)).Limit(page).All(contexts.WithProjectUser(ctx, pid))
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			m := members[row.UserID]
			if m == nil {
				m = &OrganizationMember{UserID: row.UserID, OwnedProjectIDs: []int{}}
				members[row.UserID] = m
				ids = append(ids, row.UserID)
			}
			m.ProjectIDs = append(m.ProjectIDs, pid)
			if row.IsOwner {
				m.OwnedProjectIDs = append(m.OwnedProjectIDs, pid)
			}
		}
	}
	slices.Sort(ids)
	out := make([]OrganizationMember, 0, min(page, len(ids)))
	for _, uid := range ids[:min(page, len(ids))] {
		out = append(out, *members[uid])
	}
	return out, nil
}

type OrganizationUsage struct {
	ProjectID int   `json:"projectID,omitempty"`
	Records   int64 `json:"records"`
	Tokens    int64 `json:"tokens"`
}

func (s *OrganizationService) Usage(ctx context.Context, id int, from, to time.Time) ([]OrganizationUsage, error) {
	a, err := s.admin(ctx, id)
	if err != nil {
		return nil, err
	}
	if from.IsZero() || !to.After(from) || to.Sub(from) > 31*24*time.Hour {
		return nil, xerrors.ValidationError("expected an interval of at most 31 days")
	}
	db := s.entFromContext(ctx)
	out := make([]OrganizationUsage, 0, len(a.ProjectIDs))
	for _, pid := range a.ProjectIDs {
		var rows []struct {
			Records int64  `json:"records"`
			Tokens  *int64 `json:"tokens"`
		}
		err := db.UsageLog.Query().Where(usagelog.ProjectIDEQ(pid), usagelog.CreatedAtGTE(from.UTC()), usagelog.CreatedAtLT(to.UTC())).
			Aggregate(ent.As(ent.Count(), "records"), ent.As(ent.Sum(usagelog.FieldTotalTokens), "tokens")).Scan(contexts.WithProjectUser(ctx, pid), &rows)
		if err != nil {
			return nil, err
		}
		item := OrganizationUsage{ProjectID: pid}
		if len(rows) > 0 {
			item.Records = rows[0].Records
			if rows[0].Tokens != nil {
				item.Tokens = *rows[0].Tokens
			}
		}
		out = append(out, item)
	}
	return out, nil
}

// MemberUsageSummary aggregates reservation counts and units by member.
type MemberUsageSummary struct {
	MemberID     int   `json:"memberID"`
	Records      int64 `json:"records"`
	HeldUnits    int64 `json:"heldUnits"`
	ChargedUnits int64 `json:"chargedUnits"`
}

func (s *OrganizationService) MemberUsageSummary(ctx context.Context, org int, from, to time.Time) ([]MemberUsageSummary, error) {
	a, err := s.admin(ctx, org)
	if err != nil {
		return nil, err
	}
	if from.IsZero() || !to.After(from) || to.Sub(from) > 31*24*time.Hour {
		return nil, xerrors.ValidationError("expected an interval of at most 31 days")
	}
	return organizationRead(ctx, s, "organization-member-usage-summary", func(host context.Context, db *ent.Client) ([]MemberUsageSummary, error) {
		rows, err := db.OrganizationReservation.Query().Where(r.OrganizationIDEQ(org), r.ProjectIDIn(a.ProjectIDs...), r.CreatedAtGTE(from.UTC()), r.CreatedAtLT(to.UTC())).Select(r.FieldMemberID, r.FieldStatus, r.FieldAmount, r.FieldSettledAmount).All(host)
		if err != nil {
			return nil, err
		}
		by := make(map[int]*MemberUsageSummary)
		for _, row := range rows {
			item := by[row.MemberID]
			if item == nil {
				item = &MemberUsageSummary{MemberID: row.MemberID}
				by[row.MemberID] = item
			}
			item.Records++
			switch row.Status {
			case r.StatusSettled:
				item.ChargedUnits += row.SettledAmount
			case r.StatusPending, r.StatusStarted, r.StatusReview:
				item.HeldUnits += row.Amount
			}
		}
		out := make([]MemberUsageSummary, 0, len(by))
		for _, item := range by {
			out = append(out, *item)
		}
		slices.SortFunc(out, func(a, b MemberUsageSummary) int { return a.MemberID - b.MemberID })
		return out, nil
	})
}
