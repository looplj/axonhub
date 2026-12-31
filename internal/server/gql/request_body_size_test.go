// 职责: 验证请求列表 GraphQL 连接可批量返回请求体大小且不要求额外正文选择。
// 关联文件:
//   internal/server/gql/axonhub.graphql
//   internal/server/gql/axonhub.resolvers.go
//   internal/server/biz/request_body_size.go
// 遵循的 Rules:
//   .agents/rules/ent-graphql.md
//   .agents/rules/go-general.md

package gql

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestGraphQLRequestConnectionRequestBodySizes(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:"+t.Name()+"?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	project := client.Project.Create().SetName("request-body-size").SaveX(ctx)
	ctx = contexts.WithProjectID(ctx, project.ID)

	system := biz.NewSystemService(biz.SystemServiceParams{Ent: client})
	channels := biz.NewChannelServiceForTest(client)
	usage := biz.NewUsageLogService(client, system, channels)
	storage := biz.NewDataStorageService(biz.DataStorageServiceParams{SystemService: system, Client: client})
	service := biz.NewRequestService(client, xcache.Config{}, system, usage, storage, biz.NewLiveStreamRegistry())

	inlineBody := []byte(`{"model":"test","messages":[{"role":"user","content":"inline"}]}`)
	inline, err := service.CreateRequest(ctx, &llm.Request{Model: "test"}, &httpclient.Request{JSONBody: inlineBody}, llm.APIFormatOpenAIResponse)
	require.NoError(t, err)

	chunkedBody := []byte(`{"model":"test","input":"` + strings.Repeat("chunked-body ", 5000) + `"}`)
	chunked, err := service.CreateRequest(ctx, &llm.Request{Model: "test"}, &httpclient.Request{JSONBody: chunkedBody}, llm.APIFormatOpenAIResponse)
	require.NoError(t, err)
	require.True(t, chunked.RequestBodyChunked)

	empty, err := client.Request.Create().
		SetProjectID(project.ID).
		SetModelID("test").
		SetRequestBody([]byte(`{}`)).
		SetStatus(request.StatusCompleted).
		Save(ctx)
	require.NoError(t, err)

	schema := NewExecutableSchema(Config{Resolvers: &Resolver{client: client, requestService: service}})
	server := handler.NewDefaultServer(schema)
	payload, err := json.Marshal(map[string]string{
		"query": `{ queryRequests(input:{first:10}) { edges { node { id } } requestBodySizes { requestID requestBodySize } } }`,
	})
	require.NoError(t, err)
	httpRequest := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(payload)).WithContext(ctx)
	httpRequest.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httpRequest)

	var result struct {
		Errors json.RawMessage `json:"errors"`
		Data   struct {
			QueryRequests struct {
				Edges []struct {
					Node struct {
						ID string `json:"id"`
					} `json:"node"`
				} `json:"edges"`
				RequestBodySizes []struct {
					RequestID       string `json:"requestID"`
					RequestBodySize *int   `json:"requestBodySize"`
				} `json:"requestBodySizes"`
			} `json:"queryRequests"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result), response.Body.String())
	require.Empty(t, result.Errors, response.Body.String())

	sizes := make(map[string]*int, len(result.Data.QueryRequests.RequestBodySizes))
	for _, item := range result.Data.QueryRequests.RequestBodySizes {
		sizes[item.RequestID] = item.RequestBodySize
	}
	inlineSize, ok := sizes[fmt.Sprintf("gid://axonhub/Request/%d", inline.ID)]
	require.True(t, ok)
	require.NotNil(t, inlineSize)
	require.Equal(t, len(inlineBody), *inlineSize)

	chunkedSize, ok := sizes[fmt.Sprintf("gid://axonhub/Request/%d", chunked.ID)]
	require.True(t, ok)
	require.NotNil(t, chunkedSize)
	require.Equal(t, len(chunkedBody), *chunkedSize)

	emptySize, ok := sizes[fmt.Sprintf("gid://axonhub/Request/%d", empty.ID)]
	require.True(t, ok)
	require.Nil(t, emptySize)
}
