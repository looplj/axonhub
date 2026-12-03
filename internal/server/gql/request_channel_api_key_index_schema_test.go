package gql

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	gqlclient "github.com/99designs/gqlgen/client"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/scopes"
)

// The request-log pages build their queries as strings in TypeScript, so
// neither the TypeScript compiler nor the frontend bundle catches a field name
// that the GraphQL schema does not define. These tests mirror the two query
// shapes the frontend sends and validate them against the real embedded
// schema, including the API key attribution fields.

const requestListQueryWithChannelAPIKeyIndex = `
  query GetRequests(
    $first: Int
    $after: Cursor
    $last: Int
    $before: Cursor
    $orderBy: RequestOrder
    $where: RequestWhereInput
  ) {
    requests(first: $first, after: $after, last: $last, before: $before, orderBy: $orderBy, where: $where) {
      edges {
        node {
          id
          createdAt
          updatedAt
          source
          modelID
          format
          reasoningEffort
          stream
          status
          clientIP
          metricsLatencyMs
          metricsFirstTokenLatencyMs
          metricsReasoningDurationMs
          executions(first: 10, orderBy: { field: CREATED_AT, direction: DESC }) {
            edges {
              node {
                id
                createdAt
                modelID
                format
                status
                reasoningEffort
                passThroughApplied
                channel {
                  id
                  name
                }
                channelAPIKeyIndex
                channelAPIKeyName
              }
              cursor
            }
            pageInfo {
              hasNextPage
              hasPreviousPage
              startCursor
              endCursor
            }
            totalCount
          }
          usageLogs(first: 1) {
            edges {
              node {
                id
                promptTokens
                completionTokens
                completionReasoningTokens
                totalTokens
                promptCachedTokens
                promptWriteCachedTokens
                totalCost
              }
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

const requestExecutionsQueryWithChannelAPIKeyIndex = `
  query GetRequestExecutions(
    $requestID: ID!
    $first: Int
    $after: Cursor
    $orderBy: RequestExecutionOrder
    $where: RequestExecutionWhereInput
  ) {
    node(id: $requestID) {
      ... on Request {
        executions(first: $first, after: $after, orderBy: $orderBy, where: $where) {
          edges {
            node {
              id
              createdAt
              updatedAt
              requestID
              channel {
                id
                name
                type
                baseURL
              }
              channelAPIKeyIndex
              channelAPIKeySuffix
              channelAPIKeyName
              modelID
              projectID
              dataStorageID
              requestHeaders
              requestBody
              responseBody
              responseChunks
              errorMessage
              responseStatusCode
              status
              format
              reasoningEffort
              stream
              requestURL
              passThroughApplied
              metricsFirstTokenLatencyMs
              metricsReasoningDurationMs
            }
            cursor
          }
          pageInfo {
            hasNextPage
            hasPreviousPage
            startCursor
            endCursor
          }
          totalCount
        }
      }
    }
  }
`

func TestFrontendRequestQueries_ExposeChannelAPIKeyAttribution(t *testing.T) {
	schema := gqlparser.MustLoadSchema(requestExecutionSchemaSources()...)

	tests := []struct {
		name  string
		query string
	}{
		{name: "request list query", query: requestListQueryWithChannelAPIKeyIndex},
		{name: "request executions query", query: requestExecutionsQueryWithChannelAPIKeyIndex},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errs := gqlparser.LoadQuery(schema, tt.query)
			require.Empty(t, errs, "frontend query must validate against the GraphQL schema")
		})
	}
}

// requestExecutionSchemaSources exposes the embedded SDL for query validation.
func requestExecutionSchemaSources() []*ast.Source {
	return sources
}

// TestRequestExecutionResolver_ChannelAPIKeyIndex mirrors the
// channelAPIKeySuffix resolver test: the recorded position is only disclosed
// when the caller may read the channel it belongs to.
func TestRequestExecutionResolver_ChannelAPIKeyIndex(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:req_exec_api_key_index?mode=memory&_fk=1")
	t.Cleanup(func() { client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	channelEntity, err := client.Channel.Create().
		SetName("OpenAI Channel").
		SetType(channel.TypeOpenai).
		SetStatus(channel.StatusEnabled).
		SetCredentials(objects.ChannelCredentials{APIKeys: objects.NewChannelAPIKeys("sk-first-1111", "sk-second-2222")}).
		SetSupportedModels([]string{"test-model"}).
		SetDefaultTestModel("test-model").
		Save(ctx)
	require.NoError(t, err)

	index := 2
	exec := &ent.RequestExecution{
		ChannelID:          channelEntity.ID,
		ChannelAPIKeyIndex: &index,
	}

	resolver := &requestExecutionResolver{&Resolver{client: client}}

	// 1. Authorized context can read the index.
	got, err := resolver.ChannelAPIKeyIndex(ctx, exec)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, 2, *got)

	// 2. Nil index returns nil.
	execNoIndex := &ent.RequestExecution{ChannelID: channelEntity.ID}
	got, err = resolver.ChannelAPIKeyIndex(ctx, execNoIndex)
	require.NoError(t, err)
	require.Nil(t, got)

	// 3. Unauthorized context (without channel read permission) gets nil.
	unauthorizedCtx := ent.NewContext(t.Context(), client)
	got, err = resolver.ChannelAPIKeyIndex(unauthorizedCtx, exec)
	require.NoError(t, err)
	require.Nil(t, got)
}

func TestRequestExecutionResolver_ChannelAPIKeyName(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:req_exec_api_key_name?mode=memory&_fk=0")
	t.Cleanup(func() { client.Close() })
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))

	createChannel := func(name string) *ent.Channel {
		ch, err := client.Channel.Create().
			SetName(name).
			SetType(channel.TypeOpenai).
			SetCredentials(objects.ChannelCredentials{APIKeys: objects.NewChannelAPIKeys("test-key")}).
			SetSupportedModels([]string{"test-model"}).
			SetDefaultTestModel("test-model").
			Save(ctx)
		require.NoError(t, err)
		return ch
	}
	ch := createChannel("Channel with named API key")
	deleted := createChannel("Deleted channel")

	name := "主账号"
	resolver := &requestExecutionResolver{&Resolver{client: client}}
	got, err := resolver.ChannelAPIKeyName(ctx, &ent.RequestExecution{ChannelID: ch.ID, ChannelAPIKeyName: &name})
	require.NoError(t, err)
	require.Equal(t, &name, got)

	got, err = resolver.ChannelAPIKeyName(ent.NewContext(t.Context(), client), &ent.RequestExecution{ChannelID: ch.ID, ChannelAPIKeyName: &name})
	require.NoError(t, err)
	require.Nil(t, got)

	for _, exec := range []*ent.RequestExecution{
		{ChannelID: ch.ID},
		{ChannelID: ch.ID, ChannelAPIKeyName: new("")},
		{ChannelID: ch.ID + 999, ChannelAPIKeyName: &name},
		{ChannelAPIKeyName: &name},
	} {
		got, err := resolver.ChannelAPIKeyName(ctx, exec)
		require.NoError(t, err)
		require.Nil(t, got)
	}

	req, err := client.Request.Create().
		SetChannelID(ch.ID).
		SetModelID("test-model").
		SetFormat("openai/chat_completions").
		SetRequestBody([]byte(`{}`)).
		SetStatus(request.StatusProcessing).
		Save(ctx)
	require.NoError(t, err)

	var deletedExecID string
	for i, target := range []*ent.Channel{ch, ch, deleted} {
		execution, err := client.RequestExecution.Create().
			SetRequestID(req.ID).
			SetChannelID(target.ID).
			SetModelID("test-model").
			SetRequestBody([]byte(`{}`)).
			SetStatus(requestexecution.StatusProcessing).
			SetChannelAPIKeyName("Production").
			SetChannelAPIKeyIndex(2).
			SetChannelAPIKeySuffix("1111").
			Save(ctx)
		require.NoError(t, err)
		if i == 2 {
			deletedExecID = fmt.Sprintf("gid://axonhub/%s/%d", ent.TypeRequestExecution, execution.ID)
		}
	}
	require.NoError(t, client.Channel.DeleteOne(deleted).Exec(ctx))

	var channelQueries atomic.Int32
	client.Channel.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, query ent.Query) (ent.Value, error) {
			channelQueries.Add(1)
			return next.Query(ctx, query)
		})
	}))

	srv := handler.NewDefaultServer(NewExecutableSchema(Config{Resolvers: &Resolver{client: client}}))
	srv.AroundResponses(withRequestChannelLookups)

	for _, canReadChannels := range []bool{true, false} {
		t.Run(fmt.Sprintf("read_channels=%t", canReadChannels), func(t *testing.T) {
			channelQueries.Store(0)
			reader := &ent.User{ID: 999, Scopes: []string{string(scopes.ScopeReadRequests)}}
			if canReadChannels {
				reader.Scopes = append(reader.Scopes, string(scopes.ScopeReadChannels))
			}
			requestCtx := contexts.WithUser(ent.NewContext(t.Context(), client), reader)
			api := gqlclient.New(srv, func(req *gqlclient.Request) { req.HTTP = req.HTTP.WithContext(requestCtx) })

			var response struct {
				Node struct {
					Executions struct {
						Edges []struct {
							Node struct {
								ID                  string
								ChannelAPIKeyName   *string
								ChannelAPIKeyIndex  *int
								ChannelAPIKeySuffix *string
							}
						}
					}
				}
			}
			require.NoError(t, api.Post(`
				query ($id: ID!) {
					node(id: $id) {
						... on Request {
							executions(first: 10) { edges { node { id channelAPIKeyName channelAPIKeyIndex channelAPIKeySuffix } } }
						}
					}
				}
			`, &response, gqlclient.Var("id", fmt.Sprintf("gid://axonhub/%s/%d", ent.TypeRequest, req.ID))))

			require.Len(t, response.Node.Executions.Edges, 3)
			if canReadChannels {
				require.EqualValues(t, 1, channelQueries.Load())
			} else {
				require.Zero(t, channelQueries.Load())
			}
			for _, edge := range response.Node.Executions.Edges {
				if !canReadChannels || edge.Node.ID == deletedExecID {
					require.Nil(t, edge.Node.ChannelAPIKeyName)
					require.Nil(t, edge.Node.ChannelAPIKeyIndex)
					require.Nil(t, edge.Node.ChannelAPIKeySuffix)
					continue
				}
				require.Equal(t, new("Production"), edge.Node.ChannelAPIKeyName)
				require.Equal(t, new(2), edge.Node.ChannelAPIKeyIndex)
				require.Equal(t, new("1111"), edge.Node.ChannelAPIKeySuffix)
			}
		})
	}
}
