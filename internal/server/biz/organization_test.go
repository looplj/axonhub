// 职责: 验证组织权限、项目隔离、成员事务与整数收支。
// 关联文件:
//   internal/server/biz/organization.go
//   internal/server/biz/organization_billing.go
//   internal/server/biz/organization_report.go
//   internal/server/biz/organization_wallet.go

package biz

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/organizationentry"
	"github.com/looplj/axonhub/internal/ent/organizationproject"
	"github.com/looplj/axonhub/internal/ent/organizationreservation"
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
	db.UserProject.Create().SetUserID(member.ID).SetProjectID(first).SetScopes([]string{"write_requests"}).SaveX(setup)
	s := NewOrganizationService(db, users)
	id, err := s.Create(owner, "Team", []int{first, second})
	require.NoError(t, err)
	otherID, err := s.Create(owner, "Other", []int{other})
	require.NoError(t, err)
	return organizationFixture{s, db, setup, owner, as(admin), as(member), first, second, other, id, otherID, member.ID, admin.ID}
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

func TestOrganizationRejectsInvalidProjects(t *testing.T) {
	f := setupOrganizations(t)
	projectService := NewProjectService(ProjectServiceParams{Ent: f.db})
	active := f.db.Project.Create().SetName("available").SaveX(f.setup)
	archived := f.db.Project.Create().SetName("archived").SetStatus(project.StatusArchived).SaveX(f.setup)
	deleted := f.db.Project.Create().SetName("deleted").SaveX(f.setup)
	require.NoError(t, projectService.DeleteProject(f.owner, deleted.ID))

	for _, tc := range []struct {
		name string
		ids  []int
	}{
		{"deleted", []int{deleted.ID}},
		{"archived", []int{archived.ID}},
		{"missing", []int{deleted.ID + 1}},
		{"duplicate", []int{active.ID, active.ID}},
		{"mixed", []int{active.ID, deleted.ID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, err := f.service.Create(f.owner, tc.name, tc.ids)
			require.ErrorContains(t, err, "invalid or duplicate project")
			require.Zero(t, id)
			require.Equal(t, 2, f.db.Organization.Query().CountX(f.setup))
			require.Equal(t, 3, f.db.OrganizationProject.Query().CountX(f.setup))
		})
	}

	_, err := f.service.Create(f.owner, "valid", []int{active.ID})
	require.NoError(t, err)
	require.Equal(t, active.UpdatedAt, f.db.Project.GetX(f.setup, active.ID).UpdatedAt)
}

func TestOrganizationLinkAndDeleteSerialize(t *testing.T) {
	for _, deleteFirst := range []bool{false, true} {
		name := "create-first"
		if deleteFirst {
			name = "delete-first"
		}
		t.Run(name, func(t *testing.T) {
			dsn := "file:" + filepath.Join(t.TempDir(), "projects.db") + "?_journal_mode=WAL&_busy_timeout=5000&_fk=1"
			first := enttest.NewEntClient(t, "sqlite3", dsn)
			defer first.Close()
			second := enttest.NewEntClient(t, "sqlite3", dsn)
			defer second.Close()

			setup := authz.WithTestBypass(t.Context())
			owner := createOwnerUser(t, setup, first)
			ownerCtx := contexts.WithUser(authz.NewUserContext(t.Context(), owner.ID), owner)
			pid := first.Project.Create().SetName("shared-project").SaveX(setup).ID

			create := func(ctx context.Context, db *ent.Client) error {
				_, err := NewOrganizationService(db, nil).Create(ctx, "linked", []int{pid})
				return err
			}
			remove := func(ctx context.Context, db *ent.Client) error {
				return NewProjectService(ProjectServiceParams{Ent: db}).DeleteProject(ctx, pid)
			}
			firstOp, secondOp := create, remove
			if deleteFirst {
				firstOp, secondOp = remove, create
			}

			tx, err := first.Tx(t.Context())
			require.NoError(t, err)
			defer tx.Rollback()
			txCtx := ent.NewContext(ent.NewTxContext(ownerCtx, tx), tx.Client())
			require.NoError(t, firstOp(txCtx, first))

			started := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				defer func() {
					if recovered := recover(); recovered != nil {
						t.Errorf("concurrent project operation panicked: %v", recovered)
						done <- context.Canceled
					}
				}()
				close(started)
				done <- secondOp(ownerCtx, second)
			}()
			<-started
			require.NoError(t, tx.Commit())
			if deleteFirst {
				require.ErrorContains(t, <-done, "invalid or duplicate project")
				require.Zero(t, first.Organization.Query().CountX(setup))
			} else {
				require.NoError(t, <-done)
				list, err := NewOrganizationService(first, nil).List(ownerCtx)
				require.NoError(t, err)
				require.Len(t, list, 1)
				require.True(t, list[0].Admin)
				require.Empty(t, list[0].ProjectIDs)
			}
			require.False(t, first.OrganizationProject.Query().Where(organizationproject.ProjectIDEQ(pid)).ExistX(setup))
		})
	}
}

func TestOrganizationStaleOwnerSessionCannotMutate(t *testing.T) {
	f := setupOrganizations(t)
	owner, _ := contexts.GetUser(f.owner)
	f.db.User.UpdateOneID(owner.ID).SetIsOwner(false).ExecX(f.setup)

	pid := f.db.Project.Create().SetName("unlinked").SaveX(f.setup).ID
	_, err := f.service.Create(f.owner, "stale-owner", []int{pid})
	require.Error(t, err)
	require.Error(t, f.service.SetArchived(f.owner, f.org, true))
	require.False(t, f.db.Organization.GetX(f.setup, f.org).Archived)
	require.Equal(t, 2, f.db.Organization.Query().CountX(f.setup))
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
		{"payment-1", "credit", 101}, {"payment-1", "debit", 100}, {"overdraw", "debit", 26}, {"overflow", "credit", math.MaxInt64}, {"negative", "credit", -1}, {"", "debit", 1}, {"unsafe", "unknown", 1}, {"reservation:reserved", "credit", 1},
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

func TestOrganizationWalletRemainsAfterProjectDeletion(t *testing.T) {
	f := setupOrganizations(t)
	_, err := f.service.RecordPayment(f.owner, f.org, UnitPayment{Reference: "credit", Kind: "credit", Amount: 25})
	require.NoError(t, err)
	_, err = f.service.Wallet(f.admin, f.org, 0)
	require.NoError(t, err)

	projects := NewProjectService(ProjectServiceParams{Ent: f.db})
	require.NoError(t, projects.DeleteProject(f.owner, f.first))
	require.NoError(t, projects.DeleteProject(f.owner, f.second))
	require.Error(t, projects.DeleteProject(f.owner, f.second))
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

func setupReservation(t *testing.T) (organizationFixture, ReservationInput) {
	t.Helper()
	f := setupOrganizations(t)
	_, err := f.service.RecordPayment(f.owner, f.org, UnitPayment{"initial", "credit", 100})
	require.NoError(t, err)
	require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, BillingPolicy{Tariffs: map[string]int64{"model": 12}, MemberLimits: []MemberLimit{{UserID: f.target, Limit: 20}}}))
	return f, ReservationInput{OrganizationID: f.org, ProjectID: f.first, UserID: f.target, Principal: "user", Model: "model", ReservationID: "request-1", Operation: "chat"}
}

func TestOrganizationRestoredDebitBlocksReplayAndCountsAgainstQuota(t *testing.T) {
	f, in := setupReservation(t)
	f.db.Organization.UpdateOneID(f.org).SetBalance(88).ExecX(f.setup)
	f.db.OrganizationEntry.Create().SetOrganizationID(f.org).SetActorID(f.target).SetReference(ReservationDebitReference(in.ReservationID)).SetKind("debit").SetAmount(12).SetBalance(88).SaveX(f.setup)
	_, err := f.service.Reserve(f.member, in)
	require.ErrorContains(t, err, "settled reservation")
	in.ReservationID = "other"
	_, err = f.service.Reserve(f.member, in)
	require.ErrorContains(t, err, "member quota exceeded")
	require.Zero(t, f.db.Organization.GetX(f.setup, f.org).HeldBalance)
	require.Zero(t, f.db.OrganizationReservation.Query().CountX(f.setup))
}

func TestOrganizationDispatchFence(t *testing.T) {
	f, in := setupReservation(t)
	s := f.service
	r, err := s.Reserve(f.member, in)
	require.NoError(t, err)
	require.Equal(t, int64(12), r.PriceSnapshot)
	_, err = s.RecordPayment(f.owner, f.org, UnitPayment{"held", "debit", 90})
	require.Error(t, err)
	bad := in
	bad.ProjectID = f.second
	_, err = s.Reserve(f.member, bad)
	require.Error(t, err)
	bad = in
	bad.ReservationID = "second"
	_, err = s.Reserve(f.member, bad)
	require.Error(t, err)
	bad = in
	bad.Model = "other"
	require.Error(t, s.StartReservation(f.member, bad))
	require.NoError(t, s.StartReservation(f.member, in))
	require.Error(t, s.StartReservation(f.member, in))
	require.Error(t, s.Release(f.member, f.org, in.ReservationID))
	require.Error(t, s.Settle(f.member, f.org, in.ReservationID))
	require.NoError(t, s.SetBillingPolicy(f.owner, f.org, BillingPolicy{Tariffs: map[string]int64{"model": 50}}))
	f.db.OrganizationReservation.UpdateOneID(r.ID).SetProviderEvidence("response").SetOutcome("success").ExecX(f.setup)
	require.NoError(t, s.Settle(f.member, f.org, in.ReservationID))
	require.NoError(t, s.Settle(f.member, f.org, in.ReservationID))
	o := f.db.Organization.GetX(f.setup, f.org)
	require.Equal(t, int64(88), o.Balance)
	require.Zero(t, o.HeldBalance)
	require.Equal(t, 2, f.db.OrganizationEntry.Query().CountX(f.setup))
}

func TestOrganizationDispatchRejectsChangedAuthorization(t *testing.T) {
	for _, test := range []struct {
		name   string
		revoke func(*testing.T, organizationFixture)
	}{
		{"inactive-user", func(t *testing.T, f organizationFixture) {
			f.db.User.UpdateOneID(f.target).SetStatus(user.StatusDeactivated).ExecX(f.setup)
		}},
		{"archived-project", func(t *testing.T, f organizationFixture) {
			f.db.Project.UpdateOneID(f.first).SetStatus(project.StatusArchived).ExecX(f.setup)
		}},
		{"deleted-project", func(t *testing.T, f organizationFixture) {
			projects := NewProjectService(ProjectServiceParams{Ent: f.db})
			require.NoError(t, projects.DeleteProject(f.owner, f.first))
		}},
		{"archived-organization", func(t *testing.T, f organizationFixture) {
			require.NoError(t, f.service.SetArchived(f.owner, f.org, true))
		}},
		{"removed-member", func(t *testing.T, f organizationFixture) {
			f.db.UserProject.Delete().Where(userproject.UserIDEQ(f.target), userproject.ProjectIDEQ(f.first)).ExecX(f.setup)
		}},
		{"removed-scope", func(t *testing.T, f organizationFixture) {
			f.db.UserProject.Update().Where(userproject.UserIDEQ(f.target), userproject.ProjectIDEQ(f.first)).SetScopes([]string{}).ExecX(f.setup)
		}},
		{"reduced-quota", func(t *testing.T, f organizationFixture) {
			require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, BillingPolicy{
				Tariffs: map[string]int64{"model": 50}, MemberLimits: []MemberLimit{{UserID: f.target, Limit: 11}},
			}))
		}},
		{"removed-model-access", func(t *testing.T, f organizationFixture) {
			require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, BillingPolicy{
				Tariffs: map[string]int64{"model": 12}, Groups: []AccessGroup{{ID: "different", Models: []string{"other"}}},
				MemberLimits: []MemberLimit{{UserID: f.target, GroupID: "different"}},
			}))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, input := setupReservation(t)
			hold, err := f.service.Reserve(f.member, input)
			require.NoError(t, err)
			test.revoke(t, f)
			require.Error(t, f.service.StartReservation(f.member, input))
			current := f.db.OrganizationReservation.GetX(f.setup, hold.ID)
			require.Equal(t, organizationreservation.StatusPending, current.Status)
			require.EqualValues(t, 12, current.PriceSnapshot)
			require.EqualValues(t, 12, f.db.Organization.GetX(f.setup, f.org).HeldBalance)
			require.NoError(t, f.service.Release(f.member, f.org, hold.ReservationID))
			require.Zero(t, f.db.Organization.GetX(f.setup, f.org).HeldBalance)
			require.Equal(t, 1, f.db.OrganizationEntry.Query().CountX(f.setup))
		})
	}
}

func TestOrganizationTariffChangeDoesNotRepricePending(t *testing.T) {
	f, input := setupReservation(t)
	hold, err := f.service.Reserve(f.member, input)
	require.NoError(t, err)
	require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, BillingPolicy{Tariffs: map[string]int64{"model": 50}}))
	require.NoError(t, f.service.StartReservation(f.member, input))
	current := f.db.OrganizationReservation.GetX(f.setup, hold.ID)
	require.EqualValues(t, 12, current.PriceSnapshot)
	require.EqualValues(t, 12, current.Amount)
}

func TestOrganizationReservationRejectsAmbientTransaction(t *testing.T) {
	for _, name := range []string{"reserve", "start"} {
		t.Run(name, func(t *testing.T) {
			f, in := setupReservation(t)
			if name == "start" {
				_, err := f.service.Reserve(f.member, in)
				require.NoError(t, err)
			}
			tx, err := f.db.Tx(t.Context())
			require.NoError(t, err)
			txCtx := ent.NewContext(ent.NewTxContext(f.member, tx), tx.Client())
			if name == "reserve" {
				_, err = f.service.Reserve(txCtx, in)
			} else {
				err = f.service.StartReservation(txCtx, in)
			}
			require.NoError(t, tx.Rollback())
			require.ErrorContains(t, err, "independent transaction")
			if name == "reserve" {
				require.Zero(t, f.db.OrganizationReservation.Query().CountX(f.setup))
				require.Zero(t, f.db.Organization.GetX(f.setup, f.org).HeldBalance)
				return
			}
			require.Equal(t, organizationreservation.StatusPending, f.db.OrganizationReservation.Query().OnlyX(f.setup).Status)
			require.EqualValues(t, 12, f.db.Organization.GetX(f.setup, f.org).HeldBalance)
		})
	}
}

func TestOrganizationConcurrentHoldsRespectMemberLimit(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "holds.db") + "?_journal_mode=WAL&_busy_timeout=5000&_fk=1"
	clients := [2]*ent.Client{
		enttest.NewEntClient(t, "sqlite3", dsn),
		enttest.NewEntClient(t, "sqlite3", dsn),
	}
	defer clients[0].Close()
	defer clients[1].Close()

	setup := authz.WithTestBypass(t.Context())
	owner := createOwnerUser(t, setup, clients[0])
	ownerCtx := contexts.WithUser(authz.NewUserContext(t.Context(), owner.ID), owner)
	project := clients[0].Project.Create().SetName("shared-project").SaveX(setup)
	member := clients[0].User.Create().SetEmail("limit-member@example.com").SetPassword("unused").SaveX(setup)
	clients[0].UserProject.Create().SetUserID(member.ID).SetProjectID(project.ID).SetScopes([]string{"write_requests"}).SaveX(setup)

	organizations := NewOrganizationService(clients[0], nil)
	org, err := organizations.Create(ownerCtx, "Team", []int{project.ID})
	require.NoError(t, err)
	_, err = organizations.RecordPayment(ownerCtx, org, UnitPayment{Reference: "credit", Kind: "credit", Amount: 100})
	require.NoError(t, err)
	require.NoError(t, organizations.SetBillingPolicy(ownerCtx, org, BillingPolicy{
		Tariffs: map[string]int64{"model": 12}, MemberLimits: []MemberLimit{{UserID: member.ID, Limit: 20}},
	}))

	inputs := [2]ReservationInput{
		{OrganizationID: org, ProjectID: project.ID, UserID: member.ID, Principal: "user", Model: "model", ReservationID: "concurrent-1", Operation: "chat"},
		{OrganizationID: org, ProjectID: project.ID, UserID: member.ID, Principal: "user", Model: "model", ReservationID: "concurrent-2", Operation: "chat"},
	}
	var results [2]error
	started := make(chan struct{})
	done := make(chan int, 2)
	for i := range inputs {
		go func(index int, db *ent.Client, input ReservationInput) {
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Errorf("concurrent reservation panicked: %v", recovered)
					results[index] = errors.New("panic")
					done <- index
				}
			}()
			memberCtx := contexts.WithUser(authz.NewUserContext(ent.NewContext(t.Context(), db), member.ID), member)
			<-started
			_, results[index] = NewOrganizationService(db, nil).Reserve(memberCtx, input)
			done <- index
		}(i, clients[i], inputs[i])
	}
	close(started)
	<-done
	<-done
	require.NotEqual(t, results[0] == nil, results[1] == nil)
	require.Equal(t, 1, clients[0].OrganizationReservation.Query().CountX(setup))
	organization := clients[0].Organization.GetX(setup, org)
	require.EqualValues(t, 12, organization.HeldBalance)
	require.EqualValues(t, 100, organization.Balance)
}

func TestOrganizationCancelPending(t *testing.T) {
	f, in := setupReservation(t)
	_, err := f.service.Reserve(f.member, in)
	require.NoError(t, err)
	require.Error(t, f.service.Release(f.member, f.foreign, in.ReservationID))
	for range 2 {
		require.NoError(t, f.service.Release(f.member, f.org, in.ReservationID))
	}
	require.Error(t, f.service.StartReservation(f.member, in))
	require.Zero(t, f.db.Organization.GetX(f.setup, f.org).HeldBalance)
}

func TestOrganizationInterruptedDispatch(t *testing.T) {
	for _, state := range []string{"pending", "started", "success", "conflict", "unbilled"} {
		t.Run(state, func(t *testing.T) {
			f, in := setupReservation(t)
			s := f.service
			ctx := f.member
			id := in.ReservationID
			if state == "pending" || state == "started" {
				f.db.Organization.UpdateOneID(f.org).SetHeldBalance(12).ExecX(f.setup)
				f.db.OrganizationReservation.Create().SetOrganizationID(f.org).SetReservationID(id).SetMemberID(f.target).SetProjectID(f.first).SetAmount(12).SetModel(in.Model).SetPriceSnapshot(12).SetStatus(organizationreservation.Status(state)).SetDispatchBefore(time.Now().UTC().Add(-time.Hour)).SaveX(f.setup)
			} else {
				_, err := s.Reserve(ctx, in)
				require.NoError(t, err)
				require.NoError(t, s.StartReservation(ctx, in))
				outcome := "success"
				if state == "unbilled" {
					outcome = state
				}
				require.NoError(t, s.checkpoint(ctx, f.org, id, outcome, "response", false))
				if state == "conflict" {
					require.Error(t, s.checkpoint(ctx, f.org, id, "unbilled", "other", false))
				}
			}
			restarted := NewOrganizationService(f.db, s.users)
			t.Run("workers", func(t *testing.T) {
				for range 2 {
					t.Run("recover", func(t *testing.T) { t.Parallel(); require.NoError(t, restarted.RecoverReservation(ctx, f.org, id)) })
				}
			})
			if state == "started" || state == "conflict" {
				require.Equal(t, int64(12), f.db.Organization.GetX(f.setup, f.org).HeldBalance)
				_, err := s.ReservationReviews(ctx, f.org, 0)
				require.Error(t, err)
				rows, err := s.ReservationReviews(f.owner, f.org, 0)
				require.NoError(t, err)
				require.Len(t, rows, 1)
				require.Equal(t, id, rows[0].ReservationID)
				if state == "conflict" {
					require.Equal(t, "success", rows[0].Outcome)
					require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte("response"))), rows[0].ProviderEvidenceDigest)
				} else {
					require.Empty(t, rows[0].Outcome)
					require.Empty(t, rows[0].ProviderEvidenceDigest)
				}
				require.Error(t, s.ResolveReservation(ctx, f.org, id, "unbilled", "review"))
				require.NoError(t, s.ResolveReservation(f.owner, f.org, id, "unbilled", "review"))
				rows, err = s.ReservationReviews(f.owner, f.org, 0)
				require.NoError(t, err)
				require.Empty(t, rows)
			}
			o := f.db.Organization.GetX(f.setup, f.org)
			require.Zero(t, o.HeldBalance)
			if state == "success" {
				require.Equal(t, int64(88), o.Balance)
			} else {
				require.Equal(t, int64(100), o.Balance)
			}
		})
	}
}

func TestOrganizationKeyAttribution(t *testing.T) {
	for _, kind := range []apikey.Type{apikey.TypePersonal, apikey.TypeServiceAccount, apikey.TypeUser} {
		t.Run(string(kind), func(t *testing.T) {
			f, in := setupReservation(t)
			key := f.db.APIKey.Create().SetProjectID(f.first).SetUserID(f.target).SetType(kind).SetName(t.Name()).SetKey(t.Name()).SaveX(f.setup)
			ctx := contexts.WithProjectID(contexts.WithAPIKey(authz.NewAPIKeyContext(ent.NewContext(t.Context(), f.db), key.ID, f.first), key), f.first)
			_, err := f.service.ReserveForKey(contexts.WithProjectID(ctx, f.other), in)
			require.Error(t, err)
			ctx = contexts.WithProjectID(ctx, f.first)
			in.UserID = f.manager
			row, err := f.service.ReserveForKey(ctx, in)
			require.NoError(t, err)
			require.Equal(t, f.target, row.MemberID)
			require.Equal(t, string(kind), row.Principal)
			require.Equal(t, key.ID, row.APIKeyID)
			in.UserID, in.APIKeyID, in.Principal = f.target, key.ID, string(kind)
			f.db.APIKey.UpdateOne(key).SetStatus(apikey.StatusDisabled).ExecX(f.setup)
			require.Error(t, f.service.StartReservation(ctx, in))
			require.NoError(t, f.service.Release(ctx, f.org, in.ReservationID))
		})
	}
}

func TestOrganizationQuotaAndAccessChanges(t *testing.T) {
	f, in := setupReservation(t)
	require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, BillingPolicy{Tariffs: map[string]int64{"model": 12}, OrganizationLimit: 20}))
	_, err := f.service.Reserve(f.member, in)
	require.NoError(t, err)
	other := in
	other.ReservationID = "other"
	_, err = f.service.Reserve(f.admin, other)
	require.ErrorContains(t, err, "quota")
	require.NoError(t, f.service.SetArchived(f.owner, f.org, true))
	require.Error(t, f.service.StartReservation(f.member, in))
	require.NoError(t, f.service.SetArchived(f.owner, f.org, false))
	require.NoError(t, f.service.RemoveMember(f.owner, f.org, f.target))
	require.Error(t, f.service.StartReservation(f.member, in))
	require.NoError(t, f.service.Release(f.member, f.org, in.ReservationID))
}

func TestOrganizationConcurrentSettlement(t *testing.T) {
	f, in := setupReservation(t)
	s := f.service
	_, err := s.Reserve(f.member, in)
	require.NoError(t, err)
	require.NoError(t, s.StartReservation(f.member, in))
	require.NoError(t, s.checkpoint(f.member, f.org, in.ReservationID, "success", "response", false))
	t.Run("writers", func(t *testing.T) {
		for range 2 {
			t.Run("settle", func(t *testing.T) {
				t.Parallel()
				require.NoError(t, s.Settle(f.member, f.org, in.ReservationID))
			})
		}
	})
	require.Equal(t, int64(88), f.db.Organization.GetX(f.setup, f.org).Balance)
	require.Equal(t, 2, f.db.OrganizationEntry.Query().CountX(f.setup))
}

func TestOrganizationDispatchRechecksPermission(t *testing.T) {
	f, in := setupReservation(t)
	_, err := f.service.Reserve(f.member, in)
	require.NoError(t, err)
	f.db.UserProject.Update().Where(userproject.UserIDEQ(f.target), userproject.ProjectIDEQ(f.first)).SetScopes([]string{}).ExecX(f.setup)
	require.Error(t, f.service.StartReservation(f.member, in))
	require.NoError(t, f.service.Release(f.member, f.org, in.ReservationID))
}

func TestOrganizationCumulativeLimits(t *testing.T) {
	f, in := setupReservation(t)
	s := f.service
	policy := BillingPolicy{Tariffs: map[string]int64{"model": 12}, OrganizationLimit: 24, MemberLimits: []MemberLimit{{UserID: f.target, Limit: 12}}}
	require.NoError(t, s.SetBillingPolicy(f.owner, f.org, policy))
	_, err := s.Reserve(f.member, in)
	require.NoError(t, err)
	require.NoError(t, s.StartReservation(f.member, in))
	require.NoError(t, s.checkpoint(f.member, f.org, in.ReservationID, "success", "provider-response", false))
	require.NoError(t, s.Settle(f.member, f.org, in.ReservationID))
	in.ReservationID = "member-limit"
	_, err = s.Reserve(f.member, in)
	require.ErrorContains(t, err, "quota")
	in.ReservationID = "admin-hold"
	_, err = s.Reserve(f.admin, in)
	require.NoError(t, err)
	in.ReservationID = "organization-limit"
	_, err = s.Reserve(f.admin, in)
	require.ErrorContains(t, err, "quota")
	require.NoError(t, s.Release(f.admin, f.org, "admin-hold"))
	_, err = s.Reserve(f.admin, in)
	require.NoError(t, err)
	policy.MemberLimits[0].Limit = 0
	policy.OrganizationLimit = 0
	require.NoError(t, s.SetBillingPolicy(f.owner, f.org, policy))
	in.ReservationID = "unlimited"
	_, err = s.Reserve(f.member, in)
	require.NoError(t, err)
	require.Equal(t, int64(24), f.db.Organization.GetX(f.setup, f.org).HeldBalance)
}

func TestOrganizationOperationLifecycle(t *testing.T) {
	for _, op := range []string{"chat", "stream_chat", "speech", "transcription", "translation", "video", "realtime", "realtime_translation"} {
		t.Run(op, func(t *testing.T) {
			f, _ := setupReservation(t)
			require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, BillingPolicy{EnableInference: true, Tariffs: map[string]int64{"selected": 12}}))
			key := f.db.APIKey.Create().SetProjectID(f.first).SetUserID(f.target).SetType(apikey.TypeUser).SetName(t.Name()).SetKey(t.Name()).SaveX(f.setup)
			ctx := contexts.WithProjectID(contexts.WithAPIKey(authz.NewAPIKeyContext(ent.NewContext(t.Context(), f.db), key.ID, f.first), key), f.first)
			s := &RequestService{AbstractService: f.service.AbstractService, organizations: f.service}
			for i, scenario := range []string{"success", "failure", "cancellation", "incomplete"} {
				t.Run(scenario, func(t *testing.T) {
					req := &ent.Request{ID: i + 1, ProjectID: f.first, APIKeyID: key.ID, ChannelID: 1}
					active, err := s.BeginOrganizationOperation(ctx, req, "selected", op)
					require.NoError(t, err)
					require.True(t, active)
					_, err = s.BeginOrganizationOperation(ctx, req, "selected", op)
					require.Error(t, err)
					if op == "video" {
						require.NoError(t, s.finishOperation(ctx, req, request.StatusProcessing, "task", false))
					}
					status := request.StatusCompleted
					switch scenario {
					case "failure":
						status = request.StatusFailed
					case "cancellation":
						status = request.StatusCanceled
					case "success":
						f.db.UsageLog.Create().SetRequestID(req.ID).SetAPIKeyID(key.ID).SetProjectID(f.first).SetModelID("selected").SetTotalTokens(4).SaveX(f.setup)
					}
					for range 2 {
						require.NoError(t, s.finishOperation(ctx, req, status, "response", scenario == "success"))
					}
					row, err := reservationByID(f.setup, f.db, f.org, gatewayReference(req))
					require.NoError(t, err)
					require.Equal(t, op, row.Operation)
					if scenario == "success" {
						require.Equal(t, organizationreservation.StatusSettled, row.Status)
					} else {
						require.Equal(t, organizationreservation.StatusReview, row.Status)
					}
					require.Equal(t, int64(88), f.db.Organization.GetX(f.setup, f.org).Balance)
				})
			}
		})
	}
}

func TestOrganizationGatewayReusedCountersAfterRestore(t *testing.T) {
	f, _ := setupReservation(t)
	require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, BillingPolicy{EnableInference: true, Tariffs: map[string]int64{"model": 12}}))
	service := &RequestService{AbstractService: f.service.AbstractService, organizations: f.service}
	req := &ent.Request{ID: 1, ProjectID: f.first, UserID: &f.target, CreatedAt: time.Now().UTC()}
	old := *req
	old.CreatedAt = req.CreatedAt.Add(-time.Hour)
	for _, ref := range []string{legacyGatewayReference(req), gatewayReference(&old)} {
		f.db.OrganizationEntry.Create().SetOrganizationID(f.org).SetActorID(f.target).SetReference(ReservationDebitReference(ref)).SetKind("debit").SetAmount(12).SetBalance(100).SaveX(f.setup)
	}
	active, err := service.BeginOrganizationOperation(f.member, req, "model", "speech")
	require.NoError(t, err)
	require.True(t, active)
	reloaded := *req
	reloaded.CreatedAt = req.CreatedAt.Truncate(time.Microsecond)
	for range 2 {
		require.NoError(t, service.finishOperation(f.member, &reloaded, request.StatusCompleted, "provider", true))
	}
	wallet := f.db.Organization.GetX(f.setup, f.org)
	require.Zero(t, wallet.HeldBalance)
	require.EqualValues(t, 88, wallet.Balance)
}

func TestOrganizationMemberCountLimit(t *testing.T) {
	f := setupOrganizations(t)
	s := f.service
	require.Error(t, s.SetBillingPolicy(f.owner, f.org, BillingPolicy{MemberCountLimit: 1}))
	require.NoError(t, s.SetBillingPolicy(f.owner, f.org, BillingPolicy{MemberCountLimit: 2}))
	r := f.db.Role.Create().SetName("Member").SetLevel(role.LevelProject).SetProjectID(f.second).SaveX(f.setup)
	// Adding an existing organization member to another project does not consume a slot.
	require.NoError(t, s.AddMemberships(f.owner, f.org, f.target, []OrganizationGrant{{f.second, r.ID}}))
	other := f.db.User.Create().SetEmail("another@example.com").SetPassword("unused").SaveX(f.setup)
	require.ErrorContains(t, s.AddMemberships(f.owner, f.org, other.ID, []OrganizationGrant{{f.second, r.ID}}), "member limit")
	require.False(t, f.db.UserProject.Query().Where(userproject.UserIDEQ(other.ID)).ExistX(f.setup))
	require.NoError(t, s.SetBillingPolicy(f.owner, f.org, BillingPolicy{}))
	require.NoError(t, s.AddMemberships(f.owner, f.org, other.ID, []OrganizationGrant{{f.second, r.ID}}))
}

func TestOrganizationModelGrants(t *testing.T) {
	f, in := setupReservation(t)
	s := f.service
	policy := BillingPolicy{EnableInference: true, ModelGrants: []string{"model"}, Tariffs: map[string]int64{"model": 12, "other": 12}}
	require.NoError(t, s.SetBillingPolicy(f.owner, f.org, policy))
	denied := in
	denied.Model = "other"
	_, err := s.Reserve(f.member, denied)
	require.ErrorContains(t, err, "model access denied")
	row, err := s.Reserve(f.member, in)
	require.NoError(t, err)
	policy.ModelGrants = []string{}
	require.NoError(t, s.SetBillingPolicy(f.owner, f.org, policy))
	require.ErrorContains(t, s.StartReservation(f.member, in), "model access denied")
	require.Equal(t, organizationreservation.StatusPending, f.db.OrganizationReservation.GetX(f.setup, row.ID).Status)
	policy.EnableInference = false
	require.NoError(t, s.SetBillingPolicy(f.owner, f.org, policy))
	gateway := &RequestService{AbstractService: s.AbstractService, organizations: s}
	_, err = gateway.BeginOrganizationOperation(f.member, &ent.Request{ID: 1, ProjectID: f.first}, "model", "chat")
	require.ErrorContains(t, err, "model access denied")
}

func TestOrganizationCreateModelGrants(t *testing.T) {
	f := setupOrganizations(t)
	project := f.db.Project.Create().SetName("new-project").SaveX(f.setup)
	id, err := f.service.CreateWithOptions(f.owner, "granted", []int{project.ID}, OrganizationCreateOptions{ModelGrants: []string{"allowed"}})
	require.NoError(t, err)
	policy, err := f.service.BillingPolicy(f.owner, id)
	require.NoError(t, err)
	require.Equal(t, []string{"allowed"}, policy.ModelGrants)
	require.ErrorContains(t, checkOrganizationModelGrant(policy, "other"), "model access denied")
	_, err = f.service.CreateWithOptions(f.owner, "invalid", []int{project.ID}, OrganizationCreateOptions{ModelGrants: []string{" "}})
	require.Error(t, err)
}

func TestOrganizationKeyLifecycle(t *testing.T) {
	f := setupOrganizations(t)
	projects := NewProjectService(ProjectServiceParams{Ent: f.db})
	keys := NewAPIKeyService(APIKeyServiceParams{Ent: f.db, ProjectService: projects, KeyPrefix: "test"})
	defer keys.Stop()
	f.service.keys = keys
	s := f.service
	in := OrganizationKeyInput{Name: "automation", Scopes: []string{"write_requests"}}
	_, err := s.IssueOrganizationKey(f.member, f.org, f.first, in)
	require.Error(t, err)
	_, err = s.IssueOrganizationKey(f.admin, f.org, f.other, in)
	require.Error(t, err)
	key, err := s.IssueOrganizationKey(f.admin, f.org, f.first, in)
	require.NoError(t, err)
	require.NotEmpty(t, key.Key)
	list, err := s.OrganizationKeys(f.admin, f.org)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Empty(t, list[0].Key)
	require.Error(t, s.RevokeOrganizationKey(f.admin, f.org, f.second, key.ID))
	rotated, err := s.RotateOrganizationKey(f.admin, f.org, f.first, key.ID)
	require.NoError(t, err)
	require.NotEqual(t, key.Key, rotated.Key)
	require.False(t, f.db.APIKey.Query().Where(apikey.KeyEQ(key.Key)).ExistX(f.setup))
	require.NoError(t, s.RevokeOrganizationKey(f.admin, f.org, f.first, key.ID))
	require.Equal(t, apikey.StatusArchived, f.db.APIKey.GetX(f.setup, key.ID).Status)
	_, err = s.RotateOrganizationKey(f.admin, f.org, f.first, key.ID)
	require.Error(t, err)
}

func TestOrganizationControlledOverdraft(t *testing.T) {
	f, in := setupReservation(t)
	policy := BillingPolicy{EnableInference: true, OverdraftLimit: 20, Tariffs: map[string]int64{"model": 110}}
	require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, policy))
	row, err := f.service.Reserve(f.member, in)
	require.NoError(t, err)
	require.EqualValues(t, 110, row.Amount)
	require.NoError(t, f.service.StartReservation(f.member, in))
	require.NoError(t, f.service.checkpoint(f.member, f.org, in.ReservationID, "success", "verified", false))
	require.NoError(t, f.service.Settle(f.member, f.org, in.ReservationID))
	wallet := f.db.Organization.GetX(f.setup, f.org)
	require.Zero(t, wallet.Balance)
	current, err := f.service.BillingPolicy(f.owner, f.org)
	require.NoError(t, err)
	require.EqualValues(t, 10, current.OverdraftUsed)
	_, err = f.service.RecordPayment(f.owner, f.org, UnitPayment{Reference: "repay", Kind: "credit", Amount: 10})
	require.NoError(t, err)
	current, err = f.service.BillingPolicy(f.owner, f.org)
	require.NoError(t, err)
	require.Zero(t, current.OverdraftUsed)
	wallet = f.db.Organization.GetX(f.setup, f.org)
	require.Zero(t, wallet.Balance)
	_, err = f.service.RecordPayment(f.owner, f.org, UnitPayment{Reference: "credit", Kind: "credit", Amount: 5})
	require.NoError(t, err)
	require.EqualValues(t, 5, f.db.Organization.GetX(f.setup, f.org).Balance)
}
