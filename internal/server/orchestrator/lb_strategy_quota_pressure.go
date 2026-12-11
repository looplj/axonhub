// 职责: 按 provider 配额窗口的压力给渠道打分：用量进度跑赢时间进度越多，分数越低。
// 关联文件:
//   internal/server/orchestrator/load_balancer.go
//   internal/server/orchestrator/orchestrator.go
//   internal/server/biz/provider_quota/routing.go
// 注意事项:
//   查不到额度状态、或渠道没有窗口限额数据时给中性分，不惩罚也不奖励，
//   避免未接入额度追踪的渠道被排到后面。
//   请求的图像/文本类型经 contextWithRequestImage 传入，缺省按文本处理。

package orchestrator

import (
	"context"
	"time"

	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
)

// defaultQuotaPressureMaxScore is the score scale of the quota pressure
// strategy. A channel whose windows are completely idle scores it; one at
// the pressure line scores half; one fully burnt scores zero. The scale is
// comparable to the rate-limit strategy so neither dominates the sum.
const defaultQuotaPressureMaxScore = 100.0

// QuotaPressureStrategy deprioritizes channels whose provider quota windows
// burn faster than the window clock elapses. It is a soft demotion inside
// the load balancer: pressured channels still compete, they simply rank
// behind channels with more quota headroom. The hard quota gate
// (QuotaRoutingGate) keeps excluding exhausted channels before this strategy
// ever sees them.
//
// Pressure is usageRatio - elapsedRatio on the most pressured window, so a
// channel that has used 40% of a window that is half elapsed is calmer than
// one that has used 48%. Balance limits (pay-as-you-go, credits) carry no
// reset window and never contribute pressure.
type QuotaPressureStrategy struct {
	provider ProviderQuotaStatusProvider
	maxScore float64
}

// NewQuotaPressureStrategy creates a new quota-pressure strategy.
func NewQuotaPressureStrategy(provider ProviderQuotaStatusProvider) *QuotaPressureStrategy {
	return &QuotaPressureStrategy{
		provider: provider,
		maxScore: defaultQuotaPressureMaxScore,
	}
}

// Score returns the quota pressure score for a channel.
func (s *QuotaPressureStrategy) Score(ctx context.Context, channel *biz.Channel, _ *biz.AggregatedMetrics) float64 {
	score, _ := s.score(ctx, channel)
	return score
}

// ScoreWithDebug returns the quota pressure score with debug details.
func (s *QuotaPressureStrategy) ScoreWithDebug(ctx context.Context, channel *biz.Channel, _ *biz.AggregatedMetrics) (float64, StrategyScore) {
	score, details := s.score(ctx, channel)
	return score, StrategyScore{
		StrategyName: s.Name(),
		Score:        score,
		Details:      details,
	}
}

func (s *QuotaPressureStrategy) score(ctx context.Context, channel *biz.Channel) (float64, map[string]any) {
	neutralScore := s.maxScore / 2
	if s.provider == nil || channel == nil {
		return neutralScore, map[string]any{
			"reason": "quota_status_unavailable",
		}
	}

	status := s.provider.GetQuotaStatus(ctx, channel.ID)
	if status == nil {
		return neutralScore, map[string]any{
			"reason": "quota_status_unavailable",
		}
	}

	limitType := provider_quota.RequestModality(requestImageFromContext(ctx))
	pressure, ok := provider_quota.QuotaPressure(status.Limits, limitType, time.Now())
	if !ok {
		return neutralScore, map[string]any{
			"reason":     "no_window_limits",
			"limit_type": string(limitType),
		}
	}

	// Clamp into [-1, 1]: -1 means the window is untouched while fully
	// elapsed (fully calm), +1 a fully burnt window. The linear map keeps a
	// channel sitting exactly at the pressure line at the neutral score, so
	// channels without quota data rank between pressured and calm ones.
	pressure = max(-1.0, min(1.0, pressure))
	score := s.maxScore * (1 - pressure) / 2

	return score, map[string]any{
		"pressure":   pressure,
		"limit_type": string(limitType),
	}
}

// Name returns the strategy name.
func (s *QuotaPressureStrategy) Name() string {
	return "QuotaPressure"
}
