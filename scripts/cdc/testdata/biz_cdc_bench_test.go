// 职责: 在隔离的 PostgreSQL 上比较真实正文保存和加载路径。
// 关联文件:
//   internal/server/biz/request_body_chunks.go
//   internal/server/biz/request_body_chunks_postgres_test.go
// 注意事项: 物理 WAL 是独占测试集群的 LSN 增量，不是仅由 SQL 语句统计的 WAL。

package biz

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/migrate"
	"github.com/looplj/axonhub/internal/ent/request"
)

var (
	cdcBenchModes  = flag.String("cdc-modes", "raw", "comma-separated raw,all,preselect,candidate as supported by this binary")
	cdcBenchReuse  = flag.String("cdc-reuse", "0,50,90,99,100", "comma-separated target percentages of distinct hashes already present")
	cdcBenchReps   = flag.Int("cdc-reps", 1, "number of repetitions, rotating mode order")
	cdcBenchBodies = flag.Int("cdc-bodies", 8, "distinct requests per case")
	cdcBenchKiB    = flag.Int("cdc-kib", 384, "minimum approximate payload size in KiB per request")
)

const cdcBenchSeed = 617502

// Wire counters are PostgreSQL TCP stream bytes, excluding IP/TCP headers.
type cdcBenchWire struct {
	read, written atomic.Int64
}

type cdcBenchConn struct {
	net.Conn
	wire *cdcBenchWire
}

func (conn cdcBenchConn) Read(p []byte) (int, error) {
	n, err := conn.Conn.Read(p)
	conn.wire.read.Add(int64(n))
	return n, err
}

func (conn cdcBenchConn) Write(p []byte) (int, error) {
	n, err := conn.Conn.Write(p)
	conn.wire.written.Add(int64(n))
	return n, err
}

func cdcBenchDB(t *testing.T, dsn string, wire *cdcBenchWire) *sql.DB {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	require.True(t, err == nil, "invalid PostgreSQL connection configuration")
	require.Equal(t, "axonhub_payload_test", cfg.Database)
	loopback := []string{"127.0.0.1", "localhost", "::1"}
	require.Contains(t, loopback, cfg.Host)
	for _, fallback := range cfg.Fallbacks {
		require.Contains(t, loopback, fallback.Host)
	}
	if wire != nil {
		dial := cfg.DialFunc
		cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dial(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return cdcBenchConn{Conn: conn, wire: wire}, nil
		}
	}
	return stdlib.OpenDB(*cfg)
}

// Bytes counts only bytea/JSON parameters supplied by Ent, not transport overhead.
type cdcBenchDriver struct {
	dialect.Driver
	calls, statementBytes, bindBytes, chunkBindBytes int64
}

func (d *cdcBenchDriver) observe(query string, args any) {
	d.calls++
	d.statementBytes += int64(len(query))
	chunkInsert := strings.HasPrefix(query, `INSERT INTO "request_body_chunks"`)
	params, _ := args.([]any)
	for _, arg := range params {
		if data, ok := arg.([]byte); ok {
			d.bindBytes += int64(len(data))
			if chunkInsert {
				d.chunkBindBytes += int64(len(data))
			}
		}
	}
}

func (d *cdcBenchDriver) reset() {
	d.calls, d.statementBytes, d.bindBytes, d.chunkBindBytes = 0, 0, 0, 0
}

func (d *cdcBenchDriver) Query(ctx context.Context, query string, args, result any) error {
	d.observe(query, args)
	return d.Driver.Query(ctx, query, args, result)
}

func (d *cdcBenchDriver) Exec(ctx context.Context, query string, args, result any) error {
	d.observe(query, args)
	return d.Driver.Exec(ctx, query, args, result)
}

func (d *cdcBenchDriver) Tx(ctx context.Context) (dialect.Tx, error) {
	tx, err := d.Driver.Tx(ctx)
	if err != nil {
		return nil, err
	}
	return &cdcBenchTx{Tx: tx, driver: d}, nil
}

type cdcBenchTx struct {
	dialect.Tx
	driver *cdcBenchDriver
}

func (tx *cdcBenchTx) Query(ctx context.Context, query string, args, result any) error {
	tx.driver.observe(query, args)
	return tx.Tx.Query(ctx, query, args, result)
}

func (tx *cdcBenchTx) Exec(ctx context.Context, query string, args, result any) error {
	tx.driver.observe(query, args)
	return tx.Tx.Exec(ctx, query, args, result)
}

type cdcBenchFixture struct {
	bodies [][]byte
	chunks [][]byte // distinct raw chunks, shuffled once for nested hit sets
	bytes  int64
}

var cdcMixed = flag.Bool("cdc-mixed", false, "seven high-entropy base64 bodies per tool-output body")

func cdcBenchCorpus(t *testing.T) cdcBenchFixture {
	t.Helper()
	require.Positive(t, *cdcBenchBodies)
	require.GreaterOrEqual(t, *cdcBenchKiB, 64)
	var data cdcBenchFixture
	random := rand.New(rand.NewPCG(cdcBenchSeed, 0))
	dictionary := [...]string{
		"request state was updated after checking cached context", "trace the upstream response and restore tool state",
		"write a table-driven test with a temporary database", "the response includes a tool result and a short explanation",
		"for i := range messages { validate(messages[i]) }", "SELECT id, created_at FROM requests ORDER BY created_at LIMIT 100",
		"[INFO] query=lookup_request status=ok method=GET", "the existing implementation keeps the caller transaction open",
		"documentation should explain the failure and its recovery", "id status role language origin count checkpoint duration summary",
	}
	seen := make(map[string]struct{})
	for n := range *cdcBenchBodies {
		marker := random.Uint64()
		var b bytes.Buffer
		fmt.Fprintf(&b, `{"model":"bench","request_id":"%016x","input":[`, marker)
		if *cdcMixed && n%8 != 0 {
			raw := make([]byte, *cdcBenchKiB*768)
			for i := range raw {
				raw[i] = byte(random.Uint32())
			}
			fmt.Fprintf(&b, `{"type":"function_call_output","output":"%s"}`, base64.StdEncoding.EncodeToString(raw))
		}
		for i := 0; b.Len() < *cdcBenchKiB*1024; i++ {
			if i != 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"type":"function_call_output","call_id":"%016x","output":"`, random.Uint64())
			for range 12 + random.IntN(23) {
				b.WriteString(dictionary[random.IntN(len(dictionary))])
				fmt.Fprintf(&b, " n=%d; ", random.IntN(1<<20))
			}
			b.WriteString(`"}`)
		}
		fmt.Fprintf(&b, `],"trace":"%016x"}`, marker)
		body := b.Bytes()
		require.True(t, json.Valid(body))
		data.bodies = append(data.bodies, body)
		data.bytes += int64(len(body))
		for _, chunk := range PrepareChunkedRequestBody(body).chunks {
			hash := requestBodyHash(chunk)
			_, exists := seen[hash]
			require.False(t, exists, "measured corpus must not manufacture uncounted in-run hits")
			seen[hash] = struct{}{}
			data.chunks = append(data.chunks, chunk)
		}
	}
	var buckets [6]int
	for _, c := range data.chunks {
		i, _ := slices.BinarySearch([]int{1024, 4096, 8192, 16384, 32768}, len(c))
		buckets[i]++
	}
	fmt.Printf("CDC_CORPUS mixed=%v bytes=%d distinct=%d buckets=%v\n", *cdcMixed, data.bytes, len(data.chunks), buckets)
	random.Shuffle(len(data.chunks), func(i, j int) { data.chunks[i], data.chunks[j] = data.chunks[j], data.chunks[i] })
	return data
}

func TestCDCBizMatrix(t *testing.T) {
	dsn := os.Getenv("CDC_BENCH_PG_DSN")
	require.NotEmpty(t, dsn, "set CDC_BENCH_PG_DSN to a dedicated isolated PostgreSQL test cluster")
	endpoint, err := url.Parse(dsn)
	require.True(t, err == nil, "invalid PostgreSQL URL")
	require.Contains(t, []string{"127.0.0.1", "localhost", "::1"}, endpoint.Hostname())
	require.Equal(t, "/axonhub_payload_test", endpoint.Path)
	bootstrap := cdcBenchDB(t, dsn, nil)
	defer bootstrap.Close()
	var serverVersion, synchronousCommit, walCompression, fullPageWrites string
	require.NoError(t, bootstrap.QueryRowContext(t.Context(), `SELECT version(), current_setting('synchronous_commit'), current_setting('wal_compression'), current_setting('full_page_writes')`).Scan(&serverVersion, &synchronousCommit, &walCompression, &fullPageWrites))
	fmt.Printf("CDC_ENV seed=%d PostgreSQL=%q synchronous_commit=%s wal_compression=%s full_page_writes=%s bodies=%d min_body_kib=%d pg_backend_cpu_tick_ms=10\n", cdcBenchSeed, serverVersion, synchronousCommit, walCompression, fullPageWrites, *cdcBenchBodies, *cdcBenchKiB)
	data := cdcBenchCorpus(t)
	modes := strings.Split(*cdcBenchModes, ",")
	for _, mode := range modes {
		require.Contains(t, cdcBenchSupportedModes, mode)
	}
	require.Positive(t, *cdcBenchReps)
	for rep := range *cdcBenchReps {
		for _, target := range strings.Split(*cdcBenchReuse, ",") {
			pct, err := strconv.Atoi(target)
			require.NoError(t, err)
			require.GreaterOrEqual(t, pct, 0)
			require.LessOrEqual(t, pct, 100)
			for offset := range modes {
				mode := modes[(offset+rep)%len(modes)]
				t.Run(fmt.Sprintf("r%d_%s_%d", rep+1, mode, pct), func(t *testing.T) {
					cdcBenchCase(t, bootstrap, *endpoint, data, mode, pct, rep+1)
				})
			}
		}
	}
}

func cdcBenchSave(ctx context.Context, svc AbstractService, prepared *ChunkedRequestBody, project int) (*ent.Request, error) {
	var owner *ent.Request
	err := svc.RunInTransaction(ctx, func(ctx context.Context) error {
		client := ent.FromContext(ctx)
		var err error
		owner, err = client.Request.Create().SetProjectID(project).SetModelID("bench").SetRequestBody(prepared.Manifest).
			SetRequestBodyChunked(true).SetStatus(request.StatusProcessing).Save(ctx)
		if err != nil {
			return err
		}
		return prepared.Save(ctx, client, project, owner.ID, 0)
	})
	return owner, err
}

func cdcBenchCase(t *testing.T, bootstrap *sql.DB, endpoint url.URL, data cdcBenchFixture, mode string, pct, rep int) {
	ctx := authz.WithTestBypass(t.Context())
	schema := fmt.Sprintf("cdc_bench_%d_%d", os.Getpid(), time.Now().UnixNano())
	_, err := bootstrap.ExecContext(ctx, `CREATE SCHEMA `+schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := bootstrap.ExecContext(cleanup, `DROP SCHEMA `+schema+` CASCADE`)
		require.NoError(t, err)
	})
	query := endpoint.Query()
	query.Set("search_path", schema)
	endpoint.RawQuery = query.Encode()
	wire := &cdcBenchWire{}
	db := cdcBenchDB(t, endpoint.String(), wire)
	db.SetMaxOpenConns(1)
	driver := &cdcBenchDriver{Driver: entsql.OpenDB(dialect.Postgres, db)}
	client := ent.NewClient(ent.Driver(driver))
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	require.NoError(t, client.Schema.Create(ctx, migrate.WithForeignKeys(false)))
	project, err := client.Project.Create().SetName("cdc-bench").Save(ctx)
	require.NoError(t, err)
	svc := AbstractService{db: client}
	cdcBenchSelectMode(mode)
	seedCount := (len(data.chunks)*pct + 50) / 100
	var seedBytes int64
	if seedCount != 0 {
		chunks := data.chunks[:seedCount]
		joined := bytes.Join(chunks, nil)
		seedBytes = int64(len(joined))
		manifest, err := json.Marshal(requestBodyManifest{Version: 1, Size: len(joined), SHA256: requestBodyHash(joined), Chunks: seedCount})
		require.NoError(t, err)
		prepared := &ChunkedRequestBody{Manifest: manifest, chunks: chunks}
		cdcBenchEnable(prepared, mode)
		_, err = cdcBenchSave(ctx, svc, prepared, project.ID)
		require.NoError(t, err)
	}
	require.Equal(t, seedCount, cdcBenchRowCount(t, ctx, db))
	var initialData int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT coalesce(sum(octet_length(data)),0) FROM request_body_chunks`).Scan(&initialData))
	_, err = db.ExecContext(ctx, `CHECKPOINT`)
	require.NoError(t, err)
	owners := make([]*ent.Request, len(data.bodies))
	durations := make([]time.Duration, len(data.bodies))
	cdcBenchMeasure(t, ctx, db, driver, wire, "save", mode, pct, rep, seedCount, len(data.chunks), seedBytes, data.bytes, durations, func(i int) time.Duration {
		start := time.Now()
		prepared := PrepareChunkedRequestBody(data.bodies[i])
		cdcBenchEnable(prepared, mode)
		owner, err := cdcBenchSave(ctx, svc, prepared, project.ID)
		elapsed := time.Since(start)
		require.NoError(t, err)
		owners[i] = owner
		return elapsed
	})
	require.Equal(t, len(data.chunks), cdcBenchRowCount(t, ctx, db))
	cdcBenchSpace(t, ctx, db, mode, pct, rep, len(data.chunks), seedCount, initialData)
	cdcBenchMeasure(t, ctx, db, driver, wire, "load", mode, pct, rep, seedCount, len(data.chunks), seedBytes, data.bytes, durations, func(i int) time.Duration {
		owner := owners[i]
		start := time.Now()
		loaded, err := LoadChunkedRequestBody(ctx, client, project.ID, owner.ID, 0, owner.RequestBody)
		elapsed := time.Since(start)
		require.NoError(t, err)
		require.True(t, bytes.Equal(data.bodies[i], loaded), "body %d was not reproduced byte-for-byte", i)
		return elapsed
	})
}

func cdcBenchSpace(t *testing.T, ctx context.Context, db *sql.DB, mode string, pct, rep, chunks, seeds int, initialData int64) {
	t.Helper()
	var dataBytes, columnSize, metadataBytes int64
	var hasEncoding bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_attribute WHERE attrelid='request_body_chunks'::regclass AND attname='encoding' AND NOT attisdropped)`).Scan(&hasEncoding))
	metadata := `ROW(id,created_at,project_id,hash)`
	if hasEncoding {
		metadata = `ROW(id,created_at,project_id,hash,encoding)`
	}
	// The composite value includes header/alignment; it is not a heap allocation estimate.
	require.NoError(t, db.QueryRowContext(ctx, `SELECT coalesce(sum(octet_length(data)),0), coalesce(sum(pg_column_size(data)),0), coalesce(sum(pg_column_size(`+metadata+`)),0) FROM request_body_chunks`).Scan(&dataBytes, &columnSize, &metadataBytes))
	var manifestBytes, refs, owners, executions int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT coalesce(sum(pg_column_size(request_body)),0) FROM requests WHERE request_body_chunked), (SELECT count(*) FROM request_body_chunk_refs), (SELECT count(*) FROM requests), (SELECT count(*) FROM request_executions)`).Scan(&manifestBytes, &refs, &owners, &executions))
	require.Equal(t, int64(seeds+chunks), refs)
	var allocated, chunkAllocated int64
	for _, rel := range []struct {
		name string
		rows int64
	}{{"requests", owners}, {"request_executions", executions}, {"request_body_chunks", int64(chunks)}, {"request_body_chunk_refs", refs}} {
		var heap, indexes, toast, toastIndexes, total int64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT pg_table_size(oid) - coalesce(pg_total_relation_size(nullif(reltoastrelid,0)),0), pg_indexes_size(oid), coalesce(pg_table_size(nullif(reltoastrelid,0)),0), coalesce(pg_indexes_size(nullif(reltoastrelid,0)),0), pg_total_relation_size(oid) FROM pg_class WHERE oid=$1::text::regclass`, rel.name).Scan(&heap, &indexes, &toast, &toastIndexes, &total))
		require.Equal(t, total, heap+indexes+toast+toastIndexes)
		allocated += total
		if rel.name == "request_body_chunks" {
			chunkAllocated = total
		}
		fmt.Printf("CDC_RELATION mode=%s target_reuse_pct=%d rep=%d table=%s rows=%d heap_bytes=%d index_bytes=%d toast_heap_bytes=%d toast_index_bytes=%d allocated_bytes=%d\n", mode, pct, rep, rel.name, rel.rows, heap, indexes, toast, toastIndexes, total)
	}
	fmt.Printf("CDC_SPACE mode=%s target_reuse_pct=%d rep=%d distinct_chunks=%d refs=%d stored_chunk_bytes=%d new_stored_chunk_bytes=%d pg_column_size_data_bytes=%d chunk_metadata_composite_bytes=%d manifest_column_bytes=%d chunk_relation_allocated_bytes=%d relations_allocated_bytes=%d\n", mode, pct, rep, chunks, refs, dataBytes, dataBytes-initialData, columnSize, metadataBytes, manifestBytes, chunkAllocated, allocated)
}

func cdcBenchRowCount(t *testing.T, ctx context.Context, db *sql.DB) int {
	t.Helper()
	var rows int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM request_body_chunks`).Scan(&rows))
	return rows
}

type cdcBenchCounters struct {
	lsn                                string
	serverTicks, sqlCalls, sqlWALBytes int64
	serverMS                           float64
}

func cdcBenchSnapshot(t *testing.T, ctx context.Context, db *sql.DB) cdcBenchCounters {
	t.Helper()
	var out cdcBenchCounters
	var procStat string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT pg_current_wal_insert_lsn()::text, pg_read_file('/proc/self/stat', 0, 4096)`).Scan(&out.lsn, &procStat))
	fields := strings.Fields(procStat[strings.LastIndexByte(procStat, ')')+1:])
	require.Greater(t, len(fields), 12)
	for _, idx := range []int{11, 12} { // /proc/<pid>/stat fields 14/15 after stripping pid and comm.
		ticks, err := strconv.ParseInt(fields[idx], 10, 64)
		require.NoError(t, err)
		out.serverTicks += ticks
	}
	require.NoError(t, db.QueryRowContext(ctx, `SELECT coalesce(sum(calls),0), coalesce(sum(total_exec_time),0), coalesce(sum(wal_bytes),0)
		FROM public.pg_stat_statements WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database())
		AND query ~* $1`, `^\s*((insert|select|update|delete|with)\M.*\m(requests|request_executions|request_body_chunks|request_body_chunk_refs)\M|(savepoint|rollback\s+to|release)\M)`).Scan(&out.sqlCalls, &out.serverMS, &out.sqlWALBytes))
	return out
}

func cdcBenchClientCPU(t *testing.T) time.Duration {
	t.Helper()
	var cpu syscall.Rusage
	require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &cpu))
	return time.Duration(cpu.Utime.Nano() + cpu.Stime.Nano())
}

func cdcBenchMeasure(t *testing.T, ctx context.Context, db *sql.DB, driver *cdcBenchDriver, wire *cdcBenchWire, phase, mode string, pct, rep, hits, chunks int, hitBytes, rawBytes int64, durations []time.Duration, operation func(int) time.Duration) {
	t.Helper()
	before := cdcBenchSnapshot(t, ctx, db)
	driver.reset()
	readBefore, writtenBefore := wire.read.Load(), wire.written.Load()
	encodeCallsBefore, encodeBytesBefore := cdcBenchEncodeCounters()
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	cpuBefore := cdcBenchClientCPU(t)
	start := time.Now()
	for i := range durations {
		durations[i] = operation(i)
	}
	wall := time.Since(start)
	cpu := cdcBenchClientCPU(t) - cpuBefore
	runtime.ReadMemStats(&memAfter)
	var usage syscall.Rusage
	require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &usage))
	encodeCallsAfter, encodeBytesAfter := cdcBenchEncodeCounters()
	wireRead, wireWritten := wire.read.Load()-readBefore, wire.written.Load()-writtenBefore
	after := cdcBenchSnapshot(t, ctx, db)
	var wal int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT pg_wal_lsn_diff($1::pg_lsn,$2::pg_lsn)::bigint`, after.lsn, before.lsn).Scan(&wal))
	require.Equal(t, driver.calls, after.sqlCalls-before.sqlCalls, "SQL counters must cover every measured Ent statement")
	slices.Sort(durations)
	fmt.Printf("CDC_COST mode=%s phase=%s target_reuse_pct=%d allocated_bytes=%d peak_process_kib=%d p99_ms=%.3f\n", mode, phase, pct, memAfter.TotalAlloc-memBefore.TotalAlloc, usage.Maxrss, float64(durations[(len(durations)*99+99)/100-1])/1e6)
	p50, p95 := durations[(len(durations)*50+99)/100-1], durations[(len(durations)*95+99)/100-1]
	fmt.Printf("CDC_RESULT mode=%s phase=%s target_reuse_pct=%d actual_reuse_pct=%.2f rep=%d ops=%d chunks=%d hits=%d raw_bytes=%d hit_raw_bytes=%d encode_calls=%d encode_input_bytes=%d sql_calls=%d statement_text_bytes=%d bind_byte_args=%d chunk_bind_bytes=%d wire_client_to_pg_bytes=%d wire_pg_to_client_bytes=%d wal_lsn_bytes=%d stmt_wal_bytes=%d sql_exec_ms=%.3f pg_backend_cpu_ticks=%d client_cpu_ms=%.3f wall_ms=%.3f p50_ms=%.3f p95_ms=%.3f errors=0\n",
		mode, phase, pct, 100*float64(hits)/float64(chunks), rep, len(durations), chunks, hits, rawBytes, hitBytes, encodeCallsAfter-encodeCallsBefore, encodeBytesAfter-encodeBytesBefore, driver.calls, driver.statementBytes, driver.bindBytes, driver.chunkBindBytes, wireWritten, wireRead, wal, after.sqlWALBytes-before.sqlWALBytes, after.serverMS-before.serverMS, after.serverTicks-before.serverTicks, float64(cpu)/float64(time.Millisecond), float64(wall)/float64(time.Millisecond), float64(p50)/float64(time.Millisecond), float64(p95)/float64(time.Millisecond))
}
