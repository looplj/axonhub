// 职责: 验证 VercelQuotaChecker 对 Standard Key、Token Pass-scoped Key、无 Pass Key、窗口边界、回退语义、429 限流降级与密钥脱敏的处理。
// 关联文件:
//   internal/server/biz/provider_quota/vercel_checker.go
//   internal/server/biz/provider_quota/vercel_identity.go
//   internal/server/biz/provider_quota/vercel_catalog.go
//   internal/server/biz/provider_quota/vercel_token_pass.go
//   internal/server/biz/provider_quota/vercel_cache.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package provider_quota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestVercelQuotaChecker_SupportsChannel(t *testing.T) {
	checker := NewVercelQuotaChecker(httpclient.NewHttpClient())
	require.False(t, checker.SupportsChannel(nil))
	require.True(t, checker.SupportsChannel(&ent.Channel{Type: channel.TypeVercel}))
	require.False(t, checker.SupportsChannel(&ent.Channel{Type: channel.TypeOpenai}))
}

func TestVercelQuotaChecker_StandardAndScopedTokenPassScenarios(t *testing.T) {
	fixedNow := time.Date(2099, 1, 1, 1, 0, 0, 0, time.UTC)

	t.Run("standard key active Token Pass + AI Gateway Credits", func(t *testing.T) {
		hc := httpclient.NewHttpClientWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "Bearer vck_secret_std_1234", req.Header.Get("Authorization"))
			switch req.URL.String() {
			case "https://ai-gateway.vercel.sh/v1/credits":
				return jsonHTTPResponse(http.StatusOK, `{
					"balance": "4.95",
					"total_used": "0.30",
					"token_pass": {
						"granted": "5",
						"remaining": "3.75",
						"resets_at": "2099-02-01T00:00:00.000Z",
						"window": {
							"limit": "1",
							"used": "0.25",
							"started_at": "2099-01-01T00:00:00.000Z",
							"resets_at": "2099-01-01T05:00:00.000Z"
						}
					}
				}`), nil
			case "https://ai-gateway.vercel.sh/coding-agent/v1/models":
				return jsonHTTPResponse(http.StatusOK, `{"data":[
					{"id":"zai/glm-5.3","token_pass":true},
					{"id":"openai/gpt-5.4","token_pass":false}
				]}`), nil
			case "https://ai-gateway.vercel.sh/v1/models?include_availability":
				return jsonHTTPResponse(http.StatusOK, `{
					"request_context_availability":{"http":{"status":"available"}},
					"data":[
						{"id":"zai/glm-5.3","token_pass":true,"model_eligibility":{"status":"eligible"}},
						{"id":"openai/gpt-5.4","model_eligibility":{"status":"eligible"}}
					]
				}`), nil
			case "https://api.vercel.com/v1/user":
				return jsonHTTPResponse(http.StatusOK, `{"user":{"uid":"usr_secret_123","email":"secret@example.com","username":"secretuser","defaultTeamId":"team_secret_abc","softBlock":null,"limited":true}}`), nil
			case "https://api.vercel.com/v9/projects?limit=1&teamId=team_secret_abc":
				return jsonHTTPResponse(http.StatusOK, `{"projects":[],"pagination":{"count":0}}`), nil
			default:
				t.Fatalf("unexpected URL %s", req.URL.String())
				return nil, nil
			}
		})})

		checker := NewVercelQuotaChecker(hc)
		checker.now = func() time.Time { return fixedNow }

		quota, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:            channel.TypeVercel,
			BaseURL:         "https://ai-gateway.vercel.sh/v1",
			SupportedModels: []string{"zai/glm-5.3", "openai/gpt-5.4"},
			Credentials:     objects.ChannelCredentials{APIKey: "vck_secret_std_1234"},
		})
		require.NoError(t, err)
		require.Equal(t, "available", quota.Status)
		require.True(t, quota.Ready)
		require.Len(t, quota.Balances, 1)
		require.InDelta(t, 4.95, quota.Balances[0].Total, 1e-6)
		require.Len(t, quota.Limits, 2)
		require.Equal(t, QuotaWindow5h, quota.Limits[0].Window)
		require.InDelta(t, 0.25, quota.Limits[0].UsageRatio, 1e-6)
		require.InDelta(t, 0.25, *quota.Limits[0].PeriodCost, 1e-6)
		require.InDelta(t, 1.0, *quota.Limits[0].PeriodQuota, 1e-6)
		require.Equal(t, QuotaWindowMonthly, quota.Limits[1].Window)
		require.InDelta(t, 0.25, quota.Limits[1].UsageRatio, 1e-6)
		require.InDelta(t, 1.25, *quota.Limits[1].PeriodCost, 1e-6)
		require.InDelta(t, 5.0, *quota.Limits[1].PeriodQuota, 1e-6)

		require.Equal(t, string(vercelKeyScopeStandard), quota.RawData["key_scope"])
		require.Equal(t, string(vercelModelScopeMixed), quota.RawData["model_scope"])
		tpMap, ok := quota.RawData["token_pass"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, vercelTierTokenPass, tpMap["tier"])
		require.Equal(t, vercelBudgetGroup("team_secret_abc"), quota.RawData["budget_group"])
		serialized, err := json.Marshal(quota.RawData)
		require.NoError(t, err)
		require.NotContains(t, string(serialized), "vck_secret_std_1234")
		require.NotContains(t, string(serialized), "secret@example.com")
		require.NotContains(t, string(serialized), "secretuser")
		require.NotContains(t, string(serialized), "usr_secret_123")
		require.NotContains(t, string(serialized), "team_secret_abc")
	})

	t.Run("standard key with exhausted 5h window downgrades to warning when AI Gateway Credits > 0", func(t *testing.T) {
		hc := httpclient.NewHttpClientWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/v1/credits":
				return jsonHTTPResponse(http.StatusOK, `{
					"balance": "4.50",
					"token_pass": {
						"granted": "5",
						"remaining": "3.99",
						"resets_at": "2099-02-01T00:00:00.000Z",
						"window": {
							"limit": "1",
							"used": "1.00000004",
							"started_at": "2099-01-01T00:00:00.000Z",
							"resets_at": "2099-01-01T05:00:00.000Z"
						}
					}
				}`), nil
			case "/coding-agent/v1/models":
				return jsonHTTPResponse(http.StatusOK, `{"data":[{"id":"zai/glm-5.3","token_pass":true},{"id":"openai/gpt-5.4","token_pass":false}]}`), nil
			case "/v1/models":
				return jsonHTTPResponse(http.StatusOK, `{"request_context_availability":{"http":{"status":"available"}},"data":[{"id":"openai/gpt-5.4","model_eligibility":{"status":"eligible"}}]}`), nil
			case "/v1/user":
				return jsonHTTPResponse(http.StatusOK, `{"user":{"uid":"usr_1","defaultTeamId":"team_1","softBlock":null}}`), nil
			case "/v9/projects":
				return jsonHTTPResponse(http.StatusOK, `{"projects":[]}`), nil
			default:
				t.Fatalf("unexpected path %s", req.URL.Path)
				return nil, nil
			}
		})})

		checker := NewVercelQuotaChecker(hc)
		checker.now = func() time.Time { return fixedNow }

		quota, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:            channel.TypeVercel,
			SupportedModels: []string{"zai/glm-5.3"},
			Credentials:     objects.ChannelCredentials{APIKey: "vck_std_fallback"},
		})
		require.NoError(t, err)
		require.Equal(t, "warning", quota.Status)
		require.True(t, quota.Ready)
		require.Equal(t, "mixed_pool_pass_exhausted", quota.RawData["status_basis"])
		require.InDelta(t, vercelCreditsFallbackUsageCap, quota.Limits[0].UsageRatio, 1e-6)

		state, _ := EvaluateQuotaRouting(quota.Limits, quota.Status, QuotaLimitTypeToken, fixedNow)
		require.NotEqual(t, RoutingExhausted, state)
	})

	t.Run("Token Pass-scoped key does NOT fall back to credits when 5h window is exhausted and survives 429 on include_availability", func(t *testing.T) {
		hc := httpclient.NewHttpClientWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.String() {
			case "https://ai-gateway.vercel.sh/v1/credits":
				return jsonHTTPResponse(http.StatusOK, `{
					"balance": "5.00",
					"token_pass": {
						"granted": "5",
						"remaining": "4.00",
						"resets_at": "2099-02-01T00:00:00.000Z",
						"window": {
							"limit": "1",
							"used": "1.00",
							"started_at": "2099-01-01T00:00:00.000Z",
							"resets_at": "2099-01-01T05:00:00.000Z"
						}
					}
				}`), nil
			case "https://ai-gateway.vercel.sh/coding-agent/v1/models":
				return jsonHTTPResponse(http.StatusOK, `{"data":[
					{"id":"zai/glm-5.3","token_pass":true},
					{"id":"deepseek/deepseek-v4.1-flash","token_pass":true}
				]}`), nil
			case "https://ai-gateway.vercel.sh/v1/models?include_availability":
				return jsonHTTPResponse(http.StatusTooManyRequests, `{"error":{"message":"rate limited"}}`), nil
			case "https://api.vercel.com/v1/user":
				return jsonHTTPResponse(http.StatusOK, `{"user":{"uid":"usr_scoped","defaultTeamId":"team_scoped","softBlock":null}}`), nil
			case "https://api.vercel.com/v9/projects?limit=1&teamId=team_scoped":
				return jsonHTTPResponse(http.StatusOK, `{"projects":[]}`), nil
			default:
				t.Fatalf("unexpected URL %s", req.URL.String())
				return nil, nil
			}
		})})

		checker := NewVercelQuotaChecker(hc)
		checker.now = func() time.Time { return fixedNow }

		quota, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			BaseURL:     "https://ai-gateway.vercel.sh",
			Credentials: objects.ChannelCredentials{APIKey: "vck_scoped_only"},
		})
		require.NoError(t, err)
		require.Equal(t, "exhausted", quota.Status)
		require.False(t, quota.Ready)
		require.Equal(t, string(vercelKeyScopeTokenPassOnly), quota.RawData["key_scope"])
		require.Equal(t, "rate_limited", quota.RawData["availability_fetch"])
		require.Empty(t, quota.Balances)
	})

	t.Run("monthly exhaustion suppresses 5h window; inactive window and null remaining follow fx contract", func(t *testing.T) {
		// 1. Monthly exhausted -> only monthly limit emitted
		qMonthlyZero, err := buildVercelAccountQuota(
			vercelCreditsWire{
				Balance:   json.RawMessage(`"0"`),
				TokenPass: json.RawMessage(`{"granted":"5","remaining":"0","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0","started_at":null,"resets_at":null}}`),
			},
			vercelCatalogInspection{keyScope: vercelKeyScopeTokenPassOnly},
			vercelOwnershipInspection{},
			nil,
			fixedNow,
		)
		require.NoError(t, err)
		require.Equal(t, "exhausted", qMonthlyZero.Status)
		require.Len(t, qMonthlyZero.Limits, 1)
		require.Equal(t, QuotaWindowMonthly, qMonthlyZero.Limits[0].Window)

		// 2. Inactive 5h window (resets_at == null, used == "0") -> 0% available
		qInactiveWin, err := buildVercelAccountQuota(
			vercelCreditsWire{
				Balance:   json.RawMessage(`"0"`),
				TokenPass: json.RawMessage(`{"granted":"5","remaining":"5","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0","started_at":null,"resets_at":null}}`),
			},
			vercelCatalogInspection{keyScope: vercelKeyScopeTokenPassOnly},
			vercelOwnershipInspection{},
			nil,
			fixedNow,
		)
		require.NoError(t, err)
		require.Equal(t, "available", qInactiveWin.Status)
		require.Len(t, qInactiveWin.Limits, 2)
		require.Equal(t, QuotaWindow5h, qInactiveWin.Limits[0].Window)
		require.Zero(t, qInactiveWin.Limits[0].UsageRatio)
		require.Nil(t, qInactiveWin.Limits[0].NextResetAt)

		// 3. Null remaining -> unknown (never treated as 0, even when 5h window is active/readable)
		qNullRem, err := buildVercelAccountQuota(
			vercelCreditsWire{
				Balance:   json.RawMessage(`"0"`),
				TokenPass: json.RawMessage(`{"granted":"20","remaining":null,"resets_at":"2099-02-01T00:00:00Z","window":null}`),
			},
			vercelCatalogInspection{keyScope: vercelKeyScopeTokenPassOnly},
			vercelOwnershipInspection{},
			nil,
			fixedNow,
		)
		require.NoError(t, err)
		require.Equal(t, "unknown", qNullRem.Status)
		require.False(t, qNullRem.Ready)
		plusMap, ok := qNullRem.RawData["token_pass"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, vercelTierTokenPassPlus, plusMap["tier"])

		qNullMonthlyWithActive5h, err := buildVercelAccountQuota(
			vercelCreditsWire{
				Balance:   json.RawMessage(`"0"`),
				TokenPass: json.RawMessage(`{"granted":"5","remaining":null,"resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0.25","started_at":"2099-01-01T00:00:00Z","resets_at":"2099-01-01T05:00:00Z"}}`),
			},
			vercelCatalogInspection{keyScope: vercelKeyScopeTokenPassOnly},
			vercelOwnershipInspection{},
			nil,
			fixedNow,
		)
		require.NoError(t, err)
		require.Equal(t, "unknown", qNullMonthlyWithActive5h.Status)
		require.False(t, qNullMonthlyWithActive5h.Ready)
		require.Empty(t, qNullMonthlyWithActive5h.Limits)

		// 4. Inactive 5h window with null used and null started_at stays available/inactive, while active started_at without resets_at is not misclassified as inactive
		qInactiveNullUsed, err := buildVercelAccountQuota(
			vercelCreditsWire{
				Balance:   json.RawMessage(`"0"`),
				TokenPass: json.RawMessage(`{"granted":"5","remaining":"5","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":null,"started_at":null,"resets_at":null}}`),
			},
			vercelCatalogInspection{keyScope: vercelKeyScopeTokenPassOnly},
			vercelOwnershipInspection{},
			nil,
			fixedNow,
		)
		require.NoError(t, err)
		require.Equal(t, "available", qInactiveNullUsed.Status)
		require.Len(t, qInactiveNullUsed.Limits, 2)

		// 5. Unknown key scope must NOT optimistically fall back to AI Gateway Credits when Token Pass is exhausted
		qUnknownScopeExhausted, err := buildVercelAccountQuota(
			vercelCreditsWire{
				Balance:   json.RawMessage(`"10"`),
				TokenPass: json.RawMessage(`{"granted":"5","remaining":"0","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"1","started_at":"2099-01-01T00:00:00Z","resets_at":"2099-01-01T05:00:00Z"}}`),
			},
			vercelCatalogInspection{keyScope: vercelKeyScopeUnknown},
			vercelOwnershipInspection{},
			nil,
			fixedNow,
		)
		require.NoError(t, err)
		require.Equal(t, "exhausted", qUnknownScopeExhausted.Status)
		require.False(t, qUnknownScopeExhausted.Ready)
		require.Empty(t, qUnknownScopeExhausted.Balances)
	})

	t.Run("multi-key pool aggregates healthy Pass key with exhausted unverified key", func(t *testing.T) {
		hc := httpclient.NewHttpClientWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			isHealthy := req.Header.Get("Authorization") == "Bearer vck_healthy_key"
			switch req.URL.Path {
			case "/v1/credits":
				if isHealthy {
					return jsonHTTPResponse(http.StatusOK, `{"balance":"5","token_pass":{"granted":"5","remaining":"4.5","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0.5","started_at":"2099-01-01T00:00:00Z","resets_at":"2099-01-01T05:00:00Z"}}}`), nil
				}
				return jsonHTTPResponse(http.StatusOK, `{"balance":"0","token_pass":null}`), nil
			case "/coding-agent/v1/models":
				return jsonHTTPResponse(http.StatusOK, `{"data":[{"id":"zai/glm-5.3","token_pass":true},{"id":"openai/gpt-5.4","token_pass":false}]}`), nil
			case "/v1/models":
				if isHealthy {
					return jsonHTTPResponse(http.StatusOK, `{"request_context_availability":{"http":{"status":"available"}},"data":[]}`), nil
				}
				return jsonHTTPResponse(http.StatusOK, `{"request_context_availability":{"http":{"status":"unavailable","reason":"customer_verification_required"}},"data":[]}`), nil
			case "/v1/user":
				if isHealthy {
					return jsonHTTPResponse(http.StatusOK, `{"user":{"uid":"usr_a","defaultTeamId":"team_a","softBlock":null}}`), nil
				}
				return jsonHTTPResponse(http.StatusOK, `{"user":{"uid":"usr_b","defaultTeamId":"team_b","softBlock":null}}`), nil
			case "/v9/projects":
				return jsonHTTPResponse(http.StatusOK, `{"projects":[]}`), nil
			default:
				t.Fatalf("unexpected path %s", req.URL.Path)
				return nil, nil
			}
		})})

		checker := NewVercelQuotaChecker(hc)
		checker.now = func() time.Time { return fixedNow }

		quota, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			BaseURL:     "wss://ai-gateway.vercel.sh/v1",
			Credentials: objects.ChannelCredentials{APIKeys: []string{"vck_healthy_key", "vck_unverified_key"}},
		})
		require.NoError(t, err)
		require.Equal(t, "available", quota.Status)
		require.True(t, quota.Ready)
		require.Len(t, quota.APIKeyQuotas, 2)
		require.Equal(t, "available", quota.APIKeyQuotas[0].Data.Status)
		require.Equal(t, "exhausted", quota.APIKeyQuotas[1].Data.Status)
		require.Equal(t, "customer_verification_required", quota.APIKeyQuotas[1].Data.RawData["availability_reason"])
		require.NotEqual(t, quota.APIKeyQuotas[0].Data.RawData["budget_group"], quota.APIKeyQuotas[1].Data.RawData["budget_group"])
	})

	t.Run("team ownership deduplication, cross-team 403 isolation, custom BaseURL isolation, OIDC JWT, and softBlock", func(t *testing.T) {
		var projectsCalls atomic.Int32
		hc := httpclient.NewHttpClientWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			auth := req.Header.Get("Authorization")
			if req.URL.Host == "custom-gateway.internal" {
				switch req.URL.Path {
				case "/v1/credits":
					return jsonHTTPResponse(http.StatusOK, `{"balance":"10","token_pass":null}`), nil
				default:
					return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
				}
			}
			if req.URL.Host == "api.vercel.com" {
				if strings.HasPrefix(auth, "Bearer eyJ") {
					t.Fatalf("OIDC JWT must decode owner_id locally without hitting api.vercel.com")
				}
				switch req.URL.Path {
				case "/v1/user":
					if auth == "Bearer vck_cross_team_pro" {
						return jsonHTTPResponse(http.StatusOK, `{"user":{"uid":"usr_same","defaultTeamId":"team_hobby_1","softBlock":{"reason":"FAIR_USE_LIMITS_EXCEEDED"}}}`), nil
					}
					if auth == "Bearer vck_soft_blocked_team" {
						return jsonHTTPResponse(http.StatusOK, `{"user":{"uid":"usr_blocked","defaultTeamId":"team_blocked_1","softBlock":{"reason":"UNPAID_INVOICE"}}}`), nil
					}
					return jsonHTTPResponse(http.StatusOK, `{"user":{"uid":"usr_same","defaultTeamId":"team_hobby_1","softBlock":null}}`), nil
				case "/v9/projects":
					projectsCalls.Add(1)
					if auth == "Bearer vck_cross_team_pro" {
						return jsonHTTPResponse(http.StatusForbidden, `{"error":{"code":"forbidden","message":"Not authorized"}}`), nil
					}
					return jsonHTTPResponse(http.StatusOK, `{"projects":[]}`), nil
				default:
					t.Fatalf("unexpected api.vercel.com path %s", req.URL.Path)
				}
			}
			switch req.URL.Path {
			case "/v1/credits":
				return jsonHTTPResponse(http.StatusOK, `{"balance":"4.99","token_pass":{"granted":"5","remaining":"4.90","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0.10","started_at":"2099-01-01T00:00:00Z","resets_at":"2099-01-01T05:00:00Z"}}}`), nil
			case "/coding-agent/v1/models":
				return jsonHTTPResponse(http.StatusOK, `{"data":[{"id":"zai/glm-5.3","token_pass":true},{"id":"openai/gpt-5.4","token_pass":false}]}`), nil
			case "/v1/models":
				return jsonHTTPResponse(http.StatusOK, `{"request_context_availability":{"http":{"status":"available"}},"data":[]}`), nil
			default:
				t.Fatalf("unexpected path %s", req.URL.Path)
			}
			return nil, nil
		})})

		checker := NewVercelQuotaChecker(hc)
		checker.now = func() time.Time { return fixedNow }

		// Valid OIDC JWT format: header={"alg":"RS256"}, payload={"iss":"https://oidc.vercel.com/my-team","owner_id":"team_hobby_1"}
		oidcJWT := "eyJhbGciOiJSUzI1NiJ9.eyJpc3MiOiJodHRwczovL29pZGMudmVyY2VsLmNvbS9teS10ZWFtIiwib3duZXJfaWQiOiJ0ZWFtX2hvYmJ5XzEifQ.sig"

		ch := &ent.Channel{
			Type:    channel.TypeVercel,
			BaseURL: "https://ai-gateway.vercel.sh/v1",
			Credentials: objects.ChannelCredentials{
				APIKeys: []string{"vck_same_team_1", "vck_same_team_2", "vck_cross_team_pro", oidcJWT, "vck_soft_blocked_team"},
			},
		}

		q1, err := checker.CheckQuota(context.Background(), ch)
		require.NoError(t, err)
		require.Len(t, q1.APIKeyQuotas, 5)

		expectedGroup := vercelBudgetGroup("team_hobby_1")
		require.Equal(t, expectedGroup, q1.APIKeyQuotas[0].Data.RawData["budget_group"])
		require.Equal(t, expectedGroup, q1.APIKeyQuotas[1].Data.RawData["budget_group"])
		require.Nil(t, q1.APIKeyQuotas[2].Data.RawData["budget_group"], "cross-team 403 key must not merge into defaultTeamId")
		require.Nil(t, q1.APIKeyQuotas[2].Data.RawData["soft_blocked"], "personal Hobby fair-use softBlock must not disable isolated cross-team Pro key")
		require.Equal(t, "available", q1.APIKeyQuotas[2].Data.Status)
		require.Equal(t, expectedGroup, q1.APIKeyQuotas[3].Data.RawData["budget_group"], "OIDC JWT must share team budget_group")
		require.Equal(t, true, q1.APIKeyQuotas[4].Data.RawData["soft_blocked"])
		require.Equal(t, "UNPAID_INVOICE", q1.APIKeyQuotas[4].Data.RawData["soft_block_reason"])
		require.Equal(t, "exhausted", q1.APIKeyQuotas[4].Data.Status, "authorized soft-blocked team key must be marked exhausted")
		require.False(t, q1.APIKeyQuotas[4].Data.Ready)
		require.Equal(t, int32(4), projectsCalls.Load(), "/v9/projects called once per vck key")

		// Second poll reuses cached team verification without re-calling /v9/projects
		_, err = checker.CheckQuota(context.Background(), ch)
		require.NoError(t, err)
		require.Equal(t, int32(4), projectsCalls.Load(), "/v9/projects result must be cached across polls")

		// Custom proxy BaseURL must never contact api.vercel.com nor generate OIDC budget_group
		qProxy, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			BaseURL:     "https://custom-gateway.internal/v1",
			Credentials: objects.ChannelCredentials{APIKeys: []string{"proxy_secret_key", oidcJWT}},
		})
		require.NoError(t, err)
		require.Equal(t, "available", qProxy.Status)
		require.Nil(t, qProxy.APIKeyQuotas[0].Data.RawData["budget_group"])
		require.Nil(t, qProxy.APIKeyQuotas[1].Data.RawData["budget_group"])

		// Schemeless or plaintext official BaseURLs must fail closed before sending any request
		_, err = checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			BaseURL:     "my-private-proxy.internal/v1",
			Credentials: objects.ChannelCredentials{APIKey: "proxy_secret_key"},
		})
		require.ErrorContains(t, err, "scheme and host are required")

		_, err = checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			BaseURL:     "http://ai-gateway.vercel.sh/v1",
			Credentials: objects.ChannelCredentials{APIKey: "vck_secret"},
		})
		require.ErrorContains(t, err, "HTTPS")
	})

	t.Run("same-team second key inherits unavailable status across 60s 429 rate limit", func(t *testing.T) {
		var availCalls atomic.Int32
		hc := httpclient.NewHttpClientWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "api.vercel.com" {
				switch req.URL.Path {
				case "/v1/user":
					return jsonHTTPResponse(http.StatusOK, `{"user":{"uid":"u1","defaultTeamId":"team_unverified","softBlock":null}}`), nil
				case "/v9/projects":
					return jsonHTTPResponse(http.StatusOK, `{"projects":[]}`), nil
				}
			}
			switch req.URL.Path {
			case "/v1/credits":
				return jsonHTTPResponse(http.StatusOK, `{"balance":"2.00","token_pass":null}`), nil
			case "/coding-agent/v1/models":
				return jsonHTTPResponse(http.StatusOK, `{"data":[{"id":"openai/gpt-5.4","token_pass":false}]}`), nil
			case "/v1/models":
				if availCalls.Add(1) == 1 {
					return jsonHTTPResponse(http.StatusOK, `{"request_context_availability":{"http":{"status":"unavailable","reason":"payment_method_required"}},"data":[]}`), nil
				}
				return jsonHTTPResponse(http.StatusTooManyRequests, `{"error":{"message":"rate limited"}}`), nil
			default:
				t.Fatalf("unexpected URL %s", req.URL.String())
				return nil, nil
			}
		})})

		checker := NewVercelQuotaChecker(hc)
		checker.now = func() time.Time { return fixedNow }

		q, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			Credentials: objects.ChannelCredentials{APIKeys: []string{"vck_team_k1", "vck_team_k2"}},
		})
		require.NoError(t, err)
		require.Equal(t, "exhausted", q.Status)
		require.Equal(t, "exhausted", q.APIKeyQuotas[0].Data.Status)
		require.Equal(t, "exhausted", q.APIKeyQuotas[1].Data.Status, "second key in same team must inherit unavailable status on 429")
		require.Equal(t, "payment_method_required", q.APIKeyQuotas[1].Data.RawData["availability_reason"])
	})

	t.Run("fresher team availability cache overrides stale per-key cache on 429 and transient /v9/projects never misapplies Hobby softBlock", func(t *testing.T) {
		currentTime := fixedNow
		var teamAvailable atomic.Bool
		teamAvailable.Store(true)
		var defaultTeam atomic.Value
		defaultTeam.Store("team_alpha")
		var failProjects atomic.Bool

		hc := httpclient.NewHttpClientWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
			if req.URL.Host == "api.vercel.com" {
				switch req.URL.Path {
				case "/v1/user":
					if key == "vck_transient_pro" {
						return jsonHTTPResponse(http.StatusOK, `{"user":{"uid":"u_transient","defaultTeamId":"team_hobby","softBlock":{"reason":"FAIR_USE_LIMITS_EXCEEDED"}}}`), nil
					}
					return jsonHTTPResponse(http.StatusOK, `{"user":{"uid":"u_team","defaultTeamId":"`+defaultTeam.Load().(string)+`","softBlock":null}}`), nil
				case "/v9/projects":
					if key == "vck_transient_pro" || failProjects.Load() {
						return jsonHTTPResponse(http.StatusServiceUnavailable, `{"error":{"message":"transient outage"}}`), nil
					}
					if req.URL.Query().Get("teamId") == "team_beta_403" {
						return jsonHTTPResponse(http.StatusForbidden, `{"error":{"code":"forbidden"}}`), nil
					}
					return jsonHTTPResponse(http.StatusOK, `{"projects":[]}`), nil
				}
			}
			switch req.URL.Path {
			case "/v1/credits":
				return jsonHTTPResponse(http.StatusOK, `{"balance":"5.00","token_pass":null}`), nil
			case "/coding-agent/v1/models":
				return jsonHTTPResponse(http.StatusOK, `{"data":[{"id":"openai/gpt-5.4","token_pass":false}]}`), nil
			case "/v1/models":
				// Key #2 succeeds alone at t=0, then always hits 429 after Key #1 polls at t=2m.
				if key == "vck_k2" && !currentTime.Equal(fixedNow) {
					return jsonHTTPResponse(http.StatusTooManyRequests, `{"error":{"message":"rate limited"}}`), nil
				}
				if teamAvailable.Load() {
					return jsonHTTPResponse(http.StatusOK, `{"request_context_availability":{"http":{"status":"available"}},"data":[{"id":"openai/gpt-5.4"}]}`), nil
				}
				return jsonHTTPResponse(http.StatusOK, `{"request_context_availability":{"http":{"status":"unavailable","reason":"payment_method_required"}},"data":[]}`), nil
			default:
				t.Fatalf("unexpected URL %s", req.URL.String())
				return nil, nil
			}
		})})

		checker := NewVercelQuotaChecker(hc)
		checker.now = func() time.Time { return currentTime }

		// t=0: Key #2 polls alone and caches "available" in keyCache[Key2] (and budgetGroup for team_alpha).
		qInit, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			Credentials: objects.ChannelCredentials{APIKey: "vck_k2"},
		})
		require.NoError(t, err)
		require.Equal(t, "available", qInit.APIKeyQuotas[0].Data.Status)
		require.NotEmpty(t, qInit.APIKeyQuotas[0].Data.RawData["budget_group"])

		// t=2m: team becomes unavailable; Key #1 refreshes teamAvailabilityCache while Key #2 hits 429.
		// Key #2 must adopt the fresher teamAvailabilityCache ("unavailable"), not its 2m-old per-key "available".
		currentTime = fixedNow.Add(2 * time.Minute)
		teamAvailable.Store(false)
		qBlocked, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			Credentials: objects.ChannelCredentials{APIKeys: []string{"vck_k1", "vck_k2"}},
		})
		require.NoError(t, err)
		require.Equal(t, "exhausted", qBlocked.APIKeyQuotas[0].Data.Status)
		require.Equal(t, "exhausted", qBlocked.APIKeyQuotas[1].Data.Status, "fresher team unavailable state must override older per-key cache")

		// t=4m: team switches defaultTeamId to team_beta_403 where vck_k2 gets 403 -> cached budgetGroup must be cleared.
		currentTime = fixedNow.Add(4 * time.Minute)
		teamAvailable.Store(true)
		defaultTeam.Store("team_beta_403")
		qSwitched, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			Credentials: objects.ChannelCredentials{APIKey: "vck_k2"},
		})
		require.NoError(t, err)
		require.Nil(t, qSwitched.APIKeyQuotas[0].Data.RawData["budget_group"], "403 on new defaultTeamId must clear stale cached budget_group")

		// Transient /v9/projects 503 must NOT apply non-global FAIR_USE_LIMITS_EXCEEDED softBlock to unverified key.
		qTransient, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			Credentials: objects.ChannelCredentials{APIKey: "vck_transient_pro"},
		})
		require.NoError(t, err)
		require.Equal(t, "available", qTransient.APIKeyQuotas[0].Data.Status)
		require.Nil(t, qTransient.APIKeyQuotas[0].Data.RawData["soft_blocked"])
	})

	t.Run("parked key is never prematurely unparked on 429 or transport error after restart or cache expiry", func(t *testing.T) {
		currentTime := fixedNow
		var availMode atomic.Value
		availMode.Store("unavailable")

		hc := httpclient.NewHttpClientWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "api.vercel.com" {
				switch req.URL.Path {
				case "/v1/user":
					return jsonHTTPResponse(http.StatusOK, `{"user":{"uid":"u1","defaultTeamId":"team_parked","softBlock":null}}`), nil
				case "/v9/projects":
					return jsonHTTPResponse(http.StatusOK, `{"projects":[]}`), nil
				}
			}
			switch req.URL.Path {
			case "/v1/credits":
				return jsonHTTPResponse(http.StatusOK, `{"balance":"10.00","token_pass":null}`), nil
			case "/coding-agent/v1/models":
				return jsonHTTPResponse(http.StatusOK, `{"data":[{"id":"openai/gpt-5.4","token_pass":false}]}`), nil
			case "/v1/models":
				switch availMode.Load().(string) {
				case "unavailable":
					return jsonHTTPResponse(http.StatusOK, `{"request_context_availability":{"http":{"status":"unavailable","reason":"payment_method_required"}},"data":[]}`), nil
				case "429":
					return jsonHTTPResponse(http.StatusTooManyRequests, `{"error":{"message":"rate limited"}}`), nil
				case "transport_error":
					return nil, errors.New("connection reset by peer")
				case "available":
					return jsonHTTPResponse(http.StatusOK, `{"request_context_availability":{"http":{"status":"available"}},"data":[{"id":"openai/gpt-5.4"}]}`), nil
				}
			}
			t.Fatalf("unexpected request %s", req.URL.String())
			return nil, nil
		})})

		checker := NewVercelQuotaChecker(hc)
		checker.now = func() time.Time { return currentTime }

		// Step 1: initial poll observes payment_method_required -> exhausted.
		q1, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			Credentials: objects.ChannelCredentials{APIKey: "vck_parked_key"},
		})
		require.NoError(t, err)
		require.Equal(t, "exhausted", q1.APIKeyQuotas[0].Data.Status)

		parkedCh := &ent.Channel{
			Type:        channel.TypeVercel,
			Credentials: objects.ChannelCredentials{APIKey: "vck_parked_key"},
			DisabledAPIKeys: []objects.DisabledAPIKey{{
				Key:           "vck_parked_key",
				DisabledAt:    currentTime,
				Reason:        "provider_quota_exhausted",
				QuotaDisabled: true,
			}},
		}

		// Step 2: Unavailable -> CacheExpired -> 429 must return unknown so reconcile keeps key parked.
		currentTime = fixedNow.Add(15 * time.Minute)
		availMode.Store("429")
		qExpired429, err := checker.CheckQuota(context.Background(), parkedCh)
		require.NoError(t, err)
		require.Equal(t, "unknown", qExpired429.APIKeyQuotas[0].Data.Status)
		require.Equal(t, "admission_unverified_while_disabled", qExpired429.APIKeyQuotas[0].Data.RawData["status_basis"])

		// Step 3: Unavailable -> ServiceRestart (brand-new checker) -> 429 must also stay unknown.
		restartedChecker := NewVercelQuotaChecker(hc)
		restartedChecker.now = func() time.Time { return currentTime }
		qRestart429, err := restartedChecker.CheckQuota(context.Background(), parkedCh)
		require.NoError(t, err)
		require.Equal(t, "unknown", qRestart429.APIKeyQuotas[0].Data.Status)

		// Step 4: Unavailable -> PositiveBalance -> TransportError must also stay unknown.
		availMode.Store("transport_error")
		qTransport, err := restartedChecker.CheckQuota(context.Background(), parkedCh)
		require.NoError(t, err)
		require.Equal(t, "unknown", qTransport.APIKeyQuotas[0].Data.Status)

		// Step 5: Unavailable -> ExplicitAvailable -> Recovery transitions back to available.
		availMode.Store("available")
		qRecovered, err := restartedChecker.CheckQuota(context.Background(), parkedCh)
		require.NoError(t, err)
		require.Equal(t, "available", qRecovered.APIKeyQuotas[0].Data.Status)
		require.True(t, qRecovered.APIKeyQuotas[0].Data.Ready)
	})

	t.Run("mixed Token Pass and paid Credits models enforce per-model routing when Credits are zero", func(t *testing.T) {
		hc := httpclient.NewHttpClientWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
			if req.URL.Host == "api.vercel.com" {
				return jsonHTTPResponse(http.StatusForbidden, `{"error":{"code":"forbidden"}}`), nil
			}
			switch req.URL.Path {
			case "/v1/credits":
				if key == "vck_with_credits" {
					return jsonHTTPResponse(http.StatusOK, `{"balance":"12.00","token_pass":{"granted":"5","remaining":"5","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0","started_at":null,"resets_at":null}}}`), nil
				}
				return jsonHTTPResponse(http.StatusOK, `{"balance":"0","token_pass":{"granted":"5","remaining":"5","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0","started_at":null,"resets_at":null}}}`), nil
			case "/coding-agent/v1/models":
				return jsonHTTPResponse(http.StatusOK, `{"data":[{"id":"zai/glm-5.3","token_pass":true},{"id":"openai/gpt-5.4","token_pass":false}]}`), nil
			case "/v1/models":
				return jsonHTTPResponse(http.StatusOK, `{"request_context_availability":{"http":{"status":"available"}},"data":[{"id":"zai/glm-5.3","token_pass":true,"model_eligibility":{"status":"eligible"}},{"id":"openai/gpt-5.4","model_eligibility":{"status":"eligible"}}]}`), nil
			default:
				t.Fatalf("unexpected URL %s", req.URL.String())
				return nil, nil
			}
		})})

		checker := NewVercelQuotaChecker(hc)
		checker.now = func() time.Time { return fixedNow }

		// Single Standard key with $5/$5 Token Pass and $0 Credits on mixed models:
		// zai/glm-5.3 is RoutingOpen, openai/gpt-5.4 is RoutingExhausted!
		qSingle, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:            channel.TypeVercel,
			SupportedModels: []string{"zai/glm-5.3", "openai/gpt-5.4"},
			Credentials:     objects.ChannelCredentials{APIKey: "vck_zero_credits_1"},
		})
		require.NoError(t, err)
		require.Equal(t, "available", qSingle.Status)

		passState, _ := EvaluateQuotaRouting(FilterLimitsForModel(qSingle.Limits, "zai/glm-5.3"), qSingle.Status, QuotaLimitTypeToken, fixedNow)
		require.Equal(t, RoutingOpen, passState)

		paidState, _ := EvaluateQuotaRouting(FilterLimitsForModel(qSingle.Limits, "openai/gpt-5.4"), qSingle.Status, QuotaLimitTypeToken, fixedNow)
		require.Equal(t, RoutingExhausted, paidState, "paid model must be RoutingExhausted when Credits are $0")

		// Two keys, BOTH with $0 Credits -> paid model remains RoutingExhausted across multi-key aggregation.
		qBothZero, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:            channel.TypeVercel,
			SupportedModels: []string{"zai/glm-5.3", "openai/gpt-5.4"},
			Credentials:     objects.ChannelCredentials{APIKeys: []string{"vck_zero_credits_1", "vck_zero_credits_2"}},
		})
		require.NoError(t, err)
		paidBothZero, _ := EvaluateQuotaRouting(FilterLimitsForModel(qBothZero.Limits, "openai/gpt-5.4"), qBothZero.Status, QuotaLimitTypeToken, fixedNow)
		require.Equal(t, RoutingExhausted, paidBothZero)

		// Adding a sibling key with $12 Credits makes paid model routable again.
		qWithSiblingCredits, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:            channel.TypeVercel,
			SupportedModels: []string{"zai/glm-5.3", "openai/gpt-5.4"},
			Credentials:     objects.ChannelCredentials{APIKeys: []string{"vck_zero_credits_1", "vck_with_credits"}},
		})
		require.NoError(t, err)
		paidWithSibling, _ := EvaluateQuotaRouting(FilterLimitsForModel(qWithSiblingCredits.Limits, "openai/gpt-5.4"), qWithSiblingCredits.Status, QuotaLimitTypeToken, fixedNow)
		require.Equal(t, RoutingOpen, paidWithSibling)
	})

	t.Run("degraded catalog refresh preserves paid-model restrictions and returns unknown on unseeded cold start", func(t *testing.T) {
		var degradeCatalog atomic.Bool
		currentTime := fixedNow

		hc := httpclient.NewHttpClientWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
			if req.URL.Host == "api.vercel.com" {
				return jsonHTTPResponse(http.StatusForbidden, `{"error":{"code":"forbidden"}}`), nil
			}
			switch req.URL.Path {
			case "/v1/credits":
				if key == "vck_with_credits" {
					return jsonHTTPResponse(http.StatusOK, `{"balance":"12.00","token_pass":{"granted":"5","remaining":"5","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0","started_at":null,"resets_at":null}}}`), nil
				}
				return jsonHTTPResponse(http.StatusOK, `{"balance":"0","token_pass":{"granted":"5","remaining":"5","resets_at":"2099-02-01T00:00:00Z","window":{"limit":"1","used":"0","started_at":null,"resets_at":null}}}`), nil
			case "/coding-agent/v1/models":
				if degradeCatalog.Load() {
					return jsonHTTPResponse(http.StatusServiceUnavailable, `{"error":{"message":"coding-agent catalog unavailable"}}`), nil
				}
				return jsonHTTPResponse(http.StatusOK, `{"data":[{"id":"zai/glm-5.3","token_pass":true},{"id":"openai/gpt-5.4","token_pass":false}]}`), nil
			case "/v1/models":
				if degradeCatalog.Load() {
					return jsonHTTPResponse(http.StatusTooManyRequests, `{"error":{"message":"rate limited"}}`), nil
				}
				return jsonHTTPResponse(http.StatusOK, `{"request_context_availability":{"http":{"status":"available"}},"data":[{"id":"zai/glm-5.3","token_pass":true,"model_eligibility":{"status":"eligible"}},{"id":"openai/gpt-5.4","model_eligibility":{"status":"eligible"}}]}`), nil
			default:
				t.Fatalf("unexpected URL %s", req.URL.String())
				return nil, nil
			}
		})})

		checker := NewVercelQuotaChecker(hc)
		checker.now = func() time.Time { return currentTime }

		mixedCh := &ent.Channel{
			Type:            channel.TypeVercel,
			SupportedModels: []string{"zai/glm-5.3", "openai/gpt-5.4"},
			Credentials:     objects.ChannelCredentials{APIKeys: []string{"vck_zero_credits", "vck_with_credits"}},
		}

		// 1. Initial healthy poll establishes Token Pass model list and paid-model restriction on vck_zero_credits.
		qHealthy, err := checker.CheckQuota(context.Background(), mixedCh)
		require.NoError(t, err)
		zeroAcc1 := qHealthy.APIKeyQuotas[0].Data
		require.Equal(t, "available", zeroAcc1.Status)
		paidOnZero1, _ := EvaluateQuotaRouting(FilterLimitsForModel(zeroAcc1.Limits, "openai/gpt-5.4"), zeroAcc1.Status, QuotaLimitTypeToken, currentTime)
		require.Equal(t, RoutingExhausted, paidOnZero1)

		// 2. Degraded poll (/coding-agent 503 + include_availability 429) must keep paid-model restriction via in-memory cache!
		degradeCatalog.Store(true)
		currentTime = fixedNow.Add(2 * time.Minute)
		qDegradedCached, err := checker.CheckQuota(context.Background(), mixedCh)
		require.NoError(t, err)
		zeroAcc2 := qDegradedCached.APIKeyQuotas[0].Data
		require.Equal(t, "available", zeroAcc2.Status)
		paidOnZero2, _ := EvaluateQuotaRouting(FilterLimitsForModel(zeroAcc2.Limits, "openai/gpt-5.4"), zeroAcc2.Status, QuotaLimitTypeToken, currentTime)
		require.Equal(t, RoutingExhausted, paidOnZero2, "degraded refresh must not clear paid-model restriction on zero-Credits key")
		passOnZero2, _ := EvaluateQuotaRouting(FilterLimitsForModel(zeroAcc2.Limits, "zai/glm-5.3"), zeroAcc2.Status, QuotaLimitTypeToken, currentTime)
		require.Equal(t, RoutingOpen, passOnZero2)

		// 3. Cold checker after restart with per-key persisted _api_key_quotas preserves each key's own model list
		// without cross-key merging even when sibling keys carry wider Token Pass coverage!
		seededCh := *mixedCh
		seededCh.Edges.ProviderQuotaStatus = &ent.ProviderQuotaStatus{
			QuotaData: map[string]any{
				"token_pass_models": []string{"zai/glm-5.3", "openai/gpt-5.4"},
				"_api_key_quotas": []map[string]any{
					{
						"ref": apiKeyQuotaRef("vck_zero_credits"),
						"quotaData": map[string]any{
							"token_pass_models": zeroAcc1.RawData["token_pass_models"],
						},
					},
					{
						"ref": apiKeyQuotaRef("vck_with_credits"),
						"quotaData": map[string]any{
							"token_pass_models": []string{"zai/glm-5.3", "openai/gpt-5.4"},
						},
					},
				},
			},
		}
		restartedChecker := NewVercelQuotaChecker(hc)
		restartedChecker.now = func() time.Time { return currentTime }
		qDegradedPersisted, err := restartedChecker.CheckQuota(context.Background(), &seededCh)
		require.NoError(t, err)
		zeroAcc3 := qDegradedPersisted.APIKeyQuotas[0].Data
		require.Equal(t, "available", zeroAcc3.Status)
		require.Equal(t, []string{"zai/glm-5.3"}, zeroAcc3.RawData["token_pass_models"], "per-key persisted recovery must not merge sibling key's wider Token Pass list")
		paidOnZero3, _ := EvaluateQuotaRouting(FilterLimitsForModel(zeroAcc3.Limits, "openai/gpt-5.4"), zeroAcc3.Status, QuotaLimitTypeToken, currentTime)
		require.Equal(t, RoutingExhausted, paidOnZero3, "persisted Token Pass model list must preserve paid-model restriction after restart")

		// 4. Completely unseeded cold start with both catalogs failing must return unknown (never unscoped available).
		coldChecker := NewVercelQuotaChecker(hc)
		coldChecker.now = func() time.Time { return currentTime }
		qColdUnseeded, err := coldChecker.CheckQuota(context.Background(), mixedCh)
		require.NoError(t, err)
		require.Equal(t, "unknown", qColdUnseeded.APIKeyQuotas[0].Data.Status)
		require.Equal(t, "model_eligibility_unverified", qColdUnseeded.APIKeyQuotas[0].Data.RawData["status_basis"])
		require.Empty(t, qColdUnseeded.APIKeyQuotas[0].Data.Limits)
	})

	t.Run("401 maps to ErrInvalidCredentials while mixed 401 and 503 multi-key failures stay order-independent transient errors", func(t *testing.T) {
		hc := httpclient.NewHttpClientWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
			if key == "vck_revoked_1" || key == "vck_revoked_2" {
				return jsonHTTPResponse(http.StatusUnauthorized, `{"error":{"message":"invalid api key"}}`), nil
			}
			return jsonHTTPResponse(http.StatusServiceUnavailable, `{"error":{"message":"upstream outage"}}`), nil
		})})

		checker := NewVercelQuotaChecker(hc)
		checker.now = func() time.Time { return fixedNow }

		_, errSingle401 := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			Credentials: objects.ChannelCredentials{APIKey: "vck_revoked_1"},
		})
		require.ErrorIs(t, errSingle401, ErrInvalidCredentials)

		_, errAll401 := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			Credentials: objects.ChannelCredentials{APIKeys: []string{"vck_revoked_1", "vck_revoked_2"}},
		})
		require.ErrorIs(t, errAll401, ErrInvalidCredentials)

		for _, pair := range [][]string{{"vck_revoked_1", "vck_503"}, {"vck_503", "vck_revoked_1"}} {
			_, errMixed := checker.CheckQuota(context.Background(), &ent.Channel{
				Type:        channel.TypeVercel,
				Credentials: objects.ChannelCredentials{APIKeys: pair},
			})
			require.Error(t, errMixed)
			require.NotErrorIs(t, errMixed, ErrInvalidCredentials, "mixed 401+503 failure order %v must stay transient", pair)
		}
	})

	t.Run("negative teamAuth expires after 5m and cache overflow evicts single oldest entry instead of wiping map", func(t *testing.T) {
		currentTime := fixedNow
		var allowProjects atomic.Bool
		var projectsHits atomic.Int32

		hc := httpclient.NewHttpClientWithClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "api.vercel.com" {
				if req.URL.Path == "/v1/user" {
					return jsonHTTPResponse(http.StatusOK, `{"user":{"uid":"u_ttl","defaultTeamId":"team_ttl","softBlock":null}}`), nil
				}
				if req.URL.Path == "/v9/projects" {
					projectsHits.Add(1)
					if allowProjects.Load() {
						return jsonHTTPResponse(http.StatusOK, `{"projects":[]}`), nil
					}
					return jsonHTTPResponse(http.StatusForbidden, `{"error":{"code":"forbidden"}}`), nil
				}
			}
			return jsonHTTPResponse(http.StatusOK, `{"balance":"5.00","token_pass":null,"data":[]}`), nil
		})})

		checker := NewVercelQuotaChecker(hc)
		checker.now = func() time.Time { return currentTime }

		qDenied, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			Credentials: objects.ChannelCredentials{APIKey: "vck_ttl_key"},
		})
		require.NoError(t, err)
		require.Nil(t, qDenied.APIKeyQuotas[0].Data.RawData["budget_group"])
		require.Equal(t, int32(1), projectsHits.Load())

		// After negative TTL (5m) elapses, /v9/projects is re-queried and picks up newly granted access.
		currentTime = fixedNow.Add(6 * time.Minute)
		allowProjects.Store(true)
		qAllowed, err := checker.CheckQuota(context.Background(), &ent.Channel{
			Type:        channel.TypeVercel,
			Credentials: objects.ChannelCredentials{APIKey: "vck_ttl_key"},
		})
		require.NoError(t, err)
		require.Equal(t, vercelBudgetGroup("team_ttl"), qAllowed.APIKeyQuotas[0].Data.RawData["budget_group"])
		require.Equal(t, int32(2), projectsHits.Load())

		// Fill keyCache to vercelMaxKeyScopeCacheEntries + 1 and verify recent entries survive instead of full map wipe.
		for i := range vercelMaxKeyScopeCacheEntries + 1 {
			checker.updateKeyScopeCache(fmt.Sprintf("k_%d", i), vercelKeyScopeStandard, true, currentTime.Add(time.Duration(i)*time.Millisecond))
		}
		require.Equal(t, vercelMaxKeyScopeCacheEntries, len(checker.keyCache))
		_, hasOldest := checker.keyCache["k_0"]
		_, hasNewest := checker.keyCache[fmt.Sprintf("k_%d", vercelMaxKeyScopeCacheEntries)]
		require.False(t, hasOldest, "oldest single entry should be evicted")
		require.True(t, hasNewest, "recent entries must survive capacity eviction")
	})
}

func jsonHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}
