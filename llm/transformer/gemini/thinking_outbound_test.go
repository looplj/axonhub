// 职责: Verify the thinking settings serialized by the Gemini outbound transformers.
// 关联文件:
//   llm/transformer/shared/gemini_thinking.go
//   llm/transformer/gemini/outbound.go
//   llm/transformer/gemini/openai/outbound.go
//   llm/transformer/antigravity/transformer.go
// 注意事项: These tests inspect request bodies without contacting any provider.

package gemini_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/oauth"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/antigravity"
	"github.com/looplj/axonhub/llm/transformer/gemini"
	geminioai "github.com/looplj/axonhub/llm/transformer/gemini/openai"
)

func TestThinkingAcrossGeminiOutboundPaths(t *testing.T) {
	rest, err := gemini.NewOutboundTransformerWithConfig(gemini.Config{
		BaseURL: "https://example.invalid", PlatformType: gemini.PlatformVertex,
	})
	require.NoError(t, err)
	compatible, err := geminioai.NewOutboundTransformer("https://example.invalid", "test-key")
	require.NoError(t, err)
	antigravityTransformer, err := antigravity.NewTransformer(
		antigravity.Config{BaseURL: "https://example.invalid", Project: "test-project"},
		antigravity.WithOAuthCredentials(&oauth.OAuthCredentials{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)}),
	)
	require.NoError(t, err)

	paths := []struct {
		name              string
		outbound          transformer.Outbound
		configPath        []string
		levelKey          string
		budgetKey         string
		includeKey        string
		usesOpenAIWrapper bool
	}{
		{"vertex", rest, []string{"generationConfig", "thinkingConfig"}, "thinkingLevel", "thinkingBudget", "includeThoughts", false},
		{"openai", compatible, []string{"extra_body", "google", "thinking_config"}, "thinking_level", "thinking_budget", "include_thoughts", true},
		{"antigravity", antigravityTransformer, []string{"request", "generationConfig", "thinkingConfig"}, "thinkingLevel", "thinkingBudget", "includeThoughts", false},
	}

	efforts := []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "unrecognized"}
	models := []struct {
		model        string
		levels       []string
		budgets      []int64
		legacyOpenAI bool
	}{
		{model: "gemini-2.5-pro", budgets: []int64{128, 1024, 1024, 8192, 24576, 32768, 32768}, legacyOpenAI: true},
		{model: "gemini-2.5-flash", budgets: []int64{0, 1024, 1024, 8192, 24576, 24576, 24576}, legacyOpenAI: true},
		{model: "gemini-2.5-flash-lite-preview", budgets: []int64{0, 1024, 1024, 8192, 24576, 24576, 24576}, legacyOpenAI: true},
		{model: "gemini-3-pro-preview", levels: []string{"low", "low", "low", "high", "high", "high", "high"}},
		{model: "gemini-3-flash-preview", levels: []string{"minimal", "minimal", "low", "medium", "high", "high", "high"}},
		{model: "gemini-3.1-flash-lite-preview", levels: []string{"minimal", "minimal", "low", "medium", "high", "high", "high"}},
		{model: "gemini-3.1-pro-preview", levels: []string{"low", "low", "low", "medium", "high", "high", "high"}},
		{model: "gemini-3.8-flash", levels: []string{"low", "low", "low", "medium", "high", "high", "high"}},
		{model: "gemini-4-carbon", levels: []string{"low", "low", "low", "medium", "high", "high", "high"}},
		{model: "gemini-4-argon", levels: []string{"low", "low", "low", "medium", "high", "high", "high"}},
		{model: "models/Gemini-4-Neon-Preview", levels: []string{"low", "low", "low", "medium", "high", "xhigh", "xhigh"}},
		{model: "gemini-4-hydrogen", levels: []string{"low", "low", "low", "medium", "high", "xhigh", "xhigh"}},
		{model: "gemma-4-31b-it", levels: []string{"minimal", "minimal", "minimal", "high", "high", "high", "high"}},
		{model: "gemini-1.5-pro"},
		{model: "gemini-2.0-flash"},
		{model: "gemini-2.5-flash-image"},
		{model: "gemini-2.5-flash-preview-tts"},
		{model: "gemini-2.5-flash-native-audio-live"},
		{model: "unknown-model"},
	}

	for _, path := range paths {
		t.Run(path.name, func(t *testing.T) {
			check := func(t *testing.T, input *llm.Request, wantLevel string, wantBudget *int64, wantSummary bool, wantOpenAIEffort string) {
				t.Helper()
				input.Messages = []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("Hello")}}}
				outbound, err := path.outbound.TransformRequest(t.Context(), input)
				require.NoError(t, err)

				var body map[string]any
				require.NoError(t, json.Unmarshal(outbound.Body, &body))
				if wantOpenAIEffort == "" {
					require.NotContains(t, body, "reasoning_effort")
				} else {
					require.Equal(t, wantOpenAIEffort, body["reasoning_effort"])
				}
				require.NotContains(t, body, "reasoning_budget")

				config := body
				for _, key := range path.configPath {
					config, _ = config[key].(map[string]any)
				}

				if wantLevel == "" && wantBudget == nil && !wantSummary {
					require.Nil(t, config)
					return
				}

				want := make(map[string]any)
				if wantSummary {
					want[path.includeKey] = true
				}
				if wantLevel != "" {
					want[path.levelKey] = wantLevel
				}
				if wantBudget != nil {
					want[path.budgetKey] = float64(*wantBudget)
				}
				// Exact equality also forbids an additional budget on level-based models
				// and forbids unsupported level enums such as none and max.
				require.Equal(t, want, config)
			}

			for _, model := range models {
				for i, effort := range efforts {
					t.Run(model.model+"/"+effort, func(t *testing.T) {
						input := &llm.Request{Model: model.model, ReasoningEffort: effort}
						switch {
						case path.usesOpenAIWrapper && model.legacyOpenAI && (effort == "low" || effort == "medium" || effort == "high"):
							check(t, input, "", nil, false, effort)
						case i < len(model.levels):
							check(t, input, model.levels[i], nil, true, "")
						case i < len(model.budgets):
							check(t, input, "", &model.budgets[i], true, "")
						default:
							check(t, input, "", nil, false, "")
						}
					})
				}
			}

			tests := []struct {
				name        string
				input       llm.Request
				wantLevel   string
				wantBudget  *int64
				wantSummary bool
			}{
				{"budget takes precedence over effort", llm.Request{Model: "gemini-4-carbon", ReasoningEffort: "none", ReasoningBudget: lo.ToPtr(int64(8192))}, "medium", nil, true},
				{"oversized budget stays level", llm.Request{Model: "gemini-4-neon", ReasoningBudget: lo.ToPtr(int64(50000))}, "xhigh", nil, true},
				{"zero budget maps to lowest level", llm.Request{Model: "gemini-3-flash", ReasoningBudget: lo.ToPtr(int64(0))}, "minimal", nil, true},
				{"dynamic level model budget is omitted", llm.Request{Model: "gemini-4-neon", ReasoningBudget: lo.ToPtr(int64(-1))}, "", nil, false},
				{"dynamic 2.5 budget is preserved", llm.Request{Model: "gemini-2.5-pro", ReasoningBudget: lo.ToPtr(int64(-1))}, "", lo.ToPtr(int64(-1)), true},
				{"in-range 2.5 budget is preserved", llm.Request{Model: "gemini-2.5-flash", ReasoningBudget: lo.ToPtr(int64(12345))}, "", lo.ToPtr(int64(12345)), true},
				{"2.5 pro budget is capped at model maximum", llm.Request{Model: "gemini-2.5-pro", ReasoningBudget: lo.ToPtr(int64(50000))}, "", lo.ToPtr(int64(32768)), true},
				{"2.5 flash-lite positive budget is clamped to model minimum", llm.Request{Model: "gemini-2.5-flash-lite", ReasoningBudget: lo.ToPtr(int64(1))}, "", lo.ToPtr(int64(512)), true},
				{"explicit level wins without enabling summaries", llm.Request{Model: "gemini-4-neon", ReasoningBudget: lo.ToPtr(int64(1024)), ExtraBody: json.RawMessage(`{"google":{"thinking_config":{"thinking_level":"MAX","thinking_budget":8192}}}`)}, "xhigh", nil, false},
				{"explicit numeric budget also converts to level", llm.Request{Model: "gemini-4-carbon", ExtraBody: json.RawMessage(`{"google":{"thinking_config":{"thinking_budget":8192,"include_thoughts":true}}}`)}, "medium", nil, true},
				{"explicit unknown effort is omitted", llm.Request{Model: "gemini-4-carbon", ExtraBody: json.RawMessage(`{"google":{"thinking_config":{"thinking_level":"other","include_thoughts":true}}}`)}, "", nil, false},
				{"explicit summaries only", llm.Request{Model: "gemini-4-carbon", ExtraBody: json.RawMessage(`{"google":{"thinking_config":{"include_thoughts":true}}}`)}, "", nil, true},
			}
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					check(t, &tc.input, tc.wantLevel, tc.wantBudget, tc.wantSummary, "")
				})
			}

			t.Run("Antigravity alone defaults to low without an explicit request", func(t *testing.T) {
				if path.name == "antigravity" {
					check(t, &llm.Request{Model: "antigravity-gemini-4-carbon"}, "low", nil, true, "")
				} else {
					check(t, &llm.Request{Model: "gemini-4-carbon"}, "", nil, false, "")
				}
			})
		})
	}
}
