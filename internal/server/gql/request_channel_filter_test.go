// 职责: 验证请求列表 GraphQL 渠道筛选与重试状态筛选（QueryRequests），包括最终渠道与历史重试渠道、有无重试过滤、分页、项目隔离与 Schema 校验。
// 关联文件:
//   internal/server/gql/axonhub.graphql
//   internal/server/gql/axonhub.resolvers.go
//   internal/server/biz/request_query.go
//   frontend/src/features/requests/utils/request-filters.ts
// 遵循的 Rules:
//   .agents/rules/ent-graphql.md
// 注意事项:
//   使用 enttest 内存 SQLite 隔离测试数据，并直接覆盖前端构造的 QueryRequestInput / RequestWhereInput 反序列化与嵌入式 Schema 校验。

package gql

import (
	"context"
	"fmt"
	"testing"

	"entgo.io/contrib/entgql"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
)

const queryRequestsFrontendShape = `
  query GetRequests($input: QueryRequestInput!) {
    queryRequests(input: $input) {
      edges {
        node {
          id
          status
          channel {
            id
            name
          }
          executions(first: 10, orderBy: { field: CREATED_AT, direction: DESC }) {
            edges {
              node {
                id
                status
                channel {
                  id
                  name
                }
              }
              cursor
            }
          }
        }
        cursor
      }
      pageInfo {
        hasNextPage
        hasPreviousPage
        startCursor
        endCursor
      }
    }
  }
`

func TestFrontendQueryRequests_ValidatesAgainstSchema(t *testing.T) {
	schema := gqlparser.MustLoadSchema(requestExecutionSchemaSources()...)
	_, errs := gqlparser.LoadQuery(schema, queryRequestsFrontendShape)
	require.Empty(t, errs, "queryRequests frontend query must validate against the GraphQL schema")
}

func TestQueryRequestsResolver_ChannelAndRetryFilters(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:request_channel_retry_filter?mode=memory&_fk=0")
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

	// 1. Cross-channel retry: failed twice on channel A, then completed on channel B (3 executions).
	retriedCompletedReq, err := client.Request.Create().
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
			SetRequestID(retriedCompletedReq.ID).
			SetChannelID(channelA.ID).
			SetModelID("gpt-4o").
			SetStatus(requestexecution.StatusFailed).
			SetRequestBody(objects.JSONRawMessage(`{}`)).
			Save(ctx)
		require.NoError(t, err)
	}
	_, err = client.RequestExecution.Create().
		SetProjectID(proj1.ID).
		SetRequestID(retriedCompletedReq.ID).
		SetChannelID(channelB.ID).
		SetModelID("gpt-4o").
		SetStatus(requestexecution.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	// 2. Same-channel retry that still failed on channel B (2 executions).
	retriedFailedReq, err := client.Request.Create().
		SetProjectID(proj1.ID).
		SetChannelID(channelB.ID).
		SetModelID("gpt-4o").
		SetStatus(request.StatusFailed).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	for range 2 {
		_, err = client.RequestExecution.Create().
			SetProjectID(proj1.ID).
			SetRequestID(retriedFailedReq.ID).
			SetChannelID(channelB.ID).
			SetModelID("gpt-4o").
			SetStatus(requestexecution.StatusFailed).
			SetRequestBody(objects.JSONRawMessage(`{}`)).
			Save(ctx)
		require.NoError(t, err)
	}

	// 3. In-flight processing request: requests.channel_id is not persisted yet, single execution on channel A.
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

	// 4. Execution-less request (e.g. Realtime or GC'd executions): only requests.channel_id is set to channel A.
	realtimeReq, err := client.Request.Create().
		SetProjectID(proj1.ID).
		SetChannelID(channelA.ID).
		SetModelID("gpt-4o-realtime").
		SetFormat("openai/realtime").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	// 5. Single-attempt completed request on channel B.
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

	// 6. Retried request in another project touching channel A (must stay isolated out of proj1).
	otherProjectReq, err := client.Request.Create().
		SetProjectID(proj2.ID).
		SetChannelID(channelB.ID).
		SetModelID("gpt-4o").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage(`{}`)).
		Save(ctx)
	require.NoError(t, err)

	for _, chID := range []int{channelA.ID, channelB.ID} {
		_, err = client.RequestExecution.Create().
			SetProjectID(proj2.ID).
			SetRequestID(otherProjectReq.ID).
			SetChannelID(chID).
			SetModelID("gpt-4o").
			SetStatus(requestexecution.StatusCompleted).
			SetRequestBody(objects.JSONRawMessage(`{}`)).
			Save(ctx)
		require.NoError(t, err)
	}

	requestService := biz.NewRequestService(client, xcache.Config{Mode: xcache.ModeMemory}, nil, nil, nil, nil)
	resolver := &queryResolver{&Resolver{client: client, requestService: requestService}}

	buildInput := func(projectID int, channelIDs []int, statusIn []string, hasRetries *bool, first int, after *entgql.Cursor[int]) biz.QueryRequestsInput {
		whereMap := map[string]any{
			"projectID": fmt.Sprintf("gid://axonhub/Project/%d", projectID),
		}
		if len(channelIDs) > 0 {
			channelGUIDs := lo.Map(channelIDs, func(id int, _ int) any {
				return fmt.Sprintf("gid://axonhub/Channel/%d", id)
			})
			whereMap["or"] = []any{
				map[string]any{"channelIDIn": channelGUIDs},
				map[string]any{
					"hasExecutionsWith": []any{
						map[string]any{"channelIDIn": channelGUIDs},
					},
				},
			}
		}
		if len(statusIn) > 0 {
			whereMap["statusIn"] = lo.Map(statusIn, func(s string, _ int) any { return s })
		}

		rawInput := map[string]any{
			"first": first,
			"orderBy": map[string]any{
				"field":     "CREATED_AT",
				"direction": "DESC",
			},
			"where": whereMap,
		}
		if hasRetries != nil {
			rawInput["hasRetries"] = *hasRetries
		}

		input, unmarshalErr := (&executionContext{}).unmarshalInputQueryRequestInput(ctx, rawInput)
		require.NoError(t, unmarshalErr)
		input.After = after
		return input
	}

	queryIDs := func(input biz.QueryRequestsInput) []int {
		conn, queryErr := resolver.QueryRequests(ctx, input)
		require.NoError(t, queryErr)
		return lo.Map(conn.Edges, func(edge *ent.RequestEdge, _ int) int {
			return edge.Node.ID
		})
	}

	// Channel A filter returns retried (once despite 2 attempts), in-flight, and execution-less requests in proj1 only.
	require.Equal(
		t,
		[]int{realtimeReq.ID, inFlightReq.ID, retriedCompletedReq.ID},
		queryIDs(buildInput(proj1.ID, []int{channelA.ID}, nil, nil, 20, nil)),
	)

	// Channel B filter returns single-attempt, same-channel retried, and cross-channel retried requests, each once.
	require.Equal(
		t,
		[]int{channelBOnlyReq.ID, retriedFailedReq.ID, retriedCompletedReq.ID},
		queryIDs(buildInput(proj1.ID, []int{channelB.ID}, nil, nil, 20, nil)),
	)

	// Filtering by both channel A and channel B does not duplicate requests matching both channels.
	require.Equal(
		t,
		[]int{channelBOnlyReq.ID, realtimeReq.ID, inFlightReq.ID, retriedFailedReq.ID, retriedCompletedReq.ID},
		queryIDs(buildInput(proj1.ID, []int{channelA.ID, channelB.ID}, nil, nil, 20, nil)),
	)

	// Filtering by an unused channel returns empty.
	require.Empty(t, queryIDs(buildInput(proj1.ID, []int{channelC.ID}, nil, nil, 20, nil)))

	// hasRetries=true alone returns all retried requests in proj1 regardless of final status.
	require.Equal(
		t,
		[]int{retriedFailedReq.ID, retriedCompletedReq.ID},
		queryIDs(buildInput(proj1.ID, nil, nil, lo.ToPtr(true), 20, nil)),
	)

	// hasRetries=false returns only requests with 0 or 1 execution.
	require.Equal(
		t,
		[]int{channelBOnlyReq.ID, realtimeReq.ID, inFlightReq.ID},
		queryIDs(buildInput(proj1.ID, nil, nil, lo.ToPtr(false), 20, nil)),
	)

	// hasRetries=true combined with statusIn applies AND semantics.
	require.Equal(
		t,
		[]int{retriedCompletedReq.ID},
		queryIDs(buildInput(proj1.ID, nil, []string{string(request.StatusCompleted)}, lo.ToPtr(true), 20, nil)),
	)
	require.Equal(
		t,
		[]int{retriedFailedReq.ID},
		queryIDs(buildInput(proj1.ID, nil, []string{string(request.StatusFailed)}, lo.ToPtr(true), 20, nil)),
	)

	// hasRetries=true combined with channel A pinpoints only requests that retried through channel A.
	require.Equal(
		t,
		[]int{retriedCompletedReq.ID},
		queryIDs(buildInput(proj1.ID, []int{channelA.ID}, nil, lo.ToPtr(true), 20, nil)),
	)

	// Pagination across hasRetries=true returns non-overlapping pages.
	page1, err := resolver.QueryRequests(ctx, buildInput(proj1.ID, nil, nil, lo.ToPtr(true), 1, nil))
	require.NoError(t, err)
	require.Len(t, page1.Edges, 1)
	require.True(t, page1.PageInfo.HasNextPage)
	require.Equal(t, retriedFailedReq.ID, page1.Edges[0].Node.ID)

	page2, err := resolver.QueryRequests(ctx, buildInput(proj1.ID, nil, nil, lo.ToPtr(true), 1, page1.PageInfo.EndCursor))
	require.NoError(t, err)
	require.Len(t, page2.Edges, 1)
	require.False(t, page2.PageInfo.HasNextPage)
	require.Equal(t, retriedCompletedReq.ID, page2.Edges[0].Node.ID)

	// Invalid pagination arguments are rejected consistently with Requests.
	_, err = resolver.QueryRequests(ctx, biz.QueryRequestsInput{First: lo.ToPtr(0)})
	require.Error(t, err)
}
