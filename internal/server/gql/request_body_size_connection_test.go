// 职责: 验证 RequestConnection.requestBodySizes 在不选择 edges 时仍按当前页加载，并覆盖所有连接入口。
// 关联文件:
//   internal/ent/template/pagination.tmpl
//   internal/ent/template/edge.tmpl
//   internal/server/gql/axonhub.graphql
//   internal/server/gql/axonhub.resolvers.go
// 遵循的 Rules:
//   .agents/rules/ent-graphql.md
//   .agents/rules/go-general.md

package gql

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/datastorage"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
)

type requestSizeRecordingDriver struct {
	dialect.Driver

	mu      sync.Mutex
	queries []string
}

func (d *requestSizeRecordingDriver) Exec(ctx context.Context, query string, args, result any) error {
	return d.Driver.Exec(ctx, query, args, result)
}

func (d *requestSizeRecordingDriver) Query(ctx context.Context, query string, args, result any) error {
	d.mu.Lock()
	d.queries = append(d.queries, query)
	d.mu.Unlock()

	return d.Driver.Query(ctx, query, args, result)
}

func (d *requestSizeRecordingDriver) reset() {
	d.mu.Lock()
	d.queries = nil
	d.mu.Unlock()
}

func (d *requestSizeRecordingDriver) snapshot() []string {
	d.mu.Lock()
	defer d.mu.Unlock()

	return append([]string(nil), d.queries...)
}

type requestBodySizeTestEnv struct {
	driver        *requestSizeRecordingDriver
	server        http.Handler
	ctx           context.Context
	requests      []*ent.Request
	expectedIDs   []string
	expectedSizes map[string]*int
	byModel       map[string][]*ent.Request
}

func newRequestBodySizeTestEnv(t *testing.T) *requestBodySizeTestEnv {
	t.Helper()

	dsn := "file:" + strings.ReplaceAll(t.Name(), "/", "_") + "?mode=memory&cache=shared&_fk=0"
	schemaClient := enttest.NewEntClient(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = schemaClient.Close() })

	raw, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	raw.SetMaxIdleConns(1)

	driver := &requestSizeRecordingDriver{Driver: entsql.OpenDB(dialect.SQLite, raw)}
	client := ent.NewClient(ent.Driver(driver))
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	project := client.Project.Create().SetName("request-body-size").SaveX(ctx)
	ctx = contexts.WithProjectID(ctx, project.ID)

	apiKey := client.APIKey.Create().
		SetProjectID(project.ID).
		SetName("request-body-size-key").
		SetKey("sk-request-body-size").
		SaveX(ctx)

	channelRow := client.Channel.Create().
		SetName("request-body-size-channel").
		SetType(channel.TypeOpenai).
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"model-a", "model-b"}).
		SetDefaultTestModel("model-a").
		SetStatus(channel.StatusEnabled).
		SaveX(ctx)

	storage := client.DataStorage.Create().
		SetName("request-body-size-storage").
		SetDescription("inline request bodies").
		SetType(datastorage.TypeDatabase).
		SetSettings(&objects.DataStorageSettings{}).
		SetPrimary(true).
		SaveX(ctx)

	trace := client.Trace.Create().
		SetProjectID(project.ID).
		SetTraceID("request-body-size-trace").
		SaveX(ctx)

	fixtures := []struct {
		model string
		body  []byte
	}{
		{"model-a", []byte(`{"model":"test","messages":[{"role":"user","content":"` + strings.Repeat("alpha-", 100) + `"}]}`)},
		{"model-b", []byte(`{"model":"test","messages":[{"role":"user","content":"` + strings.Repeat("bravo-", 600) + `"}]}`)},
		{"model-a", []byte(`{"model":"test","messages":[{"role":"user","content":"` + strings.Repeat("charlie-", 40) + `"}]}`)},
	}

	requests := make([]*ent.Request, 0, len(fixtures))
	expectedIDs := make([]string, 0, len(fixtures))
	expectedSizes := make(map[string]*int, len(fixtures))
	byModel := make(map[string][]*ent.Request, len(fixtures))

	baseTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, fixture := range fixtures {
		row := client.Request.Create().
			SetProjectID(project.ID).
			SetAPIKeyID(apiKey.ID).
			SetChannelID(channelRow.ID).
			SetDataStorageID(storage.ID).
			SetTraceID(trace.ID).
			SetModelID(fixture.model).
			SetRequestBody(fixture.body).
			SetStatus(request.StatusCompleted).
			SetCreatedAt(baseTime.Add(time.Duration(i) * time.Minute)).
			SetUpdatedAt(baseTime.Add(time.Duration(i) * time.Minute)).
			SaveX(ctx)

		requests = append(requests, row)
		byModel[fixture.model] = append(byModel[fixture.model], row)

		gid := fmt.Sprintf("gid://axonhub/Request/%d", row.ID)
		size := len(fixture.body)
		expectedIDs = append(expectedIDs, gid)
		expectedSizes[gid] = &size
	}

	// The model-b request has retries (two executions); the others have none.
	for range 2 {
		client.RequestExecution.Create().
			SetRequestID(requests[1].ID).
			SetModelID("model-b").
			SetRequestBody([]byte(`{"execution":"retry"}`)).
			SetStatus(requestexecution.StatusCompleted).
			SaveX(ctx)
	}

	system := biz.NewSystemService(biz.SystemServiceParams{Ent: client})
	channels := biz.NewChannelServiceForTest(client)
	usage := biz.NewUsageLogService(client, system, channels)
	storageService := biz.NewDataStorageService(biz.DataStorageServiceParams{SystemService: system, Client: client})
	requestService := biz.NewRequestService(client, xcache.Config{}, system, usage, storageService, biz.NewLiveStreamRegistry())

	schema := NewExecutableSchema(Config{Resolvers: &Resolver{client: client, requestService: requestService}})
	server := handler.NewDefaultServer(schema)

	return &requestBodySizeTestEnv{
		driver:        driver,
		server:        server,
		ctx:           ctx,
		requests:      requests,
		expectedIDs:   expectedIDs,
		expectedSizes: expectedSizes,
		byModel:       byModel,
	}
}

func (e *requestBodySizeTestEnv) runGraphQL(t *testing.T, query string) any {
	t.Helper()

	payload, err := json.Marshal(map[string]any{"query": query})
	require.NoError(t, err)

	httpRequest := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(payload)).WithContext(e.ctx)
	httpRequest.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	e.server.ServeHTTP(response, httpRequest)

	var result struct {
		Errors json.RawMessage `json:"errors"`
		Data   any             `json:"data"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result), response.Body.String())
	if len(result.Errors) > 0 && string(result.Errors) != "null" {
		require.Failf(t, "GraphQL query returned errors", "errors: %s\nquery: %s", result.Errors, query)
	}

	data, ok := result.Data.(map[string]any)
	require.Truef(t, ok, "expected GraphQL data object, got %T (%s)", result.Data, response.Body.String())

	return data
}

func requireJSONMap(t *testing.T, value any) map[string]any {
	t.Helper()

	result, ok := value.(map[string]any)
	require.Truef(t, ok, "expected JSON object, got %T", value)

	return result
}

func requireJSONSlice(t *testing.T, value any) []any {
	t.Helper()

	result, ok := value.([]any)
	require.Truef(t, ok, "expected JSON array, got %T", value)

	return result
}

func rootRequestConnection(t *testing.T, data any, field string) map[string]any {
	t.Helper()

	return requireJSONMap(t, requireJSONMap(t, data)[field])
}

func nestedRequestConnection(t *testing.T, data any, parentField string) map[string]any {
	t.Helper()

	parentConnection := requireJSONMap(t, requireJSONMap(t, data)[parentField])
	parentEdges := requireJSONSlice(t, parentConnection["edges"])
	require.NotEmptyf(t, parentEdges, "%s returned no parents", parentField)

	parentNode := requireJSONMap(t, requireJSONMap(t, parentEdges[0])["node"])

	return requireJSONMap(t, parentNode["requests"])
}

type requestBodySizeEntry struct {
	ID   string
	Size *int
}

func parseRequestBodySizes(t *testing.T, connection map[string]any, field string) []requestBodySizeEntry {
	t.Helper()

	raw, ok := connection[field]
	if !ok || raw == nil {
		return nil
	}

	items := requireJSONSlice(t, raw)
	entries := make([]requestBodySizeEntry, 0, len(items))
	for _, item := range items {
		itemMap := requireJSONMap(t, item)

		id, ok := itemMap["requestID"].(string)
		require.Truef(t, ok, "expected string requestID, got %T", itemMap["requestID"])

		var size *int
		if rawSize, ok := itemMap["requestBodySize"]; ok && rawSize != nil {
			value, ok := rawSize.(float64)
			require.Truef(t, ok, "expected numeric requestBodySize, got %T", rawSize)

			intValue := int(value)
			size = &intValue
		}

		entries = append(entries, requestBodySizeEntry{ID: id, Size: size})
	}

	return entries
}

func requestBodySizeIDs(entries []requestBodySizeEntry) []string {
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}

	return ids
}

func requestBodySizeMap(entries []requestBodySizeEntry) map[string]*int {
	sizes := make(map[string]*int, len(entries))
	for _, entry := range entries {
		sizes[entry.ID] = entry.Size
	}

	return sizes
}

func edgeNodeIDs(t *testing.T, connection map[string]any, edgesField string) []string {
	t.Helper()

	raw, ok := connection[edgesField]
	if !ok || raw == nil {
		return nil
	}

	edges := requireJSONSlice(t, raw)
	ids := make([]string, 0, len(edges))
	for _, edge := range edges {
		node := requireJSONMap(t, requireJSONMap(t, edge)["node"])

		id, ok := node["id"].(string)
		require.Truef(t, ok, "expected string node id, got %T", node["id"])

		ids = append(ids, id)
	}

	return ids
}

func TestGraphQLRequestConnectionRequestBodySizes_AllEntryPoints(t *testing.T) {
	env := newRequestBodySizeTestEnv(t)

	type entryCase struct {
		name    string
		query   string
		extract func(*testing.T, any) map[string]any
	}

	cases := []entryCase{
		{
			name:  "queryRequests",
			query: `{ queryRequests(input:{first:10}) { requestBodySizes { requestID requestBodySize } } }`,
			extract: func(t *testing.T, data any) map[string]any {
				return rootRequestConnection(t, data, "queryRequests")
			},
		},
		{
			name:  "requests",
			query: `{ requests(first:10) { requestBodySizes { requestID requestBodySize } } }`,
			extract: func(t *testing.T, data any) map[string]any {
				return rootRequestConnection(t, data, "requests")
			},
		},
	}

	for _, parentField := range []string{"projects", "apiKeys", "channels", "dataStorages", "traces"} {
		parentField := parentField
		cases = append(cases, entryCase{
			name:  parentField,
			query: fmt.Sprintf(`{ %s(first:10) { edges { node { id requests(first:10) { requestBodySizes { requestID requestBodySize } } } } } }`, parentField),
			extract: func(t *testing.T, data any) map[string]any {
				return nestedRequestConnection(t, data, parentField)
			},
		})
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			data := env.runGraphQL(t, testCase.query)
			connection := testCase.extract(t, data)
			entries := parseRequestBodySizes(t, connection, "requestBodySizes")

			require.Equal(t, env.expectedIDs, requestBodySizeIDs(entries))
			require.Equal(t, env.expectedSizes, requestBodySizeMap(entries))
		})
	}
}

func TestGraphQLRequestConnectionRequestBodySizes_ConsistentWithEdges(t *testing.T) {
	env := newRequestBodySizeTestEnv(t)

	baseline := parseRequestBodySizes(t,
		rootRequestConnection(t, env.runGraphQL(t, `{ queryRequests(input:{first:10}) { requestBodySizes { requestID requestBodySize } } }`), "queryRequests"),
		"requestBodySizes",
	)
	require.Equal(t, env.expectedIDs, requestBodySizeIDs(baseline))
	require.Equal(t, env.expectedSizes, requestBodySizeMap(baseline))

	t.Run("root edges and requestBodySizes", func(t *testing.T) {
		connection := rootRequestConnection(t, env.runGraphQL(t, `{ queryRequests(input:{first:10}) { edges { node { id } } requestBodySizes { requestID requestBodySize } } }`), "queryRequests")
		entries := parseRequestBodySizes(t, connection, "requestBodySizes")

		require.Equal(t, env.expectedIDs, edgeNodeIDs(t, connection, "edges"))
		require.Equal(t, baseline, entries)
		require.Equal(t, env.expectedSizes, requestBodySizeMap(entries))
	})

	t.Run("aliased edges", func(t *testing.T) {
		connection := rootRequestConnection(t, env.runGraphQL(t, `{ queryRequests(input:{first:10}) { rows: edges { node { id } } requestBodySizes { requestID requestBodySize } } }`), "queryRequests")
		entries := parseRequestBodySizes(t, connection, "requestBodySizes")

		require.Equal(t, env.expectedIDs, edgeNodeIDs(t, connection, "rows"))
		require.Equal(t, env.expectedSizes, requestBodySizeMap(entries))
	})

	t.Run("aliased requestBodySizes", func(t *testing.T) {
		connection := rootRequestConnection(t, env.runGraphQL(t, `{ queryRequests(input:{first:10}) { fieldSizes: requestBodySizes { requestID requestBodySize } } }`), "queryRequests")
		entries := parseRequestBodySizes(t, connection, "fieldSizes")

		require.Equal(t, env.expectedIDs, requestBodySizeIDs(entries))
		require.Equal(t, env.expectedSizes, requestBodySizeMap(entries))
	})

	t.Run("nested edges and requestBodySizes", func(t *testing.T) {
		connection := nestedRequestConnection(t, env.runGraphQL(t, `{ projects(first:10) { edges { node { id requests(first:10) { edges { node { id } } requestBodySizes { requestID requestBodySize } } } } } }`), "projects")
		entries := parseRequestBodySizes(t, connection, "requestBodySizes")

		require.Equal(t, env.expectedIDs, edgeNodeIDs(t, connection, "edges"))
		require.Equal(t, env.expectedSizes, requestBodySizeMap(entries))
	})

	t.Run("nested totalCount and requestBodySizes without edges", func(t *testing.T) {
		for _, parentField := range []string{"projects", "apiKeys", "channels", "dataStorages", "traces"} {
			parentField := parentField
			t.Run(parentField, func(t *testing.T) {
				query := fmt.Sprintf(`{ %s(first:10) { edges { node { id requests(first:10) { totalCount requestBodySizes { requestID requestBodySize } } } } } }`, parentField)
				connection := nestedRequestConnection(t, env.runGraphQL(t, query), parentField)
				entries := parseRequestBodySizes(t, connection, "requestBodySizes")

				require.Equal(t, len(env.requests), int(connection["totalCount"].(float64)))
				require.Equal(t, env.expectedIDs, requestBodySizeIDs(entries))
				require.Equal(t, env.expectedSizes, requestBodySizeMap(entries))
			})
		}
	})

	t.Run("root totalCount and requestBodySizes", func(t *testing.T) {
		connection := rootRequestConnection(t, env.runGraphQL(t, `{ queryRequests(input:{first:2}) { totalCount pageInfo { hasNextPage } requestBodySizes { requestID requestBodySize } } }`), "queryRequests")
		entries := parseRequestBodySizes(t, connection, "requestBodySizes")

		require.Equal(t, len(env.requests), int(connection["totalCount"].(float64)))
		pageInfo := requireJSONMap(t, connection["pageInfo"])
		require.Equal(t, true, pageInfo["hasNextPage"])
		require.Equal(t, env.expectedIDs[:2], requestBodySizeIDs(entries))
		require.Len(t, entries, 2)
	})
}

func TestGraphQLRequestConnectionRequestBodySizes_PaginationFilterAndEmpty(t *testing.T) {
	env := newRequestBodySizeTestEnv(t)

	modelAIDs := make([]string, 0, len(env.byModel["model-a"]))
	for _, row := range env.byModel["model-a"] {
		modelAIDs = append(modelAIDs, fmt.Sprintf("gid://axonhub/Request/%d", row.ID))
	}
	require.Len(t, modelAIDs, 2)

	firstPageQuery := `{ queryRequests(input:{first:1, where:{modelID:"model-a"}}) { pageInfo { hasNextPage endCursor } requestBodySizes { requestID requestBodySize } } }`
	firstConnection := rootRequestConnection(t, env.runGraphQL(t, firstPageQuery), "queryRequests")
	firstEntries := parseRequestBodySizes(t, firstConnection, "requestBodySizes")
	require.Equal(t, modelAIDs[:1], requestBodySizeIDs(firstEntries))
	firstPageInfo := requireJSONMap(t, firstConnection["pageInfo"])
	require.Equal(t, true, firstPageInfo["hasNextPage"])
	cursor, ok := firstPageInfo["endCursor"].(string)
	require.True(t, ok)
	require.NotEmpty(t, cursor)

	secondPageQuery := fmt.Sprintf(`{ queryRequests(input:{first:1, after:%s, where:{modelID:"model-a"}}) { pageInfo { hasNextPage } requestBodySizes { requestID requestBodySize } } }`, strconv.Quote(cursor))
	secondConnection := rootRequestConnection(t, env.runGraphQL(t, secondPageQuery), "queryRequests")
	secondEntries := parseRequestBodySizes(t, secondConnection, "requestBodySizes")
	require.Equal(t, modelAIDs[1:], requestBodySizeIDs(secondEntries))
	require.Equal(t, false, requireJSONMap(t, secondConnection["pageInfo"])["hasNextPage"])

	lastEntries := parseRequestBodySizes(t,
		rootRequestConnection(t, env.runGraphQL(t, `{ queryRequests(input:{last:1}) { requestBodySizes { requestID requestBodySize } } }`), "queryRequests"),
		"requestBodySizes",
	)
	lastID := fmt.Sprintf("gid://axonhub/Request/%d", env.requests[len(env.requests)-1].ID)
	require.Equal(t, []string{lastID}, requestBodySizeIDs(lastEntries))
	require.Equal(t, env.expectedSizes[lastID], lastEntries[0].Size)

	retryEntries := parseRequestBodySizes(t,
		rootRequestConnection(t, env.runGraphQL(t, `{ queryRequests(input:{first:10, hasRetries:true}) { requestBodySizes { requestID requestBodySize } } }`), "queryRequests"),
		"requestBodySizes",
	)
	retryID := fmt.Sprintf("gid://axonhub/Request/%d", env.byModel["model-b"][0].ID)
	require.Equal(t, []string{retryID}, requestBodySizeIDs(retryEntries))
	require.Equal(t, env.expectedSizes[retryID], retryEntries[0].Size)

	nonRetryEntries := parseRequestBodySizes(t,
		rootRequestConnection(t, env.runGraphQL(t, `{ queryRequests(input:{first:10, hasRetries:false}) { requestBodySizes { requestID requestBodySize } } }`), "queryRequests"),
		"requestBodySizes",
	)
	nonRetryIDs := []string{env.expectedIDs[0], env.expectedIDs[2]}
	require.Equal(t, nonRetryIDs, requestBodySizeIDs(nonRetryEntries))

	orderedEntries := parseRequestBodySizes(t,
		rootRequestConnection(t, env.runGraphQL(t, `{ queryRequests(input:{first:10, orderBy:{direction:DESC, field:UPDATED_AT}}) { requestBodySizes { requestID requestBodySize } } }`), "queryRequests"),
		"requestBodySizes",
	)
	reversedIDs := []string{env.expectedIDs[2], env.expectedIDs[1], env.expectedIDs[0]}
	require.Equal(t, reversedIDs, requestBodySizeIDs(orderedEntries))
	require.Equal(t, env.expectedSizes, requestBodySizeMap(orderedEntries))

	emptyConnection := rootRequestConnection(t, env.runGraphQL(t, `{ queryRequests(input:{first:10, where:{modelID:"missing"}}) { totalCount requestBodySizes { requestID requestBodySize } } }`), "queryRequests")
	require.Empty(t, parseRequestBodySizes(t, emptyConnection, "requestBodySizes"))
	require.Equal(t, 0, int(emptyConnection["totalCount"].(float64)))
}

func TestGraphQLRequestConnectionRequestBodySizes_DoesNotLoadBody(t *testing.T) {
	env := newRequestBodySizeTestEnv(t)

	for _, query := range []string{
		`{ queryRequests(input:{first:10}) { requestBodySizes { requestID requestBodySize } } }`,
		`{ projects(first:10) { edges { node { id requests(first:10) { requestBodySizes { requestID requestBodySize } } } } } }`,
	} {
		env.driver.reset()
		_ = env.runGraphQL(t, query)
		assertRequestPageSelectedIDsOnly(t, env.driver.snapshot())
	}
}

func assertRequestPageSelectedIDsOnly(t *testing.T, queries []string) {
	t.Helper()

	pageFetchFound := false
	for _, query := range queries {
		if strings.Contains(query, "`response_body`") {
			require.Failf(t, "unexpected full request row query", "query: %s", query)
		}
		if strings.Contains(query, "`request_body`") && !strings.Contains(query, "length(CAST(") {
			require.Failf(t, "unexpected raw request_body selection", "query: %s", query)
		}
		if strings.Contains(query, "`requests`.`id`") &&
			strings.Contains(query, "FROM `requests`") &&
			!strings.Contains(query, "COUNT(") &&
			!strings.Contains(query, "length(CAST(") {
			pageFetchFound = true
		}
	}

	require.Truef(t, pageFetchFound, "expected an ID-only pagination query; queries:\n%s", strings.Join(queries, "\n"))
}
