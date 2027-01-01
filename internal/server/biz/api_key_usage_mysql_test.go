// 职责: 验证 MySQL/TiDB 非 UTC 会话中的 API key UTC 时间桶聚合。
// 关联文件:
//   internal/server/biz/api_key_usage.go
//   internal/ent/schema/usage_log.go
// 注意事项:
//   仅在显式配置测试 DSN 时运行，并使用独立的临时数据库；结束后删除该数据库。

package biz

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/migrate"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/objects"
)

func TestAPIKeyUsageSeriesMySQLNonUTCSession(t *testing.T) {
	ran := 0
	for _, tt := range []struct {
		name   string
		envVar string
	}{
		{name: "mysql", envVar: "AXONHUB_TEST_USAGE_MYSQL_DSN"},
		{name: "tidb", envVar: "AXONHUB_TEST_USAGE_TIDB_DSN"},
	} {
		dsn := os.Getenv(tt.envVar)
		if dsn == "" {
			continue
		}
		ran++
		t.Run(tt.name, func(t *testing.T) {
			runAPIKeyUsageSeriesMySQLNonUTCSession(t, dsn)
		})
	}
	if ran == 0 {
		t.Skip("set AXONHUB_TEST_USAGE_MYSQL_DSN and/or AXONHUB_TEST_USAGE_TIDB_DSN to run the live non-UTC bucket test")
	}
}

func runAPIKeyUsageSeriesMySQLNonUTCSession(t *testing.T, dsn string) {
	t.Helper()
	ctx := t.Context()
	cfg, err := mysql.ParseDSN(dsn)
	require.NoError(t, err)

	admin, err := sql.Open("mysql", cfg.FormatDSN())
	require.NoError(t, err)
	require.NoError(t, admin.PingContext(ctx))

	database := fmt.Sprintf("axonhub_usage_buckets_%d", time.Now().UnixNano())
	_, err = admin.ExecContext(ctx, "CREATE DATABASE `"+database+"`")
	require.NoError(t, err)

	cfg.DBName = database
	cfg.ParseTime = true
	db, err := sql.Open("mysql", cfg.FormatDSN())
	require.NoError(t, err)
	// Keep the explicit non-UTC session primitive on all queries in this test.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	require.NoError(t, db.PingContext(ctx))
	_, err = db.ExecContext(ctx, "SET SESSION time_zone = '+05:30'")
	require.NoError(t, err)

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.MySQL, db)))
	t.Cleanup(func() {
		_ = client.Close()
		_ = db.Close()
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = admin.ExecContext(cleanupCtx, "DROP DATABASE IF EXISTS `"+database+"`")
		_ = admin.Close()
	})
	require.NoError(t, client.Schema.Create(ctx, migrate.WithForeignKeys(false)))

	seedCtx := authz.WithTestBypass(ent.NewContext(ctx, client))
	project := client.Project.Create().SetName("usage-buckets").SaveX(seedCtx)
	key := &ent.APIKey{ID: 1, ProjectID: project.ID}
	start := time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)

	for _, row := range []struct {
		at     time.Time
		tokens int64
		cost   float64
	}{
		{at: start.Add(30 * time.Minute), tokens: 100, cost: 1},
		{at: start.Add(90 * time.Minute), tokens: 200, cost: 2},
	} {
		req := client.Request.Create().
			SetProjectID(project.ID).
			SetAPIKeyID(key.ID).
			SetModelID("mysql-model").
			SetFormat("openai/chat_completions").
			SetStatus(request.StatusCompleted).
			SetRequestBody(objects.JSONRawMessage([]byte(`{}`))).
			SetCreatedAt(row.at).
			SaveX(seedCtx)
		client.UsageLog.Create().
			SetRequestID(req.ID).
			SetAPIKeyID(key.ID).
			SetProjectID(project.ID).
			SetChannelID(1).
			SetModelID("mysql-model").
			SetSource(usagelog.SourceAPI).
			SetFormat("openai/chat_completions").
			SetTotalTokens(row.tokens).
			SetTotalCost(row.cost).
			SetCreatedAt(row.at).
			SaveX(seedCtx)
	}

	callCtx := contexts.WithAPIKey(ent.NewContext(ctx, client), key)
	callCtx = authz.NewAPIKeyContext(callCtx, key.ID, key.ProjectID)
	service := NewQuotaService(client, NewSystemService(SystemServiceParams{Ent: client}))
	end := start.Add(3 * time.Hour)
	series, err := service.CurrentAPIKeyUsageSeries(callCtx, QuotaWindow{Start: &start, End: &end}, APIKeyUsageBucketHour)
	require.NoError(t, err)

	require.Equal(t, int64(2), series.Usage.RequestCount)
	require.Equal(t, int64(300), series.Usage.TotalTokens)
	require.Equal(t, "3", series.Usage.TotalCost.String())
	require.Len(t, series.Buckets, 3)
	require.Equal(t, int64(1), series.Buckets[0].Usage.RequestCount)
	require.Equal(t, int64(100), series.Buckets[0].Usage.TotalTokens)
	require.True(t, series.Buckets[0].Start.Equal(start))
	require.True(t, series.Buckets[0].End.Equal(start.Add(time.Hour)))
	require.Equal(t, int64(1), series.Buckets[1].Usage.RequestCount)
	require.Equal(t, int64(200), series.Buckets[1].Usage.TotalTokens)
	require.True(t, series.Buckets[1].Start.Equal(start.Add(time.Hour)))
	require.Zero(t, series.Buckets[2].Usage.RequestCount)
	require.Zero(t, series.Buckets[2].Usage.TotalTokens)
	require.True(t, series.Buckets[2].Start.Equal(start.Add(2*time.Hour)))
}
