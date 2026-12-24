package orchestrator

import (
	"context"

	"strings"

	"github.com/samber/lo"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/log"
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
	if !containsAnthropicNativeToolsRequest(req) {
		return candidates, nil
	}

	// Filter: keep only candidates whose channels support Anthropic native tools
	compatible := lo.Filter(candidates, func(c *ChannelModelsCandidate, _ int) bool {
		return c.Channel.Type.SupportsAnthropicNativeTools()
	})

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

func containsAnthropicNativeToolsRequest(req *llm.Request) bool {
	if len(req.Tools) > 0 {
		return anthropic.ContainsAnthropicNativeTools(req.Tools)
	}
	if req.RawRequest == nil || len(req.RawRequest.Body) == 0 {
		return false
	}

	found := false
	gjson.GetBytes(req.RawRequest.Body, "tools").ForEach(func(_, tool gjson.Result) bool {
		toolType := tool.Get("type").String()
		if toolType == llm.ToolTypeWebSearch || strings.HasPrefix(toolType, "web_search_") {
			found = true
			return false
		}
		return true
	})

	return found
}
