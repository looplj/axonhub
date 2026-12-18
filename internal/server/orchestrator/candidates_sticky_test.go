package orchestrator

import (
	"context"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
)

type fakePreviousChannelProvider struct {
	traceChannelIDs  map[int]int
	threadChannelIDs map[int]int
	traceModels      map[int]string
	threadModels     map[int]string
}

func (p *fakePreviousChannelProvider) GetPreviousRouting(_ context.Context, traceID int) (int, string, error) {
	return p.traceChannelIDs[traceID], p.traceModels[traceID], nil
}

func (p *fakePreviousChannelProvider) GetPreviousRoutingByThread(_ context.Context, threadID int) (int, string, error) {
	return p.threadChannelIDs[threadID], p.threadModels[threadID], nil
}

func stickyTestCandidate(channelID, priority int) *ChannelModelsCandidate {
	return &ChannelModelsCandidate{
		Channel: &biz.Channel{
			Channel: &ent.Channel{
				ID:   channelID,
				Name: "channel",
			},
		},
		Priority: priority,
	}
}

func TestLoadBalancedSelector_TracksOnlyFinalTopCandidateAcrossPriorityGroups(t *testing.T) {
	tracker := &mockSelectionTracker{}
	lb := NewLoadBalancer(nil, tracker)
	selector := &LoadBalancedSelector{}
	candidates := []*ChannelModelsCandidate{
		stickyTestCandidate(1, 0),
		stickyTestCandidate(2, 1),
		stickyTestCandidate(3, 1),
	}

	result := selector.sortCandidates(context.Background(), lb, candidates, &llm.Request{Model: "gpt-4"}, 3, 3, true)
	require.Len(t, result, 3)
	require.Equal(t, 1, tracker.selections[1])
	require.Zero(t, tracker.selections[2])
	require.Zero(t, tracker.selections[3])
}

func TestLoadBalancedSelector_TracksSingleCandidate(t *testing.T) {
	tracker := &mockSelectionTracker{}
	lb := NewLoadBalancer(nil, tracker)
	selector := &LoadBalancedSelector{}
	candidate := stickyTestCandidate(1, 0)

	result := selector.sortCandidates(context.Background(), lb, []*ChannelModelsCandidate{candidate}, &llm.Request{Model: "gpt-4"}, 1, 1, true)
	require.Len(t, result, 1)
	require.Equal(t, 1, tracker.selections[1])
}

func TestLoadBalancedSelector_RetryPolicyLimitsCandidateCount(t *testing.T) {
	strategy := &channelBasedStrategy{
		name:   "score",
		scores: map[int]float64{1: 10, 2: 30, 3: 20, 4: 40},
	}

	tests := []struct {
		name   string
		policy biz.RetryPolicy
		want   []int
	}{
		{
			name:   "retry disabled keeps only the best candidate",
			policy: biz.RetryPolicy{Enabled: false, MaxChannelRetries: 3},
			want:   []int{2},
		},
		{
			name:   "retries fill from the next priority group",
			policy: biz.RetryPolicy{Enabled: true, MaxChannelRetries: 2},
			want:   []int{2, 1, 4},
		},
		{
			name:   "retries beyond the candidate count keep every candidate",
			policy: biz.RetryPolicy{Enabled: true, MaxChannelRetries: 10},
			want:   []int{2, 1, 4, 3},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			candidates := []*ChannelModelsCandidate{
				stickyTestCandidate(1, 0),
				stickyTestCandidate(2, 0),
				stickyTestCandidate(3, 1),
				stickyTestCandidate(4, 1),
			}
			policy := tt.policy
			selector := WithLoadBalancedSelector(
				&staticChannelSelector{candidates: candidates},
				NewLoadBalancer(nil, nil, strategy),
				&policy,
			)

			result, err := selector.Select(context.Background(), &llm.Request{Model: "gpt-4"})
			require.NoError(t, err)
			require.Equal(t, tt.want, lo.Map(result, func(candidate *ChannelModelsCandidate, _ int) int {
				return candidate.Channel.ID
			}))
		})
	}
}

func TestLoadBalancedSelector_TraceStickySelection(t *testing.T) {
	trace := &ent.Trace{ID: 10, ThreadID: 20}
	thread := &ent.Thread{ID: 20}
	ctx := contexts.WithThread(contexts.WithTrace(context.Background(), trace), thread)

	t.Run("trace overrides association priority and removes duplicate fallback", func(t *testing.T) {
		candidates := []*ChannelModelsCandidate{
			stickyTestCandidate(1, 0),
			stickyTestCandidate(2, 2),
			stickyTestCandidate(3, 1),
			stickyTestCandidate(2, 4),
		}
		policy := &biz.RetryPolicy{
			Enabled:                 true,
			MaxChannelRetries:       2,
			MaxSingleChannelRetries: 2,
			TraceStickyMode:         biz.TraceStickyPreferPreviousChannel,
		}
		tracker := &mockSelectionTracker{}
		selector := WithTraceStickyLoadBalancedSelector(
			&staticChannelSelector{candidates: candidates},
			NewLoadBalancer(nil, tracker),
			policy,
			&fakePreviousChannelProvider{
				traceChannelIDs:  map[int]int{trace.ID: 2},
				threadChannelIDs: map[int]int{thread.ID: 3},
			},
		)

		result, err := selector.Select(ctx, &llm.Request{Model: "gpt-4"})
		require.NoError(t, err)
		require.Len(t, result, 3)
		require.Equal(t, 2, result[0].Channel.ID)
		require.True(t, result[0].TraceSticky)
		require.Equal(t, []int{1, 3}, []int{result[1].Channel.ID, result[2].Channel.ID})
		require.Equal(t, 1, tracker.selections[2])
		require.Zero(t, tracker.selections[1])
		require.Zero(t, tracker.selections[3])
	})

	t.Run("thread is used when trace has no previous channel", func(t *testing.T) {
		candidates := []*ChannelModelsCandidate{
			stickyTestCandidate(1, 0),
			stickyTestCandidate(2, 1),
			stickyTestCandidate(3, 2),
		}
		policy := &biz.RetryPolicy{
			Enabled:           true,
			MaxChannelRetries: 2,
			TraceStickyMode:   biz.TraceStickyPreferPreviousChannel,
		}
		selector := WithTraceStickyLoadBalancedSelector(
			&staticChannelSelector{candidates: candidates},
			NewLoadBalancer(nil, nil),
			policy,
			&fakePreviousChannelProvider{
				threadChannelIDs: map[int]int{thread.ID: 3},
			},
		)

		result, err := selector.Select(ctx, &llm.Request{Model: "gpt-4"})
		require.NoError(t, err)
		require.Equal(t, 3, result[0].Channel.ID)
		require.True(t, result[0].TraceSticky)
	})

	t.Run("disabled mode keeps normal priority ordering", func(t *testing.T) {
		candidates := []*ChannelModelsCandidate{
			stickyTestCandidate(1, 0),
			stickyTestCandidate(2, 2),
			stickyTestCandidate(3, 1),
		}
		policy := &biz.RetryPolicy{
			Enabled:           true,
			MaxChannelRetries: 2,
			TraceStickyMode:   biz.TraceStickyDisabled,
		}
		selector := WithTraceStickyLoadBalancedSelector(
			&staticChannelSelector{candidates: candidates},
			NewLoadBalancer(nil, nil),
			policy,
			&fakePreviousChannelProvider{
				traceChannelIDs: map[int]int{trace.ID: 2},
			},
		)

		result, err := selector.Select(ctx, &llm.Request{Model: "gpt-4"})
		require.NoError(t, err)
		require.Equal(t, []int{1, 3, 2}, []int{result[0].Channel.ID, result[1].Channel.ID, result[2].Channel.ID})
		require.False(t, result[0].TraceSticky)
	})

	t.Run("sticky candidate has no fallback when cross-channel retries are disabled", func(t *testing.T) {
		candidates := []*ChannelModelsCandidate{
			stickyTestCandidate(1, 0),
			stickyTestCandidate(2, 1),
		}
		policy := &biz.RetryPolicy{
			Enabled:         false,
			TraceStickyMode: biz.TraceStickyPreferPreviousChannel,
		}
		selector := WithTraceStickyLoadBalancedSelector(
			&staticChannelSelector{candidates: candidates},
			NewLoadBalancer(nil, nil),
			policy,
			&fakePreviousChannelProvider{
				traceChannelIDs: map[int]int{trace.ID: 2},
			},
		)

		result, err := selector.Select(ctx, &llm.Request{Model: "gpt-4"})
		require.NoError(t, err)
		require.Len(t, result, 1)
		require.Equal(t, 2, result[0].Channel.ID)
		require.True(t, result[0].TraceSticky)
	})
}

func TestLoadBalancedSelector_StickyPinsPreviousUpstreamModel(t *testing.T) {
	trace := &ent.Trace{ID: 10, ThreadID: 20}
	ctx := contexts.WithTrace(context.Background(), trace)

	stickyCandidate := stickyTestCandidate(2, 1)
	stickyCandidate.Models = []biz.ChannelModelEntry{
		{RequestModel: "model-a", ActualModel: "model-a"},
		{RequestModel: "model-b", ActualModel: "model-b"},
		{RequestModel: "model-c", ActualModel: "model-c"},
	}
	stickyCandidate.modelAPIFormats = []string{"format-a", "format-b", "format-c"}
	stickyCandidate.APIFormat = "format-a"

	policy := &biz.RetryPolicy{
		Enabled:           true,
		MaxChannelRetries: 2,
		TraceStickyMode:   biz.TraceStickyPreferPreviousChannel,
	}

	selectSticky := func(provider *fakePreviousChannelProvider) *ChannelModelsCandidate {
		selector := WithTraceStickyLoadBalancedSelector(
			&staticChannelSelector{candidates: []*ChannelModelsCandidate{
				stickyTestCandidate(1, 0),
				stickyCandidate,
			}},
			NewLoadBalancer(nil, nil),
			policy,
			provider,
		)

		result, err := selector.Select(ctx, &llm.Request{Model: "rotation-model"})
		require.NoError(t, err)
		require.Equal(t, 2, result[0].Channel.ID)
		require.True(t, result[0].TraceSticky)
		return result[0]
	}

	t.Run("non-first previous model leads the sticky ring", func(t *testing.T) {
		// The first turn rotated to model-b (a nonzero offset); the sticky
		// turn must keep model-b instead of reverting to base-order model-a.
		pinned := selectSticky(&fakePreviousChannelProvider{
			traceChannelIDs: map[int]int{trace.ID: 2},
			traceModels:     map[int]string{trace.ID: "model-b"},
		})
		require.Equal(t, []string{"model-b", "model-c", "model-a"}, requestModelIDs(pinned))
		require.Equal(t, []string{"format-b", "format-c", "format-a"}, pinned.modelAPIFormats)
		require.Equal(t, "format-b", pinned.APIFormat)
	})

	t.Run("previous model missing from the ring keeps base order", func(t *testing.T) {
		pinned := selectSticky(&fakePreviousChannelProvider{
			traceChannelIDs: map[int]int{trace.ID: 2},
			traceModels:     map[int]string{trace.ID: "model-z"},
		})
		require.Equal(t, []string{"model-a", "model-b", "model-c"}, requestModelIDs(pinned))
		require.Equal(t, "format-a", pinned.APIFormat)
	})

	t.Run("thread source pins its previous model", func(t *testing.T) {
		pinned := selectSticky(&fakePreviousChannelProvider{
			threadChannelIDs: map[int]int{20: 2},
			threadModels:     map[int]string{20: "model-c"},
		})
		require.Equal(t, []string{"model-c", "model-a", "model-b"}, requestModelIDs(pinned))
		require.Equal(t, []string{"format-c", "format-a", "format-b"}, pinned.modelAPIFormats)
	})

	t.Run("pin does not mutate the shared candidate ring", func(t *testing.T) {
		selectSticky(&fakePreviousChannelProvider{
			traceChannelIDs: map[int]int{trace.ID: 2},
			traceModels:     map[int]string{trace.ID: "model-b"},
		})
		require.Equal(t, []string{"model-a", "model-b", "model-c"}, requestModelIDs(stickyCandidate))
	})
}

func TestResolveLoadBalancer_ReportsAppliedStrategy(t *testing.T) {
	adaptive := &LoadBalancer{}
	failover := &LoadBalancer{}
	balancers := map[string]*LoadBalancer{
		biz.LoadBalancerStrategyAdaptive: adaptive,
		biz.LoadBalancerStrategyFailover: failover,
	}

	lb, strategy := resolveLoadBalancer(balancers, biz.LoadBalancerStrategyFailover)
	require.Same(t, failover, lb)
	require.Equal(t, biz.LoadBalancerStrategyFailover, strategy)

	lb, strategy = resolveLoadBalancer(balancers, biz.LoadBalancerStrategyCircuitBreaker)
	require.Same(t, adaptive, lb)
	require.Equal(t, biz.LoadBalancerStrategyAdaptive, strategy)
}

func TestLoadBalancedSelector_FallbackUpdatesEffectiveStrategy(t *testing.T) {
	candidates := []*ChannelModelsCandidate{
		stickyTestCandidate(1, 0),
		stickyTestCandidate(2, 0),
	}
	for _, candidate := range candidates {
		candidate.ModelRoutingPolicy = &ModelRoutingPolicy{
			LoadBalancerStrategy: biz.LoadBalancerStrategyCircuitBreaker,
			TraceStickyMode:      objects.RoutingPolicyDefault,
		}
	}

	systemPolicy := &biz.RetryPolicy{
		Enabled:              true,
		MaxChannelRetries:    1,
		LoadBalancerStrategy: biz.LoadBalancerStrategyAdaptive,
		TraceStickyMode:      biz.TraceStickyDisabled,
	}
	effectivePolicy := EffectiveRoutingPolicy{}
	selector := WithRoutingPolicyLoadBalancedSelector(
		&staticChannelSelector{candidates: candidates},
		map[string]*LoadBalancer{
			biz.LoadBalancerStrategyAdaptive: NewLoadBalancer(nil, nil),
			// circuit-breaker intentionally missing to force fallback
		},
		systemPolicy,
		nil,
		nil,
		&effectivePolicy,
		nil,
	)

	_, err := selector.Select(context.Background(), &llm.Request{Model: "gpt-4"})
	require.NoError(t, err)
	require.Equal(t, biz.LoadBalancerStrategyAdaptive, effectivePolicy.LoadBalancerStrategy)
}

func TestLoadBalancedSelector_ModelDisablesStickyWhenProfileDefaults(t *testing.T) {
	trace := &ent.Trace{ID: 10}
	ctx := contexts.WithTrace(context.Background(), trace)
	modelPolicy := &ModelRoutingPolicy{
		LoadBalancerStrategy: objects.RoutingPolicyDefault,
		TraceStickyMode:      string(biz.TraceStickyDisabled),
	}
	candidates := []*ChannelModelsCandidate{
		stickyTestCandidate(1, 0),
		stickyTestCandidate(2, 1),
	}
	for _, candidate := range candidates {
		candidate.ModelRoutingPolicy = modelPolicy
	}

	systemPolicy := &biz.RetryPolicy{
		Enabled:              true,
		MaxChannelRetries:    1,
		LoadBalancerStrategy: biz.LoadBalancerStrategyAdaptive,
		TraceStickyMode:      biz.TraceStickyPreferPreviousChannel,
	}
	apiKey := &ent.APIKey{Profiles: &objects.APIKeyProfiles{
		ActiveProfile: "default",
		Profiles: []objects.APIKeyProfile{{
			Name:                "default",
			LoadBalanceStrategy: lo.ToPtr(objects.RoutingPolicyDefault),
			TraceStickyMode:     lo.ToPtr(objects.RoutingPolicyDefault),
		}},
	}}
	effectivePolicy := EffectiveRoutingPolicy{}
	selector := WithRoutingPolicyLoadBalancedSelector(
		&staticChannelSelector{candidates: candidates},
		map[string]*LoadBalancer{
			biz.LoadBalancerStrategyAdaptive: NewLoadBalancer(nil, nil),
		},
		systemPolicy,
		&fakePreviousChannelProvider{traceChannelIDs: map[int]int{trace.ID: 2}},
		apiKey,
		&effectivePolicy,
		nil,
	)

	result, err := selector.Select(ctx, &llm.Request{Model: "gpt-4"})
	require.NoError(t, err)
	require.Equal(t, 1, result[0].Channel.ID)
	require.False(t, result[0].TraceSticky)
	require.Equal(t, biz.TraceStickyDisabled, effectivePolicy.TraceStickyMode)
}

func TestLoadBalancedSelector_EffectiveRoutingPolicyPriority(t *testing.T) {
	trace := &ent.Trace{ID: 10}
	ctx := contexts.WithTrace(context.Background(), trace)
	modelPolicy := &ModelRoutingPolicy{
		LoadBalancerStrategy: biz.LoadBalancerStrategyFailover,
		TraceStickyMode:      string(biz.TraceStickyDisabled),
	}
	candidates := []*ChannelModelsCandidate{
		stickyTestCandidate(1, 0),
		stickyTestCandidate(2, 0),
	}
	for _, candidate := range candidates {
		candidate.ModelRoutingPolicy = modelPolicy
	}

	systemPolicy := &biz.RetryPolicy{
		Enabled:              true,
		MaxChannelRetries:    1,
		LoadBalancerStrategy: biz.LoadBalancerStrategyAdaptive,
		TraceStickyMode:      biz.TraceStickyPreferPreviousChannel,
	}
	adaptiveTracker := &mockSelectionTracker{}
	failoverTracker := &mockSelectionTracker{}
	roundRobinTracker := &mockSelectionTracker{}
	profileLoadBalancer := biz.LoadBalancerStrategyRoundRobin
	profileTraceStickyMode := string(biz.TraceStickyPreferPreviousChannel)
	apiKey := &ent.APIKey{Profiles: &objects.APIKeyProfiles{
		ActiveProfile: "default",
		Profiles: []objects.APIKeyProfile{{
			Name:                "default",
			LoadBalanceStrategy: &profileLoadBalancer,
			TraceStickyMode:     &profileTraceStickyMode,
		}},
	}}
	effectivePolicy := EffectiveRoutingPolicy{}
	selector := WithRoutingPolicyLoadBalancedSelector(
		&staticChannelSelector{candidates: candidates},
		map[string]*LoadBalancer{
			biz.LoadBalancerStrategyAdaptive:   NewLoadBalancer(nil, adaptiveTracker),
			biz.LoadBalancerStrategyFailover:   NewLoadBalancer(nil, failoverTracker),
			biz.LoadBalancerStrategyRoundRobin: NewLoadBalancer(nil, roundRobinTracker),
		},
		systemPolicy,
		&fakePreviousChannelProvider{traceChannelIDs: map[int]int{trace.ID: 2}},
		apiKey,
		&effectivePolicy,
		nil,
	)

	result, err := selector.Select(ctx, &llm.Request{Model: "gpt-4"})
	require.NoError(t, err)
	require.Equal(t, 2, result[0].Channel.ID)
	require.True(t, result[0].TraceSticky)
	require.Equal(t, biz.LoadBalancerStrategyRoundRobin, effectivePolicy.LoadBalancerStrategy)
	require.Equal(t, biz.TraceStickyPreferPreviousChannel, effectivePolicy.TraceStickyMode)
	require.Equal(t, 1, roundRobinTracker.selections[2])
	require.Empty(t, adaptiveTracker.selections)
	require.Empty(t, failoverTracker.selections)
}
