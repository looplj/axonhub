package orchestrator

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
)

func TestStrictRoundRobin_IgnoresHistoricalCountsWeightsAndSoftRateLimits(t *testing.T) {
	ctx := context.Background()
	tracker := NewChannelRequestTracker()
	rpm1 := int64(100)
	rpm2 := int64(500)
	require.True(t, tracker.TryAcquireRequest(1, rpm1))
	require.True(t, tracker.TryAcquireRequest(2, rpm2))

	metricsProvider := &mockMetricsProvider{
		metrics: map[int]*biz.AggregatedMetrics{
			1: {RequestCount: 5000},
			2: {RequestCount: 0},
			3: {RequestCount: 120},
		},
	}

	lb := NewLoadBalancer(
		metricsProvider,
		metricsProvider,
		NewRoundRobinStrategy(),
		NewRateLimitAwareStrategy(tracker, NewChannelLimiterManager()),
	).WithoutWeightTieBreaker().WithRoundRobinHealthFilter(NewRoundRobinHealthStrategy()).WithStrictRoundRobinCursor()

	// Supply candidates out of ID order and with unequal weights.
	candidates := []*ChannelModelsCandidate{
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 3, Name: "ch3", OrderingWeight: 1}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1, Name: "ch1", OrderingWeight: 100, Settings: &objects.ChannelSettings{RateLimit: &objects.ChannelRateLimit{RPM: &rpm1}}}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2, Name: "ch2", OrderingWeight: 10, Settings: &objects.ChannelSettings{RateLimit: &objects.ChannelRateLimit{RPM: &rpm2}}}}, Priority: 0},
	}

	wantOrder := []int{1, 2, 3, 1, 2, 3, 1, 2, 3}
	gotOrder := make([]int, 0, len(wantOrder))
	counts := map[int]int{}
	for range wantOrder {
		sorted := lb.Sort(ctx, candidates, "gpt-4", false, 1)
		require.Len(t, sorted, 1)
		id := sorted[0].Channel.ID
		gotOrder = append(gotOrder, id)
		counts[id]++
	}

	require.Equal(t, wantOrder, gotOrder)
	require.Equal(t, 3, counts[1])
	require.Equal(t, 3, counts[2])
	require.Equal(t, 3, counts[3])
}

func TestStrictRoundRobin_IsolatesCursorByModelAndPriorityGroup(t *testing.T) {
	ctx := context.Background()
	lb := NewLoadBalancer(
		nil,
		nil,
		NewRoundRobinStrategy(),
	).WithoutWeightTieBreaker().WithRoundRobinHealthFilter(NewRoundRobinHealthStrategy()).WithStrictRoundRobinCursor()

	policy := &biz.RetryPolicy{
		Enabled:              true,
		MaxChannelRetries:    3,
		LoadBalancerStrategy: biz.LoadBalancerStrategyRoundRobin,
	}

	selector := WithLoadBalancedSelector(
		&staticChannelSelector{
			candidates: []*ChannelModelsCandidate{
				{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1}}, Priority: 0},
				{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2}}, Priority: 0},
				{Channel: &biz.Channel{Channel: &ent.Channel{ID: 3}}, Priority: 1},
				{Channel: &biz.Channel{Channel: &ent.Channel{ID: 4}}, Priority: 1},
			},
		},
		lb,
		policy,
	)

	// Model A rotates only priority 0 without advancing model B or priority 1.
	resA1, err := selector.Select(ctx, &llm.Request{Model: "model-a"})
	require.NoError(t, err)
	require.Equal(t, 1, resA1[0].Channel.ID)
	require.Equal(t, 3, resA1[2].Channel.ID)

	resB1, err := selector.Select(ctx, &llm.Request{Model: "model-b"})
	require.NoError(t, err)
	require.Equal(t, 1, resB1[0].Channel.ID)

	resA2, err := selector.Select(ctx, &llm.Request{Model: "model-a"})
	require.NoError(t, err)
	require.Equal(t, 2, resA2[0].Channel.ID)
	// Fallback priority 1 still starts at channel 3 because it was never primary.
	require.Equal(t, 3, resA2[2].Channel.ID)
}

func TestStrictRoundRobin_ContinuesAcrossChannelChangesAndHealthRecovery(t *testing.T) {
	ctx := context.Background()
	recentFailure := time.Now().Add(-time.Minute)
	metricsProvider := &mockMetricsProvider{
		metrics: map[int]*biz.AggregatedMetrics{
			1: {},
			2: {},
			3: {},
			4: {},
		},
	}
	tracker := NewChannelRequestTracker()
	lb := NewLoadBalancer(
		metricsProvider,
		metricsProvider,
		NewRoundRobinStrategy(),
		NewRateLimitAwareStrategy(tracker, NewChannelLimiterManager()),
	).WithoutWeightTieBreaker().WithRoundRobinHealthFilter(NewRoundRobinHealthStrategy()).WithStrictRoundRobinCursor()
	lb.debug = true

	ch1 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1}}}
	ch2 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2}}}
	ch3 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 3}}}
	ch4 := &ChannelModelsCandidate{Channel: &biz.Channel{Channel: &ent.Channel{ID: 4}}}

	// Pick 1, then 2.
	require.Equal(t, 1, lb.Sort(ctx, []*ChannelModelsCandidate{ch1, ch2, ch3}, "gpt-4", false, 1)[0].Channel.ID)
	require.Equal(t, 2, lb.Sort(ctx, []*ChannelModelsCandidate{ch1, ch2, ch3}, "gpt-4", false, 1)[0].Channel.ID)

	// Remove ch2 while cursor is at 2: next must continue to 3, not reset to 1.
	require.Equal(t, 3, lb.Sort(ctx, []*ChannelModelsCandidate{ch1, ch3}, "gpt-4", false, 1)[0].Channel.ID)

	// Add ch4 while cursor is at 3: next picks 4, then wraps to 1.
	require.Equal(t, 4, lb.Sort(ctx, []*ChannelModelsCandidate{ch1, ch3, ch4}, "gpt-4", false, 1)[0].Channel.ID)
	require.Equal(t, 1, lb.Sort(ctx, []*ChannelModelsCandidate{ch1, ch3, ch4}, "gpt-4", false, 1)[0].Channel.ID)

	// Mark ch3 unhealthy and ch4 in cooldown; both move behind ch1 as fallbacks.
	metricsProvider.metrics[3].ConsecutiveFailures = roundRobinFailureThreshold
	metricsProvider.metrics[3].LastFailureAt = &recentFailure
	tracker.SetCooldown(4, time.Now().Add(time.Minute))

	sorted := lb.Sort(ctx, []*ChannelModelsCandidate{ch1, ch3, ch4}, "gpt-4", false, sortAllCandidates)
	require.Len(t, sorted, 3)
	require.Equal(t, 1, sorted[0].Channel.ID)
	require.Equal(t, 3, sorted[1].Channel.ID)
	require.Equal(t, 4, sorted[2].Channel.ID)

	// Recover ch3: since cursor is at 1, ch3 immediately re-enters rotation next.
	metricsProvider.metrics[3].ConsecutiveFailures = 0
	metricsProvider.metrics[3].LastFailureAt = nil
	require.Equal(t, 3, lb.Sort(ctx, []*ChannelModelsCandidate{ch1, ch3, ch4}, "gpt-4", false, 1)[0].Channel.ID)
}

func TestStrictRoundRobin_ConcurrentDistributionIsEven(t *testing.T) {
	ctx := context.Background()
	lb := NewLoadBalancer(
		nil,
		nil,
		NewRoundRobinStrategy(),
	).WithoutWeightTieBreaker().WithRoundRobinHealthFilter(NewRoundRobinHealthStrategy()).WithStrictRoundRobinCursor()

	selector := WithLoadBalancedSelector(
		&staticChannelSelector{
			candidates: []*ChannelModelsCandidate{
				{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1}}},
				{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2}}},
				{Channel: &biz.Channel{Channel: &ent.Channel{ID: 3}}},
			},
		},
		lb,
		&biz.RetryPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyRoundRobin},
	)

	const total = 60
	var mu sync.Mutex
	counts := map[int]int{}
	var wg sync.WaitGroup
	for range total {
		wg.Go(func() {
			res, err := selector.Select(ctx, &llm.Request{Model: "gpt-4"})
			require.NoError(t, err)
			require.Len(t, res, 1)
			mu.Lock()
			counts[res[0].Channel.ID]++
			mu.Unlock()
		})
	}
	wg.Wait()

	require.Equal(t, 20, counts[1])
	require.Equal(t, 20, counts[2])
	require.Equal(t, 20, counts[3])
}

func TestStrictRoundRobin_RotatesUnhealthyTierWhenNoEligibleChannels(t *testing.T) {
	ctx := context.Background()
	recentFailure := time.Now().Add(-time.Minute)
	metricsProvider := &mockMetricsProvider{
		metrics: map[int]*biz.AggregatedMetrics{
			1: {ConsecutiveFailures: roundRobinFailureThreshold, LastFailureAt: &recentFailure},
			2: {ConsecutiveFailures: roundRobinFailureThreshold, LastFailureAt: &recentFailure},
			3: {ConsecutiveFailures: roundRobinFailureThreshold, LastFailureAt: &recentFailure},
		},
	}

	lb := NewLoadBalancer(
		metricsProvider,
		metricsProvider,
		NewRoundRobinStrategy(),
	).WithoutWeightTieBreaker().WithRoundRobinHealthFilter(NewRoundRobinHealthStrategy()).WithStrictRoundRobinCursor()

	candidates := []*ChannelModelsCandidate{
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2}}, Priority: 0},
		{Channel: &biz.Channel{Channel: &ent.Channel{ID: 3}}, Priority: 0},
	}

	wantOrder := []int{1, 2, 3, 1, 2}
	gotOrder := make([]int, 0, len(wantOrder))
	for range wantOrder {
		sorted := lb.Sort(ctx, candidates, "gpt-4", false, 1)
		require.Len(t, sorted, 1)
		gotOrder = append(gotOrder, sorted[0].Channel.ID)
	}
	require.Equal(t, wantOrder, gotOrder)
}

func TestStrictRoundRobin_SelectAllAtomicAndSharedAcrossOrchestrators(t *testing.T) {
	ctx := context.Background()
	limiterManager := NewChannelLimiterManager()
	lbChat := NewLoadBalancer(nil, nil, NewRoundRobinStrategy()).
		WithoutWeightTieBreaker().
		WithRoundRobinHealthFilter(NewRoundRobinHealthStrategy()).
		WithSharedRoundRobinCursor(limiterManager.RoundRobinCursorStore())
	lbRealtime := NewLoadBalancer(nil, nil, NewRoundRobinStrategy()).
		WithoutWeightTieBreaker().
		WithRoundRobinHealthFilter(NewRoundRobinHealthStrategy()).
		WithSharedRoundRobinCursor(limiterManager.RoundRobinCursorStore())

	baseSelector := &staticChannelSelector{
		candidates: []*ChannelModelsCandidate{
			{Channel: &biz.Channel{Channel: &ent.Channel{ID: 1}}, Priority: 0},
			{Channel: &biz.Channel{Channel: &ent.Channel{ID: 2}}, Priority: 0},
			{Channel: &biz.Channel{Channel: &ent.Channel{ID: 3}}, Priority: 0},
		},
	}
	policy := &biz.RetryPolicy{LoadBalancerStrategy: biz.LoadBalancerStrategyRoundRobin}
	chatSelector := WithLoadBalancedSelector(baseSelector, lbChat, policy)
	realtimeSelector := WithLoadBalancedSelector(baseSelector, lbRealtime, policy)

	// Alternating chat Select and realtime SelectAll rotate cleanly across shared cursor.
	r1, err := chatSelector.Select(ctx, &llm.Request{Model: "route-model"})
	require.NoError(t, err)
	r2, err := realtimeSelector.SelectAll(ctx, &llm.Request{Model: "route-model"})
	require.NoError(t, err)
	r3, err := chatSelector.Select(ctx, &llm.Request{Model: "route-model"})
	require.NoError(t, err)
	require.Equal(t, []int{1, 2, 3}, []int{r1[0].Channel.ID, r2[0].Channel.ID, r3[0].Channel.ID})

	// Concurrent SelectAll calls do not share the same primary candidate.
	const total = 60
	var mu sync.Mutex
	counts := map[int]int{}
	var wg sync.WaitGroup
	for range total {
		wg.Go(func() {
			res, err := realtimeSelector.SelectAll(ctx, &llm.Request{Model: "concurrent-model"})
			require.NoError(t, err)
			require.Len(t, res, 3)
			mu.Lock()
			counts[res[0].Channel.ID]++
			mu.Unlock()
		})
	}
	wg.Wait()

	require.Equal(t, 20, counts[1])
	require.Equal(t, 20, counts[2])
	require.Equal(t, 20, counts[3])
}
