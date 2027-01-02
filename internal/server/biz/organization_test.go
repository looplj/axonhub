// 职责: 验证组织权限、项目隔离、成员事务与整数收支。
// 关联文件:
//   internal/server/biz/organization.go
//   internal/server/biz/organization_report.go
//   internal/server/biz/organization_wallet.go

package biz

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/organizationentry"
	"github.com/looplj/axonhub/internal/ent/organizationproject"
	"github.com/looplj/axonhub/internal/ent/project"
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
