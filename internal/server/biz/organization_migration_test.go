// 职责: 验证已有项目升级组织表时数据不变且重复迁移安全。
// 关联文件:
//   internal/ent/schema/organization.go
//   internal/ent/schema/organization_project.go
//   internal/ent/schema/organization_entry.go
//   internal/ent/schema/organization_reservation.go

package biz

import (
	"database/sql"
	"os"
	"path/filepath"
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

// A closed SQLite file is a consistent database snapshot, including the ledger.
// Exercise both rollback to the pre-upgrade file and a restore of the upgraded one.
func TestOrganizationSnapshotUpgrade(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "source.db")
	old, err := sql.Open("sqlite3", file)
	require.NoError(t, err)
	_, err = old.Exec(`CREATE TABLE organization_reservations (
 id integer PRIMARY KEY AUTOINCREMENT, created_at datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,
 updated_at datetime NOT NULL DEFAULT CURRENT_TIMESTAMP, reservation_id text NOT NULL,
 organization_id integer NOT NULL,member_id integer NOT NULL,project_id integer NOT NULL,
 model text NOT NULL,amount integer NOT NULL,settled_amount integer NOT NULL DEFAULT 0,
 status text NOT NULL DEFAULT 'pending')`)
	require.NoError(t, err)
	_, err = old.Exec(`INSERT INTO organization_reservations(reservation_id,organization_id,member_id,project_id,model,amount) VALUES ('legacy',1,1,1,'model',4)`)
	require.NoError(t, err)
	require.NoError(t, old.Close())
	copyFile := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		target := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(target, data, 0o600))
		return target
	}
	before := copyFile("before.db")
	db, err := ent.Open("sqlite3", file)
	require.NoError(t, err)
	ctx := authz.WithTestBypass(t.Context())
	require.NoError(t, db.Schema.Create(ctx, migrate.WithForeignKeys(false)))
	row := db.OrganizationReservation.Query().OnlyX(ctx)
	require.Zero(t, row.PriceSnapshot)
	require.Nil(t, row.DispatchBefore)
	org := db.Organization.Create().SetName("team").SetBalance(10).SetHeldBalance(4).SaveX(ctx)
	db.OrganizationEntry.Create().SetOrganizationID(org.ID).SetActorID(1).SetAmount(10).SetBalance(10).SetReference("initial").SetKind("credit").SaveX(ctx)
	require.NoError(t, db.Close())
	after := copyFile("restored.db")
	for _, name := range []string{before, after} {
		legacy, err := sql.Open("sqlite3", name)
		require.NoError(t, err)
		var amount int64
		require.NoError(t, legacy.QueryRow("SELECT amount FROM organization_reservations WHERE reservation_id='legacy'").Scan(&amount))
		require.Equal(t, int64(4), amount)
		require.NoError(t, legacy.Close())
	}
	restored, err := ent.Open("sqlite3", after)
	require.NoError(t, err)
	defer restored.Close()
	require.Equal(t, restored.OrganizationEntry.Query().OnlyX(ctx).Balance, restored.Organization.Query().OnlyX(ctx).Balance)
	require.Equal(t, restored.OrganizationReservation.Query().OnlyX(ctx).Amount, restored.Organization.Query().OnlyX(ctx).HeldBalance)
}
