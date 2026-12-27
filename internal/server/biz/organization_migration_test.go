// 职责: 验证已有项目升级组织表时数据不变且重复迁移安全。
// 关联文件:
//   internal/ent/schema/organization.go
//   internal/ent/schema/organization_project.go
//   internal/ent/schema/organization_entry.go

package biz

import (
	"testing"

	"entgo.io/ent/dialect/sql/schema"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/migrate"
)

func TestOrganizationMigration(t *testing.T) {
	db, err := ent.Open("sqlite3", "file:organization-migration?mode=memory&cache=shared")
	require.NoError(t, err)
	defer db.Close()
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), db))
	var previous []*schema.Table
	for _, table := range migrate.Tables {
		switch table.Name {
		case "organizations", "organization_projects", "organization_entries", "organization_reservations":
			continue
		}
		previous = append(previous, table)
	}
	require.NoError(t, migrate.Create(ctx, db.Schema, previous, migrate.WithForeignKeys(false)))
	p := db.Project.Create().SetName("existing").SaveX(ctx)
	for range 2 {
		require.NoError(t, db.Schema.Create(ctx, migrate.WithForeignKeys(false)))
		require.Equal(t, p.Name, db.Project.GetX(ctx, p.ID).Name)
		require.Zero(t, db.Organization.Query().CountX(ctx))
		require.Zero(t, db.OrganizationEntry.Query().CountX(ctx))
		require.Zero(t, db.OrganizationProject.Query().CountX(ctx))
	}
}
