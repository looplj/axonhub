// 职责: 离线验证 Gemini Decisions 的网关鉴权、模型映射、原生响应和按密钥计量。
// 关联文件:
//
//	internal/server/api/gemini.go
//	internal/server/api/interactions_integration_test.go
//	internal/server/api/responses_protocol_integration_test.go
//	internal/server/middleware/auth.go
//	llm/transformer/gemini/decisions.go
package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/llm"
)

func decisionsTestRouter(t *testing.T, client *ent.Client, openai *OpenAIHandlers, project *ent.Project) (*gin.Engine, *ent.APIKey) {
	t.Helper()
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	owner := client.User.Create().SetEmail("decisions@example.com").SetPassword("test").SetStatus(user.StatusActivated).SaveX(ctx)
	key := client.APIKey.Create().SetName("judge").SetKey("ah-test-judge-client").SetUserID(owner.ID).
		SetProjectID(project.ID).SetType(apikey.TypeUser).SetStatus(apikey.StatusEnabled).SaveX(ctx)
	cache := xcache.Config{Mode: xcache.ModeMemory}
	projects := biz.NewProjectService(biz.ProjectServiceParams{CacheConfig: cache, Ent: client})
	keys := biz.NewAPIKeyService(biz.APIKeyServiceParams{CacheConfig: cache, Ent: client, ProjectService: projects, KeyPrefix: "ah"})
	t.Cleanup(keys.Stop)
	auth := biz.NewAuthService(biz.AuthServiceParams{APIKeyService: keys, Ent: client})
	router := gin.New()
	router.Use(middleware.WithEntClient(client), middleware.WithGeminiKeyAuth(auth))
	router.POST("/v1beta/decisions", geminiIntegrationHandlers(client, openai).CreateDecisions)

	return router, key
}

func TestGeminiDecisionsOverOpenCodeGo(t *testing.T) {
	const input = `{"model":"judge","input":"fact","questions":{"q0":{"type":"noul","instructions":"Is it true?"},"q1":{"type":"noul","instructions":"Is it new?"}}}`
	const path = "/inference/go/systemone/v1"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, path+"/systemone", r.URL.RequestURI())
		assert.Equal(t, "Bearer synthetic-key", r.Header.Get("Authorization"))
		assert.Empty(t, r.Header.Get("X-Goog-Api-Key"))
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.JSONEq(t, strings.NewReplacer("judge", "gemini-decision-2", "input", "state").Replace(input), string(body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"gemini-decision-2","answers":{"q1":{"noul":0},"q0":{"noul":0.9}},"usage":{"input_tokens":42,"output_tokens":0}}`)
	}))
	t.Cleanup(upstream.Close)
	client, openai, project := newResponsesIntegrationFixture(t, upstream.URL, func(c *ent.ChannelCreate) {
		c.SetType(channel.TypeOpencodeGo).SetSupportedModels([]string{"synthetic-model", "gemini-decision-2"}).
			SetSettings(&objects.ChannelSettings{ModelMappings: []objects.ModelMapping{{From: "judge", To: "gemini-decision-2"}}}).
			SetEndpoints([]objects.ChannelEndpoint{{APIFormat: llm.APIFormatTypeSafeSystemOne.String(), BaseURL: upstream.URL + path}})
	})
	router, key := decisionsTestRouter(t, client, openai, project)
	req := httptest.NewRequest(http.MethodPost, "/v1beta/decisions", strings.NewReader(input))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Goog-Api-Key", key.Key)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.JSONEq(t, `{"model":"gemini-decision-2","answers":{"q0":{"type":"noul","noul":0.9,"confidence":0.9},"q1":{"type":"noul","noul":0,"confidence":1}},"usage":{"total_input_tokens":42,"total_output_tokens":0,"total_tokens":42}}`, w.Body.String())
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	require.Equal(t, llm.APIFormatGeminiDecisions.String(), client.Request.Query().OnlyX(ctx).Format)
	require.Equal(t, llm.APIFormatTypeSafeSystemOne.String(), client.RequestExecution.Query().OnlyX(ctx).Format)
	usage := client.UsageLog.Query().OnlyX(ctx)
	require.Equal(t, key.ID, usage.APIKeyID)
	require.EqualValues(t, 42, usage.TotalTokens)
}

func TestGeminiDecisionsGateway(t *testing.T) {
	const input = `{"model":"judge","input":"fact","questions":{"q0":{"type":"noul","instructions":"Is it true?"},"q1":{"type":"noul","instructions":"Is it new?"}},"extra":{"keep":true}}`
	const output = `{"model":"gemini-decision-2","answers":{"q0":{"noul":0.97},"q1":{"noul":0}},"usage":{"total_input_tokens":42,"total_output_tokens":0,"total_tokens":42,"total_cached_tokens":4},"extra":true}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/v1beta/decisions", r.URL.RequestURI())
		assert.Equal(t, []string{"synthetic-key"}, r.Header.Values("X-Goog-Api-Key"))
		assert.Empty(t, r.Header.Get("Authorization"))
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.JSONEq(t, strings.Replace(input, "judge", "gemini-decision-2", 1), string(body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, output)
	}))
	t.Cleanup(upstream.Close)
	client, openai, project := newResponsesIntegrationFixture(t, upstream.URL, func(c *ent.ChannelCreate) {
		c.SetType(channel.TypeGemini).SetSupportedModels([]string{"synthetic-model", "gemini-decision-2"}).
			SetSettings(&objects.ChannelSettings{ModelMappings: []objects.ModelMapping{{From: "judge", To: "gemini-decision-2"}}})
	})
	router, key := decisionsTestRouter(t, client, openai, project)
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	post := func(path, apiKey string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(input))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Goog-Api-Key", apiKey)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	require.Equal(t, http.StatusUnauthorized, post("/v1beta/decisions", "").Code)
	resp := post("/v1beta/decisions", key.Key)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	require.JSONEq(t, output, resp.Body.String())
	row := client.Request.Query().OnlyX(ctx)
	require.Equal(t, llm.APIFormatGeminiDecisions.String(), row.Format)
	usage := client.UsageLog.Query().OnlyX(ctx)
	require.Equal(t, row.ID, usage.RequestID)
	require.Equal(t, key.ID, usage.APIKeyID)
	require.Equal(t, project.ID, usage.ProjectID)
	require.EqualValues(t, 42, usage.PromptTokens)
	require.Zero(t, usage.CompletionTokens)
	require.EqualValues(t, 42, usage.TotalTokens)
	require.EqualValues(t, 4, usage.PromptCachedTokens)
	resp = post("/v1beta/decisions?key="+key.Key, "")
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
}
