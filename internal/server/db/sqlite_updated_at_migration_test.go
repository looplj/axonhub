package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/system"
	"github.com/looplj/axonhub/internal/objects"
)

func TestNormalizeSQLiteUpdatedAt_RewritesLegacyFormatsAndRestoresOptimisticLock(t *testing.T) {
	ctx := authz.WithTestBypass(context.Background())
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "sqlite-updated-at.db"))

	client := NewEntClient(Config{Dialect: "sqlite3", DSN: dsn})

	cases := []struct {
		name      string
		legacyRaw string
		wantRaw   string
	}{
		{
			name:      "fixed-nine-digit-zero-fraction",
			legacyRaw: "2026-09-25 14:06:46.000000000 +0000 UTC",
			wantRaw:   "2026-09-25 14:06:46 +0000 UTC",
		},
		{
			name:      "trailing-zero-fraction",
			legacyRaw: "2026-09-25 14:06:46.123000000 +0000 UTC",
			wantRaw:   "2026-09-25 14:06:46.123 +0000 UTC",
		},
		{
			name:      "local-tz-with-monotonic",
			legacyRaw: "2026-08-18 00:13:11.396794292 +0800 CST m=+0.000011483",
			wantRaw:   "2026-08-17 16:13:11.396794292 +0000 UTC",
		},
		{
			name:      "bare-sqlite-current-timestamp",
			legacyRaw: "2026-09-25 14:06:46",
			wantRaw:   "2026-09-25 14:06:46 +0000 UTC",
		},
		{
			name:      "rfc3339-utc",
			legacyRaw: "2026-09-25T14:06:46Z",
			wantRaw:   "2026-09-25 14:06:46 +0000 UTC",
		},
		{
			name:      "already-canonical",
			legacyRaw: "2026-10-25 10:23:00.013299537 +0000 UTC",
			wantRaw:   "2026-10-25 10:23:00.013299537 +0000 UTC",
		},
	}

	channelIDs := make([]int, len(cases))
	for i, tc := range cases {
		ch := client.Channel.Create().
			SetName(tc.name).
			SetType(channel.TypeOpenai).
			SetBaseURL("https://api.openai.com/v1").
			SetCredentials(objects.ChannelCredentials{APIKey: "sk-test"}).
			SetSupportedModels([]string{"gpt-4o"}).
			SetDefaultTestModel("gpt-4o").
			SaveX(ctx)
		channelIDs[i] = ch.ID
	}

	sysRow := client.System.Create().
		SetKey("test_optimistic_lock_key").
		SetValue(`{"enabled":true}`).
		SaveX(ctx)

	// Inject legacy non-canonical updated_at strings via raw SQL.
	rawDB, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	for i, tc := range cases {
		_, err = rawDB.ExecContext(ctx, "UPDATE channels SET updated_at = ? WHERE id = ?", tc.legacyRaw, channelIDs[i])
		require.NoError(t, err)
	}
	_, err = rawDB.ExecContext(ctx, "UPDATE systems SET updated_at = ? WHERE id = ?", "2026-09-25 14:06:46.000000000 +0000 UTC", sysRow.ID)
	require.NoError(t, err)

	// Before normalization, optimistic lock fails on the .000000000 row.
	loadedBefore := client.Channel.GetX(ctx, channelIDs[0])
	_, err = client.Channel.UpdateOneID(channelIDs[0]).
		Where(channel.UpdatedAtEQ(loadedBefore.UpdatedAt)).
		SetBaseURL("https://example.com/v1").
		Save(ctx)
	require.True(t, ent.IsNotFound(err), "expected optimistic lock mismatch before normalization, got: %v", err)

	require.NoError(t, client.Close())

	// Reopening via NewEntClient runs normalizeSQLiteUpdatedAt.
	migrated := NewEntClient(Config{Dialect: "sqlite3", DSN: dsn})
	defer migrated.Close()

	for i, tc := range cases {
		var stored string
		err = rawDB.QueryRowContext(ctx, "SELECT CAST(updated_at AS TEXT) FROM channels WHERE id = ?", channelIDs[i]).Scan(&stored)
		require.NoError(t, err)
		require.Equal(t, tc.wantRaw, stored, "channel %s", tc.name)

		loaded := migrated.Channel.GetX(ctx, channelIDs[i])
		updated, updateErr := migrated.Channel.UpdateOneID(channelIDs[i]).
			Where(channel.UpdatedAtEQ(loaded.UpdatedAt)).
			SetRemark("updated-" + tc.name).
			Save(ctx)
		require.NoError(t, updateErr, "channel %s optimistic lock update must succeed", tc.name)
		require.Equal(t, "updated-"+tc.name, *updated.Remark)
	}

	var storedSys string
	err = rawDB.QueryRowContext(ctx, "SELECT CAST(updated_at AS TEXT) FROM systems WHERE id = ?", sysRow.ID).Scan(&storedSys)
	require.NoError(t, err)
	require.Equal(t, "2026-09-25 14:06:46 +0000 UTC", storedSys)

	loadedSys := migrated.System.GetX(ctx, sysRow.ID)
	affected, err := migrated.System.Update().
		Where(system.IDEQ(sysRow.ID), system.UpdatedAtEQ(loadedSys.UpdatedAt)).
		SetValue(`{"enabled":false}`).
		Save(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, affected)

	// Idempotent second pass must succeed without error.
	require.NoError(t, normalizeSQLiteUpdatedAt(ctx, dialect.SQLite, rawDB))
	require.NoError(t, rawDB.Close())
}

func TestNormalizeSQLiteUpdatedAt_NoOpForNonSQLiteDialects(t *testing.T) {
	ctx := context.Background()
	require.NoError(t, normalizeSQLiteUpdatedAt(ctx, dialect.Postgres, nil))
	require.NoError(t, normalizeSQLiteUpdatedAt(ctx, dialect.MySQL, nil))
}
