// 职责: 验证下调组织或成员额度后，开始预留时按当前策略重新核算用量。
// 关联文件:
//   internal/server/biz/organization_billing.go
//   internal/server/biz/organization_recovery.go
//   internal/server/biz/organization_test.go

package biz

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent/organizationreservation"
)

func TestOrganizationCumulativeLimitsAtStart(t *testing.T) {
	for _, test := range []struct {
		name         string
		priorStatus  organizationreservation.Status
		priorByAdmin bool
		orgLimit     int64
		memberLimit  int64
		wantError    string
	}{
		{name: "organization-cap-below-pending-usage", priorStatus: organizationreservation.StatusPending, priorByAdmin: true, orgLimit: 23, memberLimit: 24, wantError: "organization quota exceeded"},
		{name: "member-cap-below-pending-usage", priorStatus: organizationreservation.StatusPending, orgLimit: 24, memberLimit: 23, wantError: "member quota exceeded"},
		{name: "started-hold-at-both-caps", priorStatus: organizationreservation.StatusStarted, orgLimit: 24, memberLimit: 24},
		{name: "review-hold-counts", priorStatus: organizationreservation.StatusReview, orgLimit: 23, wantError: "organization quota exceeded"},
		{name: "prior-settlement-counts", priorStatus: organizationreservation.StatusSettled, memberLimit: 23, wantError: "member quota exceeded"},
		{name: "released-hold-is-excluded", priorStatus: organizationreservation.StatusReleased, orgLimit: 12, memberLimit: 12},
		{name: "zero-caps-allow-start", priorStatus: organizationreservation.StatusStarted},
		{name: "member-cap-excludes-other-members", priorStatus: organizationreservation.StatusPending, priorByAdmin: true, orgLimit: 24, memberLimit: 12},
		{name: "current-hold-counts", memberLimit: 11, wantError: "member quota exceeded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, input := setupReservation(t)
			s := f.service
			policy := BillingPolicy{
				Tariffs:           map[string]int64{"model": 12},
				OrganizationLimit: 48,
				MemberLimits:      []MemberLimit{{UserID: f.target, Limit: 48}},
			}
			require.NoError(t, s.SetBillingPolicy(f.owner, f.org, policy))

			if test.priorStatus != "" {
				prior, priorCtx := input, f.member
				prior.ReservationID = "prior"
				if test.priorByAdmin {
					prior.UserID, priorCtx = f.manager, f.admin
				}
				row, err := s.Reserve(priorCtx, prior)
				require.NoError(t, err)
				switch test.priorStatus {
				case organizationreservation.StatusStarted, organizationreservation.StatusReview, organizationreservation.StatusSettled:
					require.NoError(t, s.StartReservation(priorCtx, prior))
				case organizationreservation.StatusReleased:
					require.NoError(t, s.Release(priorCtx, f.org, prior.ReservationID))
				}
				switch test.priorStatus {
				case organizationreservation.StatusReview:
					require.NoError(t, s.checkpoint(priorCtx, f.org, prior.ReservationID, "success", "first", false))
					require.ErrorContains(t, s.checkpoint(priorCtx, f.org, prior.ReservationID, "unbilled", "second", false), "conflicting")
					require.NoError(t, s.RecoverReservation(priorCtx, f.org, prior.ReservationID))
				case organizationreservation.StatusSettled:
					require.NoError(t, s.checkpoint(priorCtx, f.org, prior.ReservationID, "success", "provider-response", false))
					require.NoError(t, s.Settle(priorCtx, f.org, prior.ReservationID))
				}
				require.Equal(t, test.priorStatus, f.db.OrganizationReservation.GetX(f.setup, row.ID).Status)
			}

			row, err := s.Reserve(f.member, input)
			require.NoError(t, err)
			policy.OrganizationLimit = test.orgLimit
			policy.MemberLimits[0].Limit = test.memberLimit
			require.NoError(t, s.SetBillingPolicy(f.owner, f.org, policy))

			before := f.db.Organization.GetX(f.setup, f.org)
			err = s.StartReservation(f.member, input)
			wantStatus := organizationreservation.StatusStarted
			if test.wantError != "" {
				require.ErrorContains(t, err, test.wantError)
				wantStatus = organizationreservation.StatusPending
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, wantStatus, f.db.OrganizationReservation.GetX(f.setup, row.ID).Status)
			after := f.db.Organization.GetX(f.setup, f.org)
			require.Equal(t, before.Balance, after.Balance)
			require.Equal(t, before.HeldBalance, after.HeldBalance)
		})
	}
}
