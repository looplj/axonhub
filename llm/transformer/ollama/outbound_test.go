package ollama

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

func TestTransformRequestPreservesImageURLParts(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	req, err := transformer.TransformRequest(context.Background(), &llm.Request{
		Model: "qwen3.5:4b-q4_K_M",
		Messages: []llm.Message{
			{
				Role: "user",
				Content: llm.MessageContent{
					MultipleContent: []llm.MessageContentPart{
						{
							Type: "text",
							Text: lo.ToPtr("OCR this image."),
						},
						{
							Type: "image_url",
							ImageURL: &llm.ImageURL{
								URL: "data:image/png;base64,Zm9v",
							},
						},
					},
				},
			},
		},
	})
	require.NoError(t, err)

	var got ChatRequest
	require.NoError(t, json.Unmarshal(req.Body, &got))
	require.Len(t, got.Messages, 1)
	require.Equal(t, "OCR this image.", got.Messages[0].Content)
	require.Equal(t, []string{"Zm9v"}, got.Messages[0].Images)
}

func TestTransformRequestMapsDeveloperRoleToSystem(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	text := func(role, content string) llm.Message {
		return llm.Message{Role: role, Content: llm.MessageContent{Content: lo.ToPtr(content)}}
	}

	llmReq := &llm.Request{
		Model: "llama3.2",
		Messages: []llm.Message{
			text("system", "You are helpful."),
			text("developer", "Answer in French."),
			text("user", "hi"),
			text("assistant", "salut"),
			text("developer", "Answer in German."),
			text("user", "hello"),
		},
	}

	req, err := transformer.TransformRequest(context.Background(), llmReq)
	require.NoError(t, err)

	var got ChatRequest
	require.NoError(t, json.Unmarshal(req.Body, &got))
	require.Equal(t, []ChatMessage{
		{Role: "system", Content: "You are helpful."},
		{Role: "system", Content: "Answer in French."},
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "salut"},
		{Role: "system", Content: "Answer in German."},
		{Role: "user", Content: "hello"},
	}, got.Messages)

	// The unified request is reused on retries, so it has to stay as it was.
	require.Equal(t, "developer", llmReq.Messages[1].Role)
}

func TestTransformRequestMapsOutputLimitToNumPredict(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	tests := []struct {
		name                string
		maxTokens           *int64
		maxCompletionTokens *int64
		want                int
	}{
		{name: "max_tokens", maxTokens: lo.ToPtr(int64(64)), want: 64},
		{name: "max_completion_tokens", maxCompletionTokens: lo.ToPtr(int64(64)), want: 64},
		{name: "max_tokens wins", maxTokens: lo.ToPtr(int64(32)), maxCompletionTokens: lo.ToPtr(int64(64)), want: 32},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := transformer.TransformRequest(context.Background(), &llm.Request{
				Model:               "qwen3",
				MaxTokens:           tt.maxTokens,
				MaxCompletionTokens: tt.maxCompletionTokens,
				Messages: []llm.Message{
					{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
				},
			})
			require.NoError(t, err)

			var got ChatRequest
			require.NoError(t, json.Unmarshal(req.Body, &got))
			require.NotNil(t, got.Options)
			require.NotNil(t, got.Options.NumPredict)
			require.Equal(t, tt.want, *got.Options.NumPredict)
		})
	}
}

func TestTransformRequestWithTools(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	tools := []llm.Tool{
		{
			Type: llm.ToolTypeFunction,
			Function: llm.Function{
				Name:        "get_current_weather",
				Description: "Get the current weather for a location",
				Parameters:  json.RawMessage(`{"type":"object","properties":{"location":{"type":"string"},"format":{"type":"string","enum":["celsius","fahrenheit"]}},"required":["location","format"]}`),
			},
		},
	}

	req, err := transformer.TransformRequest(context.Background(), &llm.Request{
		Model:  "qwen3",
		Tools:  tools,
		Stream: lo.ToPtr(false),
		Messages: []llm.Message{
			{
				Role: "user",
				Content: llm.MessageContent{
					Content: lo.ToPtr("What is the weather in Paris?"),
				},
			},
		},
	})
	require.NoError(t, err)

	var got ChatRequest
	require.NoError(t, json.Unmarshal(req.Body, &got))
	require.Len(t, got.Tools, 1)
	require.Equal(t, "function", got.Tools[0].Type)
	require.Equal(t, "get_current_weather", got.Tools[0].Function.Name)
}

func TestTransformRequestWithMessageToolCalls(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	req, err := transformer.TransformRequest(context.Background(), &llm.Request{
		Model: "qwen3",
		Messages: []llm.Message{
			{
				Role: "assistant",
				Content: llm.MessageContent{
					Content: lo.ToPtr(""),
				},
				ToolCalls: []llm.ToolCall{
					{
						ID:   "call-1",
						Type: "function",
						Function: llm.FunctionCall{
							Name:      "get_current_weather",
							Arguments: `{"location":"Paris","format":"celsius"}`,
						},
						Index: 0,
					},
				},
			},
			{
				Role:       "tool",
				Content:    llm.MessageContent{Content: lo.ToPtr("22°C")},
				ToolCallID: lo.ToPtr("call-1"),
			},
		},
	})
	require.NoError(t, err)

	var got ChatRequest
	require.NoError(t, json.Unmarshal(req.Body, &got))
	require.Len(t, got.Messages, 2)
	require.Len(t, got.Messages[0].ToolCalls, 1)
	require.Equal(t, "get_current_weather", got.Messages[0].ToolCalls[0].Function.Name)
	require.Equal(t, "Paris", got.Messages[0].ToolCalls[0].Function.Arguments["location"])
	require.Equal(t, "celsius", got.Messages[0].ToolCalls[0].Function.Arguments["format"])
}

func TestTransformRequestSetsToolNameOnToolResults(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	req, err := transformer.TransformRequest(context.Background(), &llm.Request{
		Model: "gemma4",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("Weather and time in Paris?")}},
			{
				Role:    "assistant",
				Content: llm.MessageContent{Content: lo.ToPtr("")},
				ToolCalls: []llm.ToolCall{
					{
						ID:       "call-1",
						Type:     "function",
						Function: llm.FunctionCall{Name: "get_current_weather", Arguments: `{"location":"Paris"}`},
						Index:    0,
					},
					{
						ID:       "call-2",
						Type:     "function",
						Function: llm.FunctionCall{Name: "get_current_time", Arguments: `{"timezone":"Europe/Paris"}`},
						Index:    1,
					},
				},
			},
			{
				Role:       "tool",
				Content:    llm.MessageContent{Content: lo.ToPtr("22°C")},
				ToolCallID: lo.ToPtr("call-1"),
			},
			{
				Role:         "tool",
				Content:      llm.MessageContent{Content: lo.ToPtr("14:05")},
				ToolCallID:   lo.ToPtr("call-2"),
				ToolCallName: lo.ToPtr("get_current_time"),
			},
		},
	})
	require.NoError(t, err)

	var got struct {
		Messages []struct {
			ToolName   string `json:"tool_name"`
			ToolCallID string `json:"tool_call_id"`
			ToolCalls  []struct {
				ID string `json:"id"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(req.Body, &got))
	require.Len(t, got.Messages, 4)
	require.Empty(t, got.Messages[0].ToolName)
	require.Empty(t, got.Messages[1].ToolName)
	require.Len(t, got.Messages[1].ToolCalls, 2)
	require.Equal(t, "call-1", got.Messages[1].ToolCalls[0].ID)
	require.Equal(t, "call-2", got.Messages[1].ToolCalls[1].ID)
	require.Equal(t, "get_current_weather", got.Messages[2].ToolName)
	require.Equal(t, "call-1", got.Messages[2].ToolCallID)
	require.Equal(t, "get_current_time", got.Messages[3].ToolName)
	require.Equal(t, "call-2", got.Messages[3].ToolCallID)
}

func TestTransformRequestWithMessageToolCallsEmptyArguments(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	req, err := transformer.TransformRequest(context.Background(), &llm.Request{
		Model: "qwen3",
		Messages: []llm.Message{
			{
				Role: "assistant",
				Content: llm.MessageContent{
					Content: lo.ToPtr(""),
				},
				ToolCalls: []llm.ToolCall{
					{
						ID:   "call-1",
						Type: "function",
						Function: llm.FunctionCall{
							Name:      "noop",
							Arguments: "",
						},
						Index: 0,
					},
				},
			},
		},
	})
	require.NoError(t, err)

	var got ChatRequest
	require.NoError(t, json.Unmarshal(req.Body, &got))
	require.Len(t, got.Messages, 1)
	require.Len(t, got.Messages[0].ToolCalls, 1)
	require.Equal(t, "noop", got.Messages[0].ToolCalls[0].Function.Name)
}

func TestTransformResponseWithToolCalls(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	respBody := `{"model":"qwen3","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_current_weather","arguments":{"location":"Paris","format":"celsius"}}}]},"done":true,"done_reason":"stop","prompt_eval_count":10,"eval_count":5}`

	resp, err := transformer.TransformResponse(context.Background(), &httpclient.Response{
		Body: []byte(respBody),
	})
	require.NoError(t, err)
	require.Len(t, resp.Choices, 1)
	require.Len(t, resp.Choices[0].Message.ToolCalls, 1)
	require.Equal(t, "get_current_weather", resp.Choices[0].Message.ToolCalls[0].Function.Name)
	require.JSONEq(t, `{"location":"Paris","format":"celsius"}`, resp.Choices[0].Message.ToolCalls[0].Function.Arguments)
}

func TestTransformResponseWithToolCallsSetsFinishReason(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	respBody := `{"model":"qwen3","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_current_weather","arguments":{"location":"Paris","format":"celsius"}}}]},"done":true,"done_reason":"stop","prompt_eval_count":10,"eval_count":5}`

	resp, err := transformer.TransformResponse(context.Background(), &httpclient.Response{
		Body: []byte(respBody),
	})
	require.NoError(t, err)
	require.Len(t, resp.Choices, 1)
	require.Equal(t, "tool_calls", *resp.Choices[0].FinishReason)
}

func TestTransformStreamChunkWithToolCalls(t *testing.T) {
	ollamaTransformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	transformer, ok := ollamaTransformer.(*OutboundTransformer)
	require.True(t, ok)

	eventData := `{"model":"qwen3","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_current_weather","arguments":{"location":"Paris","format":"celsius"}}}]},"done":true,"done_reason":"stop","prompt_eval_count":10,"eval_count":5}`

	resp, err := transformer.TransformStreamChunk(context.Background(), &httpclient.StreamEvent{
		Data: []byte(eventData),
	})
	require.NoError(t, err)
	require.Len(t, resp.Choices, 1)
	require.Len(t, resp.Choices[0].Delta.ToolCalls, 1)
	require.Equal(t, "get_current_weather", resp.Choices[0].Delta.ToolCalls[0].Function.Name)
	require.JSONEq(t, `{"location":"Paris","format":"celsius"}`, resp.Choices[0].Delta.ToolCalls[0].Function.Arguments)
}

func TestTransformStreamChunkWithToolCallsSetsFinishReason(t *testing.T) {
	ollamaTransformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	transformer, ok := ollamaTransformer.(*OutboundTransformer)
	require.True(t, ok)

	eventData := `{"model":"qwen3","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_current_weather","arguments":{"location":"Paris","format":"celsius"}}}]},"done":true,"done_reason":"stop","prompt_eval_count":10,"eval_count":5}`

	resp, err := transformer.TransformStreamChunk(context.Background(), &httpclient.StreamEvent{
		Data: []byte(eventData),
	})
	require.NoError(t, err)
	require.Len(t, resp.Choices, 1)
	require.Equal(t, "tool_calls", *resp.Choices[0].FinishReason)
}

func TestTransformStreamAssignsDistinctToolCallIndexAcrossChunks(t *testing.T) {
	ollamaTransformer, err := NewOutboundTransformerWithConfig(&Config{BaseURL: "http://localhost:11434"})
	require.NoError(t, err)

	transformer, ok := ollamaTransformer.(*OutboundTransformer)
	require.True(t, ok)

	chunks := []*httpclient.StreamEvent{
		{Data: []byte(`{"model":"qwen3","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"location":"Paris"}}}]},"done":false}`)},
		{Data: []byte(`{"model":"qwen3","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_time","arguments":{"tz":"CET"}}}]},"done":true,"done_reason":"stop"}`)},
	}

	out, err := transformer.TransformStream(context.Background(), nil, streams.SliceStream(chunks))
	require.NoError(t, err)

	var calls []llm.ToolCall

	for out.Next() {
		calls = append(calls, out.Current().Choices[0].Delta.ToolCalls...)
	}

	require.NoError(t, out.Err())
	require.Len(t, calls, 2)
	require.Equal(t, 0, calls[0].Index)
	require.Equal(t, 1, calls[1].Index)
	require.NotEqual(t, calls[0].ID, calls[1].ID)
}

func TestTransformStreamFinishReasonOnlyOnDoneChunk(t *testing.T) {
	ollamaTransformer, err := NewOutboundTransformerWithConfig(&Config{BaseURL: "http://localhost:11434"})
	require.NoError(t, err)

	transformer, ok := ollamaTransformer.(*OutboundTransformer)
	require.True(t, ok)

	chunks := []*httpclient.StreamEvent{
		{Data: []byte(`{"model":"qwen3","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"location":"Paris"}}}]},"done":false}`)},
		{Data: []byte(`{"model":"qwen3","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop"}`)},
	}

	out, err := transformer.TransformStream(context.Background(), nil, streams.SliceStream(chunks))
	require.NoError(t, err)

	var finishes []*string

	for out.Next() {
		finishes = append(finishes, out.Current().Choices[0].FinishReason)
	}

	require.NoError(t, out.Err())
	require.Len(t, finishes, 2)
	require.Nil(t, finishes[0], "finish_reason must not be sent before the done chunk")
	require.NotNil(t, finishes[1])
	require.Equal(t, "tool_calls", *finishes[1])
}

func TestAggregateStreamChunksKeepsToolCallsFromAllChunks(t *testing.T) {
	ollamaTransformer, err := NewOutboundTransformerWithConfig(&Config{BaseURL: "http://localhost:11434"})
	require.NoError(t, err)

	transformer, ok := ollamaTransformer.(*OutboundTransformer)
	require.True(t, ok)

	chunks := []*httpclient.StreamEvent{
		{Data: []byte(`{"model":"qwen3","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"location":"Paris"}}}]},"done":false}`)},
		{Data: []byte(`{"model":"qwen3","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_time","arguments":{"tz":"CET"}}}]},"done":true,"done_reason":"stop"}`)},
	}

	body, _, err := transformer.AggregateStreamChunks(context.Background(), nil, chunks)
	require.NoError(t, err)

	var resp llm.Response
	require.NoError(t, json.Unmarshal(body, &resp))
	require.Len(t, resp.Choices, 1)

	calls := resp.Choices[0].Message.ToolCalls
	require.Len(t, calls, 2)
	require.Equal(t, "get_weather", calls[0].Function.Name)
	require.Equal(t, "get_time", calls[1].Function.Name)
	require.NotEqual(t, calls[0].ID, calls[1].ID)
}

func TestTransformRequestMapsSeedAndPenalties(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	req, err := transformer.TransformRequest(context.Background(), &llm.Request{
		Model:            "qwen3.5:4b-q4_K_M",
		Messages:         []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
		Seed:             lo.ToPtr(int64(42)),
		FrequencyPenalty: lo.ToPtr(0.5),
		PresencePenalty:  lo.ToPtr(0.25),
	})
	require.NoError(t, err)

	var body map[string]any
	require.NoError(t, json.Unmarshal(req.Body, &body))

	opts, ok := body["options"].(map[string]any)
	require.True(t, ok, "options must be present")
	require.EqualValues(t, 42, opts["seed"])
	require.EqualValues(t, 0.5, opts["frequency_penalty"])
	require.EqualValues(t, 0.25, opts["presence_penalty"])
}

func TestTransformRequestMapsResponseFormat(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	tests := []struct {
		name           string
		responseFormat *llm.ResponseFormat
		want           string
	}{
		{name: "no response_format"},
		{name: "text", responseFormat: &llm.ResponseFormat{Type: "text"}},
		{name: "json_object", responseFormat: &llm.ResponseFormat{Type: "json_object"}, want: `"json"`},
		{
			name: "json_schema",
			responseFormat: &llm.ResponseFormat{
				Type:       "json_schema",
				JSONSchema: json.RawMessage(`{"name":"city","strict":true,"schema":{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}}`),
			},
			want: `{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`,
		},
		{
			name:           "json_schema without schema",
			responseFormat: &llm.ResponseFormat{Type: "json_schema", JSONSchema: json.RawMessage(`{"name":"city"}`)},
			want:           `"json"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := transformer.TransformRequest(context.Background(), &llm.Request{
				Model:          "qwen3",
				ResponseFormat: tt.responseFormat,
				Messages: []llm.Message{
					{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
				},
			})
			require.NoError(t, err)

			var raw map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(req.Body, &raw))

			got, ok := raw["format"]
			if tt.want == "" {
				require.False(t, ok, "format should be omitted, got %s", got)
				return
			}

			require.True(t, ok)
			require.JSONEq(t, tt.want, string(got))
		})
	}
}

func TestTransformRequestMapsReasoningEffortNoneToThink(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	tests := []struct {
		name   string
		effort string
		want   string
	}{
		{name: "no reasoning_effort"},
		{name: "none disables thinking", effort: llm.ReasoningEffortNone, want: `false`},
		{name: "minimal", effort: llm.ReasoningEffortMinimal},
		{name: "high", effort: llm.ReasoningEffortHigh},
		{name: "xhigh", effort: llm.ReasoningEffortXHigh},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := transformer.TransformRequest(context.Background(), &llm.Request{
				Model:           "qwen3",
				ReasoningEffort: tt.effort,
				Messages: []llm.Message{
					{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
				},
			})
			require.NoError(t, err)

			var raw map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(req.Body, &raw))

			got, ok := raw["think"]
			if tt.want == "" {
				require.False(t, ok, "think should be omitted, got %s", got)
				return
			}

			require.True(t, ok)
			require.JSONEq(t, tt.want, string(got))
		})
	}
}

func TestToolResultName(t *testing.T) {
	call := func(id, name string) llm.ToolCall {
		return llm.ToolCall{ID: id, Type: "function", Function: llm.FunctionCall{Name: name}}
	}
	previous := []llm.Message{
		{Role: "assistant", ToolCalls: []llm.ToolCall{call("call-1", "get_current_weather")}},
		{Role: "tool", ToolCallID: lo.ToPtr("call-1")},
		{Role: "assistant", ToolCalls: []llm.ToolCall{call("call-1", "get_current_time")}},
	}

	tests := []struct {
		name string
		msg  llm.Message
		want string
	}{
		{
			name: "explicit name without a matching call",
			msg:  llm.Message{Role: "tool", ToolCallID: lo.ToPtr("call-9"), ToolCallName: lo.ToPtr("lookup")},
			want: "lookup",
		},
		{
			name: "explicit name wins over the call found by ID",
			msg:  llm.Message{Role: "tool", ToolCallID: lo.ToPtr("call-1"), ToolCallName: lo.ToPtr("lookup")},
			want: "lookup",
		},
		{
			name: "reused ID resolves to the most recent call",
			msg:  llm.Message{Role: "tool", ToolCallID: lo.ToPtr("call-1")},
			want: "get_current_time",
		},
		{
			name: "unknown ID",
			msg:  llm.Message{Role: "tool", ToolCallID: lo.ToPtr("call-9")},
			want: "",
		},
		{
			name: "no ID and no name",
			msg:  llm.Message{Role: "tool"},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, toolResultName(previous, tt.msg))
		})
	}
}

func TestTransformRequestSendsAssistantThinkingInHistory(t *testing.T) {
	transformer, err := NewOutboundTransformerWithConfig(&Config{
		BaseURL: "http://localhost:11434",
	})
	require.NoError(t, err)

	req, err := transformer.TransformRequest(context.Background(), &llm.Request{
		Model: "qwen3",
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("Weather in Paris?")}},
			{
				Role:             "assistant",
				Content:          llm.MessageContent{Content: lo.ToPtr("")},
				ReasoningContent: lo.ToPtr("I should call the weather tool."),
				ToolCalls: []llm.ToolCall{
					{
						ID:       "call-1",
						Type:     "function",
						Function: llm.FunctionCall{Name: "get_current_weather", Arguments: `{"location":"Paris"}`},
					},
				},
			},
			{
				Role:             "tool",
				Content:          llm.MessageContent{Content: lo.ToPtr("22°C")},
				ToolCallID:       lo.ToPtr("call-1"),
				ReasoningContent: lo.ToPtr("not an assistant turn"),
			},
			{Role: "assistant", Content: llm.MessageContent{Content: lo.ToPtr("It is 22°C.")}},
		},
	})
	require.NoError(t, err)

	var got struct {
		Messages []map[string]any `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(req.Body, &got))
	require.Len(t, got.Messages, 4)
	require.Equal(t, "I should call the weather tool.", got.Messages[1]["thinking"])
	require.NotContains(t, got.Messages[0], "thinking")
	require.NotContains(t, got.Messages[2], "thinking")
	require.NotContains(t, got.Messages[3], "thinking")
}
