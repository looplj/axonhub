// 职责: 验证 Mistral 按 key 识别产品、同工作区账单复用与摘要分组、错误分级、混合 key 路由及 URL 构造。
// 关联文件:
//   internal/server/biz/provider_quota/mistral_checker.go
//   internal/server/biz/provider_quota/apikey_quota.go
//   internal/server/biz/provider_quota/routing.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package provider_quota

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm/httpclient"
	mistralvibe "github.com/looplj/axonhub/llm/transformer/mistral/vibe"
)

const (
	whoamiVibeEDU     = `{"plan_type":"CHAT","plan_name":"EDU","prompt_switching_to_pro_plan":false,"organization_kind":"S","api_base":"https://api.mistral.ai","vibe_base":"https://chat.mistral.ai","primitive_access_scope":"personal_and_shared","customer_id":"cus-edu-1","email":"student@example.edu"}`
	whoamiStudioEDU   = `{"plan_type":"API","plan_name":"FREE","prompt_switching_to_pro_plan":true,"organization_kind":"S","api_base":"https://api.mistral.ai","vibe_base":"https://chat.mistral.ai","primitive_access_scope":"personal_and_shared","customer_id":"cus-edu-1","email":"student@example.edu"}`
	whoamiVibeFree    = `{"plan_type":"CHAT","plan_name":"FREE","prompt_switching_to_pro_plan":false,"customer_id":"cus-free-1","api_base":"https://api.mistral.ai","vibe_base":"https://chat.mistral.ai"}`
	whoamiStudioFree  = `{"plan_type":"API","plan_name":"FREE","prompt_switching_to_pro_plan":false,"customer_id":"cus-free-1","api_base":"https://api.mistral.ai","vibe_base":"https://chat.mistral.ai"}`
	whoamiCodestral   = `{"plan_type":"mistral_code","plan_name":"F","api_base":"https://api.mistral.ai","vibe_base":"https://chat.mistral.ai"}`
	subEDU            = `{"plan_name":"EDU","payg_enabled":false,"vibe_payg_enabled":false,"enterprise":false,"customer_id":"cus-edu-1","email":"student@example.edu"}`
	subFree           = `{"plan_name":"FREE","payg_enabled":false,"vibe_payg_enabled":false,"enterprise":false}`
	budgetEDU         = `{"vibe_budget":{"usage_percentage":0.04,"initial_budget":150.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z","payg_enabled":false},"api_budget":{"usage_percentage":0.12,"initial_budget":15.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z","payg_enabled":false},"usage_percentage":0.12,"initial_budget":15.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z"}`
	budgetFree        = `{"vibe_budget":{"usage_percentage":0.0,"initial_budget":10.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z","payg_enabled":false},"api_budget":{"usage_percentage":0.0,"initial_budget":0.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z","payg_enabled":false}}`
	budgetPAYGOver    = `{"vibe_budget":{"usage_percentage":130.0,"initial_budget":150.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z","payg_enabled":true},"api_budget":{"usage_percentage":0.0,"initial_budget":15.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z","payg_enabled":false}}`
	budgetExhausted   = `{"vibe_budget":{"usage_percentage":100.0,"initial_budget":150.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z","payg_enabled":false},"api_budget":{"usage_percentage":0.0,"initial_budget":15.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z","payg_enabled":false}}`
	budgetZero        = `{"vibe_budget":{"usage_percentage":10.0,"initial_budget":0.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z","payg_enabled":false},"api_budget":{"usage_percentage":0.0,"initial_budget":15.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z","payg_enabled":false}}`
	budgetZeroPAYG    = `{"vibe_budget":{"usage_percentage":0.0,"initial_budget":0.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z","payg_enabled":true},"api_budget":{"usage_percentage":0.0,"initial_budget":0.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z","payg_enabled":true}}`
	budgetNilCurrency = `{"vibe_budget":{"usage_percentage":10.0,"initial_budget":150.0,"currency":null,"reset_at":"2099-12-01T00:00:00Z","payg_enabled":false},"api_budget":{"usage_percentage":0.0,"initial_budget":15.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z","payg_enabled":false}}`
)

type mistralTestRouter struct {
	mu      sync.Mutex
	hits    map[string]int
	handler func(*http.Request) (int, string)
}

func (r *mistralTestRouter) roundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.hits[req.URL.Path]++
	r.mu.Unlock()

	status, body := r.handler(req)

	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func (r *mistralTestRouter) billingHits() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	total := 0
	for path, hits := range r.hits {
		if strings.Contains(path, "billing") {
			total += hits
		}
	}

	return total
}

func newMistralTestChecker(handler func(*http.Request) (int, string)) (*MistralQuotaChecker, *mistralTestRouter) {
	router := &mistralTestRouter{hits: map[string]int{}, handler: handler}
	client := httpclient.NewHttpClientWithClient(&http.Client{Transport: roundTripFunc(router.roundTrip)})

	return NewMistralQuotaChecker(client), router
}

func mistralTestChannel(keys ...string) *ent.Channel {
	return &ent.Channel{
		Type:        channel.TypeMistralVibe,
		BaseURL:     "https://api.mistral.ai/v1",
		Credentials: objects.ChannelCredentials{APIKeys: objects.NewChannelAPIKeys(keys...)},
	}
}

func mistralStudioTestChannel(keys ...string) *ent.Channel {
	return &ent.Channel{
		Type:        channel.TypeMistralStudio,
		BaseURL:     "https://api.mistral.ai/v1",
		Credentials: objects.ChannelCredentials{APIKeys: objects.NewChannelAPIKeys(keys...)},
	}
}

func mistralFixtureHandler(whoamiByToken map[string]string, subscription, budget string) func(*http.Request) (int, string) {
	return func(req *http.Request) (int, string) {
		switch {
		case req.URL.Host == "console.mistral.ai" && req.URL.Path == "/api/vibe/whoami":
			body, ok := whoamiByToken[req.Header.Get("Authorization")]
			if !ok {
				return http.StatusUnauthorized, `{}`
			}
			return http.StatusOK, body
		case req.URL.Host == "api.mistral.ai" && req.URL.Path == "/v1/billing/subscription":
			return http.StatusOK, subscription
		case req.URL.Host == "api.mistral.ai" && req.URL.Path == "/v1/billing/budget":
			return http.StatusOK, budget
		default:
			return http.StatusNotFound, `{}`
		}
	}
}

func TestMistralQuotaChecker_EDUBindsByChannelPoolCachesWorkspaceAndStripsPII(t *testing.T) {
	handler := mistralFixtureHandler(map[string]string{
		"Bearer sk-vibe":     whoamiVibeEDU,
		"Bearer sk-studio-1": whoamiStudioEDU,
		"Bearer sk-studio-2": whoamiStudioEDU,
	}, subEDU, budgetEDU)

	vibeChecker, vibeRouter := newMistralTestChecker(handler)
	vibeQuota, err := vibeChecker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe", "sk-studio-1", "sk-studio-2"))
	require.NoError(t, err)
	require.True(t, vibeQuota.Ready)
	require.Len(t, vibeQuota.APIKeyQuotas, 3)
	// All three keys share customer_id cus-edu-1, so subscription + budget are queried once total.
	require.Equal(t, 2, vibeRouter.billingHits())

	for i, wantPlanType := range []string{"CHAT", "API", "API"} {
		account := vibeQuota.APIKeyQuotas[i].Data
		require.Len(t, account.Limits, 1)
		require.Equal(t, 150.0, *account.Limits[0].PeriodQuota)
		require.InDelta(t, 150*0.04/100, *account.Limits[0].PeriodCost, 1e-9)
		require.Equal(t, QuotaWindowMonthly, account.Limits[0].Window)
		require.Equal(t, QuotaLimitTypeToken, account.Limits[0].Type)
		require.Equal(t, "EDU", account.RawData["plan_name"])
		require.Equal(t, wantPlanType, account.RawData["plan_type"])
		require.Equal(t, mistralBudgetPoolVibe, account.RawData["budget_pool"])
		require.NotContains(t, account.RawData, "customer_id")
		require.NotContains(t, account.RawData, "email")
		require.NotContains(t, account.RawData["budget_group"], "cus-edu-1")
	}

	// Within a mistral_vibe channel, CHAT and API keys from the same workspace share one vibe budget_group.
	vibeGroup := vibeQuota.APIKeyQuotas[0].Data.RawData["budget_group"]
	require.NotEmpty(t, vibeGroup)
	require.Equal(t, vibeGroup, vibeQuota.APIKeyQuotas[1].Data.RawData["budget_group"])
	require.Equal(t, vibeGroup, vibeQuota.APIKeyQuotas[2].Data.RawData["budget_group"])

	studioChecker, studioRouter := newMistralTestChecker(handler)
	studioQuota, err := studioChecker.CheckQuota(context.Background(), mistralStudioTestChannel("sk-vibe", "sk-studio-1"))
	require.NoError(t, err)
	require.True(t, studioQuota.Ready)
	require.Len(t, studioQuota.APIKeyQuotas, 2)
	require.Equal(t, 2, studioRouter.billingHits())

	for i, wantPlanType := range []string{"CHAT", "API"} {
		account := studioQuota.APIKeyQuotas[i].Data
		require.Len(t, account.Limits, 1)
		require.Equal(t, 15.0, *account.Limits[0].PeriodQuota)
		require.InDelta(t, 15*0.12/100, *account.Limits[0].PeriodCost, 1e-9)
		require.Equal(t, "EDU", account.RawData["plan_name"])
		require.Equal(t, wantPlanType, account.RawData["plan_type"])
		require.Equal(t, mistralBudgetPoolStudio, account.RawData["budget_pool"])
	}

	// Within a mistral_studio channel, CHAT and API keys from the same workspace share one studio budget_group,
	// distinct from the vibe budget_group.
	studioGroup := studioQuota.APIKeyQuotas[0].Data.RawData["budget_group"]
	require.NotEmpty(t, studioGroup)
	require.Equal(t, studioGroup, studioQuota.APIKeyQuotas[1].Data.RawData["budget_group"])
	require.NotEqual(t, vibeGroup, studioGroup)
}

func TestMistralQuotaChecker_FreeAccountVibeTenDollarsAndStudioExhausted(t *testing.T) {
	handler := mistralFixtureHandler(map[string]string{
		"Bearer sk-vibe":   whoamiVibeFree,
		"Bearer sk-studio": whoamiStudioFree,
	}, subFree, budgetFree)

	vibeChecker, _ := newMistralTestChecker(handler)
	vibeQuota, err := vibeChecker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe", "sk-studio"))
	require.NoError(t, err)
	require.Equal(t, "available", vibeQuota.Status)
	require.True(t, vibeQuota.Ready)
	require.Len(t, vibeQuota.APIKeyQuotas, 2)
	for _, account := range vibeQuota.APIKeyQuotas {
		require.Len(t, account.Data.Limits, 1)
		require.Equal(t, 10.0, *account.Data.Limits[0].PeriodQuota)
		require.Equal(t, "FREE", account.Data.RawData["plan_name"])
	}

	studioChecker, _ := newMistralTestChecker(handler)
	studioQuota, err := studioChecker.CheckQuota(context.Background(), mistralStudioTestChannel("sk-vibe", "sk-studio"))
	require.NoError(t, err)
	require.Equal(t, "exhausted", studioQuota.Status)
	require.False(t, studioQuota.Ready)
	require.Len(t, studioQuota.APIKeyQuotas, 2)
	for _, account := range studioQuota.APIKeyQuotas {
		require.Equal(t, "exhausted", account.Data.Status)
		require.False(t, account.Data.Ready)
		require.Empty(t, account.Data.Limits)
		require.Equal(t, "FREE", account.Data.RawData["plan_name"])
	}
}

func TestMistralQuotaChecker_CodestralSkipsBilling(t *testing.T) {
	checker, router := newMistralTestChecker(mistralFixtureHandler(
		map[string]string{"Bearer sk-code": whoamiCodestral}, subFree, budgetFree,
	))

	quota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-code"))
	require.NoError(t, err)
	require.Equal(t, "available", quota.Status)
	require.True(t, quota.Ready)
	require.Empty(t, quota.Limits)
	require.Equal(t, "F", quota.RawData["codestral_plan"])
	require.Zero(t, router.billingHits())
}

func TestMistralQuotaChecker_MixedCodestralAndExhaustedKeyStaysRoutable(t *testing.T) {
	checker, _ := newMistralTestChecker(mistralFixtureHandler(map[string]string{
		"Bearer sk-code": whoamiCodestral,
		"Bearer sk-vibe": whoamiVibeEDU,
	}, subEDU, budgetExhausted))

	quota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-code", "sk-vibe"))
	require.NoError(t, err)
	require.Equal(t, "available", quota.Status)
	require.True(t, quota.Ready)

	state, _ := EvaluateQuotaRouting(quota.Limits, quota.Status, QuotaLimitTypeToken, time.Now())
	require.Equal(t, RoutingOpen, state)
}

func TestMistralQuotaChecker_WhoamiFailureDoesNotHitBilling(t *testing.T) {
	checker, router := newMistralTestChecker(func(req *http.Request) (int, string) {
		return http.StatusInternalServerError, `{}`
	})

	quota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
	require.Error(t, err)
	require.Len(t, quota.APIKeyQuotas, 1)
	require.Equal(t, APIKeyQuotaErrorCheckFailed, quota.APIKeyQuotas[0].ErrorCode)
	require.Zero(t, router.billingHits())
}

func TestMistralQuotaChecker_Budget403KeepsLabelsAndUnknownRoutingSlot(t *testing.T) {
	checker, _ := newMistralTestChecker(func(req *http.Request) (int, string) {
		switch req.URL.Path {
		case "/api/vibe/whoami":
			if req.Header.Get("Authorization") == "Bearer sk-restricted" {
				return http.StatusOK, `{"plan_type":"CHAT","plan_name":"EDU","customer_id":"cus-restricted"}`
			}
			return http.StatusOK, whoamiVibeEDU
		case "/v1/billing/subscription":
			return http.StatusOK, subEDU
		case "/v1/billing/budget":
			if req.Header.Get("Authorization") == "Bearer sk-restricted" {
				return http.StatusForbidden, `{}`
			}
			return http.StatusOK, budgetExhausted
		default:
			return http.StatusNotFound, `{}`
		}
	})

	singleQuota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-restricted"))
	require.NoError(t, err)
	require.Equal(t, "unknown", singleQuota.Status)
	require.False(t, singleQuota.Ready)
	require.Empty(t, singleQuota.Limits)
	require.Equal(t, "CHAT", singleQuota.RawData["plan_type"])
	require.Equal(t, "EDU", singleQuota.RawData["plan_name"])

	poolQuota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-restricted", "sk-vibe"))
	require.NoError(t, err)
	require.Equal(t, "unknown", poolQuota.Status)
	state, _ := EvaluateQuotaRouting(poolQuota.Limits, poolQuota.Status, QuotaLimitTypeToken, time.Now())
	require.NotEqual(t, RoutingExhausted, state)
}

func TestMistralQuotaChecker_Budget500ReturnsCheckFailedForBackoff(t *testing.T) {
	checker, _ := newMistralTestChecker(func(req *http.Request) (int, string) {
		switch req.URL.Path {
		case "/api/vibe/whoami":
			return http.StatusOK, whoamiVibeEDU
		case "/v1/billing/subscription":
			return http.StatusOK, subEDU
		default:
			return http.StatusInternalServerError, `{"detail":"upstream down"}`
		}
	})

	quota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
	require.Error(t, err)
	require.NotContains(t, err.Error(), "upstream down")
	require.Len(t, quota.APIKeyQuotas, 1)
	require.Equal(t, APIKeyQuotaErrorCheckFailed, quota.APIKeyQuotas[0].ErrorCode)
}

func TestMistralQuotaChecker_SubscriptionFailureStillPopulatesBudget(t *testing.T) {
	var subscriptionCalls int
	checker, router := newMistralTestChecker(func(req *http.Request) (int, string) {
		switch req.URL.Path {
		case "/api/vibe/whoami":
			if req.Header.Get("Authorization") == "Bearer sk-studio" {
				return http.StatusOK, whoamiStudioEDU
			}
			return http.StatusOK, whoamiVibeEDU
		case "/v1/billing/subscription":
			subscriptionCalls++
			if subscriptionCalls == 1 {
				return http.StatusInternalServerError, `{}`
			}
			return http.StatusOK, subEDU
		case "/v1/billing/budget":
			return http.StatusOK, budgetEDU
		default:
			return http.StatusNotFound, `{}`
		}
	})

	quota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe", "sk-studio"))
	require.NoError(t, err)
	require.Equal(t, "available", quota.Status)
	require.True(t, quota.Ready)
	require.Len(t, quota.APIKeyQuotas, 2)
	require.Len(t, quota.APIKeyQuotas[0].Data.Limits, 1)
	require.Equal(t, 150.0, *quota.APIKeyQuotas[0].Data.Limits[0].PeriodQuota)
	require.NotContains(t, quota.APIKeyQuotas[0].Data.RawData, "plan_name")
	// Second key in the same workspace reuses the cached budget and retries the failed subscription call.
	require.Equal(t, "EDU", quota.APIKeyQuotas[1].Data.RawData["plan_name"])
	require.Equal(t, 1, router.hits["/v1/billing/budget"])
	require.Equal(t, 2, router.hits["/v1/billing/subscription"])
}

func TestMistralQuotaChecker_MissingBudgetPAYGAndFailedSubscriptionReturnsError(t *testing.T) {
	const budgetWithoutPAYGAt120 = `{"vibe_budget":{"usage_percentage":120.0,"initial_budget":150.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z"},"api_budget":{"usage_percentage":0.0,"initial_budget":15.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z"}}`

	checker, _ := newMistralTestChecker(func(req *http.Request) (int, string) {
		switch req.URL.Path {
		case "/api/vibe/whoami":
			return http.StatusOK, whoamiVibeEDU
		case "/v1/billing/subscription":
			return http.StatusInternalServerError, `{}`
		case "/v1/billing/budget":
			return http.StatusOK, budgetWithoutPAYGAt120
		default:
			return http.StatusNotFound, `{}`
		}
	})

	quota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe-payg"))
	require.Error(t, err)
	require.Len(t, quota.APIKeyQuotas, 1)
	require.Equal(t, APIKeyQuotaErrorCheckFailed, quota.APIKeyQuotas[0].ErrorCode)
	require.NotEqual(t, "exhausted", quota.Status)
}

func TestMistralQuotaChecker_BillingPanicRecoversAsError(t *testing.T) {
	checker, _ := newMistralTestChecker(func(req *http.Request) (int, string) {
		switch req.URL.Path {
		case "/api/vibe/whoami":
			return http.StatusOK, whoamiVibeEDU
		case "/v1/billing/subscription":
			panic("unexpected subscription transport panic")
		case "/v1/billing/budget":
			panic("unexpected budget transport panic")
		default:
			return http.StatusNotFound, `{}`
		}
	})

	quota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
	require.Error(t, err)
	require.Len(t, quota.APIKeyQuotas, 1)
	require.Equal(t, APIKeyQuotaErrorCheckFailed, quota.APIKeyQuotas[0].ErrorCode)
}

func TestMistralQuotaChecker_Whoami401AndBudget401InvalidCredentials(t *testing.T) {
	whoamiChecker, _ := newMistralTestChecker(func(req *http.Request) (int, string) {
		return http.StatusUnauthorized, `{}`
	})
	_, err := whoamiChecker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
	require.ErrorIs(t, err, ErrInvalidCredentials)

	budgetChecker, _ := newMistralTestChecker(func(req *http.Request) (int, string) {
		if req.URL.Path == "/api/vibe/whoami" {
			return http.StatusOK, whoamiVibeEDU
		}
		return http.StatusUnauthorized, `{}`
	})
	_, err = budgetChecker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
	require.ErrorIs(t, err, ErrInvalidCredentials)
}

func TestMistralQuotaChecker_ZeroBudgetNonPAYGIsExhaustedAndPAYGStaysAvailable(t *testing.T) {
	nonPAYGChecker, _ := newMistralTestChecker(mistralFixtureHandler(
		map[string]string{"Bearer sk-vibe": whoamiVibeEDU}, subEDU, budgetZero,
	))

	nonPAYGQuota, err := nonPAYGChecker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
	require.NoError(t, err)
	require.Equal(t, "exhausted", nonPAYGQuota.Status)
	require.False(t, nonPAYGQuota.Ready)
	require.Empty(t, nonPAYGQuota.Limits)

	paygChecker, _ := newMistralTestChecker(mistralFixtureHandler(
		map[string]string{"Bearer sk-vibe": whoamiVibeEDU}, subEDU, budgetZeroPAYG,
	))

	paygQuota, err := paygChecker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
	require.NoError(t, err)
	require.Equal(t, "available", paygQuota.Status)
	require.True(t, paygQuota.Ready)
	require.Empty(t, paygQuota.Limits)
	require.Equal(t, true, paygQuota.RawData["payg"])
}

func TestMistralQuotaChecker_NullCurrencyOmitsLimit(t *testing.T) {
	checker, _ := newMistralTestChecker(mistralFixtureHandler(
		map[string]string{"Bearer sk-vibe": whoamiVibeEDU}, subEDU, budgetNilCurrency,
	))

	quota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
	require.NoError(t, err)
	require.Equal(t, "available", quota.Status)
	require.True(t, quota.Ready)
	require.Empty(t, quota.Limits)
}

func TestMistralQuotaChecker_PAYGOver100CapsRatioAndStaysWarning(t *testing.T) {
	checker, _ := newMistralTestChecker(mistralFixtureHandler(
		map[string]string{"Bearer sk-vibe": whoamiVibeEDU}, subEDU, budgetPAYGOver,
	))

	quota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
	require.NoError(t, err)
	require.Equal(t, "warning", quota.Status)
	require.True(t, quota.Ready)
	require.Len(t, quota.Limits, 1)
	require.InDelta(t, 0.999, quota.Limits[0].UsageRatio, 1e-9)
	require.InDelta(t, 150*130.0/100, *quota.Limits[0].PeriodCost, 1e-9)
}

func TestMistralQuotaChecker_NonPAYG100Exhausted(t *testing.T) {
	checker, _ := newMistralTestChecker(mistralFixtureHandler(
		map[string]string{"Bearer sk-vibe": whoamiVibeEDU}, subEDU, budgetExhausted,
	))

	quota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
	require.NoError(t, err)
	require.Equal(t, "exhausted", quota.Status)
	require.False(t, quota.Ready)
}

func TestMistralQuotaChecker_PAYGFallbackToSubscription(t *testing.T) {
	budget := `{"vibe_budget":{"usage_percentage":100.0,"initial_budget":150.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z"},"api_budget":{"usage_percentage":0.0,"initial_budget":15.0,"currency":"USD","reset_at":"2099-12-01T00:00:00Z"}}`
	subscription := `{"plan_name":"EDU","payg_enabled":false,"vibe_payg_enabled":true,"enterprise":false}`
	checker, _ := newMistralTestChecker(mistralFixtureHandler(
		map[string]string{"Bearer sk-vibe": whoamiVibeEDU}, subscription, budget,
	))

	quota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
	require.NoError(t, err)
	require.Equal(t, "warning", quota.Status)
	require.True(t, quota.Ready)
	require.Equal(t, true, quota.RawData["payg"])
}

func TestMistralQuotaChecker_TwoOrgsOneExhaustedChannelAvailable(t *testing.T) {
	checker, _ := newMistralTestChecker(func(req *http.Request) (int, string) {
		switch req.URL.Path {
		case "/api/vibe/whoami":
			if req.Header.Get("Authorization") == "Bearer sk-exhausted" {
				return http.StatusOK, whoamiVibeEDU
			}
			return http.StatusOK, whoamiVibeFree
		case "/v1/billing/subscription":
			if req.Header.Get("Authorization") == "Bearer sk-exhausted" {
				return http.StatusOK, subEDU
			}
			return http.StatusOK, subFree
		case "/v1/billing/budget":
			if req.Header.Get("Authorization") == "Bearer sk-exhausted" {
				return http.StatusOK, budgetExhausted
			}
			return http.StatusOK, budgetFree
		default:
			return http.StatusNotFound, `{}`
		}
	})

	quota, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-exhausted", "sk-available"))
	require.NoError(t, err)
	require.Equal(t, "available", quota.Status)
	require.True(t, quota.Ready)
}

func TestBuildMistralBillingURL(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		subpath string
		want    string
	}{
		{
			name:    "empty base URL falls back to official host",
			baseURL: "",
			subpath: "budget",
			want:    "https://api.mistral.ai/v1/billing/budget",
		},
		{
			name:    "bare host appends v1 billing",
			baseURL: "https://api.mistral.ai",
			subpath: "subscription",
			want:    "https://api.mistral.ai/v1/billing/subscription",
		},
		{
			name:    "existing v1 suffix and raw hash marker are not duplicated",
			baseURL: "https://api.mistral.ai/v1##",
			subpath: "budget",
			want:    "https://api.mistral.ai/v1/billing/budget",
		},
		{
			name:    "raw chat completions URL strips endpoint path",
			baseURL: "https://api.mistral.ai/v1/chat/completions##",
			subpath: "budget",
			want:    "https://api.mistral.ai/v1/billing/budget",
		},
		{
			name:    "reverse proxy raw chat completions URL keeps proxy prefix",
			baseURL: "https://proxy.example.com/mistral/v1/chat/completions##",
			subpath: "subscription",
			want:    "https://proxy.example.com/mistral/v1/billing/subscription",
		},
		{
			name:    "reverse proxy subpath keeps prefix and strips query/fragment/userinfo",
			baseURL: "https://user:secret@proxy.example.com/mistral/v1?foo=bar#frag",
			subpath: "/budget/",
			want:    "https://proxy.example.com/mistral/v1/billing/budget",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, buildMistralBillingURL(tt.baseURL, tt.subpath))
		})
	}
}

func TestMistralResetAt_NormalizesToUTC(t *testing.T) {
	got := mistralResetAt("2099-12-01T02:00:00+02:00")
	require.NotNil(t, got)
	require.Equal(t, time.UTC, got.Location())
	require.Equal(t, "2099-12-01T00:00:00Z", got.Format(time.RFC3339))
	require.Nil(t, mistralResetAt("not-a-timestamp"))
}

func TestMistralQuotaChecker_SupportsChannel(t *testing.T) {
	checker, _ := newMistralTestChecker(func(req *http.Request) (int, string) {
		return http.StatusOK, `{}`
	})

	require.True(t, checker.SupportsChannel(&ent.Channel{Type: channel.TypeMistralStudio}))
	require.True(t, checker.SupportsChannel(&ent.Channel{Type: channel.TypeMistralVibe}))
	require.True(t, checker.SupportsChannel(&ent.Channel{Type: channel.TypeMistralVibe, BaseURL: "https://proxy.example.com/mistral/v1"}))
	require.False(t, checker.SupportsChannel(&ent.Channel{Type: channel.TypeOpenai}))
	require.False(t, checker.SupportsChannel(nil))
}

func TestMistralOfficialBaseURL(t *testing.T) {
	tests := []struct {
		baseURL string
		want    bool
	}{
		{baseURL: "", want: true},
		{baseURL: "https://api.mistral.ai", want: true},
		{baseURL: "https://api.mistral.ai/v1", want: true},
		{baseURL: "https://api.mistral.ai/v1/", want: true},
		{baseURL: "https://api.mistral.ai/v1##", want: true},
		{baseURL: "https://api.mistral.ai/v1/chat/completions##", want: true},
		{baseURL: "https://api.mistral.ai:443/v1", want: true},
		{baseURL: "https://api.mistral.ai:8443/v1", want: false},
		{baseURL: "http://api.mistral.ai/v1", want: false},
		{baseURL: "https://proxy.example.com/mistral/v1", want: false},
		{baseURL: "https://user:secret@api.mistral.ai/v1", want: false},
		{baseURL: "https://api.mistral.ai/v1?foo=bar", want: false},
		{baseURL: "https://api.mistral.ai/custom", want: false},
		{baseURL: "https://api.mistral.ai.evil.example/v1", want: false},
	}

	for _, tt := range tests {
		require.Equalf(t, tt.want, mistralOfficialBaseURL(tt.baseURL), "baseURL=%q", tt.baseURL)
	}
}

func TestMistralQuotaChecker_CustomBaseURLSkipsWhoamiAndQueriesProxyBilling(t *testing.T) {
	checker, router := newMistralTestChecker(func(req *http.Request) (int, string) {
		require.NotEqual(t, "console.mistral.ai", req.URL.Host, "must not send third-party/proxy key to console.mistral.ai")
		require.Equal(t, "proxy.example.com", req.URL.Host)
		require.Equal(t, mistralvibe.DefaultUserAgent, req.Header.Get("User-Agent"))
		switch req.URL.Path {
		case "/mistral/v1/billing/subscription":
			return http.StatusOK, subEDU
		case "/mistral/v1/billing/budget":
			return http.StatusOK, budgetEDU
		default:
			return http.StatusNotFound, `{}`
		}
	})

	ch := &ent.Channel{
		Type:    channel.TypeMistralVibe,
		BaseURL: "https://proxy.example.com/mistral/v1",
		Credentials: objects.ChannelCredentials{
			APIKey: "sk-proxy-vibe",
		},
	}

	quota, err := checker.CheckQuota(context.Background(), ch)
	require.NoError(t, err)
	require.Equal(t, "available", quota.Status)
	require.True(t, quota.Ready)
	require.Zero(t, router.hits["/api/vibe/whoami"])
	require.Equal(t, 1, router.hits["/mistral/v1/billing/subscription"])
	require.Equal(t, 1, router.hits["/mistral/v1/billing/budget"])
	require.Len(t, quota.APIKeyQuotas, 1)
	account := quota.APIKeyQuotas[0].Data
	require.Equal(t, "vibe", account.RawData["budget_pool"])
	require.Equal(t, "EDU", account.RawData["plan_name"])
	require.NotContains(t, account.RawData, "plan_type")
	require.NotContains(t, account.RawData, "budget_group")
	require.Len(t, account.Limits, 1)
	require.InDelta(t, 150.0, *account.Limits[0].PeriodQuota, 1e-6)
}

func TestMistralQuotaChecker_UserAgentMatchesChannelType(t *testing.T) {
	t.Run("mistral_vibe sends Vibe CLI User-Agent on whoami and billing", func(t *testing.T) {
		var observedUAs []string
		var mu sync.Mutex
		baseHandler := mistralFixtureHandler(map[string]string{
			"Bearer sk-vibe": whoamiVibeEDU,
		}, subEDU, budgetEDU)
		checker, _ := newMistralTestChecker(func(req *http.Request) (int, string) {
			mu.Lock()
			observedUAs = append(observedUAs, req.Header.Get("User-Agent"))
			mu.Unlock()
			return baseHandler(req)
		})

		_, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
		require.NoError(t, err)
		require.Len(t, observedUAs, 3)
		for _, ua := range observedUAs {
			require.Equal(t, mistralvibe.DefaultUserAgent, ua)
		}
	})

	t.Run("mistral_studio does not send Vibe CLI User-Agent", func(t *testing.T) {
		var observedUAs []string
		var mu sync.Mutex
		baseHandler := mistralFixtureHandler(map[string]string{
			"Bearer sk-studio": whoamiStudioEDU,
		}, subEDU, budgetEDU)
		checker, _ := newMistralTestChecker(func(req *http.Request) (int, string) {
			mu.Lock()
			observedUAs = append(observedUAs, req.Header.Get("User-Agent"))
			mu.Unlock()
			return baseHandler(req)
		})

		_, err := checker.CheckQuota(context.Background(), mistralStudioTestChannel("sk-studio"))
		require.NoError(t, err)
		require.Len(t, observedUAs, 3)
		for _, ua := range observedUAs {
			require.NotEqual(t, mistralvibe.DefaultUserAgent, ua)
		}
	})
}

func TestMistralQuotaChecker_RejectsRedirects(t *testing.T) {
	t.Run("whoami HTTP downgrade redirect", func(t *testing.T) {
		client := httpclient.NewHttpClientWithClient(&http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "https", req.URL.Scheme, "must not follow redirect")
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": []string{"http://console.mistral.ai/api/vibe/whoami"}},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			}),
		})

		checker := NewMistralQuotaChecker(client)
		_, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
		require.Error(t, err)
		require.ErrorContains(t, err, "refusing redirect for credential-bearing request")
	})

	t.Run("billing HTTPS cross-host redirect", func(t *testing.T) {
		client := httpclient.NewHttpClientWithClient(&http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				require.NotEqual(t, "evil.example", req.URL.Host, "must not follow cross-host redirect")
				if req.URL.Path == "/api/vibe/whoami" {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(whoamiVibeEDU)),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusTemporaryRedirect,
					Header:     http.Header{"Location": []string{"https://evil.example/v1/billing/budget"}},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			}),
		})

		checker := NewMistralQuotaChecker(client)
		_, err := checker.CheckQuota(context.Background(), mistralTestChannel("sk-vibe"))
		require.Error(t, err)
		require.ErrorContains(t, err, "refusing redirect for credential-bearing request")
	})
}
