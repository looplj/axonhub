package biz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/hook"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/pkg/xredis"
)

func TestSystemService_GetSecretKey_NotInitialized(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=1")
	defer client.Close()

	service := NewSystemService(SystemServiceParams{})
	ctx := t.Context()
	ctx = ent.NewContext(ctx, client)

	// Getting secret key before initialization should return error
	ctx = authz.WithTestBypass(ctx)
	secretKey, err := service.SecretKey(authz.NewSystemContext(ctx))
	require.Error(t, err)
	require.ErrorIs(t, err, ErrSystemNotInitialized)
	require.Contains(t, err.Error(), "secret key not found")
	require.Empty(t, secretKey) // Should be empty when error occurs
}

func setupTestSystemService(t *testing.T, cacheConfig xcache.Config) (*SystemService, *ent.Client) {
	t.Helper()
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=1")

	systemService := &SystemService{
		Cache: xcache.NewFromConfig[ent.System](cacheConfig),
	}

	return systemService, client
}

func TestSystemService_WithMemoryCache(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Test setting and getting system values with cache
	testKey := "test_key"
	testValue := "test_value"

	err := service.setSystemValue(ctx, testKey, testValue)
	require.NoError(t, err)

	// First call should hit database and cache the result
	retrievedValue, err := service.getSystemValue(ctx, testKey)
	require.NoError(t, err)
	require.Equal(t, testValue, retrievedValue)

	// Second call should hit cache
	retrievedValue2, err := service.getSystemValue(ctx, testKey)
	require.NoError(t, err)
	require.Equal(t, testValue, retrievedValue2)

	// Update value should invalidate cache
	newValue := "new_test_value"
	err = service.setSystemValue(ctx, testKey, newValue)
	require.NoError(t, err)

	// Should get updated value
	retrievedValue3, err := service.getSystemValue(ctx, testKey)
	require.NoError(t, err)
	require.Equal(t, newValue, retrievedValue3)
}

func TestSystemService_WithRedisCache(t *testing.T) {
	mr := miniredis.RunT(t)
	defer mr.Close()

	cacheConfig := xcache.Config{
		Mode: xcache.ModeRedis,
		Redis: xredis.Config{
			Addr: mr.Addr(),
		},
	}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Test brand name functionality with Redis cache
	brandName := "Test Brand"
	err := service.SetBrandName(ctx, brandName)
	require.NoError(t, err)

	retrievedBrandName, err := service.BrandName(ctx)
	require.NoError(t, err)
	require.Equal(t, brandName, retrievedBrandName)

	// Test brand logo functionality
	brandLogo := "base64encodedlogo"
	err = service.SetBrandLogo(ctx, brandLogo)
	require.NoError(t, err)

	retrievedBrandLogo, err := service.BrandLogo(ctx)
	require.NoError(t, err)
	require.Equal(t, brandLogo, retrievedBrandLogo)
}

func TestSystemService_WithTwoLevelCache(t *testing.T) {
	mr := miniredis.RunT(t)
	defer mr.Close()

	cacheConfig := xcache.Config{
		Mode: xcache.ModeTwoLevel,
		Redis: xredis.Config{
			Addr: mr.Addr(),
		},
	}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Test secret key functionality with two-level cache
	secretKey := "test-secret-key-123456789012345678901234567890123456789012345678901234567890123456789012"
	err := service.SetSecretKey(ctx, secretKey)
	require.NoError(t, err)

	retrievedSecretKey, err := service.SecretKey(authz.NewSystemContext(ctx))
	require.NoError(t, err)
	require.Equal(t, secretKey, retrievedSecretKey)
}

func TestSystemService_WithNoopCache(t *testing.T) {
	cacheConfig := xcache.Config{} // Empty config = noop cache

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Test that system service works even with noop cache
	testKey := "noop_test_key"
	testValue := "noop_test_value"

	err := service.setSystemValue(ctx, testKey, testValue)
	require.NoError(t, err)

	retrievedValue, err := service.getSystemValue(ctx, testKey)
	require.NoError(t, err)
	require.Equal(t, testValue, retrievedValue)

	// Cache should be noop, so every call hits database
	require.Equal(t, "noop", service.Cache.GetType())
}

func TestSystemService_StoragePolicy(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// First set a default storage policy to avoid JSON unmarshaling error
	defaultPolicy := &StoragePolicy{
		StoreChunks:       false,
		LivePreview:       false,
		StoreRequestBody:  true,
		StoreResponseBody: true,
		CleanupOptions: []CleanupOption{
			{
				ResourceType: "requests",
				Enabled:      false,
				CleanupDays:  3,
			},
			{
				ResourceType: "usage_logs",
				Enabled:      false,
				CleanupDays:  30,
			},
		},
	}

	err := service.SetStoragePolicy(ctx, defaultPolicy)
	require.NoError(t, err)

	// Test getting the storage policy
	policy, err := service.StoragePolicy(ctx)
	require.NoError(t, err)
	require.False(t, policy.StoreChunks)
	require.False(t, policy.LivePreview)
	require.True(t, policy.StoreRequestBody)
	require.True(t, policy.StoreResponseBody)
	require.True(t, hasCleanupResource(policy.CleanupOptions, CleanupResourceRequests))
	require.True(t, hasCleanupResource(policy.CleanupOptions, CleanupResourceUsageLogs))
	require.True(t, hasCleanupResource(policy.CleanupOptions, CleanupResourceRequestBodies))
	require.True(t, hasCleanupResource(policy.CleanupOptions, CleanupResourceResponseBodies))
	require.True(t, hasCleanupResource(policy.CleanupOptions, CleanupResourceResponseChunks))

	// Test setting custom storage policy
	customPolicy := &StoragePolicy{
		StoreChunks:       true,
		LivePreview:       true,
		StoreRequestBody:  false,
		StoreResponseBody: true,
		CleanupOptions: []CleanupOption{
			{
				ResourceType: "custom_resource",
				Enabled:      true,
				CleanupDays:  7,
			},
		},
	}

	err = service.SetStoragePolicy(ctx, customPolicy)
	require.NoError(t, err)

	retrievedPolicy, err := service.StoragePolicy(ctx)
	require.NoError(t, err)
	require.Equal(t, customPolicy.StoreChunks, retrievedPolicy.StoreChunks)
	require.Equal(t, customPolicy.LivePreview, retrievedPolicy.LivePreview)
	require.Equal(t, customPolicy.StoreRequestBody, retrievedPolicy.StoreRequestBody)
	require.Equal(t, customPolicy.StoreResponseBody, retrievedPolicy.StoreResponseBody)
	require.Equal(t, "custom_resource", retrievedPolicy.CleanupOptions[0].ResourceType)
	require.True(t, hasCleanupResource(retrievedPolicy.CleanupOptions, CleanupResourceRequestBodies))

	// Test StoreChunks convenience method
	storeChunks, err := service.StoreChunks(ctx)
	require.NoError(t, err)
	require.True(t, storeChunks)
}

func TestSystemService_WebhookNotifierConfig(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	cfg, err := service.WebhookNotifierConfig(ctx)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	require.Empty(t, cfg.Targets)
	require.Empty(t, cfg.Subscriptions)

	customCfg := &WebhookNotifierConfig{
		Targets: []WebhookTarget{
			{
				Name:      "default",
				Enabled:   true,
				URL:       "https://example.com/webhook",
				TimeoutMs: 3000,
				Headers:   []objects.HeaderEntry{{Key: "Content-Type", Value: "application/json"}},
				Body:      `{"event":"{{.Event}}"}`,
			},
		},
		Subscriptions: []WebhookSubscription{
			{Event: EventChannelAutoDisabled, TargetNames: []string{"default"}},
		},
	}

	err = service.SetWebhookNotifierConfig(ctx, customCfg)
	require.NoError(t, err)

	retrievedCfg, err := service.WebhookNotifierConfig(ctx)
	require.NoError(t, err)
	require.Equal(t, customCfg, retrievedCfg)
}

func TestSystemService_ChannelSetting_DefaultModelAutoSyncFrequency(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	setting, err := service.ChannelSetting(ctx)
	require.NoError(t, err)
	require.Equal(t, AutoSyncFrequencyOneHour, setting.AutoSync.Frequency)
}

func TestSystemService_SetChannelSetting_PersistsModelAutoSyncFrequency(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	setting := SystemChannelSettings{
		Probe: ChannelProbeSetting{
			Enabled:   true,
			Frequency: ProbeFrequency5Min,
		},
		AutoSync: ChannelModelAutoSyncSetting{
			Frequency: AutoSyncFrequencySixHours,
		},
	}

	err := service.SetChannelSetting(ctx, setting)
	require.NoError(t, err)

	retrievedSetting, err := service.ChannelSetting(ctx)
	require.NoError(t, err)
	require.Equal(t, AutoSyncFrequencySixHours, retrievedSetting.AutoSync.Frequency)
}

func TestSystemService_UpdateChannelSetting_CreatesMissingSetting(t *testing.T) {
	service, client := setupTestSystemService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	userPrompt := "custom user prompt"
	require.NoError(t, service.UpdateChannelSetting(ctx, UpdateSystemChannelSettings{
		TestUserPrompt: &userPrompt,
	}))

	setting, err := service.ChannelSetting(ctx)
	require.NoError(t, err)
	require.Equal(t, defaultChannelTestSystemPrompt, setting.TestSystemPrompt)
	require.Equal(t, userPrompt, setting.TestUserPrompt)
}

func runSystemSettingUpdate(t *testing.T, service *SystemService, ctx context.Context, input UpdateSystemChannelSettings) <-chan error {
	t.Helper()
	result := make(chan error, 1)
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				err := fmt.Errorf("update channel setting panic: %v", recovered)
				t.Error(err)
				result <- err
			}
		}()
		result <- service.UpdateChannelSetting(ctx, input)
	}()
	return result
}

func waitForSystemSettingEntry(t *testing.T, entered <-chan int32) int32 {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case update := <-entered:
		return update
	case <-timer.C:
		t.Fatal("timed out waiting for system setting mutation")
		return 0
	}
}

func waitForSystemSettingResult(t *testing.T, result <-chan error) error {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case err := <-result:
		return err
	case <-timer.C:
		t.Fatal("timed out waiting for system setting update")
		return nil
	}
}

func TestSystemService_UpdateChannelSetting_PreservesConcurrentChanges(t *testing.T) {
	service, client := setupTestSystemService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	require.NoError(t, service.SetChannelSetting(ctx, defaultChannelSetting))

	entered := make(chan int32, 2)
	releaseFirst := make(chan struct{}, 1)
	releaseSecond := make(chan struct{}, 1)
	t.Cleanup(func() {
		select {
		case releaseFirst <- struct{}{}:
		default:
		}
		select {
		case releaseSecond <- struct{}{}:
		default:
		}
	})
	var updates atomic.Int32
	client.System.Use(func(next ent.Mutator) ent.Mutator {
		return hook.SystemFunc(func(ctx context.Context, mutation *ent.SystemMutation) (ent.Value, error) {
			if mutation.Op() == ent.OpUpdate {
				switch update := updates.Add(1); update {
				case 1:
					entered <- update
					<-releaseFirst
				case 2:
					entered <- update
					<-releaseSecond
				}
			}

			return next.Mutate(ctx, mutation)
		})
	})

	systemPrompt := "concurrent system prompt"
	first := runSystemSettingUpdate(t, service, ctx, UpdateSystemChannelSettings{TestSystemPrompt: &systemPrompt})
	require.Equal(t, int32(1), waitForSystemSettingEntry(t, entered))

	userPrompt := "concurrent user prompt"
	second := runSystemSettingUpdate(t, service, ctx, UpdateSystemChannelSettings{TestUserPrompt: &userPrompt})
	require.Equal(t, int32(2), waitForSystemSettingEntry(t, entered))

	releaseFirst <- struct{}{}
	require.NoError(t, waitForSystemSettingResult(t, first))
	releaseSecond <- struct{}{}
	require.NoError(t, waitForSystemSettingResult(t, second))

	setting, err := service.ChannelSetting(ctx)
	require.NoError(t, err)
	require.Equal(t, systemPrompt, setting.TestSystemPrompt)
	require.Equal(t, userPrompt, setting.TestUserPrompt)
}

func TestSystemService_UpdateChannelSetting_PreservesConcurrentCreates(t *testing.T) {
	service, client := setupTestSystemService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	entered := make(chan int32, 2)
	releaseFirst := make(chan struct{}, 1)
	releaseSecond := make(chan struct{}, 1)
	t.Cleanup(func() {
		select {
		case releaseFirst <- struct{}{}:
		default:
		}
		select {
		case releaseSecond <- struct{}{}:
		default:
		}
	})
	var creates atomic.Int32
	client.System.Use(func(next ent.Mutator) ent.Mutator {
		return hook.SystemFunc(func(ctx context.Context, mutation *ent.SystemMutation) (ent.Value, error) {
			if mutation.Op() == ent.OpCreate {
				if create := creates.Add(1); create <= 2 {
					entered <- create
					if create == 1 {
						<-releaseFirst
					} else {
						<-releaseSecond
					}
				}
			}

			return next.Mutate(ctx, mutation)
		})
	})

	systemPrompt := "concurrent create system prompt"
	first := runSystemSettingUpdate(t, service, ctx, UpdateSystemChannelSettings{TestSystemPrompt: &systemPrompt})
	require.Equal(t, int32(1), waitForSystemSettingEntry(t, entered))

	userPrompt := "concurrent create user prompt"
	second := runSystemSettingUpdate(t, service, ctx, UpdateSystemChannelSettings{TestUserPrompt: &userPrompt})
	require.Equal(t, int32(2), waitForSystemSettingEntry(t, entered))

	releaseFirst <- struct{}{}
	require.NoError(t, waitForSystemSettingResult(t, first))
	releaseSecond <- struct{}{}
	require.NoError(t, waitForSystemSettingResult(t, second))

	setting, err := service.ChannelSetting(ctx)
	require.NoError(t, err)
	require.Equal(t, systemPrompt, setting.TestSystemPrompt)
	require.Equal(t, userPrompt, setting.TestUserPrompt)
}

func TestSystemService_ChannelTestPrompts_FallsBackToDefaults(t *testing.T) {
	t.Run("uses settings through system bypass", func(t *testing.T) {
		service, client := setupTestSystemService(t, xcache.Config{})
		defer client.Close()

		writeCtx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
		require.NoError(t, service.SetChannelSetting(writeCtx, SystemChannelSettings{
			TestSystemPrompt: "configured system",
			TestUserPrompt:   "configured user",
		}))

		readCtx := ent.NewContext(t.Context(), client)
		systemPrompt, userPrompt, err := service.ChannelTestPrompts(readCtx)
		require.NoError(t, err)
		require.Equal(t, "configured system", systemPrompt)
		require.Equal(t, "configured user", userPrompt)
	})

	t.Run("missing setting", func(t *testing.T) {
		service, client := setupTestSystemService(t, xcache.Config{})
		defer client.Close()

		ctx := ent.NewContext(t.Context(), client)
		systemPrompt, userPrompt, err := service.ChannelTestPrompts(ctx)
		require.NoError(t, err)
		require.Equal(t, defaultChannelTestSystemPrompt, systemPrompt)
		require.Equal(t, defaultChannelTestUserPrompt, userPrompt)
	})

	t.Run("malformed setting", func(t *testing.T) {
		service, client := setupTestSystemService(t, xcache.Config{})
		defer client.Close()

		ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
		_, err := client.System.Create().
			SetKey(SystemKeyChannelSettings).
			SetValue("invalid-json").
			Save(ctx)
		require.NoError(t, err)

		systemPrompt, userPrompt, err := service.ChannelTestPrompts(ctx)
		require.NoError(t, err)
		require.Equal(t, defaultChannelTestSystemPrompt, systemPrompt)
		require.Equal(t, defaultChannelTestUserPrompt, userPrompt)
	})

	t.Run("database unavailable", func(t *testing.T) {
		service, client := setupTestSystemService(t, xcache.Config{})
		require.NoError(t, client.Close())

		ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
		systemPrompt, userPrompt, err := service.ChannelTestPrompts(ctx)
		require.NoError(t, err)
		require.Equal(t, defaultChannelTestSystemPrompt, systemPrompt)
		require.Equal(t, defaultChannelTestUserPrompt, userPrompt)
	})
}

func TestSystemService_ChannelSetting_BackfillsLegacyModelAutoSyncFrequency(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	legacySetting := map[string]any{
		"probe": map[string]any{
			"enabled":   true,
			"frequency": ProbeFrequency5Min,
		},
	}

	legacyJSON, err := json.Marshal(legacySetting)
	require.NoError(t, err)

	_, err = client.System.Create().
		SetKey(SystemKeyChannelSettings).
		SetValue(string(legacyJSON)).
		Save(ctx)
	require.NoError(t, err)

	setting, err := service.ChannelSetting(ctx)
	require.NoError(t, err)
	require.Equal(t, AutoSyncFrequencyOneHour, setting.AutoSync.Frequency)
	require.Equal(t, ProbeFrequency5Min, setting.Probe.Frequency)
}

func TestSystemService_ChannelSetting_NormalizesLegacyAutoSyncFrequency(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	legacySetting := map[string]any{
		"probe": map[string]any{
			"enabled":   true,
			"frequency": ProbeFrequency5Min,
		},
		"auto_sync": map[string]any{
			"frequency": "5m",
		},
	}

	legacyJSON, err := json.Marshal(legacySetting)
	require.NoError(t, err)

	_, err = client.System.Create().
		SetKey(SystemKeyChannelSettings).
		SetValue(string(legacyJSON)).
		Save(ctx)
	require.NoError(t, err)

	setting, err := service.ChannelSetting(ctx)
	require.NoError(t, err)
	require.Equal(t, AutoSyncFrequencyOneHour, setting.AutoSync.Frequency)
}

func TestSystemService_Initialize_WithCache(t *testing.T) {
	mr := miniredis.RunT(t)
	defer mr.Close()

	cacheConfig := xcache.Config{
		Mode: xcache.ModeRedis,
		Redis: xredis.Config{
			Addr: mr.Addr(),
		},
	}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)

	// Test system initialization with cache
	params := &InitializeSystemParams{
		OwnerEmail:     "owner@example.com",
		OwnerPassword:  "securepassword123",
		OwnerFirstName: "System",
		OwnerLastName:  "Owner",
		BrandName:      "Test Brand",
	}

	err := service.Initialize(ctx, params)
	require.NoError(t, err)

	// Verify system is initialized
	isInitialized, err := service.IsInitialized(ctx)
	require.NoError(t, err)
	require.True(t, isInitialized)

	// Verify secret key is cached
	ctx = authz.WithTestBypass(ctx)
	secretKey, err := service.SecretKey(authz.NewSystemContext(ctx))
	require.NoError(t, err)
	require.NotEmpty(t, secretKey)
	require.Len(t, secretKey, 64)

	// Verify brand name is set and cached
	brandName, err := service.BrandName(ctx)
	require.NoError(t, err)
	require.Equal(t, params.BrandName, brandName)

	// Test idempotency with cache
	err = service.Initialize(ctx, params)
	require.NoError(t, err)

	// Values should remain the same
	secretKey2, err := service.SecretKey(authz.NewSystemContext(ctx))
	require.NoError(t, err)
	require.Equal(t, secretKey, secretKey2)
}

func TestSystemService_CacheExpiration(t *testing.T) {
	mr := miniredis.RunT(t)
	defer mr.Close()

	cacheConfig := xcache.Config{
		Mode: xcache.ModeRedis,
		Redis: xredis.Config{
			Addr:       mr.Addr(),
			Expiration: 100 * time.Millisecond, // Very short for testing
		},
	}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Set a test value
	testKey := "expiration_test"
	testValue := "expiration_value"

	err := service.setSystemValue(ctx, testKey, testValue)
	require.NoError(t, err)

	// First call should cache the result
	retrievedValue, err := service.getSystemValue(ctx, testKey)
	require.NoError(t, err)
	require.Equal(t, testValue, retrievedValue)

	// Wait for cache expiration
	time.Sleep(150 * time.Millisecond)

	// Should still work (will hit database again)
	retrievedValue2, err := service.getSystemValue(ctx, testKey)
	require.NoError(t, err)
	require.Equal(t, testValue, retrievedValue2)
}

func TestSystemService_InvalidStoragePolicyJSON(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Manually insert invalid JSON for storage policy
	_, err := client.System.Create().
		SetKey(SystemKeyStoragePolicy).
		SetValue("invalid-json").
		Save(ctx)
	require.NoError(t, err)

	// Should return error when trying to parse invalid JSON
	_, err = service.StoragePolicy(ctx)
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to unmarshal storage policy")
}

func TestSystemService_BackwardCompatibility(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Create old-style storage policy without new fields
	oldPolicy := map[string]any{
		"store_chunks": true,
		"cleanup_options": []map[string]any{
			{
				"resource_type": "requests",
				"enabled":       true,
				"cleanup_days":  5,
			},
		},
	}

	oldPolicyJSON, err := json.Marshal(oldPolicy)
	require.NoError(t, err)

	_, err = client.System.Create().
		SetKey(SystemKeyStoragePolicy).
		SetValue(string(oldPolicyJSON)).
		Save(ctx)
	require.NoError(t, err)

	// Should handle backward compatibility
	policy, err := service.StoragePolicy(ctx)
	require.NoError(t, err)
	require.True(t, policy.StoreChunks)
	require.True(t, policy.StoreRequestBody)  // Should default to true
	require.True(t, policy.StoreResponseBody) // Should default to true
	require.True(t, hasCleanupResource(policy.CleanupOptions, CleanupResourceRequests))
	require.True(t, hasCleanupResource(policy.CleanupOptions, CleanupResourceRequestBodies))
	require.True(t, hasCleanupResource(policy.CleanupOptions, CleanupResourceResponseBodies))
	require.True(t, hasCleanupResource(policy.CleanupOptions, CleanupResourceResponseChunks))
}

func hasCleanupResource(options []CleanupOption, resourceType string) bool {
	for _, opt := range options {
		if opt.ResourceType == resourceType {
			return true
		}
	}

	return false
}

func TestMergeCleanupOptions(t *testing.T) {
	merged := mergeCleanupOptions([]CleanupOption{
		{ResourceType: CleanupResourceRequests, Enabled: true, CleanupDays: 5},
	})

	require.True(t, hasCleanupResource(merged, CleanupResourceRequests))
	require.True(t, hasCleanupResource(merged, CleanupResourceUsageLogs))
	require.True(t, hasCleanupResource(merged, CleanupResourceRequestBodies))
	require.True(t, hasCleanupResource(merged, CleanupResourceResponseBodies))
	require.True(t, hasCleanupResource(merged, CleanupResourceResponseChunks))

	for _, opt := range merged {
		if opt.ResourceType == CleanupResourceRequests {
			require.True(t, opt.Enabled)
			require.Equal(t, 5, opt.CleanupDays)
		}

		if opt.ResourceType == CleanupResourceRequestBodies {
			require.False(t, opt.Enabled)
			require.Equal(t, 7, opt.CleanupDays)
		}

		if opt.ResourceType == CleanupResourceResponseChunks {
			require.False(t, opt.Enabled)
			require.Equal(t, 3, opt.CleanupDays)
		}
	}
}

func TestSystemService_ModelSettingsBackwardCompatibility(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	oldModelSettings := map[string]any{
		"fallback_to_channels_on_model_not_found": true,
		"query_all_channel_models":                true,
		"default_model_api_include_all":           false,
		"auto_reasoning_effort":                   false,
	}

	oldModelSettingsJSON, err := json.Marshal(oldModelSettings)
	require.NoError(t, err)

	_, err = client.System.Create().
		SetKey(SystemKeyModelSettings).
		SetValue(string(oldModelSettingsJSON)).
		Save(ctx)
	require.NoError(t, err)

	settings, err := service.ModelSettings(ctx)
	require.NoError(t, err)
	require.True(t, settings.FallbackToChannelsOnModelNotFound)
	require.True(t, settings.QueryAllChannelModels)
	require.False(t, settings.HideUnroutableModelsInList)
	require.NotNil(t, settings.DeveloperSettings)
	require.Empty(t, settings.DeveloperSettings)
}

func TestSystemService_GetSystemValue_NotFound(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Try to get non-existent key
	value, err := service.getSystemValue(ctx, "non-existent-key")
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to get system value")
	require.Empty(t, value) // Should return empty string when error occurs
}

func TestSystemService_BrandName_NotSet(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Brand name not set should return empty string
	brandName, err := service.BrandName(ctx)
	require.NoError(t, err)
	require.Empty(t, brandName)
}

func TestSystemService_BrandLogo_NotSet(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)

	// Brand logo not set should return empty string
	brandLogo, err := service.BrandLogo(ctx)
	require.NoError(t, err)
	require.Empty(t, brandLogo)
}

func TestSystemService_Version(t *testing.T) {
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Test getting version when not set
	version, err := service.Version(ctx)
	require.NoError(t, err)
	require.Empty(t, version)

	// Test setting version
	testVersion := "v0.4.0"
	err = service.SetVersion(ctx, testVersion)
	require.NoError(t, err)

	// Test getting version after setting
	retrievedVersion, err := service.Version(ctx)
	require.NoError(t, err)
	require.Equal(t, testVersion, retrievedVersion)

	// Test updating version
	newVersion := "v0.5.0"
	err = service.SetVersion(ctx, newVersion)
	require.NoError(t, err)

	retrievedVersion2, err := service.Version(ctx)
	require.NoError(t, err)
	require.Equal(t, newVersion, retrievedVersion2)
}

func TestSystemService_Version_WithCache(t *testing.T) {
	mr := miniredis.RunT(t)
	defer mr.Close()

	cacheConfig := xcache.Config{
		Mode: xcache.ModeRedis,
		Redis: xredis.Config{
			Addr: mr.Addr(),
		},
	}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Set version
	testVersion := "v0.4.0"
	err := service.SetVersion(ctx, testVersion)
	require.NoError(t, err)

	// First call should hit database and cache the result
	retrievedVersion, err := service.Version(ctx)
	require.NoError(t, err)
	require.Equal(t, testVersion, retrievedVersion)

	// Second call should hit cache
	retrievedVersion2, err := service.Version(ctx)
	require.NoError(t, err)
	require.Equal(t, testVersion, retrievedVersion2)

	// Update version should invalidate cache
	newVersion := "v0.5.0"
	err = service.SetVersion(ctx, newVersion)
	require.NoError(t, err)

	// Should get updated version
	retrievedVersion3, err := service.Version(ctx)
	require.NoError(t, err)
	require.Equal(t, newVersion, retrievedVersion3)
}

func TestSystemService_Initialize_DataMigrationIdempotency(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=1")
	defer client.Close()

	service := NewSystemService(SystemServiceParams{})
	ctx := t.Context()
	ctx = ent.NewContext(ctx, client)

	// First initialization
	err := service.Initialize(ctx, &InitializeSystemParams{
		OwnerEmail:     "owner@example.com",
		OwnerPassword:  "password123",
		OwnerFirstName: "System",
		OwnerLastName:  "Owner",
		BrandName:      "Test Brand",
	})
	require.NoError(t, err)

	ctx = authz.WithTestBypass(ctx)

	// Get initial data storage ID
	initialID, err := service.DefaultDataStorageID(ctx)
	require.NoError(t, err)

	// Second initialization (should be idempotent)
	err = service.Initialize(ctx, &InitializeSystemParams{
		OwnerEmail:     "owner@example.com",
		OwnerPassword:  "password123",
		OwnerFirstName: "System",
		OwnerLastName:  "Owner",
		BrandName:      "Test Brand",
	})
	require.NoError(t, err)

	// Verify data storage ID hasn't changed
	currentID, err := service.DefaultDataStorageID(ctx)
	require.NoError(t, err)
	require.Equal(t, initialID, currentID)

	// Verify only one primary data storage exists
	count, err := client.DataStorage.Query().Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

func TestSystemService_Initialize_CreatesDefaultProject(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=1")
	defer client.Close()

	service := NewSystemService(SystemServiceParams{})
	ctx := t.Context()
	ctx = ent.NewContext(ctx, client)

	// Initialize system
	err := service.Initialize(ctx, &InitializeSystemParams{
		OwnerEmail:     "owner@example.com",
		OwnerPassword:  "password123",
		OwnerFirstName: "System",
		OwnerLastName:  "Owner",
		BrandName:      "Test Brand",
	})
	require.NoError(t, err)

	ctx = authz.WithTestBypass(ctx)

	// Verify default project was created
	project, err := client.Project.Query().First(ctx)
	require.NoError(t, err)
	require.Equal(t, "Default", project.Name)

	// Verify owner is assigned to the project
	userProject, err := client.UserProject.Query().First(ctx)
	require.NoError(t, err)
	require.True(t, userProject.IsOwner)

	// Verify default roles were created
	roles, err := client.Role.Query().All(ctx)
	require.NoError(t, err)
	require.Len(t, roles, 3) // Admin, Developer, Viewer
}

func TestSystemService_Initialize_SetsAllSystemKeys(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=1")
	defer client.Close()

	service := NewSystemService(SystemServiceParams{})
	ctx := t.Context()
	ctx = ent.NewContext(ctx, client)

	// Initialize system
	err := service.Initialize(ctx, &InitializeSystemParams{
		OwnerEmail:     "owner@example.com",
		OwnerPassword:  "password123",
		OwnerFirstName: "System",
		OwnerLastName:  "Owner",
		BrandName:      "Test Brand",
	})
	require.NoError(t, err)

	ctx = authz.WithTestBypass(ctx)

	// Verify all system keys are set
	systemKeys := []string{
		SystemKeyInitialized,
		SystemKeyVersion,
		SystemKeySecretKey,
		SystemKeyBrandName,
		SystemKeyDefaultDataStorage,
	}

	for _, key := range systemKeys {
		sys, err := client.System.Query().Where().First(ctx)
		require.NoError(t, err, "key %s should exist", key)
		require.NotNil(t, sys)
	}

	// Verify brand name is set correctly
	brandName, err := service.BrandName(ctx)
	require.NoError(t, err)
	require.Equal(t, "Test Brand", brandName)

	// Verify secret key is set and has correct length
	secretKey, err := service.SecretKey(authz.NewSystemContext(ctx))
	require.NoError(t, err)
	require.Len(t, secretKey, 64)
}

func TestSystemService_DefaultDataStorageID(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=1")
	defer client.Close()

	service := NewSystemService(SystemServiceParams{})
	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Test getting default data storage ID when not set (should return 0)
	defaultID, err := service.DefaultDataStorageID(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, defaultID)

	// Create a data storage
	ds, err := client.DataStorage.Create().
		SetName("Test Storage").
		SetDescription("Test storage").
		SetPrimary(true).
		SetType("database").
		SetSettings(&objects.DataStorageSettings{}).
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	// Set default data storage ID
	err = service.SetDefaultDataStorageID(ctx, ds.ID)
	require.NoError(t, err)

	// Get default data storage ID
	retrievedID, err := service.DefaultDataStorageID(ctx)
	require.NoError(t, err)
	require.Equal(t, ds.ID, retrievedID)
}

func TestSystemService_Initialize_TransactionRollback(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=1")
	defer client.Close()

	service := NewSystemService(SystemServiceParams{})
	ctx := t.Context()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// First, create a user with the same email to cause a constraint violation
	_, err := client.User.Create().
		SetEmail("owner@example.com").
		SetPassword("hashedpassword").
		SetFirstName("Existing").
		SetLastName("User").
		SetIsOwner(false).
		SetScopes([]string{}).
		Save(ctx)
	require.NoError(t, err)

	// Try to initialize with duplicate email (should fail due to unique constraint)
	err = service.Initialize(ctx, &InitializeSystemParams{
		OwnerEmail:     "owner@example.com", // Duplicate email
		OwnerPassword:  "password123",
		OwnerFirstName: "System",
		OwnerLastName:  "Owner",
		BrandName:      "Test Brand",
	})
	require.Error(t, err)

	// Verify system is not initialized (transaction rolled back)
	isInitialized, err := service.IsInitialized(ctx)
	require.NoError(t, err)
	require.False(t, isInitialized)

	// Verify only the original user exists (no owner created)
	userCount, err := client.User.Query().Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, userCount)

	// Verify the existing user is not an owner
	user, err := client.User.Query().First(ctx)
	require.NoError(t, err)
	require.False(t, user.IsOwner)

	// Verify no projects were created
	projectCount, err := client.Project.Query().Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, projectCount)

	// Verify no data storages were created
	dsCount, err := client.DataStorage.Query().Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, dsCount)
}

// TestSystemService_UserAgentPassThrough tests the User-Agent pass-through setting.
// This table-driven test covers: default value, set true/false, round-trip, cache behavior, and database errors.
func TestSystemService_UserAgentPassThrough(t *testing.T) {
	tests := []struct {
		name        string
		setupCache  xcache.Config
		setupFunc   func(ctx context.Context, s *SystemService, client *ent.Client) error
		want        bool
		wantErr     bool
		errContains string
	}{
		{
			name:       "default_value_returns_false",
			setupCache: xcache.Config{Mode: xcache.ModeMemory},
			setupFunc:  nil,
			want:       false,
		},
		{
			name:       "set_true_returns_true",
			setupCache: xcache.Config{Mode: xcache.ModeMemory},
			setupFunc: func(ctx context.Context, s *SystemService, client *ent.Client) error {
				return s.SetUserAgentPassThrough(ctx, true)
			},
			want: true,
		},
		{
			name:       "set_false_returns_false",
			setupCache: xcache.Config{Mode: xcache.ModeMemory},
			setupFunc: func(ctx context.Context, s *SystemService, client *ent.Client) error {
				return s.SetUserAgentPassThrough(ctx, false)
			},
			want: false,
		},
		{
			name:       "round_trip_toggle",
			setupCache: xcache.Config{Mode: xcache.ModeMemory},
			setupFunc: func(ctx context.Context, s *SystemService, client *ent.Client) error {
				// Start false, set true
				if err := s.SetUserAgentPassThrough(ctx, true); err != nil {
					return err
				}
				// Verify true
				val, _ := s.UserAgentPassThrough(ctx)
				if !val {
					return fmt.Errorf("expected true after setting")
				}
				// Set false
				if err := s.SetUserAgentPassThrough(ctx, false); err != nil {
					return err
				}
				// Verify false
				val, _ = s.UserAgentPassThrough(ctx)
				if val {
					return fmt.Errorf("expected false after unsetting")
				}
				// Set true again
				return s.SetUserAgentPassThrough(ctx, true)
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service, client := setupTestSystemService(t, tt.setupCache)
			defer client.Close()

			ctx := context.Background()
			ctx = ent.NewContext(ctx, client)
			ctx = authz.WithTestBypass(ctx)

			if tt.setupFunc != nil {
				if err := tt.setupFunc(ctx, service, client); err != nil {
					t.Fatalf("setup failed: %v", err)
				}
			}

			got, err := service.UserAgentPassThrough(ctx)

			if tt.wantErr {
				require.Error(t, err)

				if tt.errContains != "" {
					require.Contains(t, err.Error(), tt.errContains)
				}
			} else {
				require.NoError(t, err)
				require.Equal(t, tt.want, got, "UserAgentPassThrough() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestSystemService_UserAgentPassThrough_WithCache tests cache behavior specifically.
func TestSystemService_UserAgentPassThrough_WithCache(t *testing.T) {
	mr := miniredis.RunT(t)
	defer mr.Close()

	cacheConfig := xcache.Config{
		Mode: xcache.ModeRedis,
		Redis: xredis.Config{
			Addr: mr.Addr(),
		},
	}

	service, client := setupTestSystemService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Set UserAgentPassThrough to true
	err := service.SetUserAgentPassThrough(ctx, true)
	require.NoError(t, err)

	// First call should hit database and cache the result
	uaPassThrough1, err := service.UserAgentPassThrough(ctx)
	require.NoError(t, err)
	require.True(t, uaPassThrough1)

	// Second call should hit cache
	uaPassThrough2, err := service.UserAgentPassThrough(ctx)
	require.NoError(t, err)
	require.True(t, uaPassThrough2)

	// Update value should invalidate cache
	err = service.SetUserAgentPassThrough(ctx, false)
	require.NoError(t, err)

	// Should get updated value
	uaPassThrough3, err := service.UserAgentPassThrough(ctx)
	require.NoError(t, err)
	require.False(t, uaPassThrough3)
}

func TestSystemService_PassThrough(t *testing.T) {
	service, client := setupTestSystemService(t, xcache.Config{Mode: xcache.ModeMemory}) //nolint:exhaustruct_v5
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	got, err := service.PassThrough(ctx)
	require.NoError(t, err)
	require.True(t, got, "same-protocol pass-through should default to true when unset")

	require.NoError(t, service.SetPassThrough(ctx, false))
	got, err = service.PassThrough(ctx)
	require.NoError(t, err)
	require.False(t, got)

	require.NoError(t, service.SetPassThrough(ctx, true))
	got, err = service.PassThrough(ctx)
	require.NoError(t, err)
	require.True(t, got)
}

func TestSystemService_InjectUsageCostEnabled(t *testing.T) {
	service, client := setupTestSystemService(t, xcache.Config{Mode: xcache.ModeMemory}) //nolint:exhaustruct_v5
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	got, err := service.InjectUsageCostEnabled(ctx)
	require.NoError(t, err)
	require.False(t, got)

	require.NoError(t, service.SetInjectUsageCostEnabled(ctx, true))
	got, err = service.InjectUsageCostEnabled(ctx)
	require.NoError(t, err)
	require.True(t, got)

	require.NoError(t, service.SetInjectUsageCostEnabled(ctx, false))
	got, err = service.InjectUsageCostEnabled(ctx)
	require.NoError(t, err)
	require.False(t, got)
}

func TestNormalizeRetryPolicy_LoadBalancerStrategy(t *testing.T) {
	t.Run("invalid strategy falls back to default", func(t *testing.T) {
		policy := &RetryPolicy{LoadBalancerStrategy: "unknown"}
		normalizeRetryPolicy(policy)
		require.Equal(t, defaultRetryPolicy.LoadBalancerStrategy, policy.LoadBalancerStrategy)
	})

	t.Run("legacy weighted migrates to failover", func(t *testing.T) {
		policy := &RetryPolicy{LoadBalancerStrategy: "weighted"}
		normalizeRetryPolicy(policy)
		require.Equal(t, LoadBalancerStrategyFailover, policy.LoadBalancerStrategy)
	})

	t.Run("valid strategies are preserved", func(t *testing.T) {
		for _, strategy := range []string{
			LoadBalancerStrategyAdaptive,
			LoadBalancerStrategyFailover,
			LoadBalancerStrategyCircuitBreaker,
			LoadBalancerStrategyRoundRobin,
		} {
			policy := &RetryPolicy{LoadBalancerStrategy: strategy}
			normalizeRetryPolicy(policy)
			require.Equal(t, strategy, policy.LoadBalancerStrategy)
		}
	})
}

func TestNormalizeRetryPolicy_MigratesLegacyStatuses(t *testing.T) {
	raw := `{"auto_disable_channel":{"enabled":true,"statuses":[{"status":401,"times":3}]}}`
	var policy RetryPolicy
	require.NoError(t, json.Unmarshal([]byte(raw), &policy))
	normalizeRetryPolicy(&policy)

	require.True(t, policy.AutoDisableChannel.Enabled)
	require.Len(t, policy.AutoDisableChannel.Rules, 1)
	require.Equal(t, []int{401}, policy.AutoDisableChannel.Rules[0].StatusCodes)
	require.Equal(t, 3, policy.AutoDisableChannel.Rules[0].Times)
	require.Equal(t, objects.APIKeyAutoDisableActionPermanent, policy.AutoDisableChannel.Rules[0].Action)
	require.Nil(t, policy.AutoDisableChannel.Statuses)
}

func TestSetRetryPolicy_RejectsPermanentDelete(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=1")
	defer client.Close()

	service := NewSystemService(SystemServiceParams{Ent: client, CacheConfig: xcache.Config{Mode: xcache.ModeMemory}})
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	err := service.SetRetryPolicy(ctx, &RetryPolicy{
		AutoDisableChannel: AutoDisableChannel{
			Enabled: true,
			Rules: []objects.APIKeyAutoDisableRule{{
				StatusCodes: []int{401},
				Times:       1,
				Action:      objects.APIKeyAutoDisableActionPermanentDelete,
			}},
		},
	})
	require.Error(t, err)
	var coded *xerrors.CodedError
	require.ErrorAs(t, err, &coded)
}

func TestSystemService_GetSystemValue_CachesMissingKey(t *testing.T) {
	service, client := setupTestSystemService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	key := "missing_key_cache_test"

	_, err := service.getSystemValue(ctx, key)
	require.True(t, ent.IsNotFound(err))

	// A row written behind the service's back stays hidden while the missing marker is cached,
	// which shows the second lookup did not query the database.
	require.NoError(t, client.System.Create().SetKey(key).SetValue("direct").Exec(ctx))

	value, err := service.getSystemValue(ctx, key)
	require.True(t, ent.IsNotFound(err))
	require.Contains(t, err.Error(), "failed to get system value")
	require.Empty(t, value)

	// Restores call InvalidateSystemValueCaches after writing rows directly.
	service.InvalidateSystemValueCaches(ctx, key)

	value, err = service.getSystemValue(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "direct", value)
}

func TestSystemService_SetSystemValue_ClearsMissingMarker(t *testing.T) {
	service, client := setupTestSystemService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	policy, err := service.StoragePolicy(ctx)
	require.NoError(t, err)
	require.False(t, policy.StoreChunks)

	// The cached miss must keep falling back to the default.
	policy, err = service.StoragePolicy(ctx)
	require.NoError(t, err)
	require.Equal(t, defaultStoragePolicy.StoreRequestBody, policy.StoreRequestBody)

	updated := defaultStoragePolicy
	updated.StoreChunks = true
	require.NoError(t, service.SetStoragePolicy(ctx, &updated))

	policy, err = service.StoragePolicy(ctx)
	require.NoError(t, err)
	require.True(t, policy.StoreChunks)
}

func TestSystemService_StoragePolicyZstdPersistence(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "system.db") + "?_fk=0"
	client := enttest.NewEntClient(t, "sqlite3", dsn)
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	cache := xcache.Config{Mode: xcache.ModeMemory}
	service := NewSystemService(SystemServiceParams{Ent: client, CacheConfig: cache, RequestBodyZstd: true})
	assertEffective := func(service *SystemService, ctx context.Context, want bool) {
		t.Helper()
		policy, err := service.StoragePolicy(ctx)
		require.NoError(t, err)
		require.Equal(t, want, service.RequestBodyZstdEnabled(policy))
	}
	assertEffective(service, ctx, true)
	require.NoError(t, service.SetStoragePolicy(ctx, &defaultStoragePolicy))
	assertEffective(service, ctx, true)
	row, err := service.querySystemRow(ctx, SystemKeyStoragePolicy)
	require.NoError(t, err)
	require.NotContains(t, row.Value, `"request_body_zstd"`)

	disabled := defaultStoragePolicy
	disabled.RequestBodyZstd = new(bool)
	for _, commit := range []bool{false, true} {
		tx, err := client.Tx(ctx)
		require.NoError(t, err)
		txCtx := authz.WithTestBypass(ent.NewTxContext(ent.NewContext(context.Background(), tx.Client()), tx))
		require.NoError(t, service.SetStoragePolicy(txCtx, &disabled))
		require.NoError(t, service.SetStoragePolicy(txCtx, &defaultStoragePolicy))
		assertEffective(service, txCtx, false)
		if commit {
			require.NoError(t, tx.Commit())
		} else {
			require.NoError(t, tx.Rollback())
		}
		assertEffective(service, ctx, !commit)
	}
	require.NoError(t, client.Close())

	reopened := enttest.NewEntClient(t, "sqlite3", dsn)
	defer reopened.Close()
	ctx = authz.WithTestBypass(ent.NewContext(context.Background(), reopened))
	restarted := NewSystemService(SystemServiceParams{Ent: reopened, CacheConfig: cache, RequestBodyZstd: true})
	assertEffective(restarted, ctx, false)
}

// A request that reads a key after a transactional write but before the commit does not see the
// row and records a miss; once the transaction commits the saved value must be served.
func TestSystemService_SetSystemValue_ReadBeforeCommitDoesNotHideValue(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "system.db") + "?_fk=0&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	writer := enttest.NewEntClient(t, "sqlite3", dsn)
	defer writer.Close()

	reader := enttest.NewEntClient(t, "sqlite3", dsn)
	defer reader.Close()

	service := &SystemService{Cache: xcache.NewFromConfig[ent.System](xcache.Config{Mode: xcache.ModeMemory})}
	readerCtx := authz.WithTestBypass(ent.NewContext(context.Background(), reader))
	key := "read_before_commit_test"

	tx, err := writer.Tx(context.Background())
	require.NoError(t, err)

	txCtx := authz.WithTestBypass(ent.NewTxContext(ent.NewContext(context.Background(), tx.Client()), tx))
	require.NoError(t, service.setSystemValue(txCtx, key, "saved"))

	_, err = service.getSystemValue(readerCtx, key)
	require.True(t, ent.IsNotFound(err))

	require.NoError(t, tx.Commit())

	value, err := service.getSystemValue(readerCtx, key)
	require.NoError(t, err)
	require.Equal(t, "saved", value)
}

// A lookup that started before a save and records its miss afterwards must not hide the value.
func TestSystemService_SetSystemValue_IgnoresMissFromEarlierLookup(t *testing.T) {
	service, client := setupTestSystemService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	key := "late_miss_test"

	generation := service.missing.snapshot()
	require.NoError(t, service.setSystemValue(ctx, key, "saved"))
	service.missing.remember(key, generation, time.Now())

	value, err := service.getSystemValue(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "saved", value)
}

func TestSystemService_SetSystemValue_LastWriteInTransactionWins(t *testing.T) {
	service, client := setupTestSystemService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	key := "repeated_write_test"

	tx, err := client.Tx(ctx)
	require.NoError(t, err)

	txCtx := authz.WithTestBypass(ent.NewTxContext(ent.NewContext(context.Background(), tx.Client()), tx))
	require.NoError(t, service.setSystemValue(txCtx, key, "first"))
	require.NoError(t, service.setSystemValue(txCtx, key, "second"))
	require.NoError(t, tx.Commit())

	value, err := service.getSystemValue(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "second", value)
}

func TestSystemService_SetSystemValue_RollbackKeepsCommittedValue(t *testing.T) {
	service, client := setupTestSystemService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	key := "rollback_test"
	require.NoError(t, service.setSystemValue(ctx, key, "committed"))

	tx, err := client.Tx(ctx)
	require.NoError(t, err)

	txCtx := authz.WithTestBypass(ent.NewTxContext(ent.NewContext(context.Background(), tx.Client()), tx))
	require.NoError(t, service.setSystemValue(txCtx, key, "rolled-back"))
	require.NoError(t, tx.Rollback())

	value, err := service.getSystemValue(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "committed", value)
}

// Initialize attaches only the transaction client to its context; a failed setup must not leave
// values from the rolled-back writes in the cache.
func TestSystemService_SetSystemValue_RollbackWithoutTxContextLeavesNoValue(t *testing.T) {
	service, client := setupTestSystemService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	key := "rollback_without_tx_context_test"

	tx, err := client.Tx(ctx)
	require.NoError(t, err)

	clientOnlyCtx := authz.WithTestBypass(ent.NewContext(context.Background(), tx.Client()))
	require.NoError(t, service.setSystemValue(clientOnlyCtx, key, "rolled-back"))
	require.NoError(t, tx.Rollback())

	_, err = service.getSystemValue(ctx, key)
	require.True(t, ent.IsNotFound(err))
}

// Reads later in the same transaction must see the row written by that transaction.
func TestSystemService_SetSystemValue_ReadYourWriteInTransaction(t *testing.T) {
	service, client := setupTestSystemService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	key := "read_your_write_test"
	require.NoError(t, service.setSystemValue(ctx, key, "before"))

	tx, err := client.Tx(ctx)
	require.NoError(t, err)

	txCtx := authz.WithTestBypass(ent.NewTxContext(ent.NewContext(context.Background(), tx.Client()), tx))
	require.NoError(t, service.setSystemValue(txCtx, key, "after"))

	value, err := service.getSystemValue(txCtx, key)
	require.NoError(t, err)
	require.Equal(t, "after", value)
	require.NoError(t, tx.Commit())

	value, err = service.getSystemValue(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "after", value)
}

func TestMissingSystemValues_ExpiresAndIgnoresStaleLookups(t *testing.T) {
	var missing missingSystemValues

	now := time.Now()

	missing.remember("key", missing.snapshot(), now)
	require.True(t, missing.contains("key", now))
	require.False(t, missing.contains("key", now.Add(systemValueMissingTTL)))

	generation := missing.snapshot()
	missing.forget("other")
	missing.remember("key", generation, now)
	require.False(t, missing.contains("key", now))
}

// A read through a transaction must not publish an uncommitted value that a rollback discards.
func TestSystemService_GetSystemValue_DoesNotCacheTransactionReads(t *testing.T) {
	service, client := setupTestSystemService(t, xcache.Config{Mode: xcache.ModeMemory})
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	key := "transaction_read_test"
	require.NoError(t, service.setSystemValue(ctx, key, "committed"))

	tx, err := client.Tx(ctx)
	require.NoError(t, err)

	txCtx := authz.WithTestBypass(ent.NewTxContext(ent.NewContext(context.Background(), tx.Client()), tx))
	require.NoError(t, service.setSystemValue(txCtx, key, "rolled-back"))

	value, err := service.getSystemValue(txCtx, key)
	require.NoError(t, err)
	require.Equal(t, "rolled-back", value)
	require.NoError(t, tx.Rollback())

	value, err = service.getSystemValue(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "committed", value)
}

// Mutations such as UpdateVideoStorageSettings write a setting and then read it again in the same
// transaction. Another request reading the key in between caches the committed state (a miss, or
// the previous value); the transaction must still read its own write.
func TestSystemService_GetSystemValue_TransactionReadsOwnWriteDespiteConcurrentCaching(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before string // committed value before the transaction; empty means the key was never saved
	}{
		{name: "first save"},
		{name: "update", before: "before"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := "file:" + filepath.Join(t.TempDir(), "system.db") + "?_fk=0&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
			writer := enttest.NewEntClient(t, "sqlite3", dsn)
			defer writer.Close()

			reader := enttest.NewEntClient(t, "sqlite3", dsn)
			defer reader.Close()

			service := &SystemService{Cache: xcache.NewFromConfig[ent.System](xcache.Config{Mode: xcache.ModeMemory})}
			readerCtx := authz.WithTestBypass(ent.NewContext(context.Background(), reader))
			key := "transaction_own_write_test"

			if tc.before != "" {
				require.NoError(t, service.setSystemValue(authz.WithTestBypass(ent.NewContext(context.Background(), writer)), key, tc.before))
			}

			tx, err := writer.Tx(context.Background())
			require.NoError(t, err)

			txCtx := authz.WithTestBypass(ent.NewTxContext(ent.NewContext(context.Background(), tx.Client()), tx))
			require.NoError(t, service.setSystemValue(txCtx, key, "after"))

			value, err := service.getSystemValue(readerCtx, key)
			if tc.before == "" {
				require.True(t, ent.IsNotFound(err))
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.before, value)
			}

			value, err = service.getSystemValue(txCtx, key)
			require.NoError(t, err)
			require.Equal(t, "after", value)
			require.NoError(t, tx.Commit())

			value, err = service.getSystemValue(readerCtx, key)
			require.NoError(t, err)
			require.Equal(t, "after", value)
		})
	}
}

// A request such as a token refresh can read the secret key while Initialize is still running and
// record it as missing; once setup commits the secret key must be readable.
func TestSystemService_Initialize_ReadDuringSetupDoesNotHideSecretKey(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "initialize.db") + "?_fk=1&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	writer := enttest.NewEntClient(t, "sqlite3", dsn)
	defer writer.Close()

	reader := enttest.NewEntClient(t, "sqlite3", dsn)
	defer reader.Close()

	service := NewSystemService(SystemServiceParams{})
	readerCtx := authz.WithTestBypass(ent.NewContext(context.Background(), reader))

	// The brand name is written after the secret key, so this read runs once the secret key has been
	// written and invalidated but before the setup transaction commits.
	var missedDuringSetup atomic.Bool

	writer.System.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			value, err := next.Mutate(ctx, m)
			if mutation, ok := m.(*ent.SystemMutation); ok && err == nil {
				if key, ok := mutation.Key(); ok && key == SystemKeyBrandName {
					_, readErr := service.SecretKey(authz.NewSystemContext(readerCtx))
					missedDuringSetup.Store(errors.Is(readErr, ErrSystemNotInitialized))
				}
			}

			return value, err
		})
	})

	err := service.Initialize(ent.NewContext(t.Context(), writer), &InitializeSystemParams{
		OwnerEmail:     "owner@example.com",
		OwnerPassword:  "password123",
		OwnerFirstName: "System",
		OwnerLastName:  "Owner",
		BrandName:      "Test Brand",
	})
	require.NoError(t, err)
	require.True(t, missedDuringSetup.Load())

	secretKey, err := service.SecretKey(authz.NewSystemContext(readerCtx))
	require.NoError(t, err)
	require.NotEmpty(t, secretKey)
}
