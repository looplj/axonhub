package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/looplj/axonhub/internal/log"
)

// sqliteOptimisticLockTables lists tables whose rows are guarded by
// WHERE updated_at = ? compare-and-set predicates.
var sqliteOptimisticLockTables = []sqliteLockTable{
	{
		name:      "channels",
		selectSQL: "SELECT id, CAST(updated_at AS TEXT), updated_at FROM channels WHERE updated_at IS NOT NULL",
		updateSQL: "UPDATE channels SET updated_at = ? WHERE id = ? AND CAST(updated_at AS TEXT) = ? AND updated_at != ?",
	},
	{
		name:      "systems",
		selectSQL: "SELECT id, CAST(updated_at AS TEXT), updated_at FROM systems WHERE updated_at IS NOT NULL",
		updateSQL: "UPDATE systems SET updated_at = ? WHERE id = ? AND CAST(updated_at AS TEXT) = ? AND updated_at != ?",
	},
}

type sqliteLockTable struct {
	name      string
	selectSQL string
	updateSQL string
}

type pendingSQLiteUpdatedAt struct {
	id        int64
	raw       string
	canonical time.Time
}

// normalizeSQLiteUpdatedAt rewrites non-canonical updated_at strings on SQLite
// tables that use optimistic locking (WHERE updated_at = ?).
//
// SQLite stores DATETIME columns as TEXT and compares WHERE updated_at = ? by
// literal string equality. modernc.org/sqlite accepts historical formats on read
// (fixed 9-digit zero-padded fractions like ".000000000", trailing fractional
// zeros, monotonic clock suffixes "m=+...", bare CURRENT_TIMESTAMP values, and
// RFC3339), but always binds time.Time parameters via time.Time.String(), which
// strips trailing zeros and monotonic readings. Rewriting non-canonical rows
// through the active SQLite driver restores exact round-trip matching.
//
// On PostgreSQL and MySQL/TiDB, updated_at is a native timestamp column so this
// is a no-op.
func normalizeSQLiteUpdatedAt(ctx context.Context, dbDialect string, db *sql.DB) error {
	if dialectFamily(dbDialect) != "sqlite" {
		return nil
	}

	// Probe whether this SQLite connection uses the default time.Time.String()
	// serialization. When it does, rows already matching canonical.String() can
	// be skipped in memory without opening a write transaction.
	ref := time.Date(2000, 1, 2, 3, 4, 5, 123456789, time.UTC)
	var probe string
	useDefaultUTCString := db.QueryRowContext(ctx, "SELECT CAST(? AS TEXT)", ref).Scan(&probe) == nil && probe == ref.String()

	for _, table := range sqliteOptimisticLockTables {
		if err := normalizeSQLiteTableUpdatedAt(ctx, db, table, useDefaultUTCString); err != nil {
			return err
		}
	}

	return nil
}

func normalizeSQLiteTableUpdatedAt(
	ctx context.Context,
	db *sql.DB,
	target sqliteLockTable,
	useDefaultUTCString bool,
) error {
	table := target.name
	exists, err := tableExists(ctx, db, "sqlite", table)
	if err != nil {
		return fmt.Errorf("check %s table before SQLite updated_at normalization: %w", table, err)
	}
	if !exists {
		return nil
	}

	rows, err := db.QueryContext(ctx, target.selectSQL)
	if err != nil {
		return fmt.Errorf("query %s updated_at for SQLite normalization: %w", table, err)
	}

	var pending []pendingSQLiteUpdatedAt
	for rows.Next() {
		var (
			id        int64
			raw       string
			parsedVal any
		)
		if err := rows.Scan(&id, &raw, &parsedVal); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan %s updated_at for SQLite normalization: %w", table, err)
		}

		parsed, ok := parsedVal.(time.Time)
		if !ok {
			continue
		}

		canonical := parsed.UTC()
		if useDefaultUTCString && raw == canonical.String() {
			continue
		}

		pending = append(pending, pendingSQLiteUpdatedAt{
			id:        id,
			raw:       raw,
			canonical: canonical,
		})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate %s updated_at for SQLite normalization: %w", table, err)
	}
	// Close rows before opening a write transaction to avoid deadlocking
	// single-connection SQLite pools.
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close %s updated_at rows before SQLite normalization: %w", table, err)
	}

	if len(pending) == 0 {
		return nil
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin %s SQLite updated_at normalization tx: %w", table, err)
	}
	defer func() { _ = tx.Rollback() }()

	// Pass canonical as time.Time so the active SQLite driver serializes it with
	// the exact format it will later bind in WHERE updated_at = ? predicates.
	// Guard with CAST(updated_at AS TEXT) = ? and updated_at != ? so concurrent
	// writes are never clobbered and already-matching custom formats do 0 writes.
	var rewritten int64
	for _, row := range pending {
		res, err := tx.ExecContext(ctx, target.updateSQL, row.canonical, row.id, row.raw, row.canonical)
		if err != nil {
			return fmt.Errorf("normalize %s.%d updated_at: %w", table, row.id, err)
		}
		if n, err := res.RowsAffected(); err == nil {
			rewritten += n
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit %s SQLite updated_at normalization: %w", table, err)
	}

	if rewritten > 0 {
		log.Info(ctx, "Normalized non-canonical SQLite updated_at values",
			log.String("table", table),
			log.Int64("affected", rewritten),
		)
	}

	return nil
}
