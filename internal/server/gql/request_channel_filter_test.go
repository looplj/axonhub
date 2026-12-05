// 职责: 验证请求列表 GraphQL 渠道筛选同时命中最终渠道与历史重试执行渠道，并保持分页、项目隔离和兼容行为。
// 关联文件:
//   internal/server/gql/ent.resolvers.go
//   internal/ent/schema/request.go
//   internal/ent/schema/request_execution.go
//   frontend/src/features/requests/utils/channel-filter.ts
// 遵循的 Rules:
//   .agents/rules/ent-graphql.md
// 注意事项:
//   使用 enttest 内存 SQLite 隔离测试数据，并直接覆盖前端构造的 GUID 形式 RequestWhereInput 反序列化。

package gql

import (
	"context"
	"fmt"
	"testing"

	"entgo.io/contrib/entgql"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
)

func TestRequestsResolver_ChannelFilterIncludesRetriedExecutions(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:request_channel_filter?mode=memory&_fk=0")
	t.Cleanup(func() { client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	proj1, err := client.Project.Create().
		SetName("project-1").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	proj2, err := client.Project.Create().
		SetName("project-2").
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	createChannel := func(name string) *ent.Channel {
		ch, createErr := client.Channel.Create().
			SetName(name).
			SetType(channel.TypeOpenai).
			SetStatus(channel.StatusEnabled).
			SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
			SetSupportedModels([]string{"gpt-4o"}).
			SetDefaultTestModel("gpt-4o").
			Save(ctx)
		require.NoError(t, createErr)
		return ch
	}

	channelA := createChannel("channel-a")
	channelB := createChannel("channel-b")
	channelC := createChannel("channel-c")

	// 1. Retried across channels: failed twice on channel A, then completed on channel B.
	retriedReq, err := client.Request.Create().
		SetProjectID(proj1.ID).
		SetChannelID(channelB.ID).
		SetModelID("gpt-4o").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	for range 2 {
		_, err = client.RequestExecution.Create().
			SetProjectID(proj1.ID).
			SetRequestID(retriedReq.ID).
			SetChannelID(channelA.ID).
			SetModelID("gpt-4o").
			SetStatus(requestexecution.StatusFailed).
			SetRequestBody(objects.JSONRawMessage(`{}`)).
			Save(ctx)
		require.NoError(t, err)
	}
	_, err = client.RequestExecution.Create().
		SetProjectID(proj1.ID).
		SetRequestID(retriedReq.ID).
		SetChannelID(channelB.ID).
		SetModelID("gpt-4o").
		SetStatus(requestexecution.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	// 2. In-flight processing request: requests.channel_id is not persisted yet, execution is on channel A.
	inFlightReq, err := client.Request.Create().
		SetProjectID(proj1.ID).
		SetModelID("gpt-4o").
		SetStatus(request.StatusProcessing).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.RequestExecution.Create().
		SetProjectID(proj1.ID).
		SetRequestID(inFlightReq.ID).
		SetChannelID(channelA.ID).
		SetModelID("gpt-4o").
		SetStatus(requestexecution.StatusProcessing).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	// 3. Execution-less request (e.g. Realtime or GC'd executions): only requests.channel_id is set to channel A.
	realtimeReq, err := client.Request.Create().
		SetProjectID(proj1.ID).
		SetChannelID(channelA.ID).
		SetModelID("gpt-4o-realtime").
		SetFormat("openai/realtime").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	// 4. Request on channel B only.
	channelBOnlyReq, err := client.Request.Create().
		SetProjectID(proj1.ID).
		SetChannelID(channelB.ID).
		SetModelID("gpt-4o").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.RequestExecution.Create().
		SetProjectID(proj1.ID).
		SetRequestID(channelBOnlyReq.ID).
		SetChannelID(channelB.ID).
		SetModelID("gpt-4o").
		SetStatus(requestexecution.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	// 5. Request in another project that also retried on channel A (must be isolated out of proj1).
	otherProjectReq, err := client.Request.Create().
		SetProjectID(proj2.ID).
		SetChannelID(channelB.ID).
		SetModelID("gpt-4o").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.RequestExecution.Create().
		SetProjectID(proj2.ID).
		SetRequestID(otherProjectReq.ID).
		SetChannelID(channelA.ID).
		SetModelID("gpt-4o").
		SetStatus(requestexecution.StatusFailed).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	resolver := &queryResolver{&Resolver{client: client}}
	orderBy := &ent.RequestOrder{
		Direction: entgql.OrderDirectionDesc,
		Field:     ent.RequestOrderFieldCreatedAt,
	}

	buildWhere := func(projectID int, channelIDs []int, statusIn []string) *ent.RequestWhereInput {
		channelGUIDs := lo.Map(channelIDs, func(id int, _ int) any {
			return fmt.Sprintf("gid://axonhub/Channel/%d", id)
		})
		raw := map[string]any{
			"projectID": fmt.Sprintf("gid://axonhub/Project/%d", projectID),
			"or": []any{
				map[string]any{"channelIDIn": channelGUIDs},
				map[string]any{
					"hasExecutionsWith": []any{
						map[string]any{"channelIDIn": channelGUIDs},
					},
				},
			},
		}
		if len(statusIn) > 0 {
			raw["statusIn"] = lo.Map(statusIn, func(s string, _ int) any { return s })
		}

		where, unmarshalErr := (&executionContext{}).unmarshalInputRequestWhereInput(ctx, raw)
		require.NoError(t, unmarshalErr)
		return &where
	}

	queryIDs := func(where *ent.RequestWhereInput) []int {
		first := 20
		conn, queryErr := resolver.Requests(ctx, nil, &first, nil, nil, orderBy, where)
		require.NoError(t, queryErr)
		return lo.Map(conn.Edges, func(edge *ent.RequestEdge, _ int) int {
			return edge.Node.ID
		})
	}

	// Filtering by channel A returns retried (once despite 2 attempts), in-flight, and execution-less requests in proj1 only.
	require.Equal(
		t,
		[]int{realtimeReq.ID, inFlightReq.ID, retriedReq.ID},
		queryIDs(buildWhere(proj1.ID, []int{channelA.ID}, nil)),
	)

	// Combining channel A filter with statusIn=completed keeps AND precedence over the channel OR clause.
	require.Equal(
		t,
		[]int{realtimeReq.ID, retriedReq.ID},
		queryIDs(buildWhere(proj1.ID, []int{channelA.ID}, []string{string(request.StatusCompleted)})),
	)

	// Filtering by channel B matches both retriedReq (final channel B) and channelBOnlyReq, each once.
	require.Equal(
		t,
		[]int{channelBOnlyReq.ID, retriedReq.ID},
		queryIDs(buildWhere(proj1.ID, []int{channelB.ID}, nil)),
	)

	// Filtering by both channel A and channel B does not duplicate requests matching both channels.
	require.Equal(
		t,
		[]int{channelBOnlyReq.ID, realtimeReq.ID, inFlightReq.ID, retriedReq.ID},
		queryIDs(buildWhere(proj1.ID, []int{channelA.ID, channelB.ID}, nil)),
	)

	// Filtering by an unused channel returns empty.
	require.Empty(t, queryIDs(buildWhere(proj1.ID, []int{channelC.ID}, nil)))

	// Pagination across retried matches returns non-overlapping pages.
	pageSize := 2
	whereA := buildWhere(proj1.ID, []int{channelA.ID}, nil)
	page1, err := resolver.Requests(ctx, nil, &pageSize, nil, nil, orderBy, whereA)
	require.NoError(t, err)
	require.Len(t, page1.Edges, 2)
	require.True(t, page1.PageInfo.HasNextPage)
	require.Equal(t, []int{realtimeReq.ID, inFlightReq.ID}, []int{page1.Edges[0].Node.ID, page1.Edges[1].Node.ID})

	page2, err := resolver.Requests(ctx, page1.PageInfo.EndCursor, &pageSize, nil, nil, orderBy, whereA)
	require.NoError(t, err)
	require.Len(t, page2.Edges, 1)
	require.False(t, page2.PageInfo.HasNextPage)
	require.Equal(t, retriedReq.ID, page2.Edges[0].Node.ID)
}
