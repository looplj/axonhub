// 职责: 将有效的 Codex 积分快照绑定到采集账号，并在请求时校验账号和时效。
// 关联文件:
//   internal/server/biz/provider_quota.go
//   internal/server/biz/provider_quota/codex_checker.go
//   internal/server/biz/channel.go
//   internal/server/orchestrator/candidates_quota.go
//   internal/server/orchestrator/provider_quota_provider.go
// 注意事项:
//   只有本进程采集并成功保存后才能使用积分，数据库中的余额仅用于展示。
//   渠道可能重新授权，账号指纹只绑定当前渠道，不能用作跨渠道分组依据。
//   失效时必须先撤销缓存中的积分资格，写库失败也要保留原套餐和通知状态。

package biz

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"strconv"
	"time"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/looplj/axonhub/llm/transformer/openai/codex"
)

type codexCreditScoringKey struct{}

// WithCodexCreditScoring scopes the balance-only view to a single admitted
// candidate. The exhausted subscription's windows cannot measure credit pressure.
func WithCodexCreditScoring(ctx context.Context, channelID int) context.Context {
	return context.WithValue(ctx, codexCreditScoringKey{}, channelID)
}

const (
	codexGrantExpiryField  = "_codex_credits_valid_until"
	codexGrantAccountField = "_codex_credits_account"
)

// CodexCreditStatus is a value snapshot. A zero value grants no credit access.
type CodexCreditStatus struct {
	ValidUntil time.Time
	account    string
}

func codexQuotaAccount(credentials objects.ChannelCredentials) string {
	if !credentials.IsOAuth() {
		return ""
	}
	oauth, err := credentials.ResolveOAuthCredentials()
	if err != nil {
		return ""
	}
	return codex.ExtractChatGPTAccountIDFromJWT(oauth.AccessToken)
}

func codexCreditAccountKey(ch *ent.Channel) string {
	if ch == nil || ch.Type != channel.TypeCodex {
		return ""
	}
	account := codexQuotaAccount(ch.Credentials)
	if account == "" {
		return ""
	}
	return codexCreditFingerprint(ch.ID, account)
}

func codexCreditFingerprint(channelID int, account string) string {
	// Neither tokens nor the provider account ID belong in public quota data.
	digest := sha256.Sum256([]byte("codex:" + strconv.Itoa(channelID) + ":" + account))
	return hex.EncodeToString(digest[:16])
}

func NewCodexCreditStatus(ch *ent.Channel, validUntil time.Time) CodexCreditStatus {
	key := codexCreditAccountKey(ch)
	if key == "" {
		return CodexCreditStatus{}
	}
	return CodexCreditStatus{ValidUntil: validUntil, account: key}
}

// CodexCreditsAvailable only checks the credit observation. The caller still
// decides whether this request and channel policy permit using it.
func (s *QuotaChannelStatus) CodexCreditsAvailable(ch *ent.Channel, now time.Time) bool {
	return s != nil && s.ProviderType == "codex" && now.Before(s.CodexCredits.ValidUntil) &&
		s.CodexCredits.account != "" && s.CodexCredits.account == codexCreditAccountKey(ch)
}

// CodexCreditsCoverAttempt binds both the selected channel and the final
// outbound account to the same observation, even if OAuth refreshed in between.
func (s *QuotaChannelStatus) CodexCreditsCoverAttempt(ch *ent.Channel, account string, now time.Time) bool {
	return account != "" && s.CodexCreditsAvailable(ch, now) &&
		s.CodexCredits.account == codexCreditFingerprint(ch.ID, account)
}

// Polls serialize writers for a channel under svc.mu. Readers can still hold
// the old snapshot, so only replace the credit field on a copy.
func (svc *ProviderQuotaService) revokeCodexCredits(channelID int) {
	value, _ := svc.quotaCache.Load(channelID)
	current, ok := value.(*QuotaChannelStatus)
	if !ok || current.CodexCredits == (CodexCreditStatus{}) {
		return
	}
	revoked := *current
	revoked.CodexCredits = CodexCreditStatus{}
	svc.quotaCache.Store(channelID, &revoked)
}

func codexCreditsReported(data map[string]any) bool {
	return data["error_code"] == nil && data["error"] == nil && quotaErrorCount(data) == 0 &&
		provider_quota.CodexCreditsUsable(data)
}

func (svc *ProviderQuotaService) codexCreditObservation(ch *ent.Channel, data map[string]any, now time.Time) CodexCreditStatus {
	if !codexCreditsReported(data) {
		return CodexCreditStatus{}
	}
	// A tick just before next_check_at skips that cycle. Allow one more interval for jitter.
	return NewCodexCreditStatus(ch, now.Add(2*svc.getCheckInterval()))
}

// CodexQuotaDataForDisplay keeps the stored balance but exposes only the
// current process's deadline. Do not mutate the shared Ent result.
func (s *QuotaChannelStatus) CodexQuotaDataForDisplay(data map[string]any) map[string]any {
	view := maps.Clone(data)
	delete(view, codexGrantExpiryField)
	delete(view, codexGrantAccountField)
	if s != nil && s.ProviderType == "codex" && time.Now().Before(s.CodexCredits.ValidUntil) && codexCreditsReported(view) {
		view[codexGrantExpiryField] = s.CodexCredits.ValidUntil.UTC().Format(time.RFC3339Nano)
	}
	return view
}
