package orchestrator

import (
	"context"

	"github.com/samber/lo"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/llm"
)

// GoogleNativeToolsSelector is a decorator that prioritizes candidates supporting Google native tools.
// When a request contains Google native tools (google_search, google_url_context, google_code_execution),
// this selector filters out candidates whose channels don't support these tools (e.g., gemini_openai).
// If no compatible candidates are found, it falls back to all candidates (allowing downstream fallback logic).
type GoogleNativeToolsSelector struct {
	wrapped CandidateSelector
}

// WithGoogleNativeToolsSelector creates a selector that prioritizes Google native tool compatible candidates.
func WithGoogleNativeToolsSelector(wrapped CandidateSelector) *GoogleNativeToolsSelector {
	return &GoogleNativeToolsSelector{
		wrapped: wrapped,
	}
}

func (s *GoogleNativeToolsSelector) Select(ctx context.Context, req *llm.Request) ([]*ChannelModelsCandidate, error) {
	candidates, err := s.wrapped.Select(ctx, req)
	if err != nil {
		return nil, err
	}

	// If request doesn't contain Google native tools, return all candidates
	if !containsGoogleNativeToolsRequest(req) {
		return candidates, nil
	}

	// Filter: keep only candidates whose channels support Google native tools
	compatible := lo.Filter(candidates, func(c *ChannelModelsCandidate, _ int) bool {
		return c.Channel.Type.SupportsGoogleNativeTools()
	})

	if len(compatible) > 0 {
		if log.DebugEnabled(ctx) {
			log.Debug(ctx, "Filtered candidates for Google native tools",
				log.Int("total_candidates", len(candidates)),
				log.Int("compatible_candidates", len(compatible)))
		}

		return compatible, nil
	}

	// No compatible candidates, return all (let downstream handle fallback)
	log.Warn(ctx, "No candidates support Google native tools, falling back to all",
		log.Int("total_candidates", len(candidates)))

	return candidates, nil
}

func containsGoogleNativeToolsRequest(req *llm.Request) bool {
	if len(req.Tools) > 0 {
		return llm.ContainsGoogleNativeTools(req.Tools)
	}
	if req.RawRequest == nil || len(req.RawRequest.Body) == 0 {
		return false
	}

	found := false
	gjson.GetBytes(req.RawRequest.Body, "tools").ForEach(func(_, tool gjson.Result) bool {
		for _, key := range []string{
			"googleSearch", "google_search",
			"googleSearchRetrieval", "google_search_retrieval",
			"urlContext", "url_context",
			"codeExecution", "code_execution",
		} {
			if tool.Get(key).Exists() {
				found = true
				return false
			}
		}
		return true
	})

	return found
}
