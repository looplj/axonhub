// 职责: 验证存储策略切换、执行重试与不同存储介质读取到的请求体。
// 关联文件:
//
//	internal/server/biz/request.go
//	internal/server/biz/request_body_chunks.go
//	internal/server/biz/system.go
//	llm/requestmedia/media.go
package biz

import (
	"bytes"
	"strings"
	"testing"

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
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/requestmedia"
)

func TestRequestMediaStorage(t *testing.T) {
	for _, backend := range []string{"inline", "chunked", "external"} {
		t.Run(backend, func(t *testing.T) {
			client := enttest.NewEntClient(t, "sqlite3", "file:media_"+backend+"?mode=memory&_fk=0")
			t.Cleanup(func() { client.Close() })
			ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
			project := client.Project.Create().SetName("media").SaveX(ctx)
			ctx = contexts.WithProjectID(ctx, project.ID)
			ds := client.DataStorage.Create().SetName("media").SetDescription("media").SetStatus(datastorage.StatusActive)
			if backend == "external" {
				dir := t.TempDir()
				ds.SetPrimary(false).SetType(datastorage.TypeFs).SetSettings(&objects.DataStorageSettings{Directory: &dir})
			} else {
				ds.SetPrimary(true).SetType(datastorage.TypeDatabase).SetSettings(&objects.DataStorageSettings{})
			}
			storageID := ds.SaveX(ctx).ID
			row := client.Channel.Create().SetName("media").SetType(channel.TypeOpenai).
				SetBaseURL("https://example.test").SetCredentials(objects.ChannelCredentials{APIKey: "test"}).
				SetSupportedModels([]string{"test"}).SetDefaultTestModel("test").SaveX(ctx)
			system := NewSystemService(SystemServiceParams{Ent: client})
			require.NoError(t, system.SetDefaultDataStorageID(ctx, storageID))
			channels := NewChannelServiceForTest(client)
			t.Cleanup(channels.Stop)
			t.Cleanup(channels.modelCache.Stop)
			storage := NewDataStorageService(DataStorageServiceParams{SystemService: system, Client: client})
			svc := NewRequestService(client, system.CacheConfig, system, NewUsageLogService(client, system, channels), storage, NewLiveStreamRegistry())
			text := "keep"
			if backend == "chunked" {
				text = strings.Repeat(text, 20000)
			}
			payload := strings.Repeat("QUJD", 18000)
			body := `{"messages":[{"content":[{"text":"` + text + `"},{"video_url":{"url":"data:video/mp4;base64,` + payload + `"}}]}]}`
			upstream := `{"contents":[{"parts":[{"text":"` + text + `"},{"inlineData":{"data":"` + payload + `","mimeType":"video/mp4"}}]}]}`
			raw, converted := []byte(body), []byte(upstream)
			policy := defaultStoragePolicy
			var history *ent.Request
			for _, enabled := range []bool{false, true, false} {
				policy.DiscardBase64Media = enabled
				require.NoError(t, system.SetStoragePolicy(ctx, &policy))

				imageURL := "data:image/png;base64," + payload
				imageBody := `{"messages":[{"role":"user","parts":[{"type":"text","text":"` + text + `"},{"type":"file","mediaType":"image/png","url":"` + imageURL + `"}]}]}`
				imageRaw := []byte(imageBody)
				imageReq, err := svc.CreateRequest(ctx, &llm.Request{Model: "test"}, &httpclient.Request{JSONBody: imageRaw}, llm.APIFormatAiSDKDataStream)
				require.NoError(t, err)
				storedImage, err := svc.LoadRequestBody(ctx, client.Request.GetX(ctx, imageReq.ID))
				require.NoError(t, err)
				require.Equal(t, imageBody, string(imageRaw))
				if enabled {
					imageBody = strings.Replace(imageBody, imageURL, requestmedia.Marker+" image/png", 1)
				}
				require.Equal(t, imageBody, string(storedImage))

				req, err := svc.CreateRequest(ctx, &llm.Request{Model: "test", Stream: new(enabled)}, &httpclient.Request{JSONBody: raw}, llm.APIFormatOpenAIChatCompletion)
				require.NoError(t, err)
				want, wantExec := body, upstream
				if enabled {
					want = strings.Replace(body, "data:video/mp4;base64,"+payload, requestmedia.Marker+" video/mp4", 1)
					wantExec = strings.Replace(upstream, payload, requestmedia.Marker, 1)
					old, err := svc.LoadRequestBody(ctx, history)
					require.NoError(t, err)
					require.True(t, bytes.Equal(old, raw))
				}
				history = req
				for attempt := range 2 {
					exec, err := svc.CreateRequestExecution(ctx, &Channel{Channel: row}, "test", req, httpclient.Request{JSONBody: converted}, llm.APIFormatGeminiContents, false)
					require.NoError(t, err)
					if attempt == 0 {
						require.NoError(t, svc.UpdateRequestExecutionFailed(ctx, exec.ID, "retry", nil))
					} else {
						require.NoError(t, svc.UpdateRequestExecutionStatus(ctx, exec.ID, requestexecution.StatusCompleted, "", nil))
					}
					saved := client.RequestExecution.GetX(ctx, exec.ID)
					got, err := svc.LoadRequestExecutionRequestBody(ctx, saved)
					require.NoError(t, err)
					require.Equal(t, wantExec, string(got))
					require.Equal(t, backend != "external" && (!enabled || backend == "chunked"), saved.RequestBodyChunked)
				}
				if enabled {
					require.NoError(t, svc.MarkRequestFailed(ctx, req.ID))
				} else {
					require.NoError(t, svc.UpdateRequestStatus(ctx, req.ID, request.StatusCompleted))
				}
				saved := client.Request.GetX(ctx, req.ID)
				got, err := svc.LoadRequestBody(ctx, saved)
				require.NoError(t, err)
				require.Equal(t, want, string(got))
				require.Equal(t, backend != "external" && (!enabled || backend == "chunked"), saved.RequestBodyChunked)
				require.Equal(t, body, string(raw))
				require.Equal(t, upstream, string(converted))
			}
			policy.StoreRequestBody = false
			policy.DiscardBase64Media = true
			require.NoError(t, system.SetStoragePolicy(ctx, &policy))
			req, err := svc.CreateRequest(ctx, &llm.Request{Model: "test"}, &httpclient.Request{JSONBody: raw}, llm.APIFormatOpenAIChatCompletion)
			require.NoError(t, err)
			require.JSONEq(t, `{}`, string(client.Request.GetX(ctx, req.ID).RequestBody))
		})
	}
}
