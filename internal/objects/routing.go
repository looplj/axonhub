package objects

import (
	"encoding/json"
	"fmt"
)

const (
	RoutingPolicyDefault = "default"

	LoadBalancerStrategyAdaptive       = "adaptive"
	LoadBalancerStrategyFailover       = "failover"
	LoadBalancerStrategyCircuitBreaker = "circuit-breaker"
	LoadBalancerStrategyRoundRobin     = "round-robin"

	TraceStickyModeDisabled              = "disabled"
	TraceStickyModePreferPreviousChannel = "prefer_previous_channel"

	// ModelSelectionFirst 是默认行为:同一渠道的多个兄弟模型恒用解析出的第一个。
	ModelSelectionFirst = "first"
	// ModelSelectionRoundRobin 让每次实际发起的尝试从兄弟模型环的下一个位置开始。
	ModelSelectionRoundRobin = "round_robin"
)

func NormalizeRoutingPolicyValue(value string) string {
	switch value {
	case "", "system_default":
		return RoutingPolicyDefault
	default:
		return value
	}
}

func IsValidLoadBalancerStrategy(value string) bool {
	switch NormalizeRoutingPolicyValue(value) {
	case RoutingPolicyDefault,
		LoadBalancerStrategyAdaptive,
		LoadBalancerStrategyFailover,
		LoadBalancerStrategyCircuitBreaker,
		LoadBalancerStrategyRoundRobin:
		return true
	default:
		return false
	}
}

func IsValidTraceStickyMode(value string) bool {
	switch NormalizeRoutingPolicyValue(value) {
	case RoutingPolicyDefault,
		TraceStickyModeDisabled,
		TraceStickyModePreferPreviousChannel:
		return true
	default:
		return false
	}
}

// NormalizeModelSelectionStrategy maps empty and inheritance placeholders to
// the first strategy, which is the historical behavior.
func NormalizeModelSelectionStrategy(value string) string {
	switch value {
	case "", "system_default", RoutingPolicyDefault:
		return ModelSelectionFirst
	default:
		return value
	}
}

func IsValidModelSelectionStrategy(value string) bool {
	switch NormalizeModelSelectionStrategy(value) {
	case ModelSelectionFirst, ModelSelectionRoundRobin:
		return true
	default:
		return false
	}
}

func (s *ModelSettings) NormalizeRoutingPolicy() {
	if s == nil {
		return
	}

	s.LoadBalancerStrategy = NormalizeRoutingPolicyValue(s.LoadBalancerStrategy)
	s.TraceStickyMode = NormalizeRoutingPolicyValue(s.TraceStickyMode)
	s.ModelSelectionStrategy = NormalizeModelSelectionStrategy(s.ModelSelectionStrategy)
}

func (s *ModelSettings) UnmarshalJSON(data []byte) error {
	type modelSettingsAlias ModelSettings

	settings := modelSettingsAlias{
		LoadBalancerStrategy:   RoutingPolicyDefault,
		TraceStickyMode:        RoutingPolicyDefault,
		ModelSelectionStrategy: ModelSelectionFirst,
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return fmt.Errorf("failed to unmarshal model settings: %w", err)
	}

	*s = ModelSettings(settings)
	s.NormalizeRoutingPolicy()

	return nil
}
