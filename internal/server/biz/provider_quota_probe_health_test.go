// 职责: 验证配额探测健康度与配额观测分离、错误分类脱敏、过期判断与自动禁用渠道重置后主动探测恢复。
// 关联文件:
//   internal/server/biz/provider_quota.go
//   internal/server/biz/provider_quota_account.go
//   internal/server/biz/provider_quota/routing.go
//   internal/server/biz/webhook_notifier.go
// 注意事项:
//   测试使用独立内存 SQLite，覆盖旧行回填、瞬时失败保留观测以及手动禁用不参与自动恢复。

package biz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

func TestClassifyQuotaProbeError_SanitizesAndClassifies(t *testing.T) {
	var syntaxErr *json.SyntaxError
	require.ErrorAs(t, json.Unmarshal([]byte("{bad"), &map[string]any{}), &syntaxErr)

	cases := []struct {
		name      string
		err       error
		wantCode  string
		forbidSub string
	}{
		{
			name:      "invalid credentials sentinel",
			err:       fmt.Errorf("%w: token=sk-secret-123", provider_quota.ErrInvalidCredentials),
			wantCode:  quotaProbeErrorAuthFailed,
			forbidSub: "sk-secret-123",
		},
		{
			name:      "http 401 with secret body",
			err:       &httpclient.Error{StatusCode: http.StatusUnauthorized, Body: []byte(`{"token":"sk-live-secret"}`)},
			wantCode:  quotaProbeErrorAuthFailed,
			forbidSub: "sk-live-secret",
		},
		{
			name:      "http 503 with upstream body",
			err:       &httpclient.Error{StatusCode: http.StatusServiceUnavailable, Body: []byte("<html>internal stacktrace</html>")},
			wantCode:  quotaProbeErrorUpstream5xx,
			forbidSub: "stacktrace",
		},
		{
			name:     "http 429 rate limited",
			err:      &httpclient.Error{StatusCode: http.StatusTooManyRequests},
			wantCode: quotaProbeErrorRateLimited,
		},
		{
			name:     "http 400 client error",
			err:      &httpclient.Error{StatusCode: http.StatusBadRequest},
			wantCode: quotaProbeErrorUpstream4xx,
		},
		{
			name:     "json parse failure",
			err:      syntaxErr,
			wantCode: quotaProbeErrorParseFailed,
		},
		{
			name:     "network timeout",
			err:      context.DeadlineExceeded,
			wantCode: quotaProbeErrorNetworkFailed,
		},
		{
			name:     "missing credentials",
			err:      errors.New("channel has no credentials"),
			wantCode: quotaErrorCodeMissingCredentials,
		},
		{
			name:      "generic failure never leaks message",
			err:       errors.New("Bearer top-secret-bearer-token failed"),
			wantCode:  quotaErrorCodeCheckFailed,
			forbidSub: "top-secret-bearer-token",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, msg := classifyQuotaProbeError(tc.err)
			require.Equal(t, tc.wantCode, code)
			require.NotEmpty(t, msg)
			if tc.forbidSub != "" {
				require.NotContains(t, msg, tc.forbidSub)
			}
		})
	}
}

func TestComputeRecoveryDueAt(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	past := now.Add(-10 * time.Minute)
	soon := now.Add(30 * time.Minute)
	later := now.Add(48 * time.Hour)

	t.Run("non-exhausted status returns nil", func(t *testing.T) {
		due := provider_quota.ComputeRecoveryDueAt("available", []provider_quota.QuotaLimitStatus{
			{Type: provider_quota.QuotaLimitTypeToken, Status: "available", Window: provider_quota.QuotaWindow5h, NextResetAt: &soon},
		}, now)
		require.Nil(t, due)
	})

	t.Run("earliest future exhausted window wins", func(t *testing.T) {
		due := provider_quota.ComputeRecoveryDueAt("exhausted", []provider_quota.QuotaLimitStatus{
			{Type: provider_quota.QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: provider_quota.QuotaWindow7d, NextResetAt: &later},
			{Type: provider_quota.QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: provider_quota.QuotaWindow5h, NextResetAt: &soon},
		}, now)
		require.NotNil(t, due)
		require.True(t, due.Equal(soon))
	})

	t.Run("5h past and 7d future returns 7d", func(t *testing.T) {
		due := provider_quota.ComputeRecoveryDueAt("exhausted", []provider_quota.QuotaLimitStatus{
			{Type: provider_quota.QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: provider_quota.QuotaWindow5h, NextResetAt: &past},
			{Type: provider_quota.QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: provider_quota.QuotaWindow7d, NextResetAt: &later},
		}, now)
		require.NotNil(t, due)
		require.True(t, due.Equal(later))
	})

	t.Run("missing reset time on any exhausted window returns nil", func(t *testing.T) {
		due := provider_quota.ComputeRecoveryDueAt("exhausted", []provider_quota.QuotaLimitStatus{
			{Type: provider_quota.QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: provider_quota.QuotaWindow5h, NextResetAt: &soon},
			{Type: provider_quota.QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: provider_quota.QuotaWindow7d, NextResetAt: nil},
		}, now)
		require.Nil(t, due)
	})

	t.Run("exhausted balance or credits limit returns nil", func(t *testing.T) {
		due := provider_quota.ComputeRecoveryDueAt("exhausted", []provider_quota.QuotaLimitStatus{
			{Type: provider_quota.QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Window: provider_quota.QuotaWindowCredits, NextResetAt: &soon},
		}, now)
		require.Nil(t, due)
	})
}

func TestProviderQuotaService_TransientFailurePreservesObservationAndSetsProbeError(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	ch := newCodexCredentialTestChannel(t, ctx, client)
	svc, notifications, requery := newTestQuotaWebhookHarness(t, client)

	t0 := time.Now().UTC().Truncate(time.Second)
	resetAt := t0.Add(2 * time.Hour)

	// 1. Genuine exhaustion probe succeeds.
	svc.saveQuotaStatus(ctx, requery(ch), "codex", "", provider_quota.QuotaData{
		Status:       "exhausted",
		Ready:        false,
		ProviderType: "codex",
		NextResetAt:  &resetAt,
		Limits: []provider_quota.QuotaLimitStatus{{
			Type:        provider_quota.QuotaLimitTypeToken,
			Status:      "exhausted",
			UsageRatio:  1,
			Ready:       false,
			Window:      provider_quota.QuotaWindow5h,
			NextResetAt: &resetAt,
		}},
	}, t0, false)

	persisted, err := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(ch.ID)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, providerquotastatus.StatusExhausted, persisted.Status)
	require.Equal(t, providerquotastatus.ProbeStatusHealthy, persisted.ProbeStatus)
	require.NotNil(t, persisted.LastSuccessAt)
	require.True(t, persisted.LastSuccessAt.Equal(t0))
	require.NotNil(t, persisted.QuotaRecoveryDueAt)
	require.True(t, persisted.QuotaRecoveryDueAt.Equal(resetAt))
	require.Equal(t, 0, persisted.ConsecutiveFailures)
	require.Empty(t, persisted.LastErrorCode)

	// 2. Transient 5xx probe fails: observation stays intact, probe health reports error.
	t1 := t0.Add(5 * time.Minute)
	svc.saveQuotaError(ctx, requery(ch), "codex", "", &httpclient.Error{
		StatusCode: http.StatusBadGateway,
		Body:       []byte("secret upstream error body"),
	}, 1, t1, nil)

	persisted, err = client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(ch.ID)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, providerquotastatus.StatusExhausted, persisted.Status)
	require.False(t, persisted.Ready)
	require.Equal(t, providerquotastatus.ProbeStatusError, persisted.ProbeStatus)
	require.NotNil(t, persisted.LastSuccessAt)
	require.True(t, persisted.LastSuccessAt.Equal(t0), "transient failure must preserve last_success_at")
	require.NotNil(t, persisted.LastProbeAt)
	require.True(t, persisted.LastProbeAt.Equal(t1))
	require.NotNil(t, persisted.LastErrorAt)
	require.True(t, persisted.LastErrorAt.Equal(t1))
	require.Equal(t, quotaProbeErrorUpstream5xx, persisted.LastErrorCode)
	require.NotContains(t, persisted.LastErrorMessage, "secret")
	require.Equal(t, 1, persisted.ConsecutiveFailures)
	require.Contains(t, persisted.QuotaData, "_limits")
	require.NotNil(t, persisted.NextResetAt)
	require.True(t, persisted.NextResetAt.Equal(resetAt))

	cached := svc.GetQuotaStatus(ctx, ch.ID)
	require.NotNil(t, cached)
	require.Equal(t, providerquotastatus.StatusExhausted, cached.Status)
	require.Equal(t, providerquotastatus.ProbeStatusError, cached.ProbeStatus)
	require.Equal(t, quotaProbeErrorUpstream5xx, cached.LastErrorCode)
	require.False(t, cached.IsObservationStale(t1))
	// After reset passes, stale and error are independent signals.
	require.True(t, cached.IsObservationStale(resetAt.Add(time.Minute)))
	require.Equal(t, providerquotastatus.ProbeStatusError, cached.EffectiveProbeStatus(resetAt.Add(time.Minute)))

	expectNoQuotaWebhook(t, notifications)

	// 3. Recovery probe succeeds: probe health returns to healthy and clears errors.
	t2 := resetAt.Add(time.Minute)
	svc.saveQuotaStatus(ctx, requery(ch), "codex", "", provider_quota.QuotaData{
		Status:       "available",
		Ready:        true,
		ProviderType: "codex",
	}, t2, false)

	persisted, err = client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(ch.ID)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, providerquotastatus.StatusAvailable, persisted.Status)
	require.Equal(t, providerquotastatus.ProbeStatusHealthy, persisted.ProbeStatus)
	require.NotNil(t, persisted.LastSuccessAt)
	require.True(t, persisted.LastSuccessAt.Equal(t2))
	require.Equal(t, 0, persisted.ConsecutiveFailures)
	require.Empty(t, persisted.LastErrorCode)
	require.Empty(t, persisted.LastErrorMessage)
	require.Nil(t, persisted.QuotaRecoveryDueAt)

	expectQuotaWebhook(t, notifications, EventProviderQuotaRecovered, "exhausted", "available")
}

func TestProviderQuotaService_FirstFailureVsInvalidCredentials(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	chFirst := createProviderQuotaCollectionChannel(t, ctx, client, "Codex First Failure", channel.TypeCodex)
	chAuth := createProviderQuotaCollectionChannel(t, ctx, client, "Codex Invalid Creds", channel.TypeCodex)
	svc, _, requery := newTestQuotaWebhookHarness(t, client)

	t0 := time.Now().UTC().Truncate(time.Second)

	// First-ever failure leaves last_success_at nil and marks probe_status=error.
	svc.saveQuotaError(ctx, requery(chFirst), "codex", "", context.DeadlineExceeded, 1, t0, nil)
	firstRow, err := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(chFirst.ID)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, providerquotastatus.StatusUnknown, firstRow.Status)
	require.Equal(t, providerquotastatus.ProbeStatusError, firstRow.ProbeStatus)
	require.Nil(t, firstRow.LastSuccessAt)
	require.Equal(t, quotaProbeErrorNetworkFailed, firstRow.LastErrorCode)
	require.Equal(t, 1, firstRow.ConsecutiveFailures)

	// Invalid credentials after prior success sets status=unknown, probe_status=error, auth_failed, and preserves last_success_at.
	svc.saveQuotaStatus(ctx, requery(chAuth), "codex", "", provider_quota.QuotaData{
		Status:       "exhausted",
		Ready:        false,
		ProviderType: "codex",
	}, t0, false)
	t1 := t0.Add(time.Minute)
	svc.saveQuotaError(ctx, requery(chAuth), "codex", "", fmt.Errorf("%w: 401", provider_quota.ErrInvalidCredentials), 1, t1, nil)
	authRow, err := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(chAuth.ID)).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, providerquotastatus.StatusUnknown, authRow.Status)
	require.Equal(t, providerquotastatus.ProbeStatusError, authRow.ProbeStatus)
	require.Equal(t, quotaProbeErrorAuthFailed, authRow.LastErrorCode)
	require.NotNil(t, authRow.LastSuccessAt)
	require.True(t, authRow.LastSuccessAt.Equal(t0))
	require.Nil(t, authRow.QuotaRecoveryDueAt)
}

func TestProviderQuotaService_ActiveRecoveryProbingAfterReset(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	svc, _, requery := newTestQuotaWebhookHarness(t, client)
	svc.checkInterval = time.Hour

	t0 := time.Now().UTC().Truncate(time.Second)
	resetAt := t0.Add(10 * time.Minute)
	autoDisabledAt := t0

	// Quota-auto-disabled channel (all keys disabled by quota).
	autoDisabledCh, err := client.Channel.Create().
		SetName("Quota Auto Disabled").
		SetType(channel.TypeOpencodeGo).
		SetStatus(channel.StatusDisabled).
		SetAutoDisabledAt(autoDisabledAt).
		SetErrorMessage(fmt.Sprintf("%s (last error: 0)", allKeysDisabledErrorPrefix)).
		SetDisabledAPIKeys([]objects.DisabledAPIKey{{
			Key:           "key-1",
			DisabledAt:    autoDisabledAt,
			ErrorCode:     0,
			Reason:        quotaKeyDisabledReason,
			QuotaDisabled: true,
		}}).
		SetCredentials(objects.ChannelCredentials{APIKey: "key-1"}).
		SetSupportedModels([]string{"test-model"}).
		SetDefaultTestModel("test-model").
		Save(ctx)
	require.NoError(t, err)

	// Manually disabled channel must never participate in active recovery probing.
	manualDisabledCh, err := client.Channel.Create().
		SetName("Manually Disabled").
		SetType(channel.TypeOpencodeGo).
		SetStatus(channel.StatusDisabled).
		SetCredentials(objects.ChannelCredentials{APIKey: "key-2"}).
		SetSupportedModels([]string{"test-model"}).
		SetDefaultTestModel("test-model").
		Save(ctx)
	require.NoError(t, err)
	require.False(t, isQuotaPollableChannel(manualDisabledCh))
	require.False(t, isQuotaAutoDisabledChannel(manualDisabledCh))

	// Save exhausted observation: next_check_at must be clamped to resetAt + jitter (< t0 + 1h).
	svc.saveQuotaStatus(ctx, requery(autoDisabledCh), "opencode_go", "", provider_quota.QuotaData{
		Status:       "exhausted",
		Ready:        false,
		ProviderType: "opencode_go",
		NextResetAt:  &resetAt,
		Limits: []provider_quota.QuotaLimitStatus{{
			Type:        provider_quota.QuotaLimitTypeToken,
			Status:      "exhausted",
			UsageRatio:  1,
			Ready:       false,
			Window:      provider_quota.QuotaWindow5h,
			NextResetAt: &resetAt,
		}},
	}, t0, false)

	jitter := quotaRecoveryJitter(autoDisabledCh.ID, resetAt)
	require.GreaterOrEqual(t, jitter, minQuotaRecoveryJitter)
	require.LessOrEqual(t, jitter, maxQuotaRecoveryJitter)
	expectedProbeAt := resetAt.Add(jitter)

	row, err := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(autoDisabledCh.ID)).Only(ctx)
	require.NoError(t, err)
	require.NotNil(t, row.QuotaRecoveryDueAt)
	require.True(t, row.QuotaRecoveryDueAt.Equal(resetAt))
	require.True(t, row.NextCheckAt.Equal(expectedProbeAt), "expected next_check_at=%s, got=%s", expectedProbeAt, row.NextCheckAt)

	// Transient failure before reset with long backoff still clamps next_check_at to resetAt + jitter.
	tBeforeReset := t0.Add(5 * time.Minute)
	svc.saveQuotaError(ctx, requery(autoDisabledCh), "opencode_go", "", &httpclient.Error{StatusCode: http.StatusInternalServerError}, 3, tBeforeReset, nil)
	row, err = client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(autoDisabledCh.ID)).Only(ctx)
	require.NoError(t, err)
	require.True(t, row.NextCheckAt.Equal(expectedProbeAt), "backoff must not miss recovery window")
	require.Equal(t, providerquotastatus.StatusExhausted, row.Status)
	require.Equal(t, providerquotastatus.ProbeStatusError, row.ProbeStatus)

	loaded := requery(autoDisabledCh)
	require.False(t, quotaCheckGroupIsDue(quotaCheckGroup{channels: []*ent.Channel{loaded}}, expectedProbeAt.Add(-time.Second)))
	require.True(t, quotaCheckGroupIsDue(quotaCheckGroup{channels: []*ent.Channel{loaded}}, expectedProbeAt))

	// If the active recovery probe at resetAt + jitter FAILS, channel stays disabled,
	// snapshot is preserved, and subsequent retries follow backoff instead of hot-looping.
	svc.saveQuotaError(ctx, loaded, "opencode_go", "", &httpclient.Error{StatusCode: http.StatusBadGateway}, 4, expectedProbeAt, nil)
	reloadedAfterFail := requery(autoDisabledCh)
	require.Equal(t, channel.StatusDisabled, reloadedAfterFail.Status)
	require.Equal(t, providerquotastatus.StatusExhausted, reloadedAfterFail.Edges.ProviderQuotaStatus.Status)
	require.Equal(t, providerquotastatus.ProbeStatusError, reloadedAfterFail.Edges.ProviderQuotaStatus.ProbeStatus)
	require.NotNil(t, reloadedAfterFail.Edges.ProviderQuotaStatus.NextResetAt)
	require.True(t, reloadedAfterFail.Edges.ProviderQuotaStatus.NextResetAt.Equal(resetAt))
	require.True(t, reloadedAfterFail.Edges.ProviderQuotaStatus.NextCheckAt.After(expectedProbeAt))
	require.False(t, quotaCheckGroupIsDue(quotaCheckGroup{channels: []*ent.Channel{reloadedAfterFail}}, expectedProbeAt.Add(time.Second)))
}

func TestNormalizeProviderQuotaStatusForRead_LegacyAndStale(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	past := now.Add(-10 * time.Minute)
	future := now.Add(48 * time.Hour)

	t.Run("legacy row with error_code backfills probe_status=error without faking last_success_at", func(t *testing.T) {
		legacy := &ent.ProviderQuotaStatus{
			ProviderType: providerquotastatus.ProviderTypeCodex,
			Status:       providerquotastatus.StatusExhausted,
			ProbeStatus:  providerquotastatus.ProbeStatusHealthy,
			QuotaData: map[string]any{
				"error_code":  "check_failed",
				"error_count": float64(2),
			},
		}

		out := NormalizeProviderQuotaStatusForRead(legacy, now)
		require.Equal(t, providerquotastatus.ProbeStatusError, out.ProbeStatus)
		require.Equal(t, "check_failed", out.LastErrorCode)
		require.Equal(t, 2, out.ConsecutiveFailures)
		require.Nil(t, out.LastSuccessAt)
	})

	t.Run("expired exhausted codex observation becomes stale", func(t *testing.T) {
		row := &ent.ProviderQuotaStatus{
			ProviderType: providerquotastatus.ProviderTypeCodex,
			Status:       providerquotastatus.StatusExhausted,
			ProbeStatus:  providerquotastatus.ProbeStatusHealthy,
			QuotaData: map[string]any{
				"_limits": encodeQuotaLimits([]provider_quota.QuotaLimitStatus{{
					Type:        provider_quota.QuotaLimitTypeToken,
					Status:      "exhausted",
					UsageRatio:  1,
					Window:      provider_quota.QuotaWindow5h,
					NextResetAt: &past,
				}}),
			},
		}

		out := NormalizeProviderQuotaStatusForRead(row, now)
		require.Equal(t, providerquotastatus.ProbeStatusStale, out.ProbeStatus)
	})

	t.Run("5h expired but 7d still exhausted stays healthy (not stale)", func(t *testing.T) {
		row := &ent.ProviderQuotaStatus{
			ProviderType: providerquotastatus.ProviderTypeCodex,
			Status:       providerquotastatus.StatusExhausted,
			ProbeStatus:  providerquotastatus.ProbeStatusHealthy,
			QuotaData: map[string]any{
				"_limits": encodeQuotaLimits([]provider_quota.QuotaLimitStatus{
					{
						Type:        provider_quota.QuotaLimitTypeToken,
						Status:      "exhausted",
						UsageRatio:  1,
						Window:      provider_quota.QuotaWindow5h,
						NextResetAt: &past,
					},
					{
						Type:        provider_quota.QuotaLimitTypeToken,
						Status:      "exhausted",
						UsageRatio:  1,
						Window:      provider_quota.QuotaWindow7d,
						NextResetAt: &future,
					},
				}),
			},
		}

		out := NormalizeProviderQuotaStatusForRead(row, now)
		require.Equal(t, providerquotastatus.ProbeStatusHealthy, out.ProbeStatus)
	})
}

func TestWebhookNotifier_QuotaEventIncludesProbeHealthFields(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	received := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		received <- string(body)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := WebhookNotifierConfig{
		Targets: []WebhookTarget{{
			Name:      "default",
			Enabled:   true,
			URL:       server.URL,
			TimeoutMs: 1000,
			Body:      `{"prev":"{{.Quota.PreviousStatus}}","new":"{{.Quota.NewStatus}}","probe":"{{.Quota.ProbeStatus}}","err":"{{.Quota.LastErrorCode}}","errAt":"{{.Quota.LastErrorAt}}"}`,
		}},
		Subscriptions: []WebhookSubscription{{
			Event:       EventProviderQuotaExhausted,
			TargetNames: []string{"default"},
		}},
	}
	systemService := newTestSystemServiceWithWebhookConfig(t, client, cfg)
	notifier := NewWebhookNotifier(systemService, httpclient.NewHttpClient())

	notifier.NotifyProviderQuotaExhausted(context.Background(), QuotaStatusChangedEvent{
		ChannelID:      1,
		ChannelName:    "Codex",
		PreviousStatus: "available",
		NewStatus:      "exhausted",
		ProbeStatus:    "healthy",
		LastErrorCode:  "",
		LastErrorAt:    "",
		UsageRatio:     1.0,
		OccurredAt:     time.Now(),
	})

	select {
	case body := <-received:
		require.JSONEq(t, `{"prev":"available","new":"exhausted","probe":"healthy","err":"","errAt":""}`, strings.TrimSpace(body))
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for quota webhook")
	}
}

func TestQuotaRecoveryDueAtReadsQuotaDisabledKeys(t *testing.T) {
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	soon := now.Add(2 * time.Hour)
	later := now.Add(5 * time.Hour)
	exhaustedKey := func(reset time.Time) provider_quota.APIKeyQuota {
		return provider_quota.APIKeyQuota{
			QuotaDisabled: true,
			Data: provider_quota.QuotaData{
				Status: "exhausted",
				Limits: []provider_quota.QuotaLimitStatus{{
					Type: provider_quota.QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, NextResetAt: &reset,
				}},
			},
		}
	}

	// Reconciliation disabled both keys, so the channel's own limits list none.
	data := provider_quota.QuotaData{
		Status:       "exhausted",
		APIKeyQuotas: []provider_quota.APIKeyQuota{exhaustedKey(later), exhaustedKey(soon)},
	}
	due := quotaRecoveryDueAt(data, now)
	require.NotNil(t, due)
	require.True(t, due.Equal(soon))

	// A channel that is not exhausted is not scheduled for recovery.
	data.Status = "available"
	require.Nil(t, quotaRecoveryDueAt(data, now))
}

func TestProviderQuotaService_ArmsRecoveryWakeAtProbeTime(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	svc, _, requery := newTestQuotaWebhookHarness(t, client)
	svc.checkInterval = 5 * time.Minute
	defer svc.StopQuotaRecoveryWake()

	t0 := time.Now().UTC().Truncate(time.Second)
	resetAt := t0.Add(2 * time.Minute)

	ch, err := client.Channel.Create().
		SetName("Quota Auto Disabled").
		SetType(channel.TypeOpencodeGo).
		SetStatus(channel.StatusDisabled).
		SetAutoDisabledAt(t0).
		SetErrorMessage(fmt.Sprintf("%s (last error: 0)", allKeysDisabledErrorPrefix)).
		SetDisabledAPIKeys([]objects.DisabledAPIKey{{
			Key:           "key-1",
			DisabledAt:    t0,
			Reason:        quotaKeyDisabledReason,
			QuotaDisabled: true,
		}}).
		SetCredentials(objects.ChannelCredentials{APIKey: "key-1"}).
		SetSupportedModels([]string{"test-model"}).
		SetDefaultTestModel("test-model").
		Save(ctx)
	require.NoError(t, err)

	svc.saveQuotaStatus(ctx, requery(ch), "opencode_go", "", provider_quota.QuotaData{
		Status:       "exhausted",
		ProviderType: "opencode_go",
		NextResetAt:  &resetAt,
		Limits: []provider_quota.QuotaLimitStatus{{
			Type:        provider_quota.QuotaLimitTypeToken,
			Status:      "exhausted",
			UsageRatio:  1,
			Window:      provider_quota.QuotaWindow5h,
			NextResetAt: &resetAt,
		}},
	}, t0, false)

	probeAt := resetAt.Add(quotaRecoveryJitter(ch.ID, resetAt))

	// The periodic task would next run at t0 + 5m; the wake-up is armed for
	// the recovery probe time instead.
	svc.armQuotaRecoveryWake(ctx, t0)
	svc.recoveryWakeMu.Lock()
	require.NotNil(t, svc.recoveryWake)
	require.True(t, svc.recoveryWakeAt.Equal(probeAt), "wake at %s, want %s", svc.recoveryWakeAt, probeAt)
	svc.recoveryWakeMu.Unlock()

	// Once the probe time has passed, nothing is armed: the due probe belongs
	// to the running check, and re-arming for it could loop.
	svc.armQuotaRecoveryWake(ctx, probeAt)
	svc.recoveryWakeMu.Lock()
	require.Nil(t, svc.recoveryWake)
	svc.recoveryWakeMu.Unlock()

	// A channel already probed after its reset needs no wake-up.
	loaded := requery(ch)
	probed := probeAt
	loaded.Edges.ProviderQuotaStatus.LastProbeAt = &probed
	_, ok := nextQuotaRecoveryWakeAt([]*ent.Channel{loaded}, t0)
	require.False(t, ok)

	// After StopQuotaRecoveryWake no new wake-up is armed.
	svc.StopQuotaRecoveryWake()
	svc.armQuotaRecoveryWake(ctx, t0)
	svc.recoveryWakeMu.Lock()
	require.Nil(t, svc.recoveryWake)
	svc.recoveryWakeMu.Unlock()
}
