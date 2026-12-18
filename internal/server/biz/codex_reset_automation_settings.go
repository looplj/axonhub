// 职责: 管理 Codex 重置额度的自动兑换策略和账号级设置视图。
// 关联文件:
//   internal/server/biz/provider_quota.go
//   internal/server/biz/provider_quota/codex_checker.go
//   internal/server/biz/system.go
//   internal/server/gql/system.graphql
// 注意事项:
//   策略按登录身份记录。兑换前直接读取数据库，避免使用缓存中已撤销的授权。

package biz

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/system"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
)

const (
	SystemKeyCodexResetAutomation = "codex_reset_automation"
	defaultCodexResetHeadroom     = 15
	maxCodexResetHeadroom         = int((1<<63 - 1) / time.Minute)
)

type codexResetAutomationPolicy struct {
	HeadroomMinutes int             `json:"headroomMinutes"`
	EnabledAccounts map[string]bool `json:"enabledAccounts,omitempty"`
}

type CodexResetAutomationSettings struct {
	HeadroomMinutes int
	Accounts        []*CodexResetAutomationAccount
}

type CodexResetAutomationAccount struct {
	Key           string
	Enabled       bool
	Channels      []*CodexResetAutomationChannel
	LastOutcome   *string
	LastAttemptAt *time.Time
}

type CodexResetAutomationChannel struct {
	ID   objects.GUID
	Name string
}

type UpdateCodexResetAutomationSettingsInput struct {
	HeadroomMinutes *int
	AccountKey      *string
	Enabled         *bool
}

func (s *SystemService) codexResetAutomationPolicy(ctx context.Context) (codexResetAutomationPolicy, error) {
	policy, _, err := s.readCodexResetAutomationPolicy(ctx)
	return policy, err
}

func (s *SystemService) readCodexResetAutomationPolicy(ctx context.Context) (codexResetAutomationPolicy, *ent.System, error) {
	policy := codexResetAutomationPolicy{HeadroomMinutes: defaultCodexResetHeadroom}
	row, err := s.querySystemRow(ctx, SystemKeyCodexResetAutomation)
	if ent.IsNotFound(err) {
		return policy, nil, nil
	}
	if err != nil {
		return policy, nil, fmt.Errorf("read Codex reset automation settings: %w", err)
	}
	if err := json.Unmarshal([]byte(row.Value), &policy); err != nil {
		return policy, nil, fmt.Errorf("decode Codex reset automation settings: %w", err)
	}
	if policy.HeadroomMinutes < 1 || policy.HeadroomMinutes > maxCodexResetHeadroom {
		return policy, nil, fmt.Errorf("invalid stored Codex reset automation headroom")
	}
	return policy, row, nil
}

func (svc *ProviderQuotaService) codexResetAutomationAccounts(ctx context.Context) ([]*CodexResetAutomationAccount, error) {
	return authz.RunAsHost(ctx, svc.entFromContext(ctx), "codex-reset-automation-accounts", func(hostCtx context.Context) ([]*CodexResetAutomationAccount, error) {
		channels, err := ent.FromContext(hostCtx).Channel.Query().
			Where(channel.TypeEQ(channel.TypeCodex)).
			Select(channel.FieldID, channel.FieldName, channel.FieldType, channel.FieldCredentials).
			Order(channel.ByID()).All(hostCtx)
		if err != nil {
			return nil, fmt.Errorf("list Codex channels: %w", err)
		}
		accounts := []*CodexResetAutomationAccount{}
		byKey := make(map[string]*CodexResetAutomationAccount)
		for _, ch := range channels {
			key, err := provider_quota.CodexResetAccountKey(ch)
			if err != nil {
				continue
			}
			account := byKey[key]
			if account == nil {
				account = &CodexResetAutomationAccount{Key: key}
				byKey[key] = account
				accounts = append(accounts, account)
			}
			account.Channels = append(account.Channels, &CodexResetAutomationChannel{
				ID: objects.GUID{Type: ent.TypeChannel, ID: ch.ID}, Name: ch.Name,
			})
		}
		return accounts, nil
	})
}

// CodexResetAutomationSettings returns policy and recent outcomes for configured logins.
func (svc *ProviderQuotaService) CodexResetAutomationSettings(ctx context.Context) (*CodexResetAutomationSettings, error) {
	policy, err := svc.SystemService.codexResetAutomationPolicy(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := svc.codexResetAutomationAccounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, account := range accounts {
		account.Enabled = policy.EnabledAccounts[account.Key]
		outcome, attemptedAt, err := svc.codexResetAutomationOutcome(ctx, account.Key)
		if err != nil {
			return nil, err
		}
		if outcome != "" {
			account.LastOutcome = &outcome
		}
		account.LastAttemptAt = attemptedAt
	}
	return &CodexResetAutomationSettings{HeadroomMinutes: policy.HeadroomMinutes, Accounts: accounts}, nil
}

// UpdateCodexResetAutomationSettings applies a patch against the current policy.
func (svc *ProviderQuotaService) UpdateCodexResetAutomationSettings(ctx context.Context, input UpdateCodexResetAutomationSettingsInput) error {
	if input.HeadroomMinutes != nil && (*input.HeadroomMinutes < 1 || *input.HeadroomMinutes > maxCodexResetHeadroom) {
		return fmt.Errorf("headroom must be between 1 and %d minutes", maxCodexResetHeadroom)
	}
	if (input.AccountKey == nil) != (input.Enabled == nil) {
		return fmt.Errorf("account key and enabled must be set together")
	}
	if input.Enabled != nil && *input.Enabled {
		accounts, err := svc.codexResetAutomationAccounts(ctx)
		if err != nil {
			return err
		}
		found := false
		for _, account := range accounts {
			if account.Key == *input.AccountKey {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("Codex account is unavailable")
		}
	}

	policy, row, err := svc.SystemService.readCodexResetAutomationPolicy(ctx)
	if err != nil {
		return err
	}
	if input.HeadroomMinutes != nil {
		policy.HeadroomMinutes = *input.HeadroomMinutes
	}
	if input.Enabled != nil {
		if *input.Enabled {
			if policy.EnabledAccounts == nil {
				policy.EnabledAccounts = make(map[string]bool)
			}
			policy.EnabledAccounts[*input.AccountKey] = true
		} else {
			delete(policy.EnabledAccounts, *input.AccountKey)
		}
	}
	data, err := json.Marshal(policy)
	if err != nil {
		return fmt.Errorf("encode Codex reset automation settings: %w", err)
	}
	value := string(data)
	client := svc.entFromContext(ctx)
	if row == nil {
		if err := client.System.Create().SetKey(SystemKeyCodexResetAutomation).SetValue(value).Exec(ctx); err != nil {
			return fmt.Errorf("create Codex reset automation settings: %w", err)
		}
		return nil
	}
	if value == row.Value {
		return nil
	}
	changed, err := client.System.Update().Where(system.IDEQ(row.ID), system.ValueEQ(row.Value)).SetValue(value).Save(ctx)
	if err != nil {
		return fmt.Errorf("update Codex reset automation settings: %w", err)
	}
	if changed == 0 {
		return fmt.Errorf("Codex reset automation settings changed concurrently, reload and try again")
	}
	return nil
}
