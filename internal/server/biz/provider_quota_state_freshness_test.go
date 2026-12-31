// 职责: 验证 Codex 配额探测对持久化状态、进程缓存、路由和通知的影响。
// 关联文件:
//
//	internal/server/biz/provider_quota.go
//	internal/server/biz/provider_quota/codex_checker.go
//	internal/server/biz/provider_quota/routing.go
//
// 注意事项:
//
//	缓存是进程内状态，种子行必须在创建 service 前写入；断言需同时比对数据库与缓存。
//	“临时失败保留旧 exhausted”是既有观测语义，不能当作已恢复。
package biz

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/looplj/axonhub/llm/httpclient"
)

type codexQuotaTransportFunc func(*http.Request) (*http.Response, error)

func (f codexQuotaTransportFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func codexQuotaStatusResponse(statusCode int) codexQuotaTransportFunc {
	return func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: statusCode,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"error":"upstream rejected the request"}`)),
		}, nil
	}
}

func buildCodexQuotaServiceTestJWT(t *testing.T) string {
	t.Helper()

	token := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_quota_state_freshness",
		},
	})

	signed, err := token.SignedString(jwt.UnsafeAllowNoneSignatureType)
	require.NoError(t, err)

	return signed
}

// newCodexCredentialTestChannel creates an OAuth-backed Codex channel so the
// usage checker reaches the HTTP probe instead of failing on missing credentials.
func newCodexCredentialTestChannel(t *testing.T, ctx context.Context, client *ent.Client) *ent.Channel {
	t.Helper()

	ch := createProviderQuotaCollectionChannel(t, ctx, client, "Codex", channel.TypeCodex)
	require.NoError(t, client.Channel.UpdateOne(ch).
		SetCredentials(objects.ChannelCredentials{
			OAuth: &objects.OAuthCredentials{AccessToken: buildCodexQuotaServiceTestJWT(t)},
		}).
		Exec(ctx))

	return ch
}

func seedExhaustedCodexQuotaRow(t *testing.T, ctx context.Context, client *ent.Client, channelID int, nextResetAt time.Time) {
	t.Helper()

	seedQuotaRow(t, ctx, client, channelID, providerquotastatus.ProviderTypeCodex, providerquotastatus.StatusExhausted, map[string]any{
		"plan_type": "plus",
		"_limits": encodeQuotaLimits([]provider_quota.QuotaLimitStatus{{
			Type:        provider_quota.QuotaLimitTypeToken,
			Status:      string(providerquotastatus.StatusExhausted),
			UsageRatio:  1,
			Ready:       false,
			NextResetAt: &nextResetAt,
			Window:      provider_quota.QuotaWindow5h,
		}}),
	})
	affected, err := client.ProviderQuotaStatus.Update().
		Where(providerquotastatus.ChannelIDEQ(channelID)).
		SetNextResetAt(nextResetAt).
		Save(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, affected)
}

func TestProviderQuotaService_LoadQuotaCachePreservesNextResetAt(t *testing.T) {
	service, _, ctx, client := setupProviderQuotaCollectionService(t)
	defer client.Close()

	ch := newCodexCredentialTestChannel(t, ctx, client)
	staleResetAt := time.Now().Add(-time.Hour).Truncate(time.Second)
	seedExhaustedCodexQuotaRow(t, ctx, client, ch.ID, staleResetAt)

	service.loadQuotaCache(ctx)

	cached := service.GetQuotaStatus(ctx, ch.ID)
	require.NotNil(t, cached)
	require.NotNil(t, cached.NextResetAt)
	require.True(t, cached.NextResetAt.Equal(staleResetAt))
	require.Len(t, cached.Limits, 1)
	require.NotNil(t, cached.Limits[0].NextResetAt)
	require.True(t, cached.Limits[0].NextResetAt.Equal(staleResetAt))

	state, _ := provider_quota.EvaluateQuotaRoutingWithReset(
		cached.Limits,
		string(cached.Status),
		cached.NextResetAt,
		cached.ProviderType,
		provider_quota.QuotaLimitTypeToken,
		time.Now(),
	)
	require.Equal(t, provider_quota.RoutingOpen, state)
}

func TestCheckChannelQuota_CodexCreditsKeepExhaustedRouting(t *testing.T) {
	svc, _, ctx, client := setupProviderQuotaCollectionService(t)
	defer client.Close()

	ch := newCodexCredentialTestChannel(t, ctx, client)
	loaded := client.Channel.GetX(ctx, ch.ID)
	transport := codexQuotaTransportFunc(func(req *http.Request) (*http.Response, error) {
		var body string
		switch req.URL.Path {
		case "/backend-api/wham/usage":
			body = `{
				"rate_limit":{"allowed":false,"limit_reached":true,"primary_window":{"used_percent":100}},
				"credits":{"has_credits":true,"unlimited":false,"balance":"12.3456"}
			}`
		case "/backend-api/wham/rate-limit-reset-credits":
			body = `{"credits":[],"available_count":0}`
		default:
			t.Fatalf("unexpected quota request: %s", req.URL.Path)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})
	svc.checkers["codex"] = provider_quota.NewCodexQuotaChecker(
		httpclient.NewHttpClientWithClient(&http.Client{Transport: transport}),
	)
	now := time.Now()
	svc.checkChannelQuota(ctx, quotaCheckGroup{channels: []*ent.Channel{loaded}}, now)

	persisted, err := client.ProviderQuotaStatus.Query().Only(ctx)
	require.NoError(t, err)
	require.Equal(t, providerquotastatus.StatusExhausted, persisted.Status)
	require.False(t, persisted.Ready)
	require.Equal(t, map[string]any{"has_credits": true, "unlimited": false, "balance": "12.3456"}, persisted.QuotaData["credits"])
	require.Equal(t, map[string]any{"supported": true, "resets": []any{}}, persisted.QuotaData["_resets"])
	require.NotContains(t, persisted.QuotaData, "_balances")

	cached := svc.GetQuotaStatus(ctx, ch.ID)
	require.NotNil(t, cached)
	require.Equal(t, persisted.Status, cached.Status)
	require.False(t, cached.Ready)
	require.Len(t, cached.Limits, 1)
	state, _ := provider_quota.EvaluateQuotaRouting(cached.Limits, string(cached.Status), provider_quota.QuotaLimitTypeToken, now)
	require.Equal(t, provider_quota.RoutingExhausted, state)

	svc.quotaCache.Delete(ch.ID)
	svc.loadQuotaCache(ctx)
	require.Equal(t, cached, svc.GetQuotaStatus(ctx, ch.ID))
}

// TestCheckChannelQuota_Codex401DemotesStaleExhaustedWithoutRecovery covers the
// credential-expiry path end to end: the checker sees HTTP 401, the service
// demotes the previously exhausted row to unknown everywhere, drops the old
// limits and reset, and does not report a quota recovery.
func TestCheckChannelQuota_Codex401DemotesStaleExhaustedWithoutRecovery(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	ch := newCodexCredentialTestChannel(t, ctx, client)

	oldResetAt := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	seedExhaustedCodexQuotaRow(t, ctx, client, ch.ID, oldResetAt)

	svc, notifications, requery := newTestQuotaWebhookHarness(t, client)
	svc.checkers["codex"] = provider_quota.NewCodexQuotaChecker(
		httpclient.NewHttpClientWithClient(&http.Client{Transport: codexQuotaStatusResponse(http.StatusUnauthorized)}),
	)

	loaded := requery(ch)
	svc.checkChannelQuota(ctx, quotaCheckGroup{channels: []*ent.Channel{loaded}}, time.Now())

	persisted, err := client.ProviderQuotaStatus.Query().
		Where(providerquotastatus.ChannelIDEQ(ch.ID)).
		Only(ctx)
	require.NoError(t, err)
	require.Equal(t, providerquotastatus.StatusUnknown, persisted.Status)
	require.False(t, persisted.Ready)
	require.Equal(t, "exhausted", persisted.QuotaData["_previous_status"])
	require.Equal(t, "check_failed", persisted.QuotaData["error_code"])
	require.NotContains(t, persisted.QuotaData, "_limits",
		"stale limits must not survive a dead credential")
	require.Nil(t, persisted.NextResetAt, "a stale reset must not keep pretending to be a live quota window")

	cached := svc.GetQuotaStatus(ctx, ch.ID)
	require.NotNil(t, cached)
	require.Equal(t, providerquotastatus.StatusUnknown, cached.Status)
	require.False(t, cached.Ready)
	require.Empty(t, cached.Limits, "the cache must drop limits together with the database row")
	require.Equal(t, "exhausted", cached.LastKnownStatus)
	require.Equal(t, persisted.Status.String(), cached.Status.String(), "database and cache must agree")

	expectNoQuotaWebhook(t, notifications)
}

// TestCheckChannelQuota_CodexTransientFailureKeepsExhausted pins the existing
// observation semantics: a 5xx probe failure is not a credential problem and
// must not silently turn the channel back into an available or unknown quota.
func TestCheckChannelQuota_CodexTransientFailureKeepsExhausted(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	ch := newCodexCredentialTestChannel(t, ctx, client)

	oldResetAt := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	seedExhaustedCodexQuotaRow(t, ctx, client, ch.ID, oldResetAt)

	svc, notifications, requery := newTestQuotaWebhookHarness(t, client)
	svc.checkers["codex"] = provider_quota.NewCodexQuotaChecker(
		httpclient.NewHttpClientWithClient(&http.Client{Transport: codexQuotaStatusResponse(http.StatusInternalServerError)}),
	)

	loaded := requery(ch)
	svc.checkChannelQuota(ctx, quotaCheckGroup{channels: []*ent.Channel{loaded}}, time.Now())

	persisted, err := client.ProviderQuotaStatus.Query().
		Where(providerquotastatus.ChannelIDEQ(ch.ID)).
		Only(ctx)
	require.NoError(t, err)
	require.Equal(t, providerquotastatus.StatusExhausted, persisted.Status)
	require.False(t, persisted.Ready)
	require.Equal(t, "check_failed", persisted.QuotaData["error_code"])
	require.EqualValues(t, 1, persisted.QuotaData["error_count"])
	require.Contains(t, persisted.QuotaData, "_limits", "a transient failure keeps the observed limits")
	require.NotNil(t, persisted.NextResetAt)
	require.True(t, persisted.NextResetAt.Equal(oldResetAt))

	cached := svc.GetQuotaStatus(ctx, ch.ID)
	require.NotNil(t, cached)
	require.Equal(t, providerquotastatus.StatusExhausted, cached.Status)
	require.False(t, cached.Ready)
	require.Len(t, cached.Limits, 1)
	require.Equal(t, persisted.Status.String(), cached.Status.String(), "database and cache must agree")
	require.NotNil(t, cached.NextResetAt)
	require.True(t, cached.NextResetAt.Equal(oldResetAt))

	// Time passes beyond the preserved reset time: routing admits the channel,
	// and the same decision holds after the cache is reloaded from the DB.
	afterReset := oldResetAt.Add(time.Minute)
	state, _ := provider_quota.EvaluateQuotaRoutingWithReset(
		cached.Limits,
		string(cached.Status),
		cached.NextResetAt,
		cached.ProviderType,
		provider_quota.QuotaLimitTypeToken,
		afterReset,
	)
	require.Equal(t, provider_quota.RoutingOpen, state)

	svc.quotaCache.Delete(ch.ID)
	svc.loadQuotaCache(ctx)
	reloaded := svc.GetQuotaStatus(ctx, ch.ID)
	require.NotNil(t, reloaded)
	state, _ = provider_quota.EvaluateQuotaRoutingWithReset(
		reloaded.Limits,
		string(reloaded.Status),
		reloaded.NextResetAt,
		reloaded.ProviderType,
		provider_quota.QuotaLimitTypeToken,
		afterReset,
	)
	require.Equal(t, provider_quota.RoutingOpen, state)

	expectNoQuotaWebhook(t, notifications)
}
