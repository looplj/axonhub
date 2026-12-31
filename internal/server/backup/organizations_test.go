// 职责: 通过应用备份与还原接口验证组织和项目映射的完整性。
// 关联文件:
//   internal/server/backup/organizations.go
//   internal/server/backup/backup_test.go
// 注意事项: 源和目标使用独立数据库；目标项目的数字标识不同于来源。

package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/organization"
	"github.com/looplj/axonhub/internal/ent/organizationproject"
	"github.com/looplj/axonhub/internal/ent/organizationreservation"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/server/biz"
)

func organizationBackupDB(t *testing.T) (*ent.Client, *BackupService, context.Context, context.Context) {
	t.Helper()
	db := enttest.NewEntClient(t, "sqlite3", "file:"+filepath.Join(t.TempDir(), "backup.db")+"?_fk=1")
	t.Cleanup(func() { _ = db.Close() })
	setup := authz.WithTestBypass(t.Context())
	owner := db.User.Create().SetEmail("backup@example.com").SetPassword("unused").SetIsOwner(true).SaveX(setup)
	session := contexts.WithUser(authz.NewUserContext(t.Context(), owner.ID), owner)
	return db, NewBackupService(BackupServiceParams{
		Ent:            db,
		ProjectService: biz.NewProjectService(biz.ProjectServiceParams{Ent: db}),
	}), setup, session
}

type trackingReader struct{ read bool }

func (r *trackingReader) Read([]byte) (int, error) {
	r.read = true
	return 0, io.EOF
}

func TestRestoreRejectsNonOwnerBeforeDecoding(t *testing.T) {
	db, svc, setup, _ := organizationBackupDB(t)
	member := db.User.Create().SetEmail("member@example.com").SetPassword("unused").SaveX(setup)
	memberCtx := contexts.WithUser(authz.NewUserContext(t.Context(), member.ID), member)

	reader := &trackingReader{}
	require.Error(t, svc.Restore(memberCtx, reader, RestoreOptions{IncludeProjects: true}))
	require.False(t, reader.read, "restore must reject non-owners before reading the upload")
}

func TestOrganizationBackupRestore(t *testing.T) {
	source, backup, srcSetup, srcOwner := organizationBackupDB(t)
	p := source.Project.Create().SetName("team-project").SetStatus(project.StatusArchived).SaveX(srcSetup)
	archived := source.Organization.Create().SetName("archived-team").SetArchived(true).SaveX(srcSetup)
	empty := source.Organization.Create().SetName("empty-team").SaveX(srcSetup)
	link := source.OrganizationProject.Create().SetOrganizationID(archived.ID).SetProjectID(p.ID).SaveX(srcSetup)
	data, err := backup.Backup(srcOwner, BackupOptions{IncludeProjects: true})
	require.NoError(t, err)

	dest, restore, dstSetup, dstOwner := organizationBackupDB(t)
	dest.Project.Create().SetName("occupies-source-id").SaveX(dstSetup)
	opts := RestoreOptions{IncludeProjects: true, ProjectConflictStrategy: ConflictStrategySkip}
	for range 2 {
		require.NoError(t, restore.Restore(dstOwner, bytes.NewReader(data), opts))
		dstProject := dest.Project.Query().Where(project.NameEQ(p.Name)).OnlyX(dstSetup)
		require.NotEqual(t, p.ID, dstProject.ID)
		require.Equal(t, project.StatusArchived, dstProject.Status)
		dstArchive := dest.Organization.Query().Where(organization.NameEQ(archived.Name)).OnlyX(dstSetup)
		dstLink := dest.OrganizationProject.Query().Where(organizationproject.ProjectIDEQ(dstProject.ID)).OnlyX(dstSetup)
		require.Equal(t, dstArchive.ID, dstLink.OrganizationID)
		require.True(t, link.CreatedAt.Equal(dstLink.CreatedAt))
		require.True(t, dstArchive.Archived)
		require.True(t, archived.CreatedAt.Equal(dstArchive.CreatedAt))
		dstEmpty := dest.Organization.Query().Where(organization.NameEQ(empty.Name)).OnlyX(dstSetup)
		require.False(t, dstEmpty.Archived)
		require.Equal(t, 2, dest.Organization.Query().CountX(dstSetup))
		require.Equal(t, 1, dest.OrganizationProject.Query().CountX(dstSetup))
	}

	require.ErrorContains(t, restore.Restore(dstOwner, bytes.NewReader(data), RestoreOptions{
		IncludeProjects: true, ProjectConflictStrategy: ConflictStrategyError,
	}), "already exists")
}

func TestOrganizationBackupPreservesBillingPolicy(t *testing.T) {
	source, backup, setup, owner := organizationBackupDB(t)
	source.Organization.Create().SetName("priced").SetBillingPolicy(map[string]interface{}{
		"tariffs": map[string]interface{}{"input": 3}, "member_limit": 7,
	}).SaveX(setup)
	raw, err := backup.Backup(owner, BackupOptions{IncludeProjects: true})
	require.NoError(t, err)
	dest, restore, dstSetup, dstOwner := organizationBackupDB(t)
	require.NoError(t, restore.Restore(dstOwner, bytes.NewReader(raw), RestoreOptions{IncludeProjects: true}))
	policy := dest.Organization.Query().Where(organization.NameEQ("priced")).OnlyX(dstSetup).BillingPolicy
	require.Equal(t, map[string]interface{}{"tariffs": map[string]interface{}{"input": float64(3)}, "member_limit": float64(7)}, policy)
}

func TestOrganizationBackupRejectsSettlementWithoutDebit(t *testing.T) {
	db, backup, setup, owner := organizationBackupDB(t)
	org := db.Organization.Create().SetName("reserved").SaveX(setup)
	db.OrganizationReservation.Create().SetReservationID("request-1").SetOrganizationID(org.ID).
		SetMemberID(1).SetProjectID(1).SetModel("model").SetAmount(5).SetStatus(organizationreservation.StatusSettled).SaveX(setup)
	_, err := backup.Backup(owner, BackupOptions{IncludeProjects: true})
	require.ErrorContains(t, err, "organization reservations exist")
}

func TestOrganizationBackupInvalidLinksRollback(t *testing.T) {
	source, backup, setup, owner := organizationBackupDB(t)
	p := source.Project.Create().SetName("team-project").SaveX(setup)
	org := source.Organization.Create().SetName("team").SaveX(setup)
	source.OrganizationProject.Create().SetOrganizationID(org.ID).SetProjectID(p.ID).SaveX(setup)
	raw, err := backup.Backup(owner, BackupOptions{IncludeProjects: true})
	require.NoError(t, err)

	for _, test := range []struct {
		name   string
		mutate func(*BackupData)
	}{
		{"missing-project", func(data *BackupData) { data.Projects = nil }},
		{"missing-organization", func(data *BackupData) { data.Organizations = nil }},
		{"duplicate-link", func(data *BackupData) {
			data.OrganizationLinks = append(data.OrganizationLinks, data.OrganizationLinks[0])
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var data BackupData
			require.NoError(t, json.Unmarshal(raw, &data))
			test.mutate(&data)
			encoded, err := json.Marshal(data)
			require.NoError(t, err)
			dest, restore, dstSetup, dstOwner := organizationBackupDB(t)
			require.Error(t, restore.Restore(dstOwner, bytes.NewReader(encoded), RestoreOptions{IncludeProjects: true}))
			require.Zero(t, dest.Project.Query().CountX(dstSetup))
			require.Zero(t, dest.Organization.Query().CountX(dstSetup))
			require.Zero(t, dest.OrganizationProject.Query().CountX(dstSetup))
		})
	}

	t.Run("cross-organization-conflict", func(t *testing.T) {
		dest, restore, dstSetup, dstOwner := organizationBackupDB(t)
		existing := dest.Project.Create().SetName(p.Name).SaveX(dstSetup)
		foreign := dest.Organization.Create().SetName("other").SaveX(dstSetup)
		dest.OrganizationProject.Create().SetOrganizationID(foreign.ID).SetProjectID(existing.ID).SaveX(dstSetup)
		err := restore.Restore(dstOwner, bytes.NewReader(raw), RestoreOptions{
			IncludeProjects: true, ProjectConflictStrategy: ConflictStrategySkip,
		})
		require.ErrorContains(t, err, "already belongs to a different organization")
		require.Equal(t, 1, dest.Organization.Query().CountX(dstSetup))
		require.Equal(t, foreign.ID, dest.OrganizationProject.Query().OnlyX(dstSetup).OrganizationID)
	})
}

func TestOrganizationBackupLegacyAndStaleOwner(t *testing.T) {
	db, svc, setup, owner := organizationBackupDB(t)
	legacy := []byte(`{"version":"1.0","projects":[{"name":"legacy","status":"active"}]}`)
	opts := RestoreOptions{IncludeProjects: true}
	require.NoError(t, svc.Restore(owner, bytes.NewReader(legacy), opts))
	require.Equal(t, "legacy", db.Project.Query().OnlyX(setup).Name)

	actor, _ := contexts.GetUser(owner)
	db.User.UpdateOneID(actor.ID).SetIsOwner(false).ExecX(setup)
	_, err := svc.Backup(owner, BackupOptions{IncludeProjects: true})
	require.Error(t, err)
	require.Error(t, svc.Restore(owner, bytes.NewReader(legacy), opts))
}

func TestOrganizationBackupFreshMappingAndSettlement(t *testing.T) {
	source, backup, setup, owner := organizationBackupDB(t)
	actor := source.User.Query().OnlyX(setup)
	source.Project.Create().SetName("portable").SaveX(setup)
	org := source.Organization.Create().SetName("team").SetBalance(88).SetBillingPolicy(map[string]any{
		"tariffs": map[string]int{"model": 12}, "accessGroups": []biz.AccessGroup{{ID: "team", Models: []string{"model"}}},
		"memberLimits": []biz.MemberLimit{{UserID: actor.ID, GroupID: "team", Limit: 20}},
	}).SaveX(setup)
	source.OrganizationEntry.Create().SetOrganizationID(org.ID).SetActorID(actor.ID).SetReference("initial").SetKind("credit").SetAmount(100).SetBalance(100).SaveX(setup)
	ref := biz.ReservationDebitReference("completed")
	source.OrganizationEntry.Create().SetOrganizationID(org.ID).SetActorID(actor.ID).SetReference(ref).SetKind("debit").SetAmount(12).SetBalance(88).SaveX(setup)
	source.OrganizationReservation.Create().SetReservationID("completed").SetOrganizationID(org.ID).SetMemberID(actor.ID).SetProjectID(1).SetModel("model").SetStatus(organizationreservation.StatusSettled).SetAmount(12).SetSettledAmount(12).SaveX(setup)
	source.OrganizationReservation.Create().SetReservationID("cancelled").SetOrganizationID(org.ID).
		SetMemberID(actor.ID).SetProjectID(1).SetModel("model").SetStatus(organizationreservation.StatusReleased).
		SetAmount(12).SaveX(setup)
	raw, err := backup.Backup(owner, BackupOptions{IncludeProjects: true})
	require.NoError(t, err)
	dest, restore, ds, do := organizationBackupDB(t)
	target := dest.User.Create().SetEmail("new@example.com").SetPassword("unused").SaveX(ds)
	require.NotEqual(t, actor.ID, target.ID)
	opts := RestoreOptions{IncludeProjects: true, ProjectConflictStrategy: ConflictStrategySkip}
	require.ErrorContains(t, restore.Restore(do, bytes.NewReader(raw), opts), "no verifiable actor")
	require.Zero(t, dest.Project.Query().CountX(ds))
	opts.OrganizationUserIDs = map[OrganizationIdentity]int{{Email: actor.Email, CreatedAt: actor.CreatedAt}: target.ID, {Email: "another@example.com", CreatedAt: actor.CreatedAt}: target.ID}
	require.ErrorContains(t, restore.Restore(do, bytes.NewReader(raw), opts), "ambiguous organization user mapping")
	require.Zero(t, dest.Organization.Query().CountX(ds))
	opts.OrganizationUserIDs = map[OrganizationIdentity]int{{Email: actor.Email, CreatedAt: actor.CreatedAt}: target.ID}
	require.NoError(t, restore.Restore(do, bytes.NewReader(raw), opts))
	opts.OrganizationUserIDs = nil
	opts.OrganizationUserMappings = []*OrganizationUserMapping{{SourceEmail: actor.Email, DestinationEmail: target.Email}}
	require.NoError(t, restore.Restore(do, bytes.NewReader(raw), opts))
	wallet := dest.Organization.Query().OnlyX(ds)
	require.EqualValues(t, 88, wallet.Balance)
	limits, err := policyLimits(wallet.BillingPolicy)
	require.NoError(t, err)
	require.Equal(t, []biz.MemberLimit{{UserID: target.ID, GroupID: "team", Limit: 20}}, limits)
	entries := dest.OrganizationEntry.Query().AllX(ds)
	require.Len(t, entries, 2)
	for _, e := range entries {
		require.Equal(t, target.ID, e.ActorID)
	}
}
