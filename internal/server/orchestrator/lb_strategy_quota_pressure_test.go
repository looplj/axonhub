// 职责: 验证 QuotaPressureStrategy 的打分、中性分回退和图像/文本限额选择。
// 关联文件:
//   internal/server/orchestrator/lb_strategy_quota_pressure.go
//   internal/server/orchestrator/load_balancer.go

package orchestrator

import (
	"context"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
)

func pressureWindowLimit(typ provider_quota.QuotaLimitType, usage float64, now time.Time) provider_quota.QuotaLimitStatus {
	start := now.Add(-30 * time.Minute)
	reset := now.Add(30 * time.Minute)
	return provider_quota.QuotaLimitStatus{
		Type:        typ,
		Window:      provider_quota.QuotaWindow5h,
		UsageRatio:  usage,
		PeriodStart: &start,
		NextResetAt: &reset,
	}
}

func TestQuotaPressureStrategy_Score_NilProvider(t *testing.T) {
	strategy := NewQuotaPressureStrategy(nil)
	channel := &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "test"}}

	assert.Equal(t, defaultQuotaPressureMaxScore/2, strategy.Score(context.Background(), channel, nil))
}

func TestQuotaPressureStrategy_Score_UnknownStatus(t *testing.T) {
	strategy := NewQuotaPressureStrategy(&mockQuotaStatusProvider{statuses: map[int]*biz.QuotaChannelStatus{}})
	channel := &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "test"}}

	assert.Equal(t, defaultQuotaPressureMaxScore/2, strategy.Score(context.Background(), channel, nil))
}

func TestQuotaPressureStrategy_Score_NoWindowLimits(t *testing.T) {
	provider := &mockQuotaStatusProvider{statuses: map[int]*biz.QuotaChannelStatus{
		1: {Limits: []provider_quota.QuotaLimitStatus{
			{
				Type:        provider_quota.QuotaLimitTypeToken,
				Window:      provider_quota.QuotaWindowPayAsYouGo,
				UsageRatio:  0.9,
				PeriodStart: lo.ToPtr(time.Now().Add(-time.Hour)),
				NextResetAt: lo.ToPtr(time.Now().Add(time.Hour)),
			},
		}},
	}}
	strategy := NewQuotaPressureStrategy(provider)
	channel := &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "test"}}

	assert.Equal(t, defaultQuotaPressureMaxScore/2, strategy.Score(context.Background(), channel, nil))
}

func TestQuotaPressureStrategy_Score_PrefersCalmerChannels(t *testing.T) {
	now := time.Now()
	provider := &mockQuotaStatusProvider{statuses: map[int]*biz.QuotaChannelStatus{
		1: {Limits: []provider_quota.QuotaLimitStatus{pressureWindowLimit(provider_quota.QuotaLimitTypeToken, 0.2, now)}},
		2: {Limits: []provider_quota.QuotaLimitStatus{pressureWindowLimit(provider_quota.QuotaLimitTypeToken, 0.8, now)}},
	}}
	strategy := NewQuotaPressureStrategy(provider)
	calm := &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "calm"}}
	pressured := &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "pressured"}}

	calmScore := strategy.Score(context.Background(), calm, nil)
	pressuredScore := strategy.Score(context.Background(), pressured, nil)

	// The window is half elapsed: usage 0.2 is calm (negative pressure,
	// score above neutral), usage 0.8 is past the pressure line (score below
	// neutral).
	assert.Greater(t, calmScore, defaultQuotaPressureMaxScore/2)
	assert.Greater(t, defaultQuotaPressureMaxScore/2, pressuredScore)
	assert.Greater(t, calmScore, pressuredScore)
}

func TestQuotaPressureStrategy_Score_FullyBurntWindow(t *testing.T) {
	now := time.Now()
	provider := &mockQuotaStatusProvider{statuses: map[int]*biz.QuotaChannelStatus{
		1: {Limits: []provider_quota.QuotaLimitStatus{pressureWindowLimit(provider_quota.QuotaLimitTypeToken, 1.0, now)}},
	}}
	strategy := NewQuotaPressureStrategy(provider)
	channel := &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "test"}}

	// The window is half elapsed, so a fully burnt limit carries pressure
	// 1.0 - 0.5 = 0.5 and scores a quarter of the scale.
	assert.InDelta(t, defaultQuotaPressureMaxScore*0.25, strategy.Score(context.Background(), channel, nil), 1e-6)
}

func TestQuotaPressureStrategy_ScoreWithDebug_MatchesScore(t *testing.T) {
	now := time.Now()
	provider := &mockQuotaStatusProvider{statuses: map[int]*biz.QuotaChannelStatus{
		1: {Limits: []provider_quota.QuotaLimitStatus{pressureWindowLimit(provider_quota.QuotaLimitTypeToken, 0.3, now)}},
	}}
	strategy := NewQuotaPressureStrategy(provider)
	channel := &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "test"}}

	ctx := context.Background()
	score, strategyScore := strategy.ScoreWithDebug(ctx, channel, nil)

	// Both calls read time.Now() separately, so allow for the elapsed drift.
	assert.InDelta(t, strategy.Score(ctx, channel, nil), score, 1e-6)
	assert.Equal(t, strategy.Name(), strategyScore.StrategyName)
	assert.Equal(t, score, strategyScore.Score)
}

func TestQuotaPressureStrategy_Score_PicksLimitTypeFromContext(t *testing.T) {
	now := time.Now()
	// Channel 1 is calm for text but burnt for image requests.
	provider := &mockQuotaStatusProvider{statuses: map[int]*biz.QuotaChannelStatus{
		1: {Limits: []provider_quota.QuotaLimitStatus{
			pressureWindowLimit(provider_quota.QuotaLimitTypeToken, 0.2, now),
			pressureWindowLimit(provider_quota.QuotaLimitTypeImage, 1.0, now),
		}},
	}}
	strategy := NewQuotaPressureStrategy(provider)
	channel := &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "test"}}

	textScore := strategy.Score(context.Background(), channel, nil)
	imageScore := strategy.Score(contextWithRequestImage(context.Background(), true), channel, nil)

	assert.Greater(t, textScore, defaultQuotaPressureMaxScore/2)
	// The burnt image window is half elapsed: pressure 0.5, quarter score.
	assert.InDelta(t, defaultQuotaPressureMaxScore*0.25, imageScore, 1e-6)
}

func timePtr(t time.Time) *time.Time {
	return &t
}
