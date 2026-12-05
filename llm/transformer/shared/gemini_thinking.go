// 职责: Resolve outbound Gemini thinking settings from model capabilities.
// 关联文件:
//   llm/transformer/gemini/outbound_convert.go
//   llm/transformer/gemini/openai/outbound.go
//   llm/transformer/antigravity/transformer.go
// 注意事项:
//   Only Gemini 2.5 text models use a token budget; never guess a budget for an unknown model.

package shared

import (
	"context"
	"log/slog"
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
	geminiLowHigh          = []string{"low", "high"}
	geminiLowToHigh        = []string{"low", "medium", "high"}
	geminiMinimalToHigh    = []string{"minimal", "low", "medium", "high"}
	geminiLowToXHigh       = []string{"low", "medium", "high", "xhigh"}
	geminiThinkingFamilies = []struct {
		name   string
		levels []string
	}{
		{"gemini-4-neon", geminiLowToXHigh},
		{"gemini-4-hydrogen", geminiLowToXHigh},
		{"gemini-4-carbon", geminiLowToHigh},
		{"gemini-4-argon", geminiLowToHigh},
		{"gemini-3.8-flash", geminiLowToHigh},
		{"gemini-3.1-pro", geminiLowToHigh},
		{"gemini-3-pro", geminiLowHigh},
		{"gemma-4", []string{"minimal", "high"}},
	}
)

func geminiModelID(model string) string {
	return strings.ToLower(model[strings.LastIndexByte(model, '/')+1:])
}

func geminiModelFamily(model, family string) bool {
	return model == family || strings.HasPrefix(model, family+"-")
}

func geminiThinkingCapabilityFor(model string) geminiThinkingCapability {
	if strings.HasPrefix(model, "gemini-2.5-") {
		for suffix := range strings.SplitSeq(strings.TrimPrefix(model, "gemini-2.5-"), "-") {
			switch suffix {
			case "image", "tts", "live":
				return geminiThinkingCapability{known: true}
			}
		}

		switch {
		case geminiModelFamily(model, "gemini-2.5-pro"):
			return geminiThinkingCapability{known: true, minBudget: 128, maxBudget: 32768}
		case geminiModelFamily(model, "gemini-2.5-flash-lite"):
			return geminiThinkingCapability{known: true, minBudget: 512, maxBudget: 24576, allowZero: true}
		case geminiModelFamily(model, "gemini-2.5-flash"):
			return geminiThinkingCapability{known: true, maxBudget: 24576, allowZero: true}
		default:
			return geminiThinkingCapability{known: true, minBudget: 128, maxBudget: 24576}
		}
	}

	for _, family := range geminiThinkingFamilies {
		if geminiModelFamily(model, family.name) {
			return geminiThinkingCapability{known: true, levels: family.levels}
		}
	}

	switch {
	case geminiModelFamily(model, "gemini-3"), strings.HasPrefix(model, "gemini-3."):
		if strings.Contains(model+"-", "-flash-") {
			return geminiThinkingCapability{known: true, levels: geminiMinimalToHigh}
		}

		return geminiThinkingCapability{known: true, levels: geminiLowHigh}
	case strings.HasPrefix(model, "gemini-4-"):
		return geminiThinkingCapability{known: true, levels: geminiLowHigh}
	case geminiModelFamily(model, "gemini-1"), strings.HasPrefix(model, "gemini-1."), geminiModelFamily(model, "gemini-2.0"):
		return geminiThinkingCapability{known: true}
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
		slog.WarnContext(ctx, "omitting Gemini thinking config for unknown reasoning effort", slog.String("model", model))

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
