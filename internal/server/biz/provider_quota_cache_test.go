package biz

import (
	"sync"
	"testing"
	"time"

	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
)

func TestProviderQuotaService_GetQuotaStatus_ReturnsCorrectData(t *testing.T) {
	svc := &ProviderQuotaService{
		quotaCache: sync.Map{},
	}

	svc.quotaCache.Store(1, &QuotaChannelStatus{Status: providerquotastatus.StatusAvailable, Ready: true})
	svc.quotaCache.Store(2, &QuotaChannelStatus{Status: providerquotastatus.StatusExhausted, Ready: false})
	svc.quotaCache.Store(3, &QuotaChannelStatus{Status: providerquotastatus.StatusWarning, Ready: true})

	status1 := svc.GetQuotaStatus(t.Context(), 1)
	assert.NotNil(t, status1)
	assert.Equal(t, providerquotastatus.StatusAvailable, status1.Status)
	assert.True(t, status1.Ready)

	status2 := svc.GetQuotaStatus(t.Context(), 2)
	assert.NotNil(t, status2)
	assert.Equal(t, providerquotastatus.StatusExhausted, status2.Status)
	assert.False(t, status2.Ready)

	status3 := svc.GetQuotaStatus(t.Context(), 3)
	assert.NotNil(t, status3)
	assert.Equal(t, providerquotastatus.StatusWarning, status3.Status)
	assert.True(t, status3.Ready)
}

func TestProviderQuotaService_GetQuotaStatus_UnknownChannel(t *testing.T) {
	svc := &ProviderQuotaService{
		quotaCache: sync.Map{},
	}

	status := svc.GetQuotaStatus(t.Context(), 999)
	assert.Nil(t, status)
}

func TestProviderQuotaService_UpdateQuotaCache(t *testing.T) {
	svc := &ProviderQuotaService{
		quotaCache: sync.Map{},
	}

	svc.updateQuotaCache(1, nil, QuotaChannelStatus{Status: providerquotastatus.StatusAvailable, Ready: true})
	svc.updateQuotaCache(2, nil, QuotaChannelStatus{Status: providerquotastatus.StatusExhausted, Ready: false})

	status1 := svc.GetQuotaStatus(t.Context(), 1)
	assert.NotNil(t, status1)
	assert.Equal(t, providerquotastatus.StatusAvailable, status1.Status)
	assert.True(t, status1.Ready)

	status2 := svc.GetQuotaStatus(t.Context(), 2)
	assert.NotNil(t, status2)
	assert.Equal(t, providerquotastatus.StatusExhausted, status2.Status)
	assert.False(t, status2.Ready)
}

func TestProviderQuotaService_UpdateQuotaCache_Overwrite(t *testing.T) {
	svc := &ProviderQuotaService{
		quotaCache: sync.Map{},
	}

	svc.updateQuotaCache(1, nil, QuotaChannelStatus{Status: providerquotastatus.StatusAvailable, Ready: true})
	svc.updateQuotaCache(1, nil, QuotaChannelStatus{Status: providerquotastatus.StatusExhausted, Ready: false})

	status := svc.GetQuotaStatus(t.Context(), 1)
	assert.NotNil(t, status)
	assert.Equal(t, providerquotastatus.StatusExhausted, status.Status)
	assert.False(t, status.Ready)
}

func TestProviderQuotaService_ConcurrentAccess(t *testing.T) {
	svc := &ProviderQuotaService{
		quotaCache: sync.Map{},
	}

	var wg sync.WaitGroup
	const goroutines = 50

	wg.Add(goroutines)
	for i := range goroutines {
		go func(id int) {
			defer wg.Done()
			svc.updateQuotaCache(id, nil, QuotaChannelStatus{Status: providerquotastatus.StatusAvailable, Ready: true})
		}(i)
	}

	wg.Add(goroutines)
	for i := range goroutines {
		go func(id int) {
			defer wg.Done()
			_ = svc.GetQuotaStatus(t.Context(), id)
		}(i)
	}

	wg.Wait()

	for i := range goroutines {
		status := svc.GetQuotaStatus(t.Context(), i)
		assert.NotNil(t, status, "channel %d should have quota status", i)
		assert.Equal(t, providerquotastatus.StatusAvailable, status.Status)
		assert.True(t, status.Ready)
	}
}

func TestProviderQuotaService_ConcurrentReadWrite(t *testing.T) {
	svc := &ProviderQuotaService{
		quotaCache: sync.Map{},
	}

	svc.updateQuotaCache(1, nil, QuotaChannelStatus{Status: providerquotastatus.StatusAvailable, Ready: true})

	var wg sync.WaitGroup
	const iterations = 100

	wg.Add(iterations)
	for range iterations {
		go func() {
			defer wg.Done()
			svc.updateQuotaCache(1, nil, QuotaChannelStatus{Status: providerquotastatus.StatusExhausted, Ready: false})
		}()
	}

	wg.Add(iterations)
	for range iterations {
		go func() {
			defer wg.Done()
			_ = svc.GetQuotaStatus(t.Context(), 1)
		}()
	}

	wg.Wait()

	status := svc.GetQuotaStatus(t.Context(), 1)
	assert.NotNil(t, status)
	assert.Equal(t, providerquotastatus.StatusExhausted, status.Status)
	assert.False(t, status.Ready)
}

func TestProviderQuotaService_UpdateQuotaCache_WithLimits(t *testing.T) {
	svc := &ProviderQuotaService{
		quotaCache: sync.Map{},
	}

	limits := []provider_quota.QuotaLimitStatus{
		{Type: provider_quota.QuotaLimitTypeToken, Status: "available", UsageRatio: 0.3, Ready: true},
		{Type: provider_quota.QuotaLimitTypeImage, Status: "exhausted", UsageRatio: 1.0, Ready: false},
	}

	svc.updateQuotaCache(1, nil, QuotaChannelStatus{Status: providerquotastatus.StatusWarning, Ready: true, Limits: limits})

	status := svc.GetQuotaStatus(t.Context(), 1)
	assert.NotNil(t, status)
	assert.Equal(t, providerquotastatus.StatusWarning, status.Status)
	assert.True(t, status.Ready)
	assert.Len(t, status.Limits, 2)

	assert.Equal(t, provider_quota.QuotaLimitTypeToken, status.Limits[0].Type)
	assert.Equal(t, "available", status.Limits[0].Status)
	assert.InDelta(t, 0.3, status.Limits[0].UsageRatio, 0.001)
	assert.True(t, status.Limits[0].Ready)

	assert.Equal(t, provider_quota.QuotaLimitTypeImage, status.Limits[1].Type)
	assert.Equal(t, "exhausted", status.Limits[1].Status)
	assert.InDelta(t, 1.0, status.Limits[1].UsageRatio, 0.001)
	assert.False(t, status.Limits[1].Ready)

	effectiveStatus, ready := status.EffectiveStatus(provider_quota.QuotaLimitTypeImage)
	assert.Equal(t, providerquotastatus.StatusExhausted, effectiveStatus)
	assert.False(t, ready)

	effectiveStatus, ready = status.EffectiveStatus(provider_quota.QuotaLimitTypeToken)
	assert.Equal(t, providerquotastatus.StatusAvailable, effectiveStatus)
	assert.True(t, ready)
}

func TestMergeAndExtractLimitsRoundTrip(t *testing.T) {
	svc := &ProviderQuotaService{}
	resetAt := time.Date(2025, 1, 15, 10, 30, 0, 0, time.UTC)

	t.Run("basic round trip", func(t *testing.T) {
		quotaData := provider_quota.QuotaData{
			Status:       "available",
			ProviderType: "test",
			RawData:      map[string]any{"key": "value"},
			Limits: []provider_quota.QuotaLimitStatus{
				{Type: provider_quota.QuotaLimitTypeToken, Status: "available", UsageRatio: 0.3, Ready: true},
				{Type: provider_quota.QuotaLimitTypeImage, Status: "exhausted", UsageRatio: 1.0, Ready: false, NextResetAt: &resetAt},
			},
		}

		merged := svc.mergeLimitsIntoQuotaData(quotaData)
		extracted := extractLimitsFromQuotaData(merged)

		assert.Len(t, extracted, 2)
		tokenLimits := lo.Filter(extracted, func(l provider_quota.QuotaLimitStatus, _ int) bool {
			return l.Type == provider_quota.QuotaLimitTypeToken
		})
		assert.Len(t, tokenLimits, 1)
		assert.Equal(t, "available", tokenLimits[0].Status)
		assert.InDelta(t, 0.3, tokenLimits[0].UsageRatio, 0.001)
		assert.True(t, tokenLimits[0].Ready)
		assert.Nil(t, tokenLimits[0].NextResetAt)

		imageLimits := lo.Filter(extracted, func(l provider_quota.QuotaLimitStatus, _ int) bool {
			return l.Type == provider_quota.QuotaLimitTypeImage
		})
		assert.Len(t, imageLimits, 1)
		assert.Equal(t, "exhausted", imageLimits[0].Status)
		assert.InDelta(t, 1.0, imageLimits[0].UsageRatio, 0.001)
		assert.False(t, imageLimits[0].Ready)
		assert.NotNil(t, imageLimits[0].NextResetAt)
		assert.Equal(t, resetAt, *imageLimits[0].NextResetAt)

		assert.Equal(t, "value", merged["key"])
	})

	t.Run("empty limits", func(t *testing.T) {
		quotaData := provider_quota.QuotaData{
			Status:       "available",
			ProviderType: "test",
		}

		merged := svc.mergeLimitsIntoQuotaData(quotaData)
		extracted := extractLimitsFromQuotaData(merged)

		assert.Nil(t, extracted)
	})

	t.Run("preserves raw data", func(t *testing.T) {
		quotaData := provider_quota.QuotaData{
			Status:       "available",
			ProviderType: "test",
			RawData:      map[string]any{"existing": "data"},
			Limits: []provider_quota.QuotaLimitStatus{
				{Type: provider_quota.QuotaLimitTypeToken, Status: "available", UsageRatio: 0.5, Ready: true},
			},
		}

		merged := svc.mergeLimitsIntoQuotaData(quotaData)
		assert.Equal(t, "data", merged["existing"])
		assert.NotNil(t, merged["_limits"])
	})

	t.Run("persists balances", func(t *testing.T) {
		granted := 10.0
		toppedUp := 100.0
		quotaData := provider_quota.QuotaData{
			Status:       "available",
			ProviderType: "deepseek",
			Balances: []provider_quota.QuotaBalance{
				{Account: "0001", Currency: "CNY", Total: 110, Granted: &granted, ToppedUp: &toppedUp},
			},
		}

		merged := svc.mergeLimitsIntoQuotaData(quotaData)
		balances, ok := merged["_balances"].([]map[string]any)
		assert.True(t, ok)
		assert.Len(t, balances, 1)
		assert.Equal(t, "0001", balances[0]["account"])
		assert.Equal(t, "CNY", balances[0]["currency"])
		assert.Equal(t, 110.0, balances[0]["total"])
		assert.Equal(t, granted, balances[0]["granted"])
		assert.Equal(t, toppedUp, balances[0]["topped_up"])
		assert.Nil(t, merged["_limits"])
	})
}

func TestMergeAndExtractLimitsKeepsAccountAlternatives(t *testing.T) {
	svc := &ProviderQuotaService{}
	resetAt := time.Date(2025, 1, 15, 10, 30, 0, 0, time.UTC)

	quotaData := provider_quota.QuotaData{
		Status:       "available",
		ProviderType: "zhipu",
		Limits: []provider_quota.QuotaLimitStatus{
			{
				Type: provider_quota.QuotaLimitTypeToken, Status: "exhausted", UsageRatio: 1,
				Window: "weekly", Account: "0001", AvailabilityGroup: "zhipu_accounts", NextResetAt: &resetAt,
			},
			{
				Type: provider_quota.QuotaLimitTypeToken, Status: "available", UsageRatio: 0.31, Ready: true,
				Window: "weekly", Account: "0002", AvailabilityGroup: "zhipu_accounts", NextResetAt: &resetAt,
			},
		},
	}

	extracted := extractLimitsFromQuotaData(svc.mergeLimitsIntoQuotaData(quotaData))

	// The per-account limits have to survive the JSON round trip: without the
	// availability group a restart would AND the accounts together and drop the
	// channel from routing even though one key still has quota.
	assert.Len(t, extracted, 2)
	assert.Equal(t, "0001", extracted[0].Account)
	assert.Equal(t, "0002", extracted[1].Account)
	assert.Equal(t, "zhipu_accounts", extracted[0].AvailabilityGroup)
	assert.Equal(t, "zhipu_accounts", extracted[1].AvailabilityGroup)

	status, ready := provider_quota.EffectiveStatus(extracted, "available", true, provider_quota.QuotaLimitTypeToken)
	assert.Equal(t, "available", string(status))
	assert.True(t, ready)
}
