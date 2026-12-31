// 职责: 验证系统所有者通过 GraphQL 在新实例还原项目和组织账本。
// 关联文件:
//   internal/server/gql/backup.graphql
//   internal/server/gql/backup.resolvers.go
//   internal/server/backup/organization_ledger.go
// 注意事项: 映射必须来自还原输入，上传的备份不能指定目标账户。

package gql

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/99designs/gqlgen/graphql"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/server/backup"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestOrganizationBackupOperatorMapping(t *testing.T) {
	setup := authz.WithTestBypass(t.Context())
	instance := func(email string) (*ent.Client, *mutationResolver, context.Context) {
		db := enttest.NewEntClient(t, "sqlite3", "file:"+filepath.Join(t.TempDir(), "operator.db")+"?_fk=1")
		t.Cleanup(func() { _ = db.Close() })
		owner := db.User.Create().SetIsOwner(true).SetEmail(email).SetPassword("unused").SaveX(setup)
		svc := backup.NewBackupService(backup.BackupServiceParams{
			Ent:            db,
			ProjectService: biz.NewProjectService(biz.ProjectServiceParams{Ent: db}),
		})
		return db, &mutationResolver{&Resolver{backupService: svc}}, contexts.WithUser(authz.NewUserContext(t.Context(), owner.ID), owner)
	}
	src, export, source := instance("source@example.com")
	org := src.Organization.Create().SetName("funded").SetBalance(20).SaveX(setup)
	project := src.Project.Create().SetName("project").SaveX(setup)
	src.OrganizationProject.Create().SetOrganizationID(org.ID).SetProjectID(project.ID).SaveX(setup)
	src.OrganizationEntry.Create().SetOrganizationID(org.ID).SetActorID(src.User.Query().OnlyIDX(setup)).SetKind("credit").SetAmount(20).SetBalance(20).SetReference("credit").SaveX(setup)
	ec := &executionContext{}
	opts, err := ec.unmarshalInputBackupOptionsInput(source, map[string]any{"includeProjects": true, "includeUsageStats": false, "includeModelPrices": false})
	require.NoError(t, err)
	payload, err := export.Backup(source, opts)
	require.NoError(t, err)
	require.NotNil(t, payload.Data)
	dst, restore, owner := instance("owner@example.com")
	target := dst.User.Create().SetEmail("mapped@example.com").SetPassword("unused").SaveX(setup)
	input := map[string]any{"includeProjects": true, "includeUsageStats": false, "includeModelPrices": false}
	run := func() error {
		options, err := ec.unmarshalInputRestoreOptionsInput(owner, input)
		require.NoError(t, err)
		require.Equal(t, backup.ConflictStrategyError, options.ProjectConflictStrategy)
		_, err = restore.Restore(owner, graphql.Upload{File: strings.NewReader(*payload.Data)}, options)
		return err
	}
	require.ErrorContains(t, run(), "no verifiable actor")
	pair := map[string]any{"sourceEmail": "source@example.com", "destinationEmail": target.Email}
	input["organizationUserMappings"] = []any{pair, pair}
	require.ErrorContains(t, run(), "duplicate organization user mapping")
	require.Zero(t, dst.Project.Query().CountX(setup))
	input["organizationUserMappings"] = []any{pair}
	require.NoError(t, run())
	require.Equal(t, target.ID, dst.OrganizationEntry.Query().OnlyX(setup).ActorID)
	require.EqualValues(t, 20, dst.Organization.Query().OnlyX(setup).Balance)
	require.Equal(t, 1, dst.OrganizationProject.Query().CountX(setup))
}
