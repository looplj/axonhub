// 职责: 在同一隔离 PostgreSQL schema 上交替运行旧版和双格式版验证滚动升级。
// 关联文件:
//   internal/server/biz/request_body_chunks.go
//   scripts/cdc/testdata/biz_cdc_bench_test.go
// 注意事项: 每次独立实验必须新建 schema，测试不覆盖已有对象。

package biz

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/migrate"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/stretchr/testify/require"
)

func TestCDCUpgrade(t *testing.T) {
	stage := os.Getenv("CDC_STAGE")
	if stage == "" {
		t.Skip("explicit upgrade stage required")
	}
	ctx, cancel := context.WithTimeout(authz.WithTestBypass(t.Context()), 45*time.Second)
	defer cancel()
	u, err := url.Parse(os.Getenv("CDC_BENCH_PG_DSN"))
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1", u.Hostname())
	require.Equal(t, "/axonhub_payload_test", u.Path)
	schema := os.Getenv("CDC_SCHEMA")
	require.Regexp(t, `^cdc_upgrade_[0-9]+$`, schema)
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("pgx", u.String())
	require.NoError(t, err)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer client.Close()
	if stage == "old" {
		_, err = db.ExecContext(ctx, "CREATE SCHEMA "+schema)
		require.NoError(t, err)
	}
	var current string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&current))
	require.Equal(t, schema, current)
	if stage == "old" || stage == "upgrade" {
		require.NoError(t, client.Schema.Create(ctx, migrate.WithForeignKeys(false)))
	}
	if stage == "old" {
		client.Project.Create().SetName("upgrade").SaveX(ctx)
	}
	id := client.Project.Query().OnlyX(ctx).ID
	svc := AbstractService{db: client}
	body := func(k byte) []byte {
		return bytes.Join([][]byte{[]byte(`{"text":"`), bytes.Repeat([]byte{'x'}, requestBodyChunkMax), bytes.Repeat([]byte{k}, requestBodyChunkMax), []byte(`","n":1, "n":2}`)}, nil)
	}
	save := func(k byte, mode string) {
		p := PrepareChunkedRequestBody(body(k))
		cdcBenchEnable(p, mode)
		_, err := cdcBenchSave(ctx, svc, p, id)
		require.NoError(t, err)
	}
	check := func(k byte, fail bool) {
		// This fresh schema has a dedicated sequence. Deleting the first owner
		// changes row offsets but not the remaining request IDs.
		owner := client.Request.GetX(ctx, int(k-'a')+1)
		got, err := LoadChunkedRequestBody(ctx, client, id, owner.ID, 0, owner.RequestBody)
		if fail {
			require.Error(t, err)
			require.Nil(t, got)
			return
		}
		require.NoError(t, err)
		require.Equal(t, sha256.Sum256(body(k)), sha256.Sum256(got))
		require.True(t, bytes.Equal(body(k), got))
	}
	switch stage {
	case "old":
		save('a', "raw")
		check('a', false)
	case "upgrade":
		check('a', false)
		save('b', "raw")
	case "old_again":
		check('b', false)
		save('c', "raw")
		var ddl bytes.Buffer
		require.NoError(t, client.Schema.WriteTo(ctx, &ddl, migrate.WithForeignKeys(false), migrate.WithDropColumn(true)))
		require.Contains(t, ddl.String(), `DROP COLUMN "encoding"`)
		t.Log("legacy auto-migration would drop encoding; disabled during overlap")
	case "enable":
		check('c', false)
		save('d', "candidate")
		check('d', false)
		var n int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(distinct encoding) FROM request_body_chunks c JOIN request_body_chunk_refs r ON c.id=r.chunk_id WHERE r.request_id=(SELECT max(id) FROM requests)`).Scan(&n))
		require.Equal(t, 2, n)
	case "reject":
		check('d', true)
	case "stop":
		save('e', "raw")
		for k := byte('a'); k <= 'e'; k++ {
			check(k, false)
		}
		require.NoError(t, client.Request.DeleteOne(client.Request.Query().Order(ent.Asc(request.FieldID)).FirstX(ctx)).Exec(ctx))
		_, err := DeleteUnreferencedRequestBodyChunks(ctx, client, 100)
		require.NoError(t, err)
		check('d', false)
		check('e', false)
	case "race":
		raceBody := bytes.Repeat([]byte{'z'}, requestBodyChunkMax)
		p := PrepareChunkedRequestBody(raceBody)
		cdcBenchEnable(p, "candidate")
		tx, err := client.Tx(ctx)
		require.NoError(t, err)
		defer tx.Rollback()
		owner := tx.Client().Request.Create().SetProjectID(id).SetModelID("race").SetRequestBody(p.Manifest).SetRequestBodyChunked(true).SetStatus(request.StatusProcessing).SaveX(ctx)
		require.NoError(t, p.Save(ctx, tx.Client(), id, owner.ID, 0))
		one, oneBytes := cdcBenchEncodeCounters()
		result := make(chan error, 1)
		go func() { _, err := cdcBenchSave(ctx, svc, p, id); result <- err }()
		require.Eventually(t, func() bool {
			var count int
			err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() AND wait_event_type='Lock' AND query LIKE 'INSERT INTO %request_body_chunks%'`).Scan(&count)
			return err == nil && count > 0
		}, 5*time.Second, 10*time.Millisecond)
		require.NoError(t, tx.Commit())
		require.NoError(t, <-result)
		two, twoBytes := cdcBenchEncodeCounters()
		require.Equal(t, 2*one, two)
		require.Positive(t, one)
		fmt.Printf("CDC_FIRST_RACE first=%d both=%d first_bytes=%d both_bytes=%d\n", one, two, oneBytes, twoBytes)
		for _, r := range client.Request.Query().Order(ent.Desc(request.FieldID)).Limit(2).AllX(ctx) {
			got, err := LoadChunkedRequestBody(ctx, client, id, r.ID, 0, r.RequestBody)
			require.NoError(t, err)
			require.True(t, bytes.Equal(raceBody, got))
		}
	default:
		t.Fatal(stage)
	}
	var missing int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM request_body_chunk_refs r LEFT JOIN request_body_chunks c ON r.chunk_id=c.id JOIN requests o ON o.id=r.request_id WHERE c.id IS NULL OR c.project_id<>o.project_id`).Scan(&missing))
	require.Zero(t, missing)
}
