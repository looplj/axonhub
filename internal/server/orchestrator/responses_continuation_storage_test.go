// 职责: 校验 Responses 续接在热会话和归档恢复时重放完整输入，或拒绝不完整归档。
// 关联文件:
//
//	internal/server/biz/request.go
//	internal/server/biz/request_body_chunks.go
//	internal/server/orchestrator/responses_attempt.go
//	internal/server/orchestrator/responses_session.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//
// 注意事项:
//
//	CDC 分块归档只沿用 NUL 清理，surrogate 必须保留，否则冷启动续接会改写 upstream 输入。
//	用例只使用本地 SQLite 和测试上游，不连接外部服务。

package orchestrator

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/requestmedia"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func newResponsesArchiveService(t *testing.T) (context.Context, *biz.SystemService, *biz.RequestService) {
	t.Helper()
	client := enttest.Open(t, dialect.SQLite, "file:"+filepath.Join(t.TempDir(), "responses.db")+"?_fk=1")
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	project := client.Project.Create().SetName("storage-boundary").SaveX(ctx)
	key := client.APIKey.Create().SetName("storage-boundary").SetKey("synthetic-continuation-key").SetProjectID(project.ID).SaveX(ctx)
	ctx = contexts.WithProjectID(contexts.WithAPIKey(ctx, key), project.ID)
	ctx = shared.WithSessionScope(ctx, "continuation-scope")

	client.DataStorage.Create().
		SetName("primary").
		SetDescription("storage-boundary").
		SetPrimary(true).
		SetType("database").
		SetSettings(&objects.DataStorageSettings{}).
		SaveX(ctx)

	system := biz.NewSystemService(biz.SystemServiceParams{Ent: client})
	storage := biz.NewDataStorageService(biz.DataStorageServiceParams{Client: client, SystemService: system})
	svc := biz.NewRequestService(client, system.CacheConfig, system, nil, storage, biz.NewLiveStreamRegistry())
	return ctx, system, svc
}

func TestResponsesContinuationArchiveKeepsSurrogate(t *testing.T) {
	ctx, _, svc := newResponsesArchiveService(t)

	// 超过分块阈值，走 CDC bytea 归档路径。
	root := []byte(`{"model":"gpt-5","input":[{"type":"function_call_output","call_id":"call_1","output":"` +
		strings.Repeat("x", 40000) + `a\ud800"}]}`)
	rootOriginal := bytes.Clone(root)
	response := []byte(`{"id":"resp_continuation","status":"completed","output":[]}`)

	row, err := svc.CreateRequest(ctx, &llm.Request{Model: "gpt-5"}, &httpclient.Request{JSONBody: root}, llm.APIFormatOpenAIResponse)
	require.NoError(t, err)
	require.True(t, row.RequestBodyChunked)
	require.NoError(t, svc.UpdateRequestFinalized(ctx, row, request.StatusCompleted, "resp_continuation", response, nil, nil))

	savedRequest, _, found, err := svc.LoadCompletedResponsesSession(ctx, "resp_continuation")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, rootOriginal, root, "persisting must not mutate caller bytes")
	require.Contains(t, string(savedRequest), `a\ud800`, "archive must keep the surrogate escape")

	current := []byte(`{"model":"gpt-5","previous_response_id":"resp_continuation","input":[{"type":"message","role":"user","content":"next"}]}`)
	prepare := func(store *responsesSessionStore) []byte {
		p := &PersistentOutboundTransformer{state: &PersistenceState{ResponsesContinuation: newResponsesContinuation(store, current)}}
		body, err := prepareResponsesAttemptBody(ctx, p, responsesAttemptTarget{
			origin:     shared.ResponsesOrigin{ChannelID: 1, Format: "openai/responses", Model: "gpt-5"},
			forwardsID: true,
		})
		require.NoError(t, err)

		return body
	}

	hot := newResponsesSessionStore()
	hot.record(ctx, root, response)
	hotBody := prepare(hot)

	cold := newResponsesSessionStore(func(c context.Context, id string) ([]byte, []byte, bool, error) {
		return svc.LoadCompletedResponsesSession(c, id)
	})
	coldBody := prepare(cold)

	require.Equal(t, hotBody, coldBody, "restoring a session from its archive must not change upstream input")
	require.Contains(t, string(coldBody), `a\ud800`)
	require.NotContains(t, string(coldBody), `\ufffd`, "archive path must not rewrite surrogates")
}

func TestResponsesContinuationDiscardedMediaAcrossRestart(t *testing.T) {
	const media = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/khoAAAAASUVORK5CYII="
	const previousID = "provider_previous"
	const completed = `{"id":"` + previousID + `","object":"response","status":"completed","model":"gpt-5","output":[]}`
	const image = `,{"type":"input_image","image_url":"` + media + `"}`
	const next = `{"model":"gpt-5","previous_response_id":"` + previousID + `","input":"followup"}`

	for _, tc := range []struct {
		name, mediaPart string
		discard         bool
	}{
		{name: "media saved before enabling policy", mediaPart: image},
		{name: "media discarded before disabling policy", mediaPart: image, discard: true},
		{name: "text saved with policy enabled", discard: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, system, svc := newResponsesArchiveService(t)
			setPolicy := func(discard bool) {
				require.NoError(t, system.SetStoragePolicy(ctx, &biz.StoragePolicy{
					StoreRequestBody:   true,
					StoreResponseBody:  true,
					DiscardBase64Media: discard,
				}))
			}
			setPolicy(tc.discard)
			rootText := requestmedia.Marker
			root := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"` + rootText + `"}` + tc.mediaPart + `]}]}`)
			row, err := svc.CreateRequest(ctx, &llm.Request{Model: "gpt-5"}, &httpclient.Request{JSONBody: root}, llm.APIFormatOpenAIResponse)
			require.NoError(t, err)

			var writes atomic.Int32
			frames := make(chan []byte, 8)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writes.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				frames <- body
				w.Header().Set("Content-Type", "application/json")
				_, err = io.WriteString(w, completed)
				if err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(server.Close)
			frame := func() []byte {
				select {
				case body := <-frames:
					return body
				default:
					t.Fatal("no request reached the upstream")
					return nil
				}
			}
			outbound, err := responses.NewOutboundTransformer(server.URL, "synthetic")
			require.NoError(t, err)
			dispatch := func(store *responsesSessionStore, body []byte, switchChannel bool) error {
				attemptCtx := shared.WithResponsesAttempt(ctx, &shared.ResponsesAttempt{})
				p, pipe := responsesCodexWirePipeline(t, server, store, body)
				if switchChannel {
					// Unlike Codex, this channel can forward a native previous_response_id.
					channel := p.state.ChannelModelsCandidates[0].Channel
					channel.ID = 2
					channel.Outbound = outbound
				}
				_, err := pipe.Process(attemptCtx, &httpclient.Request{Body: body, JSONBody: body, Headers: make(http.Header)})
				if err == nil && !switchChannel {
					p.state.ResponsesContinuation.accept(attemptCtx)
				}
				return err
			}
			newStore := func() *responsesSessionStore {
				store := newResponsesSessionStore(svc.LoadCompletedResponsesSession)
				store.known = svc.HasCompletedResponsesOrigin
				return store
			}

			wantsMedia := ""
			if tc.mediaPart != "" {
				wantsMedia = media
			}
			assertReplayed := func(body []byte) {
				require.False(t, gjson.GetBytes(body, "previous_response_id").Exists())
				require.Equal(t, rootText, gjson.GetBytes(body, "input.0.content.0.text").String())
				require.Equal(t, wantsMedia, gjson.GetBytes(body, "input.0.content.1.image_url").String())
			}
			hot := newStore()
			require.NoError(t, dispatch(hot, root, false))
			assertReplayed(frame())
			require.NoError(t, svc.UpdateRequestFinalized(ctx, row, request.StatusCompleted, previousID, []byte(completed), nil, nil))

			archived, _, found, err := svc.LoadCompletedResponsesSession(ctx, previousID)
			require.NoError(t, err)
			require.True(t, found)
			wantRejected := tc.discard && tc.mediaPart != ""
			archivedMedia := gjson.GetBytes(archived, "input.0.content.1.image_url").String()
			if wantRejected {
				require.True(t, strings.HasPrefix(archivedMedia, requestmedia.Marker))
				_, payload, _ := strings.Cut(media, ",")
				require.NotContains(t, archivedMedia, payload)
			} else {
				require.Equal(t, wantsMedia, archivedMedia)
			}

			setPolicy(!tc.discard)
			require.NoError(t, dispatch(hot, []byte(next), true))
			assertReplayed(frame())

			before := writes.Load()
			cold := newStore()
			err = dispatch(cold, []byte(next), true)
			if wantRejected {
				require.ErrorIs(t, err, shared.ErrResponsesContinuationUnavailable)
				var wireErr *httpclient.Error
				require.ErrorAs(t, err, &wireErr)
				require.Equal(t, http.StatusBadRequest, wireErr.StatusCode)
				require.Equal(t, "previous_response_not_found", gjson.GetBytes(wireErr.Body, "error.code").String())
				require.Contains(t, gjson.GetBytes(wireErr.Body, "error.message").String(), "resend the full input without previous_response_id")
				require.Equal(t, before, writes.Load(), "the second channel must receive neither the media marker nor the previous ID")
				require.NoError(t, dispatch(cold, root, true), "resending full input must recover on the same fresh gateway")
				assertReplayed(frame())
				return
			}
			require.NoError(t, err)
			assertReplayed(frame())
		})
	}
}
