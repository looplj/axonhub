// 职责: 为 GraphQL 请求执行记录的密钥归属批量检查渠道读取权限。
// 关联文件:
//
//	internal/ent/schema/request_execution.go
//	internal/server/gql/graphql.go
//
// 注意事项:
//
//	无渠道读取权限时仍允许读取已授权的请求执行记录。

package ent

import (
	"context"
	"errors"
	"slices"

	"entgo.io/ent/privacy"
	"github.com/99designs/gqlgen/graphql"

	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
)

// PrepareGraphQLRequestChannel batches channel existence checks for key attribution.
func PrepareGraphQLRequestChannel(ctx context.Context, query Query) error {
	q, ok := query.(*RequestExecutionQuery)
	if !ok || !graphql.HasOperationContext(ctx) {
		return nil
	}

	if slices.Contains(q.ctx.Fields, requestexecution.FieldChannelAPIKeyName) ||
		slices.Contains(q.ctx.Fields, requestexecution.FieldChannelAPIKeyIndex) ||
		slices.Contains(q.ctx.Fields, requestexecution.FieldChannelAPIKeySuffix) {
		q.ctx.AppendFieldOnce(requestexecution.FieldChannelID)
		if q.withChannel == nil {
			q.WithChannel(func(cq *ChannelQuery) {
				cq.Select(channel.FieldID)
			})
		}
	}
	if channelReadDenied(ctx, q.withChannel) {
		q.withChannel = nil
	}
	return nil
}

func channelReadDenied(ctx context.Context, query *ChannelQuery) bool {
	// The eager load would propagate a privacy denial to the entire parent
	// query. Let the nullable field resolver handle that denial instead.
	return query != nil && channel.Policy != nil &&
		errors.Is(channel.Policy.EvalQuery(ctx, query.Clone()), privacy.Deny)
}
