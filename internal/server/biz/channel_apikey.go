package biz

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcontext"
)

const allKeysDisabledErrorPrefix = "All API keys disabled"

// GetChannelForCredentialTest loads metadata before a forced credential is selected.
// It deliberately avoids constructing an outbound from an all-disabled key set.
func (svc *ChannelService) GetChannelForCredentialTest(ctx context.Context, channelID int) (*Channel, error) {
	entity, err := svc.entFromContext(ctx).Channel.Get(ctx, channelID)
	if err != nil {
		return nil, fmt.Errorf("channel not found: %w", err)
	}
	return buildChannel(entity, svc.httpClient), nil
}

// DisableAPIKey 禁用指定 key；若所有 key 都不可用则禁用 channel.
func (svc *ChannelService) DisableAPIKey(
	ctx context.Context,
	channelID int,
	key string,
	errorCode int,
	reason string,
	expiresAt ...*time.Time,
) error {
	if key == "" {
		return fmt.Errorf("api key cannot be empty")
	}

	svc.apiKeyOpsLock.Lock()
	defer svc.apiKeyOpsLock.Unlock()

	// 读取 channel
	ch, err := svc.entFromContext(ctx).Channel.Get(ctx, channelID)
	if err != nil {
		return fmt.Errorf("failed to get channel: %w", err)
	}

	// 检查 key 是否在 credentials 中。OAuth 渠道用固定的 OAuthCredentialRef 作为
	// 唯一凭证标识，所以这里按凭证引用而非明文 key 匹配。
	allKeys := ch.Credentials.GetAllCredentialRefs()

	found := slices.Contains(allKeys, key)
	if !found {
		// key 不在 credentials 中，忽略
		return nil
	}

	activeDisabledKeys := lo.Filter(ch.DisabledAPIKeys, func(dk objects.DisabledAPIKey, _ int) bool {
		return !dk.IsExpired()
	})

	// An explicit disable request owns the record from now on. An existing
	// quota-owned record is replaced with the requested reason/error/expiry so
	// a manual, plugin or HTTP-error-rule action transfers ownership away from
	// the quota reconciler; any other existing record keeps this call
	// idempotent.
	var existing *objects.DisabledAPIKey

	remainingDisabledKeys := make([]objects.DisabledAPIKey, 0, len(activeDisabledKeys))
	for _, dk := range activeDisabledKeys {
		if dk.Key == key {
			candidate := dk
			existing = &candidate

			continue
		}

		remainingDisabledKeys = append(remainingDisabledKeys, dk)
	}

	if existing != nil && !existing.QuotaDisabled {
		// 已禁用，忽略
		return nil
	}

	// 追加到 disabled_api_keys
	disabledKey := objects.DisabledAPIKey{
		Key:        key,
		DisabledAt: time.Now(),
		ErrorCode:  errorCode,
		Reason:     reason,
	}
	if len(expiresAt) > 0 {
		disabledKey.ExpiresAt = expiresAt[0]
	}

	newDisabledKeys := append(remainingDisabledKeys, disabledKey)

	// 计算 enabled 凭证
	enabledKeys := ch.Credentials.GetEnabledCredentialRefs(newDisabledKeys)

	// 更新 channel
	update := svc.entFromContext(ctx).Channel.UpdateOneID(channelID).
		SetDisabledAPIKeys(newDisabledKeys)

	// 如果没有可用 key 了，禁用整个 channel
	channelDisabled := len(enabledKeys) == 0
	// Taking over the last key of a channel an operator already disabled must not
	// restamp the auto-disable markers: they are what allows a later recovery to
	// enable the channel and report it as enabled. A scheduled disable is owned
	// by its schedule until the stored re-enable expiry, so it is never taken
	// over (doing so would clear the planned downtime).
	autoDisable := channelDisabled &&
		!isScheduledAutoDisabled(ch) &&
		(ch.Status == channel.StatusEnabled || ch.AutoDisabledAt != nil)
	var (
		autoDisabledAt     time.Time
		autoDisabledReason string
	)
	if autoDisable {
		autoDisabledAt = time.Now()
		autoDisabledReason = fmt.Sprintf("%s (last error: %d)", allKeysDisabledErrorPrefix, errorCode)
		update.SetStatus(channel.StatusDisabled)
		update.SetErrorMessage(autoDisabledReason)
		update.SetAutoDisabledAt(autoDisabledAt)
		update.ClearAutoDisableExpiresAt()
		log.Warn(ctx, "Channel disabled because all API keys are disabled",
			log.Int("channel_id", channelID),
			log.String("channel_name", ch.Name),
		)
	}

	if _, err := update.Save(ctx); err != nil {
		return fmt.Errorf("failed to disable api key: %w", err)
	}

	log.Info(ctx, "API key disabled",
		log.Int("channel_id", channelID),
		log.Int("error_code", errorCode),
	)

	status := ch.Status
	if channelDisabled {
		status = channel.StatusDisabled
	}
	svc.publishCredentialDisabled(ctx, ch, key, errorCode, reason, disabledKey.ExpiresAt, status)

	if autoDisable {
		svc.asyncNotifyChannelAutoDisabled(ctx, ChannelAutoDisabledEvent{
			ChannelID:       ch.ID,
			ChannelName:     ch.Name,
			ChannelProvider: ch.Type.String(),
			ChannelBaseURL:  ch.BaseURL,
			ChannelStatus:   channel.StatusDisabled.String(),
			StatusCode:      errorCode,
			Reason:          autoDisabledReason,
			OccurredAt:      autoDisabledAt,
		})

		// Synchronously reload the local cache to immediately stop selecting this channel.
		// This matches the behavior of markChannelUnavailable.
		reloadCtx, cancel := xcontext.DetachWithTimeout(ctx, 10*time.Second)
		defer cancel()

		if err := svc.enabledChannelsCache.Load(reloadCtx, true); err != nil {
			log.Warn(ctx, "Failed to synchronously reload channels after API key exhaustion",
				log.Int("channel_id", channelID),
				log.Cause(err),
			)
		}
	}

	// Also notify other instances via the watcher for cross-instance cache invalidation.
	svc.asyncReloadChannels()

	return nil
}

// EnableAPIKey 重新启用指定 key（从 disabled_api_keys 中移除）.
func (svc *ChannelService) EnableAPIKey(ctx context.Context, channelID int, key string) error {
	svc.apiKeyOpsLock.Lock()
	defer svc.apiKeyOpsLock.Unlock()

	// 读取 channel
	ch, err := svc.entFromContext(ctx).Channel.Get(ctx, channelID)
	if err != nil {
		return fmt.Errorf("failed to get channel: %w", err)
	}

	if len(ch.DisabledAPIKeys) == 0 {
		// 没有禁用的 key，忽略
		return nil
	}

	// 从 disabled_api_keys 中移除指定 key
	newDisabledKeys := make([]objects.DisabledAPIKey, 0, len(ch.DisabledAPIKeys))
	found := false

	for _, dk := range ch.DisabledAPIKeys {
		if dk.Key == key {
			found = true
			continue
		}

		newDisabledKeys = append(newDisabledKeys, dk)
	}

	if !found {
		// key 不在禁用列表中，忽略
		return nil
	}

	// 更新 channel
	update := svc.entFromContext(ctx).Channel.UpdateOneID(channelID).
		SetDisabledAPIKeys(newDisabledKeys)
	update = applyRecoveredChannelStatus(ctx, update, ch, ch.Credentials, newDisabledKeys)

	if _, err := update.Save(ctx); err != nil {
		return fmt.Errorf("failed to enable api key: %w", err)
	}

	svc.publishCredentialEnabled(ctx, ch, []string{key}, newDisabledKeys, credentialTriggerManual)
	svc.asyncReloadChannels()

	return nil
}

// EnableAllAPIKeys 清空 disabled_api_keys.
func (svc *ChannelService) EnableAllAPIKeys(ctx context.Context, channelID int) error {
	svc.apiKeyOpsLock.Lock()
	defer svc.apiKeyOpsLock.Unlock()

	// 读取 channel
	ch, err := svc.entFromContext(ctx).Channel.Get(ctx, channelID)
	if err != nil {
		return fmt.Errorf("failed to get channel: %w", err)
	}

	if len(ch.DisabledAPIKeys) == 0 {
		// 没有禁用的 key，忽略
		return nil
	}

	// 更新 channel，清空 disabled_api_keys
	update := svc.entFromContext(ctx).Channel.UpdateOneID(channelID).
		SetDisabledAPIKeys([]objects.DisabledAPIKey{})
	update = applyRecoveredChannelStatus(ctx, update, ch, ch.Credentials, nil)

	if _, err := update.Save(ctx); err != nil {
		return fmt.Errorf("failed to enable all api keys: %w", err)
	}

	log.Info(ctx, "All API keys enabled",
		log.Int("channel_id", channelID),
	)

	svc.publishCredentialEnabled(ctx, ch, disabledKeyValues(ch.DisabledAPIKeys), nil, credentialTriggerManual)
	svc.asyncReloadChannels()

	return nil
}

// EnableSelectedAPIKeys re-enables multiple specific keys from disabled_api_keys.
func (svc *ChannelService) EnableSelectedAPIKeys(ctx context.Context, channelID int, keys []string) error {
	if len(keys) == 0 {
		return nil
	}

	svc.apiKeyOpsLock.Lock()
	defer svc.apiKeyOpsLock.Unlock()

	ch, err := svc.entFromContext(ctx).Channel.Get(ctx, channelID)
	if err != nil {
		return fmt.Errorf("failed to get channel: %w", err)
	}

	if len(ch.DisabledAPIKeys) == 0 {
		return nil
	}

	keysToEnable := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		keysToEnable[k] = struct{}{}
	}

	newDisabledKeys := make([]objects.DisabledAPIKey, 0, len(ch.DisabledAPIKeys))
	enabledKeys := make([]string, 0, len(keys))
	for _, dk := range ch.DisabledAPIKeys {
		if _, found := keysToEnable[dk.Key]; !found {
			newDisabledKeys = append(newDisabledKeys, dk)
			continue
		}
		enabledKeys = append(enabledKeys, dk.Key)
	}

	if len(newDisabledKeys) == len(ch.DisabledAPIKeys) {
		return nil
	}

	update := svc.entFromContext(ctx).Channel.UpdateOneID(channelID).
		SetDisabledAPIKeys(newDisabledKeys)
	update = applyRecoveredChannelStatus(ctx, update, ch, ch.Credentials, newDisabledKeys)

	if _, err := update.Save(ctx); err != nil {
		return fmt.Errorf("failed to enable selected api keys: %w", err)
	}

	log.Info(ctx, "Selected API keys enabled",
		log.Int("channel_id", channelID),
		log.Int("count", len(keys)),
	)

	svc.publishCredentialEnabled(ctx, ch, enabledKeys, newDisabledKeys, credentialTriggerManual)
	svc.asyncReloadChannels()

	return nil
}

// DeleteDisabledAPIKeysResult is the result of deleting disabled API keys.
type DeleteDisabledAPIKeysResult struct {
	Success bool
	Message string
}

// DeleteDisabledAPIKeys removes disabled API keys from both disabled_api_keys list and credentials.
// It ensures at least one API key remains and prevents deletion for OAuth channels.
func (svc *ChannelService) DeleteDisabledAPIKeys(ctx context.Context, channelID int, keys []string) (*DeleteDisabledAPIKeysResult, error) {
	if len(keys) == 0 {
		return &DeleteDisabledAPIKeysResult{Success: true}, nil
	}

	svc.apiKeyOpsLock.Lock()
	defer svc.apiKeyOpsLock.Unlock()

	ch, err := svc.entFromContext(ctx).Channel.Get(ctx, channelID)
	if err != nil {
		return nil, fmt.Errorf("failed to get channel: %w", err)
	}

	// Check if channel uses OAuth - cannot delete keys for OAuth channels
	if ch.Credentials.IsOAuth() {
		return nil, fmt.Errorf("cannot delete API keys for OAuth channels")
	}

	keysToDelete := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		keysToDelete[k] = struct{}{}
	}

	// Remove from disabled_api_keys
	newDisabledKeys := make([]objects.DisabledAPIKey, 0, len(ch.DisabledAPIKeys))
	for _, dk := range ch.DisabledAPIKeys {
		if _, found := keysToDelete[dk.Key]; !found {
			newDisabledKeys = append(newDisabledKeys, dk)
		}
	}

	// Remove from credentials
	result := &DeleteDisabledAPIKeysResult{Success: true}
	allRefs := ch.Credentials.GetAllCredentialRefs()
	if len(allRefs) > 0 && lo.EveryBy(allRefs, func(ref string) bool {
		_, found := keysToDelete[ref]
		return found
	}) {
		delete(keysToDelete, allRefs[0])
		result.Message = "ONE_KEY_PRESERVED"
	}
	newCredentials := ch.Credentials
	if len(newCredentials.APIKeys) > 0 {
		filteredKeys := make(objects.ChannelAPIKeys, 0, len(newCredentials.APIKeys))
		for _, entry := range newCredentials.APIKeys {
			if _, found := keysToDelete[entry.Key]; !found {
				filteredKeys = append(filteredKeys, entry)
			}
		}

		newCredentials.APIKeys = filteredKeys
	}

	if newCredentials.APIKey != "" {
		if _, found := keysToDelete[newCredentials.APIKey]; found {
			newCredentials.APIKey = ""
		}
	}

	// Vertex keys are stored as project-bound triples and also surface through
	// GetAllAPIKeys. Leaving the triple behind would keep the key selectable while
	// its disable record is gone, so the channel would immediately route through the
	// credential that was just deleted.
	if len(newCredentials.VertexAPIKeys) > 0 {
		keptVertices := make([]objects.VertexAPIKey, 0, len(newCredentials.VertexAPIKeys))
		for _, credential := range newCredentials.VertexAPIKeys {
			if _, found := keysToDelete[credential.APIKey]; found {
				continue
			}
			keptVertices = append(keptVertices, credential)
		}

		newCredentials.VertexAPIKeys = keptVertices
	}

	newCredentials.VertexServiceAccounts = lo.Filter(newCredentials.VertexServiceAccounts, func(credential objects.GCPCredential, _ int) bool {
		_, found := keysToDelete[credential.CredentialRef()]
		return !found
	})

	update := svc.entFromContext(ctx).Channel.UpdateOneID(channelID).
		Where(channel.UpdatedAtEQ(ch.UpdatedAt)).
		SetDisabledAPIKeys(newDisabledKeys).
		SetCredentials(newCredentials)
	update = applyRecoveredChannelStatus(ctx, update, ch, newCredentials, newDisabledKeys)

	if _, err := update.Save(ctx); err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrChannelUpdatedConcurrently
		}
		return nil, fmt.Errorf("failed to delete disabled api keys: %w", err)
	}

	log.Info(ctx, "Disabled API keys deleted",
		log.Int("channel_id", channelID),
		log.Int("count", len(keys)),
	)

	svc.asyncReloadChannels()

	return result, nil
}

func applyRecoveredChannelStatus(
	ctx context.Context,
	update *ent.ChannelUpdateOne,
	ch *ent.Channel,
	credentials objects.ChannelCredentials,
	disabledKeys []objects.DisabledAPIKey,
) *ent.ChannelUpdateOne {
	// AutoDisabledAt is the marker of this package's own all-keys auto-disable;
	// a manual channel disable clears it and must survive a credential recovery.
	if !channelIsAllKeysDisabled(ch) ||
		len(credentials.GetEnabledCredentialRefs(disabledKeys)) == 0 {
		return update
	}

	log.Info(ctx, "Re-enabled channel after API key availability recovered",
		log.Int("channel_id", ch.ID),
		log.String("channel_name", ch.Name),
	)

	return update.SetStatus(channel.StatusEnabled).ClearErrorMessage().ClearAutoDisabledAt().ClearAutoDisableExpiresAt()
}

// cleanupExpiredDisabledAPIKeys prunes elapsed temporary disables and restores
// channels that were disabled only because all of their keys were unavailable.
func (svc *ChannelService) cleanupExpiredDisabledAPIKeys(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ctx = authz.WithSystemBypass(ctx, "channel-cleanup-expired-disabled-api-keys")

	channelIDs, err := svc.entFromContext(ctx).Channel.Query().
		Where(channel.StatusIn(channel.StatusEnabled, channel.StatusDisabled)).
		IDs(ctx)
	if err != nil {
		log.Error(ctx, "Failed to query channels for expired API key cleanup", log.Cause(err))
		return
	}

	needsReload := false
	for _, channelID := range channelIDs {
		cleaned, removed, err := svc.cleanupChannelExpiredDisabledAPIKeys(ctx, channelID)
		if err != nil {
			log.Error(ctx, "Failed to cleanup expired disabled API keys",
				log.Int("channel_id", channelID),
				log.Cause(err),
			)
			continue
		}
		if !cleaned {
			continue
		}

		log.Info(ctx, "Cleaned up expired disabled API keys",
			log.Int("channel_id", channelID),
			log.Int("removed", removed),
		)
		needsReload = true
	}

	if svc.cleanupExpiredAutoDisabledChannels(ctx) {
		needsReload = true
	}

	if needsReload {
		svc.asyncReloadChannels()
	}
}

func (svc *ChannelService) cleanupExpiredAutoDisabledChannels(ctx context.Context) bool {
	now := time.Now()
	channelIDs, err := svc.entFromContext(ctx).Channel.Query().
		Where(
			channel.StatusEQ(channel.StatusDisabled),
			channel.AutoDisabledAtNotNil(),
			channel.AutoDisableExpiresAtNotNil(),
			channel.AutoDisableExpiresAtLTE(now),
		).
		IDs(ctx)
	if err != nil {
		log.Error(ctx, "Failed to query expired auto-disabled channels", log.Cause(err))
		return false
	}
	if len(channelIDs) == 0 {
		return false
	}

	recovered := false
	for _, channelID := range channelIDs {
		affected, err := svc.entFromContext(ctx).Channel.Update().
			Where(
				channel.ID(channelID),
				channel.StatusEQ(channel.StatusDisabled),
				channel.AutoDisabledAtNotNil(),
				channel.AutoDisableExpiresAtNotNil(),
				channel.AutoDisableExpiresAtLTE(now),
			).
			SetStatus(channel.StatusEnabled).
			ClearErrorMessage().
			ClearAutoDisabledAt().
			ClearAutoDisableExpiresAt().
			Save(ctx)
		if err != nil {
			log.Error(ctx, "Failed to recover expired auto-disabled channel",
				log.Int("channel_id", channelID),
				log.Cause(err),
			)
			continue
		}
		if affected == 0 {
			continue
		}

		log.Info(ctx, "Recovered channel after auto-disable expiry",
			log.Int("channel_id", channelID),
		)
		recovered = true
		svc.publishChannelAutoEnabled(ctx, channelID)
	}

	return recovered
}

func (svc *ChannelService) cleanupChannelExpiredDisabledAPIKeys(ctx context.Context, channelID int) (bool, int, error) {
	svc.apiKeyOpsLock.Lock()
	defer svc.apiKeyOpsLock.Unlock()

	entClient := svc.entFromContext(ctx)
	ch, err := entClient.Channel.Get(ctx, channelID)
	if err != nil {
		return false, 0, fmt.Errorf("failed to get channel: %w", err)
	}

	expired := make([]objects.DisabledAPIKey, 0)
	active := make([]objects.DisabledAPIKey, 0, len(ch.DisabledAPIKeys))
	for _, dk := range ch.DisabledAPIKeys {
		if dk.IsExpired() {
			expired = append(expired, dk)
			continue
		}
		active = append(active, dk)
	}
	removed := len(expired)
	if removed == 0 {
		return false, 0, nil
	}

	update := entClient.Channel.UpdateOneID(ch.ID).SetDisabledAPIKeys(active)
	update = applyRecoveredChannelStatus(ctx, update, ch, ch.Credentials, active)
	if _, err := update.Save(ctx); err != nil {
		return false, 0, fmt.Errorf("failed to update channel: %w", err)
	}

	svc.publishCredentialEnabled(ctx, ch, disabledKeyValues(expired), active, credentialTriggerExpired)

	return true, removed, nil
}
