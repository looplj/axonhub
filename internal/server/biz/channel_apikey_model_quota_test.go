// 职责: 验证模型级 API Key 资格筛选、多实例因果版本仲裁、启用渠道缓存收敛与跨表事务 CAS 一致性。
// 关联文件:
//   internal/server/biz/channel_apikey_model_quota.go
//   internal/server/biz/channel_apikey_quota.go
//   internal/server/biz/channel_apikey_strategies.go
//   internal/server/biz/provider_quota.go
//   internal/server/biz/provider_quota/apikey_quota.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md

package biz

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/watcher"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xcache/live"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/looplj/axonhub/internal/server/events"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
)

// stubModelPoolQuotaChecker simulates a per-key quota provider where keys can hold
// a model-subset subscription pool, a general pay-as-you-go balance pool, or both.
type stubModelPoolQuotaChecker struct {
	subModels  map[string]bool
	hasSubKeys map[string]bool
	balanceOf  func(key string) string
}

func (c *stubModelPoolQuotaChecker) SupportsChannel(ch *ent.Channel) bool {
	return ch != nil && ch.Type == channel.TypeOpencodeGo
}

func (c *stubModelPoolQuotaChecker) CheckQuota(ctx context.Context, ch *ent.Channel) (provider_quota.QuotaData, error) {
	now := time.Now().UTC()
	return provider_quota.CollectAPIKeyQuotas(ctx, ch, "opencode_go", now, func(_ context.Context, ch *ent.Channel, apiKey string) (provider_quota.QuotaData, error) {
		bal := strings.TrimSpace(c.balanceOf(apiKey))
		hasPositiveBalance := bal != "" && bal != "0" && bal != "0.00"
		hasSub := c.hasSubKeys[apiKey]

		hasConfiguredSubModel := false
		hasConfiguredPaidModel := false
		var scopedSubModels []string
		for _, m := range ch.SupportedModels {
			if c.subModels[m] {
				hasConfiguredSubModel = true
				scopedSubModels = append(scopedSubModels, m)
			} else {
				hasConfiguredPaidModel = true
			}
		}

		if hasSub && hasConfiguredSubModel {
			if !hasConfiguredPaidModel {
				return provider_quota.QuotaData{
					Status:       "available",
					ProviderType: "opencode_go",
					Ready:        true,
					Limits: []provider_quota.QuotaLimitStatus{
						{
							Type:       provider_quota.QuotaLimitTypeToken,
							Status:     "available",
							UsageRatio: 0.2,
							Ready:      true,
							Window:     "5h",
						},
						{
							Type:       provider_quota.QuotaLimitTypeToken,
							Status:     "available",
							UsageRatio: 0.2,
							Ready:      true,
							Window:     provider_quota.QuotaWindowMonthly,
						},
					},
				}, nil
			}

			limits := []provider_quota.QuotaLimitStatus{
				{
					Type:       provider_quota.QuotaLimitTypeToken,
					Status:     "available",
					UsageRatio: 0.2,
					Ready:      true,
					Window:     provider_quota.QuotaWindowMonthly,
					Models:     scopedSubModels,
				},
			}
			if !hasPositiveBalance {
				limits[0].AvailabilityGroup = provider_quota.ModelPoolsAvailabilityGroup
				limits = append(limits, provider_quota.QuotaLimitStatus{
					Type:              provider_quota.QuotaLimitTypeToken,
					Status:            "exhausted",
					UsageRatio:        1.0,
					Ready:             false,
					Window:            provider_quota.QuotaWindowCredits,
					AvailabilityGroup: provider_quota.ModelPoolsAvailabilityGroup,
					ExcludeModels:     scopedSubModels,
				})
			}
			return provider_quota.QuotaData{
				Status:       "available",
				ProviderType: "opencode_go",
				Ready:        true,
				Limits:       limits,
			}, nil
		}

		if hasPositiveBalance {
			return provider_quota.QuotaData{
				Status:       "available",
				ProviderType: "opencode_go",
				Ready:        true,
			}, nil
		}
		return provider_quota.QuotaData{
			Status:       "exhausted",
			ProviderType: "opencode_go",
			Ready:        false,
		}, nil
	})
}

func TestModelQuota_EligibleAPIKeySelectionAcrossAllStrategies(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:generic_model_key_select?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	fixedNow := time.Date(2026, 4, 17, 12, 0, 0, 0, time.UTC)

	const (
		keySubZeroBalance = "key_sub_zero_balance"
		keyFundedPaid     = "key_funded_paid"
		modelSub          = "glm-5"
		modelPaid         = "gpt-5.4"
	)

	checker := &stubModelPoolQuotaChecker{
		subModels:  map[string]bool{modelSub: true},
		hasSubKeys: map[string]bool{keySubZeroBalance: true},
		balanceOf: func(key string) string {
			if key == keySubZeroBalance {
				return "0"
			}
			return "12.00"
		},
	}

	strategies := []string{
		objects.APIKeyStrategyPriority,
		objects.APIKeyStrategyFixed,
		objects.APIKeyStrategySticky,
		objects.APIKeyStrategyRoundRobin,
		objects.APIKeyStrategyRoundRobinSuccess,
		objects.APIKeyStrategyRandom,
	}

	multiProtocolEndpoints := []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
		{APIFormat: llm.APIFormatOpenAIResponse.String(), Path: "/responses"},
		{APIFormat: llm.APIFormatAnthropicMessage.String(), Path: "/messages"},
	}

	for idx, strategy := range strategies {
		t.Run("strategy_"+strategy, func(t *testing.T) {
			svc := NewChannelServiceForTest(client)

			entCh := &ent.Channel{
				ID:              100 + idx,
				Name:            "Mixed Quota " + strategy,
				Type:            channel.TypeOpencodeGo,
				BaseURL:         "https://opencode.ai/zen/go/v1",
				SupportedModels: []string{modelSub, modelPaid},
				Credentials:     objects.ChannelCredentials{APIKeys: []string{keySubZeroBalance, keyFundedPaid}},
				Endpoints:       multiProtocolEndpoints,
				Settings: &objects.ChannelSettings{
					APIKeyStrategy: lo.ToPtr(strategy),
				},
			}

			quota, err := checker.CheckQuota(ctx, entCh)
			require.NoError(t, err)

			paidRouting, _ := provider_quota.EvaluateQuotaRouting(
				provider_quota.FilterLimitsForModel(quota.Limits, modelPaid),
				quota.Status,
				provider_quota.QuotaLimitTypeToken,
				fixedNow,
			)
			require.Equal(t, provider_quota.RoutingOpen, paidRouting)

			rec := reconcileQuotaKeyDisables(entCh, quota.APIKeyQuotas, true, fixedNow)
			require.Empty(t, rec.keys, "neither key should be globally disabled")
			entCh.DisabledAPIKeys = rec.keys

			built, err := svc.buildChannelWithOutbounds(entCh)
			require.NoError(t, err)
			t.Cleanup(func() { stopChannelOutbounds(built) })

			traceCtx := contexts.WithTrace(ctx, &ent.Trace{TraceID: fmt.Sprintf("trace-sub-then-paid-%s", strategy)})
			if strategy == objects.APIKeyStrategyPriority || strategy == objects.APIKeyStrategyFixed {
				subReq, subErr := built.Outbound.TransformRequest(traceCtx, &llm.Request{
					Model:    modelSub,
					Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
				})
				require.NoError(t, subErr)
				require.Equal(t, keySubZeroBalance, subReq.Auth.APIKey, "subscription model should remain able to use first key under %s", strategy)
			}

			iterations := 6
			if strategy == objects.APIKeyStrategyRandom {
				iterations = 24
			}
			for iter := range iterations {
				reqCtx := traceCtx
				if iter%2 == 1 {
					reqCtx = ctx
				}
				chatHTTP, chatErr := built.Outbound.TransformRequest(reqCtx, &llm.Request{
					Model:    modelPaid,
					Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}}},
				})
				require.NoError(t, chatErr)
				require.NotNil(t, chatHTTP.Auth)
				require.Equal(t, keyFundedPaid, chatHTTP.Auth.APIKey, "Chat paid model must pick funded key under %s (iter %d)", strategy, iter)

				respOut := built.Outbounds[llm.APIFormatOpenAIResponse.String()]
				require.NotNil(t, respOut)
				respHTTP, respErr := respOut.TransformRequest(reqCtx, &llm.Request{
					Model:    modelPaid,
					Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}}},
				})
				require.NoError(t, respErr)
				require.Equal(t, keyFundedPaid, respHTTP.Auth.APIKey, "Responses paid model must pick funded key under %s", strategy)

				anthOut := built.Outbounds[llm.APIFormatAnthropicMessage.String()]
				require.NotNil(t, anthOut)
				anthHTTP, anthErr := anthOut.TransformRequest(reqCtx, &llm.Request{
					Model:     modelPaid,
					MaxTokens: lo.ToPtr(int64(64)),
					Messages:  []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}}},
				})
				require.NoError(t, anthErr)
				require.NotNil(t, anthHTTP.Auth)
				require.Equal(t, keyFundedPaid, anthHTTP.Auth.APIKey, "Anthropic Messages paid model must pick funded key under %s", strategy)
			}

			// Explicit key override (channel key test) must bypass model-level quota filtering.
			overrideBuilt, err := svc.buildChannelWithOutbounds(entCh, keySubZeroCreditsOrBalance(keySubZeroBalance))
			require.NoError(t, err)
			t.Cleanup(func() { stopChannelOutbounds(overrideBuilt) })
			overrideHTTP, err := overrideBuilt.Outbound.TransformRequest(ctx, &llm.Request{
				Model:    modelPaid,
				Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("test override")}}},
			})
			require.NoError(t, err)
			require.Equal(t, keySubZeroBalance, overrideHTTP.Auth.APIKey)
		})
	}

	t.Run("persisted_ProviderQuotaStatus_edge_and_single_key_no_eligible_error", func(t *testing.T) {
		savedCh := client.Channel.Create().
			SetName("Persisted Quota Edge").
			SetType(channel.TypeOpencodeGo).
			SetBaseURL("https://unused-after-restart.example/v1").
			SetSupportedModels([]string{modelSub, modelPaid}).
			SetDefaultTestModel(modelSub).
			SetCredentials(objects.ChannelCredentials{APIKeys: []string{keySubZeroBalance, keyFundedPaid}}).
			SetSettings(&objects.ChannelSettings{APIKeyStrategy: lo.ToPtr(objects.APIKeyStrategyPriority)}).
			SaveX(ctx)

		quotaPayload := (&ProviderQuotaService{}).mergeLimitsIntoQuotaData(provider_quota.QuotaData{
			Status:       "available",
			ProviderType: "opencode_go",
			Ready:        true,
			APIKeyQuotas: []provider_quota.APIKeyQuota{
				{
					Key:   keySubZeroBalance,
					Ref:   provider_quota.APIKeyQuotaRef(keySubZeroBalance),
					Index: 1,
					Data: provider_quota.QuotaData{
						Status: "available",
						Ready:  true,
						Limits: []provider_quota.QuotaLimitStatus{
							{Type: provider_quota.QuotaLimitTypeToken, Status: "available", Ready: true, Window: provider_quota.QuotaWindowMonthly, Models: []string{modelSub}},
							{Type: provider_quota.QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1, Ready: false, Window: provider_quota.QuotaWindowCredits, ExcludeModels: []string{modelSub}},
						},
					},
				},
				{
					Key:   keyFundedPaid,
					Ref:   provider_quota.APIKeyQuotaRef(keyFundedPaid),
					Index: 2,
					Data: provider_quota.QuotaData{
						Status: "available",
						Ready:  true,
					},
				},
			},
		})
		client.ProviderQuotaStatus.Create().
			SetChannelID(savedCh.ID).
			SetProviderType(providerquotastatus.ProviderTypeOpencodeGo).
			SetStatus(providerquotastatus.StatusAvailable).
			SetReady(true).
			SetQuotaData(quotaPayload).
			SetNextCheckAt(fixedNow.Add(10 * time.Minute)).
			SaveX(ctx)

		restartedSvc := NewChannelServiceForTest(client)
		loadedWithEdge, err := client.Channel.Query().
			Where(channel.IDEQ(savedCh.ID)).
			WithProviderQuotaStatus().
			Only(ctx)
		require.NoError(t, err)

		builtFromEdge, err := restartedSvc.buildChannelWithOutbounds(loadedWithEdge)
		require.NoError(t, err)
		t.Cleanup(func() { stopChannelOutbounds(builtFromEdge) })

		paidHTTP, err := builtFromEdge.Outbound.TransformRequest(ctx, &llm.Request{
			Model:    modelPaid,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}}},
		})
		require.NoError(t, err)
		require.Equal(t, keyFundedPaid, paidHTTP.Auth.APIKey)

		// Single-key channel where zero enabled keys can serve modelPaid returns ErrNoEligibleAPIKey.
		onlySubEntity := *loadedWithEdge
		onlySubEntity.Credentials = objects.ChannelCredentials{APIKey: keySubZeroBalance}
		builtOnlySub, err := restartedSvc.buildChannelWithOutbounds(&onlySubEntity)
		require.NoError(t, err)
		t.Cleanup(func() { stopChannelOutbounds(builtOnlySub) })
		require.False(t, builtOnlySub.HasEligibleAPIKeyForModel(modelPaid))
		require.True(t, builtOnlySub.HasEligibleAPIKeyForModel(modelSub))

		_, err = builtOnlySub.Outbound.TransformRequest(ctx, &llm.Request{
			Model:    modelPaid,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}}},
		})
		require.ErrorIs(t, err, auth.ErrNoEligibleAPIKey)
	})
}

func keySubZeroCreditsOrBalance(k string) string {
	return k
}

func TestModelQuota_MultiInstanceVersionArbitrationAndCrossChannelIsolation(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:model_quota_multi_instance_arb?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	fixedNow := time.Date(2026, 4, 17, 12, 0, 0, 0, time.UTC)

	const (
		keyShared = "key_shared_multi_inst"
		keyBackup = "key_backup_balance"
		modelSub  = "glm-5"
		modelPaid = "gpt-5.4"
	)

	var sharedKeyBalance atomic.Value
	sharedKeyBalance.Store("0")

	newChecker := func() provider_quota.QuotaChecker {
		return &stubModelPoolQuotaChecker{
			subModels:  map[string]bool{modelSub: true},
			hasSubKeys: map[string]bool{keyShared: true},
			balanceOf: func(key string) string {
				if key == keyShared {
					return sharedKeyBalance.Load().(string)
				}
				return "20.00"
			},
		}
	}

	svcA := NewChannelServiceForTest(client)
	svcB := NewChannelServiceForTest(client)
	quotaSvc := &ProviderQuotaService{}

	mixedCh := client.Channel.Create().
		SetName("Mixed Multi-Instance").
		SetType(channel.TypeOpencodeGo).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://opencode.ai/zen/go/v1").
		SetSupportedModels([]string{modelSub, modelPaid}).
		SetDefaultTestModel(modelSub).
		SetCredentials(objects.ChannelCredentials{APIKeys: []string{keyShared, keyBackup}}).
		SetSettings(&objects.ChannelSettings{APIKeyStrategy: lo.ToPtr(objects.APIKeyStrategyPriority)}).
		SaveX(ctx)

	subOnlyCh := client.Channel.Create().
		SetName("Sub-Only Same Key").
		SetType(channel.TypeOpencodeGo).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://opencode.ai/zen/go/v1").
		SetSupportedModels([]string{modelSub}).
		SetDefaultTestModel(modelSub).
		SetCredentials(objects.ChannelCredentials{APIKey: keyShared}).
		SaveX(ctx)

	upsertStatus := func(channelID int, q provider_quota.QuotaData) {
		t.Helper()
		payload := quotaSvc.mergeLimitsIntoQuotaData(q)
		existing, err := client.ProviderQuotaStatus.Query().
			Where(providerquotastatus.ChannelIDEQ(channelID)).
			Only(ctx)
		if ent.IsNotFound(err) {
			client.ProviderQuotaStatus.Create().
				SetChannelID(channelID).
				SetProviderType(providerquotastatus.ProviderTypeOpencodeGo).
				SetStatus(providerquotastatus.Status(q.Status)).
				SetReady(q.Ready).
				SetQuotaData(payload).
				SetNextCheckAt(fixedNow.Add(10 * time.Minute)).
				SaveX(ctx)
			return
		}
		require.NoError(t, err)
		client.ProviderQuotaStatus.UpdateOneID(existing.ID).
			SetStatus(providerquotastatus.Status(q.Status)).
			SetReady(q.Ready).
			SetQuotaData(payload).
			SaveX(ctx)
	}

	// 1. Instance A polls mixedCh when keyShared has $0 balance -> Instance A Tier 1 marks keyShared ineligible for modelPaid.
	sharedKeyBalance.Store("0")
	checkerA := newChecker()
	snap1 := client.Channel.GetX(ctx, mixedCh.ID)
	q1, err := checkerA.CheckQuota(ctx, snap1)
	require.NoError(t, err)
	_, err = svcA.ReconcileQuotaKeys(ctx, snap1, q1.APIKeyQuotas)
	require.NoError(t, err)
	upsertStatus(mixedCh.ID, q1)

	builtA1, err := svcA.GetChannel(ctx, mixedCh.ID)
	require.NoError(t, err)
	t.Cleanup(func() { stopChannelOutbounds(builtA1) })
	reqA1, err := builtA1.Outbound.TransformRequest(ctx, &llm.Request{
		Model:    modelPaid,
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
	})
	require.NoError(t, err)
	require.Equal(t, keyBackup, reqA1.Auth.APIKey, "with $0 balance on keyShared, Priority picks keyBackup")

	// 2. Cross-channel isolation: Polling subOnlyCh (which shares keyShared but has NO model-scoped limits)
	// must NEVER erase or overwrite mixedCh's model restrictions!
	qSubOnly, err := checkerA.CheckQuota(ctx, subOnlyCh)
	require.NoError(t, err)
	require.Len(t, qSubOnly.Limits, 2, "pure subscription channel has unscoped limits")

	unsavedMixed := &ent.Channel{
		ID:              mixedCh.ID,
		Name:            mixedCh.Name,
		Type:            channel.TypeOpencodeGo,
		BaseURL:         mixedCh.BaseURL,
		SupportedModels: []string{modelSub, modelPaid},
		Credentials:     objects.ChannelCredentials{APIKeys: []string{keyShared, keyBackup}},
		Settings:        &objects.ChannelSettings{APIKeyStrategy: lo.ToPtr(objects.APIKeyStrategyPriority)},
	}
	builtAfterSubPoll := buildChannel(unsavedMixed, httpclient.NewHttpClient())
	require.False(t, isKeyEligibleForModel(builtAfterSubPoll, keyShared, modelPaid), "subOnlyCh poll must not pollute mixedCh key eligibility")

	// 3. Direction A ($0 -> $12 recovery on Instance B):
	// Instance B observes $12 balance (no exhausted model limits) and persists to SQLite, while Instance A still holds old $0 Tier 1 state!
	sharedKeyBalance.Store("12.00")
	checkerB := newChecker()
	snap2, err := client.Channel.Query().Where(channel.IDEQ(mixedCh.ID)).WithProviderQuotaStatus().Only(ctx)
	require.NoError(t, err)
	q2, err := checkerB.CheckQuota(ctx, snap2)
	require.NoError(t, err)
	_, err = svcB.ReconcileQuotaKeys(ctx, snap2, q2.APIKeyQuotas)
	require.NoError(t, err)
	upsertStatus(mixedCh.ID, q2)

	builtA2, err := svcA.GetChannel(ctx, mixedCh.ID)
	require.NoError(t, err)
	t.Cleanup(func() { stopChannelOutbounds(builtA2) })
	reqA2, err := builtA2.Outbound.TransformRequest(ctx, &llm.Request{
		Model:    modelPaid,
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
	})
	require.NoError(t, err)
	require.Equal(t, keyShared, reqA2.Auth.APIKey, "newer persisted $12 status from Instance B must override stale $0 Tier 1 on Instance A")

	// 4. Direction B ($12 -> $0 exhaustion on Instance B):
	snap2ForA, err := client.Channel.Query().Where(channel.IDEQ(mixedCh.ID)).WithProviderQuotaStatus().Only(ctx)
	require.NoError(t, err)
	_, err = svcA.ReconcileQuotaKeys(ctx, snap2ForA, q2.APIKeyQuotas)
	require.NoError(t, err)

	sharedKeyBalance.Store("0")
	snap3, err := client.Channel.Query().Where(channel.IDEQ(mixedCh.ID)).WithProviderQuotaStatus().Only(ctx)
	require.NoError(t, err)
	q3, err := checkerB.CheckQuota(ctx, snap3)
	require.NoError(t, err)
	_, err = svcB.ReconcileQuotaKeys(ctx, snap3, q3.APIKeyQuotas)
	require.NoError(t, err)
	upsertStatus(mixedCh.ID, q3)

	builtA3, err := svcA.GetChannel(ctx, mixedCh.ID)
	require.NoError(t, err)
	t.Cleanup(func() { stopChannelOutbounds(builtA3) })
	reqA3, err := builtA3.Outbound.TransformRequest(ctx, &llm.Request{
		Model:    modelPaid,
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
	})
	require.NoError(t, err)
	require.Equal(t, keyBackup, reqA3.Auth.APIKey, "newer persisted $0 exhaustion from Instance B must override stale $12 Tier 1 on Instance A")

	// 5. Usage-only ticks (20% -> 45% -> 85% warning) must NOT report eligibilityChanged == true.
	makeAccountsWithRatio := func(ratio float64, status string, paidExhausted bool) []provider_quota.APIKeyQuota {
		limits := []provider_quota.QuotaLimitStatus{
			{
				Type:       provider_quota.QuotaLimitTypeToken,
				Status:     status,
				UsageRatio: ratio,
				Ready:      true,
				Window:     provider_quota.QuotaWindowMonthly,
				Models:     []string{modelSub},
			},
		}
		if paidExhausted {
			limits[0].AvailabilityGroup = provider_quota.ModelPoolsAvailabilityGroup
			limits = append(limits, provider_quota.QuotaLimitStatus{
				Type:              provider_quota.QuotaLimitTypeToken,
				Status:            "exhausted",
				UsageRatio:        1,
				Ready:             false,
				Window:            provider_quota.QuotaWindowCredits,
				AvailabilityGroup: provider_quota.ModelPoolsAvailabilityGroup,
				ExcludeModels:     []string{modelSub},
			})
		}
		return []provider_quota.APIKeyQuota{
			{
				Key:   keyShared,
				Ref:   provider_quota.APIKeyQuotaRef(keyShared),
				Index: 1,
				Data:  provider_quota.QuotaData{Status: status, Ready: true, Limits: limits},
			},
		}
	}

	svcUsage := NewChannelServiceForTest(client)
	require.True(t, svcUsage.updateChannelQuotaKeyModelLimits(mixedCh, makeAccountsWithRatio(0.20, "available", true), true))
	require.False(t, svcUsage.updateChannelQuotaKeyModelLimits(mixedCh, makeAccountsWithRatio(0.45, "available", true), true), "20% -> 45% usage tick must not trigger channel reload")
	require.False(t, svcUsage.updateChannelQuotaKeyModelLimits(mixedCh, makeAccountsWithRatio(0.85, "warning", true), true), "45% -> 85% warning tick must not trigger channel reload")
	require.True(t, svcUsage.updateChannelQuotaKeyModelLimits(mixedCh, makeAccountsWithRatio(0.85, "warning", false), true), "paid balance recovery must trigger channel reload")
	require.False(t, svcUsage.updateChannelQuotaKeyModelLimits(mixedCh, makeAccountsWithRatio(0.90, "warning", false), true), "subsequent non-exhausted usage tick must not trigger channel reload")
	require.True(t, svcUsage.updateChannelQuotaKeyModelLimits(mixedCh, makeAccountsWithRatio(0.90, "warning", true), true), "paid balance exhaustion must trigger channel reload")
}

type quotaPersistenceOrderNotifierSpy struct {
	notifyCalls int
	onNotify    func()
}

func (s *quotaPersistenceOrderNotifierSpy) Notify(_ context.Context, _ live.CacheEvent[struct{}]) error {
	s.notifyCalls++
	if s.onNotify != nil {
		s.onNotify()
	}
	return nil
}

func (s *quotaPersistenceOrderNotifierSpy) Watch() (<-chan live.CacheEvent[struct{}], func()) {
	ch := make(chan live.CacheEvent[struct{}])
	return ch, func() { close(ch) }
}

func (s *quotaPersistenceOrderNotifierSpy) Stop() {}

var _ watcher.Notifier[live.CacheEvent[struct{}]] = (*quotaPersistenceOrderNotifierSpy)(nil)

func TestModelQuota_ServingCacheConvergencePostSaveNotifyAndMetadataImmunity(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:model_quota_serving_cache_convergence?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	fixedNow := time.Date(2026, 4, 17, 12, 0, 0, 0, time.UTC)

	const (
		keyFirst  = "key_serving_first"
		keyBackup = "key_serving_backup"
		modelSub  = "glm-5"
		modelPaid = "gpt-5.4"
	)

	var firstBalance atomic.Value
	firstBalance.Store("12.00")

	newChecker := func() provider_quota.QuotaChecker {
		return &stubModelPoolQuotaChecker{
			subModels:  map[string]bool{modelSub: true},
			hasSubKeys: map[string]bool{keyFirst: true},
			balanceOf: func(key string) string {
				if key == keyFirst {
					return firstBalance.Load().(string)
				}
				return "25.00"
			},
		}
	}

	hc := httpclient.NewHttpClient()

	ch := client.Channel.Create().
		SetName("Serving Cache Priority").
		SetType(channel.TypeOpencodeGo).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://opencode.ai/zen/go/v1").
		SetSupportedModels([]string{modelSub, modelPaid}).
		SetDefaultTestModel(modelSub).
		SetCredentials(objects.ChannelCredentials{APIKeys: []string{keyFirst, keyBackup}}).
		SetSettings(&objects.ChannelSettings{APIKeyStrategy: lo.ToPtr(objects.APIKeyStrategyPriority)}).
		SaveX(ctx)

	newLiveChannelSvc := func() *ChannelService {
		mockSysSvc := &SystemService{
			AbstractService: &AbstractService{db: client},
			Cache:           xcache.NewFromConfig[ent.System](xcache.Config{Mode: xcache.ModeMemory}),
		}
		modelCache := NewModelCacheService(ModelCacheServiceParams{Ent: client})
		t.Cleanup(modelCache.Stop)
		svc := NewChannelService(ChannelServiceParams{
			ModelCache:    modelCache,
			CacheConfig:   xcache.Config{Mode: xcache.ModeMemory},
			Ent:           client,
			SystemService: mockSysSvc,
			HttpClient:    hc,
		})
		t.Cleanup(svc.Stop)
		return svc
	}

	svcA := newLiveChannelSvc()
	svcB := newLiveChannelSvc()
	quotaSvc := &ProviderQuotaService{AbstractService: &AbstractService{db: client}, quotaKeyReconciler: svcB}

	servingSelectedKey := func(svc *ChannelService, model string) string {
		t.Helper()
		serving := svc.GetEnabledChannel(ch.ID)
		require.NotNil(t, serving, "channel must be present in live enabledChannelsCache")
		httpReq, err := serving.Outbound.TransformRequest(ctx, &llm.Request{
			Model:    model,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("ping")}}},
		})
		require.NoError(t, err)
		require.NotNil(t, httpReq.Auth)
		return httpReq.Auth.APIKey
	}

	// Initial load into svcA's live serving cache: both keys eligible -> picks keyFirst.
	require.NoError(t, svcA.enabledChannelsCache.Load(ctx, true))
	require.Equal(t, keyFirst, servingSelectedKey(svcA, modelPaid))
	lastUpdate := svcA.enabledChannelsCache.GetLastUpdate()
	require.False(t, lastUpdate.IsZero())

	// 1. Verify single observation version identity across Collect -> Reconcile -> Encode,
	// AND verify cross-instance notification is published STRICTLY AFTER DB persistence!
	prevAsyncDisabled := asyncReloadDisabled
	asyncReloadDisabled = false
	t.Cleanup(func() { asyncReloadDisabled = prevAsyncDisabled })

	firstBalance.Store("0")
	checkerB := newChecker()
	snapForB, err := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().Only(ctx)
	require.NoError(t, err)
	qExhausted, err := checkerB.CheckQuota(ctx, snapForB)
	require.NoError(t, err)
	require.Len(t, qExhausted.APIKeyQuotas, 2)
	origObsID := qExhausted.APIKeyQuotas[0].ObservationID
	origObsAt := qExhausted.APIKeyQuotas[0].ObservedAt
	require.NotEmpty(t, origObsID)
	require.False(t, origObsAt.IsZero())

	var persistedRowVisibleAtNotify bool
	spyB := &quotaPersistenceOrderNotifierSpy{
		onNotify: func() {
			row, queryErr := client.ProviderQuotaStatus.Query().
				Where(providerquotastatus.ChannelIDEQ(ch.ID)).
				Only(ctx)
			if queryErr == nil && row != nil {
				rows := coerceQuotaMapSlice(row.QuotaData["_api_key_quotas"])
				if len(rows) > 0 && rows[0]["observationId"] == origObsID {
					persistedRowVisibleAtNotify = true
				}
			}
		},
	}
	svcB.channelNotifier = spyB

	provider_quota.ClearObservedAccountModelLimitsForTest()

	// Simulate early notification arriving on svcA BEFORE svcB commits the transaction.
	require.NoError(t, svcA.enabledChannelsCache.Load(ctx, false))
	require.Equal(t, keyFirst, servingSelectedKey(svcA, modelPaid))
	require.Zero(t, spyB.notifyCalls)

	// Now svcB reconciles & persists in one transaction -> spyB fires strictly AFTER tx.Commit()!
	quotaSvc.reconcileAndSaveQuotaStatus(ctx, snapForB, "opencode_go", "acct", qExhausted, fixedNow, false, resolveQuotaCASBaseline(snapForB, nil))
	require.Equal(t, 1, spyB.notifyCalls, "post-commit broadcast must fire once after DB transaction commits")
	require.True(t, persistedRowVisibleAtNotify, "DB row with exact ObservationID must already be committed when watcher Notify fires")

	savedRow := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(ch.ID)).OnlyX(ctx)
	encodedRows := coerceQuotaMapSlice(savedRow.QuotaData["_api_key_quotas"])
	require.Equal(t, origObsID, encodedRows[0]["observationId"])
	require.Equal(t, origObsAt.UTC().Format(time.RFC3339Nano), encodedRows[0]["observedAt"])

	// 2. Simulate LOST notification on svcA: Channel.UpdatedAt has NOT changed, and we run ONLY normal
	// non-forced `enabledChannelsCache.Load(ctx, false)`.
	provider_quota.ClearObservedAccountModelLimitsForTest()
	require.NoError(t, svcA.enabledChannelsCache.Load(ctx, false))
	require.Equal(t, keyBackup, servingSelectedKey(svcA, modelPaid), "normal non-forced serving cache refresh must detect quota eligibility drift and switch to keyBackup")
	require.Equal(t, keyFirst, servingSelectedKey(svcA, modelSub), "subscription model still uses keyFirst on live serving cache")

	_, _, changedAfterConverge, err := svcA.reloadEnabledChannels(ctx, svcA.GetEnabledChannels(), svcA.enabledChannelsCache.GetLastUpdate())
	require.NoError(t, err)
	require.False(t, changedAfterConverge, "once serving cache matches DB eligibility, normal refresh must not rebuild again")

	// 3. Metadata-only DB update (`NextCheckAt`) bumping `ProviderQuotaStatus.UpdatedAt` must NEVER revert a newer local observation!
	firstBalance.Store("12.00")
	checkerA := newChecker()
	snapForA, err := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().Only(ctx)
	require.NoError(t, err)
	qRecoveredLocal, err := checkerA.CheckQuota(ctx, snapForA)
	require.NoError(t, err)
	_, err = svcA.ReconcileQuotaKeys(ctx, snapForA, qRecoveredLocal.APIKeyQuotas)
	require.NoError(t, err)
	provider_quota.ClearObservedAccountModelLimitsForTest()

	require.Equal(t, keyFirst, servingSelectedKey(svcA, modelPaid))

	client.ProviderQuotaStatus.UpdateOneID(savedRow.ID).
		SetNextCheckAt(time.Now().Add(2 * time.Hour)).
		SaveX(ctx)

	require.NoError(t, svcA.enabledChannelsCache.Load(ctx, true))
	require.Equal(t, keyFirst, servingSelectedKey(svcA, modelPaid), "metadata-only NextCheckAt update must NEVER override newer local eligibility")
	freshFromGet, err := svcA.GetChannel(ctx, ch.ID)
	require.NoError(t, err)
	t.Cleanup(func() { stopChannelOutbounds(freshFromGet) })
	reqAfterMeta, err := freshFromGet.Outbound.TransformRequest(ctx, &llm.Request{
		Model:    modelPaid,
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("ping")}}},
	})
	require.NoError(t, err)
	require.Equal(t, keyFirst, reqAfterMeta.Auth.APIKey)

	// 4. Clock-skewed peer instance: Instance B commits a new exhaustion observation whose wall-clock
	// `ObservedAt` is 15 minutes BEHIND Instance A's clock, with package-level Tier 3 cleared.
	skewedPast := time.Now().Add(-15 * time.Minute).UTC()
	skewedPayload := map[string]any{
		"_observed_at": skewedPast.Format(time.RFC3339Nano),
		"_api_key_quotas": []map[string]any{
			{
				"ref":           provider_quota.APIKeyQuotaRef(keyFirst),
				"index":         1,
				"status":        "available",
				"ready":         true,
				"observationId": "peer-node-b-seq-99",
				"observedAt":    skewedPast.Format(time.RFC3339Nano),
				"quotaData": map[string]any{
					"_limits": []map[string]any{
						{
							"type":              "token",
							"status":            "available",
							"usageRatio":        0.2,
							"ready":             true,
							"window":            "monthly",
							"availabilityGroup": provider_quota.ModelPoolsAvailabilityGroup,
							"models":            []string{modelSub},
						},
						{
							"type":              "token",
							"status":            "exhausted",
							"usageRatio":        1.0,
							"ready":             false,
							"window":            "credits",
							"availabilityGroup": provider_quota.ModelPoolsAvailabilityGroup,
							"excludeModels":     []string{modelSub},
						},
					},
				},
			},
			{
				"ref":           provider_quota.APIKeyQuotaRef(keyBackup),
				"index":         2,
				"status":        "available",
				"ready":         true,
				"observationId": "peer-node-b-seq-100",
				"observedAt":    skewedPast.Format(time.RFC3339Nano),
				"quotaData":     map[string]any{},
			},
		},
	}
	client.ProviderQuotaStatus.UpdateOneID(savedRow.ID).
		SetQuotaData(skewedPayload).
		SaveX(ctx)
	provider_quota.ClearObservedAccountModelLimitsForTest()

	require.NoError(t, svcA.enabledChannelsCache.Load(ctx, false))
	require.Equal(t, keyBackup, servingSelectedKey(svcA, modelPaid), "causal DB observation token must win over stale Tier 1 even when peer node clock is 15m behind")

	// 5. Subsequent transient check_failed / unknown poll on svcA must preserve peer's committed exhaustion eligibility.
	snapErrA, err := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().Only(ctx)
	require.NoError(t, err)
	failedAccounts := []provider_quota.APIKeyQuota{
		{Key: keyFirst, Ref: provider_quota.APIKeyQuotaRef(keyFirst), Index: 1, ErrorCode: "check_failed", Data: provider_quota.QuotaData{Status: "unknown"}},
		{Key: keyBackup, Ref: provider_quota.APIKeyQuotaRef(keyBackup), Index: 2, ErrorCode: "check_failed", Data: provider_quota.QuotaData{Status: "unknown"}},
	}
	_, err = svcA.ReconcileQuotaKeys(ctx, snapErrA, failedAccounts)
	require.NoError(t, err)
	quotaSvcA := &ProviderQuotaService{AbstractService: &AbstractService{db: client}, quotaKeyReconciler: svcA}
	quotaSvcA.saveQuotaError(ctx, snapErrA, "opencode_go", "acct", fmt.Errorf("upstream 503"), 1, time.Now().UTC(), failedAccounts)
	provider_quota.ClearObservedAccountModelLimitsForTest()

	require.NoError(t, svcA.enabledChannelsCache.Load(ctx, true))
	require.Equal(t, keyBackup, servingSelectedKey(svcA, modelPaid), "transient check_failed error backoff must carry peer's committed model eligibility")
}

func newQuotaWebhookSinkServerForTest(t *testing.T, sink chan<- string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sink <- string(body)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestModelQuota_ConcurrentInterleavedPersistenceCAS(t *testing.T) {
	const (
		keyFirst  = "key_cas_first"
		keyBackup = "key_cas_backup"
		modelSub  = "glm-5"
		modelPaid = "gpt-5.4"
	)
	fixedNow := time.Date(2026, 4, 17, 15, 0, 0, 0, time.UTC)

	newTestEnv := func(t *testing.T, dbName string) (
		context.Context,
		*ent.Client,
		*ent.Channel,
		*atomic.Value,
		*ChannelService,
		*ChannelService,
		*ChannelService,
		*ProviderQuotaService,
		*ProviderQuotaService,
		chan string,
		*quotaPersistenceOrderNotifierSpy,
	) {
		t.Helper()
		client := enttest.NewEntClient(t, "sqlite3", fmt.Sprintf("file:%s?mode=memory&_fk=0", dbName))
		t.Cleanup(func() { _ = client.Close() })

		ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

		var firstBalance atomic.Value
		firstBalance.Store("12.00")

		checker := &stubModelPoolQuotaChecker{
			subModels:  map[string]bool{modelSub: true},
			hasSubKeys: map[string]bool{keyFirst: true},
			balanceOf: func(key string) string {
				if key == keyFirst {
					return firstBalance.Load().(string)
				}
				return "25.00"
			},
		}

		hc := httpclient.NewHttpClient()

		webhookCh, webhookNotifier, sysSvc := func() (chan string, *WebhookNotifier, *SystemService) {
			chSink := make(chan string, 8)
			srv := newQuotaWebhookSinkServerForTest(t, chSink)
			cfg := WebhookNotifierConfig{
				Targets: []WebhookTarget{{
					Name:      "default",
					Enabled:   true,
					URL:       srv,
					TimeoutMs: 1000,
					Body:      `{"event":"{{.Event}}","prev":"{{.Quota.PreviousStatus}}","new":"{{.Quota.NewStatus}}"}`,
				}},
				Subscriptions: []WebhookSubscription{
					{Event: EventProviderQuotaWarning, TargetNames: []string{"default"}},
					{Event: EventProviderQuotaExhausted, TargetNames: []string{"default"}},
					{Event: EventProviderQuotaRecovered, TargetNames: []string{"default"}},
				},
			}
			ss := newTestSystemServiceWithWebhookConfig(t, client, cfg)
			return chSink, NewWebhookNotifier(ss, httpclient.NewHttpClient()), ss
		}()

		newLiveSvc := func() *ChannelService {
			modelCache := NewModelCacheService(ModelCacheServiceParams{Ent: client})
			t.Cleanup(modelCache.Stop)
			svc := NewChannelService(ChannelServiceParams{
				ModelCache:    modelCache,
				CacheConfig:   xcache.Config{Mode: xcache.ModeMemory},
				Ent:           client,
				SystemService: sysSvc,
				HttpClient:    hc,
			})
			t.Cleanup(svc.Stop)
			return svc
		}

		ch := client.Channel.Create().
			SetName("Interleaved CAS").
			SetType(channel.TypeOpencodeGo).
			SetStatus(channel.StatusEnabled).
			SetBaseURL("https://opencode.ai/zen/go/v1").
			SetSupportedModels([]string{modelSub, modelPaid}).
			SetDefaultTestModel(modelSub).
			SetCredentials(objects.ChannelCredentials{APIKeys: []string{keyFirst, keyBackup}}).
			SetSettings(&objects.ChannelSettings{APIKeyStrategy: lo.ToPtr(objects.APIKeyStrategyPriority)}).
			SaveX(ctx)

		svcA := newLiveSvc()
		svcB := newLiveSvc()
		svcC := newLiveSvc()

		spyA := &quotaPersistenceOrderNotifierSpy{}
		svcA.channelNotifier = spyA

		quotaSvcA := NewProviderQuotaService(ProviderQuotaServiceParams{
			Ent:             client,
			SystemService:   sysSvc,
			HttpClient:      hc,
			WebhookNotifier: webhookNotifier,
		})
		quotaSvcA.checkers["opencode_go"] = checker
		quotaSvcA.quotaKeyReconciler = svcA

		quotaSvcB := NewProviderQuotaService(ProviderQuotaServiceParams{
			Ent:           client,
			SystemService: sysSvc,
			HttpClient:    hc,
		})
		quotaSvcB.checkers["opencode_go"] = checker
		quotaSvcB.quotaKeyReconciler = svcB

		return ctx, client, ch, &firstBalance, svcA, svcB, svcC, quotaSvcA, quotaSvcB, webhookCh, spyA
	}

	selectedKeyFromGetChannel := func(t *testing.T, ctx context.Context, svc *ChannelService, channelID int, model string) string {
		t.Helper()
		built, err := svc.GetChannel(ctx, channelID)
		require.NoError(t, err)
		t.Cleanup(func() { stopChannelOutbounds(built) })
		httpReq, err := built.Outbound.TransformRequest(ctx, &llm.Request{
			Model:    model,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("ping")}}},
		})
		require.NoError(t, err)
		require.NotNil(t, httpReq.Auth)
		return httpReq.Auth.APIKey
	}

	selectedKeyFromServingCache := func(t *testing.T, ctx context.Context, svc *ChannelService, channelID int, model string) string {
		t.Helper()
		serving := svc.GetEnabledChannel(channelID)
		require.NotNil(t, serving)
		httpReq, err := serving.Outbound.TransformRequest(ctx, &llm.Request{
			Model:    model,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("ping")}}},
		})
		require.NoError(t, err)
		require.NotNil(t, httpReq.Auth)
		return httpReq.Auth.APIKey
	}

	prevAsyncDisabled := asyncReloadDisabled
	asyncReloadDisabled = false
	t.Cleanup(func() { asyncReloadDisabled = prevAsyncDisabled })

	t.Run("empty_record_late_available_cannot_overwrite_newer_exhausted", func(t *testing.T) {
		ctx, client, ch, firstBalance, svcA, _, svcC, quotaSvcA, quotaSvcB, webhooksA, spyA := newTestEnv(t, "cas_empty_avail_vs_exhausted")

		snapA := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		snapB := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		require.Nil(t, snapA.Edges.ProviderQuotaStatus)
		require.Nil(t, snapB.Edges.ProviderQuotaStatus)

		// 1. Instance A observes keyFirst available ($12), but pauses before committing.
		firstBalance.Store("12.00")
		qA, err := quotaSvcA.checkers["opencode_go"].CheckQuota(ctx, snapA)
		require.NoError(t, err)

		// 2. Instance B subsequently observes keyFirst exhausted for paid models ($0 balance) and commits first.
		firstBalance.Store("0")
		qB, err := quotaSvcB.checkers["opencode_go"].CheckQuota(ctx, snapB)
		require.NoError(t, err)
		require.True(t, qA.APIKeyQuotas[0].ObservedAt.Before(qB.APIKeyQuotas[0].ObservedAt), "Instance A observed before Instance B")
		quotaSvcB.reconcileAndSaveQuotaStatus(ctx, snapB, "opencode_go", "", qB, fixedNow.Add(time.Second), false, resolveQuotaCASBaseline(snapB, nil))

		provider_quota.ClearObservedAccountModelLimitsForTest()
		require.Equal(t, keyBackup, selectedKeyFromGetChannel(t, ctx, svcC, ch.ID, modelPaid))

		// 3. Instance A arrives late with its stale available observation: DB CAS MUST reject it!
		spyA.notifyCalls = 0
		quotaSvcA.reconcileAndSaveQuotaStatus(ctx, snapA, "opencode_go", "", qA, fixedNow, false, resolveQuotaCASBaseline(snapA, nil))

		require.Zero(t, spyA.notifyCalls, "rejected stale save must NOT broadcast to peers")
		expectNoQuotaWebhook(t, webhooksA)
		require.True(t, quotaSvcA.hasPendingConflictRecheck(ch.ID), "conflict must schedule prompt re-collection")
		require.True(t, quotaSvcA.isQuotaCheckGroupDue(quotaCheckGroup{channels: []*ent.Channel{
			client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx),
		}}, fixedNow))

		provider_quota.ClearObservedAccountModelLimitsForTest()
		require.Equal(t, keyBackup, selectedKeyFromGetChannel(t, ctx, svcC, ch.ID, modelPaid), "late save must NOT revert backup back to first")
		require.Equal(t, keyBackup, selectedKeyFromServingCache(t, ctx, svcA, ch.ID, modelPaid), "losing instance A serving cache must resync to authoritative DB backup key")
		require.Equal(t, keyFirst, selectedKeyFromServingCache(t, ctx, svcA, ch.ID, modelSub), "subscription model remains eligible on keyFirst")
	})

	t.Run("existing_record_late_available_cannot_overwrite_newer_exhausted", func(t *testing.T) {
		ctx, client, ch, firstBalance, svcA, _, svcC, quotaSvcA, quotaSvcB, webhooksA, spyA := newTestEnv(t, "cas_existing_avail_vs_exhausted")

		firstBalance.Store("12.00")
		snap0 := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		q0, err := quotaSvcB.checkers["opencode_go"].CheckQuota(ctx, snap0)
		require.NoError(t, err)
		quotaSvcB.reconcileAndSaveQuotaStatus(ctx, snap0, "opencode_go", "", q0, fixedNow.Add(-time.Minute), false, resolveQuotaCASBaseline(snap0, nil))

		snapA := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		snapB := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		require.NotNil(t, snapA.Edges.ProviderQuotaStatus)
		require.NotNil(t, snapB.Edges.ProviderQuotaStatus)

		qA, err := quotaSvcA.checkers["opencode_go"].CheckQuota(ctx, snapA)
		require.NoError(t, err)

		firstBalance.Store("0")
		qB, err := quotaSvcB.checkers["opencode_go"].CheckQuota(ctx, snapB)
		require.NoError(t, err)
		require.True(t, qA.APIKeyQuotas[0].ObservedAt.Before(qB.APIKeyQuotas[0].ObservedAt))
		quotaSvcB.reconcileAndSaveQuotaStatus(ctx, snapB, "opencode_go", "", qB, fixedNow.Add(time.Second), false, resolveQuotaCASBaseline(snapB, nil))

		provider_quota.ClearObservedAccountModelLimitsForTest()
		require.Equal(t, keyBackup, selectedKeyFromGetChannel(t, ctx, svcC, ch.ID, modelPaid))

		spyA.notifyCalls = 0
		quotaSvcA.reconcileAndSaveQuotaStatus(ctx, snapA, "opencode_go", "", qA, fixedNow, false, resolveQuotaCASBaseline(snapA, nil))

		require.Zero(t, spyA.notifyCalls)
		expectNoQuotaWebhook(t, webhooksA)

		provider_quota.ClearObservedAccountModelLimitsForTest()
		require.Equal(t, keyBackup, selectedKeyFromGetChannel(t, ctx, svcC, ch.ID, modelPaid))
		require.Equal(t, keyBackup, selectedKeyFromServingCache(t, ctx, svcA, ch.ID, modelPaid))
	})

	t.Run("existing_record_late_exhausted_cannot_overwrite_newer_recovery", func(t *testing.T) {
		ctx, client, ch, firstBalance, svcA, _, svcC, quotaSvcA, quotaSvcB, webhooksA, spyA := newTestEnv(t, "cas_existing_exhausted_vs_recovery")

		firstBalance.Store("0")
		snap0 := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		q0, err := quotaSvcB.checkers["opencode_go"].CheckQuota(ctx, snap0)
		require.NoError(t, err)
		quotaSvcB.reconcileAndSaveQuotaStatus(ctx, snap0, "opencode_go", "", q0, fixedNow.Add(-time.Minute), false, resolveQuotaCASBaseline(snap0, nil))

		snapA := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		snapB := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)

		qA, err := quotaSvcA.checkers["opencode_go"].CheckQuota(ctx, snapA)
		require.NoError(t, err)

		firstBalance.Store("12.00")
		qB, err := quotaSvcB.checkers["opencode_go"].CheckQuota(ctx, snapB)
		require.NoError(t, err)
		require.True(t, qA.APIKeyQuotas[0].ObservedAt.Before(qB.APIKeyQuotas[0].ObservedAt))
		quotaSvcB.reconcileAndSaveQuotaStatus(ctx, snapB, "opencode_go", "", qB, fixedNow.Add(time.Second), false, resolveQuotaCASBaseline(snapB, nil))

		provider_quota.ClearObservedAccountModelLimitsForTest()
		require.Equal(t, keyFirst, selectedKeyFromGetChannel(t, ctx, svcC, ch.ID, modelPaid))

		spyA.notifyCalls = 0
		quotaSvcA.reconcileAndSaveQuotaStatus(ctx, snapA, "opencode_go", "", qA, fixedNow, false, resolveQuotaCASBaseline(snapA, nil))

		require.Zero(t, spyA.notifyCalls)
		expectNoQuotaWebhook(t, webhooksA)

		provider_quota.ClearObservedAccountModelLimitsForTest()
		require.Equal(t, keyFirst, selectedKeyFromGetChannel(t, ctx, svcC, ch.ID, modelPaid), "late exhausted save must NOT clobber newer recovery")
		require.Equal(t, keyFirst, selectedKeyFromServingCache(t, ctx, svcA, ch.ID, modelPaid), "losing instance A serving cache must resync to recovered keyFirst")
	})

	t.Run("late_transient_error_and_invalid_credentials_cannot_clobber_newer_eligibility", func(t *testing.T) {
		ctx, client, ch, firstBalance, svcA, _, svcC, quotaSvcA, quotaSvcB, _, spyA := newTestEnv(t, "cas_late_error_vs_newer")

		firstBalance.Store("12.00")
		snap0 := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		q0, err := quotaSvcB.checkers["opencode_go"].CheckQuota(ctx, snap0)
		require.NoError(t, err)
		quotaSvcB.reconcileAndSaveQuotaStatus(ctx, snap0, "opencode_go", "", q0, fixedNow.Add(-time.Minute), false, resolveQuotaCASBaseline(snap0, nil))

		snapA := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		snapB := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)

		firstBalance.Store("0")
		qB, err := quotaSvcB.checkers["opencode_go"].CheckQuota(ctx, snapB)
		require.NoError(t, err)
		quotaSvcB.reconcileAndSaveQuotaStatus(ctx, snapB, "opencode_go", "", qB, fixedNow, false, resolveQuotaCASBaseline(snapB, nil))

		failedAccounts := []provider_quota.APIKeyQuota{
			{Key: keyFirst, Ref: provider_quota.APIKeyQuotaRef(keyFirst), Index: 1, ErrorCode: "check_failed", Data: provider_quota.QuotaData{Status: "unknown"}},
			{Key: keyBackup, Ref: provider_quota.APIKeyQuotaRef(keyBackup), Index: 2, ErrorCode: "check_failed", Data: provider_quota.QuotaData{Status: "unknown"}},
		}
		spyA.notifyCalls = 0
		quotaSvcA.saveQuotaError(ctx, snapA, "opencode_go", "", fmt.Errorf("upstream 503"), 1, fixedNow, failedAccounts)
		require.Zero(t, spyA.notifyCalls)

		provider_quota.ClearObservedAccountModelLimitsForTest()
		require.Equal(t, keyBackup, selectedKeyFromGetChannel(t, ctx, svcC, ch.ID, modelPaid), "late transient saveQuotaError must NOT restore V0's $12 eligibility over V_B")
		require.Equal(t, keyBackup, selectedKeyFromServingCache(t, ctx, svcA, ch.ID, modelPaid))

		snapA2 := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		snapB2 := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)

		firstBalance.Store("12.00")
		qB2, err := quotaSvcB.checkers["opencode_go"].CheckQuota(ctx, snapB2)
		require.NoError(t, err)
		quotaSvcB.reconcileAndSaveQuotaStatus(ctx, snapB2, "opencode_go", "", qB2, fixedNow.Add(time.Minute), false, resolveQuotaCASBaseline(snapB2, nil))

		quotaSvcA.saveQuotaError(ctx, snapA2, "opencode_go", "", fmt.Errorf("401: %w", provider_quota.ErrInvalidCredentials), 1, fixedNow.Add(10*time.Second), failedAccounts)

		persisted := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(ch.ID)).OnlyX(ctx)
		require.Equal(t, providerquotastatus.StatusAvailable, persisted.Status, "late ErrInvalidCredentials saveQuotaError must NOT wipe newer committed status")
		cachedOnA := quotaSvcA.GetQuotaStatus(ctx, ch.ID)
		require.NotNil(t, cachedOnA)
		require.Equal(t, providerquotastatus.StatusAvailable, cachedOnA.Status, "quotaSvcA cache must resync to authoritative DB status on conflict")

		provider_quota.ClearObservedAccountModelLimitsForTest()
		require.Equal(t, keyFirst, selectedKeyFromGetChannel(t, ctx, svcC, ch.ID, modelPaid))
		require.Equal(t, keyFirst, selectedKeyFromServingCache(t, ctx, svcA, ch.ID, modelPaid))
	})

	t.Run("unloaded_edge_late_initial_save_still_rejected_once_versioned_row_exists", func(t *testing.T) {
		ctx, _, ch, firstBalance, svcA, _, svcC, quotaSvcA, quotaSvcB, _, _ := newTestEnv(t, "cas_unloaded_edge_initial")

		firstBalance.Store("12.00")
		qA, err := quotaSvcA.checkers["opencode_go"].CheckQuota(ctx, ch)
		require.NoError(t, err)

		firstBalance.Store("0")
		qB, err := quotaSvcB.checkers["opencode_go"].CheckQuota(ctx, ch)
		require.NoError(t, err)
		quotaSvcB.reconcileAndSaveQuotaStatus(ctx, ch, "opencode_go", "", qB, fixedNow.Add(time.Second), false, resolveQuotaCASBaseline(ch, nil))

		quotaSvcA.reconcileAndSaveQuotaStatus(ctx, ch, "opencode_go", "", qA, fixedNow, false, resolveQuotaCASBaseline(ch, nil))

		provider_quota.ClearObservedAccountModelLimitsForTest()
		require.Equal(t, keyBackup, selectedKeyFromGetChannel(t, ctx, svcC, ch.ID, modelPaid))
		require.Equal(t, keyBackup, selectedKeyFromServingCache(t, ctx, svcA, ch.ID, modelPaid))
	})
}

func TestModelQuota_TransactionalQuotaAndChannelKeyCAS(t *testing.T) {
	const (
		modelPaid = "gpt-5.4"
		keySingle = "key_tx_single"
		keyMultiA = "key_tx_multi_a"
		keyMultiB = "key_tx_multi_b"
	)
	fixedNow := time.Date(2026, 4, 17, 16, 0, 0, 0, time.UTC)

	setupHarness := func(t *testing.T, dbName string, keys []string) (
		context.Context,
		*ent.Client,
		*ent.Channel,
		func(key, balance string),
		*ChannelService,
		*ChannelService,
		*ChannelService,
		*ProviderQuotaService,
		*ProviderQuotaService,
		chan events.Event,
		chan events.Event,
		chan string,
		chan string,
	) {
		t.Helper()
		client := enttest.NewEntClient(t, "sqlite3", fmt.Sprintf("file:%s?mode=memory&_fk=0", dbName))
		t.Cleanup(func() { _ = client.Close() })

		ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

		var balanceMap atomic.Value
		initBalance := make(map[string]string, len(keys))
		for _, k := range keys {
			initBalance[k] = "12.00"
		}
		balanceMap.Store(initBalance)

		setBalance := func(key, balance string) {
			cur := balanceMap.Load().(map[string]string)
			next := make(map[string]string, len(cur)+1)
			maps.Copy(next, cur)
			next[key] = balance
			balanceMap.Store(next)
		}

		checker := &stubModelPoolQuotaChecker{
			balanceOf: func(key string) string {
				bal := balanceMap.Load().(map[string]string)[key]
				if bal == "" {
					return "12.00"
				}
				return bal
			},
		}

		hc := httpclient.NewHttpClient()

		webhooksA := make(chan string, 16)
		webhooksB := make(chan string, 16)
		srvA := newQuotaWebhookSinkServerForTest(t, webhooksA)
		srvB := newQuotaWebhookSinkServerForTest(t, webhooksB)

		makeWebhookCfg := func(url string) WebhookNotifierConfig {
			return WebhookNotifierConfig{
				Targets: []WebhookTarget{{
					Name:      "default",
					Enabled:   true,
					URL:       url,
					TimeoutMs: 1000,
					Body:      `{"event":"{{.Event}}"}`,
				}},
				Subscriptions: []WebhookSubscription{
					{Event: EventChannelAutoDisabled, TargetNames: []string{"default"}},
					{Event: EventProviderQuotaWarning, TargetNames: []string{"default"}},
					{Event: EventProviderQuotaExhausted, TargetNames: []string{"default"}},
					{Event: EventProviderQuotaRecovered, TargetNames: []string{"default"}},
				},
			}
		}

		sysSvcA := newTestSystemServiceWithWebhookConfig(t, client, makeWebhookCfg(srvA))
		sysSvcB := newTestSystemServiceWithWebhookConfig(t, client, makeWebhookCfg(srvB))
		notifierA := NewWebhookNotifier(sysSvcA, httpclient.NewHttpClient())
		notifierB := NewWebhookNotifier(sysSvcB, httpclient.NewHttpClient())

		busA := events.NewBus()
		t.Cleanup(func() { _ = busA.Close(context.Background()) })
		credEventsA := make(chan events.Event, 16)
		unsubA := busA.Subscribe("test-cred-a", []string{
			events.TypeChannelCredentialDisabled,
			events.TypeChannelCredentialEnabled,
			events.TypeChannelAutoEnabled,
		}, func(_ context.Context, ev events.Event) {
			credEventsA <- ev
		})
		t.Cleanup(unsubA)

		busB := events.NewBus()
		t.Cleanup(func() { _ = busB.Close(context.Background()) })
		credEventsB := make(chan events.Event, 16)
		unsubB := busB.Subscribe("test-cred-b", []string{
			events.TypeChannelCredentialDisabled,
			events.TypeChannelCredentialEnabled,
			events.TypeChannelAutoEnabled,
		}, func(_ context.Context, ev events.Event) {
			credEventsB <- ev
		})
		t.Cleanup(unsubB)

		newLiveSvc := func(sys *SystemService, notifier *WebhookNotifier, bus *events.Bus) *ChannelService {
			modelCache := NewModelCacheService(ModelCacheServiceParams{Ent: client})
			t.Cleanup(modelCache.Stop)
			svc := NewChannelService(ChannelServiceParams{
				ModelCache:      modelCache,
				CacheConfig:     xcache.Config{Mode: xcache.ModeMemory},
				Ent:             client,
				SystemService:   sys,
				WebhookNotifier: notifier,
				EventBus:        bus,
				HttpClient:      hc,
			})
			t.Cleanup(svc.Stop)
			return svc
		}

		ch := client.Channel.Create().
			SetName("Tx CAS").
			SetType(channel.TypeOpencodeGo).
			SetStatus(channel.StatusEnabled).
			SetBaseURL("https://opencode.ai/zen/go/v1").
			SetSupportedModels([]string{modelPaid}).
			SetDefaultTestModel(modelPaid).
			SetCredentials(objects.ChannelCredentials{APIKeys: keys}).
			SetSettings(&objects.ChannelSettings{APIKeyStrategy: lo.ToPtr(objects.APIKeyStrategyPriority)}).
			SaveX(ctx)

		svcA := newLiveSvc(sysSvcA, notifierA, busA)
		svcB := newLiveSvc(sysSvcB, notifierB, busB)
		svcC := newLiveSvc(sysSvcB, nil, nil)

		quotaSvcA := NewProviderQuotaService(ProviderQuotaServiceParams{
			Ent:             client,
			SystemService:   sysSvcA,
			HttpClient:      hc,
			WebhookNotifier: notifierA,
		})
		quotaSvcA.checkers["opencode_go"] = checker
		quotaSvcA.SetQuotaKeyReconciler(svcA)

		quotaSvcB := NewProviderQuotaService(ProviderQuotaServiceParams{
			Ent:             client,
			SystemService:   sysSvcB,
			HttpClient:      hc,
			WebhookNotifier: notifierB,
		})
		quotaSvcB.checkers["opencode_go"] = checker
		quotaSvcB.SetQuotaKeyReconciler(svcB)

		return ctx, client, ch, setBalance, svcA, svcB, svcC, quotaSvcA, quotaSvcB, credEventsA, credEventsB, webhooksA, webhooksB
	}

	assertNoEventsOrWebhooks := func(t *testing.T, credCh <-chan events.Event, webhookCh <-chan string) {
		t.Helper()
		select {
		case ev := <-credCh:
			t.Fatalf("unexpected credential/channel event on rejected CAS write: %+v", ev)
		case body := <-webhookCh:
			t.Fatalf("unexpected webhook on rejected CAS write: %s", body)
		case <-time.After(120 * time.Millisecond):
		}
	}

	prevAsyncDisabled := asyncReloadDisabled
	asyncReloadDisabled = false
	t.Cleanup(func() { asyncReloadDisabled = prevAsyncDisabled })

	t.Run("single_key_late_exhausted_cannot_disable_channel_after_available_committed", func(t *testing.T) {
		ctx, client, ch, setBalance, svcA, _, svcC, quotaSvcA, quotaSvcB, credEventsA, _, webhooksA, _ := setupHarness(t, "tx_cas_single_late_exhausted", []string{keySingle})

		snapA := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		snapB := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)

		// 1. Instance A collects an older exhausted observation ($0).
		setBalance(keySingle, "0")
		qExhaustedA, err := quotaSvcA.checkers["opencode_go"].CheckQuota(ctx, snapA)
		require.NoError(t, err)
		require.Equal(t, "exhausted", qExhaustedA.Status)

		// 2. Instance B collects a newer available observation ($12) and commits via production checkChannelQuota!
		setBalance(keySingle, "12.00")
		quotaSvcB.checkChannelQuota(ctx, quotaCheckGroup{channels: []*ent.Channel{snapB}}, fixedNow.Add(time.Second))

		// 3. Instance A arrives late and runs full transactional reconcileAndSaveQuotaStatus (AND checkChannelQuota with stale snapshot):
		quotaSvcA.reconcileAndSaveQuotaStatus(ctx, snapA, "opencode_go", "", qExhaustedA, fixedNow, false, resolveQuotaCASBaseline(snapA, nil))

		setBalance(keySingle, "0")
		quotaSvcA.checkChannelQuota(ctx, quotaCheckGroup{channels: []*ent.Channel{snapA}}, fixedNow)

		dbCh := client.Channel.GetX(ctx, ch.ID)
		dbQuota := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(ch.ID)).OnlyX(ctx)
		require.Equal(t, providerquotastatus.StatusAvailable, dbQuota.Status)
		require.True(t, dbQuota.Ready)
		require.Equal(t, channel.StatusEnabled, dbCh.Status, "stale exhausted poll must NOT leave channel disabled")
		require.Empty(t, dbCh.DisabledAPIKeys, "stale exhausted poll must NOT persist key disable")
		require.Nil(t, dbCh.AutoDisabledAt)
		require.Nil(t, dbCh.ErrorMessage)

		assertNoEventsOrWebhooks(t, credEventsA, webhooksA)

		require.NoError(t, svcC.enabledChannelsCache.Load(ctx, false))
		for _, svc := range []*ChannelService{svcA, svcC} {
			serving := svc.GetEnabledChannel(ch.ID)
			require.NotNil(t, serving)
			req, reqErr := serving.Outbound.TransformRequest(ctx, &llm.Request{
				Model:    modelPaid,
				Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
			})
			require.NoError(t, reqErr)
			require.Equal(t, keySingle, req.Auth.APIKey)
		}
	})

	t.Run("single_key_late_recovery_cannot_enable_channel_after_exhausted_committed", func(t *testing.T) {
		ctx, client, ch, setBalance, svcA, _, svcC, quotaSvcA, quotaSvcB, credEventsA, credEventsB, webhooksA, webhooksB := setupHarness(t, "tx_cas_single_late_recovery", []string{keySingle})

		// Seed initial exhausted state via Instance B (positive control: verify EventBus & WebhookNotifier DO fire on real commit).
		setBalance(keySingle, "0")
		snap0 := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		quotaSvcB.checkChannelQuota(ctx, quotaCheckGroup{channels: []*ent.Channel{snap0}}, fixedNow.Add(-time.Minute))

		select {
		case ev := <-credEventsB:
			require.Equal(t, events.TypeChannelCredentialDisabled, ev.Type)
		case <-time.After(time.Second):
			t.Fatal("expected credential.disabled event on winning exhaustion commit")
		}
		select {
		case body := <-webhooksB:
			require.JSONEq(t, `{"event":"channel.auto_disabled"}`, body)
		case <-time.After(time.Second):
			t.Fatal("expected channel.auto_disabled webhook on winning exhaustion commit")
		}

		// Seed an available baseline V1, then race A (stale available) vs B (newer exhausted).
		setBalance(keySingle, "12.00")
		snap1 := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		quotaSvcB.checkChannelQuota(ctx, quotaCheckGroup{channels: []*ent.Channel{snap1}}, fixedNow.Add(-30*time.Second))
		for len(credEventsB) > 0 {
			<-credEventsB
		}
		for len(webhooksB) > 0 {
			<-webhooksB
		}

		snapA := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		snapB := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)

		setBalance(keySingle, "12.00")
		qAvailA, err := quotaSvcA.checkers["opencode_go"].CheckQuota(ctx, snapA)
		require.NoError(t, err)

		setBalance(keySingle, "0")
		quotaSvcB.checkChannelQuota(ctx, quotaCheckGroup{channels: []*ent.Channel{snapB}}, fixedNow.Add(time.Second))

		quotaSvcA.reconcileAndSaveQuotaStatus(ctx, snapA, "opencode_go", "", qAvailA, fixedNow, false, resolveQuotaCASBaseline(snapA, nil))

		dbCh := client.Channel.GetX(ctx, ch.ID)
		dbQuota := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(ch.ID)).OnlyX(ctx)
		require.Equal(t, providerquotastatus.StatusExhausted, dbQuota.Status)
		require.False(t, dbQuota.Ready)
		require.Equal(t, channel.StatusDisabled, dbCh.Status, "stale available poll must NOT re-enable disabled channel")
		require.Len(t, dbCh.DisabledAPIKeys, 1)
		require.True(t, dbCh.DisabledAPIKeys[0].QuotaDisabled)
		require.NotNil(t, dbCh.AutoDisabledAt)

		assertNoEventsOrWebhooks(t, credEventsA, webhooksA)
		require.NoError(t, svcC.enabledChannelsCache.Load(ctx, true))
		require.Nil(t, svcC.GetEnabledChannel(ch.ID))
		require.Nil(t, svcA.GetEnabledChannel(ch.ID))
	})

	t.Run("multi_key_late_exhausted_cannot_park_valid_key", func(t *testing.T) {
		ctx, client, ch, setBalance, svcA, _, svcC, quotaSvcA, quotaSvcB, credEventsA, _, webhooksA, _ := setupHarness(t, "tx_cas_multi_key_valid", []string{keyMultiA, keyMultiB})

		snapA := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		snapB := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)

		setBalance(keyMultiA, "0")
		setBalance(keyMultiB, "12.00")
		qPartialExhaustedA, err := quotaSvcA.checkers["opencode_go"].CheckQuota(ctx, snapA)
		require.NoError(t, err)

		setBalance(keyMultiA, "12.00")
		quotaSvcB.checkChannelQuota(ctx, quotaCheckGroup{channels: []*ent.Channel{snapB}}, fixedNow.Add(time.Second))

		quotaSvcA.reconcileAndSaveQuotaStatus(ctx, snapA, "opencode_go", "", qPartialExhaustedA, fixedNow, false, resolveQuotaCASBaseline(snapA, nil))

		dbCh := client.Channel.GetX(ctx, ch.ID)
		require.Equal(t, channel.StatusEnabled, dbCh.Status)
		require.Empty(t, dbCh.DisabledAPIKeys, "stale observation must NOT disable keyMultiA")
		assertNoEventsOrWebhooks(t, credEventsA, webhooksA)

		require.NoError(t, svcC.enabledChannelsCache.Load(ctx, false))
		for _, svc := range []*ChannelService{svcA, svcC} {
			serving := svc.GetEnabledChannel(ch.ID)
			require.NotNil(t, serving)
			req, reqErr := serving.Outbound.TransformRequest(ctx, &llm.Request{
				Model:    modelPaid,
				Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
			})
			require.NoError(t, reqErr)
			require.Equal(t, keyMultiA, req.Auth.APIKey, "Priority must continue selecting valid first key keyMultiA")
		}
	})

	t.Run("concurrent_manual_disable_never_overwritten_or_rolled_back", func(t *testing.T) {
		ctx, client, ch, setBalance, _, svcB, svcC, quotaSvcA, quotaSvcB, credEventsA, _, webhooksA, _ := setupHarness(t, "tx_cas_manual_disable_preserved", []string{keyMultiA, keyMultiB})

		setBalance(keyMultiA, "12.00")
		setBalance(keyMultiB, "12.00")
		snap0 := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		quotaSvcB.checkChannelQuota(ctx, quotaCheckGroup{channels: []*ent.Channel{snap0}}, fixedNow.Add(-time.Minute))
		v0Quota := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(ch.ID)).OnlyX(ctx)

		snapA := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		setBalance(keyMultiA, "0")
		qA, err := quotaSvcA.checkers["opencode_go"].CheckQuota(ctx, snapA)
		require.NoError(t, err)

		require.NoError(t, svcB.DisableAPIKey(ctx, ch.ID, keyMultiB, 403, "operator manual maintenance"))

		quotaSvcA.reconcileAndSaveQuotaStatus(ctx, snapA, "opencode_go", "", qA, fixedNow, false, resolveQuotaCASBaseline(snapA, nil))

		dbCh := client.Channel.GetX(ctx, ch.ID)
		require.Equal(t, channel.StatusEnabled, dbCh.Status)
		require.Len(t, dbCh.DisabledAPIKeys, 1, "operator manual disable must survive untouched and stale quota disable must not be applied")
		require.Equal(t, keyMultiB, dbCh.DisabledAPIKeys[0].Key)
		require.False(t, dbCh.DisabledAPIKeys[0].QuotaDisabled)
		require.Equal(t, "operator manual maintenance", dbCh.DisabledAPIKeys[0].Reason)

		dbQuota := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(ch.ID)).OnlyX(ctx)
		require.Equal(t, v0Quota.QuotaData[quotaWriteTokenKey], dbQuota.QuotaData[quotaWriteTokenKey], "ProviderQuotaStatus must also roll back when Channel CAS fails")

		assertNoEventsOrWebhooks(t, credEventsA, webhooksA)

		require.NoError(t, svcC.enabledChannelsCache.Load(ctx, true))
		serving := svcC.GetEnabledChannel(ch.ID)
		require.NotNil(t, serving)
		req, reqErr := serving.Outbound.TransformRequest(ctx, &llm.Request{
			Model:    modelPaid,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
		})
		require.NoError(t, reqErr)
		require.Equal(t, keyMultiA, req.Auth.APIKey)
	})
}

func TestModelQuota_TransactionalFaultInjectionRollback(t *testing.T) {
	const (
		modelPaid = "gpt-5.4"
		keyOnly   = "key_fault_inject_only"
	)
	fixedNow := time.Date(2026, 4, 17, 17, 0, 0, 0, time.UTC)

	newFixture := func(t *testing.T, dbName string) (
		context.Context,
		*ent.Client,
		*ent.Channel,
		*atomic.Bool,
		*atomic.Bool,
		*atomic.Value,
		*ProviderQuotaService,
		chan events.Event,
		chan string,
	) {
		t.Helper()
		client := enttest.NewEntClient(t, "sqlite3", fmt.Sprintf("file:%s?mode=memory&_fk=0", dbName))
		t.Cleanup(func() { _ = client.Close() })

		ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

		var (
			injectFail         atomic.Bool
			sawExhaustedInTx   atomic.Bool
			observedTokenInTx  atomic.Value
			upstreamBalanceVal atomic.Value
		)
		upstreamBalanceVal.Store("0")

		client.Channel.Use(func(next ent.Mutator) ent.Mutator {
			return ent.MutateFunc(func(txCtx context.Context, m ent.Mutation) (ent.Value, error) {
				if injectFail.Load() && m.Op().Is(ent.OpUpdate|ent.OpUpdateOne) {
					txClient := ent.FromContext(txCtx)
					require.NotNil(t, txClient, "Channel update must execute inside transactional Ent context")
					rowInTx, qErr := txClient.ProviderQuotaStatus.Query().Only(txCtx)
					if qErr == nil && rowInTx != nil && rowInTx.Status == providerquotastatus.StatusExhausted {
						sawExhaustedInTx.Store(true)
						tok, _ := rowInTx.QuotaData[quotaWriteTokenKey].(string)
						observedTokenInTx.Store(tok)
					}
					return nil, errors.New("injected channel table failure after quota write")
				}
				return next.Mutate(txCtx, m)
			})
		})

		checker := &stubModelPoolQuotaChecker{
			balanceOf: func(_ string) string {
				return upstreamBalanceVal.Load().(string)
			},
		}
		hc := httpclient.NewHttpClient()

		webhooks := make(chan string, 16)
		srv := newQuotaWebhookSinkServerForTest(t, webhooks)
		sysSvc := newTestSystemServiceWithWebhookConfig(t, client, WebhookNotifierConfig{
			Targets: []WebhookTarget{{
				Name:      "default",
				Enabled:   true,
				URL:       srv,
				TimeoutMs: 1000,
				Body:      `{"event":"{{.Event}}"}`,
			}},
			Subscriptions: []WebhookSubscription{
				{Event: EventChannelAutoDisabled, TargetNames: []string{"default"}},
				{Event: EventProviderQuotaExhausted, TargetNames: []string{"default"}},
			},
		})
		notifier := NewWebhookNotifier(sysSvc, httpclient.NewHttpClient())

		bus := events.NewBus()
		t.Cleanup(func() { _ = bus.Close(context.Background()) })
		credEvents := make(chan events.Event, 16)
		unsub := bus.Subscribe("fault-inject-cred", []string{
			events.TypeChannelCredentialDisabled,
			events.TypeChannelCredentialEnabled,
		}, func(_ context.Context, ev events.Event) {
			credEvents <- ev
		})
		t.Cleanup(unsub)

		modelCache := NewModelCacheService(ModelCacheServiceParams{Ent: client})
		t.Cleanup(modelCache.Stop)
		channelSvc := NewChannelService(ChannelServiceParams{
			ModelCache:      modelCache,
			CacheConfig:     xcache.Config{Mode: xcache.ModeMemory},
			Ent:             client,
			SystemService:   sysSvc,
			WebhookNotifier: notifier,
			EventBus:        bus,
			HttpClient:      hc,
		})
		t.Cleanup(channelSvc.Stop)

		quotaSvc := NewProviderQuotaService(ProviderQuotaServiceParams{
			Ent:             client,
			SystemService:   sysSvc,
			HttpClient:      hc,
			WebhookNotifier: notifier,
		})
		quotaSvc.checkers["opencode_go"] = checker
		quotaSvc.SetQuotaKeyReconciler(channelSvc)

		ch := client.Channel.Create().
			SetName("Fault Inject").
			SetType(channel.TypeOpencodeGo).
			SetStatus(channel.StatusEnabled).
			SetBaseURL("https://opencode.ai/zen/go/v1").
			SetSupportedModels([]string{modelPaid}).
			SetDefaultTestModel(modelPaid).
			SetCredentials(objects.ChannelCredentials{APIKeys: []string{keyOnly}}).
			SaveX(ctx)

		return ctx, client, ch, &injectFail, &sawExhaustedInTx, &observedTokenInTx, quotaSvc, credEvents, webhooks
	}

	t.Run("empty_initial_quota_row_insert_rolled_back", func(t *testing.T) {
		ctx, client, ch, injectFail, sawExhaustedInTx, _, quotaSvc, credEvents, webhooks := newFixture(t, "fault_inject_empty_insert_rollback")

		snap := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		qExhausted, err := quotaSvc.checkers["opencode_go"].CheckQuota(ctx, snap)
		require.NoError(t, err)
		require.Equal(t, "exhausted", qExhausted.Status)

		injectFail.Store(true)
		quotaSvc.reconcileAndSaveQuotaStatus(ctx, snap, "opencode_go", "", qExhausted, fixedNow, false, resolveQuotaCASBaseline(snap, nil))

		require.True(t, sawExhaustedInTx.Load(), "ProviderQuotaStatus INSERT must have executed inside the transaction before Channel update failed")
		count, err := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(ch.ID)).Count(ctx)
		require.NoError(t, err)
		require.Zero(t, count, "uncommitted ProviderQuotaStatus INSERT must be rolled back")

		dbCh := client.Channel.GetX(ctx, ch.ID)
		require.Equal(t, channel.StatusEnabled, dbCh.Status)
		require.Empty(t, dbCh.DisabledAPIKeys)
		require.Nil(t, quotaSvc.GetQuotaStatus(ctx, ch.ID), "quotaCache must not store rolled-back write")
		require.Empty(t, credEvents)
		require.Empty(t, webhooks)
	})

	t.Run("seeded_legacy_unversioned_row_update_rolled_back_then_upgrades_cleanly", func(t *testing.T) {
		ctx, client, ch, injectFail, sawExhaustedInTx, _, quotaSvc, credEvents, webhooks := newFixture(t, "fault_inject_legacy_unversioned_rollback")

		client.ProviderQuotaStatus.Create().
			SetChannelID(ch.ID).
			SetProviderType(providerquotastatus.ProviderTypeOpencodeGo).
			SetStatus(providerquotastatus.StatusAvailable).
			SetReady(true).
			SetQuotaData(map[string]any{"legacy_field": "v1"}).
			SetNextCheckAt(fixedNow.Add(-time.Minute)).
			SaveX(ctx)

		snap := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		qExhausted, err := quotaSvc.checkers["opencode_go"].CheckQuota(ctx, snap)
		require.NoError(t, err)

		injectFail.Store(true)
		quotaSvc.reconcileAndSaveQuotaStatus(ctx, snap, "opencode_go", "", qExhausted, fixedNow, false, resolveQuotaCASBaseline(snap, nil))

		require.True(t, sawExhaustedInTx.Load(), "ProviderQuotaStatus UPDATE must have executed inside the transaction before Channel update failed")
		persisted := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(ch.ID)).OnlyX(ctx)
		require.Equal(t, providerquotastatus.StatusAvailable, persisted.Status, "rolled-back UPDATE must restore available status")
		require.True(t, persisted.Ready)
		require.NotContains(t, persisted.QuotaData, quotaWriteTokenKey, "rolled-back UPDATE must not leave _write_token on legacy row")
		require.Empty(t, credEvents)
		require.Empty(t, webhooks)

		dbCh := client.Channel.GetX(ctx, ch.ID)
		require.Equal(t, channel.StatusEnabled, dbCh.Status)
		require.Empty(t, dbCh.DisabledAPIKeys)

		injectFail.Store(false)
		snapRetry := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		quotaSvc.reconcileAndSaveQuotaStatus(ctx, snapRetry, "opencode_go", "", qExhausted, fixedNow.Add(time.Second), false, resolveQuotaCASBaseline(snapRetry, nil))

		upgraded := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(ch.ID)).OnlyX(ctx)
		require.Equal(t, providerquotastatus.StatusExhausted, upgraded.Status)
		require.NotEmpty(t, upgraded.QuotaData[quotaWriteTokenKey], "clean commit must stamp _write_token onto upgraded legacy row")
		upgradedCh := client.Channel.GetX(ctx, ch.ID)
		require.Equal(t, channel.StatusDisabled, upgradedCh.Status)
		require.Len(t, upgradedCh.DisabledAPIKeys, 1)
	})

	t.Run("seeded_versioned_row_update_preserves_original_write_token_on_rollback", func(t *testing.T) {
		ctx, client, ch, injectFail, sawExhaustedInTx, observedTokenInTx, quotaSvc, credEvents, webhooks := newFixture(t, "fault_inject_versioned_rollback")

		const origToken = "seeded-orig-token-v1"
		client.ProviderQuotaStatus.Create().
			SetChannelID(ch.ID).
			SetProviderType(providerquotastatus.ProviderTypeOpencodeGo).
			SetStatus(providerquotastatus.StatusAvailable).
			SetReady(true).
			SetQuotaData(map[string]any{quotaWriteTokenKey: origToken}).
			SetNextCheckAt(fixedNow.Add(-time.Minute)).
			SaveX(ctx)

		snap := client.Channel.Query().Where(channel.IDEQ(ch.ID)).WithProviderQuotaStatus().OnlyX(ctx)
		qExhausted, err := quotaSvc.checkers["opencode_go"].CheckQuota(ctx, snap)
		require.NoError(t, err)

		injectFail.Store(true)
		quotaSvc.reconcileAndSaveQuotaStatus(ctx, snap, "opencode_go", "", qExhausted, fixedNow, false, resolveQuotaCASBaseline(snap, nil))

		require.True(t, sawExhaustedInTx.Load())
		txTok, _ := observedTokenInTx.Load().(string)
		require.NotEmpty(t, txTok)
		require.NotEqual(t, origToken, txTok, "in-transaction UPDATE must have written a new _write_token before rollback")

		persisted := client.ProviderQuotaStatus.Query().Where(providerquotastatus.ChannelIDEQ(ch.ID)).OnlyX(ctx)
		require.Equal(t, providerquotastatus.StatusAvailable, persisted.Status)
		require.True(t, persisted.Ready)
		require.Equal(t, origToken, persisted.QuotaData[quotaWriteTokenKey], "rollback must restore exact original _write_token")

		dbCh := client.Channel.GetX(ctx, ch.ID)
		require.Equal(t, channel.StatusEnabled, dbCh.Status)
		require.Empty(t, dbCh.DisabledAPIKeys)
		require.Empty(t, credEvents)
		require.Empty(t, webhooks)
	})
}

func TestQuotaWriteTokenPredicate_CrossDialectSQL(t *testing.T) {
	dialects := []struct {
		name           string
		dialect        string
		expectJSONHint string
	}{
		{name: "sqlite", dialect: dialect.SQLite, expectJSONHint: "JSON_"},
		{name: "postgres", dialect: dialect.Postgres, expectJSONHint: "quota_data"},
		{name: "mysql", dialect: dialect.MySQL, expectJSONHint: "JSON_"},
	}

	for _, d := range dialects {
		t.Run(d.name+"_with_existing_token", func(t *testing.T) {
			sel := entsql.Dialect(d.dialect).Select().From(entsql.Table(providerquotastatus.Table))
			quotaWriteTokenPredicate("tok-abc-123", true)(sel)
			query, args := sel.Query()
			require.Contains(t, query, d.expectJSONHint)
			require.Contains(t, fmt.Sprint(args), "tok-abc-123")
		})

		t.Run(d.name+"_legacy_missing_token", func(t *testing.T) {
			sel := entsql.Dialect(d.dialect).Select().From(entsql.Table(providerquotastatus.Table))
			quotaWriteTokenPredicate("", false)(sel)
			query, args := sel.Query()
			require.Contains(t, query, "IS NULL")
			require.Contains(t, query, "NOT")
			require.Contains(t, query, d.expectJSONHint)
			require.NotEmpty(t, fmt.Sprint(query, args))
		})
	}
}

func TestModelQuota_RoundRobinSuccessRotatesAcrossEligibleSubsetWhenGlobalCursorIneligible(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:rr_success_model_subset?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	const (
		keyA      = "key_sub_only_a"
		keyB      = "key_paid_b"
		keyC      = "key_paid_c"
		keyD      = "key_paid_d"
		modelSub  = "glm-5"
		modelPaid = "gpt-5.4"
	)

	checker := &stubModelPoolQuotaChecker{
		subModels:  map[string]bool{modelSub: true},
		hasSubKeys: map[string]bool{keyA: true},
		balanceOf: func(key string) string {
			if key == keyA {
				return "0"
			}
			return "15.00"
		},
	}

	mockSysSvc := &SystemService{
		AbstractService: &AbstractService{db: client},
		Cache:           xcache.NewFromConfig[ent.System](xcache.Config{Mode: xcache.ModeMemory}),
	}
	modelCache := NewModelCacheService(ModelCacheServiceParams{Ent: client})
	t.Cleanup(modelCache.Stop)
	svc := NewChannelService(ChannelServiceParams{
		ModelCache:    modelCache,
		CacheConfig:   xcache.Config{Mode: xcache.ModeMemory},
		Ent:           client,
		SystemService: mockSysSvc,
		HttpClient:    httpclient.NewHttpClient(),
	})
	t.Cleanup(svc.Stop)

	quotaSvc := &ProviderQuotaService{AbstractService: &AbstractService{db: client}, quotaKeyReconciler: svc}

	ch := client.Channel.Create().
		SetName("RR Success Mixed Subset").
		SetType(channel.TypeOpencodeGo).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://opencode.ai/zen/go/v1").
		SetSupportedModels([]string{modelSub, modelPaid}).
		SetDefaultTestModel(modelSub).
		SetCredentials(objects.ChannelCredentials{APIKeys: []string{keyA, keyB, keyC, keyD}}).
		SetSettings(&objects.ChannelSettings{
			APIKeyStrategy:              lo.ToPtr(objects.APIKeyStrategyRoundRobinSuccess),
			APIKeyRoundRobinSwitchAfter: lo.ToPtr(2),
		}).
		SaveX(ctx)

	q, err := checker.CheckQuota(ctx, ch)
	require.NoError(t, err)
	quotaSvc.reconcileAndSaveQuotaStatus(ctx, ch, "opencode_go", "", q, time.Now().UTC(), false, resolveQuotaCASBaseline(ch, nil))
	require.NoError(t, svc.enabledChannelsCache.Load(ctx, true))

	pickWithScope := func(model string) (string, string) {
		t.Helper()
		reqCtx := contexts.EnsureContainer(ctx)
		serving := svc.GetEnabledChannel(ch.ID)
		require.NotNil(t, serving)
		req, reqErr := serving.Outbound.TransformRequest(reqCtx, &llm.Request{
			Model:    model,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
		})
		require.NoError(t, reqErr)
		ctxKey, hasKey := contexts.GetChannelAPIKey(reqCtx)
		require.True(t, hasKey)
		require.Equal(t, req.Auth.APIKey, ctxKey)
		modelScope, _ := contexts.GetChannelAPIKeyModelScope(reqCtx)
		return req.Auth.APIKey, modelScope
	}
	recordOutcome := func(apiKey, modelScope string, success bool) {
		t.Helper()
		perf := &PerformanceRecord{
			ChannelID:        ch.ID,
			APIKey:           apiKey,
			APIKeyModelScope: modelScope,
			StartTime:        time.Now().Add(-20 * time.Millisecond),
		}
		if success {
			perf.MarkSuccess()
		} else {
			perf.MarkFailed(http.StatusBadGateway)
		}
		svc.RecordPerformance(ctx, perf)
	}

	// 1. A subscription-model call sets the channel's global rrSuccessCursor to keyA (unscoped).
	subKey, subScope := pickWithScope(modelSub)
	require.Equal(t, keyA, subKey)
	require.Empty(t, subScope)

	// 2. Paid-model requests can only use [keyB, keyC, keyD]. With switchAfter=2,
	// keyB serves two successful requests, ignoring failures, then rotates to keyC!
	paidKey, paidScope := pickWithScope(modelPaid)
	require.Equal(t, keyB, paidKey)
	require.Equal(t, modelPaid, paidScope)
	recordOutcome(paidKey, paidScope, true)

	paidKey, paidScope = pickWithScope(modelPaid)
	require.Equal(t, keyB, paidKey, "1st success (< switchAfter=2) stays on keyB")

	// A failed attempt must not advance the narrowed cursor.
	recordOutcome(paidKey, paidScope, false)
	paidKey, paidScope = pickWithScope(modelPaid)
	require.Equal(t, keyB, paidKey)

	recordOutcome(paidKey, paidScope, true)
	paidKey, paidScope = pickWithScope(modelPaid)
	require.Equal(t, keyC, paidKey, "2nd success on keyB must advance narrowed cursor to keyC")
	require.Equal(t, modelPaid, paidScope)

	// 3. Meanwhile, subscription-model traffic still owns its unscoped cursor at keyA!
	subKey, subScope = pickWithScope(modelSub)
	require.Equal(t, keyA, subKey)
	require.Empty(t, subScope)
	recordOutcome(subKey, subScope, true)
	recordOutcome(subKey, subScope, true)
	subKey, _ = pickWithScope(modelSub)
	require.Equal(t, keyB, subKey, "unscoped cursor advances keyA -> keyB after 2 successes")

	// 4. While paid cursor is on keyC (1 success done), disable keyD so after keyC's
	// 2nd success it wraps past keyA directly to keyB!
	recordOutcome(keyC, modelPaid, true)
	paidKey, _ = pickWithScope(modelPaid)
	require.Equal(t, keyC, paidKey)
	staleServing := svc.GetEnabledChannel(ch.ID)
	require.NoError(t, svc.DisableAPIKey(ctx, ch.ID, keyD, 403, "manual disable keyD"))
	require.NoError(t, svc.enabledChannelsCache.Load(ctx, true))

	recordOutcome(keyC, modelPaid, true)
	paidKey, _ = pickWithScope(modelPaid)
	require.Equal(t, keyB, paidKey, "after keyD is disabled and keyA is ineligible, keyC wraps cleanly to keyB")

	// 5. A stale pre-reload snapshot must never rewind the active model cursor.
	staleReq, err := staleServing.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
		Model:    modelPaid,
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("stale")}}},
	})
	require.NoError(t, err)
	require.Equal(t, keyB, staleReq.Auth.APIKey)
	paidKey, _ = pickWithScope(modelPaid)
	require.Equal(t, keyB, paidKey)
}

type stubPerKeyEligibleModelsChecker struct {
	allowedModelsByKey map[string][]string
}

func (c *stubPerKeyEligibleModelsChecker) SupportsChannel(ch *ent.Channel) bool {
	return ch != nil && ch.Type == channel.TypeOpencodeGo
}

func (c *stubPerKeyEligibleModelsChecker) CheckQuota(ctx context.Context, ch *ent.Channel) (provider_quota.QuotaData, error) {
	now := time.Now().UTC()
	return provider_quota.CollectAPIKeyQuotas(ctx, ch, "opencode_go", now, func(_ context.Context, ch *ent.Channel, apiKey string) (provider_quota.QuotaData, error) {
		allowed := c.allowedModelsByKey[apiKey]
		allModelsAllowed := len(allowed) == len(ch.SupportedModels)
		if allModelsAllowed {
			return provider_quota.QuotaData{
				Status:       "available",
				ProviderType: "opencode_go",
				Ready:        true,
				Limits: []provider_quota.QuotaLimitStatus{
					{
						Type:       provider_quota.QuotaLimitTypeToken,
						Status:     "available",
						UsageRatio: 0.1,
						Ready:      true,
						Window:     provider_quota.QuotaWindowMonthly,
					},
				},
			}, nil
		}
		return provider_quota.QuotaData{
			Status:       "available",
			ProviderType: "opencode_go",
			Ready:        true,
			Limits: []provider_quota.QuotaLimitStatus{
				{
					Type:              provider_quota.QuotaLimitTypeToken,
					Status:            "available",
					UsageRatio:        0.1,
					Ready:             true,
					Window:            provider_quota.QuotaWindowMonthly,
					AvailabilityGroup: provider_quota.ModelPoolsAvailabilityGroup,
					Models:            allowed,
				},
				{
					Type:              provider_quota.QuotaLimitTypeToken,
					Status:            "exhausted",
					UsageRatio:        1.0,
					Ready:             false,
					Window:            provider_quota.QuotaWindowCredits,
					AvailabilityGroup: provider_quota.ModelPoolsAvailabilityGroup,
					ExcludeModels:     allowed,
				},
			},
		}, nil
	})
}

func TestModelQuota_RoundRobinSuccessCrossModelIsolation(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:rr_success_cross_model_isolation?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	const (
		keyA     = "key_a"
		keyB     = "key_b"
		keyC     = "key_c"
		modelSub = "glm-5"
		modelX   = "model-x"
		modelY   = "model-y"
	)

	// Eligibility matrix:
	//   modelSub: [keyA, keyB, keyC] (unscoped, all keys eligible)
	//   modelX:   [keyB]             (narrowed, only keyB)
	//   modelY:   [keyB, keyC]       (narrowed, shares keyB with modelX and modelSub)
	checker := &stubPerKeyEligibleModelsChecker{
		allowedModelsByKey: map[string][]string{
			keyA: {modelSub},
			keyB: {modelSub, modelX, modelY},
			keyC: {modelSub, modelY},
		},
	}

	mockSysSvc := &SystemService{
		AbstractService: &AbstractService{db: client},
		Cache:           xcache.NewFromConfig[ent.System](xcache.Config{Mode: xcache.ModeMemory}),
	}
	modelCache := NewModelCacheService(ModelCacheServiceParams{Ent: client})
	t.Cleanup(modelCache.Stop)
	svc := NewChannelService(ChannelServiceParams{
		ModelCache:    modelCache,
		CacheConfig:   xcache.Config{Mode: xcache.ModeMemory},
		Ent:           client,
		SystemService: mockSysSvc,
		HttpClient:    httpclient.NewHttpClient(),
	})
	t.Cleanup(svc.Stop)

	quotaSvc := &ProviderQuotaService{AbstractService: &AbstractService{db: client}, quotaKeyReconciler: svc}

	ch := client.Channel.Create().
		SetName("RR Success Cross Model Isolation").
		SetType(channel.TypeOpencodeGo).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://opencode.ai/zen/go/v1").
		SetSupportedModels([]string{modelSub, modelX, modelY}).
		SetDefaultTestModel(modelSub).
		SetCredentials(objects.ChannelCredentials{APIKeys: []string{keyA, keyB, keyC}}).
		SetSettings(&objects.ChannelSettings{
			APIKeyStrategy:              lo.ToPtr(objects.APIKeyStrategyRoundRobinSuccess),
			APIKeyRoundRobinSwitchAfter: lo.ToPtr(2),
		}).
		SaveX(ctx)

	q, err := checker.CheckQuota(ctx, ch)
	require.NoError(t, err)
	quotaSvc.reconcileAndSaveQuotaStatus(ctx, ch, "opencode_go", "", q, time.Now().UTC(), false, resolveQuotaCASBaseline(ch, nil))
	require.NoError(t, svc.enabledChannelsCache.Load(ctx, true))

	pick := func(model string) (string, string) {
		t.Helper()
		reqCtx := contexts.EnsureContainer(ctx)
		serving := svc.GetEnabledChannel(ch.ID)
		require.NotNil(t, serving)
		req, reqErr := serving.Outbound.TransformRequest(reqCtx, &llm.Request{
			Model:    model,
			Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
		})
		require.NoError(t, reqErr)
		scope, _ := contexts.GetChannelAPIKeyModelScope(reqCtx)
		return req.Auth.APIKey, scope
	}
	complete := func(apiKey, scope string, success bool) {
		t.Helper()
		perf := &PerformanceRecord{
			ChannelID:        ch.ID,
			APIKey:           apiKey,
			APIKeyModelScope: scope,
			StartTime:        time.Now().Add(-20 * time.Millisecond),
		}
		if success {
			perf.MarkSuccess()
		} else {
			perf.MarkFailed(http.StatusServiceUnavailable)
		}
		svc.RecordPerformance(ctx, perf)
	}

	// 1. modelSub initializes global cursor at keyA; modelY initializes its cursor at keyB (0 successes).
	gotSub, scopeSub := pick(modelSub)
	require.Equal(t, keyA, gotSub)
	require.Empty(t, scopeSub)

	gotY, scopeY := pick(modelY)
	require.Equal(t, keyB, gotY)
	require.Equal(t, modelY, scopeY)

	// 2. modelX shares keyB and succeeds TWICE. This MUST NOT advance modelY's cursor!
	for range 2 {
		gotX, scopeX := pick(modelX)
		require.Equal(t, keyB, gotX)
		require.Equal(t, modelX, scopeX)
		complete(gotX, scopeX, true)
	}
	gotYAfterX, _ := pick(modelY)
	require.Equal(t, keyB, gotYAfterX, "modelX successes on shared keyB must never advance modelY")

	// 3. Failed requests on modelY, modelX, and modelSub must not advance any cursor.
	complete(keyB, modelY, false)
	complete(keyB, modelX, false)
	complete(keyA, "", false)
	gotYAfterFail, _ := pick(modelY)
	require.Equal(t, keyB, gotYAfterFail)
	gotSubAfterFail, _ := pick(modelSub)
	require.Equal(t, keyA, gotSubAfterFail)

	// 4. modelY accumulates its own switchAfter=2 threshold independently:
	// 1st modelY success keeps keyB; 2nd modelY success rotates keyB -> keyC.
	complete(keyB, modelY, true)
	gotY1, _ := pick(modelY)
	require.Equal(t, keyB, gotY1, "modelY had only 1 success (< switchAfter=2) and must remain on keyB")

	complete(keyB, modelY, true)
	gotY2, _ := pick(modelY)
	require.Equal(t, keyC, gotY2, "modelY's 2nd own success must rotate modelY from keyB to keyC")

	// 5. Move both global cursor (modelSub) and modelY cursor onto keyB so all three
	// cursors share keyB simultaneously, then verify model-scoped successes do NOT
	// advance the global cursor!
	complete(keyA, "", true)
	complete(keyA, "", true)
	gotSubOnB, scopeSubOnB := pick(modelSub)
	require.Equal(t, keyB, gotSubOnB)
	require.Empty(t, scopeSubOnB)

	complete(keyC, modelY, true)
	complete(keyC, modelY, true)
	gotYBackOnB, _ := pick(modelY)
	require.Equal(t, keyB, gotYBackOnB)

	// Both modelY and modelX succeed twice on keyB: modelY moves keyB -> keyC,
	// while global cursor (modelSub) must still be on keyB with count == 0!
	complete(keyB, modelY, true)
	complete(keyB, modelY, true)
	complete(keyB, modelX, true)
	complete(keyB, modelX, true)

	gotYMovedToC, _ := pick(modelY)
	require.Equal(t, keyC, gotYMovedToC)

	gotSubStillOnB, _ := pick(modelSub)
	require.Equal(t, keyB, gotSubStillOnB, "model-scoped successes on keyB must never advance global cursor")
	complete(keyB, "", true)
	gotSubAfter1OwnSuccess, _ := pick(modelSub)
	require.Equal(t, keyB, gotSubAfter1OwnSuccess, "global cursor must have had 0 prior successes counted")
	complete(keyB, "", true)
	gotSubMovedToC, _ := pick(modelSub)
	require.Equal(t, keyC, gotSubMovedToC, "global cursor rotates keyB -> keyC after its own 2nd success")

	// 6. Conversely, Realtime / unscoped successes on keyC advance the global cursor
	// (keyC -> keyA) without touching modelY's cursor sitting on keyC!
	serving := svc.GetEnabledChannel(ch.ID)
	rtKey, rtErr := serving.RealtimeAPIKey(contexts.EnsureContainer(ctx))
	require.NoError(t, rtErr)
	require.Equal(t, keyC, rtKey)
	svc.RecordRealtimeCredentialSuccess(ch.ID, rtKey)
	svc.RecordRealtimeCredentialSuccess(ch.ID, rtKey)

	gotSubWrappedToA, _ := pick(modelSub)
	require.Equal(t, keyA, gotSubWrappedToA, "Realtime unscoped successes advance global cursor keyC -> keyA")

	gotYStillOnC, _ := pick(modelY)
	require.Equal(t, keyC, gotYStillOnC, "unscoped/Realtime successes on keyC must not advance modelY cursor")
	complete(keyC, modelY, true)
	gotYStillOnCAfter1, _ := pick(modelY)
	require.Equal(t, keyC, gotYStillOnCAfter1, "modelY cursor must have had 0 prior successes counted on keyC")
	complete(keyC, modelY, true)
	gotYWrappedToB, _ := pick(modelY)
	require.Equal(t, keyB, gotYWrappedToB, "modelY rotates keyC -> keyB after its own 2nd success")
}

type coldStartUnknownStubChecker struct {
	primaryUnknown *atomic.Bool
	backupBalance  *atomic.Value
	subModel       string
}

func (c *coldStartUnknownStubChecker) SupportsChannel(ch *ent.Channel) bool {
	return ch != nil && ch.Type == channel.TypeOpencodeGo
}

func (c *coldStartUnknownStubChecker) CheckQuota(ctx context.Context, ch *ent.Channel) (provider_quota.QuotaData, error) {
	now := time.Now().UTC()
	return provider_quota.CollectAPIKeyQuotas(ctx, ch, "opencode_go", now, func(_ context.Context, ch *ent.Channel, apiKey string) (provider_quota.QuotaData, error) {
		if strings.Contains(apiKey, "primary") && c.primaryUnknown.Load() {
			return provider_quota.QuotaData{
				Status:       "unknown",
				ProviderType: "opencode_go",
				Ready:        false,
			}, nil
		}
		bal := "0"
		if strings.Contains(apiKey, "backup") {
			bal = c.backupBalance.Load().(string)
		}
		if bal != "0" {
			return provider_quota.QuotaData{
				Status:       "available",
				ProviderType: "opencode_go",
				Ready:        true,
			}, nil
		}
		return provider_quota.QuotaData{
			Status:       "available",
			ProviderType: "opencode_go",
			Ready:        true,
			Limits: []provider_quota.QuotaLimitStatus{
				{
					Type:              provider_quota.QuotaLimitTypeToken,
					Status:            "available",
					UsageRatio:        0.1,
					Ready:             true,
					Window:            provider_quota.QuotaWindowMonthly,
					AvailabilityGroup: provider_quota.ModelPoolsAvailabilityGroup,
					Models:            []string{c.subModel},
				},
				{
					Type:              provider_quota.QuotaLimitTypeToken,
					Status:            "exhausted",
					UsageRatio:        1,
					Ready:             false,
					Window:            provider_quota.QuotaWindowCredits,
					AvailabilityGroup: provider_quota.ModelPoolsAvailabilityGroup,
					ExcludeModels:     []string{c.subModel},
				},
			},
		}, nil
	})
}

func TestModelQuota_ColdStartUnverifiedKeyDeprioritization(t *testing.T) {
	provider_quota.ClearObservedAccountModelLimitsForTest()
	client := enttest.NewEntClient(t, "sqlite3", "file:cold_start_unverified_deprioritization?mode=memory&_fk=0")
	t.Cleanup(func() { _ = client.Close() })

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	fixedNow := time.Date(2026, 4, 18, 12, 0, 0, 0, time.UTC)

	const (
		keyPrimary = "sk-cold-primary"
		keyBackup  = "sk-cold-backup"
		modelSub   = "sub-model"
		modelPaid  = "paid-model"
	)

	var primaryUnknown atomic.Bool
	var backupBalance atomic.Value
	primaryUnknown.Store(true)
	backupBalance.Store("12.00")

	checker := &coldStartUnknownStubChecker{
		primaryUnknown: &primaryUnknown,
		backupBalance:  &backupBalance,
		subModel:       modelSub,
	}

	hc := httpclient.NewHttpClient()
	mockSysSvc := &SystemService{
		AbstractService: &AbstractService{db: client},
		Cache:           xcache.NewFromConfig[ent.System](xcache.Config{Mode: xcache.ModeMemory}),
	}
	modelCache := NewModelCacheService(ModelCacheServiceParams{Ent: client})
	t.Cleanup(modelCache.Stop)
	svc := NewChannelService(ChannelServiceParams{
		ModelCache:      modelCache,
		CacheConfig:     xcache.Config{Mode: xcache.ModeMemory},
		Ent:             client,
		SystemService:   mockSysSvc,
		WebhookNotifier: NewWebhookNotifier(mockSysSvc, hc),
		HttpClient:      hc,
	})
	t.Cleanup(svc.Stop)

	quotaSvc := &ProviderQuotaService{
		AbstractService:    &AbstractService{db: client},
		WebhookNotifier:    NewWebhookNotifier(mockSysSvc, hc),
		quotaKeyReconciler: svc,
		checkers:           map[string]provider_quota.QuotaChecker{"opencode_go": checker},
	}

	entCh := client.Channel.Create().
		SetName("Cold Start Unverified Key Deprioritization").
		SetType(channel.TypeOpencodeGo).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://opencode.ai/zen/go/v1").
		SetSupportedModels([]string{modelSub, modelPaid}).
		SetDefaultTestModel(modelSub).
		SetCredentials(objects.ChannelCredentials{APIKeys: []string{keyPrimary, keyBackup}}).
		SetSettings(&objects.ChannelSettings{APIKeyStrategy: lo.ToPtr(objects.APIKeyStrategyPriority)}).
		SaveX(ctx)

	// 1. Cold start: keyPrimary is unverified unknown; keyBackup is confirmed available ($12).
	snap1 := client.Channel.Query().Where(channel.IDEQ(entCh.ID)).WithProviderQuotaStatus().OnlyX(ctx)
	qCold, err := checker.CheckQuota(ctx, snap1)
	require.NoError(t, err)

	// Tier 3 (direct unreconciled build) prefers confirmed keyBackup over cold-start unknown keyPrimary.
	directBuilt, err := svc.buildChannelWithOutbounds(snap1)
	require.NoError(t, err)
	t.Cleanup(func() { stopChannelOutbounds(directBuilt) })
	directReq, err := directBuilt.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
		Model:    modelPaid,
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
	})
	require.NoError(t, err)
	require.Equal(t, keyBackup, directReq.Auth.APIKey)

	// Tier 1 (reconciled serving cache) prefers confirmed keyBackup.
	quotaSvc.reconcileAndSaveQuotaStatus(ctx, snap1, "opencode_go", "", qCold, fixedNow, false, resolveQuotaCASBaseline(snap1, nil))
	require.NoError(t, svc.enabledChannelsCache.Load(ctx, true))
	serving1 := svc.GetEnabledChannel(entCh.ID)
	require.NotNil(t, serving1)
	tier1Req, err := serving1.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
		Model:    modelPaid,
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
	})
	require.NoError(t, err)
	require.Equal(t, keyBackup, tier1Req.Auth.APIKey)

	// Tier 2 (restarted ChannelService reading persisted DB edge) prefers confirmed keyBackup.
	provider_quota.ClearObservedAccountModelLimitsForTest()
	restartedSvc := NewChannelServiceForTest(client)
	t.Cleanup(restartedSvc.Stop)
	dbBuilt, err := restartedSvc.GetChannel(ctx, entCh.ID)
	require.NoError(t, err)
	t.Cleanup(func() { stopChannelOutbounds(dbBuilt) })
	tier2Req, err := dbBuilt.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
		Model:    modelPaid,
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
	})
	require.NoError(t, err)
	require.Equal(t, keyBackup, tier2Req.Auth.APIKey)

	// 2. Fallback: when keyBackup is confirmed exhausted for modelPaid ($0) and zero confirmed-eligible keys exist,
	// selection falls back to unverified keyPrimary instead of globally blocking unknown keys.
	backupBalance.Store("0")
	snap2 := client.Channel.Query().Where(channel.IDEQ(entCh.ID)).WithProviderQuotaStatus().OnlyX(ctx)
	qNoConfirmedPaid, err := checker.CheckQuota(ctx, snap2)
	require.NoError(t, err)
	quotaSvc.reconcileAndSaveQuotaStatus(ctx, snap2, "opencode_go", "", qNoConfirmedPaid, fixedNow.Add(time.Minute), false, resolveQuotaCASBaseline(snap2, nil))
	require.NoError(t, svc.enabledChannelsCache.Load(ctx, true))

	serving2 := svc.GetEnabledChannel(entCh.ID)
	require.NotNil(t, serving2)
	fallbackReq, err := serving2.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
		Model:    modelPaid,
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
	})
	require.NoError(t, err)
	require.Equal(t, keyPrimary, fallbackReq.Auth.APIKey)

	// 3. Recovery: once keyPrimary becomes confirmed ($0 balance, eligible for modelSub) and keyBackup is funded ($12),
	// keyPrimary reclaims Priority #1 for modelSub while modelPaid selects keyBackup.
	backupBalance.Store("12.00")
	primaryUnknown.Store(false)
	snap3 := client.Channel.Query().Where(channel.IDEQ(entCh.ID)).WithProviderQuotaStatus().OnlyX(ctx)
	qRecovered, err := checker.CheckQuota(ctx, snap3)
	require.NoError(t, err)
	quotaSvc.reconcileAndSaveQuotaStatus(ctx, snap3, "opencode_go", "", qRecovered, fixedNow.Add(2*time.Minute), false, resolveQuotaCASBaseline(snap3, nil))
	require.NoError(t, svc.enabledChannelsCache.Load(ctx, true))

	serving3 := svc.GetEnabledChannel(entCh.ID)
	require.NotNil(t, serving3)
	subReq, err := serving3.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
		Model:    modelSub,
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
	})
	require.NoError(t, err)
	require.Equal(t, keyPrimary, subReq.Auth.APIKey)

	paidReq, err := serving3.Outbound.TransformRequest(contexts.EnsureContainer(ctx), &llm.Request{
		Model:    modelPaid,
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
	})
	require.NoError(t, err)
	require.Equal(t, keyBackup, paidReq.Auth.APIKey)
}
