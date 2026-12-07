// 职责: 提供带附加条件（如是否存在重试）的请求分页查询能力。
// 关联文件:
//   internal/server/biz/request.go
//   internal/server/gql/axonhub.graphql
//   internal/server/gql/axonhub.resolvers.go
// 遵循的 Rules:
//   .agents/rules/ent-graphql.md
//   .agents/rules/biz-services.md
// 注意事项:
//   hasRetries 通过关联子查询统计 request_executions 数量（> 1 / <= 1），跨 SQLite、PostgreSQL、MySQL 均兼容且不会因多条执行记录产生重复请求行。

package biz

import (
	"context"

	"entgo.io/contrib/entgql"
	"entgo.io/ent/dialect/sql"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/predicate"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
)

// QueryRequestsInput represents the input for querying requests with additional filters.
type QueryRequestsInput struct {
	After      *entgql.Cursor[int]
	First      *int
	Before     *entgql.Cursor[int]
	Last       *int
	OrderBy    *ent.RequestOrder
	Where      *ent.RequestWhereInput
	HasRetries *bool
}

// QueryRequests queries requests with standard Ent filters plus retry filtering.
func (s *RequestService) QueryRequests(ctx context.Context, input QueryRequestsInput) (*ent.RequestConnection, error) {
	query := s.entFromContext(ctx).Request.Query()

	if input.Where != nil {
		var err error

		query, err = input.Where.Filter(query)
		if err != nil {
			return nil, err
		}
	}

	if input.HasRetries != nil {
		query = query.Where(requestHasRetriesPredicate(*input.HasRetries))
	}

	return query.Paginate(ctx, input.After, input.First, input.Before, input.Last,
		ent.WithRequestOrder(input.OrderBy),
	)
}

func requestHasRetriesPredicate(hasRetries bool) predicate.Request {
	return func(s *sql.Selector) {
		builder := sql.Dialect(s.Dialect())
		execTable := builder.Table(requestexecution.Table)
		subquery := builder.Select(sql.Count("*")).
			From(execTable).
			Where(sql.ColumnsEQ(
				execTable.C(requestexecution.FieldRequestID),
				s.C(request.FieldID),
			))

		op := sql.OpGT
		if !hasRetries {
			op = sql.OpLTE
		}

		s.Where(sql.P(func(b *sql.Builder) {
			b.WriteByte('(')
			b.Join(subquery)
			b.WriteByte(')')
			b.WriteOp(op)
			b.Arg(1)
		}))
	}
}
