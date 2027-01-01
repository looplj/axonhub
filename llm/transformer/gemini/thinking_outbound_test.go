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
	"github.com/looplj/axonhub/llm/httpclient"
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
		{model: "gemini-3.1-flash-lite-image", levels: []string{"minimal", "minimal", "minimal", "high", "high", "high", "high"}},
		{model: "gemini-3-pro-image", levels: []string{"low", "low", "low", "high", "high", "high", "high"}},
		{model: "gemini-3-pro-image-preview", levels: []string{"low", "low", "low", "high", "high", "high", "high"}},
		{model: "gemini-1.5-pro"},
		{model: "gemini-2.0-flash"},
		{model: "gemini-2.5-flash-image"},
		{model: "gemini-2.5-flash-preview-tts"},
		{model: "gemini-2.5-flash-native-audio-live"},
		{model: "gemini-3.8-flash-tts"},
		{model: "gemini-3.1-flash-tts-preview"},
		{model: "gemini-3.1-pro-preview-customtools", levels: []string{"low", "low", "low", "medium", "high", "high", "high"}},
		{model: "gemma-4-26b-a4b-it", levels: []string{"minimal", "minimal", "minimal", "high", "high", "high", "high"}},
		// Unlisted variants of a known generation are not guessed from the generation alone.
		{model: "gemini-2.5-unknown"},
		{model: "gemini-4-unknown"},
		{model: "gemini-3.8-flash-image"},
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
				{"summaries-only extra_body keeps the unified budget", llm.Request{Model: "gemini-4-carbon", ReasoningBudget: lo.ToPtr(int64(8192)), ExtraBody: json.RawMessage(`{"google":{"thinking_config":{"include_thoughts":true}}}`)}, "medium", nil, true},
				{"summaries-only extra_body keeps the unified effort", llm.Request{Model: "gemini-4-carbon", ReasoningEffort: "high", ExtraBody: json.RawMessage(`{"google":{"thinking_config":{"include_thoughts":true}}}`)}, "high", nil, true},
				{"summaries-only extra_body keeps a 2.5 budget", llm.Request{Model: "gemini-2.5-flash", ReasoningBudget: lo.ToPtr(int64(12345)), ExtraBody: json.RawMessage(`{"google":{"thinking_config":{"include_thoughts":true}}}`)}, "", lo.ToPtr(int64(12345)), true},
				{"explicit extra_body budget overrides the unified budget", llm.Request{Model: "gemini-2.5-flash", ReasoningBudget: lo.ToPtr(int64(12345)), ExtraBody: json.RawMessage(`{"google":{"thinking_config":{"thinking_budget":2048,"include_thoughts":true}}}`)}, "", lo.ToPtr(int64(2048)), true},
			}
			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					check(t, &tc.input, tc.wantLevel, tc.wantBudget, tc.wantSummary, "")
				})
			}

			t.Run("native summaries-only request does not gain an effort", func(t *testing.T) {
				inbound, err := gemini.NewInboundTransformer().TransformRequest(t.Context(), &httpclient.Request{
					Path: "/v1beta/models/gemini-4-carbon:generateContent",
					Body: []byte(`{"contents":[{"role":"user","parts":[{"text":"Hello"}]}],"generationConfig":{"thinkingConfig":{"includeThoughts":true}}}`),
				})
				require.NoError(t, err)
				require.Empty(t, inbound.ReasoningEffort)
				require.Nil(t, inbound.ReasoningBudget)
				check(t, inbound, "", nil, true, "")
			})

			t.Run("Antigravity alone defaults Gemini 3 to low without an explicit request", func(t *testing.T) {
				if path.name == "antigravity" {
					check(t, &llm.Request{Model: "antigravity-gemini-3-flash"}, "low", nil, true, "")
				} else {
					check(t, &llm.Request{Model: "gemini-3-flash"}, "", nil, false, "")
				}
				check(t, &llm.Request{Model: "gemini-4-carbon"}, "", nil, false, "")
				check(t, &llm.Request{Model: "gemma-4-31b-it"}, "", nil, false, "")
			})
		})
	}
}

func TestAntigravityThinkingEnvelope(t *testing.T) {
	outbound, err := antigravity.NewTransformer(
		antigravity.Config{BaseURL: "https://example.invalid", Project: "test-project"},
		antigravity.WithOAuthCredentials(&oauth.OAuthCredentials{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)}),
	)
	require.NoError(t, err)

	tests := []struct {
		name      string
		input     llm.Request
		wantModel string
		want      map[string]any
	}{
		{
			name:      "Claude thinking model keeps an explicit budget",
			input:     llm.Request{Model: "claude-sonnet-4-5-thinking", ReasoningEffort: "medium", ReasoningBudget: lo.ToPtr(int64(8000))},
			wantModel: "claude-sonnet-4-5-thinking",
			want:      map[string]any{"includeThoughts": true, "thinkingBudget": float64(8000)},
		},
		{
			name:      "Claude thinking model keeps an explicit extra_body budget",
			input:     llm.Request{Model: "antigravity-claude-opus-4-5-thinking", ExtraBody: json.RawMessage(`{"google":{"thinking_config":{"thinking_budget":40000}}}`)},
			wantModel: "claude-opus-4-5-thinking",
			want:      map[string]any{"thinkingBudget": float64(40000)},
		},
		{
			name:      "Claude effort without a budget is not guessed",
			input:     llm.Request{Model: "claude-sonnet-4-5-thinking", ReasoningEffort: "high"},
			wantModel: "claude-sonnet-4-5-thinking",
		},
		{
			name:      "3 Pro tier follows the fitted level",
			input:     llm.Request{Model: "gemini-3-pro", ReasoningEffort: "medium"},
			wantModel: "gemini-3-pro-high",
			want:      map[string]any{"includeThoughts": true, "thinkingLevel": "high"},
		},
		{
			name:      "3 Pro tier follows a fitted budget",
			input:     llm.Request{Model: "gemini-3-pro-preview", ReasoningBudget: lo.ToPtr(int64(50000))},
			wantModel: "gemini-3-pro-preview-high",
			want:      map[string]any{"includeThoughts": true, "thinkingLevel": "high"},
		},
		{
			name:      "3 Pro defaults to the low tier",
			input:     llm.Request{Model: "gemini-3-pro"},
			wantModel: "gemini-3-pro-low",
			want:      map[string]any{"includeThoughts": true, "thinkingLevel": "low"},
		},
		{
			name:      "3 Pro summaries only keeps the default tier",
			input:     llm.Request{Model: "gemini-3-pro", ExtraBody: json.RawMessage(`{"google":{"thinking_config":{"include_thoughts":true}}}`)},
			wantModel: "gemini-3-pro-low",
			want:      map[string]any{"includeThoughts": true},
		},
		{
			name:      "3 Pro image keeps the default tier",
			input:     llm.Request{Model: "gemini-3-pro-image", ReasoningEffort: "high"},
			wantModel: "gemini-3-pro-image-low",
			want:      map[string]any{"includeThoughts": true, "thinkingLevel": "high"},
		},
		{
			name:      "explicit tier wins over effort",
			input:     llm.Request{Model: "gemini-3-pro-high", ReasoningEffort: "low"},
			wantModel: "gemini-3-pro-high",
			want:      map[string]any{"includeThoughts": true, "thinkingLevel": "high"},
		},
		{
			name:      "explicit tier wins over an extra_body level but keeps the summary choice",
			input:     llm.Request{Model: "gemini-3-pro-low", ExtraBody: json.RawMessage(`{"google":{"thinking_config":{"thinking_level":"high"}}}`)},
			wantModel: "gemini-3-pro-low",
			want:      map[string]any{"thinkingLevel": "low"},
		},
		{
			name:      "legacy Flash tier is honored",
			input:     llm.Request{Model: "gemini-3-flash-medium", ReasoningBudget: lo.ToPtr(int64(1024))},
			wantModel: "gemini-3-flash-medium",
			want:      map[string]any{"includeThoughts": true, "thinkingLevel": "medium"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.input.Messages = []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("Hello")}}}
			req, err := outbound.TransformRequest(t.Context(), &tc.input)
			require.NoError(t, err)

			var envelope struct {
				Model   string `json:"model"`
				Request struct {
					GenerationConfig map[string]any `json:"generationConfig"`
				} `json:"request"`
			}
			require.NoError(t, json.Unmarshal(req.Body, &envelope))
			require.Equal(t, tc.wantModel, envelope.Model)

			config, _ := envelope.Request.GenerationConfig["thinkingConfig"].(map[string]any)
			if tc.want == nil {
				require.Nil(t, config)
			} else {
				require.Equal(t, tc.want, config)
			}
		})
	}
}
