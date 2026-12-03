// 职责: 验证并发修改渠道凭证、类型与禁用记录时的写入保护。
// 关联文件:
//
//	internal/server/biz/channel.go
//	internal/server/biz/channel_apikey.go
//	internal/server/biz/channel_provider_quota_hook.go
//
// 注意事项:
//
//	使用共享 Ent 事务隔离 SQLite 写锁差异，通过保存钩子和 synctest 固定并发顺序。
//	事务与并发操作在同一个 synctest bubble 内，避免 database/sql 跨 bubble 读取取消通道。
package biz

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
)

func TestChannelService_DeleteDisabledAPIKeysRejectsConcurrentTypeChange(t *testing.T) {
	svc, client := setupTestChannelService(t)
	t.Cleanup(func() { client.Close() })
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	credentials := objects.ChannelCredentials{APIKeys: objects.ChannelAPIKeys{
		{Key: "kept", Name: "Named key"}, {Key: "disabled"},
	}}
	stored, err := client.Channel.Create().
		SetName("Concurrent type change").
		SetType(channel.TypeOpenai).
		SetCredentials(credentials).
		SetDisabledAPIKeys([]objects.DisabledAPIKey{{Key: "disabled"}}).
		SetSupportedModels([]string{"test-model"}).
		SetDefaultTestModel("test-model").
		Save(ctx)
	require.NoError(t, err)

	client.Channel.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, mutation ent.Mutation) (ent.Value, error) {
			if _, changingType := mutation.Field(channel.FieldType); !changingType {
				// Write through another service to exercise the database guard
				// across instances with independent API key locks.
				other := NewChannelServiceForTest(client)
				vertex := channel.TypeGeminiVertex
				_, err := other.UpdateChannel(ctx, stored.ID, &ent.UpdateChannelInput{Type: &vertex})
				if err != nil {
					return nil, err
				}
			}
			return next.Mutate(ctx, mutation)
		})
	})

	_, err = svc.DeleteDisabledAPIKeys(ctx, stored.ID, []string{"disabled"})
	require.ErrorIs(t, err, ErrChannelUpdatedConcurrently)
	current, err := client.Channel.Get(ctx, stored.ID)
	require.NoError(t, err)
	require.Equal(t, channel.TypeGeminiVertex, current.Type)
	require.Equal(t, objects.NewChannelAPIKeys("kept", "disabled"), current.Credentials.APIKeys)
	require.Equal(t, stored.DisabledAPIKeys, current.DisabledAPIKeys)
}

func TestChannelService_UpdateVertexCredentialsPreservesConcurrentDisable(t *testing.T) {
	account := syntheticVertexAccount(t, "concurrent")
	for _, mode := range []string{"enabled", "manual", "scheduled"} {
		t.Run(mode, func(t *testing.T) {
			svc, client := setupTestChannelService(t)
			defer client.Close()
			ctx := authz.WithTestBypass(ent.NewContext(t.Context(), client))
			credentials := objects.ChannelCredentials{
				VertexAPIKeys:         []objects.VertexAPIKey{{APIKey: "synthetic-key", ProjectID: "target", Region: "global"}},
				VertexServiceAccounts: []objects.GCPCredential{account},
			}
			create := client.Channel.Create().SetName(mode).SetType(channel.TypeGeminiVertex).
				SetBaseURL("https://example.invalid/v1").SetCredentials(credentials).
				SetSupportedModels([]string{"test-model"}).SetDefaultTestModel("test-model").
				SetStatus(channel.StatusEnabled)
			if mode != "enabled" {
				create.SetStatus(channel.StatusDisabled).SetErrorMessage("operator disabled")
			}
			if mode == "scheduled" {
				create.SetErrorMessage(scheduledDisableReason).SetAutoDisabledAt(time.Now().UTC().Round(0)).
					SetAutoDisableExpiresAt(time.Now().Add(time.Hour).UTC().Round(0))
			}
			stored, err := create.Save(ctx)
			require.NoError(t, err)
			credentials.VertexServiceAccounts = []objects.GCPCredential{account}
			credentials.VertexServiceAccounts[0].Region = "us-central1"

			var prepared, releaseSave chan struct{}
			client.Channel.Use(func(next ent.Mutator) ent.Mutator {
				return ent.MutateFunc(func(ctx context.Context, mutation ent.Mutation) (ent.Value, error) {
					if _, savingCredentials := mutation.Field(channel.FieldCredentials); savingCredentials {
						close(prepared)
						<-releaseSave
					}
					return next.Mutate(ctx, mutation)
				})
			})
			synctest.Test(t, func(t *testing.T) {
				// Sharing a caller-owned transaction avoids SQLite's cross-transaction
				// SQLITE_BUSY masking the lost-update bug. Begin it inside the bubble
				// so database/sql starts its watcher here.
				tx, err := client.Tx(ctx)
				require.NoError(t, err)
				defer func() { _ = tx.Rollback() }()
				txCtx := ent.NewContext(ent.NewTxContext(ctx, tx), tx.Client())

				prepared = make(chan struct{})
				releaseSave = make(chan struct{})
				updateDone := make(chan error, 1)
				disableDone := make(chan error, 1)
				run := func(action func() error, done chan<- error) {
					defer func() {
						if recovered := recover(); recovered != nil {
							done <- fmt.Errorf("concurrent operation panicked: %v", recovered)
						}
					}()
					done <- action()
				}
				go run(func() error {
					_, err := svc.UpdateChannel(txCtx, stored.ID, &ent.UpdateChannelInput{Credentials: &credentials})
					return err
				}, updateDone)
				<-prepared
				serialized := !svc.apiKeyOpsLock.TryLock()
				if !serialized {
					svc.apiKeyOpsLock.Unlock()
				}
				go run(func() error {
					return svc.DisableAPIKey(txCtx, stored.ID, account.CredentialRef(), 401, "concurrent failure")
				}, disableDone)
				// Mutex waits are not durable synctest blocking. Drain the disable
				// only when the paused update does not already own serialization.
				if !serialized {
					synctest.Wait()
				}
				close(releaseSave)
				require.NoError(t, <-updateDone)
				require.NoError(t, <-disableDone)
				require.NoError(t, tx.Commit())
			})

			persisted, err := client.Channel.Get(ctx, stored.ID)
			require.NoError(t, err)
			require.Len(t, persisted.DisabledAPIKeys, 1, "credential save lost the concurrent disable")
			require.Equal(t, account.CredentialRef(), persisted.DisabledAPIKeys[0].Key)
			require.Equal(t, "concurrent failure", persisted.DisabledAPIKeys[0].Reason)
			require.Equal(t, 401, persisted.DisabledAPIKeys[0].ErrorCode)
			require.Equal(t, credentials, persisted.Credentials)
			require.Equal(t, stored.Status, persisted.Status)
			require.Equal(t, stored.ErrorMessage, persisted.ErrorMessage)
			require.Equal(t, stored.AutoDisabledAt, persisted.AutoDisabledAt)
			require.Equal(t, stored.AutoDisableExpiresAt, persisted.AutoDisableExpiresAt)
		})
	}
}

func TestChannelService_CredentialUpdateReleasesPreviousQuotaDisables(t *testing.T) {
	env := setupQuotaKeyTestEnv(t)
	ch := env.createOpenCodeChannel(t, quotaTestKeyA, quotaTestKeyB)
	env.server.usage(quotaTestKeyA, 100, 10, 10)
	env.server.usage(quotaTestKeyB, 10, 10, 10)
	env.poll(t)
	require.Equal(t, []string{quotaTestKeyA}, quotaOwnedKeys(env.reload(t, ch.ID)))

	baseURL := "https://example.invalid/v1"
	_, err := env.channels.UpdateChannel(env.ctx, ch.ID, &ent.UpdateChannelInput{
		BaseURL:     &baseURL,
		Credentials: &ch.Credentials,
	})
	require.NoError(t, err)

	persisted := env.reload(t, ch.ID)
	require.Equal(t, baseURL, persisted.BaseURL)
	require.Empty(t, quotaOwnedKeys(persisted))
	require.ElementsMatch(t, []string{quotaTestKeyA, quotaTestKeyB}, enabledKeysOf(persisted))
}
