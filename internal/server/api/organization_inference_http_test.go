// 职责: 通过真实 OpenAI HTTP 路由验证组织预留、派发及终态结算。
// 关联文件:
//   internal/server/api/responses_protocol_integration_test.go
//   internal/server/orchestrator/request_execution.go
//   internal/server/biz/organization_inference.go
// 注意事项: 上游仅使用本地测试服务器，测试验证实际出站请求次数。

package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/organizationreservation"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/internal/server/orchestrator"
)

func TestOrganizationDispatchThroughChatHTTP(t *testing.T) {
	for _, test := range []struct {
		name      string
		balance   int64
		quota     int64
		rpm       bool
		queue     bool
		metered   bool
		stream    bool
		deleted   bool
		enabled   bool
		noKey     bool
		wantCalls int32
	}{
		{name: "metered", balance: 100, enabled: true, metered: true, wantCalls: 1},
		{name: "metered-stream", balance: 100, enabled: true, metered: true, stream: true, wantCalls: 1},
		{name: "metered-over-limit", balance: 49, enabled: true, metered: true},
		{name: "key-preserved", balance: 100, enabled: true, wantCalls: 1},
		{name: "stream", balance: 100, enabled: true, stream: true, wantCalls: 1},
		{name: "queue-timeout", balance: 100, enabled: true, queue: true},
		{name: "rpm-rejection", balance: 100, enabled: true, rpm: true, wantCalls: 1},
		{name: "insufficient-balance", balance: 3, enabled: true},
		{name: "quota-rejection", balance: 100, quota: 3, enabled: true},
		{name: "unauthenticated", balance: 100, enabled: true, noKey: true},
		{name: "disabled-billing", balance: 3, wantCalls: 1},
		{name: "deleted-after-dispatch", balance: 100, enabled: true, deleted: true, wantCalls: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			onDispatch := make(chan func() error, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if removeProject := <-onDispatch; removeProject != nil {
					if err := removeProject(); err != nil {
						t.Errorf("delete dispatched project: %v", err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
				}
				if test.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-test\",\"object\":\"chat.completion.chunk\",\"model\":\"synthetic-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"reply\"},\"finish_reason\":null}]}\n\n"+
						"data: {\"id\":\"chatcmpl-test\",\"object\":\"chat.completion.chunk\",\"model\":\"synthetic-model\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
						"data: {\"id\":\"chatcmpl-test\",\"object\":\"chat.completion.chunk\",\"model\":\"synthetic-model\",\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\n"+
						"data: [DONE]\n\n")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"chatcmpl-test","object":"chat.completion","model":"synthetic-model","choices":[{"index":0,"message":{"role":"assistant","content":"reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
			}))
			t.Cleanup(upstream.Close)
			limiter := orchestrator.NewChannelLimiterManager()
			db, handlers, project := newOpenAIIntegrationFixture(t, upstream.URL, true, limiter, func(create *ent.ChannelCreate) {
				create.SetType(channel.TypeOpenai)
				if test.queue {
					create.SetSettings(&objects.ChannelSettings{RateLimit: &objects.ChannelRateLimit{
						MaxConcurrent: new(int64(1)), QueueSize: new(int64(1)), QueueTimeoutMs: new(int64(5)),
					}})
				}
				if test.rpm {
					create.SetSettings(&objects.ChannelSettings{RateLimit: &objects.ChannelRateLimit{RPM: new(int64(1))}})
				}
			})
			setup := authz.WithTestBypass(ent.NewContext(t.Context(), db))
			if test.queue {
				slot := limiter.GetOrCreate(&biz.Channel{Channel: db.Channel.Query().OnlyX(setup)})
				require.NotNil(t, slot)
				require.NoError(t, slot.Acquire(t.Context()))
				defer slot.Release()
			}
			owner := db.User.Create().SetEmail("gateway-owner@example.com").SetPassword("unused").SetIsOwner(true).SaveX(setup)
			member := db.User.Create().SetEmail("gateway-user@example.com").SetPassword("unused").SaveX(setup)
			ownerCtx := contexts.WithUser(authz.NewUserContext(t.Context(), owner.ID), owner)
			db.UserProject.Create().SetUserID(member.ID).SetProjectID(project.ID).SetScopes([]string{"write_requests"}).SaveX(setup)
			key := db.APIKey.Create().SetName("gateway").SetKey("synthetic-gateway-test-key").SetUserID(member.ID).
				SetProjectID(project.ID).SetScopes([]string{"write_requests"}).SaveX(setup)
			organizations := biz.NewOrganizationService(db, nil)
			org, err := organizations.Create(ownerCtx, "gateway", []int{project.ID})
			require.NoError(t, err)
			_, err = organizations.RecordPayment(ownerCtx, org, biz.UnitPayment{Reference: "credit", Kind: "credit", Amount: test.balance})
			require.NoError(t, err)
			policy := biz.BillingPolicy{
				Tariffs: map[string]int64{"synthetic-model": 7}, EnableInference: test.enabled, OrganizationLimit: test.quota,
			}
			charge := int64(7)
			if test.metered {
				policy.Tariffs = nil
				policy.TokenTariffs = map[string]biz.TokenTariff{"synthetic-model": {InputUnit: 1, OutputUnit: 5, MaxTokens: 10}}
				charge = 6
			}
			require.NoError(t, organizations.SetBillingPolicy(ownerCtx, org, policy))
			cache := xcache.Config{Mode: xcache.ModeMemory}
			projects := biz.NewProjectService(biz.ProjectServiceParams{Ent: db, CacheConfig: cache})
			if test.deleted {
				onDispatch <- func() error { return projects.DeleteProject(ownerCtx, project.ID) }
			}
			close(onDispatch)
			apiKeys := biz.NewAPIKeyService(biz.APIKeyServiceParams{Ent: db, CacheConfig: cache, ProjectService: projects})
			t.Cleanup(apiKeys.Stop)
			auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, APIKeyService: apiKeys})
			router := gin.New()
			router.Use(middleware.WithEntClient(db), middleware.WithStrictAPIKeyConfig(auth, nil))
			router.POST("/v1/chat/completions", handlers.ChatCompletion)
			call := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(
					`{"model":"synthetic-model","messages":[{"role":"user","content":"hi"}],"stream":%t}`, test.stream,
				)))
				req.Header.Set("Content-Type", "application/json")
				if !test.noKey {
					req.Header.Set("Authorization", "Bearer "+key.Key)
				}
				response := httptest.NewRecorder()
				router.ServeHTTP(response, req)
				return response
			}
			response := call()
			if test.wantCalls > 0 {
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			} else {
				require.GreaterOrEqual(t, response.Code, 400, response.Body.String())
			}
			if test.rpm {
				require.GreaterOrEqual(t, call().Code, 400)
			}
			require.Equal(t, test.wantCalls, calls.Load())
			if test.queue || test.rpm {
				require.Zero(t, db.RequestExecution.Query().Where(requestexecution.StatusEQ(requestexecution.StatusProcessing)).CountX(setup))
			}
			rows := db.OrganizationReservation.Query().AllX(setup)
			wallet := db.Organization.GetX(setup, org)
			require.Zero(t, wallet.HeldBalance)
			if test.enabled && test.wantCalls != 0 {
				require.Len(t, rows, 1)
				require.Equal(t, organizationreservation.StatusSettled, rows[0].Status)
				require.Equal(t, key.ID, rows[0].APIKeyID)
				require.EqualValues(t, test.balance-charge, wallet.Balance)
				if test.metered {
					require.EqualValues(t, 50, rows[0].Amount)
					require.EqualValues(t, charge, rows[0].SettledAmount)
				}
				require.Equal(t, 2, db.OrganizationEntry.Query().CountX(setup))
			} else {
				require.Empty(t, rows)
				require.Equal(t, test.balance, wallet.Balance)
			}
		})
	}
}
