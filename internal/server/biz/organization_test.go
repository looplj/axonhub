// 职责: 验证组织权限、项目隔离、成员事务与整数收支。
// 关联文件:
//   internal/server/biz/organization.go
//   internal/server/biz/organization_report.go
//   internal/server/biz/organization_wallet.go
//   internal/server/biz/organization_billing.go
//   internal/server/biz/request.go

package biz

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/organizationentry"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/role"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/ent/userproject"
)

type organizationFixture struct {
	service                                             *OrganizationService
	db                                                  *ent.Client
	setup, owner, admin, member                         context.Context
	first, second, other, org, foreign, target, manager int
}

func setupOrganizations(t *testing.T) organizationFixture {
	t.Helper()
	users, db := setupTestUserService(t)
	t.Cleanup(func() { _ = db.Close() })
	ctx := ent.NewContext(t.Context(), db)
	setup := authz.WithTestBypass(ctx)
	as := func(u *ent.User) context.Context {
		u = db.User.Query().Where(user.IDEQ(u.ID)).WithProjectUsers().WithRoles().OnlyX(setup)
		return contexts.WithUser(authz.NewUserContext(ctx, u.ID), u)
	}
	owner := as(createOwnerUser(t, setup, db))
	first := db.Project.Create().SetName("first").SaveX(setup).ID
	second := db.Project.Create().SetName("second").SaveX(setup).ID
	other := db.Project.Create().SetName("other").SaveX(setup).ID
	admin := db.User.Create().SetEmail("manager@example.com").SetPassword("unused").SaveX(setup)
	member := db.User.Create().SetEmail("member@example.com").SetPassword("unused").SaveX(setup)
	for _, pid := range []int{first, second} {
		db.UserProject.Create().SetUserID(admin.ID).SetProjectID(pid).SetIsOwner(true).SaveX(setup)
	}
	db.UserProject.Create().SetUserID(member.ID).SetProjectID(first).SaveX(setup)
	s := NewOrganizationService(db, users)
	id, err := s.Create(owner, "Team", []int{first, second})
	require.NoError(t, err)
	otherID, err := s.Create(owner, "Other", []int{other})
	require.NoError(t, err)
	return organizationFixture{s, db, setup, owner, as(admin), as(member), first, second, other, id, otherID, member.ID, admin.ID}
}

func TestOrganizationArchivedProjectDoesNotBlockActiveProjects(t *testing.T) {
	f := setupOrganizations(t)
	_, err := f.db.UserProject.Delete().Where(userproject.UserIDEQ(f.manager), userproject.ProjectIDEQ(f.second)).Exec(f.setup)
	require.NoError(t, err)
	_, err = f.service.Members(f.admin, f.org, 0)
	require.Error(t, err)

	f.db.Project.UpdateOneID(f.second).SetStatus(project.StatusArchived).ExecX(f.setup)
	for _, ctx := range []context.Context{f.owner, f.admin} {
		a, err := f.service.admin(ctx, f.org)
		require.NoError(t, err)
		require.Equal(t, []int{f.first}, a.ProjectIDs)
		members, err := f.service.Members(ctx, f.org, 0)
		require.NoError(t, err)
		require.NotEmpty(t, members)
		now := time.Now()
		usage, err := f.service.Usage(ctx, f.org, now.Add(-time.Hour), now)
		require.NoError(t, err)
		require.Len(t, usage, 1)
		require.Equal(t, f.first, usage[0].ProjectID)
	}
	_, err = f.service.Members(f.member, f.org, 0)
	require.Error(t, err)
	f.db.Project.UpdateOneID(f.second).SetStatus(project.StatusActive).ExecX(f.setup)
	_, err = f.service.Members(f.admin, f.org, 0)
	require.Error(t, err)
}

func TestOrganizationRemoveMemberIncludesArchivedProjects(t *testing.T) {
	for _, tc := range []struct {
		name                                              string
		removeAsOwner, revokeAdmin, targetOwns, wantError bool
	}{
		{name: "system owner", removeAsOwner: true},
		{name: "project owner"},
		{name: "stale owner cannot partially remove", revokeAdmin: true, wantError: true},
		{name: "archived owner is protected", removeAsOwner: true, targetOwns: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupOrganizations(t)
			r := f.db.Role.Create().SetName("Developer").SetLevel(role.LevelProject).SetProjectID(f.second).SaveX(f.setup)
			require.NoError(t, f.service.AddMemberships(f.owner, f.org, f.target, []OrganizationGrant{{ProjectID: f.second, RoleID: r.ID}}))
			f.db.Project.UpdateOneID(f.second).SetStatus(project.StatusArchived).ExecX(f.setup)
			if tc.revokeAdmin {
				f.db.UserProject.Update().Where(userproject.UserIDEQ(f.manager), userproject.ProjectIDEQ(f.second)).SetIsOwner(false).ExecX(f.setup)
			}
			if tc.targetOwns {
				f.db.UserProject.Update().Where(userproject.UserIDEQ(f.target), userproject.ProjectIDEQ(f.second)).SetIsOwner(true).ExecX(f.setup)
			}
			ctx := f.admin
			if tc.removeAsOwner {
				ctx = f.owner
			}
			err := f.service.RemoveMember(ctx, f.org, f.target)
			if tc.wantError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			f.db.Project.UpdateOneID(f.second).SetStatus(project.StatusActive).ExecX(f.setup)
			for _, pid := range []int{f.first, f.second} {
				require.Equal(t, tc.wantError, f.db.UserProject.Query().Where(userproject.UserIDEQ(f.target), userproject.ProjectIDEQ(pid)).ExistX(f.setup))
			}
			require.Equal(t, tc.wantError, f.db.User.GetX(f.setup, f.target).QueryRoles().Where(role.IDEQ(r.ID)).ExistX(f.setup))
		})
	}
}

func TestOrganizationIsolation(t *testing.T) {
	f := setupOrganizations(t)
	s := f.service
	list, err := s.List(f.member)
	require.NoError(t, err)
	require.Equal(t, []OrganizationAccess{{ID: f.org, Name: "Team", ProjectIDs: []int{f.first}}}, list)
	_, err = s.Members(f.member, f.org, 0)
	require.Error(t, err)
	_, err = s.Wallet(f.admin, f.foreign, 0)
	require.Error(t, err)
	_, err = s.Create(f.admin, "forbidden", []int{f.first})
	require.Error(t, err)
	_, err = s.Create(f.owner, "duplicate", []int{f.first})
	require.Error(t, err)
	require.Equal(t, 2, f.db.Organization.Query().CountX(f.setup))
	_, err = s.List(authz.NewAPIKeyContext(f.admin, 1, f.first))
	require.Error(t, err)
	plugin, err := authz.DelegatePlugin(f.owner, 1, []string{"write_users"})
	require.NoError(t, err)
	_, err = s.List(plugin)
	require.Error(t, err)
	_, err = f.db.Organization.Query().All(f.owner)
	require.Error(t, err)
	require.Error(t, s.SetArchived(f.admin, f.org, true))
	require.NoError(t, s.SetArchived(f.owner, f.org, true))
	list, err = s.List(f.member)
	require.NoError(t, err)
	require.Empty(t, list)
	_, err = s.Members(f.admin, f.org, 0)
	require.Error(t, err)
	require.NoError(t, s.SetArchived(f.owner, f.org, false))
	_, err = f.db.UserProject.Delete().Where(userproject.UserIDEQ(f.manager), userproject.ProjectIDEQ(f.second)).Exec(f.setup)
	require.NoError(t, err)
	_, err = s.Members(f.admin, f.org, 0)
	require.Error(t, err, "cached user must lose management access")
	f.db.User.UpdateOneID(f.target).SetStatus(user.StatusDeactivated).ExecX(f.setup)
	_, err = s.List(f.member)
	require.Error(t, err)
}

func TestOrganizationMemberLifecycle(t *testing.T) {
	f := setupOrganizations(t)
	s := f.service
	roleFor := func(pid int) int {
		return f.db.Role.Create().SetName("Developer").SetLevel(role.LevelProject).SetProjectID(pid).SetScopes([]string{"write_requests"}).SaveX(f.setup).ID
	}
	grant := OrganizationGrant{f.second, roleFor(f.second)}
	foreign := OrganizationGrant{f.other, roleFor(f.other)}
	require.Error(t, s.AddMemberships(f.member, f.org, f.target, []OrganizationGrant{grant}))
	require.Error(t, s.AddMemberships(f.admin, f.org, f.target, []OrganizationGrant{{f.second, foreign.RoleID}}))
	require.Error(t, s.AddMemberships(f.admin, f.org, f.target, []OrganizationGrant{grant, foreign}))
	require.Zero(t, f.db.UserRole.Query().CountX(f.setup))
	require.NoError(t, s.AddMemberships(f.admin, f.org, f.target, []OrganizationGrant{grant}))
	require.NoError(t, s.AddMemberships(f.owner, f.foreign, f.target, []OrganizationGrant{foreign}))
	editor := f.db.Role.Create().SetName("Editor").SetLevel(role.LevelProject).SetProjectID(f.second).SaveX(f.setup)
	change := OrganizationRoleChange{ProjectID: f.second, Add: []int{editor.ID}, Remove: []int{grant.RoleID}}
	system := f.db.Role.Create().SetName("System").SetLevel(role.LevelSystem).SaveX(f.setup)
	require.Error(t, s.ChangeRoles(f.admin, f.org, f.target, []OrganizationRoleChange{change, {ProjectID: f.first, Add: []int{system.ID}}}))
	require.Error(t, s.ChangeRoles(f.admin, f.org, f.target, []OrganizationRoleChange{{ProjectID: f.first, Add: []int{foreign.RoleID}}}))
	require.ElementsMatch(t, []int{grant.RoleID, foreign.RoleID}, f.db.User.GetX(f.setup, f.target).QueryRoles().IDsX(f.setup))
	require.NoError(t, s.ChangeRoles(f.admin, f.org, f.target, []OrganizationRoleChange{change}))
	require.ElementsMatch(t, []int{editor.ID, foreign.RoleID}, f.db.User.GetX(f.setup, f.target).QueryRoles().IDsX(f.setup))
	members, err := s.Members(f.admin, f.org, 0)
	require.NoError(t, err)
	require.Len(t, members, 2)
	require.Equal(t, []int{f.first, f.second}, members[1].ProjectIDs)
	require.Empty(t, members[1].OwnedProjectIDs)
	_, ok := contexts.GetProjectID(f.admin)
	require.False(t, ok)
	require.Error(t, s.RemoveMember(f.admin, f.org, f.manager))
	require.Error(t, s.RemoveMember(f.owner, f.org, f.manager))
	require.NoError(t, s.RemoveMember(f.admin, f.org, f.target))
	list, err := s.List(f.member)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, f.foreign, list[0].ID)
	require.Equal(t, []int{foreign.RoleID}, f.db.User.GetX(f.setup, f.target).QueryRoles().IDsX(f.setup))
}

func TestOrganizationUsage(t *testing.T) {
	f := setupOrganizations(t)
	now := time.Now().UTC().Truncate(time.Second)
	for i, pid := range []int{f.first, f.first, f.other} {
		f.db.UsageLog.Create().SetRequestID(i + 1).SetProjectID(pid).SetModelID("example").SetTotalTokens(12).SetCreatedAt(now.Add(time.Duration(i) * time.Minute)).SaveX(f.setup)
	}
	rows, err := f.service.Usage(f.admin, f.org, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, []OrganizationUsage{{f.first, 1, 12}, {f.second, 0, 0}}, rows)
	_, err = f.service.Usage(f.member, f.org, now, now.Add(time.Minute))
	require.Error(t, err)
	_, err = f.service.Usage(f.admin, f.foreign, now, now.Add(time.Hour))
	require.Error(t, err)
}

func TestOrganizationPayments(t *testing.T) {
	f := setupOrganizations(t)
	s := f.service
	credit := UnitPayment{"payment-1", organizationentry.KindCredit, 100}
	_, err := s.RecordPayment(f.admin, f.org, credit)
	require.Error(t, err)
	first, err := s.RecordPayment(f.owner, f.org, credit)
	require.NoError(t, err)
	require.Equal(t, int64(100), first.Balance)
	require.Equal(t, "unit", first.Unit)
	_, err = s.RecordPayment(f.owner, f.foreign, credit)
	require.NoError(t, err)
	debit := UnitPayment{"payment-2", organizationentry.KindDebit, 75}
	receipt, err := s.RecordPayment(f.owner, f.org, debit)
	require.NoError(t, err)
	require.Equal(t, int64(25), receipt.Balance)
	replay, err := s.RecordPayment(f.owner, f.org, credit)
	require.NoError(t, err)
	require.Equal(t, first, replay)
	for _, bad := range []UnitPayment{
		{"payment-1", "credit", 101}, {"payment-1", "debit", 100}, {"overdraw", "debit", 26}, {"overflow", "credit", math.MaxInt64}, {"negative", "credit", -1}, {"", "debit", 1}, {"unsafe", "unknown", 1}, {"reservation:req-1", organizationentry.KindCredit, 1},
	} {
		_, err = s.RecordPayment(f.owner, f.org, bad)
		require.Error(t, err)
	}
	wallet, err := s.Wallet(f.admin, f.org, 0)
	require.NoError(t, err)
	require.Equal(t, int64(25), wallet.Balance)
	require.Len(t, wallet.Entries, 2)
	require.Equal(t, receipt.ID, wallet.Entries[0].ID)
	for _, entry := range wallet.Entries {
		require.Equal(t, f.org, entry.OrganizationID)
		require.Empty(t, entry.Reference)
		require.Zero(t, entry.ActorID)
	}
	_, err = s.Wallet(f.member, f.org, 0)
	require.Error(t, err)
	f.db.OrganizationEntry.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(context.Context, ent.Mutation) (ent.Value, error) { return nil, errors.New("write failed") })
	})
	_, err = s.RecordPayment(f.owner, f.org, UnitPayment{"failed", "credit", 10})
	require.Error(t, err)
	require.Equal(t, int64(25), f.db.Organization.GetX(f.setup, f.org).Balance)
}

func TestOrganizationConcurrentDebits(t *testing.T) {
	f := setupOrganizations(t)
	_, err := f.service.RecordPayment(f.owner, f.org, UnitPayment{"initial", "credit", 10})
	require.NoError(t, err)
	var result [2]error
	t.Run("last units", func(t *testing.T) {
		for i, ref := range []string{"first", "second"} {
			t.Run(ref, func(t *testing.T) {
				t.Parallel()
				_, result[i] = f.service.RecordPayment(f.owner, f.org, UnitPayment{ref, "debit", 8})
			})
		}
	})
	require.NotEqual(t, result[0] == nil, result[1] == nil)
	require.Equal(t, int64(2), f.db.Organization.GetX(f.setup, f.org).Balance)
	require.Equal(t, 2, f.db.OrganizationEntry.Query().CountX(f.setup))
}

func TestOrganizationBillingReservationLifecycle(t *testing.T) {
	f := setupOrganizations(t)
	_, err := f.service.RecordPayment(f.owner, f.org, UnitPayment{"billing-credit", organizationentry.KindCredit, 100})
	require.NoError(t, err)
	require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, BillingPolicy{
		Tariffs:      map[string]int64{"gpt-public": 10},
		Groups:       []AccessGroup{{ID: "standard", Models: []string{"gpt-public"}}},
		MemberLimits: []MemberLimit{{UserID: f.target, GroupID: "standard", Limit: 30}},
	}))
	reservation, err := f.service.Reserve(f.member, ReservationInput{OrganizationID: f.org, ReservationID: "req-1", UserID: f.target, ProjectID: f.first, Model: "gpt-public", Amount: 20})
	require.NoError(t, err)
	require.Equal(t, "pending", reservation.Status)
	wallet := f.db.Organization.GetX(f.setup, f.org)
	require.Equal(t, int64(100), wallet.Balance)
	require.Equal(t, int64(20), wallet.HeldBalance)
	_, err = f.service.RecordPayment(f.owner, f.org, UnitPayment{"held-credit", organizationentry.KindDebit, 81})
	require.Error(t, err)
	replay, err := f.service.Reserve(f.member, ReservationInput{OrganizationID: f.org, ReservationID: "req-1", UserID: f.target, ProjectID: f.first, Model: "gpt-public", Amount: 20})
	require.NoError(t, err)
	require.Equal(t, reservation, replay)
	_, err = f.service.Reserve(f.member, ReservationInput{OrganizationID: f.org, ReservationID: "req-2", UserID: f.target, ProjectID: f.first, Model: "gpt-public", Amount: 20})
	require.Error(t, err)
	require.NoError(t, f.service.Settle(f.member, "req-1", 15))
	wallet = f.db.Organization.GetX(f.setup, f.org)
	require.Equal(t, int64(85), wallet.Balance)
	require.Equal(t, int64(0), wallet.HeldBalance)
	require.Equal(t, 2, f.db.OrganizationEntry.Query().Where(organizationentry.OrganizationIDEQ(f.org)).CountX(f.setup))
	secondReservation, err := f.service.Reserve(f.member, ReservationInput{OrganizationID: f.org, ReservationID: strings.Repeat("r", 128), UserID: f.target, ProjectID: f.first, Model: "gpt-public", Amount: 15})
	require.NoError(t, err)
	require.NoError(t, f.service.Settle(f.member, secondReservation.ID, 15))
	require.NoError(t, f.service.Release(f.member, "req-1"))
	require.Error(t, f.service.SetBillingPolicy(f.owner, f.org, BillingPolicy{
		MemberLimits: []MemberLimit{{UserID: f.target, Limit: 10}, {UserID: f.target, Limit: 20}},
	}))
}

func TestOrganizationPolicyPrecision(t *testing.T) {
	f := setupOrganizations(t)
	policy := BillingPolicy{Tariffs: map[string]int64{"model": 1<<53 + 1}, MemberLimits: []MemberLimit{{UserID: f.target, Limit: math.MaxInt64}}}
	require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, policy))
	got, err := f.service.BillingPolicy(f.owner, f.org)
	require.NoError(t, err)
	require.Equal(t, policy, got)
	var legacy BillingPolicy
	require.NoError(t, decodeBillingPolicy(map[string]any{"tariffs": map[string]any{"model": float64(10)}}, &legacy))
	require.Equal(t, int64(10), legacy.Tariffs["model"])
}

func TestOrganizationRequestRecovery(t *testing.T) {
	f := setupOrganizations(t)
	svc := &RequestService{AbstractService: f.service.AbstractService, OrganizationService: f.service, metricClaims: newRequestMetricClaims()}
	_, err := f.service.RecordPayment(f.owner, f.org, UnitPayment{"initial", "credit", 100})
	require.NoError(t, err)
	create := func(status request.Status, age time.Duration) int {
		req := f.db.Request.Create().SetProjectID(f.first).SetModelID("example").SetFormat("openai/chat_completions").SetRequestBody([]byte("{}")).SetStatus(status).SetCreatedAt(time.Now().UTC().Add(-age)).SaveX(f.setup)
		id := fmt.Sprintf("gateway:request:%d", req.ID)
		_, err := f.service.ReserveForUser(f.setup, ReservationInput{f.org, id, f.target, f.first, "example", 10})
		require.NoError(t, err)
		require.Error(t, f.service.FinishForUser(f.member, id, 0, true))
		require.Error(t, f.service.FinishForUser(f.member, id, 1, false))
		return req.ID
	}
	video := create(request.StatusProcessing, 0)
	require.NoError(t, svc.MarkRequestCanceled(f.setup, video))
	require.Zero(t, f.db.Organization.GetX(f.setup, f.org).HeldBalance)
	stale := create(request.StatusProcessing, 3*time.Hour)
	create(request.StatusCompleted, 0)
	create(request.StatusFailed, 0)
	create(request.StatusProcessing, 0)
	for range 2 {
		require.NoError(t, svc.ClearStaleProcessingOnStartup(f.setup))
		require.Equal(t, request.StatusCanceled, f.db.Request.GetX(f.setup, stale).Status)
		org := f.db.Organization.GetX(f.setup, f.org)
		require.Equal(t, int64(90), org.Balance)
		require.Equal(t, int64(10), org.HeldBalance)
	}
}

func TestOrganizationOwnerRetainsEmptyOrganization(t *testing.T) {
	f := setupOrganizations(t)
	projects := NewProjectService(ProjectServiceParams{Ent: f.db})
	require.NoError(t, projects.DeleteProject(f.owner, f.first))
	require.NoError(t, projects.DeleteProject(f.owner, f.second))
	require.Error(t, f.service.SetArchived(f.admin, f.org, true))
	require.NoError(t, f.service.SetArchived(f.owner, f.org, true))
	list, err := f.service.List(f.owner)
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, f.org, list[0].ID)
	require.Empty(t, list[0].ProjectIDs)
	require.True(t, list[0].Archived)
	require.NoError(t, f.service.SetArchived(f.owner, f.org, false))
	_, err = f.service.admin(f.owner, f.org)
	require.NoError(t, err)
	list, err = f.service.List(f.admin)
	require.NoError(t, err)
	require.Empty(t, list)
}

func TestOrganizationWalletRemainsAfterProjectDeletion(t *testing.T) {
	f := setupOrganizations(t)
	_, err := f.service.RecordPayment(f.owner, f.org, UnitPayment{Reference: "credit", Kind: "credit", Amount: 25})
	require.NoError(t, err)
	_, err = f.service.Wallet(f.admin, f.org, 0)
	require.NoError(t, err)

	projects := NewProjectService(ProjectServiceParams{Ent: f.db})
	require.NoError(t, projects.DeleteProject(f.owner, f.first))
	require.NoError(t, projects.DeleteProject(f.owner, f.second))
	_, err = f.service.Wallet(f.admin, f.org, 0)
	require.Error(t, err)

	wallet, err := f.service.Wallet(f.owner, f.org, 0)
	require.NoError(t, err)
	require.EqualValues(t, 25, wallet.Balance)
	require.Len(t, wallet.Entries, 1)
	require.Equal(t, "credit", wallet.Entries[0].Reference)
	require.NoError(t, f.service.SetArchived(f.owner, f.org, true))
	require.NoError(t, f.service.SetArchived(f.owner, f.org, false))
	wallet, err = f.service.Wallet(f.owner, f.org, 0)
	require.NoError(t, err)
	require.EqualValues(t, 25, wallet.Balance)
}

func TestOrganizationRejectsZeroTariffOnWrite(t *testing.T) {
	f := setupOrganizations(t)
	valid := BillingPolicy{Tariffs: map[string]int64{"model": 1}}
	require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, valid))
	invalid := BillingPolicy{Tariffs: map[string]int64{"model": 0}}
	require.ErrorContains(t, f.service.SetBillingPolicy(f.owner, f.org, invalid), "positive")
	got, err := f.service.BillingPolicy(f.owner, f.org)
	require.NoError(t, err)
	require.Equal(t, valid.Tariffs, got.Tariffs)

	// Owners must still be able to inspect and correct legacy policies.
	raw, err := mapBillingPolicy(invalid)
	require.NoError(t, err)
	require.NoError(t, f.db.Organization.UpdateOneID(f.org).SetBillingPolicy(raw).Exec(f.setup))
	got, err = f.service.BillingPolicy(f.owner, f.org)
	require.NoError(t, err)
	require.Equal(t, invalid.Tariffs, got.Tariffs)
	require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, valid))
}
