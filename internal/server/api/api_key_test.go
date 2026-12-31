// 职责: 验证 API key 无需关联用户即可仅查询自身的累计和分时用量。
// 关联文件:
//   internal/server/api/api_key.go
//   internal/server/api/api_key_usage_query.go
//   internal/server/middleware/auth.go
//   internal/server/biz/api_key_usage.go
//   internal/server/biz/quota.go
// 注意事项:
//   测试必须保留无 user_id 的 key 和伪装其他 key 参数的隔离场景。

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/api"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
)

type usageTestEnv struct {
	router     http.Handler
	ownKey     *ent.APIKey
	otherKey   *ent.APIKey
	emptyKey   *ent.APIKey
	serviceKey *ent.APIKey
	seriesKey  *ent.APIKey
}

type usageTestResponse struct {
	RequestCount int64       `json:"request_count"`
	TotalTokens  int64       `json:"total_tokens"`
	TotalCost    json.Number `json:"total_cost"`
}

func setupAPIKeyUsageTest(t *testing.T) usageTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)

	client := enttest.NewEntClient(t, "sqlite3", "file:api_key_usage?mode=memory&_fk=1")
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	proj := client.Project.Create().
		SetName(fmt.Sprintf("usage-project-%d", time.Now().UnixNano())).
		SetStatus(project.StatusActive).
		SaveX(ctx)

	createKey := func(name string, keyType apikey.Type, status apikey.Status) *ent.APIKey {
		key, err := biz.GenerateAPIKey("ah")
		require.NoError(t, err)

		return client.APIKey.Create().
			SetName(name).
			SetKey(key).
			SetProjectID(proj.ID).
			SetType(keyType).
			SetStatus(status).
			SetScopes([]string{}).
			SaveX(ctx)
	}

	ownKey := createKey("own", apikey.TypeUser, apikey.StatusEnabled)
	otherKey := createKey("other", apikey.TypeUser, apikey.StatusEnabled)
	emptyKey := createKey("empty", apikey.TypePersonal, apikey.StatusEnabled)
	serviceKey := createKey("service", apikey.TypeServiceAccount, apikey.StatusEnabled)
	seriesKey := createKey("series", apikey.TypeUser, apikey.StatusEnabled)
	foreignSeriesKey := createKey("foreign-series", apikey.TypeUser, apikey.StatusEnabled)
	disabledKey := createKey("disabled", apikey.TypeUser, apikey.StatusDisabled)
	noAuthKey := createKey("noauth", apikey.TypeNoauth, apikey.StatusEnabled)

	for _, key := range []*ent.APIKey{ownKey, otherKey, emptyKey, serviceKey, seriesKey} {
		require.Zero(t, key.UserID, "the usage endpoint must not require a user association")
	}

	addUsage := func(key *ent.APIKey, totalTokens int64, totalCost float64, timestamps ...time.Time) {
		createdAt := time.Now().UTC()
		if len(timestamps) > 0 {
			createdAt = timestamps[0]
		}

		req := client.Request.Create().
			SetProjectID(proj.ID).
			SetAPIKeyID(key.ID).
			SetModelID("test-model").
			SetFormat("openai/chat_completions").
			SetStatus(request.StatusCompleted).
			SetRequestBody(objects.JSONRawMessage([]byte(`{}`))).
			SetCreatedAt(createdAt).
			SaveX(ctx)

		client.UsageLog.Create().
			SetRequestID(req.ID).
			SetAPIKeyID(key.ID).
			SetProjectID(proj.ID).
			SetChannelID(1).
			SetModelID("test-model").
			SetSource(usagelog.SourceAPI).
			SetFormat("openai/chat_completions").
			SetTotalTokens(totalTokens).
			SetTotalCost(totalCost).
			SetCreatedAt(createdAt).
			SaveX(ctx)
	}

	addUsage(ownKey, 100, 0.75)
	addUsage(ownKey, 200, 1.25)
	addUsage(otherKey, 5_000_000_000, 9.5)

	seriesBase := time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		at     time.Time
		tokens int64
		cost   float64
	}{
		{at: seriesBase.Add(15 * time.Minute), tokens: 25, cost: 0.25},
		{at: seriesBase.Add(30 * time.Minute), tokens: 100, cost: 1},
		{at: seriesBase.Add(45 * time.Minute), tokens: 50, cost: 0.5},
		{at: seriesBase.Add(90 * time.Minute), tokens: 200, cost: 1},
		{at: seriesBase.Add(3 * time.Hour), tokens: 300, cost: 2},
		{at: seriesBase.Add(190 * time.Minute), tokens: 900, cost: 9},
		{at: seriesBase.Add(24 * time.Hour), tokens: 125, cost: 1.25},
		{at: seriesBase.Add(28 * time.Hour), tokens: 400, cost: 4},
		{at: seriesBase.Add(48 * time.Hour), tokens: 900, cost: 9},
	} {
		addUsage(seriesKey, row.tokens, row.cost, row.at)
	}
	addUsage(foreignSeriesKey, 50_000, 999, seriesBase.Add(30*time.Minute))

	// Preserve the existing quota-ledger behavior: legacy usage rows without an
	// API-key association are not inferred through their related request.
	legacyReq := client.Request.Create().
		SetProjectID(proj.ID).
		SetAPIKeyID(ownKey.ID).
		SetModelID("test-model").
		SetFormat("openai/chat_completions").
		SetStatus(request.StatusCompleted).
		SetRequestBody(objects.JSONRawMessage([]byte(`{}`))).
		SaveX(ctx)
	client.UsageLog.Create().
		SetRequestID(legacyReq.ID).
		SetProjectID(proj.ID).
		SetChannelID(1).
		SetModelID("test-model").
		SetSource(usagelog.SourceAPI).
		SetFormat("openai/chat_completions").
		SetTotalTokens(9000).
		SetTotalCost(100).
		SaveX(ctx)

	cacheCfg := xcache.Config{Mode: xcache.ModeMemory}
	projectSvc := &biz.ProjectService{
		ProjectCache: xcache.NewFromConfig[xcache.Entry[ent.Project]](cacheCfg),
	}
	apiKeySvc := biz.NewAPIKeyService(biz.APIKeyServiceParams{
		CacheConfig:    cacheCfg,
		Ent:            client,
		ProjectService: projectSvc,
		KeyPrefix:      "ah",
	})
	t.Cleanup(apiKeySvc.Stop)

	systemSvc := biz.NewSystemService(biz.SystemServiceParams{Ent: client})
	quotaSvc := biz.NewQuotaService(client, systemSvc)
	authSvc := biz.NewAuthService(biz.AuthServiceParams{
		SystemService: systemSvc,
		APIKeyService: apiKeySvc,
		Ent:           client,
		AllowNoAuth:   true,
	})
	handlers := api.NewAPIKeyHandlers(api.APIKeyHandlersParams{
		APIKeyService: apiKeySvc,
		QuotaService:  quotaSvc,
	})

	router := gin.New()
	router.Use(middleware.WithEntClient(client))
	router.GET(
		"/v1/usage",
		middleware.WithStrictAPIKeyConfig(authSvc, &middleware.APIKeyConfig{
			Headers:       []string{"Authorization"},
			RequireBearer: true,
		}),
		handlers.Usage,
	)

	env := usageTestEnv{
		router: router, ownKey: ownKey, otherKey: otherKey, emptyKey: emptyKey, serviceKey: serviceKey, seriesKey: seriesKey,
	}

	t.Run("missing bearer is rejected even when no-auth mode is enabled", func(t *testing.T) {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/usage", nil))
		require.Equal(t, http.StatusUnauthorized, response.Code)
	})

	for _, tt := range []struct {
		name   string
		header string
		value  string
	}{
		{name: "raw authorization credential", header: "Authorization", value: ownKey.Key},
		{name: "malformed Bearer credential", header: "Authorization", value: "Bearer"},
		{name: "alternate API key header", header: "X-API-Key", value: ownKey.Key},
	} {
		t.Run(tt.name+" is rejected", func(t *testing.T) {
			response := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/v1/usage", nil)
			req.Header.Set(tt.header, tt.value)
			router.ServeHTTP(response, req)
			require.Equal(t, http.StatusUnauthorized, response.Code)
		})
	}

	for name, key := range map[string]*ent.APIKey{
		"invalid bearer":  {ID: -1, Key: "not-a-real-key"},
		"disabled key":    disabledKey,
		"reserved noauth": noAuthKey,
	} {
		t.Run(name+" is rejected", func(t *testing.T) {
			response := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/v1/usage", nil)
			req.Header.Set("Authorization", "Bearer "+key.Key)
			router.ServeHTTP(response, req)
			require.Equal(t, http.StatusUnauthorized, response.Code)
		})
	}

	return env
}

func TestAPIKeyUsageReturnsOnlyAuthenticatedKeyUsage(t *testing.T) {
	env := setupAPIKeyUsageTest(t)

	tests := []struct {
		name          string
		key           *ent.APIKey
		query         string
		wantRequests  int64
		wantTokens    int64
		wantTotalCost string
	}{
		{
			name:          "userless key gets its aggregate",
			key:           env.ownKey,
			wantRequests:  2,
			wantTokens:    300,
			wantTotalCost: "2",
		},
		{
			name:          "selectors cannot substitute another key",
			key:           env.ownKey,
			query:         "?api_key_id=" + strconv.Itoa(env.otherKey.ID) + "&key=ignored",
			wantRequests:  2,
			wantTokens:    300,
			wantTotalCost: "2",
		},
		{
			name:          "another key gets only its aggregate",
			key:           env.otherKey,
			wantRequests:  1,
			wantTokens:    5_000_000_000,
			wantTotalCost: "9.5",
		},
		{
			name:          "personal key without logs gets zero values",
			key:           env.emptyKey,
			wantRequests:  0,
			wantTokens:    0,
			wantTotalCost: "0",
		},
		{
			name:          "service account key without scopes is supported",
			key:           env.serviceKey,
			wantRequests:  0,
			wantTokens:    0,
			wantTotalCost: "0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/v1/usage"+tt.query, nil)
			req.Header.Set("Authorization", "Bearer "+tt.key.Key)
			env.router.ServeHTTP(response, req)

			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			require.Equal(t, "no-store", response.Header().Get("Cache-Control"))

			var fields map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &fields))
			require.Len(t, fields, 3)
			require.Contains(t, fields, "request_count")
			require.Contains(t, fields, "total_tokens")
			require.Contains(t, fields, "total_cost")
			require.NotEmpty(t, fields["total_cost"])
			require.NotEqual(t, byte('"'), fields["total_cost"][0], "total_cost must be a JSON number")

			var got usageTestResponse
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &got))
			require.Equal(t, tt.wantRequests, got.RequestCount)
			require.Equal(t, tt.wantTokens, got.TotalTokens)
			require.Equal(t, tt.wantTotalCost, got.TotalCost.String())
			require.NotContains(t, response.Body.String(), tt.key.Key)
		})
	}
}

func TestCurrentAPIKeyUsageRejectsMismatchedIdentity(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:api_key_usage_identity?mode=memory&_fk=1")
	t.Cleanup(func() { _ = client.Close() })

	service := biz.NewQuotaService(client, biz.NewSystemService(biz.SystemServiceParams{Ent: client}))
	keyID, otherKeyID, userID, invalidKeyID := 1, 2, 3, 0
	key := &ent.APIKey{ID: keyID}

	tests := []struct {
		name      string
		principal *authz.Principal
		withKey   bool
	}{
		{name: "missing principal", withKey: true},
		{
			name:      "mismatched key ID",
			principal: &authz.Principal{Type: authz.PrincipalTypeAPIKey, APIKeyID: &otherKeyID},
			withKey:   true,
		},
		{
			name:      "missing key entity",
			principal: &authz.Principal{Type: authz.PrincipalTypeAPIKey, APIKeyID: &keyID},
		},
		{
			name:      "user principal",
			principal: &authz.Principal{Type: authz.PrincipalTypeUser, UserID: &userID},
			withKey:   true,
		},
		{
			name:      "missing principal key ID",
			principal: &authz.Principal{Type: authz.PrincipalTypeAPIKey},
			withKey:   true,
		},
		{
			name:      "nonpositive key ID",
			principal: &authz.Principal{Type: authz.PrincipalTypeAPIKey, APIKeyID: &invalidKeyID},
			withKey:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := ent.NewContext(context.Background(), client)
			if tt.withKey {
				ctx = contexts.WithAPIKey(ctx, key)
			}
			if tt.principal != nil {
				var err error
				ctx, err = authz.WithPrincipal(ctx, *tt.principal)
				require.NoError(t, err)
			}

			_, allTimeErr := service.CurrentAPIKeyUsage(ctx)
			start := time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)
			end := start.Add(time.Hour)
			window := biz.QuotaWindow{Start: &start, End: &end}
			_, rangeErr := service.CurrentAPIKeyUsageInWindow(ctx, window)
			_, seriesErr := service.CurrentAPIKeyUsageSeries(ctx, window, biz.APIKeyUsageBucketHour)

			for method, err := range map[string]error{
				"all-time": allTimeErr,
				"range":    rangeErr,
				"series":   seriesErr,
			} {
				require.ErrorIs(t, err, biz.ErrCurrentAPIKeyRequired, method)
			}
		})
	}
}
