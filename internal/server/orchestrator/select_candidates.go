package orchestrator

import (
	"context"
	"fmt"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/pipeline"
)

type requestMaterializer func(context.Context, *llm.Request) (*llm.Request, error)

type requestMaterializerKey struct{}

func withRequestMaterializer(ctx context.Context, fn requestMaterializer) context.Context {
	return context.WithValue(ctx, requestMaterializerKey{}, fn)
}

func requestMaterializerFromContext(ctx context.Context) requestMaterializer {
	fn, _ := ctx.Value(requestMaterializerKey{}).(requestMaterializer)
	return fn
}

// selectCandidates creates a middleware that selects available channel model candidates for the model.
// This is the second step in the inbound pipeline, moved from outbound transformer.
// If no valid candidates are found, it returns ErrInvalidModel to fail fast.
func selectCandidates(inbound *PersistentInboundTransformer, quotaProvider ProviderQuotaStatusProvider) pipeline.Middleware {
	return pipeline.OnLlmRequest("select-candidates", func(ctx context.Context, llmRequest *llm.Request) (*llm.Request, error) {
		// Only select candidates once
		if len(inbound.state.ChannelModelsCandidates) > 0 {
			return llmRequest, nil
		}

		selector := inbound.state.CandidateSelector
		if _, explicitChannelDiagnostic := selector.(*SpecifiedChannelSelector); !explicitChannelDiagnostic {
			selector = WithRoutingPausedSelector(selector)
		}

		// Project-level profile filtering (upper boundary)
		if inbound.state.APIKey != nil {
			if project := inbound.state.APIKey.Edges.Project; project != nil {
				if projectProfile := project.GetActiveProfile(); projectProfile != nil {
					if len(projectProfile.ChannelIDs) > 0 {
						selector = WithSelectedChannelsSelector(selector, projectProfile.ChannelIDs)
					}

					if len(projectProfile.ChannelTags) > 0 {
						selector = WithChannelTagsFilterSelector(selector, projectProfile.ChannelTags, projectProfile.ChannelTagsMatchMode)
					}
				}
			}
		}

		// Key-level profile filtering (narrows further within project scope)
		if profile := inbound.state.APIKey.GetActiveProfile(); profile != nil {
			if len(profile.ChannelIDs) > 0 {
				selector = WithSelectedChannelsSelector(selector, profile.ChannelIDs)
			}

			if len(profile.ChannelTags) > 0 {
				selector = WithChannelTagsFilterSelector(selector, profile.ChannelTags, profile.ChannelTagsMatchMode)
			}
		}

		// Apply Google native tools filter (only for Gemini native API format)
		if llmRequest.APIFormat == llm.APIFormatGeminiContents {
			selector = WithGoogleNativeToolsSelector(selector)
		}

		// Apply Anthropic native tools filter (only for Anthropic message API format)
		if llmRequest.APIFormat == llm.APIFormatAnthropicMessage {
			selector = WithAnthropicNativeToolsSelector(selector)
		}

		selector = WithStreamPolicySelector(selector)

		settings := inbound.state.settings()
		gate := NewQuotaRoutingGate(quotaProvider, settings.QuotaRouting)

		if len(inbound.state.LoadBalancers) > 0 {
			selector = WithRoutingPolicyLoadBalancedSelector(
				selector,
				inbound.state.LoadBalancers,
				&settings.RetryPolicy,
				inbound.state.RequestService,
				inbound.state.APIKey,
				&inbound.state.RoutingPolicy,
				gate,
			)
		} else {
			selector = WithQuotaRoutingSelector(selector, gate)
		}

		ctx = withRequestMaterializer(ctx, inbound.EnsureMaterialized)
		candidates, err := selector.Select(ctx, llmRequest)
		if err != nil {
			return nil, err
		}

		if log.DebugEnabled(ctx) {
			log.Debug(ctx, "selected candidates",
				log.Int("candidate_count", len(candidates)),
				log.String("model", llmRequest.Model),
				log.String("load_balance_strategy", inbound.state.RoutingPolicy.LoadBalancerStrategy),
				log.String("trace_sticky_mode", string(inbound.state.RoutingPolicy.TraceStickyMode)),
				log.Any("candidates", lo.Map(candidates, func(candidate *ChannelModelsCandidate, _ int) map[string]any {
					return map[string]any{
						"channel_name": candidate.Channel.Name,
						"channel_id":   candidate.Channel.ID,
						"priority":     candidate.Priority,
						"models": lo.Map(candidate.Models, func(entry biz.ChannelModelEntry, _ int) map[string]any {
							return map[string]any{
								"request_model": entry.RequestModel,
								"actual_model":  entry.ActualModel,
								"source":        entry.Source,
							}
						}),
					}
				})),
			)
		}

		if len(candidates) == 0 {
			if gate.DroppedCount() > 0 {
				return nil, NewQuotaExhaustedError(llmRequest.Model)
			}
			return nil, fmt.Errorf("%w: %s", biz.ErrInvalidModel, llmRequest.Model)
		}

		// Store candidates directly (no need to extract channels)
		inbound.state.ChannelModelsCandidates = candidates

		return llmRequest, nil
	})
}
