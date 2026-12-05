// 职责: 验证 RequestService.QueryRequests 的重试筛选 SQL 在各数据库方言下正确生成，且与标准过滤条件兼容。
// 关联文件:
//   internal/server/biz/request_query.go
//   internal/ent/schema/request.go
//   internal/ent/schema/request_execution.go
// 遵循的 Rules:
//   .agents/rules/ent-graphql.md
//   .agents/rules/biz-services.md

package biz

import (
	"testing"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent/request"
)

func TestRequestHasRetriesPredicateSQL(t *testing.T) {
	tests := []struct {
		name       string
		dialect    string
		hasRetries bool
		wantQuery  string
		wantArgs   []any
	}{
		{
			name:       "sqlite hasRetries=true",
			dialect:    dialect.SQLite,
			hasRetries: true,
			wantQuery:  "SELECT `requests`.`id` FROM `requests` WHERE `requests`.`project_id` = ? AND (SELECT COUNT(*) FROM `request_executions` WHERE `request_executions`.`request_id` = `requests`.`id`) > ?",
			wantArgs:   []any{7, 1},
		},
		{
			name:       "sqlite hasRetries=false",
			dialect:    dialect.SQLite,
			hasRetries: false,
			wantQuery:  "SELECT `requests`.`id` FROM `requests` WHERE `requests`.`project_id` = ? AND (SELECT COUNT(*) FROM `request_executions` WHERE `request_executions`.`request_id` = `requests`.`id`) <= ?",
			wantArgs:   []any{7, 1},
		},
		{
			name:       "postgres hasRetries=true preserves placeholder numbering",
			dialect:    dialect.Postgres,
			hasRetries: true,
			wantQuery:  `SELECT "requests"."id" FROM "requests" WHERE "requests"."project_id" = $1 AND (SELECT COUNT(*) FROM "request_executions" WHERE "request_executions"."request_id" = "requests"."id") > $2`,
			wantArgs:   []any{7, 1},
		},
		{
			name:       "mysql hasRetries=true",
			dialect:    dialect.MySQL,
			hasRetries: true,
			wantQuery:  "SELECT `requests`.`id` FROM `requests` WHERE `requests`.`project_id` = ? AND (SELECT COUNT(*) FROM `request_executions` WHERE `request_executions`.`request_id` = `requests`.`id`) > ?",
			wantArgs:   []any{7, 1},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			builder := sql.Dialect(tt.dialect)
			tbl := builder.Table(request.Table)
			sel := builder.Select(tbl.C(request.FieldID)).From(tbl).
				Where(sql.EQ(tbl.C(request.FieldProjectID), 7))
			requestHasRetriesPredicate(tt.hasRetries)(sel)

			query, args := sel.Query()
			require.Equal(t, tt.wantQuery, query)
			require.Equal(t, tt.wantArgs, args)
		})
	}
}
