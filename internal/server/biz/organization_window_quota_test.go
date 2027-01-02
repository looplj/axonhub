// 职责: 验证组织窗口额度的共享、结算、派发复核与时间边界。
// 关联文件:
//   internal/server/biz/organization_window_quota.go
//   internal/server/biz/organization_billing.go
//   internal/server/biz/organization_test.go

package biz

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWindowQuotaValidation(t *testing.T) {
	base := BillingPolicy{Groups: []AccessGroup{{ID: "a"}}}
	for _, tc := range []struct {
		name   string
		quotas []WindowQuota
		valid  bool
	}{
		{"multiple", []WindowQuota{{QuotaOrganization, "", 60, 10}, {QuotaOrganization, "", 3600, 100}, {QuotaGroup, "a", 60, 8}, {QuotaUser, "", 60, 5}}, true},
		{"duplicate", []WindowQuota{{QuotaUser, "", 60, 5}, {QuotaUser, "", 60, 6}}, false},
		{"unknown-group", []WindowQuota{{QuotaGroup, "missing", 60, 5}}, false},
		{"unexpected-group", []WindowQuota{{QuotaUser, "a", 60, 5}}, false},
		{"unknown-scope", []WindowQuota{{"other", "", 60, 5}}, false},
		{"zero-window", []WindowQuota{{QuotaUser, "", 0, 5}}, false},
		{"zero-limit", []WindowQuota{{QuotaUser, "", 60, 0}}, false},
		{"oversized-window", []WindowQuota{{QuotaUser, "", 365*24*60*60 + 1, 5}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := base
			p.WindowQuotas = tc.quotas
			_, err := normalizePolicy(p)
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestWindowQuotaSharedAdmissionAndDispatch(t *testing.T) {
	f, in := setupReservation(t)
	s := f.service
	p := BillingPolicy{
		Tariffs:      map[string]int64{"model": 12},
		Groups:       []AccessGroup{{ID: "a", Models: []string{"model"}}, {ID: "b", Models: []string{"model"}}},
		MemberLimits: []MemberLimit{{UserID: f.target, GroupID: "a"}, {UserID: f.manager, GroupID: "a"}},
		WindowQuotas: []WindowQuota{{QuotaOrganization, "", 365 * 24 * 60 * 60, 36}, {QuotaGroup, "a", 365 * 24 * 60 * 60, 24}, {QuotaUser, "", 365 * 24 * 60 * 60, 24}},
	}
	require.NoError(t, s.SetBillingPolicy(f.owner, f.org, p))
	_, err := s.Reserve(f.member, in)
	require.NoError(t, err)
	other := in
	other.ReservationID = "other"
	other.UserID = f.manager
	_, err = s.Reserve(f.admin, other)
	require.NoError(t, err)
	third := in
	third.ReservationID = "third"
	_, err = s.Reserve(f.member, third)
	require.ErrorContains(t, err, "group window quota exceeded")

	// Settlement replaces its hold with one ledger debit, without double counting.
	require.NoError(t, s.StartReservation(f.member, in))
	require.NoError(t, s.checkpoint(f.member, f.org, in.ReservationID, "success", "evidence", false))
	require.NoError(t, s.Settle(f.member, f.org, in.ReservationID))
	require.NoError(t, s.Release(f.admin, f.org, other.ReservationID))
	_, err = s.Reserve(f.member, third)
	require.NoError(t, err)

	// A policy change after admission must be enforced at dispatch.
	p.WindowQuotas[1].Limit = 23
	require.NoError(t, s.SetBillingPolicy(f.owner, f.org, p))
	require.ErrorContains(t, s.StartReservation(f.member, third), "group window quota exceeded")
	require.NoError(t, s.Release(f.member, f.org, third.ReservationID))

	// Moving a member transfers its usage; it does not reset the user's allowance.
	p.MemberLimits[0].GroupID = "b"
	p.WindowQuotas[2].Limit = 12
	require.NoError(t, s.SetBillingPolicy(f.owner, f.org, p))
	third.ReservationID = "fourth"
	_, err = s.Reserve(f.member, third)
	require.ErrorContains(t, err, "user window quota exceeded")
}

func TestWindowQuotaBoundariesAndIsolation(t *testing.T) {
	f, in := setupReservation(t)
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		org, actor int
		id         string
		at         time.Time
	}{
		{f.org, f.target, "first", base.Add(30 * time.Second)},
		{f.org, f.target, "next", base.Add(time.Minute)},
		{f.foreign, f.target, "foreign", base.Add(30 * time.Second)},
	} {
		f.db.OrganizationEntry.Create().SetOrganizationID(row.org).SetActorID(row.actor).
			SetReference(ReservationDebitReference(row.id)).SetKind("debit").SetAmount(12).SetBalance(88).SetCreatedAt(row.at).SaveX(f.setup)
	}
	// Holds remain counted after their creation window ends.
	f.db.OrganizationReservation.Create().SetOrganizationID(f.org).SetReservationID("held").SetMemberID(f.manager).
		SetProjectID(f.first).SetModel("model").SetAmount(12).SetCreatedAt(base.Add(-time.Hour)).SaveX(f.setup)
	p := BillingPolicy{
		Groups:       []AccessGroup{{ID: "a", Models: []string{"model"}}, {ID: "b", Models: []string{"model"}}},
		MemberLimits: []MemberLimit{{UserID: f.target, GroupID: "a"}, {UserID: f.manager, GroupID: "a"}},
		WindowQuotas: []WindowQuota{{QuotaGroup, "a", 60, 24}, {QuotaOrganization, "", 3600, 100}},
	}
	require.ErrorContains(t, checkQuotaAt(f.setup, f.db, in, p, 1, base.Add(59*time.Second)), "group window quota exceeded")
	require.NoError(t, checkQuotaAt(f.setup, f.db, in, p, 0, base.Add(time.Minute)))
	require.ErrorContains(t, checkQuotaAt(f.setup, f.db, in, p, 1, base.Add(time.Minute)), "group window quota exceeded")
	require.NoError(t, checkQuotaAt(f.setup, f.db, in, p, 12, base.Add(2*time.Minute)))
	require.ErrorContains(t, checkQuotaAt(f.setup, f.db, in, p, 13, base.Add(2*time.Minute)), "group window quota exceeded")
	p.WindowQuotas[0].GroupID = "b"
	p.MemberLimits[0].GroupID = "b"
	require.NoError(t, checkQuotaAt(f.setup, f.db, in, p, 12, base.Add(time.Minute)))
	// The longer window still includes both settled debits and the old hold.
	p.WindowQuotas[1].Limit = 36
	require.ErrorContains(t, checkQuotaAt(f.setup, f.db, in, p, 1, base.Add(2*time.Minute)), "organization window quota exceeded")
}
