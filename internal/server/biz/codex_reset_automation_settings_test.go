// 职责: 验证 Codex 自动兑换策略按登录身份生效。
// 关联文件:
//   internal/server/biz/codex_reset_automation_settings.go

package biz

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
)

func TestCodexResetAutomationSettingsAreScopedToLogin(t *testing.T) {
	svc, systemSvc, ctx, client := setupProviderQuotaCollectionService(t)
	t.Cleanup(func() { _ = client.Close() })

	first := createProviderQuotaCollectionChannel(t, ctx, client, "First", channel.TypeCodex)
	alias := createProviderQuotaCollectionChannel(t, ctx, client, "Alias", channel.TypeCodex)
	other := createProviderQuotaCollectionChannel(t, ctx, client, "Other", channel.TypeCodex)
	for _, ch := range []struct {
		id        int
		subject   string
		expiresAt time.Time
	}{
		{first.ID, "first-login", time.Now().Add(time.Hour)},
		{alias.ID, "first-login", time.Now().Add(-time.Hour)},
		{other.ID, "other-login", time.Now().Add(time.Hour)},
	} {
		token := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
			"sub": ch.subject,
			"exp": ch.expiresAt.Unix(),
			"https://api.openai.com/auth": map[string]string{
				"chatgpt_account_id": "shared-workspace",
			},
		})
		accessToken, err := token.SignedString(jwt.UnsafeAllowNoneSignatureType)
		require.NoError(t, err)
		_, err = client.Channel.UpdateOneID(ch.id).SetCredentials(objects.ChannelCredentials{
			OAuth: &objects.OAuthCredentials{AccessToken: accessToken},
		}).Save(ctx)
		require.NoError(t, err)
	}

	defaults, err := svc.CodexResetAutomationSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, 15, defaults.HeadroomMinutes)
	require.Len(t, defaults.Accounts, 2)
	account := defaults.Accounts[0]
	require.False(t, account.Enabled)
	require.False(t, defaults.Accounts[1].Enabled)
	require.Equal(t, []string{"First", "Alias"}, lo.Map(account.Channels, func(ch *CodexResetAutomationChannel, _ int) string {
		return ch.Name
	}))
	otherKey := defaults.Accounts[1].Key

	require.NoError(t, svc.UpdateCodexResetAutomationSettings(ctx, UpdateCodexResetAutomationSettingsInput{
		AccountKey: &account.Key, Enabled: lo.ToPtr(true),
	}))
	require.NoError(t, svc.UpdateCodexResetAutomationSettings(ctx, UpdateCodexResetAutomationSettingsInput{
		HeadroomMinutes: lo.ToPtr(25),
	}))
	require.Error(t, svc.UpdateCodexResetAutomationSettings(ctx, UpdateCodexResetAutomationSettingsInput{
		HeadroomMinutes: lo.ToPtr(0),
	}))
	require.Error(t, svc.UpdateCodexResetAutomationSettings(ctx, UpdateCodexResetAutomationSettingsInput{
		AccountKey: lo.ToPtr("unknown"), Enabled: lo.ToPtr(true),
	}))

	policy, err := systemSvc.codexResetAutomationPolicy(ctx)
	require.NoError(t, err)
	require.Equal(t, 25, policy.HeadroomMinutes)
	require.True(t, policy.EnabledAccounts[account.Key])
	require.False(t, policy.EnabledAccounts[otherKey])
	require.NoError(t, svc.UpdateCodexResetAutomationSettings(ctx, UpdateCodexResetAutomationSettingsInput{
		AccountKey: &account.Key, Enabled: lo.ToPtr(false),
	}))
	revoked, err := systemSvc.codexResetAutomationPolicy(ctx)
	require.NoError(t, err)
	require.Empty(t, revoked.EnabledAccounts)
}
