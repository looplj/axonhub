// 职责: Resolve outbound Gemini thinking settings from model capabilities.
// 关联文件:
//   llm/transformer/gemini/outbound_convert.go
//   llm/transformer/gemini/openai/outbound.go
//   llm/transformer/antigravity/transformer.go
// 注意事项:
//   Only Gemini 2.5 text models use a token budget; never guess a budget for an unknown model.
//   Match listed models exactly (plus release tokens); do not infer a variant's capability from its generation.

package shared

import (
	"context"
	"log/slog"
	"regexp"
	"slices"
	"strings"

	"github.com/samber/lo"
)

// GeminiThinkingInput is a unified request for thinking settings, before model-specific fitting.
type GeminiThinkingInput struct {
	Effort string
	Budget *int64
	// A non-nil value denotes an explicit thinking config, including a request for summaries only.
	IncludeThoughts *bool
}

// GeminiThinking is the fitted configuration. At most one of Level and Budget is set.
type GeminiThinking struct {
	Level           string
	Budget          *int64
	IncludeThoughts bool
}

type geminiThinkingCapability struct {
	levels    []string // Ordered from least to most thinking.
	minBudget int64
	maxBudget int64
	allowZero bool
	known     bool
}

var (
	geminiLowHigh       = []string{"low", "high"}
	geminiMinimalHigh   = []string{"minimal", "high"}
	geminiLowToHigh     = []string{"low", "medium", "high"}
	geminiMinimalToHigh = []string{"minimal", "low", "medium", "high"}
	geminiLowToXHigh    = []string{"low", "medium", "high", "xhigh"}
	geminiNoThinking    = geminiThinkingCapability{known: true}
	geminiReleaseToken  = regexp.MustCompile(`^(preview|latest|exp|it|customtools|\d+|[ae]?\d+b)$`)

	// Listed models only. Variants such as image, TTS or live models differ from
	// their text siblings, so they are separate entries rather than prefix matches.
	// A name matches exactly or followed by release tokens only.
	geminiThinkingModels = []struct {
		name       string
		capability geminiThinkingCapability
	}{
		{"gemini-2.5-pro", geminiThinkingCapability{known: true, minBudget: 128, maxBudget: 32768}},
		{"gemini-2.5-flash", geminiThinkingCapability{known: true, maxBudget: 24576, allowZero: true}},
		{"gemini-2.5-flash-lite", geminiThinkingCapability{known: true, minBudget: 512, maxBudget: 24576, allowZero: true}},
		{"gemini-3-pro", geminiThinkingCapability{known: true, levels: geminiLowHigh}},
		{"gemini-3-pro-image", geminiThinkingCapability{known: true, levels: geminiLowHigh}},
		{"gemini-3-flash", geminiThinkingCapability{known: true, levels: geminiMinimalToHigh}},
		{"gemini-3.1-pro", geminiThinkingCapability{known: true, levels: geminiLowToHigh}},
		{"gemini-3.1-flash-lite", geminiThinkingCapability{known: true, levels: geminiMinimalToHigh}},
		{"gemini-3.1-flash-image", geminiThinkingCapability{known: true, levels: geminiMinimalHigh}},
		{"gemini-3.1-flash-lite-image", geminiThinkingCapability{known: true, levels: geminiMinimalHigh}},
		{"gemini-3.1-flash-live", geminiThinkingCapability{known: true, levels: geminiMinimalToHigh}},
		{"gemini-3.5-flash", geminiThinkingCapability{known: true, levels: geminiMinimalToHigh}},
		{"gemini-3.5-flash-lite", geminiThinkingCapability{known: true, levels: geminiMinimalToHigh}},
		{"gemini-3.6-flash", geminiThinkingCapability{known: true, levels: geminiMinimalToHigh}},
		{"gemini-3.7-flash", geminiThinkingCapability{known: true, levels: geminiLowToHigh}},
		{"gemini-3.8-flash", geminiThinkingCapability{known: true, levels: geminiLowToHigh}},
		{"gemini-4-neon", geminiThinkingCapability{known: true, levels: geminiLowToXHigh}},
		{"gemini-4-hydrogen", geminiThinkingCapability{known: true, levels: geminiLowToXHigh}},
		{"gemini-4-carbon", geminiThinkingCapability{known: true, levels: geminiLowToHigh}},
		{"gemini-4-argon", geminiThinkingCapability{known: true, levels: geminiLowToHigh}},
		{"gemma-4", geminiThinkingCapability{known: true, levels: geminiMinimalHigh}},
	}
)

func geminiModelID(model string) string {
	return strings.ToLower(model[strings.LastIndexByte(model, '/')+1:])
}

// geminiReleaseSuffix reports whether a model suffix only names a release of the
// same model, such as "preview-09-2025", "001", "customtools" or Gemma's "26b-a4b-it".
func geminiReleaseSuffix(suffix string) bool {
	for token := range strings.SplitSeq(suffix, "-") {
		if !geminiReleaseToken.MatchString(token) {
			return false
		}
	}

	return true
}

func geminiThinkingCapabilityFor(model string) geminiThinkingCapability {
	for _, entry := range geminiThinkingModels {
		if model == entry.name || (strings.HasPrefix(model, entry.name+"-") && geminiReleaseSuffix(model[len(entry.name)+1:])) {
			return entry.capability
		}
	}

	tokens := strings.Split(model, "-")
	switch {
	case !strings.HasPrefix(model, "gemini-"):
		return geminiThinkingCapability{}
	case slices.Contains(tokens, "tts"), slices.Contains(tokens, "embedding"):
		return geminiNoThinking
	case strings.HasPrefix(model, "gemini-2.5-") && (slices.Contains(tokens, "image") || slices.Contains(tokens, "live") || slices.Contains(tokens, "audio")):
		return geminiNoThinking
	case tokens[1] == "1" || strings.HasPrefix(tokens[1], "1.") || tokens[1] == "2.0":
		return geminiNoThinking
	default:
		return geminiThinkingCapability{}
	}
}

// GeminiUsesThinkingLevel reports whether a model uses the level dialect.
func GeminiUsesThinkingLevel(model string) bool {
	return len(geminiThinkingCapabilityFor(geminiModelID(model)).levels) > 0
}

// ResolveGeminiThinking selects the model's dialect and fits the request to its capabilities.
// When supplied, a numeric budget takes precedence over effort.
func ResolveGeminiThinking(ctx context.Context, model string, input GeminiThinkingInput, overrides map[string]int64) *GeminiThinking {
	if input.Effort == "" && input.Budget == nil && input.IncludeThoughts == nil {
		return nil
	}

	model = geminiModelID(model)
	capability := geminiThinkingCapabilityFor(model)
	if len(capability.levels) == 0 && capability.maxBudget == 0 {
		if !capability.known {
			slog.WarnContext(ctx, "omitting Gemini thinking config for unknown model", slog.String("model", model))
		}

		return nil
	}

	result := &GeminiThinking{IncludeThoughts: input.IncludeThoughts == nil || *input.IncludeThoughts}
	if input.Budget != nil {
		budget := *input.Budget
		if capability.maxBudget > 0 {
			result.Budget = lo.ToPtr(capability.fitBudget(budget))
			return result
		}

		// -1 means dynamic thinking for budget models. With no level equivalent,
		// leave the provider's default alone but retain explicit summary controls.
		if budget == -1 {
			if input.IncludeThoughts == nil {
				return nil
			}

			return result
		}

		result.Level = capability.fitLevel(geminiLevelEffortForBudget(budget))

		return result
	}

	if input.Effort == "" {
		return result
	}

	effort := strings.ToLower(input.Effort)
	switch effort {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		if capability.maxBudget > 0 {
			result.Budget = lo.ToPtr(capability.budgetForEffort(effort, overrides))
		} else {
			result.Level = capability.fitLevel(effort)
		}

		return result
	default:
		slog.WarnContext(ctx, "omitting Gemini thinking config for unknown reasoning effort",
			slog.String("model", model), slog.String("effort", effort[:min(len(effort), 32)]))

		return nil
	}
}

func (c geminiThinkingCapability) fitBudget(budget int64) int64 {
	if budget == -1 || (budget == 0 && c.allowZero) {
		return budget
	}

	return min(max(budget, c.minBudget), c.maxBudget)
}

func (c geminiThinkingCapability) budgetForEffort(effort string, overrides map[string]int64) int64 {
	switch effort {
	case "none":
		return c.fitBudget(0)
	case "xhigh", "max":
		return c.maxBudget
	}

	if budget, ok := overrides[effort]; ok {
		return c.fitBudget(budget)
	}

	switch effort {
	case "minimal", "low":
		return c.fitBudget(1024)
	case "medium":
		return c.fitBudget(8192)
	default: // high
		return c.fitBudget(24576)
	}
}

func geminiLevelEffortForBudget(budget int64) string {
	switch {
	case budget <= 0:
		return "none"
	case budget <= 1024:
		return "low"
	case budget <= 8192:
		return "medium"
	case budget <= 24576:
		return "high"
	default:
		return "xhigh"
	}
}

func (c geminiThinkingCapability) fitLevel(effort string) string {
	if slices.Contains(c.levels, effort) {
		return effort
	}

	switch effort {
	case "none", "minimal", "low":
		return c.levels[0]
	default: // Unsupported medium, xhigh, or the max alias.
		return c.levels[len(c.levels)-1]
	}
}
