package gemini

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/internal/pkg/xtest"
	geminioai "github.com/looplj/axonhub/llm/transformer/gemini/openai"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

// =============================================================================
// Basic Tests for convertGeminiToLLMRequest
// =============================================================================

func TestConvertGeminiToLLMRequest_Basic(t *testing.T) {
	tests := []struct {
		name     string
		input    *GenerateContentRequest
		validate func(t *testing.T, result *llm.Request)
	}{
		{
			name: "simple text request",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Hello, Gemini!"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					MaxOutputTokens: 1024,
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result)
				require.Equal(t, llm.APIFormatGeminiContents, result.APIFormat)
				require.Len(t, result.Messages, 1)
				require.Equal(t, "user", result.Messages[0].Role)
				require.Equal(t, "Hello, Gemini!", *result.Messages[0].Content.Content)
				require.Equal(t, int64(1024), *result.MaxTokens)
			},
		},
		{
			name: "request with system instruction",
			input: &GenerateContentRequest{
				SystemInstruction: &Content{
					Parts: []*Part{
						{Text: "You are a helpful assistant."},
					},
				},
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Hello!"},
						},
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Len(t, result.Messages, 2)
				require.Equal(t, "system", result.Messages[0].Role)
				require.Equal(t, "You are a helpful assistant.", *result.Messages[0].Content.Content)
				require.Equal(t, "user", result.Messages[1].Role)
			},
		},
		{
			name: "request with generation config",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Test"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					MaxOutputTokens:  2048,
					Temperature:      lo.ToPtr(0.7),
					TopP:             lo.ToPtr(0.9),
					PresencePenalty:  lo.ToPtr(0.5),
					FrequencyPenalty: lo.ToPtr(0.3),
					Seed:             lo.ToPtr(int64(42)),
					StopSequences:    []string{"END", "STOP"},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Equal(t, int64(2048), *result.MaxTokens)
				require.InDelta(t, 0.7, *result.Temperature, 0.01)
				require.InDelta(t, 0.9, *result.TopP, 0.01)
				require.InDelta(t, 0.5, *result.PresencePenalty, 0.01)
				require.InDelta(t, 0.3, *result.FrequencyPenalty, 0.01)
				require.Equal(t, int64(42), *result.Seed)
				require.NotNil(t, result.Stop)
				require.Equal(t, []string{"END", "STOP"}, result.Stop.MultipleStop)
			},
		},
		{
			name: "request with single stop sequence",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Test"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					StopSequences: []string{"END"},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result.Stop)
				require.Equal(t, "END", *result.Stop.Stop)
			},
		},
		{
			name: "request with thinking config",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Solve this problem"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					MaxOutputTokens: 4096,
					ThinkingConfig: &ThinkingConfig{
						IncludeThoughts: true,
						ThinkingBudget:  lo.ToPtr(int64(8192)),
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Equal(t, "medium", result.ReasoningEffort)
				require.NotEmpty(t, result.ExtraBody)

				var extra geminioai.ExtraBody

				err := json.Unmarshal(result.ExtraBody, &extra)
				require.NoError(t, err)
				require.NotNil(t, extra.Google)
				require.NotNil(t, extra.Google.ThinkingConfig)
				require.True(t, extra.Google.ThinkingConfig.IncludeThoughts)
				require.Empty(t, extra.Google.ThinkingConfig.ThinkingLevel)
				require.NotNil(t, extra.Google.ThinkingConfig.ThinkingBudget)
				require.NotNil(t, extra.Google.ThinkingConfig.ThinkingBudget.IntValue)
				require.Equal(t, 8192, *extra.Google.ThinkingConfig.ThinkingBudget.IntValue)
			},
		},
		{
			name: "request with thinking config low budget",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Quick question"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					ThinkingConfig: &ThinkingConfig{
						IncludeThoughts: true,
						ThinkingBudget:  lo.ToPtr(int64(512)),
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Equal(t, "low", result.ReasoningEffort)
			},
		},
		{
			name: "request with thinking config high budget",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Complex problem"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					ThinkingConfig: &ThinkingConfig{
						IncludeThoughts: true,
						ThinkingBudget:  lo.ToPtr(int64(32768)),
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Equal(t, "high", result.ReasoningEffort)
			},
		},
		{
			name: "request with thinking config no budget",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Question"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					ThinkingConfig: &ThinkingConfig{
						IncludeThoughts: true,
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				// Summaries alone do not select an effort.
				require.Empty(t, result.ReasoningEffort)
				require.Nil(t, result.ReasoningBudget)

				var extra geminioai.ExtraBody
				require.NoError(t, json.Unmarshal(result.ExtraBody, &extra))
				require.True(t, extra.Google.ThinkingConfig.IncludeThoughts)
			},
		},
		{
			name: "request with thinking config and budget preservation",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Question"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					ThinkingConfig: &ThinkingConfig{
						IncludeThoughts: true,
						ThinkingBudget:  lo.ToPtr(int64(5000)),
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Equal(t, "medium", result.ReasoningEffort)
				require.NotNil(t, result.ReasoningBudget)
				require.Equal(t, int64(5000), *result.ReasoningBudget)
			},
		},
		{
			name: "request with thinking level priority - high level",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Complex question"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					ThinkingConfig: &ThinkingConfig{
						IncludeThoughts: true,
						ThinkingLevel:   "high",
						ThinkingBudget:  lo.ToPtr(int64(1024)), // Budget is low, but level should take priority
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Equal(t, "high", result.ReasoningEffort) // Should use level, not budget
				require.NotNil(t, result.ReasoningBudget)
				require.Equal(t, int64(1024), *result.ReasoningBudget) // Budget should be preserved
				require.NotEmpty(t, result.ExtraBody)

				var extra geminioai.ExtraBody

				err := json.Unmarshal(result.ExtraBody, &extra)
				require.NoError(t, err)
				require.NotNil(t, extra.Google)
				require.NotNil(t, extra.Google.ThinkingConfig)
				require.True(t, extra.Google.ThinkingConfig.IncludeThoughts)
				require.Equal(t, "high", extra.Google.ThinkingConfig.ThinkingLevel)
				require.NotNil(t, extra.Google.ThinkingConfig.ThinkingBudget)
				require.NotNil(t, extra.Google.ThinkingConfig.ThinkingBudget.IntValue)
				require.Equal(t, 1024, *extra.Google.ThinkingConfig.ThinkingBudget.IntValue)
			},
		},
		{
			name: "request with thinking level priority - low level",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Simple question"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					ThinkingConfig: &ThinkingConfig{
						IncludeThoughts: true,
						ThinkingLevel:   "low",
						ThinkingBudget:  lo.ToPtr(int64(32768)), // Budget is high, but level should take priority
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Equal(t, "low", result.ReasoningEffort) // Should use level, not budget
				require.NotNil(t, result.ReasoningBudget)
				require.Equal(t, int64(32768), *result.ReasoningBudget) // Budget should be preserved
			},
		},
		{
			name: "request with thinking level only - no budget",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Question"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					ThinkingConfig: &ThinkingConfig{
						IncludeThoughts: true,
						ThinkingLevel:   "high",
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Equal(t, "high", result.ReasoningEffort)
				require.Nil(t, result.ReasoningBudget) // No budget provided
				require.NotEmpty(t, result.ExtraBody)

				var extra geminioai.ExtraBody

				err := json.Unmarshal(result.ExtraBody, &extra)
				require.NoError(t, err)
				require.NotNil(t, extra.Google)
				require.NotNil(t, extra.Google.ThinkingConfig)
				require.True(t, extra.Google.ThinkingConfig.IncludeThoughts)
				require.Equal(t, "high", extra.Google.ThinkingConfig.ThinkingLevel)
				require.Nil(t, extra.Google.ThinkingConfig.ThinkingBudget)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := convertGeminiToLLMRequest(tt.input)
			require.NoError(t, err)
			tt.validate(t, result)
		})
	}
}

func TestConvertGeminiToLLMRequest_AudioInput(t *testing.T) {
	input := &GenerateContentRequest{
		Contents: []*Content{
			{
				Role: "user",
				Parts: []*Part{
					{
						InlineData: &Blob{
							MIMEType: "audio/wav",
							Data:     "UklGRiQAAABXQVZF",
						},
					},
				},
			},
		},
	}

	result, err := convertGeminiToLLMRequest(input)
	require.NoError(t, err)
	require.Len(t, result.Messages, 1)
	require.Len(t, result.Messages[0].Content.MultipleContent, 1)
	require.Equal(t, "input_audio", result.Messages[0].Content.MultipleContent[0].Type)
	require.NotNil(t, result.Messages[0].Content.MultipleContent[0].InputAudio)
	require.Equal(t, "wav", result.Messages[0].Content.MultipleContent[0].InputAudio.Format)
	require.Equal(t, "UklGRiQAAABXQVZF", result.Messages[0].Content.MultipleContent[0].InputAudio.Data)
}

func TestConvertGeminiContentToLLMMessage_VideoFileData(t *testing.T) {
	content := &Content{
		Role: "user",
		Parts: []*Part{
			{
				FileData: &FileData{
					FileURI:  "https://example.com/example.mp4",
					MIMEType: "video/mp4",
				},
			},
		},
	}

	msg, err := convertGeminiContentToLLMMessage(content, nil)
	require.NoError(t, err)
	require.NotNil(t, msg)
	require.Len(t, msg.Content.MultipleContent, 1)
	require.Equal(t, "video_url", msg.Content.MultipleContent[0].Type)
	require.NotNil(t, msg.Content.MultipleContent[0].VideoURL)
	require.Equal(t, "https://example.com/example.mp4", msg.Content.MultipleContent[0].VideoURL.URL)
}

func TestConvertGeminiToLLMRequest_ResponseFormat(t *testing.T) {
	tests := []struct {
		name     string
		input    *GenerateContentRequest
		validate func(t *testing.T, result *llm.Request)
	}{
		{
			name: "request with ResponseSchema converts to json_schema",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Generate JSON"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					ResponseSchema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"age":{"type":"integer"}}}`),
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result.ResponseFormat)
				require.Equal(t, "json_schema", result.ResponseFormat.Type)
				require.NotNil(t, result.ResponseFormat.JSONSchema)

				var wrapper struct {
					Name   string          `json:"name"`
					Schema json.RawMessage `json:"schema"`
				}
				require.NoError(t, json.Unmarshal(result.ResponseFormat.JSONSchema, &wrapper))
				require.Equal(t, "gemini_response", wrapper.Name)
				require.JSONEq(t, `{"type":"object","properties":{"name":{"type":"string"},"age":{"type":"integer"}}}`, string(wrapper.Schema))
			},
		},
		{
			name: "request with ResponseSchema lowercases Gemini SDK types",
			input: &GenerateContentRequest{
				Contents: []*Content{{
					Role:  "user",
					Parts: []*Part{{Text: "Generate JSON"}},
				}},
				GenerationConfig: &GenerationConfig{
					ResponseSchema: json.RawMessage(`{
						"type": "OBJECT",
						"properties": {
							"name": {"type": "STRING", "nullable": true},
							"tags": {"type": "ARRAY", "items": {"type": "STRING", "enum": ["A", "B"]}}
						},
						"required": ["name"],
						"propertyOrdering": ["name", "tags"]
					}`),
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result.ResponseFormat)
				require.Equal(t, "json_schema", result.ResponseFormat.Type)

				var wrapper struct {
					Schema json.RawMessage `json:"schema"`
				}
				require.NoError(t, json.Unmarshal(result.ResponseFormat.JSONSchema, &wrapper))
				require.JSONEq(t, `{
					"type": "object",
					"properties": {
						"name": {"type": "string", "nullable": true},
						"tags": {"type": "array", "items": {"type": "string", "enum": ["A", "B"]}}
					},
					"required": ["name"],
					"propertyOrdering": ["name", "tags"]
				}`, string(wrapper.Schema))
			},
		},
		{
			name: "request with ResponseJsonSchema adds OpenAI schema name",
			input: &GenerateContentRequest{
				Contents: []*Content{{
					Role:  "user",
					Parts: []*Part{{Text: "Generate JSON"}},
				}},
				GenerationConfig: &GenerationConfig{
					ResponseJsonSchema: json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"}}}`),
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result.ResponseFormat)

				var wrapper struct {
					Name   string          `json:"name"`
					Schema json.RawMessage `json:"schema"`
				}
				require.NoError(t, json.Unmarshal(result.ResponseFormat.JSONSchema, &wrapper))
				require.Equal(t, "gemini_response", wrapper.Name)
				require.JSONEq(t, `{"type":"object","properties":{"answer":{"type":"string"}}}`, string(wrapper.Schema))
			},
		},
		{
			name: "request with ResponseMIMEType application/json converts to json_object",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Generate JSON"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					ResponseMIMEType: "application/json",
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result.ResponseFormat)
				require.Equal(t, "json_object", result.ResponseFormat.Type)
				require.Nil(t, result.ResponseFormat.JSONSchema)
			},
		},
		{
			name: "request with ResponseSchema takes priority over ResponseMIMEType",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Generate JSON"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					ResponseMIMEType: "application/json",
					ResponseSchema:   json.RawMessage(`{"type":"object"}`),
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result.ResponseFormat)
				require.Equal(t, "json_schema", result.ResponseFormat.Type)
				require.NotNil(t, result.ResponseFormat.JSONSchema)
			},
		},
		{
			name: "request without ResponseSchema or JSON MIME type has no ResponseFormat",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Hello"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					MaxOutputTokens: 1024,
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Nil(t, result.ResponseFormat)
			},
		},
		{
			name: "request with text/plain MIME type has no ResponseFormat",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Hello"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					ResponseMIMEType: "text/plain",
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Nil(t, result.ResponseFormat)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := convertGeminiToLLMRequest(tt.input)
			require.NoError(t, err)
			tt.validate(t, result)
		})
	}
}

func TestLowercaseGeminiSchemaTypes(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "nested types",
			input:    `{"type":"OBJECT","properties":{"tags":{"type":"ARRAY","items":{"type":"STRING"}}}}`,
			expected: `{"type":"object","properties":{"tags":{"type":"array","items":{"type":"string"}}}}`,
		},
		{
			name:     "empty schema is not turned into true",
			input:    `{}`,
			expected: `{}`,
		},
		{
			name:     "null is not turned into false",
			input:    `null`,
			expected: `null`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.JSONEq(t, tt.expected, string(lowercaseGeminiSchemaTypes(json.RawMessage(tt.input))))
		})
	}
}

func TestConvertGeminiToLLMRequest_Tools(t *testing.T) {
	tests := []struct {
		name     string
		input    *GenerateContentRequest
		validate func(t *testing.T, result *llm.Request)
	}{
		{
			name: "request with tools",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "What's the weather?"},
						},
					},
				},
				Tools: []*Tool{
					{
						FunctionDeclarations: []*FunctionDeclaration{
							{
								Name:        "get_weather",
								Description: "Get weather information",
								Parameters:  json.RawMessage(`{"type":"object","properties":{"location":{"type":"string"}}}`),
							},
						},
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Len(t, result.Tools, 1)
				require.Equal(t, "function", result.Tools[0].Type)
				require.Equal(t, "get_weather", result.Tools[0].Function.Name)
				require.Equal(t, "Get weather information", result.Tools[0].Function.Description)
			},
		},
		{
			name: "request with multiple tools",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Help me"},
						},
					},
				},
				Tools: []*Tool{
					{
						FunctionDeclarations: []*FunctionDeclaration{
							{
								Name:        "tool1",
								Description: "First tool",
							},
							{
								Name:        "tool2",
								Description: "Second tool",
							},
						},
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Len(t, result.Tools, 2)
				require.Equal(t, "tool1", result.Tools[0].Function.Name)
				require.Equal(t, "tool2", result.Tools[1].Function.Name)
			},
		},
		{
			name: "request with google search and code execution tools",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Search and run"},
						},
					},
				},
				Tools: []*Tool{
					{GoogleSearch: &GoogleSearch{}},
					{CodeExecution: &CodeExecution{}},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Len(t, result.Tools, 2)
				require.Equal(t, llm.ToolTypeGoogleSearch, result.Tools[0].Type)
				require.NotNil(t, result.Tools[0].Google)
				require.NotNil(t, result.Tools[0].Google.Search)
				require.Equal(t, llm.ToolTypeGoogleCodeExecution, result.Tools[1].Type)
				require.NotNil(t, result.Tools[1].Google)
				require.NotNil(t, result.Tools[1].Google.CodeExecution)
			},
		},
		{
			name: "request with url context tool",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Fetch URL content"},
						},
					},
				},
				Tools: []*Tool{
					{UrlContext: &UrlContext{}},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Len(t, result.Tools, 1)
				require.Equal(t, llm.ToolTypeGoogleUrlContext, result.Tools[0].Type)
				require.NotNil(t, result.Tools[0].Google)
				require.NotNil(t, result.Tools[0].Google.UrlContext)
			},
		},
		{
			name: "request with all grounding tools",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Use all tools"},
						},
					},
				},
				Tools: []*Tool{
					{GoogleSearch: &GoogleSearch{}},
					{CodeExecution: &CodeExecution{}},
					{UrlContext: &UrlContext{}},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Len(t, result.Tools, 3)
				require.Equal(t, llm.ToolTypeGoogleSearch, result.Tools[0].Type)
				require.Equal(t, llm.ToolTypeGoogleCodeExecution, result.Tools[1].Type)
				require.Equal(t, llm.ToolTypeGoogleUrlContext, result.Tools[2].Type)
			},
		},
		{
			name: "request with tool config AUTO",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Test"},
						},
					},
				},
				ToolConfig: &ToolConfig{
					FunctionCallingConfig: &FunctionCallingConfig{
						Mode: "AUTO",
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result.ToolChoice)
				require.Equal(t, "auto", *result.ToolChoice.ToolChoice)
			},
		},
		{
			name: "request with tool config NONE",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Test"},
						},
					},
				},
				ToolConfig: &ToolConfig{
					FunctionCallingConfig: &FunctionCallingConfig{
						Mode: "NONE",
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result.ToolChoice)
				require.Equal(t, "none", *result.ToolChoice.ToolChoice)
			},
		},
		{
			name: "request with tool config ANY",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Test"},
						},
					},
				},
				ToolConfig: &ToolConfig{
					FunctionCallingConfig: &FunctionCallingConfig{
						Mode: "ANY",
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result.ToolChoice)
				require.Equal(t, "required", *result.ToolChoice.ToolChoice)
			},
		},
		{
			name: "request with tool config ANY with specific function",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Test"},
						},
					},
				},
				ToolConfig: &ToolConfig{
					FunctionCallingConfig: &FunctionCallingConfig{
						Mode:                 "ANY",
						AllowedFunctionNames: []string{"specific_function"},
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result.ToolChoice)
				require.NotNil(t, result.ToolChoice.NamedToolChoice)
				require.Equal(t, "function", result.ToolChoice.NamedToolChoice.Type)
				require.Equal(t, "specific_function", result.ToolChoice.NamedToolChoice.Function.Name)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := convertGeminiToLLMRequest(tt.input)
			require.NoError(t, err)
			tt.validate(t, result)
		})
	}
}

func TestConvertGeminiContentToLLMMessage(t *testing.T) {
	tests := []struct {
		name     string
		input    *Content
		validate func(t *testing.T, result *llm.Message)
	}{
		{
			name:  "nil content",
			input: nil,
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.Nil(t, result)
			},
		},
		{
			name: "empty parts",
			input: &Content{
				Role:  "user",
				Parts: []*Part{},
			},
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.Nil(t, result)
			},
		},
		{
			name: "text content",
			input: &Content{
				Role: "user",
				Parts: []*Part{
					{Text: "Hello"},
				},
			},
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.NotNil(t, result)
				require.Equal(t, "user", result.Role)
				require.Equal(t, "Hello", *result.Content.Content)
			},
		},
		{
			name: "model role conversion",
			input: &Content{
				Role: "model",
				Parts: []*Part{
					{Text: "Response"},
				},
			},
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.Equal(t, "assistant", result.Role)
			},
		},
		{
			name: "thinking content",
			input: &Content{
				Role: "model",
				Parts: []*Part{
					{Text: "Let me think...", Thought: true},
					{Text: "The answer is 42"},
				},
			},
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.NotNil(t, result.ReasoningContent)
				require.Equal(t, "Let me think...", *result.ReasoningContent)
				require.Equal(t, "The answer is 42", *result.Content.Content)
			},
		},
		{
			name: "inline data (image)",
			input: &Content{
				Role: "user",
				Parts: []*Part{
					{
						InlineData: &Blob{
							MIMEType: "image/jpeg",
							Data:     "base64data",
						},
					},
				},
			},
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.Len(t, result.Content.MultipleContent, 1)
				require.Equal(t, "image_url", result.Content.MultipleContent[0].Type)
				require.Equal(t, "data:image/jpeg;base64,base64data", result.Content.MultipleContent[0].ImageURL.URL)
			},
		},
		{
			name: "file data",
			input: &Content{
				Role: "user",
				Parts: []*Part{
					{
						FileData: &FileData{
							MIMEType: "image/png",
							FileURI:  "gs://bucket/file.png",
						},
					},
				},
			},
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.Len(t, result.Content.MultipleContent, 1)
				require.Equal(t, "image_url", result.Content.MultipleContent[0].Type)
				require.Equal(t, "gs://bucket/file.png", result.Content.MultipleContent[0].ImageURL.URL)
			},
		},
		{
			name: "function call",
			input: &Content{
				Role: "model",
				Parts: []*Part{
					{
						FunctionCall: &FunctionCall{
							ID:   "call_123",
							Name: "get_weather",
							Args: map[string]any{"location": "NYC"},
						},
					},
				},
			},
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.Len(t, result.ToolCalls, 1)
				require.Equal(t, "call_123", result.ToolCalls[0].ID)
				require.Equal(t, "function", result.ToolCalls[0].Type)
				require.Equal(t, "get_weather", result.ToolCalls[0].Function.Name)
				require.Contains(t, result.ToolCalls[0].Function.Arguments, "NYC")
			},
		},
		{
			name: "function response",
			input: &Content{
				Role: "user",
				Parts: []*Part{
					{
						FunctionResponse: &FunctionResponse{
							ID:       "call_123",
							Name:     "get_weather",
							Response: map[string]any{"temperature": 72},
						},
					},
				},
			},
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.Equal(t, "tool", result.Role)
				require.Equal(t, "call_123", *result.ToolCallID)
				require.Contains(t, *result.Content.Content, "72")
			},
		},
		{
			name: "multiple text parts",
			input: &Content{
				Role: "user",
				Parts: []*Part{
					{Text: "First part"},
					{Text: "Second part"},
				},
			},
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.Len(t, result.Content.MultipleContent, 2)
				require.Equal(t, "text", result.Content.MultipleContent[0].Type)
				require.Equal(t, "First part", *result.Content.MultipleContent[0].Text)
				require.Equal(t, "Second part", *result.Content.MultipleContent[1].Text)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := convertGeminiContentToLLMMessage(tt.input, nil)
			require.NoError(t, err)
			tt.validate(t, result)
		})
	}
}

func TestConvertGeminiContentToLLMMessages_MultipleFunctionResponses(t *testing.T) {
	messages, err := convertGeminiContentToLLMMessages(&Content{
		Role: "user",
		Parts: []*Part{
			{Text: "Tool results:"},
			{FunctionResponse: &FunctionResponse{
				ID:       "call_alpha",
				Name:     "tool_alpha",
				Response: map[string]any{"value": 1},
			}},
			{FunctionResponse: &FunctionResponse{
				ID:       "call_beta",
				Name:     "tool_beta",
				Response: map[string]any{"value": 2},
			}},
			{Text: "Continue."},
		},
	}, nil)
	require.NoError(t, err)
	require.Len(t, messages, 4)

	require.Equal(t, "user", messages[0].Role)
	require.Equal(t, "Tool results:", lo.FromPtr(messages[0].Content.Content))
	require.Equal(t, "tool", messages[1].Role)
	require.Equal(t, "call_alpha", lo.FromPtr(messages[1].ToolCallID))
	require.JSONEq(t, `{"value":1}`, lo.FromPtr(messages[1].Content.Content))
	require.Equal(t, "tool", messages[2].Role)
	require.Equal(t, "call_beta", lo.FromPtr(messages[2].ToolCallID))
	require.JSONEq(t, `{"value":2}`, lo.FromPtr(messages[2].Content.Content))
	require.Equal(t, "user", messages[3].Role)
	require.Equal(t, "Continue.", lo.FromPtr(messages[3].Content.Content))
}

func TestConvertGeminiContentToLLMMessage_ThoughtSignature(t *testing.T) {
	tests := []struct {
		name     string
		input    *Content
		validate func(t *testing.T, result *llm.Message)
	}{
		{
			name: "function call with thought signature",
			input: &Content{
				Role: "model",
				Parts: []*Part{
					{
						FunctionCall: &FunctionCall{
							ID:   "call_001",
							Name: "check_flight",
							Args: map[string]any{"flight": "AA100"},
						},
						ThoughtSignature: "signature_A",
					},
				},
			},
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.NotNil(t, result)
				require.NotNil(t, result.ReasoningSignature)
				require.Equal(t, "signature_A", *result.ReasoningSignature)
				require.Len(t, result.ToolCalls, 1)
				tc := result.ToolCalls[0]
				require.Equal(t, "call_001", tc.ID)
				require.Equal(t, "check_flight", tc.Function.Name)
				require.NotNil(t, tc.TransformerMetadata)
				require.Equal(
					t,
					"signature_A",
					tc.TransformerMetadata[transformerMetadataKeyGoogleThoughtSignature],
				)
			},
		},
		{
			name: "parallel function calls - only first has signature",
			input: &Content{
				Role: "model",
				Parts: []*Part{
					{
						FunctionCall: &FunctionCall{
							ID:   "call_paris",
							Name: "get_weather",
							Args: map[string]any{"location": "Paris"},
						},
						ThoughtSignature: "signature_parallel",
					},
					{
						FunctionCall: &FunctionCall{
							ID:   "call_london",
							Name: "get_weather",
							Args: map[string]any{"location": "London"},
						},
					},
				},
			},
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.NotNil(t, result.ReasoningSignature)
				require.Equal(t, "signature_parallel", *result.ReasoningSignature)
				require.Len(t, result.ToolCalls, 2)

				// First call should have signature
				tc1 := result.ToolCalls[0]
				require.Equal(t, "call_paris", tc1.ID)
				require.NotNil(t, tc1.TransformerMetadata)
				require.Equal(
					t,
					"signature_parallel",
					tc1.TransformerMetadata[transformerMetadataKeyGoogleThoughtSignature],
				)

				// Second call should not have signature
				tc2 := result.ToolCalls[1]
				require.Equal(t, "call_london", tc2.ID)
				require.Nil(t, tc2.TransformerMetadata)
			},
		},
		{
			name: "function call with already prefixed thought signature",
			input: &Content{
				Role: "model",
				Parts: []*Part{
					{
						FunctionCall: &FunctionCall{
							ID:   "call_003",
							Name: "check_weather",
							Args: map[string]any{"city": "Tokyo"},
						},
						ThoughtSignature: "signature_prefixed",
					},
				},
			},
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.NotNil(t, result)
				require.NotNil(t, result.ReasoningSignature)
				require.Equal(t, "signature_prefixed", *result.ReasoningSignature)
				decoded := shared.DecodeGeminiThoughtSignature(result.ReasoningSignature)
				require.Nil(t, decoded)
				require.Len(t, result.ToolCalls, 1)
				require.Equal(t, "call_003", result.ToolCalls[0].ID)
				require.NotNil(t, result.ToolCalls[0].TransformerMetadata)
				require.Equal(
					t,
					"signature_prefixed",
					result.ToolCalls[0].TransformerMetadata[transformerMetadataKeyGoogleThoughtSignature],
				)
			},
		},
		{
			name: "function call without signature",
			input: &Content{
				Role: "model",
				Parts: []*Part{
					{
						FunctionCall: &FunctionCall{
							ID:   "call_002",
							Name: "get_weather",
							Args: map[string]any{"location": "NYC"},
						},
					},
				},
			},
			validate: func(t *testing.T, result *llm.Message) {
				t.Helper()
				require.Nil(t, result.ReasoningSignature)
				require.Len(t, result.ToolCalls, 1)
				tc := result.ToolCalls[0]
				require.Equal(t, "call_002", tc.ID)
				require.Nil(t, tc.TransformerMetadata)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := convertGeminiContentToLLMMessage(tt.input, nil)
			require.NoError(t, err)
			tt.validate(t, result)
		})
	}
}

func TestConvertLLMChoiceToGeminiCandidate_ThoughtSignature(t *testing.T) {
	tests := []struct {
		name     string
		input    *llm.Choice
		validate func(t *testing.T, result *Candidate)
	}{
		{
			name: "tool call with prefixed thought signature",
			input: &llm.Choice{
				Index: 0,
				Message: &llm.Message{
					Role:               "assistant",
					ReasoningSignature: shared.EncodeGeminiThoughtSignature(lo.ToPtr("signature_prefixed")),
					ToolCalls: []llm.ToolCall{
						{
							ID:   "call_001",
							Type: "function",
							Function: llm.FunctionCall{
								Name:      "check_flight",
								Arguments: `{"flight":"AA100"}`,
							},
						},
					},
				},
			},
			validate: func(t *testing.T, result *Candidate) {
				t.Helper()
				require.NotNil(t, result)
				require.NotNil(t, result.Content)
				require.Len(t, result.Content.Parts, 1)
				require.Equal(t, "signature_prefixed", result.Content.Parts[0].ThoughtSignature)
			},
		},
		{
			name: "tool call with thought signature",
			input: &llm.Choice{
				Index: 0,
				Message: &llm.Message{
					Role:               "assistant",
					ReasoningSignature: shared.EncodeGeminiThoughtSignature(lo.ToPtr("signature_A")),
					ToolCalls: []llm.ToolCall{
						{
							ID:   "call_001",
							Type: "function",
							Function: llm.FunctionCall{
								Name:      "check_flight",
								Arguments: `{"flight":"AA100"}`,
							},
						},
					},
				},
			},
			validate: func(t *testing.T, result *Candidate) {
				t.Helper()
				require.NotNil(t, result)
				require.NotNil(t, result.Content)
				require.Len(t, result.Content.Parts, 1)
				require.NotNil(t, result.Content.Parts[0].FunctionCall)
				require.Equal(t, "check_flight", result.Content.Parts[0].FunctionCall.Name)
				require.Equal(t, "signature_A", result.Content.Parts[0].ThoughtSignature)
			},
		},
		{
			name: "multiple tool calls - only first has signature",
			input: &llm.Choice{
				Index: 0,
				Message: &llm.Message{
					Role:               "assistant",
					ReasoningSignature: shared.EncodeGeminiThoughtSignature(lo.ToPtr("signature_A")),
					ToolCalls: []llm.ToolCall{
						{
							ID:   "call_001",
							Type: "function",
							Function: llm.FunctionCall{
								Name:      "check_flight",
								Arguments: `{"flight":"AA100"}`,
							},
						},
						{
							ID:   "call_002",
							Type: "function",
							Function: llm.FunctionCall{
								Name:      "book_taxi",
								Arguments: `{"time":"10 AM"}`,
							},
						},
					},
				},
			},
			validate: func(t *testing.T, result *Candidate) {
				t.Helper()
				require.NotNil(t, result)
				require.Len(t, result.Content.Parts, 2)

				require.Equal(t, "check_flight", result.Content.Parts[0].FunctionCall.Name)
				require.Equal(t, "signature_A", result.Content.Parts[0].ThoughtSignature)

				require.Equal(t, "book_taxi", result.Content.Parts[1].FunctionCall.Name)
				require.Empty(t, result.Content.Parts[1].ThoughtSignature)
			},
		},
		{
			name: "multiple tool calls with per-tool thought signature metadata",
			input: &llm.Choice{
				Index: 0,
				Message: &llm.Message{
					Role: "assistant",
					ToolCalls: []llm.ToolCall{
						{
							ID:   "call_001",
							Type: "function",
							Function: llm.FunctionCall{
								Name:      "check_flight",
								Arguments: `{"flight":"AA100"}`,
							},
						},
						{
							ID:   "call_002",
							Type: "function",
							Function: llm.FunctionCall{
								Name:      "book_taxi",
								Arguments: `{"time":"10 AM"}`,
							},
							TransformerMetadata: map[string]any{
								transformerMetadataKeyGoogleThoughtSignature: "signature_tool_2",
							},
						},
					},
				},
			},
			validate: func(t *testing.T, result *Candidate) {
				t.Helper()
				require.NotNil(t, result)
				require.Len(t, result.Content.Parts, 2)
				require.Empty(t, result.Content.Parts[0].ThoughtSignature)
				require.Equal(t, "signature_tool_2", result.Content.Parts[1].ThoughtSignature)
			},
		},
		{
			name: "tool call with non-gemini reasoning signature keeps thought signature empty",
			input: &llm.Choice{
				Index: 0,
				Message: &llm.Message{
					Role:               "assistant",
					ReasoningSignature: lo.ToPtr("encrypted_data"),
					ToolCalls: []llm.ToolCall{
						{
							ID:   "call_001",
							Type: "function",
							Function: llm.FunctionCall{
								Name:      "get_weather",
								Arguments: `{"location":"NYC"}`,
							},
						},
					},
				},
			},
			validate: func(t *testing.T, result *Candidate) {
				t.Helper()
				require.NotNil(t, result)
				require.Len(t, result.Content.Parts, 1)
				require.Equal(t, "encrypted_data", result.Content.Parts[0].ThoughtSignature)
			},
		},
		{
			name: "tool call without signature",
			input: &llm.Choice{
				Index: 0,
				Message: &llm.Message{
					Role: "assistant",
					ToolCalls: []llm.ToolCall{
						{
							ID:   "call_001",
							Type: "function",
							Function: llm.FunctionCall{
								Name:      "get_weather",
								Arguments: `{"location":"NYC"}`,
							},
						},
					},
				},
			},
			validate: func(t *testing.T, result *Candidate) {
				t.Helper()
				require.NotNil(t, result)
				require.Len(t, result.Content.Parts, 1)
				require.NotNil(t, result.Content.Parts[0].FunctionCall)
				require.Empty(t, result.Content.Parts[0].ThoughtSignature)
			},
		},
		{
			name: "parallel tool calls without signature keep thought signatures empty",
			input: &llm.Choice{
				Index: 0,
				Message: &llm.Message{
					Role: "assistant",
					ToolCalls: []llm.ToolCall{
						{
							ID:   "call_paris",
							Type: "function",
							Function: llm.FunctionCall{
								Name:      "get_weather",
								Arguments: `{"location":"Paris"}`,
							},
						},
						{
							ID:   "call_london",
							Type: "function",
							Function: llm.FunctionCall{
								Name:      "get_weather",
								Arguments: `{"location":"London"}`,
							},
						},
					},
				},
			},
			validate: func(t *testing.T, result *Candidate) {
				t.Helper()
				require.NotNil(t, result)
				require.Len(t, result.Content.Parts, 2)
				require.Empty(t, result.Content.Parts[0].ThoughtSignature)
				require.Empty(t, result.Content.Parts[1].ThoughtSignature)
			},
		},
		{
			name: "reasoning signature without parts is preserved",
			input: &llm.Choice{
				Index: 0,
				Message: &llm.Message{
					Role:               "assistant",
					ReasoningSignature: shared.EncodeGeminiThoughtSignature(lo.ToPtr("signature_without_parts")),
				},
			},
			validate: func(t *testing.T, result *Candidate) {
				t.Helper()
				require.NotNil(t, result)
				require.NotNil(t, result.Content)
				require.Len(t, result.Content.Parts, 1)
				require.Equal(t, "signature_without_parts", result.Content.Parts[0].ThoughtSignature)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := convertLLMChoiceToGeminiCandidate(tt.input, false)
			tt.validate(t, result)
		})
	}
}

// =============================================================================
// Basic Tests for convertLLMToGeminiResponse
// =============================================================================

func TestConvertLLMToGeminiResponse_Basic(t *testing.T) {
	tests := []struct {
		name     string
		input    *llm.Response
		validate func(t *testing.T, result *GenerateContentResponse)
	}{
		{
			name: "simple response",
			input: &llm.Response{
				ID:    "resp_123",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Hello!"),
							},
						},
						FinishReason: lo.ToPtr("stop"),
					},
				},
			},
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.Equal(t, "resp_123", result.ResponseID)
				require.Equal(t, "gemini-2.5-flash", result.ModelVersion)
				require.Len(t, result.Candidates, 1)
				require.Equal(t, "model", result.Candidates[0].Content.Role)
				require.Len(t, result.Candidates[0].Content.Parts, 1)
				require.Equal(t, "Hello!", result.Candidates[0].Content.Parts[0].Text)
				require.Equal(t, "STOP", result.Candidates[0].FinishReason)
			},
		},
		{
			name: "response with thinking",
			input: &llm.Response{
				ID:    "resp_think",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role:             "assistant",
							ReasoningContent: lo.ToPtr("Let me think..."),
							Content: llm.MessageContent{
								Content: lo.ToPtr("The answer is 42"),
							},
						},
					},
				},
			},
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.Len(t, result.Candidates[0].Content.Parts, 2)
				require.True(t, result.Candidates[0].Content.Parts[0].Thought)
				require.Equal(t, "Let me think...", result.Candidates[0].Content.Parts[0].Text)
				require.False(t, result.Candidates[0].Content.Parts[1].Thought)
				require.Equal(t, "The answer is 42", result.Candidates[0].Content.Parts[1].Text)
			},
		},
		{
			name: "response with tool calls",
			input: &llm.Response{
				ID:    "resp_tool",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("I'll check the weather"),
							},
							ToolCalls: []llm.ToolCall{
								{
									ID:   "call_001",
									Type: "function",
									Function: llm.FunctionCall{
										Name:      "get_weather",
										Arguments: `{"location":"NYC"}`,
									},
								},
							},
						},
					},
				},
			},
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.Len(t, result.Candidates[0].Content.Parts, 2)
				require.Equal(t, "I'll check the weather", result.Candidates[0].Content.Parts[0].Text)
				require.NotNil(t, result.Candidates[0].Content.Parts[1].FunctionCall)
				require.Equal(t, "call_001", result.Candidates[0].Content.Parts[1].FunctionCall.ID)
				require.Equal(t, "get_weather", result.Candidates[0].Content.Parts[1].FunctionCall.Name)
				require.Equal(t, "NYC", result.Candidates[0].Content.Parts[1].FunctionCall.Args["location"])
			},
		},
		{
			name: "response with usage",
			input: &llm.Response{
				ID:    "resp_usage",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Response"),
							},
						},
					},
				},
				Usage: &llm.Usage{
					PromptTokens:     100,
					CompletionTokens: 50,
					TotalTokens:      150,
					PromptTokensDetails: &llm.PromptTokensDetails{
						CachedTokens: 20,
					},
					CompletionTokensDetails: &llm.CompletionTokensDetails{
						ReasoningTokens: 30,
					},
				},
			},
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.NotNil(t, result.UsageMetadata)
				require.Equal(t, int64(100), result.UsageMetadata.PromptTokenCount)
				require.Equal(t, int64(20), result.UsageMetadata.CandidatesTokenCount)
				require.Equal(t, int64(150), result.UsageMetadata.TotalTokenCount)
				require.Equal(t, int64(20), result.UsageMetadata.CachedContentTokenCount)
				require.Equal(t, int64(30), result.UsageMetadata.ThoughtsTokenCount)
			},
		},
		{
			name: "response with multiple content parts",
			input: &llm.Response{
				ID:    "resp_multi",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								MultipleContent: []llm.MessageContentPart{
									{Type: "text", Text: lo.ToPtr("First part")},
									{Type: "text", Text: lo.ToPtr("Second part")},
								},
							},
						},
					},
				},
			},
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.Len(t, result.Candidates[0].Content.Parts, 2)
				require.Equal(t, "First part", result.Candidates[0].Content.Parts[0].Text)
				require.Equal(t, "Second part", result.Candidates[0].Content.Parts[1].Text)
			},
		},
		{
			name: "response with delta instead of message",
			input: &llm.Response{
				ID:    "resp_delta",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Delta: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Streaming content"),
							},
						},
					},
				},
			},
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.Len(t, result.Candidates[0].Content.Parts, 1)
				require.Equal(t, "Streaming content", result.Candidates[0].Content.Parts[0].Text)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := convertLLMToGeminiResponse(tt.input, false)
			tt.validate(t, result)
		})
	}
}

func TestConvertLLMToGeminiResponse_FinishReasons(t *testing.T) {
	finishReasons := map[string]string{
		"stop":           "STOP",
		"length":         "MAX_TOKENS",
		"content_filter": "SAFETY",
		"tool_calls":     "STOP",
		"unknown":        "STOP",
	}

	for llmReason, expectedGeminiReason := range finishReasons {
		t.Run("finish_reason_"+llmReason, func(t *testing.T) {
			input := &llm.Response{
				ID:    "resp_finish",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Test"),
							},
						},
						FinishReason: lo.ToPtr(llmReason),
					},
				},
			}

			result := convertLLMToGeminiResponse(input, false)
			require.Equal(t, expectedGeminiReason, result.Candidates[0].FinishReason)
		})
	}
}

// =============================================================================
// Testdata Tests
// =============================================================================

func TestConvertGeminiToLLMRequest_Testdata(t *testing.T) {
	testCases := []struct {
		name         string
		geminiFile   string
		validateFunc func(t *testing.T, result *llm.Request)
	}{
		{
			name:       "simple request",
			geminiFile: "gemini-simple.request.json",
			validateFunc: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Len(t, result.Messages, 1)
				require.Equal(t, "user", result.Messages[0].Role)
				require.Equal(t, "Output 1-20, 5 each line", *result.Messages[0].Content.Content)
				require.Equal(t, int64(4096), *result.MaxTokens)
				require.Equal(t, "low", result.ReasoningEffort)
			},
		},
		{
			name:       "tools request",
			geminiFile: "gemini-tools.request.json",
			validateFunc: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Len(t, result.Messages, 1)
				require.Equal(t, "What is the weather in San Francisco, CA?", *result.Messages[0].Content.Content)
				require.Len(t, result.Tools, 2)
				require.Equal(t, "get_coordinates", result.Tools[0].Function.Name)
				require.Equal(t, "get_weather", result.Tools[1].Function.Name)
			},
		},
		{
			name:       "thinking request",
			geminiFile: "gemini-thinking.request.json",
			validateFunc: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Len(t, result.Messages, 3)
				require.Equal(t, "user", result.Messages[0].Role)
				require.Equal(t, "assistant", result.Messages[1].Role)
				require.NotNil(t, result.Messages[1].ReasoningContent)
				require.Contains(t, *result.Messages[1].ReasoningContent, "25 * 47")
				require.Equal(t, "user", result.Messages[2].Role)
				require.Equal(t, "high", result.ReasoningEffort) // ThinkingLevel "high" takes priority
			},
		},
		{
			name:       "tool result request",
			geminiFile: "gemini-tool-result.request.json",
			validateFunc: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.Len(t, result.Messages, 3)
				require.Equal(t, "user", result.Messages[0].Role)
				require.Equal(
					t,
					"I need help with some calculations and weather information for my trip planning. What's 100 / 4 and what's the weather in Tokyo?",
					*result.Messages[0].Content.Content,
				)

				// Check assistant message with tool calls
				require.Equal(t, "assistant", result.Messages[1].Role)
				require.Equal(t, "I'll help you with both calculations and weather information for your trip planning.", *result.Messages[1].Content.Content)
				require.Len(t, result.Messages[1].ToolCalls, 2)
				require.Equal(t, "call_00_IMEgeiAgajAZ47qX9hzSnjBP", result.Messages[1].ToolCalls[0].ID)
				require.Equal(t, "calculate", result.Messages[1].ToolCalls[0].Function.Name)
				require.Equal(t, "call_01_nyJz54P3fg9880GPr8O2QvER", result.Messages[1].ToolCalls[1].ID)
				require.Equal(t, "get_current_weather", result.Messages[1].ToolCalls[1].Function.Name)

				// Check tool response message with ID completion
				require.Equal(t, "tool", result.Messages[2].Role)
				require.Equal(t, "call_00_IMEgeiAgajAZ47qX9hzSnjBP", *result.Messages[2].ToolCallID)
				require.Equal(t, "calculate", *result.Messages[2].ToolCallName)
				require.Contains(t, *result.Messages[2].Content.Content, "25")

				// Check tools
				require.Len(t, result.Tools, 2)
				require.Equal(t, "calculate", result.Tools[0].Function.Name)
				require.Equal(t, "get_current_weather", result.Tools[1].Function.Name)

				// Check temperature
				require.InDelta(t, 0.7, *result.Temperature, 0.01)
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var geminiReq GenerateContentRequest

			err := xtest.LoadTestData(t, tc.geminiFile, &geminiReq)
			require.NoError(t, err)

			result, err := convertGeminiToLLMRequest(&geminiReq)
			require.NoError(t, err)
			tc.validateFunc(t, result)
		})
	}
}

func TestConvertGeminiToLLMResponse_Testdata(t *testing.T) {
	testCases := []struct {
		name         string
		geminiFile   string
		validateFunc func(t *testing.T, result *llm.Response)
	}{
		{
			name:       "simple response",
			geminiFile: "gemini-simple.response.json",
			validateFunc: func(t *testing.T, result *llm.Response) {
				t.Helper()
				require.Equal(t, "G34qaY30KYSk0-kPkIX5UA", result.ID)
				require.Equal(t, "gemini-2.5-flash", result.Model)
				require.Len(t, result.Choices, 1)
				require.NotNil(t, result.Choices[0].Message.ReasoningContent)
				require.Contains(t, *result.Choices[0].Message.ReasoningContent, "Organizing Numbers")
				require.Contains(t, *result.Choices[0].Message.Content.Content, "1 2 3 4 5")
			},
		},
		{
			name:       "tools response",
			geminiFile: "gemini-tools.response.json",
			validateFunc: func(t *testing.T, result *llm.Response) {
				t.Helper()
				require.Equal(t, "tools-response-001", result.ID)
				require.Len(t, result.Choices, 1)
				require.Len(t, result.Choices[0].Message.ToolCalls, 1)
				require.Equal(t, "get_coordinates", result.Choices[0].Message.ToolCalls[0].Function.Name)
			},
		},
		{
			name:       "thinking response",
			geminiFile: "gemini-thinking.response.json",
			validateFunc: func(t *testing.T, result *llm.Response) {
				t.Helper()
				require.Equal(t, "thinking-response-001", result.ID)
				require.Len(t, result.Choices, 1)
				require.NotNil(t, result.Choices[0].Message.ReasoningContent)
				require.Contains(t, *result.Choices[0].Message.ReasoningContent, "1175 by 3")
				require.Contains(t, *result.Choices[0].Message.Content.Content, "3525")
				require.NotNil(t, result.Usage)
				require.NotNil(t, result.Usage.CompletionTokensDetails)
				require.Equal(t, int64(100), result.Usage.CompletionTokensDetails.ReasoningTokens)
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var geminiResp GenerateContentResponse

			err := xtest.LoadTestData(t, tc.geminiFile, &geminiResp)
			require.NoError(t, err)

			result := convertGeminiToLLMResponse(&geminiResp, false)
			tc.validateFunc(t, result)
		})
	}
}

// =============================================================================
// Round-trip Tests
// =============================================================================

func TestRoundTrip_GeminiRequest_ToLLM_BackToGemini(t *testing.T) {
	testCases := []struct {
		name       string
		geminiFile string
	}{
		{
			name:       "simple request round trip",
			geminiFile: "gemini-simple.request.json",
		},
		{
			name:       "tools request round trip",
			geminiFile: "gemini-tools.request.json",
		},
		{
			name:       "thinking request round trip",
			geminiFile: "gemini-thinking.request.json",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var originalGemini GenerateContentRequest

			err := xtest.LoadTestData(t, tc.geminiFile, &originalGemini)
			require.NoError(t, err)

			// Convert Gemini -> LLM
			llmReq, err := convertGeminiToLLMRequest(&originalGemini)
			require.NoError(t, err)

			// Convert LLM -> Gemini
			convertedGemini := convertLLMToGeminiRequest(llmReq)

			// Verify key fields are preserved
			require.Equal(t, len(originalGemini.Contents), len(convertedGemini.Contents))

			// Verify system instruction
			if originalGemini.SystemInstruction != nil {
				require.NotNil(t, convertedGemini.SystemInstruction)
			}

			// Verify tools
			if len(originalGemini.Tools) > 0 {
				require.NotEmpty(t, convertedGemini.Tools)

				originalToolCount := 0
				for _, tool := range originalGemini.Tools {
					originalToolCount += len(tool.FunctionDeclarations)
				}

				convertedToolCount := 0
				for _, tool := range convertedGemini.Tools {
					convertedToolCount += len(tool.FunctionDeclarations)
				}

				require.Equal(t, originalToolCount, convertedToolCount)
			}

			// Verify generation config
			if originalGemini.GenerationConfig != nil {
				require.NotNil(t, convertedGemini.GenerationConfig)

				if originalGemini.GenerationConfig.MaxOutputTokens > 0 {
					require.Equal(t, originalGemini.GenerationConfig.MaxOutputTokens, convertedGemini.GenerationConfig.MaxOutputTokens)
				}
			}
		})
	}
}

func TestRoundTrip_GeminiResponse_ToLLM_BackToGemini(t *testing.T) {
	testCases := []struct {
		name       string
		geminiFile string
	}{
		{
			name:       "simple response round trip",
			geminiFile: "gemini-simple.response.json",
		},
		{
			name:       "tools response round trip",
			geminiFile: "gemini-tools.response.json",
		},
		{
			name:       "thinking response round trip",
			geminiFile: "gemini-thinking.response.json",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Load original Gemini response
			data, err := os.ReadFile(filepath.Join("testdata", tc.geminiFile))
			require.NoError(t, err)

			var originalGemini GenerateContentResponse

			err = json.Unmarshal(data, &originalGemini)
			require.NoError(t, err)

			// Convert Gemini -> LLM (non-streaming)
			llmResp := convertGeminiToLLMResponse(&originalGemini, false)

			// Convert LLM -> Gemini (non-streaming)
			convertedGemini := convertLLMToGeminiResponse(llmResp, false)

			// Verify key fields are preserved
			require.Equal(t, originalGemini.ResponseID, convertedGemini.ResponseID)
			require.Equal(t, originalGemini.ModelVersion, convertedGemini.ModelVersion)
			require.Equal(t, len(originalGemini.Candidates), len(convertedGemini.Candidates))

			// Verify candidate content
			for i, originalCandidate := range originalGemini.Candidates {
				convertedCandidate := convertedGemini.Candidates[i]
				require.Equal(t, originalCandidate.Index, convertedCandidate.Index)

				if originalCandidate.Content != nil {
					require.NotNil(t, convertedCandidate.Content)
					require.Equal(t, "model", convertedCandidate.Content.Role)
				}
			}

			// Verify usage metadata
			if originalGemini.UsageMetadata != nil {
				require.NotNil(t, convertedGemini.UsageMetadata)
				require.Equal(t, originalGemini.UsageMetadata.PromptTokenCount, convertedGemini.UsageMetadata.PromptTokenCount)
				require.Equal(t, originalGemini.UsageMetadata.TotalTokenCount, convertedGemini.UsageMetadata.TotalTokenCount)
			}
		})
	}
}

func TestRoundTrip_LLMRequest_ToGemini_BackToLLM(t *testing.T) {
	testCases := []struct {
		name    string
		llmFile string
	}{
		{
			name:    "simple request round trip",
			llmFile: "llm-simple.request.json",
		},
		{
			name:    "tools request round trip",
			llmFile: "llm-tools.request.json",
		},
		{
			name:    "thinking request round trip",
			llmFile: "llm-thinking.request.json",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Load original LLM request
			data, err := os.ReadFile(filepath.Join("testdata", tc.llmFile))
			require.NoError(t, err)

			var originalLLM llm.Request

			err = json.Unmarshal(data, &originalLLM)
			require.NoError(t, err)

			// Convert LLM -> Gemini
			geminiReq := convertLLMToGeminiRequest(&originalLLM)

			// Convert Gemini -> LLM
			convertedLLM, err := convertGeminiToLLMRequest(geminiReq)
			require.NoError(t, err)

			// Verify key fields are preserved
			require.Equal(t, len(originalLLM.Messages), len(convertedLLM.Messages))

			// Verify max tokens
			if originalLLM.MaxTokens != nil {
				require.NotNil(t, convertedLLM.MaxTokens)
				require.Equal(t, *originalLLM.MaxTokens, *convertedLLM.MaxTokens)
			}

			// Verify tools
			require.Equal(t, len(originalLLM.Tools), len(convertedLLM.Tools))

			for i, originalTool := range originalLLM.Tools {
				require.Equal(t, originalTool.Function.Name, convertedLLM.Tools[i].Function.Name)
				require.Equal(t, originalTool.Function.Description, convertedLLM.Tools[i].Function.Description)
			}

			// Verify message roles
			for i, originalMsg := range originalLLM.Messages {
				require.Equal(t, originalMsg.Role, convertedLLM.Messages[i].Role)
			}
		})
	}
}

func TestRoundTrip_LLMResponse_ToGemini_BackToLLM(t *testing.T) {
	testCases := []struct {
		name    string
		llmFile string
	}{
		{
			name:    "simple response round trip",
			llmFile: "llm-simple.response.json",
		},
		{
			name:    "tools response round trip",
			llmFile: "llm-tools.response.json",
		},
		{
			name:    "thinking response round trip",
			llmFile: "llm-thinking.response.json",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Load original LLM response
			data, err := os.ReadFile(filepath.Join("testdata", tc.llmFile))
			require.NoError(t, err)

			var originalLLM llm.Response

			err = json.Unmarshal(data, &originalLLM)
			require.NoError(t, err)

			// Convert LLM -> Gemini (non-streaming)
			geminiResp := convertLLMToGeminiResponse(&originalLLM, false)

			// Convert Gemini -> LLM (non-streaming)
			convertedLLM := convertGeminiToLLMResponse(geminiResp, false)

			// Verify key fields are preserved
			require.Equal(t, originalLLM.ID, convertedLLM.ID)
			require.Equal(t, originalLLM.Model, convertedLLM.Model)
			require.Equal(t, len(originalLLM.Choices), len(convertedLLM.Choices))

			// Verify choice content
			for i, originalChoice := range originalLLM.Choices {
				convertedChoice := convertedLLM.Choices[i]
				require.Equal(t, originalChoice.Index, convertedChoice.Index)

				if originalChoice.Message != nil {
					require.NotNil(t, convertedChoice.Message)
					require.Equal(t, "assistant", convertedChoice.Message.Role)

					// Verify tool calls
					require.Equal(t, len(originalChoice.Message.ToolCalls), len(convertedChoice.Message.ToolCalls))

					for j, originalToolCall := range originalChoice.Message.ToolCalls {
						require.Equal(t, originalToolCall.Function.Name, convertedChoice.Message.ToolCalls[j].Function.Name)
					}
				}
			}

			// Verify usage
			if originalLLM.Usage != nil {
				require.NotNil(t, convertedLLM.Usage)
				require.Equal(t, originalLLM.Usage.PromptTokens, convertedLLM.Usage.PromptTokens)
				require.Equal(t, originalLLM.Usage.TotalTokens, convertedLLM.Usage.TotalTokens)
			}
		})
	}
}

func TestConvertLLMToGeminiResponse_CitationMetadataFallback(t *testing.T) {
	resp := convertLLMToGeminiResponse(&llm.Response{
		ID:    "resp_gemini_fallback",
		Model: "gemini-2.5-flash",
		Choices: []llm.Choice{{
			Message: &llm.Message{
				Role:    "assistant",
				Content: llm.MessageContent{Content: lo.ToPtr("Grounded answer")},
				Annotations: []llm.Annotation{{
					Type:        "url_citation",
					StartIndex:  lo.ToPtr(int64(0)),
					EndIndex:    lo.ToPtr(int64(8)),
					URLCitation: &llm.URLCitation{URL: "https://example.com/fallback", Title: "Fallback Source"},
				}},
			},
		}},
	}, false)

	require.Len(t, resp.Candidates, 1)
	require.Nil(t, resp.Candidates[0].GroundingMetadata)
	require.NotNil(t, resp.Candidates[0].CitationMetadata)
	require.Len(t, resp.Candidates[0].CitationMetadata.Citations, 1)
	require.Equal(t, "https://example.com/fallback", resp.Candidates[0].CitationMetadata.Citations[0].URI)
	require.Equal(t, "Fallback Source", resp.Candidates[0].CitationMetadata.Citations[0].Title)
	require.Equal(t, int64(0), resp.Candidates[0].CitationMetadata.Citations[0].StartIndex)
	require.Equal(t, int64(8), resp.Candidates[0].CitationMetadata.Citations[0].EndIndex)
}

func TestConvertLLMToGeminiResponse_GroundingMetadataTakesPrecedenceOverAnnotations(t *testing.T) {
	resp := convertLLMToGeminiResponse(&llm.Response{
		ID:    "resp_gemini_priority",
		Model: "gemini-2.5-flash",
		Choices: []llm.Choice{{
			Message: &llm.Message{
				Role:    "assistant",
				Content: llm.MessageContent{Content: lo.ToPtr("Grounded answer")},
				Annotations: []llm.Annotation{{
					Type:        "url_citation",
					URLCitation: &llm.URLCitation{URL: "https://example.com/ignore", Title: "Ignore Me"},
				}},
			},
			TransformerMetadata: map[string]any{
				TransformerMetadataKeyGroundingMetadata: &GroundingMetadata{WebSearchQueries: []string{"authoritative query"}},
			},
		}},
	}, false)

	require.Len(t, resp.Candidates, 1)
	require.NotNil(t, resp.Candidates[0].GroundingMetadata)
	require.Equal(t, []string{"authoritative query"}, resp.Candidates[0].GroundingMetadata.WebSearchQueries)
	require.Nil(t, resp.Candidates[0].CitationMetadata)
}

func TestConvertLLMToGeminiResponse_GroundingMetadata(t *testing.T) {
	tests := []struct {
		name     string
		input    *llm.Response
		isStream bool
		validate func(t *testing.T, result *GenerateContentResponse)
	}{
		{
			name: "response with grounding metadata - web search",
			input: &llm.Response{
				ID:    "resp_grounding",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Based on my search, here is the answer."),
							},
						},
						FinishReason: lo.ToPtr("stop"),
						TransformerMetadata: map[string]any{
							TransformerMetadataKeyGroundingMetadata: &GroundingMetadata{
								WebSearchQueries: []string{"latest news about AI"},
								GroundingChunks: []*GroundingChunk{
									{
										Web: &GroundingChunkWeb{
											URI:    "https://example.com/article1",
											Title:  "AI News Article",
											Domain: "example.com",
										},
									},
								},
								GroundingSupports: []*GroundingSupport{
									{
										Segment: &Segment{
											StartIndex: 0,
											EndIndex:   38,
											Text:       "Based on my search, here is the answer",
										},
										GroundingChunkIndices: []int32{0},
										ConfidenceScores:      []float32{0.95},
									},
								},
								SearchEntryPoint: &SearchEntryPoint{
									RenderedContent: "<div>Search results</div>",
								},
								RetrievalMetadata: &RetrievalMetadata{
									GoogleSearchDynamicRetrievalScore: 0.92,
								},
							},
						},
					},
				},
			},
			isStream: false,
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.Len(t, result.Candidates, 1)
				require.NotNil(t, result.Candidates[0].GroundingMetadata)

				gm := result.Candidates[0].GroundingMetadata
				require.Equal(t, []string{"latest news about AI"}, gm.WebSearchQueries)
				require.Len(t, gm.GroundingChunks, 1)
				require.Equal(t, "https://example.com/article1", gm.GroundingChunks[0].Web.URI)
				require.Equal(t, "AI News Article", gm.GroundingChunks[0].Web.Title)
				require.Len(t, gm.GroundingSupports, 1)
				require.Equal(t, []int32{0}, gm.GroundingSupports[0].GroundingChunkIndices)
				require.NotNil(t, gm.SearchEntryPoint)
				require.Equal(t, "<div>Search results</div>", gm.SearchEntryPoint.RenderedContent)
				require.NotNil(t, gm.RetrievalMetadata)
				require.InDelta(t, 0.92, gm.RetrievalMetadata.GoogleSearchDynamicRetrievalScore, 0.01)
			},
		},
		{
			name: "response with grounding metadata - retrieved context",
			input: &llm.Response{
				ID:    "resp_retrieval",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("According to the document..."),
							},
						},
						FinishReason: lo.ToPtr("stop"),
						TransformerMetadata: map[string]any{
							TransformerMetadataKeyGroundingMetadata: &GroundingMetadata{
								GroundingChunks: []*GroundingChunk{
									{
										RetrievedContext: &GroundingChunkRetrievedContext{
											URI:   "gs://bucket/document.pdf",
											Title: "Important Document",
											Text:  "Relevant excerpt from the document.",
										},
									},
								},
							},
						},
					},
				},
			},
			isStream: false,
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.NotNil(t, result.Candidates[0].GroundingMetadata)
				gm := result.Candidates[0].GroundingMetadata
				require.Len(t, gm.GroundingChunks, 1)
				require.NotNil(t, gm.GroundingChunks[0].RetrievedContext)
				require.Equal(t, "gs://bucket/document.pdf", gm.GroundingChunks[0].RetrievedContext.URI)
				require.Equal(t, "Important Document", gm.GroundingChunks[0].RetrievedContext.Title)
			},
		},
		{
			name: "response without grounding metadata",
			input: &llm.Response{
				ID:    "resp_no_grounding",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Simple response without grounding."),
							},
						},
						FinishReason: lo.ToPtr("stop"),
					},
				},
			},
			isStream: false,
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.Nil(t, result.Candidates[0].GroundingMetadata)
			},
		},
		{
			name: "streaming response with grounding metadata",
			input: &llm.Response{
				ID:    "resp_stream_grounding",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Delta: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Streaming chunk with grounding."),
							},
						},
						TransformerMetadata: map[string]any{
							TransformerMetadataKeyGroundingMetadata: &GroundingMetadata{
								WebSearchQueries: []string{"streaming search query"},
								GroundingChunks: []*GroundingChunk{
									{
										Web: &GroundingChunkWeb{
											URI:   "https://stream.example.com",
											Title: "Stream Source",
										},
									},
								},
							},
						},
					},
				},
			},
			isStream: true,
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.NotNil(t, result.Candidates[0].GroundingMetadata)
				gm := result.Candidates[0].GroundingMetadata
				require.Equal(t, []string{"streaming search query"}, gm.WebSearchQueries)
				require.Len(t, gm.GroundingChunks, 1)
				require.Equal(t, "https://stream.example.com", gm.GroundingChunks[0].Web.URI)
			},
		},
		{
			name: "multiple candidates with grounding metadata",
			input: &llm.Response{
				ID:    "resp_multi_candidates",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("First candidate response."),
							},
						},
						TransformerMetadata: map[string]any{
							TransformerMetadataKeyGroundingMetadata: &GroundingMetadata{
								WebSearchQueries: []string{"query for candidate 1"},
							},
						},
					},
					{
						Index: 1,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Second candidate response."),
							},
						},
						TransformerMetadata: map[string]any{
							TransformerMetadataKeyGroundingMetadata: &GroundingMetadata{
								WebSearchQueries: []string{"query for candidate 2"},
							},
						},
					},
				},
			},
			isStream: false,
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.Len(t, result.Candidates, 2)
				require.NotNil(t, result.Candidates[0].GroundingMetadata)
				require.NotNil(t, result.Candidates[1].GroundingMetadata)
				require.Equal(t, []string{"query for candidate 1"}, result.Candidates[0].GroundingMetadata.WebSearchQueries)
				require.Equal(t, []string{"query for candidate 2"}, result.Candidates[1].GroundingMetadata.WebSearchQueries)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := convertLLMToGeminiResponse(tt.input, tt.isStream)
			tt.validate(t, result)
		})
	}
}

// =============================================================================
// SafetySettings Tests
// =============================================================================

func TestConvertGeminiToLLMRequest_SafetySettings(t *testing.T) {
	tests := []struct {
		name     string
		input    *GenerateContentRequest
		validate func(t *testing.T, result *llm.Request)
	}{
		{
			name: "request with safety settings",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Hello, Gemini!"},
						},
					},
				},
				SafetySettings: []*SafetySetting{
					{
						Category:  "HARM_CATEGORY_HARASSMENT",
						Threshold: "BLOCK_LOW_AND_ABOVE",
					},
					{
						Category:  "HARM_CATEGORY_HATE_SPEECH",
						Threshold: "BLOCK_MEDIUM_AND_ABOVE",
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result)
				require.NotNil(t, result.TransformerMetadata)
				safetySettings := result.TransformerMetadata[TransformerMetadataKeySafetySettings].([]*SafetySetting)
				require.Len(t, safetySettings, 2)
				require.Equal(t, "HARM_CATEGORY_HARASSMENT", safetySettings[0].Category)
				require.Equal(t, "BLOCK_LOW_AND_ABOVE", safetySettings[0].Threshold)
				require.Equal(t, "HARM_CATEGORY_HATE_SPEECH", safetySettings[1].Category)
				require.Equal(t, "BLOCK_MEDIUM_AND_ABOVE", safetySettings[1].Threshold)
			},
		},
		{
			name: "request without safety settings",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Hello, Gemini!"},
						},
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result)
				require.Nil(t, result.TransformerMetadata)
			},
		},
		{
			name: "request with empty safety settings",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Hello, Gemini!"},
						},
					},
				},
				SafetySettings: []*SafetySetting{},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result)
				require.Nil(t, result.TransformerMetadata)
			},
		},
		{
			name: "request with all safety categories",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Hello, Gemini!"},
						},
					},
				},
				SafetySettings: []*SafetySetting{
					{
						Category:  "HARM_CATEGORY_HARASSMENT",
						Threshold: "BLOCK_NONE",
					},
					{
						Category:  "HARM_CATEGORY_HATE_SPEECH",
						Threshold: "BLOCK_LOW_AND_ABOVE",
					},
					{
						Category:  "HARM_CATEGORY_SEXUALLY_EXPLICIT",
						Threshold: "BLOCK_MEDIUM_AND_ABOVE",
					},
					{
						Category:  "HARM_CATEGORY_DANGEROUS_CONTENT",
						Threshold: "BLOCK_HIGH_AND_ABOVE",
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result)
				require.NotNil(t, result.TransformerMetadata)
				safetySettings := result.TransformerMetadata[TransformerMetadataKeySafetySettings].([]*SafetySetting)
				require.Len(t, safetySettings, 4)
				require.Equal(t, "HARM_CATEGORY_HARASSMENT", safetySettings[0].Category)
				require.Equal(t, "BLOCK_NONE", safetySettings[0].Threshold)
				require.Equal(t, "HARM_CATEGORY_HATE_SPEECH", safetySettings[1].Category)
				require.Equal(t, "BLOCK_LOW_AND_ABOVE", safetySettings[1].Threshold)
				require.Equal(t, "HARM_CATEGORY_SEXUALLY_EXPLICIT", safetySettings[2].Category)
				require.Equal(t, "BLOCK_MEDIUM_AND_ABOVE", safetySettings[2].Threshold)
				require.Equal(t, "HARM_CATEGORY_DANGEROUS_CONTENT", safetySettings[3].Category)
				require.Equal(t, "BLOCK_HIGH_AND_ABOVE", safetySettings[3].Threshold)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := convertGeminiToLLMRequest(tt.input)
			require.NoError(t, err)
			tt.validate(t, result)
		})
	}
}

func TestSafetySettingsStoredInMetadata(t *testing.T) {
	tests := []struct {
		name     string
		input    []*SafetySetting
		validate func(t *testing.T, result []*SafetySetting)
	}{
		{
			name: "store multiple safety settings in metadata",
			input: []*SafetySetting{
				{
					Category:  "HARM_CATEGORY_HARASSMENT",
					Threshold: "BLOCK_LOW_AND_ABOVE",
				},
				{
					Category:  "HARM_CATEGORY_HATE_SPEECH",
					Threshold: "BLOCK_MEDIUM_AND_ABOVE",
				},
			},
			validate: func(t *testing.T, result []*SafetySetting) {
				t.Helper()
				require.NotNil(t, result)
				require.Len(t, result, 2)
				require.Equal(t, "HARM_CATEGORY_HARASSMENT", result[0].Category)
				require.Equal(t, "BLOCK_LOW_AND_ABOVE", result[0].Threshold)
				require.Equal(t, "HARM_CATEGORY_HATE_SPEECH", result[1].Category)
				require.Equal(t, "BLOCK_MEDIUM_AND_ABOVE", result[1].Threshold)
			},
		},
		{
			name:  "store nil safety settings",
			input: nil,
			validate: func(t *testing.T, result []*SafetySetting) {
				t.Helper()
				require.Nil(t, result)
			},
		},
		{
			name:  "store empty safety settings",
			input: []*SafetySetting{},
			validate: func(t *testing.T, result []*SafetySetting) {
				t.Helper()
				require.Nil(t, result)
			},
		},
		{
			name: "store single safety setting",
			input: []*SafetySetting{
				{
					Category:  "HARM_CATEGORY_DANGEROUS_CONTENT",
					Threshold: "BLOCK_NONE",
				},
			},
			validate: func(t *testing.T, result []*SafetySetting) {
				t.Helper()
				require.NotNil(t, result)
				require.Len(t, result, 1)
				require.Equal(t, "HARM_CATEGORY_DANGEROUS_CONTENT", result[0].Category)
				require.Equal(t, "BLOCK_NONE", result[0].Threshold)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Simulate what inbound_convert.go does
			var metadata map[string]any
			if len(tt.input) > 0 {
				metadata = map[string]any{
					TransformerMetadataKeySafetySettings: tt.input,
				}
			}

			result := extractSafetySettingsFromMetadata(metadata)
			tt.validate(t, result)
		})
	}
}

// =============================================================================
// ImageConfig Tests
// =============================================================================

func TestConvertGeminiToLLMRequest_ImageConfig(t *testing.T) {
	tests := []struct {
		name     string
		input    *GenerateContentRequest
		validate func(t *testing.T, result *llm.Request)
	}{
		{
			name: "request with image config",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Generate an image"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					ImageConfig: &ImageConfig{
						AspectRatio: "16:9",
						ImageSize:   "2K",
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result)
				require.NotNil(t, result.TransformerMetadata)
				imageConfig := result.TransformerMetadata[TransformerMetadataKeyImageConfig].(*ImageConfig)
				require.NotNil(t, imageConfig)
				require.Equal(t, "16:9", imageConfig.AspectRatio)
				require.Equal(t, "2K", imageConfig.ImageSize)
			},
		},
		{
			name: "request without image config",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Hello, Gemini!"},
						},
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result)
				require.Nil(t, result.TransformerMetadata)
			},
		},
		{
			name: "request with nil image config",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Hello, Gemini!"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					Temperature: lo.ToPtr(0.7),
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result)
				// TransformerMetadata should be nil since ImageConfig is nil
				require.Nil(t, result.TransformerMetadata)
			},
		},
		{
			name: "request with only aspect ratio",
			input: &GenerateContentRequest{
				Contents: []*Content{
					{
						Role: "user",
						Parts: []*Part{
							{Text: "Generate an image"},
						},
					},
				},
				GenerationConfig: &GenerationConfig{
					ImageConfig: &ImageConfig{
						AspectRatio: "1:1",
					},
				},
			},
			validate: func(t *testing.T, result *llm.Request) {
				t.Helper()
				require.NotNil(t, result)
				require.NotNil(t, result.TransformerMetadata)
				imageConfig := result.TransformerMetadata[TransformerMetadataKeyImageConfig].(*ImageConfig)
				require.NotNil(t, imageConfig)
				require.Equal(t, "1:1", imageConfig.AspectRatio)
				require.Empty(t, imageConfig.ImageSize)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := convertGeminiToLLMRequest(tt.input)
			require.NoError(t, err)
			tt.validate(t, result)
		})
	}
}

func TestExtractImageConfigFromMetadata(t *testing.T) {
	tests := []struct {
		name     string
		input    map[string]any
		validate func(t *testing.T, result *ImageConfig)
	}{
		{
			name: "extract image config from metadata",
			input: map[string]any{
				TransformerMetadataKeyImageConfig: &ImageConfig{
					AspectRatio: "16:9",
					ImageSize:   "4K",
				},
			},
			validate: func(t *testing.T, result *ImageConfig) {
				t.Helper()
				require.NotNil(t, result)
				require.Equal(t, "16:9", result.AspectRatio)
				require.Equal(t, "4K", result.ImageSize)
			},
		},
		{
			name:     "extract from nil metadata",
			input:    nil,
			validate: func(t *testing.T, result *ImageConfig) { t.Helper(); require.Nil(t, result) },
		},
		{
			name:     "extract from empty metadata",
			input:    map[string]any{},
			validate: func(t *testing.T, result *ImageConfig) { t.Helper(); require.Nil(t, result) },
		},
		{
			name: "extract with wrong type",
			input: map[string]any{
				TransformerMetadataKeyImageConfig: "invalid",
			},
			validate: func(t *testing.T, result *ImageConfig) { t.Helper(); require.Nil(t, result) },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := extractImageConfigFromMetadata(tt.input)
			tt.validate(t, result)
		})
	}
}

func TestConvertLLMToGeminiResponse_GroundingMetadata_Additional(t *testing.T) {
	tests := []struct {
		name     string
		input    *llm.Response
		isStream bool
		validate func(t *testing.T, result *GenerateContentResponse)
	}{
		{
			name: "grounding metadata with all fields populated",
			input: &llm.Response{
				ID:    "resp_all_fields",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Comprehensive response with all grounding fields."),
							},
						},
						FinishReason: lo.ToPtr("stop"),
						TransformerMetadata: map[string]any{
							TransformerMetadataKeyGroundingMetadata: &GroundingMetadata{
								WebSearchQueries: []string{"comprehensive inbound search"},
								GroundingChunks: []*GroundingChunk{
									{
										Web: &GroundingChunkWeb{
											URI:    "https://inbound.example.com/comprehensive",
											Title:  "Comprehensive Inbound Article",
											Domain: "inbound.example.com",
										},
									},
									{
										RetrievedContext: &GroundingChunkRetrievedContext{
											URI:   "gs://inbound-bucket/comprehensive.pdf",
											Title: "Comprehensive Inbound Document",
											Text:  "Comprehensive inbound document content.",
										},
									},
								},
								GroundingSupports: []*GroundingSupport{
									{
										Segment: &Segment{
											StartIndex: 0,
											EndIndex:   45,
											PartIndex:  0,
											Text:       "Comprehensive response with all grounding fields",
										},
										GroundingChunkIndices: []int32{0, 1},
										ConfidenceScores:      []float32{0.97, 0.91},
									},
								},
								SearchEntryPoint: &SearchEntryPoint{
									RenderedContent: "<div>Comprehensive inbound search entry point</div>",
								},
								RetrievalMetadata: &RetrievalMetadata{
									GoogleSearchDynamicRetrievalScore: 0.94,
								},
							},
						},
					},
				},
			},
			isStream: false,
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.Len(t, result.Candidates, 1)
				require.NotNil(t, result.Candidates[0].GroundingMetadata)

				gm := result.Candidates[0].GroundingMetadata
				require.Equal(t, []string{"comprehensive inbound search"}, gm.WebSearchQueries)
				require.Len(t, gm.GroundingChunks, 2)
				require.NotNil(t, gm.GroundingChunks[0].Web)
				require.NotNil(t, gm.GroundingChunks[1].RetrievedContext)
				require.Len(t, gm.GroundingSupports, 1)
				require.NotNil(t, gm.SearchEntryPoint)
				require.NotNil(t, gm.RetrievalMetadata)
			},
		},
		{
			name: "grounding metadata with empty arrays",
			input: &llm.Response{
				ID:    "resp_empty_arrays",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Response with empty grounding arrays."),
							},
						},
						FinishReason: lo.ToPtr("stop"),
						TransformerMetadata: map[string]any{
							TransformerMetadataKeyGroundingMetadata: &GroundingMetadata{
								WebSearchQueries:  []string{},
								GroundingChunks:   []*GroundingChunk{},
								GroundingSupports: []*GroundingSupport{},
							},
						},
					},
				},
			},
			isStream: false,
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.Len(t, result.Candidates, 1)
				require.NotNil(t, result.Candidates[0].GroundingMetadata)

				gm := result.Candidates[0].GroundingMetadata
				require.Empty(t, gm.WebSearchQueries)
				require.Empty(t, gm.GroundingChunks)
				require.Empty(t, gm.GroundingSupports)
			},
		},
		{
			name: "mixed candidates with and without grounding metadata",
			input: &llm.Response{
				ID:    "resp_mixed_grounding",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Response with grounding."),
							},
						},
						TransformerMetadata: map[string]any{
							TransformerMetadataKeyGroundingMetadata: &GroundingMetadata{
								WebSearchQueries: []string{"inbound candidate 1 search"},
							},
						},
					},
					{
						Index: 1,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Response without grounding."),
							},
						},
					},
					{
						Index: 2,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Another response with grounding."),
							},
						},
						TransformerMetadata: map[string]any{
							TransformerMetadataKeyGroundingMetadata: &GroundingMetadata{
								RetrievalMetadata: &RetrievalMetadata{
									GoogleSearchDynamicRetrievalScore: 0.85,
								},
							},
						},
					},
				},
			},
			isStream: false,
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.Len(t, result.Candidates, 3)

				// First choice has grounding metadata
				require.NotNil(t, result.Candidates[0].GroundingMetadata)
				require.Equal(t, []string{"inbound candidate 1 search"}, result.Candidates[0].GroundingMetadata.WebSearchQueries)

				// Second choice has no grounding metadata
				require.Nil(t, result.Candidates[1].GroundingMetadata)

				// Third choice has grounding metadata
				require.NotNil(t, result.Candidates[2].GroundingMetadata)
				require.NotNil(t, result.Candidates[2].GroundingMetadata.RetrievalMetadata)
				require.InDelta(t, 0.85, result.Candidates[2].GroundingMetadata.RetrievalMetadata.GoogleSearchDynamicRetrievalScore, 0.01)
			},
		},
		{
			name: "streaming response with multiple grounding chunks",
			input: &llm.Response{
				ID:    "resp_stream_multi_chunks",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Delta: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Streaming with multiple chunks."),
							},
						},
						TransformerMetadata: map[string]any{
							TransformerMetadataKeyGroundingMetadata: &GroundingMetadata{
								GroundingChunks: []*GroundingChunk{
									{
										Web: &GroundingChunkWeb{
											URI:   "https://inbound-source1.example.com",
											Title: "Inbound Source 1",
										},
									},
									{
										Web: &GroundingChunkWeb{
											URI:   "https://inbound-source2.example.com",
											Title: "Inbound Source 2",
										},
									},
									{
										RetrievedContext: &GroundingChunkRetrievedContext{
											URI:   "gs://inbound-bucket/internal.pdf",
											Title: "Inbound Internal Document",
										},
									},
								},
								GroundingSupports: []*GroundingSupport{
									{
										Segment: &Segment{
											StartIndex: 0,
											EndIndex:   31,
											Text:       "Streaming with multiple chunks",
										},
										GroundingChunkIndices: []int32{0, 1, 2},
										ConfidenceScores:      []float32{0.94, 0.86, 0.90},
									},
								},
							},
						},
					},
				},
			},
			isStream: true,
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.Len(t, result.Candidates, 1)
				require.NotNil(t, result.Candidates[0].GroundingMetadata)

				gm := result.Candidates[0].GroundingMetadata
				require.Len(t, gm.GroundingChunks, 3)
				require.NotNil(t, gm.GroundingChunks[0].Web)
				require.NotNil(t, gm.GroundingChunks[1].Web)
				require.NotNil(t, gm.GroundingChunks[2].RetrievedContext)
				require.Len(t, gm.GroundingSupports, 1)
				require.Equal(t, []int32{0, 1, 2}, gm.GroundingSupports[0].GroundingChunkIndices)
			},
		},
		{
			name: "grounding metadata with complex segment details",
			input: &llm.Response{
				ID:    "resp_complex_segments",
				Model: "gemini-2.5-flash",
				Choices: []llm.Choice{
					{
						Index: 0,
						Message: &llm.Message{
							Role: "assistant",
							Content: llm.MessageContent{
								Content: lo.ToPtr("Complex response with detailed segments."),
							},
						},
						FinishReason: lo.ToPtr("stop"),
						TransformerMetadata: map[string]any{
							TransformerMetadataKeyGroundingMetadata: &GroundingMetadata{
								GroundingChunks: []*GroundingChunk{
									{
										Web: &GroundingChunkWeb{
											URI:   "https://complex.example.com",
											Title: "Complex Source",
										},
									},
								},
								GroundingSupports: []*GroundingSupport{
									{
										Segment: &Segment{
											StartIndex: 0,
											EndIndex:   15,
											PartIndex:  0,
											Text:       "Complex response",
										},
										GroundingChunkIndices: []int32{0},
										ConfidenceScores:      []float32{0.96},
									},
									{
										Segment: &Segment{
											StartIndex: 16,
											EndIndex:   41,
											PartIndex:  0,
											Text:       "with detailed segments",
										},
										GroundingChunkIndices: []int32{0},
										ConfidenceScores:      []float32{0.88},
									},
								},
							},
						},
					},
				},
			},
			isStream: false,
			validate: func(t *testing.T, result *GenerateContentResponse) {
				t.Helper()
				require.Len(t, result.Candidates, 1)
				require.NotNil(t, result.Candidates[0].GroundingMetadata)

				gm := result.Candidates[0].GroundingMetadata
				require.Len(t, gm.GroundingSupports, 2)

				seg1 := gm.GroundingSupports[0].Segment
				require.Equal(t, int32(0), seg1.StartIndex)
				require.Equal(t, int32(15), seg1.EndIndex)
				require.Equal(t, "Complex response", seg1.Text)

				seg2 := gm.GroundingSupports[1].Segment
				require.Equal(t, int32(16), seg2.StartIndex)
				require.Equal(t, int32(41), seg2.EndIndex)
				require.Equal(t, "with detailed segments", seg2.Text)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := convertLLMToGeminiResponse(tt.input, tt.isStream)
			tt.validate(t, result)
		})
	}
}

func TestCopilotReasoningOpaqueUsesThoughtSignatureAsCarrier(t *testing.T) {
	opaque := base64.StdEncoding.EncodeToString([]byte{0x57, 0xe9, 0x79, 0x46, 0x18, 0xde})
	geminiSignature := base64.StdEncoding.EncodeToString([]byte{0x0a, 0x04, 0x74, 0x65, 0x73, 0x74})

	fromClient, err := convertGeminiContentToLLMMessage(&Content{
		Role: "model",
		Parts: []*Part{{
			FunctionCall: &FunctionCall{
				ID:   "call_1",
				Name: "Read",
				Args: map[string]any{"path": "a"},
			},
			ThoughtSignature: opaque,
		}},
	}, nil)
	require.NoError(t, err)
	require.Equal(t, opaque, lo.FromPtr(fromClient.ReasoningSignature))
	require.Equal(t, opaque, fromClient.ToolCalls[0].TransformerMetadata[transformerMetadataKeyGoogleThoughtSignature])

	candidate := convertLLMChoiceToGeminiCandidate(&llm.Choice{
		Message: &llm.Message{
			Role:               "assistant",
			ReasoningSignature: lo.ToPtr(opaque),
			ToolCalls: []llm.ToolCall{{
				ID:   "call_1",
				Type: "function",
				Function: llm.FunctionCall{
					Name:      "Read",
					Arguments: `{"path":"a"}`,
				},
			}},
		},
	}, false)
	require.Equal(t, opaque, candidate.Content.Parts[0].ThoughtSignature)

	realSignature, err := convertGeminiContentToLLMMessage(&Content{
		Role: "model",
		Parts: []*Part{{
			Text:             "answer",
			ThoughtSignature: geminiSignature,
		}},
	}, nil)
	require.NoError(t, err)
	require.Equal(t, geminiSignature, lo.FromPtr(realSignature.ReasoningSignature))
}
