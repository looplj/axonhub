// 职责: 验证 Codex 配额探测对持久化状态、进程缓存、路由和通知的影响。
// 关联文件:
//
//	internal/server/biz/provider_quota.go
//	internal/server/biz/provider_quota_codex.go
//	internal/server/biz/channel.go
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
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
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

func buildCodexQuotaServiceTestJWT(t *testing.T, account, tokenID string) string {
	t.Helper()

	token := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"jti": tokenID,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": account,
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
			OAuth: &objects.OAuthCredentials{AccessToken: buildCodexQuotaServiceTestJWT(t, "acct_quota_state_freshness", "original")},
		}).
		Exec(ctx))

	return ch
}

func seedExhaustedCodexQuotaRow(t *testing.T, ctx context.Context, client *ent.Client, channelID int, nextResetAt time.Time) {
	t.Helper()

	seedQuotaRow(t, ctx, client, channelID, providerquotastatus.ProviderTypeCodex, providerquotastatus.StatusExhausted, map[string]any{
		"plan_type": "plus",
		"_limits": []provider_quota.QuotaLimitStatus{{
			Type:        provider_quota.QuotaLimitTypeToken,
			Status:      string(providerquotastatus.StatusExhausted),
			UsageRatio:  1,
			Ready:       false,
			NextResetAt: &nextResetAt,
			Window:      provider_quota.QuotaWindow5h,
		}},
	})
	affected, err := client.ProviderQuotaStatus.Update().
		Where(providerquotastatus.ChannelIDEQ(channelID)).
		SetNextResetAt(nextResetAt).
		Save(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, affected)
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
	require.True(t, cached.CodexCreditsAvailable(loaded, now))
	// The score for a credit-funded attempt has no clock-based pressure.
	scoring := svc.GetQuotaStatus(WithCodexCreditScoring(ctx, ch.ID), ch.ID)
	require.Empty(t, scoring.Limits)
	require.Equal(t, providerquotastatus.StatusExhausted, scoring.Status)
	require.False(t, scoring.Ready)
	require.Len(t, svc.GetQuotaStatus(WithCodexCreditScoring(ctx, ch.ID+1), ch.ID).Limits, 1)
	require.Len(t, svc.GetQuotaStatus(ctx, ch.ID).Limits, 1)
	require.True(t, cached.CodexCreditsAvailable(loaded, now.Add(svc.getCheckInterval())))
	require.False(t, cached.CodexCreditsAvailable(loaded, now.Add(2*svc.getCheckInterval())))
	view := cached.CodexQuotaDataForDisplay(persisted.QuotaData)
	require.Equal(t, cached.CodexCredits.ValidUntil.UTC().Format(time.RFC3339Nano), view[codexGrantExpiryField])
	require.NotContains(t, persisted.QuotaData, codexGrantAccountField)
	require.NotContains(t, persisted.QuotaData, codexGrantExpiryField)
	require.Len(t, cached.Limits, 1)
	state, _ := provider_quota.EvaluateQuotaRouting(cached.Limits, string(cached.Status), provider_quota.QuotaLimitTypeToken, now)
	require.Equal(t, provider_quota.RoutingExhausted, state)

	// A clean restart must preserve the plan and balance, but the new
	// process must observe the credits itself before using them.
	restarted := NewProviderQuotaService(ProviderQuotaServiceParams{Ent: client, SystemService: svc.SystemService})
	cold := restarted.GetQuotaStatus(ctx, ch.ID)
	require.NotNil(t, cold)
	require.False(t, cold.CodexCreditsAvailable(loaded, now))
	require.Equal(t, persisted.QuotaData, cold.CodexQuotaDataForDisplay(persisted.QuotaData))
	withoutCredits := *cached
	withoutCredits.CodexCredits = CodexCreditStatus{}
	require.Equal(t, &withoutCredits, cold)
	restarted.checkers["codex"] = svc.checkers["codex"]
	restarted.checkChannelQuota(ctx, quotaCheckGroup{channels: []*ent.Channel{loaded}}, now)
	require.True(t, restarted.GetQuotaStatus(ctx, ch.ID).CodexCreditsAvailable(loaded, now))

	// Transient failures retain the balance for display, but the retry deadline
	// must never renew eligibility, even after a cache reload.
	loaded.Edges.ProviderQuotaStatus = persisted
	svc.checkers["codex"] = provider_quota.NewCodexQuotaChecker(
		httpclient.NewHttpClientWithClient(&http.Client{Transport: codexQuotaStatusResponse(http.StatusServiceUnavailable)}),
	)
	svc.checkChannelQuota(ctx, quotaCheckGroup{channels: []*ent.Channel{loaded}}, now)
	failed := client.ProviderQuotaStatus.Query().OnlyX(ctx)
	require.Equal(t, persisted.QuotaData["credits"], failed.QuotaData["credits"])
	require.NotContains(t, failed.QuotaData, codexGrantExpiryField)
	require.NotContains(t, failed.QuotaData, codexGrantAccountField)
	require.False(t, svc.GetQuotaStatus(ctx, ch.ID).CodexCreditsAvailable(loaded, now))
	svc.loadQuotaCache(ctx)
	require.False(t, svc.GetQuotaStatus(ctx, ch.ID).CodexCreditsAvailable(loaded, now))

	// A subsequent successful refresh restores eligibility without changing
	// the subscription status or requiring a process restart.
	loaded.Edges.ProviderQuotaStatus = failed
	svc.checkers["codex"] = provider_quota.NewCodexQuotaChecker(
		httpclient.NewHttpClientWithClient(&http.Client{Transport: transport}),
	)
	svc.checkChannelQuota(ctx, quotaCheckGroup{channels: []*ent.Channel{loaded}}, now)
	require.True(t, svc.GetQuotaStatus(ctx, ch.ID).CodexCreditsAvailable(loaded, now))
}

func TestManualCheck_CodexCreditRevocationPrecedesPersistence(t *testing.T) {
	for _, tc := range []struct {
		name      string
		upstream  int
		failWrite bool
	}{
		{"upstream failure and database failure", http.StatusServiceUnavailable, true},
		{"zero balance and database failure", http.StatusOK, true},
		{"upstream failure and canceled request", http.StatusServiceUnavailable, false},
		{"zero balance and canceled request", http.StatusOK, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, ctx, client := setupProviderQuotaCollectionService(t)
			defer client.Close()
			ch := newCodexCredentialTestChannel(t, ctx, client)
			ch = client.Channel.GetX(ctx, ch.ID)
			now := time.Now()
			fresh := provider_quota.QuotaData{
				Status:  "exhausted",
				RawData: map[string]any{"credits": map[string]any{"has_credits": true, "balance": "2"}},
				Limits:  []provider_quota.QuotaLimitStatus{provider_quota.NewTokenLimitStatus("exhausted", 1, nil)},
			}
			svc.saveQuotaStatus(ctx, ch, "codex", "", fresh, now, false)
			before, _ := svc.quotaCache.Load(ch.ID)
			require.True(t, before.(*QuotaChannelStatus).CodexCreditsAvailable(ch, now))
			revoked := svc.GetQuotaStatus(ctx, ch.ID)
			revoked.CodexCredits = CodexCreditStatus{}

			pollCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			transport := codexQuotaTransportFunc(func(req *http.Request) (*http.Response, error) {
				if !tc.failWrite {
					cancel()
				}
				if tc.upstream != http.StatusOK {
					return codexQuotaStatusResponse(tc.upstream)(req)
				}
				body := `{
					"rate_limit":{"limit_reached":true,"primary_window":{"used_percent":100}},
					"credits":{"has_credits":true,"balance":"0"}
				}`
				if req.URL.Path == "/backend-api/wham/rate-limit-reset-credits" {
					assert.Equal(t, revoked, svc.GetQuotaStatus(ctx, ch.ID), "the optional reset lookup may block")
					body = `{"credits":[]}`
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
			failWrite := tc.failWrite
			writes := 0
			client.ProviderQuotaStatus.Use(func(next ent.Mutator) ent.Mutator {
				return ent.MutateFunc(func(saveCtx context.Context, m ent.Mutation) (ent.Value, error) {
					writes++
					assert.NoError(t, saveCtx.Err())
					_, bounded := saveCtx.Deadline()
					assert.True(t, bounded)
					assert.False(t, svc.GetQuotaStatus(ctx, ch.ID).CodexCreditsAvailable(ch, now))
					if failWrite {
						return nil, errors.New("quota write failed")
					}
					return next.Mutate(saveCtx, m)
				})
			})

			svc.ManualCheck(pollCtx)
			require.Equal(t, 1, writes)
			require.True(t, before.(*QuotaChannelStatus).CodexCreditsAvailable(ch, now), "do not mutate a published snapshot")
			row := client.ProviderQuotaStatus.Query().OnlyX(ctx)
			if tc.failWrite {
				require.Equal(t, fresh.RawData["credits"], row.QuotaData["credits"])
				require.Equal(t, revoked, svc.GetQuotaStatus(ctx, ch.ID))
			} else {
				require.ErrorIs(t, pollCtx.Err(), context.Canceled)
			}
			require.NotContains(t, row.QuotaData, codexGrantExpiryField)
			require.NotContains(t, row.QuotaData, codexGrantAccountField)
			svc.loadQuotaCache(ctx)
			require.Equal(t, providerquotastatus.StatusExhausted, svc.GetQuotaStatus(ctx, ch.ID).Status)
			require.False(t, svc.GetQuotaStatus(ctx, ch.ID).CodexCreditsAvailable(ch, now))

			// A new positive observation only grants access after its write succeeds.
			failWrite = true
			svc.saveQuotaStatus(ctx, ch, "codex", "", fresh, now, false)
			require.False(t, svc.GetQuotaStatus(ctx, ch.ID).CodexCreditsAvailable(ch, now))
			failWrite = false
			svc.saveQuotaStatus(ctx, ch, "codex", "", fresh, now, false)
			require.True(t, svc.GetQuotaStatus(ctx, ch.ID).CodexCreditsAvailable(ch, now))
		})
	}
}

func TestCodexCreditsBoundToQuotaAccount(t *testing.T) {
	svc, _, ctx, client := setupProviderQuotaCollectionService(t)
	defer client.Close()
	channels := newTestChannelService(client)
	channels.SetChannelProviderQuotaInvalidator(svc)
	ch := newCodexCredentialTestChannel(t, ctx, client)
	loaded := client.Channel.GetX(ctx, ch.ID)
	now := time.Now()

	// PR 1 snapshots can show a balance without proving its age or ownership.
	raw := map[string]any{"credits": map[string]any{"has_credits": true, "balance": "1e-325"}}
	seedQuotaRow(t, ctx, client, ch.ID, providerquotastatus.ProviderTypeCodex, providerquotastatus.StatusExhausted, raw)
	svc.loadQuotaCache(ctx)
	require.False(t, svc.GetQuotaStatus(ctx, ch.ID).CodexCreditsAvailable(loaded, now))
	svc.saveQuotaStatus(ctx, loaded, "codex", "", provider_quota.QuotaData{Status: "exhausted", RawData: raw}, now, false)
	status := svc.GetQuotaStatus(ctx, ch.ID)
	require.True(t, status.CodexCreditsAvailable(loaded, now))

	// Rotation of the same account into legacy auth.json storage preserves
	// the quota. Reauthorization as a different user invalidates it.
	refreshed := buildCodexQuotaServiceTestJWT(t, "acct_quota_state_freshness", "refreshed")
	same, err := channels.UpdateChannel(ctx, ch.ID, &ent.UpdateChannelInput{
		Credentials: &objects.ChannelCredentials{APIKey: `{"access_token":"` + refreshed + `"}`},
	})
	require.NoError(t, err)
	require.True(t, svc.GetQuotaStatus(ctx, ch.ID).CodexCreditsAvailable(same, now))

	other, err := channels.UpdateChannel(ctx, ch.ID, &ent.UpdateChannelInput{
		Credentials: &objects.ChannelCredentials{OAuth: &objects.OAuthCredentials{
			AccessToken: buildCodexQuotaServiceTestJWT(t, "another_account", "other"),
		}},
	})
	require.NoError(t, err)
	require.False(t, status.CodexCreditsAvailable(other, now), "a stale process cache cannot authorize a different account")
	require.Nil(t, svc.GetQuotaStatus(ctx, ch.ID))
	require.Zero(t, client.ProviderQuotaStatus.Query().CountX(ctx))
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

	expectNoQuotaWebhook(t, notifications)
}
