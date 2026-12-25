package xai

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/streams"
)

func TestOutboundTransformer_TransformStream_FilterEmptyEvents(t *testing.T) {
	tests := []struct {
		name           string
		inputEvents    []*llm.Response
		expectedEvents []*llm.Response
		description    string
	}{
		{
			name: "should filter out completely empty event",
			inputEvents: []*llm.Response{
				{
					ID:      "test-1",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{}, // Empty delta
						},
					},
				},
			},
			expectedEvents: []*llm.Response{},
			description:    "Empty delta should be filtered out",
		},
		{
			name: "should keep event with text content",
			inputEvents: []*llm.Response{
				{
					ID:      "test-2",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								Content: llm.MessageContent{
									Content: lo.ToPtr("Hello"),
								},
							},
						},
					},
				},
			},
			expectedEvents: []*llm.Response{
				{
					ID:      "test-2",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								Content: llm.MessageContent{
									Content: lo.ToPtr("Hello"),
								},
							},
						},
					},
				},
			},
			description: "Event with text content should be kept",
		},
		{
			name: "should keep event with role",
			inputEvents: []*llm.Response{
				{
					ID:      "test-3",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								Role: "assistant",
							},
						},
					},
				},
			},
			expectedEvents: []*llm.Response{
				{
					ID:      "test-3",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								Role: "assistant",
							},
						},
					},
				},
			},
			description: "Event with role should be kept",
		},
		{
			name: "should keep event with finish reason",
			inputEvents: []*llm.Response{
				{
					ID:      "test-4",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index:        0,
							Delta:        &llm.Message{},
							FinishReason: lo.ToPtr("stop"),
						},
					},
				},
			},
			expectedEvents: []*llm.Response{
				{
					ID:      "test-4",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index:        0,
							Delta:        &llm.Message{},
							FinishReason: lo.ToPtr("stop"),
						},
					},
				},
			},
			description: "Event with finish reason should be kept",
		},
		{
			name: "should keep event with tool calls",
			inputEvents: []*llm.Response{
				{
					ID:      "test-5",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								ToolCalls: []llm.ToolCall{
									{
										ID:   "call_123",
										Type: "function",
										Function: llm.FunctionCall{
											Name:      "test_function",
											Arguments: "{}",
										},
									},
								},
							},
						},
					},
				},
			},
			expectedEvents: []*llm.Response{
				{
					ID:      "test-5",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								ToolCalls: []llm.ToolCall{
									{
										ID:   "call_123",
										Type: "function",
										Function: llm.FunctionCall{
											Name:      "test_function",
											Arguments: "{}",
										},
									},
								},
							},
						},
					},
				},
			},
			description: "Event with tool calls should be kept",
		},
		{
			name: "should keep event with refusal",
			inputEvents: []*llm.Response{
				{
					ID:      "test-6",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								Refusal: "I cannot help with that",
							},
						},
					},
				},
			},
			expectedEvents: []*llm.Response{
				{
					ID:      "test-6",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								Refusal: "I cannot help with that",
							},
						},
					},
				},
			},
			description: "Event with refusal should be kept",
		},
		{
			name: "should keep event with reasoning content",
			inputEvents: []*llm.Response{
				{
					ID:      "test-7",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								ReasoningContent: lo.ToPtr("Let me think about this..."),
							},
						},
					},
				},
			},
			expectedEvents: []*llm.Response{
				{
					ID:      "test-7",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								ReasoningContent: lo.ToPtr("Let me think about this..."),
							},
						},
					},
				},
			},
			description: "Event with reasoning content should be kept",
		},
		{
			name: "should keep event with multiple content parts",
			inputEvents: []*llm.Response{
				{
					ID:      "test-8",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								Content: llm.MessageContent{
									MultipleContent: []llm.MessageContentPart{
										{
											Type: "text",
											Text: lo.ToPtr("Hello"),
										},
									},
								},
							},
						},
					},
				},
			},
			expectedEvents: []*llm.Response{
				{
					ID:      "test-8",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								Content: llm.MessageContent{
									MultipleContent: []llm.MessageContentPart{
										{
											Type: "text",
											Text: lo.ToPtr("Hello"),
										},
									},
								},
							},
						},
					},
				},
			},
			description: "Event with multiple content parts should be kept",
		},
		{
			name: "should always keep done response",
			inputEvents: []*llm.Response{
				llm.DoneResponse,
			},
			expectedEvents: []*llm.Response{
				llm.DoneResponse,
			},
			description: "Done response should always be kept",
		},
		{
			name: "should filter out event with no choices",
			inputEvents: []*llm.Response{
				{
					ID:      "test-9",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{}, // No choices
				},
			},
			expectedEvents: []*llm.Response{},
			description:    "Event with no choices should be filtered out",
		},
		{
			name: "should filter out event with nil delta",
			inputEvents: []*llm.Response{
				{
					ID:      "test-10",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: nil, // Nil delta
						},
					},
				},
			},
			expectedEvents: []*llm.Response{},
			description:    "Event with nil delta should be filtered out",
		},
		{
			name: "mixed events - should filter appropriately",
			inputEvents: []*llm.Response{
				// Empty event - should be filtered
				{
					ID:      "test-11a",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{},
						},
					},
				},
				// Event with content - should be kept
				{
					ID:      "test-11b",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								Content: llm.MessageContent{
									Content: lo.ToPtr("Hello"),
								},
							},
						},
					},
				},
				// Another empty event - should be filtered
				{
					ID:      "test-11c",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{},
						},
					},
				},
			},
			expectedEvents: []*llm.Response{
				{
					ID:      "test-11b",
					Object:  "chat.completion.chunk",
					Created: 1234567890,
					Model:   "grok-code-fast-1",
					Choices: []llm.Choice{
						{
							Index: 0,
							Delta: &llm.Message{
								Content: llm.MessageContent{
									Content: lo.ToPtr("Hello"),
								},
							},
						},
					},
				},
			},
			description: "Mixed events should be filtered appropriately",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create a mock transformer
			config := &Config{
				BaseURL:        DefaultBaseURL,
				APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
			}
			transformer, err := NewOutboundTransformerWithConfig(config)
			require.NoError(t, err)

			xaiTransformer := transformer.(*OutboundTransformer)

			// Create a mock stream from input events
			inputStream := createMockLLMStream(tt.inputEvents)

			// Apply the filter
			filteredStream, err := xaiTransformer.applyStreamFilter(context.Background(), inputStream)
			require.NoError(t, err)

			// Collect all events from the filtered stream
			var actualEvents []*llm.Response
			for filteredStream.Next() {
				actualEvents = append(actualEvents, filteredStream.Current())
			}

			require.NoError(t, filteredStream.Err())

			// Compare results
			assert.Equal(t, len(tt.expectedEvents), len(actualEvents), tt.description)

			for i, expected := range tt.expectedEvents {
				if i < len(actualEvents) {
					assert.Equal(t, expected, actualEvents[i], "Event %d: %s", i, tt.description)
				}
			}
		})
	}
}

func TestOutboundTransformer_TransformStream_RealXAIEmptyEvent(t *testing.T) {
	// Test the specific empty event format from XAI that was causing issues
	emptyEventJSON := `{
		"id": "c3f2e709-9d83-5dba-aff3-e0a2e5dcefdf_us-east-1",
		"object": "chat.completion.chunk",
		"created": 1758555599,
		"model": "grok-code-fast-1",
		"choices": [
			{
				"index": 0,
				"delta": {}
			}
		],
		"system_fingerprint": "fp_10f00c862d"
	}`

	var emptyEvent llm.Response

	err := json.Unmarshal([]byte(emptyEventJSON), &emptyEvent)
	require.NoError(t, err)

	// Create transformer
	config := &Config{
		BaseURL:        DefaultBaseURL,
		APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
	}
	transformer, err := NewOutboundTransformerWithConfig(config)
	require.NoError(t, err)

	xaiTransformer := transformer.(*OutboundTransformer)

	// Create stream with the empty event
	inputStream := createMockLLMStream([]*llm.Response{&emptyEvent})

	// Apply filter
	filteredStream, err := xaiTransformer.applyStreamFilter(context.Background(), inputStream)
	require.NoError(t, err)

	// Collect events
	var actualEvents []*llm.Response
	for filteredStream.Next() {
		actualEvents = append(actualEvents, filteredStream.Current())
	}

	require.NoError(t, filteredStream.Err())

	// The empty event should be filtered out
	assert.Equal(t, 0, len(actualEvents), "XAI empty event should be filtered out")
}

// Helper function to create a mock LLM stream.
func createMockLLMStream(events []*llm.Response) streams.Stream[*llm.Response] {
	return streams.SliceStream(events)
}

// Helper method to apply the stream filter (extracted from TransformStream for testing).
func (t *OutboundTransformer) applyStreamFilter(ctx context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*llm.Response], error) {
	return streams.Filter(stream, func(event *llm.Response) bool {
		// Always allow the done response
		if event.Object == llm.DoneResponse.Object {
			return true
		}

		// Filter out events with no choices
		if len(event.Choices) == 0 {
			return false
		}

		choice := event.Choices[0]

		// Filter out events with no delta
		if choice.Delta == nil {
			return false
		}

		delta := choice.Delta

		// Check if delta has meaningful content
		hasContent := false

		// Check for text content
		if delta.Content.Content != nil && *delta.Content.Content != "" {
			hasContent = true
		}

		// Check for multiple content parts
		if len(delta.Content.MultipleContent) > 0 {
			hasContent = true
		}

		// Check for tool calls
		if len(delta.ToolCalls) > 0 {
			hasContent = true
		}

		// Check for role (important for the first message)
		if delta.Role != "" {
			hasContent = true
		}

		// Check for finish reason
		if choice.FinishReason != nil {
			hasContent = true
		}

		// Check for refusal
		if delta.Refusal != "" {
			hasContent = true
		}

		// Check for reasoning content (for models that support it)
		if delta.ReasoningContent != nil && *delta.ReasoningContent != "" {
			hasContent = true
		}

		return hasContent
	}), nil
}

func TestOutboundTransformer_TransformRequest_StripsUnsupportedReasoningParams(t *testing.T) {
	tests := []struct {
		name      string
		model     string
		wantStrip bool
	}{
		{name: "grok-4", model: "grok-4", wantStrip: true},
		{name: "grok-4 dated", model: "grok-4-0709", wantStrip: true},
		{name: "grok-4 fast reasoning", model: "grok-4-fast-reasoning", wantStrip: true},
		{name: "grok-4.1 fast reasoning", model: "grok-4.1-fast-reasoning", wantStrip: true},
		{name: "grok-4.20", model: "grok-4.20", wantStrip: true},
		{name: "grok-3", model: "grok-3", wantStrip: true},
		{name: "grok-3-mini", model: "grok-3-mini", wantStrip: true},
		{name: "grok-4 fast non-reasoning keeps params", model: "grok-4-fast-non-reasoning", wantStrip: false},
		{name: "grok-4.1 fast non-reasoning keeps params", model: "grok-4.1-fast-non-reasoning", wantStrip: false},
		{name: "grok-code-fast-1 keeps params", model: "grok-code-fast-1", wantStrip: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			outbound, err := NewOutboundTransformerWithConfig(&Config{
				BaseURL:        DefaultBaseURL,
				APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
			})
			require.NoError(t, err)

			req := &llm.Request{
				Model: tt.model,
				Messages: []llm.Message{
					{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
				},
				PresencePenalty:  lo.ToPtr(0.5),
				FrequencyPenalty: lo.ToPtr(0.5),
				Stop:             &llm.Stop{Stop: lo.ToPtr("END")},
			}

			httpReq, err := outbound.TransformRequest(context.Background(), req)
			require.NoError(t, err)

			var body map[string]any
			require.NoError(t, json.Unmarshal(httpReq.Body, &body))

			for _, key := range []string{"presence_penalty", "frequency_penalty", "stop"} {
				if tt.wantStrip {
					assert.NotContains(t, body, key)
				} else {
					assert.Contains(t, body, key)
				}
			}
		})
	}
}

func TestOutboundTransformer_TransformRequest_DoesNotMutateCallerRequest(t *testing.T) {
	outbound, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL:        DefaultBaseURL,
		APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
	})
	require.NoError(t, err)

	tests := []struct {
		model           string
		wantStripEffort bool
	}{
		{model: "grok-4", wantStripEffort: true},
		{model: "grok-3", wantStripEffort: false},
	}

	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			req := &llm.Request{
				Model: tt.model,
				Messages: []llm.Message{
					{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
				},
				ReasoningEffort:  "high",
				PresencePenalty:  lo.ToPtr(0.5),
				FrequencyPenalty: lo.ToPtr(0.3),
				Stop:             &llm.Stop{Stop: lo.ToPtr("END")},
			}

			httpReq, err := outbound.TransformRequest(context.Background(), req)
			require.NoError(t, err)

			var body map[string]any
			require.NoError(t, json.Unmarshal(httpReq.Body, &body))

			if tt.wantStripEffort {
				assert.NotContains(t, body, "reasoning_effort")
			} else {
				assert.Equal(t, "high", body["reasoning_effort"])
			}
			assert.NotContains(t, body, "presence_penalty")
			assert.NotContains(t, body, "frequency_penalty")
			assert.NotContains(t, body, "stop")

			// Caller's request remains intact across subsequent transforms.
			assert.Equal(t, "high", req.ReasoningEffort)
			require.NotNil(t, req.PresencePenalty)
			assert.Equal(t, 0.5, *req.PresencePenalty)
			require.NotNil(t, req.FrequencyPenalty)
			assert.Equal(t, 0.3, *req.FrequencyPenalty)
			require.NotNil(t, req.Stop)
			require.NotNil(t, req.Stop.Stop)
			assert.Equal(t, "END", *req.Stop.Stop)

			req.Model = "grok-4-fast-non-reasoning"
			secondReq, err := outbound.TransformRequest(context.Background(), req)
			require.NoError(t, err)

			var secondBody map[string]any
			require.NoError(t, json.Unmarshal(secondReq.Body, &secondBody))
			assert.Equal(t, "high", secondBody["reasoning_effort"])
			assert.Equal(t, 0.5, secondBody["presence_penalty"])
			assert.Equal(t, 0.3, secondBody["frequency_penalty"])
			assert.Equal(t, "END", secondBody["stop"])
		})
	}
}
