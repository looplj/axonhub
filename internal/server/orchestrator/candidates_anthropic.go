package orchestrator

import (
	"context"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
)

// AnthropicNativeToolsSelector is a decorator that prioritizes candidates supporting Anthropic native tools.
// When a request contains Anthropic native tools (web_search -> web_search_20250305),
// this selector filters out candidates whose channels don't support these tools (e.g., moonshot_anthropic).
// If no compatible candidates are found, it falls back to all candidates (allowing downstream fallback logic).
type AnthropicNativeToolsSelector struct {
	wrapped CandidateSelector
}

// WithAnthropicNativeToolsSelector creates a selector that prioritizes Anthropic native tool compatible candidates.
func WithAnthropicNativeToolsSelector(wrapped CandidateSelector) *AnthropicNativeToolsSelector {
	return &AnthropicNativeToolsSelector{
		wrapped: wrapped,
	}
}

func (s *AnthropicNativeToolsSelector) Select(ctx context.Context, req *llm.Request) ([]*ChannelModelsCandidate, error) {
	candidates, err := s.wrapped.Select(ctx, req)
	if err != nil {
		return nil, err
	}

	// The Anthropic native tools filter are applied only when the API format is Anthropic message.
	if req.APIFormat != llm.APIFormatAnthropicMessage {
		return candidates, nil
	}

	// If request doesn't contain Anthropic native tools, return all candidates
	if !anthropic.ContainsAnthropicNativeTools(req.Tools) {
		return candidates, nil
	}

	// Narrow each candidate's retry model list to models whose actual outbound
	// format is anthropic/messages so the first retry attempt never silently drops
	// native tools on an OpenAI Chat override. Keep originals untouched for fallback.
	compatible := make([]*ChannelModelsCandidate, 0, len(candidates))
	for _, c := range candidates {
		if narrowed, ok := narrowCandidateForAnthropicNativeTools(ctx, c, req); ok {
			compatible = append(compatible, narrowed)
		}
	}

	if len(compatible) > 0 {
		if log.DebugEnabled(ctx) {
			log.Debug(ctx, "Filtered candidates for Anthropic native tools",
				log.Int("total_candidates", len(candidates)),
				log.Int("compatible_candidates", len(compatible)))
		}

		return compatible, nil
	}

	// No compatible candidates, return all (let downstream handle fallback)
	if log.DebugEnabled(ctx) {
		log.Debug(ctx, "No candidates support Anthropic native tools, falling back to all",
			log.Int("total_candidates", len(candidates)))
	}

	return candidates, nil
}

func narrowCandidateForAnthropicNativeTools(
	ctx context.Context,
	c *ChannelModelsCandidate,
	req *llm.Request,
) (*ChannelModelsCandidate, bool) {
	if c == nil || c.Channel == nil || c.Channel.Channel == nil ||
		!c.Channel.Type.SupportsAnthropicNativeTools() || c.Channel.RealtimeOnly() {
		return nil, false
	}

	anthropicFormat := llm.APIFormatAnthropicMessage.String()
	evalReq := req
	if evalReq.RequestType == "" {
		reqCopy := *evalReq
		reqCopy.RequestType = llm.RequestTypeChat
		evalReq = &reqCopy
	}

	if len(c.Models) > 0 {
		hasPrecomputed := len(c.modelAPIFormats) == len(c.Models)
		var baseEndpoints []objects.ChannelEndpoint
		if !hasPrecomputed {
			baseEndpoints = c.Channel.ResolveEndpoints()
		}

		keptModels := make([]biz.ChannelModelEntry, 0, len(c.Models))
		keptFormats := make([]string, 0, len(c.Models))
		for i, entry := range c.Models {
			var format string
			if hasPrecomputed {
				format = c.modelAPIFormats[i]
			} else if len(baseEndpoints) == 0 {
				format = anthropicFormat
			} else {
				endpoints, forced := applyForcedAPIFormatsForRequest(
					ctx, c.Channel, []biz.ChannelModelEntry{entry}, evalReq.Model, evalReq.RequestType, baseEndpoints,
				)
				format = selectEndpointAPIFormat(ctx, c.Channel, endpoints, evalReq, forced)
			}
			if format == anthropicFormat {
				keptModels = append(keptModels, entry)
				keptFormats = append(keptFormats, format)
			}
		}

		if len(keptModels) == 0 {
			return nil, false
		}
		if len(keptModels) == len(c.Models) && hasPrecomputed && c.APIFormat == anthropicFormat {
			return c, true
		}

		clone := *c
		clone.Models = keptModels
		clone.modelAPIFormats = keptFormats
		clone.APIFormat = keptFormats[0]
		return &clone, true
	}

	if c.APIFormat != "" {
		return c, c.APIFormat == anthropicFormat
	}

	resolved := c.Channel.ResolveEndpoints()
	if len(resolved) == 0 {
		return c, true
	}
	filtered, forced := applyForcedAPIFormatsForRequest(ctx, c.Channel, nil, evalReq.Model, evalReq.RequestType, resolved)
	return c, selectEndpointAPIFormat(ctx, c.Channel, filtered, evalReq, forced) == anthropicFormat
}
