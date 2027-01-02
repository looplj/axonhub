package anthropic

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func TestConvertToChatCompletionResponse_WithThinking(t *testing.T) {
	const (
		thinking  = "Chain-of-thought reasoning"
		signature = "EqQBCgIYAhIM1gbcDa9GJwZA2b3hGgxBdjrkzLoky3dl1pkiMOYds"
		answer    = "Here is the final answer."
	)

	anthropicResp := &Message{
		ID:   "msg_thinking",
		Type: "message",
		Role: "assistant",
		Content: []MessageContentBlock{
			{Type: "thinking", Thinking: lo.ToPtr(thinking), Signature: lo.ToPtr(signature)},
			{Type: "text", Text: lo.ToPtr(answer)},
		},
		Model: "claude-3-sonnet-20240229",
	}

	result := convertToLlmResponse(anthropicResp, PlatformDirect)

	require.NotNil(t, result)
	require.Len(t, result.Choices, 1)
	require.NotNil(t, result.Choices[0].Message.ReasoningContent)
	require.Equal(t, thinking, *result.Choices[0].Message.ReasoningContent)
	require.NotNil(t, result.Choices[0].Message.ReasoningSignature)
	require.Equal(t, *shared.EncodeAnthropicSignature(lo.ToPtr(signature)), *result.Choices[0].Message.ReasoningSignature)
	require.NotNil(t, result.Choices[0].Message.Content.Content)
	require.Equal(t, answer, *result.Choices[0].Message.Content.Content)
	require.Empty(t, result.Choices[0].Message.Content.MultipleContent)
}

func TestOutboundConvert_GeminiThoughtSignatureBecomesAnthropicRedactedThinking(t *testing.T) {
	geminiSig := shared.EncodeGeminiThoughtSignature(lo.ToPtr("signature_A"))
	chatReq := &llm.Request{
		Model:     "claude-sonnet-4-5-20250929",
		MaxTokens: lo.ToPtr(int64(16000)),
		Messages: []llm.Message{
			{
				Role: "assistant",
				Content: llm.MessageContent{
					Content: lo.ToPtr("hello"),
				},
			},
			{
				Role:                     "assistant",
				RedactedReasoningContent: geminiSig,
				Content: llm.MessageContent{
					Content: lo.ToPtr("Hi"),
				},
			},
			{
				Role: "user",
				Content: llm.MessageContent{
					Content: lo.ToPtr("Continue"),
				},
			},
		},
	}

	anthropicReq := convertToAnthropicRequest(chatReq)

	require.NotNil(t, anthropicReq)
	require.Len(t, anthropicReq.Messages, 3)

	assistantMsg := anthropicReq.Messages[1]
	require.Equal(t, "assistant", assistantMsg.Role)
	require.Nil(t, assistantMsg.Content.Content)
	require.Len(t, assistantMsg.Content.MultipleContent, 2)
	require.Equal(t, "redacted_thinking", assistantMsg.Content.MultipleContent[0].Type)
	require.Equal(t, *geminiSig, assistantMsg.Content.MultipleContent[0].Data)
	require.Equal(t, "text", assistantMsg.Content.MultipleContent[1].Type)
	require.NotNil(t, assistantMsg.Content.MultipleContent[1].Text)
	require.Equal(t, "Hi", *assistantMsg.Content.MultipleContent[1].Text)
}

func TestConvertToChatCompletionResponse_WithRedactedThinking(t *testing.T) {
	const (
		redactedData = "EmwKAhgBEgy3va3pzix/LafPsn4aDFIT2Xlxh0L5L8rLVyIwxtE3rAFBa8cr3qpPkNRj2YfWXGmKDxH4mPnZ5sQ7vB9URj2pLmN3kF8/dW5hR7xJ0aP1oLs9yTcMnKVf2wRpEGjH9XZaBt4UvDcPrQ..."
		answer       = "Based on my analysis..."
	)

	anthropicResp := &Message{
		ID:   "msg_redacted",
		Type: "message",
		Role: "assistant",
		Content: []MessageContentBlock{
			{Type: "redacted_thinking", Data: redactedData},
			{Type: "text", Text: lo.ToPtr(answer)},
		},
		Model: "claude-sonnet-4-5-20250929",
	}

	result := convertToLlmResponse(anthropicResp, PlatformDirect)

	require.NotNil(t, result)
	require.Len(t, result.Choices, 1)
	require.NotNil(t, result.Choices[0].Message.RedactedReasoningContent)
	require.Equal(t, redactedData, *result.Choices[0].Message.RedactedReasoningContent)
	require.Nil(t, result.Choices[0].Message.ReasoningContent)
	require.NotNil(t, result.Choices[0].Message.Content.Content)
	require.Equal(t, answer, *result.Choices[0].Message.Content.Content)
}

func TestConvertToChatCompletionResponse_WithThinkingAndRedactedThinking(t *testing.T) {
	const (
		thinking     = "Let me analyze this step by step..."
		signature    = "EqQAAABBBCCCDDDDEEEEFFFFGGGGHHHHIIIIJJJJKKKKLLLLMMMMNNNNOOOOPPPPQQQQRRRRSSSSTTTTUUUUVVVVWWWWXXXXYYYYZZZZaaaabbbbccccddddeeeeffffgggghhhhiiiijjjjkkkkllllmmmmnnnnooooppppqqqqrrrrssssttttuuuuvvvvwwwwxxxxyyyyzzzz0000111122223333444455556666777788889999"
		redactedData = "EmwKAhgBEgy3va3pzix/LafPsn4aDFIT2Xlxh0L5L8rLVyIwxtE3rAFBa8cr3qpPkNRj2YfWXGmKDxH4mPnZ5sQ7vB9URj2pLmN3kF8/dW5hR7xJ0aP1oLs9yTcMnKVf2wRpEGjH9XZaBt4UvDcPrQ..."
		textContent  = "Based on my analysis..."
	)

	anthropicResp := &Message{
		ID:   "msg_mixed",
		Type: "message",
		Role: "assistant",
		Content: []MessageContentBlock{
			{Type: "thinking", Thinking: lo.ToPtr(thinking), Signature: lo.ToPtr(signature)},
			{Type: "redacted_thinking", Data: redactedData},
			{Type: "text", Text: lo.ToPtr(textContent)},
		},
		Model: "claude-sonnet-4-5-20250929",
	}

	result := convertToLlmResponse(anthropicResp, PlatformDirect)

	require.NotNil(t, result)
	require.Len(t, result.Choices, 1)
	require.NotNil(t, result.Choices[0].Message.ReasoningContent)
	require.Equal(t, thinking, *result.Choices[0].Message.ReasoningContent)
	require.NotNil(t, result.Choices[0].Message.ReasoningSignature)
	require.Equal(t, *shared.EncodeAnthropicSignature(lo.ToPtr(signature)), *result.Choices[0].Message.ReasoningSignature)
	require.NotNil(t, result.Choices[0].Message.RedactedReasoningContent)
	require.Equal(t, redactedData, *result.Choices[0].Message.RedactedReasoningContent)
	require.NotNil(t, result.Choices[0].Message.Content.Content)
	require.Equal(t, textContent, *result.Choices[0].Message.Content.Content)
}

func TestReasoningEffortToThinking(t *testing.T) {
	// Legacy platforms have no output_config.effort support, so an effort level can
	// only be expressed via the budget table.
	legacyConfig := &Config{Type: PlatformDoubao}

	tests := []struct {
		name            string
		reasoningEffort string
		expectedType    string
		expectedBudget  int64
		config          *Config
	}{
		{
			name:            "low reasoning effort",
			reasoningEffort: "low",
			expectedType:    "enabled",
			expectedBudget:  5000,
			config:          legacyConfig,
		},
		{
			name:            "medium reasoning effort",
			reasoningEffort: "medium",
			expectedType:    "enabled",
			expectedBudget:  15000,
			config:          legacyConfig,
		},
		{
			name:            "high reasoning effort",
			reasoningEffort: "high",
			expectedType:    "enabled",
			expectedBudget:  30000,
			config:          legacyConfig,
		},
		{
			name:            "custom mapping",
			reasoningEffort: "high",
			expectedType:    "enabled",
			expectedBudget:  50000,
			config: &Config{
				Type: PlatformDoubao,
				ReasoningEffortToBudget: map[string]int64{
					"low":    3000,
					"medium": 10000,
					"high":   50000,
				},
			},
		},
		{
			name:            "unknown reasoning effort",
			reasoningEffort: "unknown",
			expectedType:    "enabled",
			expectedBudget:  15000,
			config:          legacyConfig,
		},
		{
			name:            "minimal reasoning effort falls back to low budget",
			reasoningEffort: "minimal",
			expectedType:    "enabled",
			expectedBudget:  5000,
			config:          legacyConfig,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chatReq := &llm.Request{
				Model:           "claude-3-sonnet-20240229",
				ReasoningEffort: tt.reasoningEffort,
			}

			anthropicReq := convertToAnthropicRequestWithConfig(chatReq, tt.config)

			if anthropicReq.Thinking == nil {
				t.Errorf("Expected Thinking to be non-nil")
				return
			}

			if anthropicReq.Thinking.Type != tt.expectedType {
				t.Errorf("Expected Thinking.Type to be %s, got %s", tt.expectedType, anthropicReq.Thinking.Type)
			}

			if anthropicReq.Thinking.BudgetTokens != tt.expectedBudget {
				t.Errorf("Expected Thinking.BudgetTokens to be %d, got %d", tt.expectedBudget, anthropicReq.Thinking.BudgetTokens)
			}
		})
	}
}

// TestReasoningEffortToOutputConfig verifies that converted requests with an explicit
// effort level use output_config.effort (+ adaptive thinking) on platforms that
// support it, instead of converting the level into a budget.
func TestReasoningEffortToOutputConfig(t *testing.T) {
	tests := []struct {
		name            string
		reasoningEffort string
		expectedEffort  string
	}{
		{name: "low", reasoningEffort: "low", expectedEffort: "low"},
		{name: "medium", reasoningEffort: "medium", expectedEffort: "medium"},
		{name: "high", reasoningEffort: "high", expectedEffort: "high"},
		{name: "xhigh passes through", reasoningEffort: "xhigh", expectedEffort: "xhigh"},
		{name: "max passes through", reasoningEffort: "max", expectedEffort: "max"},
		{name: "minimal normalizes to low", reasoningEffort: "minimal", expectedEffort: "low"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chatReq := &llm.Request{
				Model:           "claude-sonnet-4-5",
				ReasoningEffort: tt.reasoningEffort,
			}

			anthropicReq := convertToAnthropicRequestWithConfig(chatReq, nil)

			require.NotNil(t, anthropicReq.OutputConfig)
			require.Equal(t, tt.expectedEffort, anthropicReq.OutputConfig.Effort)
			require.NotNil(t, anthropicReq.Thinking)
			require.Equal(t, "adaptive", anthropicReq.Thinking.Type)
			require.Zero(t, anthropicReq.Thinking.BudgetTokens)
		})
	}
}

// TestNativeBudgetRoundTrip verifies that a native Messages client using the classic
// thinking.enabled + budget_tokens form round-trips its budget verbatim on an
// Anthropic outbound, even though the inbound transformer also derived an effort
// level — the explicit native expression wins over any level-to-budget conversion.
func TestNativeBudgetRoundTrip(t *testing.T) {
	chatReq := &llm.Request{
		Model:           "claude-sonnet-4-5",
		ReasoningEffort: "high", // derived from budget by the inbound transformer
		ReasoningBudget: lo.ToPtr(int64(42000)),
		TransformerMetadata: map[string]any{
			TransformerMetadataKeyThinkingType: "enabled",
		},
	}

	anthropicReq := convertToAnthropicRequestWithConfig(chatReq, nil)

	require.NotNil(t, anthropicReq.Thinking)
	require.Equal(t, "enabled", anthropicReq.Thinking.Type)
	require.Equal(t, int64(42000), anthropicReq.Thinking.BudgetTokens)
	require.Nil(t, anthropicReq.OutputConfig)
}

// TestEnabledWithoutBudget covers Z.AI/GLM-style clients that send thinking.type=enabled
// without budget_tokens: the Anthropic outbound must fill in the channel's medium budget.
func TestEnabledWithoutBudget(t *testing.T) {
	chatReq, err := NewInboundTransformer().TransformRequest(t.Context(), &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(`{"model":"glm-4.6","max_tokens":32000,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled"}}`),
	})
	require.NoError(t, err)

	anthropicReq := convertToAnthropicRequestWithConfig(chatReq, nil)
	require.NotNil(t, anthropicReq.Thinking)
	require.Equal(t, "enabled", anthropicReq.Thinking.Type)
	require.Equal(t, int64(15000), anthropicReq.Thinking.BudgetTokens)

	anthropicReq = convertToAnthropicRequestWithConfig(chatReq, &Config{
		ReasoningEffortToBudget: map[string]int64{"medium": 4096},
	})
	require.NotNil(t, anthropicReq.Thinking)
	require.Equal(t, int64(4096), anthropicReq.Thinking.BudgetTokens)
}

func TestNativeBudgetRoundTrip_DeepSeekUsesOutputConfig(t *testing.T) {
	chatReq := &llm.Request{
		Model:           "deepseek-chat",
		ReasoningEffort: "high", // derived from the native budget by inbound conversion
		ReasoningBudget: lo.ToPtr(int64(42000)),
		TransformerMetadata: map[string]any{
			TransformerMetadataKeyThinkingType: "enabled",
		},
	}

	anthropicReq := convertToAnthropicRequestWithConfig(chatReq, &Config{Type: PlatformDeepSeek})

	require.NotNil(t, anthropicReq.OutputConfig)
	require.Equal(t, "high", anthropicReq.OutputConfig.Effort)
	require.Nil(t, anthropicReq.Thinking)
}

// TestConvertedBudgetOnlyRequest verifies that a converted request without an effort
// level but with an explicit budget passes the budget through verbatim.
func TestConvertedBudgetOnlyRequest(t *testing.T) {
	chatReq := &llm.Request{
		Model:           "claude-sonnet-4-5",
		ReasoningBudget: lo.ToPtr(int64(12345)),
	}

	anthropicReq := convertToAnthropicRequestWithConfig(chatReq, nil)

	require.NotNil(t, anthropicReq.Thinking)
	require.Equal(t, "enabled", anthropicReq.Thinking.Type)
	require.Equal(t, int64(12345), anthropicReq.Thinking.BudgetTokens)
	require.Nil(t, anthropicReq.OutputConfig)
}

func TestNoReasoningEffort(t *testing.T) {
	chatReq := &llm.Request{
		Model: "claude-3-sonnet-20240229",
	}

	anthropicReq := convertToAnthropicRequestWithConfig(chatReq, nil)

	if anthropicReq.Thinking != nil {
		t.Errorf("Expected Thinking to be nil when ReasoningEffort is not set")
	}
}

func TestReasoningBudgetPriority(t *testing.T) {
	// Legacy platform: a budget is the only possible representation, so the explicit
	// ReasoningBudget must win over the effort→budget table.
	legacyConfig := &Config{Type: PlatformDoubao}

	tests := []struct {
		name            string
		reasoningEffort string
		reasoningBudget *int64
		config          *Config
		expectedBudget  int64
	}{
		{
			name:            "reasoning budget takes priority over config mapping",
			reasoningEffort: "medium",
			reasoningBudget: lo.ToPtr(int64(25000)),
			config: &Config{
				Type: PlatformDoubao,
				ReasoningEffortToBudget: map[string]int64{
					"medium": 15000,
				},
			},
			expectedBudget: 25000,
		},
		{
			name:            "reasoning budget takes priority over default mapping",
			reasoningEffort: "high",
			reasoningBudget: lo.ToPtr(int64(35000)),
			config:          legacyConfig,
			expectedBudget:  35000,
		},
		{
			name:            "fallback to config mapping when reasoning budget is nil",
			reasoningEffort: "low",
			reasoningBudget: nil,
			config: &Config{
				Type: PlatformDoubao,
				ReasoningEffortToBudget: map[string]int64{
					"low": 3000,
				},
			},
			expectedBudget: 3000,
		},
		{
			name:            "fallback to default mapping when reasoning budget is nil and no config",
			reasoningEffort: "medium",
			reasoningBudget: nil,
			config:          legacyConfig,
			expectedBudget:  15000,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chatReq := &llm.Request{
				Model:           "claude-3-sonnet-20240229",
				ReasoningEffort: tt.reasoningEffort,
				ReasoningBudget: tt.reasoningBudget,
			}

			anthropicReq := convertToAnthropicRequestWithConfig(chatReq, tt.config)

			if anthropicReq.Thinking == nil {
				t.Errorf("Expected Thinking to be non-nil")
				return
			}

			if anthropicReq.Thinking.Type != "enabled" {
				t.Errorf("Expected Thinking.Type to be enabled, got %s", anthropicReq.Thinking.Type)
			}

			if anthropicReq.Thinking.BudgetTokens != tt.expectedBudget {
				t.Errorf("Expected Thinking.BudgetTokens to be %d, got %d", tt.expectedBudget, anthropicReq.Thinking.BudgetTokens)
			}
		})
	}
}

func TestInboundTransformer_ThinkingTransform(t *testing.T) {
	tests := []struct {
		name           string
		anthropicReq   MessageRequest
		expectedEffort string
	}{
		{
			name: "thinking enabled with low budget",
			anthropicReq: MessageRequest{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: 4096,
				Messages: []MessageParam{
					{
						Role: "user",
						Content: MessageContent{
							Content: &[]string{"Hello"}[0],
						},
					},
				},
				Thinking: &Thinking{
					Type:         "enabled",
					BudgetTokens: 5000,
				},
			},
			expectedEffort: "low",
		},
		{
			name: "thinking enabled with medium budget",
			anthropicReq: MessageRequest{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: 4096,
				Messages: []MessageParam{
					{
						Role: "user",
						Content: MessageContent{
							Content: &[]string{"Hello"}[0],
						},
					},
				},
				Thinking: &Thinking{
					Type:         "enabled",
					BudgetTokens: 15000,
				},
			},
			expectedEffort: "medium",
		},
		{
			name: "thinking enabled with high budget",
			anthropicReq: MessageRequest{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: 4096,
				Messages: []MessageParam{
					{
						Role: "user",
						Content: MessageContent{
							Content: &[]string{"Hello"}[0],
						},
					},
				},
				Thinking: &Thinking{
					Type:         "enabled",
					BudgetTokens: 30000,
				},
			},
			expectedEffort: "high",
		},
		{
			name: "thinking disabled",
			anthropicReq: MessageRequest{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: 4096,
				Messages: []MessageParam{
					{
						Role: "user",
						Content: MessageContent{
							Content: &[]string{"Hello"}[0],
						},
					},
				},
				Thinking: &Thinking{
					Type: "disabled",
				},
			},
			expectedEffort: "none",
		},
		{
			name: "no thinking configuration",
			anthropicReq: MessageRequest{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: 4096,
				Messages: []MessageParam{
					{
						Role: "user",
						Content: MessageContent{
							Content: &[]string{"Hello"}[0],
						},
					},
				},
			},
			expectedEffort: "",
		},
		{
			name: "thinking enabled with custom budget (low range)",
			anthropicReq: MessageRequest{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: 4096,
				Messages: []MessageParam{
					{
						Role: "user",
						Content: MessageContent{
							Content: &[]string{"Hello"}[0],
						},
					},
				},
				Thinking: &Thinking{
					Type:         "enabled",
					BudgetTokens: 3000,
				},
			},
			expectedEffort: "low",
		},
		{
			name: "thinking enabled with custom budget (high range)",
			anthropicReq: MessageRequest{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: 4096,
				Messages: []MessageParam{
					{
						Role: "user",
						Content: MessageContent{
							Content: &[]string{"Hello"}[0],
						},
					},
				},
				Thinking: &Thinking{
					Type:         "enabled",
					BudgetTokens: 20000,
				},
			},
			expectedEffort: "high",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create HTTP request
			body, err := json.Marshal(tt.anthropicReq)
			if err != nil {
				t.Fatalf("Failed to marshal anthropic request: %v", err)
			}

			httpReq := &httpclient.Request{
				Method: http.MethodPost,
				URL:    "https://api.anthropic.com/v1/messages",
				Headers: http.Header{
					"Content-Type": []string{"application/json"},
				},
				Body: body,
			}

			// Transform request
			transformer := NewInboundTransformer()

			chatReq, err := transformer.TransformRequest(context.Background(), httpReq)
			if err != nil {
				t.Fatalf("Failed to transform request: %v", err)
			}

			// Check reasoning effort
			if chatReq.ReasoningEffort != tt.expectedEffort {
				t.Errorf("Expected ReasoningEffort to be %s, got %s", tt.expectedEffort, chatReq.ReasoningEffort)
			}

			// Check ReasoningBudget preservation for enabled thinking
			if tt.anthropicReq.Thinking != nil && tt.anthropicReq.Thinking.Type == "enabled" {
				if chatReq.ReasoningBudget == nil {
					t.Errorf("Expected ReasoningBudget to be non-nil when thinking is enabled")
				} else if *chatReq.ReasoningBudget != tt.anthropicReq.Thinking.BudgetTokens {
					t.Errorf("Expected ReasoningBudget to be %d, got %d", tt.anthropicReq.Thinking.BudgetTokens, *chatReq.ReasoningBudget)
				}
			} else {
				if chatReq.ReasoningBudget != nil {
					t.Errorf("Expected ReasoningBudget to be nil when thinking is disabled or not present")
				}
			}

			// Verify other fields are preserved
			if chatReq.Model != tt.anthropicReq.Model {
				t.Errorf("Expected Model to be %s, got %s", tt.anthropicReq.Model, chatReq.Model)
			}

			if *chatReq.MaxTokens != tt.anthropicReq.MaxTokens {
				t.Errorf("Expected MaxTokens to be %d, got %d", tt.anthropicReq.MaxTokens, *chatReq.MaxTokens)
			}
		})
	}
}

func TestThinkingBudgetToReasoningEffort(t *testing.T) {
	tests := []struct {
		name           string
		budgetTokens   int64
		expectedEffort string
	}{
		{"zero budget", 0, "low"},
		{"low budget", 5000, "low"},
		{"low budget boundary", 5001, "medium"},
		{"medium budget", 15000, "medium"},
		{"medium budget boundary", 15001, "high"},
		{"high budget", 30000, "high"},
		{"high budget boundary", 30001, "xhigh"},
		{"very high budget", 100000, "xhigh"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := thinkingBudgetToReasoningEffort(tt.budgetTokens)
			if result != tt.expectedEffort {
				t.Errorf("Expected %s, got %s for budget %d", tt.expectedEffort, result, tt.budgetTokens)
			}
		})
	}
}

func TestThinking_AdaptiveOutbound(t *testing.T) {
	tests := []struct {
		name     string
		chatReq  *llm.Request
		validate func(t *testing.T, anthropicReq *MessageRequest)
	}{
		{
			name: "metadata thinking_type=adaptive -> Thinking{Type: adaptive} and omit budget_tokens",
			chatReq: &llm.Request{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
				ReasoningEffort: "high",
				ReasoningBudget: lo.ToPtr(int64(30000)),
				TransformerMetadata: map[string]any{
					TransformerMetadataKeyThinkingType: "adaptive",
				},
			},
			validate: func(t *testing.T, anthropicReq *MessageRequest) {
				t.Helper()
				require.NotNil(t, anthropicReq.Thinking)
				require.Equal(t, "adaptive", anthropicReq.Thinking.Type)

				thinkingJSON, err := json.Marshal(anthropicReq.Thinking)
				require.NoError(t, err)
				require.JSONEq(t, `{"type":"adaptive"}`, string(thinkingJSON))
			},
		},
		{
			name: "metadata thinking_type=disabled -> Thinking{Type: disabled}",
			chatReq: &llm.Request{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
				ReasoningEffort: "none",
				TransformerMetadata: map[string]any{
					TransformerMetadataKeyThinkingType: "disabled",
				},
			},
			validate: func(t *testing.T, anthropicReq *MessageRequest) {
				t.Helper()
				require.NotNil(t, anthropicReq.Thinking)
				require.Equal(t, "disabled", anthropicReq.Thinking.Type)

				thinkingJSON, err := json.Marshal(anthropicReq.Thinking)
				require.NoError(t, err)
				require.JSONEq(t, `{"type":"disabled"}`, string(thinkingJSON))
			},
		},
		{
			name: "metadata thinking_type=between_tools -> Thinking{Type: between_tools}",
			chatReq: &llm.Request{
				Model:     "claude-sonnet-5-5",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
				ReasoningEffort: "none",
				TransformerMetadata: map[string]any{
					TransformerMetadataKeyThinkingType: "between_tools",
				},
			},
			validate: func(t *testing.T, anthropicReq *MessageRequest) {
				t.Helper()
				require.NotNil(t, anthropicReq.Thinking)
				require.Equal(t, "between_tools", anthropicReq.Thinking.Type)

				thinkingJSON, err := json.Marshal(anthropicReq.Thinking)
				require.NoError(t, err)
				require.JSONEq(t, `{"type":"between_tools"}`, string(thinkingJSON))
			},
		},
		{
			name: "metadata thinking_type=between_tools -> Thinking{Type: between_tools} and keep output_config.effort",
			chatReq: &llm.Request{
				Model:     "claude-sonnet-5-5",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
				ReasoningEffort: "none",
				TransformerMetadata: map[string]any{
					TransformerMetadataKeyThinkingType:       "between_tools",
					TransformerMetadataKeyOutputConfigEffort: "high",
				},
			},
			validate: func(t *testing.T, anthropicReq *MessageRequest) {
				t.Helper()
				require.NotNil(t, anthropicReq.Thinking)
				require.Equal(t, "between_tools", anthropicReq.Thinking.Type)

				thinkingJSON, err := json.Marshal(anthropicReq.Thinking)
				require.NoError(t, err)
				require.JSONEq(t, `{"type":"between_tools"}`, string(thinkingJSON))

				require.NotNil(t, anthropicReq.OutputConfig)
				require.Equal(t, "high", anthropicReq.OutputConfig.Effort)
			},
		},
		{
			name: "ReasoningEffort=none without TransformerMetadata -> Thinking{Type: disabled}",
			chatReq: &llm.Request{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{
						Role: "user",
						Content: llm.MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
				ReasoningEffort: "none",
			},
			validate: func(t *testing.T, anthropicReq *MessageRequest) {
				t.Helper()
				require.NotNil(t, anthropicReq.Thinking)
				require.Equal(t, "disabled", anthropicReq.Thinking.Type)

				thinkingJSON, err := json.Marshal(anthropicReq.Thinking)
				require.NoError(t, err)
				require.JSONEq(t, `{"type":"disabled"}`, string(thinkingJSON))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			anthropicReq := convertToAnthropicRequest(tt.chatReq)
			tt.validate(t, anthropicReq)
		})
	}
}

func TestThinking_AdaptiveInbound(t *testing.T) {
	tests := []struct {
		name         string
		anthropicReq *MessageRequest
		validate     func(t *testing.T, chatReq *llm.Request)
	}{
		{
			name: "Thinking{Type: adaptive} -> TransformerMetadata thinking_type=adaptive",
			anthropicReq: &MessageRequest{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: 4096,
				Messages: []MessageParam{
					{
						Role: "user",
						Content: MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
				Thinking: &Thinking{Type: "adaptive"},
			},
			validate: func(t *testing.T, chatReq *llm.Request) {
				t.Helper()
				require.NotNil(t, chatReq.TransformerMetadata)
				require.Equal(t, "adaptive", chatReq.TransformerMetadata[TransformerMetadataKeyThinkingType])
				require.Equal(t, "high", chatReq.ReasoningEffort)
				require.Nil(t, chatReq.ReasoningBudget)
			},
		},
		{
			name: "Thinking{Type: disabled} -> TransformerMetadata thinking_type=disabled and ReasoningEffort=none",
			anthropicReq: &MessageRequest{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: 4096,
				Messages: []MessageParam{
					{
						Role: "user",
						Content: MessageContent{
							Content: lo.ToPtr("Hello"),
						},
					},
				},
				Thinking: &Thinking{Type: "disabled"},
			},
			validate: func(t *testing.T, chatReq *llm.Request) {
				t.Helper()
				require.NotNil(t, chatReq.TransformerMetadata)
				require.Equal(t, "disabled", chatReq.TransformerMetadata[TransformerMetadataKeyThinkingType])
				require.Equal(t, "none", chatReq.ReasoningEffort)
				require.Nil(t, chatReq.ReasoningBudget)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chatReq, err := convertToLLMRequest(tt.anthropicReq)
			require.NoError(t, err)
			tt.validate(t, chatReq)
		})
	}
}

func TestThinking_AdaptiveJSON(t *testing.T) {
	tests := []struct {
		name     string
		thinking Thinking
		validate func(t *testing.T, data []byte)
	}{
		{
			name: "adaptive marshal omits budget_tokens",
			thinking: Thinking{
				Type: "adaptive",
			},
			validate: func(t *testing.T, data []byte) {
				t.Helper()
				require.JSONEq(t, `{"type":"adaptive"}`, string(data))

				var decoded Thinking

				err := json.Unmarshal(data, &decoded)
				require.NoError(t, err)
				require.Equal(t, "adaptive", decoded.Type)
				require.Equal(t, int64(0), decoded.BudgetTokens)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.thinking)
			require.NoError(t, err)
			tt.validate(t, data)
		})
	}
}

func TestOutputConfig_Outbound(t *testing.T) {
	tests := []struct {
		name     string
		chatReq  *llm.Request
		config   *Config
		validate func(t *testing.T, anthropicReq *MessageRequest)
	}{
		{
			name: "TransformerMetadata output_config_effort=max -> OutputConfig{Effort:max}",
			chatReq: &llm.Request{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{
						Role:    "user",
						Content: llm.MessageContent{Content: lo.ToPtr("hello")},
					},
				},
				TransformerMetadata: map[string]any{
					TransformerMetadataKeyOutputConfigEffort: "max",
				},
			},
			validate: func(t *testing.T, anthropicReq *MessageRequest) {
				t.Helper()
				require.NotNil(t, anthropicReq.OutputConfig)
				require.Equal(t, "max", anthropicReq.OutputConfig.Effort)
			},
		},
		{
			name: "DeepSeek platform output_config_effort=max -> OutputConfig{Effort:max}",
			chatReq: &llm.Request{
				Model:     "deepseek-v4-pro",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{
						Role:    "user",
						Content: llm.MessageContent{Content: lo.ToPtr("hello")},
					},
				},
				TransformerMetadata: map[string]any{
					TransformerMetadataKeyOutputConfigEffort: "max",
				},
			},
			config: &Config{
				Type: PlatformDeepSeek,
			},
			validate: func(t *testing.T, anthropicReq *MessageRequest) {
				t.Helper()
				require.NotNil(t, anthropicReq.OutputConfig)
				require.Equal(t, "max", anthropicReq.OutputConfig.Effort)
				// DeepSeek supports output_config; Thinking is nil when no reasoning effort/budget is set
				require.Nil(t, anthropicReq.Thinking)
			},
		},
		{
			name: "TransformerMetadata output_config_effort=none is ignored",
			chatReq: &llm.Request{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{
						Role:    "user",
						Content: llm.MessageContent{Content: lo.ToPtr("hello")},
					},
				},
				TransformerMetadata: map[string]any{
					TransformerMetadataKeyOutputConfigEffort: llm.ReasoningEffortNone,
				},
			},
			validate: func(t *testing.T, anthropicReq *MessageRequest) {
				t.Helper()
				require.Nil(t, anthropicReq.OutputConfig)
				require.Nil(t, anthropicReq.Thinking)
			},
		},
		{
			name: "without output_config metadata -> OutputConfig nil",
			chatReq: &llm.Request{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{
						Role:    "user",
						Content: llm.MessageContent{Content: lo.ToPtr("hello")},
					},
				},
			},
			validate: func(t *testing.T, anthropicReq *MessageRequest) {
				t.Helper()
				require.Nil(t, anthropicReq.OutputConfig)
			},
		},
		{
			name: "DeepSeek with ReasoningEffort=none -> no OutputConfig, Thinking disabled",
			chatReq: &llm.Request{
				Model:     "deepseek-v4-pro",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{
						Role:    "user",
						Content: llm.MessageContent{Content: lo.ToPtr("hello")},
					},
				},
				ReasoningEffort: "none",
			},
			config: &Config{
				Type: PlatformDeepSeek,
			},
			validate: func(t *testing.T, anthropicReq *MessageRequest) {
				t.Helper()
				// "none" is not a valid output_config.effort value, so OutputConfig should be nil
				require.Nil(t, anthropicReq.OutputConfig)
				// Thinking should be disabled instead
				require.NotNil(t, anthropicReq.Thinking)
				require.Equal(t, "disabled", anthropicReq.Thinking.Type)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var anthropicReq *MessageRequest
			if tt.config != nil {
				anthropicReq = convertToAnthropicRequestWithConfig(tt.chatReq, tt.config)
			} else {
				anthropicReq = convertToAnthropicRequest(tt.chatReq)
			}

			tt.validate(t, anthropicReq)
		})
	}
}

func TestOutputConfig_Inbound(t *testing.T) {
	tests := []struct {
		name         string
		anthropicReq *MessageRequest
		validate     func(t *testing.T, chatReq *llm.Request)
	}{
		{
			name: "OutputConfig effort=high -> TransformerMetadata output_config_effort=high and ReasoningEffort=high",
			anthropicReq: &MessageRequest{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: 4096,
				Messages: []MessageParam{
					{
						Role:    "user",
						Content: MessageContent{Content: lo.ToPtr("hello")},
					},
				},
				OutputConfig: &OutputConfig{Effort: "high"},
			},
			validate: func(t *testing.T, chatReq *llm.Request) {
				t.Helper()
				require.NotNil(t, chatReq.TransformerMetadata)
				require.Equal(t, "high", chatReq.TransformerMetadata[TransformerMetadataKeyOutputConfigEffort])
				require.Equal(t, "high", chatReq.ReasoningEffort)
			},
		},
		{
			name: "OutputConfig effort=max -> TransformerMetadata output_config_effort=max and ReasoningEffort=max",
			anthropicReq: &MessageRequest{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: 4096,
				Messages: []MessageParam{
					{
						Role:    "user",
						Content: MessageContent{Content: lo.ToPtr("hello")},
					},
				},
				OutputConfig: &OutputConfig{Effort: "max"},
			},
			validate: func(t *testing.T, chatReq *llm.Request) {
				t.Helper()
				require.NotNil(t, chatReq.TransformerMetadata)
				require.Equal(t, "max", chatReq.TransformerMetadata[TransformerMetadataKeyOutputConfigEffort])
				require.Equal(t, "max", chatReq.ReasoningEffort)
			},
		},
		{
			name: "without output_config -> TransformerMetadata has no output_config_effort",
			anthropicReq: &MessageRequest{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: 4096,
				Messages: []MessageParam{
					{
						Role:    "user",
						Content: MessageContent{Content: lo.ToPtr("hello")},
					},
				},
			},
			validate: func(t *testing.T, chatReq *llm.Request) {
				t.Helper()
				require.NotNil(t, chatReq.TransformerMetadata)
				_, ok := chatReq.TransformerMetadata[TransformerMetadataKeyOutputConfigEffort]
				require.False(t, ok)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chatReq, err := convertToLLMRequest(tt.anthropicReq)
			require.NoError(t, err)
			tt.validate(t, chatReq)
		})
	}
}

func TestInboundTransformer_RedactedThinkingInRequest(t *testing.T) {
	const (
		thinking     = "Let me analyze this step by step..."
		signature    = "WaUjzkypQ2mUEVM36O2TxuC06KN8xyfbJwyem2dw3URve/op91XWHOEBLLqIOMfFG/UvLEczmEsUjavL...."
		redactedData = "EmwKAhgBEgy3va3pzix/LafPsn4aDFIT2Xlxh0L5L8rLVyIwxtE3rAFBa8cr3qpPkNRj2YfWXGmKDxH4mPnZ5sQ7vB9URj2pLmN3kF8/dW5hR7xJ0aP1oLs9yTcMnKVf2wRpEGjH9XZaBt4UvDcPrQ..."
		textContent  = "Based on my analysis..."
	)

	// Test case: assistant message with thinking, redacted_thinking, and text blocks
	anthropicReq := MessageRequest{
		Model:     "claude-sonnet-4-5-20250929",
		MaxTokens: 16000,
		Messages: []MessageParam{
			{
				Role: "user",
				Content: MessageContent{
					Content: lo.ToPtr("Hello"),
				},
			},
			{
				Role: "assistant",
				Content: MessageContent{
					MultipleContent: []MessageContentBlock{
						{Type: "thinking", Thinking: lo.ToPtr(thinking), Signature: lo.ToPtr(signature)},
						{Type: "redacted_thinking", Data: redactedData},
						{Type: "text", Text: lo.ToPtr(textContent)},
					},
				},
			},
			{
				Role: "user",
				Content: MessageContent{
					Content: lo.ToPtr("Continue"),
				},
			},
		},
		Thinking: &Thinking{
			Type:         "enabled",
			BudgetTokens: 10000,
		},
	}

	body, err := json.Marshal(anthropicReq)
	require.NoError(t, err)

	httpReq := &httpclient.Request{
		Method: http.MethodPost,
		URL:    "https://api.anthropic.com/v1/messages",
		Headers: http.Header{
			"Content-Type": []string{"application/json"},
		},
		Body: body,
	}

	transformer := NewInboundTransformer()
	chatReq, err := transformer.TransformRequest(context.Background(), httpReq)
	require.NoError(t, err)

	// Find the assistant message
	var assistantMsg *llm.Message

	for i := range chatReq.Messages {
		if chatReq.Messages[i].Role == "assistant" {
			assistantMsg = &chatReq.Messages[i]
			break
		}
	}

	require.NotNil(t, assistantMsg)
	require.NotNil(t, assistantMsg.ReasoningContent)
	require.Equal(t, thinking, *assistantMsg.ReasoningContent)
	require.NotNil(t, assistantMsg.ReasoningSignature)
	require.Equal(t, signature, *assistantMsg.ReasoningSignature)
	require.NotNil(t, assistantMsg.RedactedReasoningContent)
	require.Equal(t, redactedData, *assistantMsg.RedactedReasoningContent)
}

func TestInboundTransformer_RedactedThinkingOnlyInRequest(t *testing.T) {
	const (
		redactedData = "EmwKAhgBEgy3va3pzix/LafPsn4aDFIT2Xlxh0L5L8rLVyIwxtE3rAFBa8cr3qpPkNRj2YfWXGmKDxH4mPnZ5sQ7vB9URj2pLmN3kF8/dW5hR7xJ0aP1oLs9yTcMnKVf2wRpEGjH9XZaBt4UvDcPrQ..."
		textContent  = "Based on my analysis..."
	)

	// Test case: assistant message with only redacted_thinking and text blocks
	anthropicReq := MessageRequest{
		Model:     "claude-sonnet-4-5-20250929",
		MaxTokens: 16000,
		Messages: []MessageParam{
			{
				Role: "user",
				Content: MessageContent{
					Content: lo.ToPtr("Hello"),
				},
			},
			{
				Role: "assistant",
				Content: MessageContent{
					MultipleContent: []MessageContentBlock{
						{Type: "redacted_thinking", Data: redactedData},
						{Type: "text", Text: lo.ToPtr(textContent)},
					},
				},
			},
			{
				Role: "user",
				Content: MessageContent{
					Content: lo.ToPtr("Continue"),
				},
			},
		},
		Thinking: &Thinking{
			Type:         "enabled",
			BudgetTokens: 10000,
		},
	}

	body, err := json.Marshal(anthropicReq)
	require.NoError(t, err)

	httpReq := &httpclient.Request{
		Method: http.MethodPost,
		URL:    "https://api.anthropic.com/v1/messages",
		Headers: http.Header{
			"Content-Type": []string{"application/json"},
		},
		Body: body,
	}

	transformer := NewInboundTransformer()
	chatReq, err := transformer.TransformRequest(context.Background(), httpReq)
	require.NoError(t, err)

	// Find the assistant message
	var assistantMsg *llm.Message

	for i := range chatReq.Messages {
		if chatReq.Messages[i].Role == "assistant" {
			assistantMsg = &chatReq.Messages[i]
			break
		}
	}

	require.NotNil(t, assistantMsg)
	require.Nil(t, assistantMsg.ReasoningContent)
	require.NotNil(t, assistantMsg.RedactedReasoningContent)
	require.Equal(t, redactedData, *assistantMsg.RedactedReasoningContent)
}

func TestInboundTransformer_ThinkingWithOtherFields(t *testing.T) {
	anthropicReq := MessageRequest{
		Model:       "claude-3-sonnet-20240229",
		MaxTokens:   4096,
		Temperature: &[]float64{0.7}[0],
		TopP:        &[]float64{0.9}[0],
		Messages: []MessageParam{
			{
				Role: "user",
				Content: MessageContent{
					Content: &[]string{"Hello"}[0],
				},
			},
		},
		Thinking: &Thinking{
			Type:         "enabled",
			BudgetTokens: 10000,
		},
	}

	body, err := json.Marshal(anthropicReq)
	if err != nil {
		t.Fatalf("Failed to marshal anthropic request: %v", err)
	}

	httpReq := &httpclient.Request{
		Method: http.MethodPost,
		URL:    "https://api.anthropic.com/v1/messages",
		Headers: http.Header{
			"Content-Type": []string{"application/json"},
		},
		Body: body,
	}

	transformer := NewInboundTransformer()

	chatReq, err := transformer.TransformRequest(context.Background(), httpReq)
	if err != nil {
		t.Fatalf("Failed to transform request: %v", err)
	}

	// Check all fields are preserved correctly
	if chatReq.Model != anthropicReq.Model {
		t.Errorf("Model mismatch: expected %s, got %s", anthropicReq.Model, chatReq.Model)
	}

	if *chatReq.MaxTokens != anthropicReq.MaxTokens {
		t.Errorf("MaxTokens mismatch: expected %d, got %d", anthropicReq.MaxTokens, *chatReq.MaxTokens)
	}

	if *chatReq.Temperature != *anthropicReq.Temperature {
		t.Errorf("Temperature mismatch: expected %f, got %f", *anthropicReq.Temperature, *chatReq.Temperature)
	}

	if *chatReq.TopP != *anthropicReq.TopP {
		t.Errorf("TopP mismatch: expected %f, got %f", *anthropicReq.TopP, *chatReq.TopP)
	}

	if chatReq.ReasoningEffort != "medium" {
		t.Errorf("ReasoningEffort mismatch: expected medium, got %s", chatReq.ReasoningEffort)
	}

	if len(chatReq.Messages) != 1 {
		t.Errorf("Expected 1 message, got %d", len(chatReq.Messages))
	}

	if chatReq.Messages[0].Role != "user" {
		t.Errorf("Expected user role, got %s", chatReq.Messages[0].Role)
	}
}

func TestOutboundConvert_RedactedThinkingToAnthropic(t *testing.T) {
	const (
		thinking     = "Let me analyze this step by step..."
		signature    = "Eq0CCokBCBAYAipAmkim+S4ApjNpcVSh82hYj016e9aYlvNfdj8ZaVbASj64fkCHtgDxjvumIhTpVr6WsoYoGyBtZOuoFPg7JUV7vjIPY2xhdWRlLXNvbm5ldC01OABCCHRoaW5raW5nWiRjYTEwYTFhOS03ZWFmLTRiZDUtYWFkMy1iY2MyY2Q1MWQ1MDgSDETIROQHvz1/jQbeLxIMwjZzeFruDsqTqYxwGgy4ekwdZi3oeDEsWGsiMD3w0HGjBb28dNuTqZE1X2zCSndpSwOWYwRhbrXFV8RIg6jFiS+MSo6Gt0QUFWKh4CpD8q8wDmAKZYQ45z+1rFBwX7SWdXo02qQNUkGIwm1fTFf/GIRTRwIUTNdG35tcDHWh6pJ/if5LjcPdJTMiiw+bFgPTCBgB"
		redactedData = "EmwKAhgBEgy3va3pzix/LafPsn4aDFIT2Xlxh0L5L8rLVyIwxtE3rAFBa8cr3qpPkNRj2YfWXGmKDxH4mPnZ5sQ7vB9URj2pLmN3kF8/dW5hR7xJ0aP1oLs9yTcMnKVf2wRpEGjH9XZaBt4UvDcPrQ..."
		textContent  = "Based on my analysis..."
	)

	// Signatures in unified format are Base64 encoded for transport.
	encodedSignature := *shared.EncodeAnthropicSignature(lo.ToPtr(signature))

	chatReq := &llm.Request{
		Model:           "claude-sonnet-4-5-20250929",
		MaxTokens:       lo.ToPtr(int64(16000)),
		ReasoningEffort: "medium",
		Messages: []llm.Message{
			{
				Role: "user",
				Content: llm.MessageContent{
					Content: lo.ToPtr("Hello"),
				},
			},
			{
				Role:                     "assistant",
				ReasoningContent:         lo.ToPtr(thinking),
				ReasoningSignature:       lo.ToPtr(encodedSignature),
				RedactedReasoningContent: lo.ToPtr(redactedData),
				Content: llm.MessageContent{
					Content: lo.ToPtr(textContent),
				},
			},
			{
				Role: "user",
				Content: llm.MessageContent{
					Content: lo.ToPtr("Continue"),
				},
			},
		},
	}

	anthropicReq := convertToAnthropicRequest(chatReq)

	require.NotNil(t, anthropicReq)
	require.Len(t, anthropicReq.Messages, 3)

	// Check the assistant message has thinking, redacted_thinking, and text blocks
	assistantMsg := anthropicReq.Messages[1]
	require.Equal(t, "assistant", assistantMsg.Role)
	require.NotNil(t, assistantMsg.Content.MultipleContent)
	require.Len(t, assistantMsg.Content.MultipleContent, 3)

	// First block should be thinking
	require.Equal(t, "thinking", assistantMsg.Content.MultipleContent[0].Type)
	require.NotNil(t, assistantMsg.Content.MultipleContent[0].Thinking)
	require.Equal(t, thinking, *assistantMsg.Content.MultipleContent[0].Thinking)
	require.NotNil(t, assistantMsg.Content.MultipleContent[0].Signature)
	// Official Anthropic platforms decode the internal marker before sending upstream.
	require.Equal(t, shared.EnsureBase64Encoding(signature), *assistantMsg.Content.MultipleContent[0].Signature)

	// Second block should be redacted_thinking
	require.Equal(t, "redacted_thinking", assistantMsg.Content.MultipleContent[1].Type)
	require.Equal(t, redactedData, assistantMsg.Content.MultipleContent[1].Data)

	// Third block should be text
	require.Equal(t, "text", assistantMsg.Content.MultipleContent[2].Type)
	require.NotNil(t, assistantMsg.Content.MultipleContent[2].Text)
	require.Equal(t, textContent, *assistantMsg.Content.MultipleContent[2].Text)
}

func TestOutboundConvert_RedactedThinkingOnlyToAnthropic(t *testing.T) {
	const (
		redactedData = "EmwKAhgBEgy3va3pzix/LafPsn4aDFIT2Xlxh0L5L8rLVyIwxtE3rAFBa8cr3qpPkNRj2YfWXGmKDxH4mPnZ5sQ7vB9URj2pLmN3kF8/dW5hR7xJ0aP1oLs9yTcMnKVf2wRpEGjH9XZaBt4UvDcPrQ..."
		textContent  = "Based on my analysis..."
	)

	chatReq := &llm.Request{
		Model:           "claude-sonnet-4-5-20250929",
		MaxTokens:       lo.ToPtr(int64(16000)),
		ReasoningEffort: "medium",
		Messages: []llm.Message{
			{
				Role: "user",
				Content: llm.MessageContent{
					Content: lo.ToPtr("Hello"),
				},
			},
			{
				Role:                     "assistant",
				RedactedReasoningContent: lo.ToPtr(redactedData),
				Content: llm.MessageContent{
					Content: lo.ToPtr(textContent),
				},
			},
			{
				Role: "user",
				Content: llm.MessageContent{
					Content: lo.ToPtr("Continue"),
				},
			},
		},
	}

	anthropicReq := convertToAnthropicRequest(chatReq)

	require.NotNil(t, anthropicReq)
	require.Len(t, anthropicReq.Messages, 3)

	// Check the assistant message has redacted_thinking and text blocks
	assistantMsg := anthropicReq.Messages[1]
	require.Equal(t, "assistant", assistantMsg.Role)
	require.NotNil(t, assistantMsg.Content.MultipleContent)
	require.Len(t, assistantMsg.Content.MultipleContent, 2)

	// First block should be redacted_thinking
	require.Equal(t, "redacted_thinking", assistantMsg.Content.MultipleContent[0].Type)
	require.Equal(t, redactedData, assistantMsg.Content.MultipleContent[0].Data)

	// Second block should be text
	require.Equal(t, "text", assistantMsg.Content.MultipleContent[1].Type)
	require.NotNil(t, assistantMsg.Content.MultipleContent[1].Text)
	require.Equal(t, textContent, *assistantMsg.Content.MultipleContent[1].Text)
}

func TestEnsureAssistantThinkingBlocks_SimpleContent(t *testing.T) {
	msgs := []MessageParam{
		{Role: "assistant", Content: MessageContent{Content: lo.ToPtr("Hello")}},
	}
	ensureAssistantThinkingBlocks(msgs)
	require.Len(t, msgs, 1)
	require.Nil(t, msgs[0].Content.Content)
	require.Len(t, msgs[0].Content.MultipleContent, 2)
	require.Equal(t, "thinking", msgs[0].Content.MultipleContent[0].Type)
	require.Equal(t, "", *msgs[0].Content.MultipleContent[0].Thinking)
	require.Equal(t, "text", msgs[0].Content.MultipleContent[1].Type)
	require.Equal(t, "Hello", *msgs[0].Content.MultipleContent[1].Text)
}

func TestEnsureAssistantThinkingBlocks_AlreadyHasThinking(t *testing.T) {
	msgs := []MessageParam{
		{
			Role: "assistant",
			Content: MessageContent{
				MultipleContent: []MessageContentBlock{
					{Type: "thinking", Thinking: lo.ToPtr("I think...")},
					{Type: "text", Text: lo.ToPtr("Answer")},
				},
			},
		},
	}
	ensureAssistantThinkingBlocks(msgs)
	require.Len(t, msgs[0].Content.MultipleContent, 2)
	require.Equal(t, "I think...", *msgs[0].Content.MultipleContent[0].Thinking)
}

func TestEnsureAssistantThinkingBlocks_MultipleContentWithoutThinking(t *testing.T) {
	msgs := []MessageParam{
		{
			Role: "assistant",
			Content: MessageContent{
				MultipleContent: []MessageContentBlock{
					{Type: "text", Text: lo.ToPtr("Hello")},
					{Type: "tool_use", ID: "123", Name: lo.ToPtr("calc"), Input: json.RawMessage(`{}`)},
				},
			},
		},
	}
	ensureAssistantThinkingBlocks(msgs)
	require.Len(t, msgs[0].Content.MultipleContent, 3)
	require.Equal(t, "thinking", msgs[0].Content.MultipleContent[0].Type)
	require.Equal(t, "", *msgs[0].Content.MultipleContent[0].Thinking)
	require.Equal(t, "text", msgs[0].Content.MultipleContent[1].Type)
	require.Equal(t, "tool_use", msgs[0].Content.MultipleContent[2].Type)
}

func TestEnsureAssistantThinkingBlocks_SkipsNonAssistant(t *testing.T) {
	msgs := []MessageParam{
		{Role: "user", Content: MessageContent{Content: lo.ToPtr("hi")}},
		{Role: "system", Content: MessageContent{Content: lo.ToPtr("be helpful")}},
	}
	ensureAssistantThinkingBlocks(msgs)

	for _, msg := range msgs {
		require.NotNil(t, msg.Content.Content) // still simple string, not converted
	}
}

func TestEnsureAssistantThinkingBlocks_EmptyContent(t *testing.T) {
	msgs := []MessageParam{
		{Role: "assistant", Content: MessageContent{MultipleContent: []MessageContentBlock{}}},
	}
	ensureAssistantThinkingBlocks(msgs)
	require.Len(t, msgs[0].Content.MultipleContent, 1)
	require.Equal(t, "thinking", msgs[0].Content.MultipleContent[0].Type)
	require.Equal(t, "", *msgs[0].Content.MultipleContent[0].Thinking)
}

func TestIsThinkingEnabled(t *testing.T) {
	tests := []struct {
		name     string
		req      *MessageRequest
		expected bool
	}{
		{name: "nil thinking -> enabled", req: &MessageRequest{}, expected: true},
		{name: "thinking enabled -> enabled", req: &MessageRequest{Thinking: &Thinking{Type: "enabled"}}, expected: true},
		{name: "thinking adaptive -> enabled", req: &MessageRequest{Thinking: &Thinking{Type: "adaptive"}}, expected: true},
		{name: "thinking disabled -> disabled", req: &MessageRequest{Thinking: &Thinking{Type: "disabled"}}, expected: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, isThinkingEnabled(tt.req))
		})
	}
}

func TestDeepSeek_EnsureThinkingBlocksInAssistantMessages(t *testing.T) {
	tests := []struct {
		name     string
		chatReq  *llm.Request
		config   *Config
		validate func(t *testing.T, anthropicReq *MessageRequest)
	}{
		{
			name: "DeepSeek with simple assistant content -> thinking block added",
			chatReq: &llm.Request{
				Model:     "deepseek-v4-pro",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
					{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("Hello!")}},
				},
			},
			config: &Config{Type: PlatformDeepSeek},
			validate: func(t *testing.T, req *MessageRequest) {
				t.Helper()
				require.Len(t, req.Messages, 2)
				// assistant message should have thinking + text blocks
				assistantMsg := req.Messages[1]
				require.Nil(t, assistantMsg.Content.Content)
				require.Len(t, assistantMsg.Content.MultipleContent, 2)
				require.Equal(t, "thinking", assistantMsg.Content.MultipleContent[0].Type)
				require.Equal(t, "", *assistantMsg.Content.MultipleContent[0].Thinking)
				require.Equal(t, "text", assistantMsg.Content.MultipleContent[1].Type)
				require.Equal(t, "Hello!", *assistantMsg.Content.MultipleContent[1].Text)
			},
		},
		{
			name: "Non-DeepSeek platform -> no thinking blocks added",
			chatReq: &llm.Request{
				Model:     "claude-3-sonnet-20240229",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
					{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("Hello!")}},
				},
			},
			config: &Config{Type: PlatformDirect},
			validate: func(t *testing.T, req *MessageRequest) {
				t.Helper()
				require.Len(t, req.Messages, 2)
				assistantMsg := req.Messages[1]
				require.NotNil(t, assistantMsg.Content.Content)
				require.Equal(t, "Hello!", *assistantMsg.Content.Content)
			},
		},
		{
			name: "DeepSeek with existing thinking block -> no duplicate",
			chatReq: &llm.Request{
				Model:     "deepseek-v4-pro",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
					{
						Role:             "assistant",
						ReasoningContent: lo.ToPtr("Let me think..."),
						Content:          llm.MessageContent{Content: lo.ToPtr("Answer")},
					},
				},
			},
			config: &Config{Type: PlatformDeepSeek},
			validate: func(t *testing.T, req *MessageRequest) {
				t.Helper()
				require.Len(t, req.Messages, 2)
				assistantMsg := req.Messages[1]
				require.Len(t, assistantMsg.Content.MultipleContent, 2)
				// thinking block preserved as-is, not duplicated
				require.Equal(t, "thinking", assistantMsg.Content.MultipleContent[0].Type)
				require.Equal(t, "Let me think...", *assistantMsg.Content.MultipleContent[0].Thinking)
				require.Equal(t, "text", assistantMsg.Content.MultipleContent[1].Type)
				require.Equal(t, "Answer", *assistantMsg.Content.MultipleContent[1].Text)
			},
		},
		{
			name: "DeepSeek with output_config -> thinking blocks added",
			chatReq: &llm.Request{
				Model:     "deepseek-v4-pro",
				MaxTokens: lo.ToPtr(int64(4096)),
				Messages: []llm.Message{
					{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
					{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("Hello!")}},
				},
				TransformerMetadata: map[string]any{
					TransformerMetadataKeyOutputConfigEffort: "high",
				},
			},
			config: &Config{Type: PlatformDeepSeek},
			validate: func(t *testing.T, req *MessageRequest) {
				t.Helper()
				require.NotNil(t, req.OutputConfig)
				require.Equal(t, "high", req.OutputConfig.Effort)
				assistantMsg := req.Messages[1]
				require.Len(t, assistantMsg.Content.MultipleContent, 2)
				require.Equal(t, "thinking", assistantMsg.Content.MultipleContent[0].Type)
				require.Equal(t, "", *assistantMsg.Content.MultipleContent[0].Thinking)
				require.Equal(t, "text", assistantMsg.Content.MultipleContent[1].Type)
				require.Equal(t, "Hello!", *assistantMsg.Content.MultipleContent[1].Text)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			anthropicReq := convertToAnthropicRequestWithConfig(tt.chatReq, tt.config)
			require.NotNil(t, anthropicReq)
			tt.validate(t, anthropicReq)
		})
	}
}

func TestOutboundConvert_RedactedThinkingToAnthropicCompatiblePlatformKeepsEncodedSignature(t *testing.T) {
	const (
		thinking    = "Let me analyze this step by step..."
		signature   = "WaUjzkypQ2mUEVM36O2TxuC06KN8xyfbJwyem2dw3URve/op91XWHOEBLLqIOMfFG/UvLEczmEsUjavL...."
		textContent = "Based on my analysis..."
	)

	encodedSignature := *shared.EncodeAnthropicSignature(lo.ToPtr(signature))

	chatReq := &llm.Request{
		Model:           "deepseek-chat",
		MaxTokens:       lo.ToPtr(int64(16000)),
		ReasoningEffort: "medium",
		Messages: []llm.Message{
			{
				Role: "user",
				Content: llm.MessageContent{
					Content: lo.ToPtr("Hello"),
				},
			},
			{
				Role:               "assistant",
				ReasoningContent:   lo.ToPtr(thinking),
				ReasoningSignature: lo.ToPtr(encodedSignature),
				Content: llm.MessageContent{
					Content: lo.ToPtr(textContent),
				},
			},
		},
	}

	anthropicReq := convertToAnthropicRequestWithConfig(chatReq, &Config{Type: PlatformDeepSeek})

	require.NotNil(t, anthropicReq)
	require.Len(t, anthropicReq.Messages, 2)
	require.Len(t, anthropicReq.Messages[1].Content.MultipleContent, 2)
	require.Equal(t, "thinking", anthropicReq.Messages[1].Content.MultipleContent[0].Type)
	require.NotNil(t, anthropicReq.Messages[1].Content.MultipleContent[0].Signature)
	require.Equal(t, encodedSignature, *anthropicReq.Messages[1].Content.MultipleContent[0].Signature)
}

func TestIsGeneratedPlaceholderSignature(t *testing.T) {
	generated := generateSignature()
	require.True(t, isGeneratedPlaceholderSignature(generated))

	// Valid canonical UUID base64 (48 chars) should match.
	require.True(t, isGeneratedPlaceholderSignature("ZTdjNWM0M2ItMjFiOC00OWFhLWE0MDctODBlYTNkNjViN2Nm"))

	// Real Anthropic, OpenAI, empty, and non-UUID base64 strings must not match.
	require.False(t, isGeneratedPlaceholderSignature(""))
	require.False(t, isGeneratedPlaceholderSignature("SGVsbG8="))
	require.False(t, isGeneratedPlaceholderSignature("gAAAAABpg2hk4yLqQUPBKlNLPwYE5lSfBmhv0"))
	require.False(t, isGeneratedPlaceholderSignature("Eq0CCokBCBAYAipAmkim+S4ApjNpcVSh82hYj016e9aYlvNfdj8ZaVbASj64fkCHtgDxjvumIhTpVr6WsoYoGyBtZOuoFPg7JUV7vjIPY2xhdWRlLXNvbm5ldC01OABCCHRoaW5raW5nWiRjYTEwYTFhOS03ZWFmLTRiZDUtYWFkMy1iY2MyY2Q1MWQ1MDgSDETIROQHvz1/jQbeLxIMwjZzeFruDsqTqYxwGgy4ekwdZi3oeDEsWGsiMD3w0HGjBb28dNuTqZE1X2zCSndpSwOWYwRhbrXFV8RIg6jFiS+MSo6Gt0QUFWKh4CpD8q8wDmAKZYQ45z+1rFBwX7SWdXo02qQNUkGIwm1fTFf/GIRTRwIUTNdG35tcDHWh6pJ/if5LjcPdJTMiiw+bFgPTCBgB"))
}

func TestOutboundConvert_PlaceholderSignatureHandling(t *testing.T) {
	const (
		thinking          = "Draft order code CODE-123456 before calling lookup_price."
		realAnthropicSig  = "Eq0CCokBCBAYAipAmkim+S4ApjNpcVSh82hYj016e9aYlvNfdj8ZaVbASj64fkCHtgDxjvumIhTpVr6WsoYoGyBtZOuoFPg7JUV7vjIPY2xhdWRlLXNvbm5ldC01OABCCHRoaW5raW5nWiRjYTEwYTFhOS03ZWFmLTRiZDUtYWFkMy1iY2MyY2Q1MWQ1MDgSDETIROQHvz1/jQbeLxIMwjZzeFruDsqTqYxwGgy4ekwdZi3oeDEsWGsiMD3w0HGjBb28dNuTqZE1X2zCSndpSwOWYwRhbrXFV8RIg6jFiS+MSo6Gt0QUFWKh4CpD8q8wDmAKZYQ45z+1rFBwX7SWdXo02qQNUkGIwm1fTFf/GIRTRwIUTNdG35tcDHWh6pJ/if5LjcPdJTMiiw+bFgPTCBgB"
		foreignOpenAISig  = "gAAAAABpg2hk4yLqQUPBKlNLPwYE5lSfBmhv0"
		placeholderSigStr = "ZTdjNWM0M2ItMjFiOC00OWFhLWE0MDctODBlYTNkNjViN2Nm"
	)

	buildReq := func(model string, sig *string, content string) *llm.Request {
		return &llm.Request{
			Model:     model,
			MaxTokens: lo.ToPtr(int64(2048)),
			Messages: []llm.Message{
				{
					Role:    "user",
					Content: llm.MessageContent{Content: lo.ToPtr("Look up apple price.")},
				},
				{
					Role: "assistant",
					ReasoningItems: []llm.ReasoningItem{
						{
							Content:   content,
							Signature: lo.FromPtr(sig),
						},
					},
					ReasoningContent:   lo.ToPtr(content),
					ReasoningSignature: sig,
					ToolCalls: []llm.ToolCall{
						{
							ID:   "toolu_01",
							Type: "function",
							Function: llm.FunctionCall{
								Name:      "lookup_price",
								Arguments: `{"item":"apple"}`,
							},
						},
					},
				},
				{
					Role:       "tool",
					ToolCallID: lo.ToPtr("toolu_01"),
					Content:    llm.MessageContent{Content: lo.ToPtr(`{"item":"apple","price":12.5}`)},
				},
			},
		}
	}

	tests := []struct {
		name            string
		model           string
		config          *Config
		sig             *string
		thinking        string
		expectThinking  bool
		expectSignature *string
	}{
		{
			name:            "PlatformDirect deepseek-lastest keeps thinking and strips gateway placeholder signature",
			model:           "deepseek-lastest",
			config:          &Config{Type: PlatformDirect},
			sig:             lo.ToPtr(placeholderSigStr),
			thinking:        thinking,
			expectThinking:  true,
			expectSignature: nil,
		},
		{
			name:            "PlatformDirect qwen-lastest keeps thinking and strips gateway placeholder signature",
			model:           "qwen-lastest",
			config:          &Config{Type: PlatformDirect},
			sig:             lo.ToPtr(placeholderSigStr),
			thinking:        thinking,
			expectThinking:  true,
			expectSignature: nil,
		},
		{
			name:            "PlatformDirect non-Claude keeps thinking and strips incompatible foreign signature",
			model:           "glm-lastest",
			config:          &Config{Type: PlatformDirect},
			sig:             lo.ToPtr(foreignOpenAISig),
			thinking:        thinking,
			expectThinking:  true,
			expectSignature: nil,
		},
		{
			name:            "PlatformDirect non-Claude drops empty thinking when signature is stripped",
			model:           "deepseek-lastest",
			config:          &Config{Type: PlatformDirect},
			sig:             lo.ToPtr(placeholderSigStr),
			thinking:        "",
			expectThinking:  false,
			expectSignature: nil,
		},
		{
			name:            "PlatformDirect official Claude drops gateway placeholder thinking block",
			model:           "claude-sonnet-4-5-20250929",
			config:          &Config{Type: PlatformDirect},
			sig:             lo.ToPtr(placeholderSigStr),
			thinking:        thinking,
			expectThinking:  false,
			expectSignature: nil,
		},
		{
			name:            "PlatformDirect official Claude keeps real Anthropic signature",
			model:           "claude-sonnet-4-5-20250929",
			config:          &Config{Type: PlatformDirect},
			sig:             lo.ToPtr(realAnthropicSig),
			thinking:        thinking,
			expectThinking:  true,
			expectSignature: lo.ToPtr(realAnthropicSig),
		},
		{
			name:            "PlatformVertex drops gateway placeholder thinking block",
			model:           "claude-sonnet-4-5@20250929",
			config:          &Config{Type: PlatformVertex},
			sig:             lo.ToPtr(placeholderSigStr),
			thinking:        thinking,
			expectThinking:  false,
			expectSignature: nil,
		},
		{
			name:            "PlatformDeepSeek strips gateway placeholder signature and preserves thinking",
			model:           "deepseek-reasoner",
			config:          &Config{Type: PlatformDeepSeek},
			sig:             lo.ToPtr(placeholderSigStr),
			thinking:        thinking,
			expectThinking:  true,
			expectSignature: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := convertToAnthropicRequestWithConfig(buildReq(tt.model, tt.sig, tt.thinking), tt.config)
			require.NotNil(t, req)
			require.Len(t, req.Messages, 3)

			assistantBlocks := req.Messages[1].Content.MultipleContent
			var thinkingBlock *MessageContentBlock
			for i := range assistantBlocks {
				if assistantBlocks[i].Type == "thinking" {
					thinkingBlock = &assistantBlocks[i]
					break
				}
			}

			if !tt.expectThinking {
				require.Nil(t, thinkingBlock)
				return
			}

			require.NotNil(t, thinkingBlock)
			require.Equal(t, tt.thinking, lo.FromPtr(thinkingBlock.Thinking))
			if tt.expectSignature == nil {
				require.Nil(t, thinkingBlock.Signature)
			} else {
				require.NotNil(t, thinkingBlock.Signature)
				require.Equal(t, *tt.expectSignature, *thinkingBlock.Signature)
			}
		})
	}
}

func TestAnthropicStreamRoundTrip_PlaceholderSignaturePreservesThinking(t *testing.T) {
	// Step 1: Inbound stream closes thinking block without upstream signature,
	// emitting a gateway-generated placeholder signature_delta.
	responses := []*llm.Response{
		buildChunk("msg_rt_1", "deepseek-lastest", withUsage(10, 1)),
		buildChunk("msg_rt_1", "deepseek-lastest", withReasoningContent("Draft code CODE-998877.")),
		buildChunk("msg_rt_1", "deepseek-lastest", withTextContent("Calling tool.")),
		buildChunk("msg_rt_1", "deepseek-lastest", withFinishReason("stop")),
		buildChunk("msg_rt_1", "deepseek-lastest", withUsage(10, 20)),
	}
	events := collectStreamEvents(t, responses)

	var issuedSig string
	for _, ev := range events {
		if ev.Delta != nil && ev.Delta.Type != nil && *ev.Delta.Type == "signature_delta" {
			issuedSig = lo.FromPtr(ev.Delta.Signature)
		}
	}
	require.NotEmpty(t, issuedSig)
	require.True(t, isGeneratedPlaceholderSignature(issuedSig))

	// Step 2: Client echoes the exact thinking block (with gateway-issued signature)
	// back on the next turn to the same non-Claude model on PlatformDirect.
	nextReqBody, err := json.Marshal(MessageRequest{
		Model:     "deepseek-lastest",
		MaxTokens: 1024,
		Messages: []MessageParam{
			{
				Role:    "user",
				Content: MessageContent{Content: lo.ToPtr("Look up price.")},
			},
			{
				Role: "assistant",
				Content: MessageContent{
					MultipleContent: []MessageContentBlock{
						{
							Type:      "thinking",
							Thinking:  lo.ToPtr("Draft code CODE-998877."),
							Signature: lo.ToPtr(issuedSig),
						},
						{
							Type:  "tool_use",
							ID:    "toolu_rt_1",
							Name:  lo.ToPtr("lookup_price"),
							Input: json.RawMessage(`{"item":"apple"}`),
						},
					},
				},
			},
			{
				Role: "user",
				Content: MessageContent{
					MultipleContent: []MessageContentBlock{
						{
							Type:      "tool_result",
							ToolUseID: lo.ToPtr("toolu_rt_1"),
							Content:   &MessageContent{Content: lo.ToPtr(`{"price":12.5}`)},
						},
					},
				},
			},
		},
	})
	require.NoError(t, err)

	llmReq, err := NewInboundTransformer().TransformRequest(t.Context(), &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    nextReqBody,
	})
	require.NoError(t, err)

	outboundReq := convertToAnthropicRequestWithConfig(llmReq, &Config{Type: PlatformDirect})
	require.NotNil(t, outboundReq)
	require.Len(t, outboundReq.Messages, 3)

	blocks := outboundReq.Messages[1].Content.MultipleContent
	require.Len(t, blocks, 2)
	require.Equal(t, "thinking", blocks[0].Type)
	require.Equal(t, "Draft code CODE-998877.", lo.FromPtr(blocks[0].Thinking))
	require.Nil(t, blocks[0].Signature)
	require.Equal(t, "tool_use", blocks[1].Type)
}
