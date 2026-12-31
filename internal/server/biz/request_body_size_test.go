// 职责: 验证请求体大小批量计算覆盖内联、chunked、未存储/空正文与外置存储。
// 关联文件:
//   internal/server/biz/request_body_size.go
//   internal/server/biz/request.go
//   internal/server/biz/request_body_chunks.go
//   internal/server/biz/data_storage.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
//   .agents/rules/biz-services.md

package biz

import (
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent/datastorage"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestLoadRequestBodySizes(t *testing.T) {
	svc, client, ctx := setupTestRequestService(t)
	defer client.Close()

	project, err := client.Project.Create().SetName("request-body-size").Save(ctx)
	require.NoError(t, err)
	ctx = contexts.WithProjectID(ctx, project.ID)

	inlineBody := []byte(`{"model":"test","messages":[{"role":"user","content":"héllo"}]}`)
	inline, err := client.Request.Create().
		SetProjectID(project.ID).
		SetModelID("test").
		SetRequestBody(inlineBody).
		SetStatus(request.StatusCompleted).
		Save(ctx)
	require.NoError(t, err)

	chunkedBody := []byte(`{"model":"test","input":[{"role":"user","content":"` + strings.Repeat("chunk-me ", 5000) + `"}]}`)
	chunked, err := svc.CreateRequest(
		ctx,
		&llm.Request{Model: "test"},
		&httpclient.Request{JSONBody: chunkedBody},
		llm.APIFormatOpenAIResponse,
	)
	require.NoError(t, err)
	require.True(t, chunked.RequestBodyChunked)

	empty, err := client.Request.Create().
		SetProjectID(project.ID).
		SetModelID("test").
		SetRequestBody([]byte(`{}`)).
		SetStatus(request.StatusCompleted).
		Save(ctx)
	require.NoError(t, err)

	policy := defaultStoragePolicy
	policy.StoreRequestBody = false
	require.NoError(t, svc.SystemService.SetStoragePolicy(ctx, &policy))
	unstored, err := svc.CreateRequest(
		ctx,
		&llm.Request{Model: "test"},
		&httpclient.Request{JSONBody: inlineBody},
		llm.APIFormatOpenAIResponse,
	)
	require.NoError(t, err)
	require.JSONEq(t, `{}`, string(unstored.RequestBody))

	sizes, err := svc.LoadRequestBodySizes(ctx, []int{inline.ID, chunked.ID, empty.ID, unstored.ID})
	require.NoError(t, err)
	require.Equal(t, len(inlineBody), sizes[inline.ID])
	require.Equal(t, len(chunkedBody), sizes[chunked.ID])
	require.NotContains(t, sizes, empty.ID)
	require.NotContains(t, sizes, unstored.ID)
}

func TestLoadRequestBodySizesExternalStorage(t *testing.T) {
	svc, client, ctx := setupTestRequestService(t)
	defer client.Close()

	project, err := client.Project.Create().SetName("external-request-body-size").Save(ctx)
	require.NoError(t, err)
	ctx = contexts.WithProjectID(ctx, project.ID)

	storage := client.DataStorage.Create().
		SetName("external").
		SetDescription("request body size test").
		SetPrimary(false).
		SetType(datastorage.TypeFs).
		SetSettings(&objects.DataStorageSettings{}).
		SetStatus(datastorage.StatusActive).
		SaveX(ctx)
	svc.DataStorageService.fsCacheMu.Lock()
	svc.DataStorageService.fsCache[storage.ID] = afero.NewMemMapFs()
	svc.DataStorageService.fsCacheMu.Unlock()
	require.NoError(t, svc.SystemService.SetDefaultDataStorageID(ctx, storage.ID))

	body := []byte(`{"model":"test","input":"` + strings.Repeat("external-body ", 100) + `"}`)
	row, err := svc.CreateRequest(
		ctx,
		&llm.Request{Model: "test"},
		&httpclient.Request{JSONBody: body},
		llm.APIFormatOpenAIResponse,
	)
	require.NoError(t, err)
	require.Equal(t, storage.ID, row.DataStorageID)
	require.JSONEq(t, `{}`, string(row.RequestBody))

	sizes, err := svc.LoadRequestBodySizes(ctx, []int{row.ID})
	require.NoError(t, err)
	require.Equal(t, len(body), sizes[row.ID])
}
