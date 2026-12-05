// 职责: 验证 Codex 自动兑换的到期窗口、持久化领取和并发保护。
// 关联文件:
//   internal/server/biz/codex_reset_worker.go
//   internal/server/biz/codex_reset_state.go

package biz

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/looplj/axonhub/llm/httpclient"
)

type testCodexResetChecker struct {
	countingQuotaResetter

	inventory     []provider_quota.CodexResetCredit
	usage         float64
	lists, checks int
	posts         []string
	requestIDs    []string
	onList        func()
	onRedeem      func() error
}

func (c *testCodexResetChecker) ListCodexResetCredits(context.Context, *ent.Channel) ([]provider_quota.CodexResetCredit, error) {
	c.lists++
	if c.onList != nil {
		c.onList()
	}
	return c.inventory, nil
}

func testCodexUsage(used float64) provider_quota.QuotaData {
	return provider_quota.QuotaData{ProviderType: "codex", Status: "available", Ready: true, RawData: map[string]any{"rate_limit": map[string]any{"primary_window": map[string]any{"used_percent": used}}}, Limits: []provider_quota.QuotaLimitStatus{{Window: "primary", UsageRatio: used / 100}}}
}

func (c *testCodexResetChecker) CheckQuota(context.Context, *ent.Channel) (provider_quota.QuotaData, error) {
	c.checks++
	return testCodexUsage(c.usage), nil
}

func (c *testCodexResetChecker) RedeemCodexResetCredit(_ context.Context, _ *ent.Channel, creditID, requestID string) (provider_quota.CodexResetConsumeResponse, error) {
	c.posts = append(c.posts, creditID)
	c.requestIDs = append(c.requestIDs, requestID)
	var err error
	if c.onRedeem != nil {
		err = c.onRedeem()
	}
	return provider_quota.CodexResetConsumeResponse{}, err
}

func setupCodexResetWorker(t *testing.T) (*ProviderQuotaService, context.Context, *ent.Channel, string, *testCodexResetChecker) {
	t.Helper()
	svc, _, ctx, client := setupProviderQuotaCollectionService(t)
	t.Cleanup(func() { _ = client.Close() })
	ch := createProviderQuotaCollectionChannel(t, ctx, client, "Codex", channel.TypeCodex)
	token := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{"sub": "test-user", "exp": time.Now().Add(time.Hour).Unix(), "https://api.openai.com/auth": map[string]string{"chatgpt_account_id": "test-account"}})
	bearer, err := token.SignedString(jwt.UnsafeAllowNoneSignatureType)
	require.NoError(t, err)
	ch, err = client.Channel.UpdateOne(ch).SetCredentials(objects.ChannelCredentials{OAuth: &objects.OAuthCredentials{AccessToken: bearer}}).Save(ctx)
	require.NoError(t, err)
	account, err := provider_quota.CodexResetAccountKey(ch)
	require.NoError(t, err)
	fake := &testCodexResetChecker{}
	svc.checkers["codex"] = fake
	return svc, ctx, ch, account, fake
}

func testCodexCredit(id string, until time.Duration) provider_quota.CodexResetCredit {
	return provider_quota.CodexResetCredit{ID: id, Status: "available", ExpiresAt: time.Now().Add(until).Format(time.RFC3339Nano)}
}

func TestCodexResetWorkerSelectionAndPostResetUsage(t *testing.T) {
	svc, ctx, _, account, c := setupCodexResetWorker(t)
	later := testCodexCredit("later", 14*time.Minute)
	first := testCodexCredit("first", 2*time.Minute)
	other := testCodexCredit("other", time.Minute)
	other.ResetType = "different_allowance"
	c.inventory = []provider_quota.CodexResetCredit{later, {}, other, testCodexCredit("expired", -time.Minute), first}
	require.NoError(t, svc.scanCodexResets(ctx))
	require.Zero(t, c.lists)
	require.NoError(t, svc.UpdateCodexResetAutomationSettings(ctx, UpdateCodexResetAutomationSettingsInput{AccountKey: &account, Enabled: lo.ToPtr(true)}))
	require.NoError(t, svc.scanCodexResets(ctx))
	require.Equal(t, 1, c.checks)
	require.Empty(t, c.posts)
	c.usage = 35
	require.NoError(t, svc.scanCodexResets(ctx))
	require.Equal(t, []string{"first"}, c.posts)
	require.NotEqual(t, uuid.Nil, uuid.MustParse(c.requestIDs[0]))
	c.inventory = []provider_quota.CodexResetCredit{later}
	require.NoError(t, svc.scanCodexResets(ctx))
	require.Len(t, c.posts, 1)
	c.usage = 0
	require.NoError(t, svc.scanCodexResets(ctx))
	require.Len(t, c.posts, 1)
	c.usage = 1
	require.NoError(t, svc.scanCodexResets(ctx))
	require.Equal(t, []string{"first", "later"}, c.posts)
}

func TestCodexResetWorkerDiscoveryAndDueBoundary(t *testing.T) {
	now := time.Now()
	expiry := now.Add(time.Hour)
	state := codexResetState{Expiry: &expiry, Discovered: now}
	require.False(t, state.isDue(now.Add(3*time.Minute), 15*time.Minute))
	require.True(t, state.isDue(now.Add(5*time.Minute), 15*time.Minute))
	state.Discovered = now.Add(44 * time.Minute)
	require.False(t, state.isDue(state.Discovered, 15*time.Minute))
	require.True(t, state.isDue(now.Add(45*time.Minute), 15*time.Minute))
	current := testCodexCredit("new", time.Minute)
	old := testCodexCredit("old", 2*time.Minute)
	state.recordSkipped(old.ID, old.Expiry(), []provider_quota.CodexResetCredit{current, old}, now)
	require.Empty(t, state.Attempt.Outcome)
}

func TestCodexResetWorkerRechecksExactTargetAndPolicy(t *testing.T) {
	for _, scenario := range []string{"target gone", "disabled account", "disabled collection", "changed login"} {
		t.Run(scenario, func(t *testing.T) {
			svc, ctx, ch, account, c := setupCodexResetWorker(t)
			require.NoError(t, svc.UpdateCodexResetAutomationSettings(ctx, UpdateCodexResetAutomationSettingsInput{AccountKey: &account, Enabled: lo.ToPtr(true)}))
			c.usage = 10
			c.inventory = []provider_quota.CodexResetCredit{testCodexCredit("pick", time.Minute), testCodexCredit("fallback", 2*time.Minute)}
			c.onList = func() {
				if c.lists != 2 {
					return
				}
				switch scenario {
				case "target gone":
					c.inventory = c.inventory[1:]
				case "disabled account":
					require.NoError(t, svc.UpdateCodexResetAutomationSettings(ctx, UpdateCodexResetAutomationSettingsInput{AccountKey: &account, Enabled: lo.ToPtr(false)}))
				case "disabled collection":
					require.NoError(t, svc.SystemService.UpdateProviderQuotaCollectionSettings(ctx, lo.ToPtr(false), nil))
				case "changed login":
					require.NoError(t, svc.db.Channel.UpdateOne(ch).SetCredentials(objects.ChannelCredentials{APIKey: "replaced"}).Exec(ctx))
				}
			}
			_ = svc.checkCodexReset(ctx, c, ch, account, 15*time.Minute)
			require.Empty(t, c.posts)
			if scenario == "target gone" {
				outcome, _, err := svc.codexResetAutomationOutcome(ctx, account)
				require.NoError(t, err)
				require.Equal(t, "unavailable", outcome)
			}
		})
	}
}

func TestCodexResetWorkerUnknownSurvivesRestartAndManualAttempt(t *testing.T) {
	svc, ctx, ch, account, c := setupCodexResetWorker(t)
	require.NoError(t, svc.UpdateCodexResetAutomationSettings(ctx, UpdateCodexResetAutomationSettingsInput{AccountKey: &account, Enabled: lo.ToPtr(true)}))
	c.usage = 25
	c.inventory = []provider_quota.CodexResetCredit{testCodexCredit("pick", time.Minute), testCodexCredit("fallback", 2*time.Minute)}
	c.onRedeem = func() error { return errors.New("response lost") }
	require.Error(t, svc.checkCodexReset(ctx, c, ch, account, 15*time.Minute))
	request := c.requestIDs[0]
	replica := &ProviderQuotaService{AbstractService: svc.AbstractService, SystemService: svc.SystemService, checkers: svc.checkers}
	for _, inventory := range [][]provider_quota.CodexResetCredit{c.inventory, c.inventory[1:]} {
		c.inventory = inventory
		require.NoError(t, replica.checkCodexReset(ctx, c, ch, account, 15*time.Minute))
		require.Error(t, replica.ResetChannelQuotaNow(ctx, ch.ID))
	}
	state, err := readCodexResetState(ctx, svc.db, account)
	require.NoError(t, err)
	require.Equal(t, request, state.Attempt.RequestID)
	require.Equal(t, "unknown", state.Attempt.Outcome)
	c.inventory = append(c.inventory, provider_quota.CodexResetCredit{ID: "pick", Status: "redeemed"})
	require.NoError(t, replica.checkCodexReset(ctx, c, ch, account, 15*time.Minute))
	require.Equal(t, []string{"pick"}, c.posts)
	latest, _, err := replica.codexResetAutomationOutcome(ctx, account)
	require.NoError(t, err)
	require.Equal(t, "redeemed", latest)
}

func TestCodexResetRateLimitReleasesClaimAndDefersRetry(t *testing.T) {
	for _, mode := range []string{"scheduled", "manual"} {
		t.Run(mode, func(t *testing.T) {
			svc, ctx, ch, account, checker := setupCodexResetWorker(t)
			require.NoError(t, svc.UpdateCodexResetAutomationSettings(ctx, UpdateCodexResetAutomationSettingsInput{
				AccountKey: &account, Enabled: lo.ToPtr(true),
			}))
			checker.usage = 25
			checker.inventory = []provider_quota.CodexResetCredit{testCodexCredit("credit", 12*time.Minute)}
			rejectedCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			checker.onRedeem = func() error {
				cancel()
				return fmt.Errorf("redemption failed: %w", &httpclient.Error{
					StatusCode: http.StatusTooManyRequests,
					Headers:    http.Header{"Retry-After": {"600"}},
				})
			}

			started := time.Now()
			err := svc.checkCodexReset(rejectedCtx, checker, ch, account, 15*time.Minute)
			require.True(t, httpclient.IsRateLimitErr(err), "got %v", err)
			state, err := readCodexResetState(ctx, svc.db, account)
			require.NoError(t, err)
			require.Equal(t, "failed", state.Attempt.Outcome)
			require.Empty(t, state.Attempt.RequestID)
			require.False(t, state.AwaitUsage)
			require.NotNil(t, state.Attempt.RetryAt)
			require.False(t, state.Attempt.RetryAt.Before(started.Add(10*time.Minute)))

			lists := checker.lists
			require.NoError(t, svc.checkCodexReset(ctx, checker, ch, account, 15*time.Minute))
			require.ErrorContains(t, svc.ResetChannelQuotaNow(ctx, ch.ID), "rate limited until")
			require.Equal(t, lists, checker.lists)
			require.Equal(t, []string{"credit"}, checker.posts)

			state.Attempt.RetryAt = lo.ToPtr(time.Now().Add(-time.Second))
			require.NoError(t, state.save(ctx, svc.db, account))
			checker.onRedeem = nil
			if mode == "manual" {
				require.NoError(t, svc.ResetChannelQuotaNow(ctx, ch.ID))
			} else {
				require.NoError(t, svc.checkCodexReset(ctx, checker, ch, account, 15*time.Minute))
			}
			require.Equal(t, []string{"credit", "credit"}, checker.posts)
			require.NotEqual(t, checker.requestIDs[0], checker.requestIDs[1])
			outcome, _, err := svc.codexResetAutomationOutcome(ctx, account)
			require.NoError(t, err)
			require.Equal(t, "redeemed", outcome)
		})
	}
}

func TestCodexResetAccountAndCreditClaimsAreAtomic(t *testing.T) {
	svc, ctx, _, account, _ := setupCodexResetWorker(t)
	claim := func(key string, state *codexResetState) error {
		return svc.RunInTransaction(ctx, func(txCtx context.Context) error {
			return storeCodexResetClaim(txCtx, ent.FromContext(txCtx), key, "upstream", state)
		})
	}
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []string{"one", "two"} {
		wg.Go(func() {
			<-start
			state := codexResetState{Attempt: codexResetAttempt{CreditID: id, RequestID: uuid.NewString(), Outcome: "unknown", At: time.Now()}}
			errs <- claim(account, &state)
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	var successes int
	for err := range errs {
		if err == nil {
			successes++
		} else {
			require.ErrorIs(t, err, errCodexResetChanged)
		}
	}
	require.Equal(t, 1, successes)
	winner, err := readCodexResetState(ctx, svc.db, account)
	require.NoError(t, err)
	sameCredit := codexResetState{Attempt: winner.Attempt}
	require.ErrorIs(t, claim("legacy", &sameCredit), errCodexResetChanged)
	rolledBack, err := readCodexResetState(ctx, svc.db, "legacy")
	require.NoError(t, err)
	require.Empty(t, rolledBack.Attempt.Outcome)
}

func TestCodexResetUsagePropagationNeedsFreshEvidence(t *testing.T) {
	now := time.Now()
	usage := func(primary, secondary float64, reset time.Time) provider_quota.QuotaData {
		return provider_quota.QuotaData{RawData: map[string]any{
			"rate_limit": map[string]any{
				"primary_window":   map[string]any{"used_percent": primary, "reset_at": reset.Unix()},
				"secondary_window": map[string]any{"used_percent": secondary},
			},
		}}
	}
	initial := usage(45, 60, now.Add(time.Hour))
	state := codexResetState{AwaitUsage: true}
	state.observeUsage(initial, now)
	state.observeUsage(initial, now.Add(time.Minute))
	require.True(t, state.AwaitUsage)
	state.observeUsage(usage(0, 60, now.Add(time.Hour)), now.Add(time.Minute))
	require.True(t, state.AwaitUsage)
	state.observeUsage(usage(2, 60, now.Add(time.Hour)), now.Add(2*time.Minute))
	require.False(t, state.AwaitUsage)
	state = codexResetState{AwaitUsage: true}
	state.observeUsage(initial, now)
	state.observeUsage(usage(45, 60, now.Add(3*time.Hour)), now.Add(30*time.Minute))
	require.True(t, state.AwaitUsage)
	state.observeUsage(usage(45, 60, now.Add(3*time.Hour)), now.Add(2*time.Hour))
	require.False(t, state.AwaitUsage)
}

func TestCodexResetWorkerPrunedAttemptRequiresExpiryAndNewUsage(t *testing.T) {
	svc, ctx, ch, account, c := setupCodexResetWorker(t)
	past := time.Now().Add(-time.Minute)
	state := codexResetState{
		Attempt:    codexResetAttempt{At: past, ExpiresAt: &past, CreditID: "pruned", RequestID: uuid.NewString(), Outcome: "unknown"},
		AwaitUsage: true,
	}
	state.observeUsage(testCodexUsage(30), past)
	require.NoError(t, state.save(ctx, svc.db, account))
	require.NoError(t, svc.UpdateCodexResetAutomationSettings(ctx, UpdateCodexResetAutomationSettingsInput{AccountKey: &account, Enabled: lo.ToPtr(true)}))
	c.inventory = []provider_quota.CodexResetCredit{testCodexCredit("another", 3*time.Minute)}
	c.usage = 30
	require.NoError(t, svc.checkCodexReset(ctx, c, ch, account, 15*time.Minute))
	require.Empty(t, c.posts)
	c.usage = 0
	require.NoError(t, svc.checkCodexReset(ctx, c, ch, account, 15*time.Minute))
	require.Empty(t, c.posts)
	latest, err := readCodexResetState(ctx, svc.db, account)
	require.NoError(t, err)
	require.Equal(t, "unknown", latest.Attempt.Outcome)
	require.True(t, latest.Attempt.Released)
	c.usage = 5
	require.NoError(t, svc.checkCodexReset(ctx, c, ch, account, 15*time.Minute))
	require.Equal(t, []string{"another"}, c.posts)
}

func TestCodexResetManualKeepsProviderOrder(t *testing.T) {
	svc, ctx, ch, _, c := setupCodexResetWorker(t)
	c.inventory = []provider_quota.CodexResetCredit{testCodexCredit("provider-first", 24*time.Hour), testCodexCredit("soon", time.Minute)}
	require.NoError(t, svc.ResetChannelQuotaNow(ctx, ch.ID))
	require.Equal(t, []string{"provider-first"}, c.posts)
	require.Equal(t, 1, c.checks)
}
