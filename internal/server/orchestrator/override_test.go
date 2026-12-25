package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestOverrideParametersWithTemplate(t *testing.T) {
	ctx := context.Background()

	// Create test request with some data for template
	llmRequest := &llm.Request{
		Model: "gpt-4",
		Metadata: map[string]string{
			"user_id": "user-123",
		},
		ReasoningEffort: "high",
	}

	// Create mock channel with override parameters using templates
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test-channel",
			Settings: &objects.ChannelSettings{
				OverrideParameters: `{"custom_field": "model-{{.Model}}", "effort_field": "effort-{{.ReasoningEffort}}", "user_field": "user-{{index .Metadata \"user_id\"}}", "json_field": "{\"id\": \"{{.Model}}\", \"val\": 123}"}`,
				OverrideHeaders: []objects.HeaderEntry{
					{Key: "X-Custom-Model", Value: "header-{{.Model}}"},
				},
			},
		},
		Outbound: &mockTransformer{},
	}

	// Create processor
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest:       llmRequest,
		},
	}

	// Test Body Override
	middleware := applyOverrideRequestBody(outbound)
	rawRequest := &httpclient.Request{
		Body: []byte("{}"),
	}

	processedRequest, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
	require.NoError(t, err)

	bodyStr := string(processedRequest.Body)
	require.Equal(t, "model-gpt-4", gjson.Get(bodyStr, "custom_field").String())
	require.Equal(t, "effort-high", gjson.Get(bodyStr, "effort_field").String())
	require.Equal(t, "user-user-123", gjson.Get(bodyStr, "user_field").String())

	// Verify JSON field was correctly parsed and set as object
	jsonField := gjson.Get(bodyStr, "json_field")
	require.True(t, jsonField.IsObject())
	require.Equal(t, "gpt-4", jsonField.Get("id").String())
	require.Equal(t, int64(123), jsonField.Get("val").Int())

	// Test Header Override
	headerMiddleware := applyOverrideRequestHeaders(outbound)
	rawRequestWithHeaders := &httpclient.Request{
		Headers: make(http.Header),
	}

	processedRequestWithHeaders, err := headerMiddleware.OnOutboundRawRequest(ctx, rawRequestWithHeaders)
	require.NoError(t, err)

	require.Equal(t, "header-gpt-4", processedRequestWithHeaders.Headers.Get("X-Custom-Model"))
}

func TestOverrideParametersWithMappedRequestModel(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "mapped-model-test",
			Settings: &objects.ChannelSettings{
				BodyOverrideOperations: []objects.OverrideOperation{{
					Op:        "set",
					Path:      "service_tier",
					Value:     "priority",
					Condition: `{{or (eq .RequestModel "gpt-4-fast") (eq .RequestModel "gpt-4-priority")}}`,
				}},
			},
		},
		Outbound: &mockTransformer{},
	}
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest:       &llm.Request{Model: "gpt-4"},
			OriginalModel:    "gpt-4-fast",
		},
	}

	processedRequest, err := applyOverrideRequestBody(outbound).OnOutboundRawRequest(ctx, &httpclient.Request{Body: []byte(`{"model":"gpt-4"}`)})
	require.NoError(t, err)
	require.Equal(t, "priority", gjson.GetBytes(processedRequest.Body, "service_tier").String())
}

func TestOverrideParametersWithRequestHeaderTemplate(t *testing.T) {
	ctx := context.Background()

	llmRequest := &llm.Request{
		Model: "gpt-4",
		RawRequest: &httpclient.Request{
			Headers: http.Header{
				"X-Trace-Id":       []string{"trace-123"},
				"X-Multi-Value":    []string{"first", "second"},
				"Authorization":    []string{"Bearer secret"},
				"Api-Key":          []string{"secret-api-key"},
				"X-Google-Api-Key": []string{"google-secret"},
			},
		},
	}

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "request-header-template-test",
			Settings: &objects.ChannelSettings{
				OverrideParameters: `{
					"trace_id_lower": "{{index .RequestHeader \"x-trace-id\"}}",
					"trace_id_canonical": "{{index .RequestHeader \"X-Trace-Id\"}}",
					"multi_value": "{{index .RequestHeader \"x-multi-value\"}}",
					"authorization": "{{index .RequestHeader \"authorization\"}}",
					"api_key": "{{index .RequestHeader \"api-key\"}}",
					"x_google_api_key": "{{index .RequestHeader \"x-google-api-key\"}}"
				}`,
			},
		},
		Outbound: &mockTransformer{},
	}

	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest:       llmRequest,
		},
	}

	middleware := applyOverrideRequestBody(outbound)
	rawRequest := &httpclient.Request{Body: []byte("{}")}

	processedRequest, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
	require.NoError(t, err)

	bodyStr := string(processedRequest.Body)
	require.Equal(t, "trace-123", gjson.Get(bodyStr, "trace_id_lower").String())
	require.Equal(t, "trace-123", gjson.Get(bodyStr, "trace_id_canonical").String())
	require.Equal(t, "first", gjson.Get(bodyStr, "multi_value").String())
	require.Empty(t, gjson.Get(bodyStr, "authorization").String())
	require.Empty(t, gjson.Get(bodyStr, "api_key").String())
	require.Empty(t, gjson.Get(bodyStr, "x_google_api_key").String())
}

func TestOverrideParametersWithRequestHeaderTemplate_LowercaseSensitiveHeaders(t *testing.T) {
	ctx := context.Background()

	llmRequest := &llm.Request{
		Model: "gpt-4",
		RawRequest: &httpclient.Request{
			Headers: http.Header{
				"authorization":  []string{"Bearer secret"},
				"api-key":        []string{"secret-api-key"},
				"x-goog-api-key": []string{"goog-secret"},
				"x-trace-id":     []string{"trace-lowercase"},
			},
		},
	}

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "request-header-lowercase-sensitive-test",
			Settings: &objects.ChannelSettings{
				OverrideParameters: `{
					"trace_id": "{{index .RequestHeader \"x-trace-id\"}}",
					"authorization": "{{index .RequestHeader \"authorization\"}}",
					"api_key": "{{index .RequestHeader \"api-key\"}}",
					"x_goog_api_key": "{{index .RequestHeader \"x-goog-api-key\"}}"
				}`,
			},
		},
		Outbound: &mockTransformer{},
	}

	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest:       llmRequest,
		},
	}

	middleware := applyOverrideRequestBody(outbound)
	rawRequest := &httpclient.Request{Body: []byte("{}")}

	processedRequest, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
	require.NoError(t, err)

	bodyStr := string(processedRequest.Body)
	require.Equal(t, "trace-lowercase", gjson.Get(bodyStr, "trace_id").String())
	require.Empty(t, gjson.Get(bodyStr, "authorization").String())
	require.Empty(t, gjson.Get(bodyStr, "api_key").String())
	require.Empty(t, gjson.Get(bodyStr, "x_goog_api_key").String())
}

func TestOverrideParametersComplex(t *testing.T) {
	ctx := context.Background()

	// Create test request with data for template
	llmRequest := &llm.Request{
		Model: "gpt-4",
		Metadata: map[string]string{
			"env": "prod",
		},
		ReasoningEffort: "low",
	}

	// Create mock channel with complex override parameters
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "complex-test",
			Settings: &objects.ChannelSettings{
				// Test if/else and nested JSON
				OverrideParameters: `{
					"logic_field": "{{if eq .Model \"gpt-4\"}}is-gpt-4{{else}}not-gpt-4{{end}}",
					"effort_logic": "{{if eq .ReasoningEffort \"high\"}}high-effort{{else}}low-effort{{end}}",
					"json_complex": "{\"array\": [1, 2, \"{{.Model}}\"], \"nested\": {\"key\": \"val\"}}",
					"clear_me": "__AXONHUB_CLEAR__"
				}`,
				OverrideHeaders: []objects.HeaderEntry{
					{Key: "X-Logic-Header", Value: "{{if .Metadata.env}}env-{{.Metadata.env}}{{else}}no-env{{end}}"},
					{Key: "X-Clear-Header", Value: "__AXONHUB_CLEAR__"},
				},
			},
		},
		Outbound: &mockTransformer{},
	}

	// Create processor
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest:       llmRequest,
		},
	}

	// 1. Test Body Logic & Complex JSON & Clear
	middleware := applyOverrideRequestBody(outbound)
	rawRequest := &httpclient.Request{
		Body: []byte(`{"clear_me": "to-be-deleted", "keep_me": "stay"}`),
	}

	processedRequest, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
	require.NoError(t, err)

	bodyStr := string(processedRequest.Body)
	require.Equal(t, "is-gpt-4", gjson.Get(bodyStr, "logic_field").String())
	require.Equal(t, "low-effort", gjson.Get(bodyStr, "effort_logic").String())

	// Verify nested JSON and array
	jsonComplex := gjson.Get(bodyStr, "json_complex")
	require.True(t, jsonComplex.IsObject())
	require.Equal(t, "gpt-4", jsonComplex.Get("array.2").String())
	require.Equal(t, "val", jsonComplex.Get("nested.key").String())

	// Verify field was cleared
	require.False(t, gjson.Get(bodyStr, "clear_me").Exists())
	require.Equal(t, "stay", gjson.Get(bodyStr, "keep_me").String())

	// 2. Test Header Clear & Logic
	headerMiddleware := applyOverrideRequestHeaders(outbound)
	headers := make(http.Header)
	headers.Set("X-Clear-Header", "to-be-deleted")
	rawRequestWithHeaders := &httpclient.Request{
		Headers: headers,
	}

	processedRequestWithHeaders, err := headerMiddleware.OnOutboundRawRequest(ctx, rawRequestWithHeaders)
	require.NoError(t, err)

	// Verify header was cleared
	require.Empty(t, processedRequestWithHeaders.Headers.Get("X-Clear-Header"))
	// Verify header logic
	require.Equal(t, "env-prod", processedRequestWithHeaders.Headers.Get("X-Logic-Header"))
}

func TestOverrideParametersNumeric(t *testing.T) {
	ctx := context.Background()

	// Create test request
	llmRequest := &llm.Request{
		Model: "gpt-4",
		Metadata: map[string]string{
			"temp": "0.8",
			"max":  "500",
		},
	}

	// Create mock channel with numeric override parameters
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "numeric-test",
			Settings: &objects.ChannelSettings{
				OverrideParameters: `{
					"direct_int": 100,
					"direct_float": 0.5,
					"template_int": "{{.Metadata.max}}",
					"template_float": "{{.Metadata.temp}}",
					"mixed_json": "{\"val\": {{.Metadata.max}}, \"active\": true}"
				}`,
				OverrideHeaders: []objects.HeaderEntry{
					{Key: "X-Int-Header", Value: "{{.Metadata.max}}"},
					{Key: "X-Float-Header", Value: "{{.Metadata.temp}}"},
				},
			},
		},
		Outbound: &mockTransformer{},
	}

	// Create processor
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest:       llmRequest,
		},
	}

	// 1. Test Body Numeric Parsing
	middleware := applyOverrideRequestBody(outbound)
	rawRequest := &httpclient.Request{
		Body: []byte("{}"),
	}

	processedRequest, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
	require.NoError(t, err)

	bodyStr := string(processedRequest.Body)

	// Verify direct values
	require.Equal(t, int64(100), gjson.Get(bodyStr, "direct_int").Int())
	require.Equal(t, 0.5, gjson.Get(bodyStr, "direct_float").Float())

	// Verify template values parsed as numbers
	require.Equal(t, int64(500), gjson.Get(bodyStr, "template_int").Int())
	require.Equal(t, 0.8, gjson.Get(bodyStr, "template_float").Float())

	// Verify mixed JSON parsed correctly
	mixedJson := gjson.Get(bodyStr, "mixed_json")
	require.True(t, mixedJson.IsObject())
	require.Equal(t, int64(500), mixedJson.Get("val").Int())
	require.Equal(t, true, mixedJson.Get("active").Bool())

	// 2. Test Header Numeric (should be stringified)
	headerMiddleware := applyOverrideRequestHeaders(outbound)
	rawRequestWithHeaders := &httpclient.Request{
		Headers: make(http.Header),
	}

	processedRequestWithHeaders, err := headerMiddleware.OnOutboundRawRequest(ctx, rawRequestWithHeaders)
	require.NoError(t, err)

	require.Equal(t, "500", processedRequestWithHeaders.Headers.Get("X-Int-Header"))
	require.Equal(t, "0.8", processedRequestWithHeaders.Headers.Get("X-Float-Header"))
}

func TestOverrideHeadersKeepJSONLikeString(t *testing.T) {
	ctx := context.Background()

	llmRequest := &llm.Request{Model: "gpt-4"}

	expectedValue := `{"session_id":"843634473","camelCase":"AbC","xTraceId":"XyZ-001"}`

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "header-json-string-test",
			Settings: &objects.ChannelSettings{
				HeaderOverrideOperations: []objects.OverrideOperation{
					{Op: objects.OverrideOpSet, Path: "Extra", Value: expectedValue},
				},
			},
		},
		Outbound: &mockTransformer{},
	}

	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest:       llmRequest,
		},
	}

	headerMiddleware := applyOverrideRequestHeaders(outbound)
	rawRequest := &httpclient.Request{Headers: make(http.Header)}

	processedRequest, err := headerMiddleware.OnOutboundRawRequest(ctx, rawRequest)
	require.NoError(t, err)
	require.Equal(t, expectedValue, processedRequest.Headers.Get("Extra"))
}

func TestOverrideHeadersWithPromptCacheKeyTemplate(t *testing.T) {
	ctx := context.Background()
	promptCacheKey := `cache-key-123","admin":true`
	topLevelPromptCacheKey := "top-level-cache-key"

	tests := []struct {
		name           string
		request        *llm.Request
		expectedHeader string
	}{
		{
			name: "JSON-escapes prompt cache key",
			request: &llm.Request{
				Model:          "gpt-5.5",
				PromptCacheKey: &promptCacheKey,
			},
			expectedHeader: `{"session_id":"cache-key-123\",\"admin\":true"}`,
		},
		{
			name:           "skips header when prompt cache key is absent",
			request:        &llm.Request{Model: "gpt-5.5"},
			expectedHeader: "",
		},
		{
			name: "uses prompt cache key from compact request",
			request: &llm.Request{
				Model:   "gpt-5.5",
				Compact: &llm.CompactRequest{PromptCacheKey: "compact-cache-key"},
			},
			expectedHeader: `{"session_id":"compact-cache-key"}`,
		},
		{
			name: "prefers top-level prompt cache key",
			request: &llm.Request{
				Model:          "gpt-5.5",
				PromptCacheKey: &topLevelPromptCacheKey,
				Compact:        &llm.CompactRequest{PromptCacheKey: "compact-cache-key"},
			},
			expectedHeader: `{"session_id":"top-level-cache-key"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := &biz.Channel{
				Channel: &ent.Channel{
					ID:   1,
					Name: "prompt-cache-key-template-test",
					Settings: &objects.ChannelSettings{
						HeaderOverrideOperations: []objects.OverrideOperation{
							{
								Op:        objects.OverrideOpSet,
								Path:      "Extra",
								Value:     `{"session_id":{{toJSON .PromptCacheKey}}}`,
								Condition: `{{if .PromptCacheKey}}true{{end}}`,
							},
						},
					},
				},
				Outbound: &mockTransformer{},
			}
			outbound := &PersistentOutboundTransformer{
				wrapped: &mockTransformer{},
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
					LlmRequest:       tt.request,
				},
			}

			headerMiddleware := applyOverrideRequestHeaders(outbound)
			processedRequest, err := headerMiddleware.OnOutboundRawRequest(ctx, &httpclient.Request{Headers: make(http.Header)})
			require.NoError(t, err)
			actualHeader := processedRequest.Headers.Get("Extra")
			require.Equal(t, tt.expectedHeader, actualHeader)
			if tt.expectedHeader != "" {
				var headerValue map[string]any
				require.NoError(t, json.Unmarshal([]byte(actualHeader), &headerValue))
				require.Len(t, headerValue, 1)
			}
		})
	}
}

func TestOverrideParametersWithRequestHeaderTemplate_NoRawRequest(t *testing.T) {
	ctx := context.Background()

	llmRequest := &llm.Request{Model: "gpt-4.1"}

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "body-request-header-no-raw-request-test",
			Settings: &objects.ChannelSettings{
				BodyOverrideOperations: []objects.OverrideOperation{
					{Op: objects.OverrideOpSet, Path: "missing_header", Value: `{{index .RequestHeader "x-trace-id"}}`},
					{Op: objects.OverrideOpSet, Path: "model_value", Value: `{{.Model}}`},
				},
			},
		},
		Outbound: &mockTransformer{},
	}

	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest:       llmRequest,
		},
	}

	middleware := applyOverrideRequestBody(outbound)
	rawRequest := &httpclient.Request{Body: []byte(`{}`)}

	processedRequest, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
	require.NoError(t, err)

	bodyStr := string(processedRequest.Body)
	require.Equal(t, "", gjson.Get(bodyStr, "missing_header").String())
	require.Equal(t, "gpt-4.1", gjson.Get(bodyStr, "model_value").String())
}

func TestOverrideHeadersWithRequestHeaderTemplate(t *testing.T) {
	ctx := context.Background()

	llmRequest := &llm.Request{
		Model: "gpt-4.1",
		RawRequest: &httpclient.Request{
			Headers: http.Header{
				"X-Trace-Id": []string{"trace-123"},
				"X-Api-Key":  []string{"secret-key"},
			},
		},
	}

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "header-request-header-template-test",
			Settings: &objects.ChannelSettings{
				HeaderOverrideOperations: []objects.OverrideOperation{
					{Op: objects.OverrideOpSet, Path: "X-Upstream-Trace", Value: `{{index .RequestHeader "X-Trace-Id"}}`},
					{Op: objects.OverrideOpSet, Path: "X-Filtered-Api-Key", Value: `{{index .RequestHeader "x-api-key"}}`},
				},
			},
		},
		Outbound: &mockTransformer{},
	}

	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest:       llmRequest,
		},
	}

	headerMiddleware := applyOverrideRequestHeaders(outbound)
	rawRequest := &httpclient.Request{Headers: make(http.Header)}

	processedRequest, err := headerMiddleware.OnOutboundRawRequest(ctx, rawRequest)
	require.NoError(t, err)
	require.Equal(t, "trace-123", processedRequest.Headers.Get("X-Upstream-Trace"))
	require.Equal(t, "", processedRequest.Headers.Get("X-Filtered-Api-Key"))
}

// TestOverrideParameters tests that TransformRequest works correctly.
// Note: Override parameters are now applied via OnRawRequest middleware,
// so this test only verifies the base transformation without overrides.
func TestOverrideParameters(t *testing.T) {
	ctx := context.Background()

	// Create mock channel
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:              1,
			Name:            "test-channel",
			SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
			Settings:        nil,
		},
		Outbound: &mockTransformer{},
	}

	// Create processor
	processor := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate:        &ChannelModelsCandidate{Channel: channel},
			ChannelModelsCandidates: []*ChannelModelsCandidate{{Channel: channel, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}}}},
			CurrentCandidateIndex:   0,
			RequestExec:             &ent.RequestExecution{ID: 1}, // Dummy to skip creation
		},
	}

	// Create test request
	text := "Hello"
	llmRequest := &llm.Request{
		Model: "gpt-4",
		Messages: []llm.Message{
			{
				Role: "user",
				Content: llm.MessageContent{
					Content: &text,
				},
			},
		},
	}

	// Transform request
	channelRequest, err := processor.TransformRequest(ctx, llmRequest)
	require.NoError(t, err)
	require.NotNil(t, channelRequest)

	// Verify base transformation works
	bodyStr := string(channelRequest.Body)
	temperature := gjson.Get(bodyStr, "temperature")
	require.Equal(t, 0.5, temperature.Float())
}

func TestOverrideParametersMiddleware(t *testing.T) {
	tests := []struct {
		name               string
		overrideParameters map[string]any
		expectedValues     map[string]any
		unexpectedKeys     []string
	}{
		{
			name: "override temperature",
			overrideParameters: map[string]any{
				"temperature": 0.9,
			},
			expectedValues: map[string]any{
				"temperature": 0.9,
				"max_tokens":  float64(1000),
			},
		},
		{
			name: "override multiple parameters",
			overrideParameters: map[string]any{
				"temperature": 0.7,
				"max_tokens":  2000,
				"top_p":       0.95,
			},
			expectedValues: map[string]any{
				"temperature": 0.7,
				"max_tokens":  float64(2000),
				"top_p":       0.95,
			},
		},
		{
			name: "override nested parameter",
			overrideParameters: map[string]any{
				"response_format.type": "json_object",
			},
			expectedValues: map[string]any{
				"response_format.type": "json_object",
			},
		},
		{
			name: "stream override ignored",
			overrideParameters: map[string]any{
				"stream":      true,
				"temperature": 0.8,
			},
			expectedValues: map[string]any{
				"temperature": 0.8,
			},
			unexpectedKeys: []string{"stream"},
		},
		{
			name:               "no override parameters",
			overrideParameters: nil,
			expectedValues: map[string]any{
				"temperature": 0.5,
				"max_tokens":  float64(1000),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()

			// Create override parameters JSON
			var overrideParamsStr string

			if tt.overrideParameters != nil {
				data, err := json.Marshal(tt.overrideParameters)
				require.NoError(t, err)

				overrideParamsStr = string(data)
			}

			// Create mock channel with override parameters
			channel := &biz.Channel{
				Channel: &ent.Channel{
					ID:              1,
					Name:            "test-channel",
					SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
					Settings: &objects.ChannelSettings{
						OverrideParameters: overrideParamsStr,
					},
				},
				Outbound: &mockTransformer{},
			}

			// Create outbound transformer
			outbound := &PersistentOutboundTransformer{
				wrapped: &mockTransformer{},
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
					ChannelModelsCandidates: []*ChannelModelsCandidate{
						{Channel: channel, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}}},
					},
					CurrentCandidateIndex: 0,
					CurrentModelIndex:     0,
					LlmRequest: &llm.Request{
						Model: "gpt-4",
					},
				},
			}

			// Create the middleware
			middleware := applyOverrideRequestBody(outbound)

			// Create a test request
			requestBody, err := json.Marshal(map[string]any{
				"model":       "gpt-4",
				"temperature": 0.5,
				"max_tokens":  1000,
			})
			require.NoError(t, err)

			httpRequest := &httpclient.Request{
				Method: "POST",
				URL:    "https://api.example.com/v1/chat/completions",
				Body:   requestBody,
			}

			// Apply the middleware
			modifiedRequest, err := middleware.OnOutboundRawRequest(ctx, httpRequest)
			require.NoError(t, err)
			require.NotNil(t, modifiedRequest)

			// Verify expected values
			bodyStr := string(modifiedRequest.Body)
			for key, expectedValue := range tt.expectedValues {
				result := gjson.Get(bodyStr, key)
				require.True(t, result.Exists(), "key %s should exist", key)

				switch v := expectedValue.(type) {
				case float64:
					require.Equal(t, v, result.Float(), "key %s should have value %v", key, v)
				case string:
					require.Equal(t, v, result.String(), "key %s should have value %v", key, v)
				default:
					require.Equal(t, v, result.Value(), "key %s should have value %v", key, v)
				}
			}

			for _, key := range tt.unexpectedKeys {
				result := gjson.Get(bodyStr, key)
				require.False(t, result.Exists(), "key %s should not exist", key)
			}
		})
	}
}

func TestOverrideParametersMiddleware_InvalidJSON(t *testing.T) {
	ctx := context.Background()

	// Create channel with invalid JSON
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:              1,
			Name:            "test-channel",
			SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
			Settings: &objects.ChannelSettings{
				OverrideParameters: "invalid json",
			},
		},
		Outbound: &mockTransformer{},
	}

	// Create outbound transformer
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate:        &ChannelModelsCandidate{Channel: channel},
			ChannelModelsCandidates: []*ChannelModelsCandidate{{Channel: channel, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}}}},
			CurrentCandidateIndex:   0,
			CurrentModelIndex:       0,
			LlmRequest: &llm.Request{
				Model: "gpt-4",
			},
		},
	}

	// Create the middleware
	middleware := applyOverrideRequestBody(outbound)

	// Create a test request
	requestBody, err := json.Marshal(map[string]any{
		"model":       "gpt-4",
		"temperature": 0.5,
	})
	require.NoError(t, err)

	httpRequest := &httpclient.Request{
		Method: "POST",
		URL:    "https://api.example.com/v1/chat/completions",
		Body:   requestBody,
	}

	// Apply the middleware - should not modify the request due to invalid JSON
	modifiedRequest, err := middleware.OnOutboundRawRequest(ctx, httpRequest)
	require.NoError(t, err)
	require.NotNil(t, modifiedRequest)

	// Verify original values are preserved
	bodyStr := string(modifiedRequest.Body)
	temperature := gjson.Get(bodyStr, "temperature")
	require.Equal(t, 0.5, temperature.Float())
}

func TestOverrideParametersMiddleware_EmptySettings(t *testing.T) {
	ctx := context.Background()

	// Create channel without settings
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:              1,
			Name:            "test-channel",
			SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
			Settings:        nil,
		},
		Outbound: &mockTransformer{},
	}

	// Create outbound transformer
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate:        &ChannelModelsCandidate{Channel: channel},
			ChannelModelsCandidates: []*ChannelModelsCandidate{{Channel: channel, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}}}},
			CurrentCandidateIndex:   0,
			CurrentModelIndex:       0,
			LlmRequest: &llm.Request{
				Model: "gpt-4",
			},
		},
	}

	// Create the middleware
	middleware := applyOverrideRequestBody(outbound)

	// Create a test request
	requestBody, err := json.Marshal(map[string]any{
		"model":       "gpt-4",
		"temperature": 0.5,
	})
	require.NoError(t, err)

	httpRequest := &httpclient.Request{
		Method: "POST",
		URL:    "https://api.example.com/v1/chat/completions",
		Body:   requestBody,
	}

	// Apply the middleware - should not modify the request
	modifiedRequest, err := middleware.OnOutboundRawRequest(ctx, httpRequest)
	require.NoError(t, err)
	require.NotNil(t, modifiedRequest)

	// Verify original values
	bodyStr := string(modifiedRequest.Body)
	temperature := gjson.Get(bodyStr, "temperature")
	require.Equal(t, 0.5, temperature.Float())
}

func TestOverrideParametersMiddleware_AxonHubClear(t *testing.T) {
	tests := []struct {
		name               string
		overrideParameters map[string]any
		initialBody        map[string]any
		expectedRemoved    []string
		expectedPreserved  map[string]any
	}{
		{
			name: "remove single parameter with __AXONHUB_CLEAR__",
			overrideParameters: map[string]any{
				"temperature": "__AXONHUB_CLEAR__",
			},
			initialBody: map[string]any{
				"model":       "gpt-4",
				"temperature": 0.5,
				"max_tokens":  1000,
			},
			expectedRemoved:   []string{"temperature"},
			expectedPreserved: map[string]any{"model": "gpt-4", "max_tokens": float64(1000)},
		},
		{
			name: "remove multiple parameters with __AXONHUB_CLEAR__",
			overrideParameters: map[string]any{
				"temperature": "__AXONHUB_CLEAR__",
				"max_tokens":  "__AXONHUB_CLEAR__",
				"top_p":       0.95,
			},
			initialBody: map[string]any{
				"model":             "gpt-4",
				"temperature":       0.5,
				"max_tokens":        1000,
				"frequency_penalty": 0.1,
			},
			expectedRemoved: []string{"temperature", "max_tokens"},
			expectedPreserved: map[string]any{
				"model":             "gpt-4",
				"top_p":             0.95,
				"frequency_penalty": 0.1,
			},
		},
		{
			name: "remove nested parameter with __AXONHUB_CLEAR__",
			overrideParameters: map[string]any{
				"response_format.type": "__AXONHUB_CLEAR__",
			},
			initialBody: map[string]any{
				"model": "gpt-4",
				"response_format": map[string]any{
					"type":   "json_object",
					"schema": map[string]any{},
				},
			},
			expectedRemoved:   []string{"response_format.type"},
			expectedPreserved: map[string]any{"model": "gpt-4"},
		},
		{
			name: "mix of removal and override",
			overrideParameters: map[string]any{
				"temperature": "__AXONHUB_CLEAR__",
				"max_tokens":  2000,
				"top_p":       0.95,
			},
			initialBody: map[string]any{
				"model":       "gpt-4",
				"temperature": 0.5,
				"max_tokens":  1000,
			},
			expectedRemoved: []string{"temperature"},
			expectedPreserved: map[string]any{
				"model":      "gpt-4",
				"max_tokens": float64(2000),
				"top_p":      0.95,
			},
		},
		{
			name: "attempt to remove non-existent parameter",
			overrideParameters: map[string]any{
				"non_existent": "__AXONHUB_CLEAR__",
			},
			initialBody: map[string]any{
				"model":       "gpt-4",
				"temperature": 0.5,
			},
			expectedRemoved: []string{"non_existent"},
			expectedPreserved: map[string]any{
				"model":       "gpt-4",
				"temperature": 0.5,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()

			// Create override parameters JSON
			data, err := json.Marshal(tt.overrideParameters)
			require.NoError(t, err)

			overrideParamsStr := string(data)

			// Create mock channel with override parameters
			channel := &biz.Channel{
				Channel: &ent.Channel{
					ID:              1,
					Name:            "test-channel",
					SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
					Settings: &objects.ChannelSettings{
						OverrideParameters: overrideParamsStr,
					},
				},
				Outbound: &mockTransformer{},
			}

			// Create outbound transformer
			outbound := &PersistentOutboundTransformer{
				wrapped: &mockTransformer{},
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
					ChannelModelsCandidates: []*ChannelModelsCandidate{
						{Channel: channel, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}}},
					},
					CurrentCandidateIndex: 0,
					CurrentModelIndex:     0,
					LlmRequest: &llm.Request{
						Model: "gpt-4",
					},
				},
			}

			// Create the middleware
			middleware := applyOverrideRequestBody(outbound)

			// Create a test request with initial body
			requestBody, err := json.Marshal(tt.initialBody)
			require.NoError(t, err)

			httpRequest := &httpclient.Request{
				Method: "POST",
				URL:    "https://api.example.com/v1/chat/completions",
				Body:   requestBody,
			}

			// Apply the middleware
			modifiedRequest, err := middleware.OnOutboundRawRequest(ctx, httpRequest)
			require.NoError(t, err)
			require.NotNil(t, modifiedRequest)

			// Verify removed keys don't exist
			bodyStr := string(modifiedRequest.Body)
			for _, key := range tt.expectedRemoved {
				result := gjson.Get(bodyStr, key)
				require.False(t, result.Exists(), "key %s should not exist", key)
			}

			// Verify preserved keys exist with correct values
			for key, expectedValue := range tt.expectedPreserved {
				result := gjson.Get(bodyStr, key)
				require.True(t, result.Exists(), "key %s should exist", key)

				switch v := expectedValue.(type) {
				case float64:
					require.Equal(t, v, result.Float(), "key %s should have value %v", key, v)
				case string:
					require.Equal(t, v, result.String(), "key %s should have value %v", key, v)
				default:
					require.Equal(t, v, result.Value(), "key %s should have value %v", key, v)
				}
			}
		})
	}
}

func TestOverrideHeadersMiddleware(t *testing.T) {
	tests := []struct {
		name            string
		overrideHeaders []objects.HeaderEntry
		existingHeaders http.Header
		expectedHeaders http.Header
	}{
		{
			name:            "override single header",
			overrideHeaders: []objects.HeaderEntry{{Key: "User-Agent", Value: "AxonHub/1.0"}},
			existingHeaders: http.Header{
				"Content-Type": []string{"application/json"},
			},
			expectedHeaders: http.Header{
				"Content-Type": []string{"application/json"},
				"User-Agent":   []string{"AxonHub/1.0"},
			},
		},
		{
			name: "override multiple headers",
			overrideHeaders: []objects.HeaderEntry{
				{Key: "User-Agent", Value: "AxonHub/1.0"},
				{Key: "X-Custom-Header", Value: "custom-value"},
				{Key: "Authorization", Value: "Bearer token123"},
			},
			existingHeaders: http.Header{
				"Content-Type": []string{"application/json"},
				"User-Agent":   []string{"Original-Agent"},
			},
			expectedHeaders: http.Header{
				"Content-Type":    []string{"application/json"},
				"User-Agent":      []string{"AxonHub/1.0"},
				"X-Custom-Header": []string{"custom-value"},
			},
		},
		{
			name:            "no override headers",
			overrideHeaders: []objects.HeaderEntry{},
			existingHeaders: http.Header{
				"Content-Type": []string{"application/json"},
			},
			expectedHeaders: http.Header{
				"Content-Type": []string{"application/json"},
			},
		},
		{
			name: "override with empty path should be ignored",
			overrideHeaders: []objects.HeaderEntry{
				{Key: "", Value: "should-be-ignored"},
				{Key: "Valid-Header", Value: "valid-value"},
			},
			existingHeaders: http.Header{
				"Content-Type": []string{"application/json"},
			},
			expectedHeaders: http.Header{
				"Content-Type": []string{"application/json"},
				"Valid-Header": []string{"valid-value"},
			},
		},
		{
			name: "no existing headers",
			overrideHeaders: []objects.HeaderEntry{
				{Key: "User-Agent", Value: "AxonHub/1.0"},
				{Key: "X-API-Key", Value: "secret-key"},
			},
			existingHeaders: nil,
			expectedHeaders: http.Header{
				"User-Agent": []string{"AxonHub/1.0"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()

			// Create channel with override headers
			channel := &biz.Channel{
				Channel: &ent.Channel{
					ID:              1,
					Name:            "test-channel",
					SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
					Settings: &objects.ChannelSettings{
						OverrideHeaders: tt.overrideHeaders,
					},
				},
				Outbound: &mockTransformer{},
			}

			// Create outbound transformer
			outbound := &PersistentOutboundTransformer{
				wrapped: &mockTransformer{},
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
					ChannelModelsCandidates: []*ChannelModelsCandidate{
						{Channel: channel, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}}},
					},
					CurrentCandidateIndex: 0,
					CurrentModelIndex:     0,
					RequestExec:           &ent.RequestExecution{ID: 1}, // Dummy to skip creation
					LlmRequest: &llm.Request{
						Model: "gpt-4",
					},
				},
			}

			// Create middleware
			middleware := applyOverrideRequestHeaders(outbound)

			// Create HTTP request with existing headers
			httpRequest := &httpclient.Request{
				Method:  "POST",
				URL:     "https://api.example.com/v1/chat/completions",
				Body:    []byte(`{"model":"gpt-4","messages":[{"role":"user","content":"Hello"}]}`),
				Headers: tt.existingHeaders,
			}

			// Apply middleware
			modifiedRequest, err := middleware.OnOutboundRawRequest(ctx, httpRequest)
			require.NoError(t, err)
			require.NotNil(t, modifiedRequest)

			// Verify headers
			require.NotNil(t, modifiedRequest.Headers)

			for key, expectedValue := range tt.expectedHeaders {
				require.Equal(t, expectedValue, modifiedRequest.Headers[key],
					"Header %s should have value %s", key, expectedValue)
			}
		})
	}
}

func TestOverrideHeadersMiddleware_EmptySettings(t *testing.T) {
	ctx := context.Background()

	// Create channel without settings
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:              1,
			Name:            "test-channel",
			SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
			Settings:        nil,
		},
		Outbound: &mockTransformer{},
	}

	// Create outbound transformer
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate:        &ChannelModelsCandidate{Channel: channel},
			ChannelModelsCandidates: []*ChannelModelsCandidate{{Channel: channel, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}}}},
			CurrentCandidateIndex:   0,
			CurrentModelIndex:       0,
			RequestExec:             &ent.RequestExecution{ID: 1}, // Dummy to skip creation
			LlmRequest: &llm.Request{
				Model: "gpt-4",
			},
		},
	}

	// Create middleware
	middleware := applyOverrideRequestHeaders(outbound)

	// Create HTTP request
	httpRequest := &httpclient.Request{
		Method: "POST",
		URL:    "https://api.example.com/v1/chat/completions",
		Body:   []byte(`{"model":"gpt-4","messages":[{"role":"user","content":"Hello"}]}`),
		Headers: http.Header{
			"Content-Type": []string{"application/json"},
		},
	}

	// Apply middleware
	modifiedRequest, err := middleware.OnOutboundRawRequest(ctx, httpRequest)
	require.NoError(t, err)
	require.NotNil(t, modifiedRequest)

	// Verify request is unchanged
	require.Equal(t, httpRequest.Headers, modifiedRequest.Headers)
}

func TestOverrideHeadersMiddleware_EmptyOverrideHeaders(t *testing.T) {
	ctx := context.Background()

	// Create channel with empty override headers
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:              1,
			Name:            "test-channel",
			SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
			Settings: &objects.ChannelSettings{
				OverrideHeaders: []objects.HeaderEntry{},
			},
		},
		Outbound: &mockTransformer{},
	}

	// Create outbound transformer
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate:        &ChannelModelsCandidate{Channel: channel},
			ChannelModelsCandidates: []*ChannelModelsCandidate{{Channel: channel, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}}}},
			CurrentCandidateIndex:   0,
			CurrentModelIndex:       0,
			RequestExec:             &ent.RequestExecution{ID: 1}, // Dummy to skip creation
			LlmRequest: &llm.Request{
				Model: "gpt-4",
			},
		},
	}

	// Create middleware
	middleware := applyOverrideRequestHeaders(outbound)

	// Create HTTP request
	httpRequest := &httpclient.Request{
		Method: "POST",
		URL:    "https://api.example.com/v1/chat/completions",
		Body:   []byte(`{"model":"gpt-4","messages":[{"role":"user","content":"Hello"}]}`),
		Headers: http.Header{
			"Content-Type": []string{"application/json"},
		},
	}

	// Apply middleware
	modifiedRequest, err := middleware.OnOutboundRawRequest(ctx, httpRequest)
	require.NoError(t, err)
	require.NotNil(t, modifiedRequest)

	// Verify request is unchanged
	require.Equal(t, httpRequest.Headers, modifiedRequest.Headers)
}

func TestOverrideHeadersMiddleware_OverrideExistingAuth(t *testing.T) {
	ctx := context.Background()

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:              1,
			Name:            "auth-channel",
			SupportedModels: []string{"gpt-4"},
			Settings: &objects.ChannelSettings{
				OverrideHeaders: []objects.HeaderEntry{
					{Key: "Authorization", Value: "Bearer override-token"},
					{Key: "Api-Key", Value: "override-key"},
					{Key: "X-Api-Key", Value: "override-x-key"},
				},
			},
		},
		Outbound: &mockTransformer{},
	}

	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate:        &ChannelModelsCandidate{Channel: channel},
			ChannelModelsCandidates: []*ChannelModelsCandidate{{Channel: channel, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}}}},
			CurrentCandidateIndex:   0,
			CurrentModelIndex:       0,
			RequestExec:             &ent.RequestExecution{ID: 1},
			LlmRequest: &llm.Request{
				Model: "gpt-4",
			},
		},
	}

	middleware := applyOverrideRequestHeaders(outbound)

	httpRequest := &httpclient.Request{
		Method: "POST",
		URL:    "https://api.example.com/v1/chat/completions",
		Body:   []byte(`{"model":"gpt-4","messages":[{"role":"user","content":"Hello"}]}`),
		Headers: http.Header{
			"Authorization": []string{"Bearer original-token"},
			"Api-Key":       []string{"original-key"},
		},
	}

	modifiedRequest, err := middleware.OnOutboundRawRequest(ctx, httpRequest)
	require.NoError(t, err)
	require.NotNil(t, modifiedRequest)

	// Authorization should be overridden by channel override headers.
	require.Equal(t, "Bearer override-token", modifiedRequest.Headers.Get("Authorization"))
	// Api-Key should be overridden.
	require.Equal(t, "override-key", modifiedRequest.Headers.Get("Api-Key"))
	// X-Api-Key should be added because it was not present originally.
	require.Equal(t, "override-x-key", modifiedRequest.Headers.Get("X-Api-Key"))
}

func TestOverrideHeadersMiddleware_BlockedHeaders(t *testing.T) {
	tests := []struct {
		name            string
		overrideHeaders []objects.HeaderEntry
		existingHeaders http.Header
		expectedHeaders http.Header
		shouldBlock     []string
	}{
		{
			name: "transport headers are forwarded, sensitive allowed",
			overrideHeaders: []objects.HeaderEntry{
				{Key: "Content-Length", Value: "123"},
				{Key: "Authorization", Value: "Bearer token"},
				{Key: "User-Agent", Value: "CustomAgent"},
				{Key: "X-Custom-Header", Value: "custom-value"},
			},
			existingHeaders: http.Header{
				"Content-Type": []string{"application/json"},
			},
			expectedHeaders: http.Header{
				"Content-Type":    []string{"application/json"},
				"Content-Length":  []string{"123"},
				"User-Agent":      []string{"CustomAgent"},
				"X-Custom-Header": []string{"custom-value"},
				"Authorization":   []string{"Bearer token"},
			},
			shouldBlock: []string{},
		},
		{
			name: "transport headers remain forwarded",
			overrideHeaders: []objects.HeaderEntry{
				{Key: "Content-Length", Value: "123"},
				{Key: "Transfer-Encoding", Value: "chunked"},
				{Key: "Accept-Encoding", Value: "gzip"},
				{Key: "Authorization", Value: "Bearer token"},
				{Key: "Api-Key", Value: "secret"},
				{Key: "X-Api-Key", Value: "secret"},
				{Key: "X-Api-Secret", Value: "secret"},
				{Key: "X-Api-Token", Value: "secret"},
			},
			existingHeaders: http.Header{
				"Content-Type": []string{"application/json"},
			},
			expectedHeaders: http.Header{
				"Content-Type":      []string{"application/json"},
				"Content-Length":    []string{"123"},
				"Transfer-Encoding": []string{"chunked"},
				"Accept-Encoding":   []string{"gzip"},
				"Authorization":     []string{"Bearer token"},
				"Api-Key":           []string{"secret"},
				"X-Api-Key":         []string{"secret"},
				"X-Api-Secret":      []string{"secret"},
				"X-Api-Token":       []string{"secret"},
			},
			shouldBlock: []string{},
		},
		{
			name: "mixed case sensitive headers allowed",
			overrideHeaders: []objects.HeaderEntry{
				{Key: "authorization", Value: "Bearer token"},
				{Key: "API-KEY", Value: "secret"},
				{Key: "x-api-key", Value: "secret"},
				{Key: "Valid-Header", Value: "valid-value"},
			},
			existingHeaders: http.Header{
				"Content-Type": []string{"application/json"},
			},
			expectedHeaders: http.Header{
				"Content-Type":  []string{"application/json"},
				"Valid-Header":  []string{"valid-value"},
				"Authorization": []string{"Bearer token"},
				"Api-Key":       []string{"secret"},
				"X-Api-Key":     []string{"secret"},
			},
			shouldBlock: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()

			// Create channel with override headers
			channel := &biz.Channel{
				Channel: &ent.Channel{
					ID:              1,
					Name:            "test-channel",
					SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
					Settings: &objects.ChannelSettings{
						OverrideHeaders: tt.overrideHeaders,
					},
				},
				Outbound: &mockTransformer{},
			}

			// Create outbound transformer
			outbound := &PersistentOutboundTransformer{
				wrapped: &mockTransformer{},
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
					ChannelModelsCandidates: []*ChannelModelsCandidate{
						{Channel: channel, Priority: 0, Models: []biz.ChannelModelEntry{{RequestModel: "gpt-4", ActualModel: "gpt-4"}}},
					},
					CurrentCandidateIndex: 0,
					CurrentModelIndex:     0,
					RequestExec:           &ent.RequestExecution{ID: 1}, // Dummy to skip creation
					LlmRequest: &llm.Request{
						Model: "gpt-4",
					},
				},
			}

			// Create middleware
			middleware := applyOverrideRequestHeaders(outbound)

			// Create HTTP request with existing headers
			httpRequest := &httpclient.Request{
				Method:  "POST",
				URL:     "https://api.example.com/v1/chat/completions",
				Body:    []byte(`{"model":"gpt-4","messages":[{"role":"user","content":"Hello"}]}`),
				Headers: tt.existingHeaders,
			}

			// Apply middleware
			modifiedRequest, err := middleware.OnOutboundRawRequest(ctx, httpRequest)
			require.NoError(t, err)
			require.NotNil(t, modifiedRequest)

			// Verify headers
			require.NotNil(t, modifiedRequest.Headers)

			for key, expectedValue := range tt.expectedHeaders {
				require.Equal(t, expectedValue, modifiedRequest.Headers[key],
					"Header %s should have value %s", key, expectedValue)
			}

			// Verify blocked headers are not present
			for _, blockedHeader := range tt.shouldBlock {
				_, exists := modifiedRequest.Headers[blockedHeader]
				require.False(t, exists, "Blocked header %s should not be present", blockedHeader)
			}
		})
	}
}

func TestOverrideParametersRenderClear(t *testing.T) {
	ctx := context.Background()

	// Create test request with data for template
	llmRequest := &llm.Request{
		Model: "gpt-4",
		Metadata: map[string]string{
			"clear_flag": "true",
		},
	}

	// Create mock channel with override parameters using templates that render to __AXONHUB_CLEAR__
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "clear-test",
			Settings: &objects.ChannelSettings{
				OverrideParameters: `{
					"clear_body_field": "{{if eq .Metadata.clear_flag \"true\"}}__AXONHUB_CLEAR__{{else}}keep-me{{end}}",
					"keep_body_field": "{{if eq .Metadata.clear_flag \"false\"}}__AXONHUB_CLEAR__{{else}}keep-me{{end}}"
				}`,
				OverrideHeaders: []objects.HeaderEntry{
					{Key: "X-Clear-Header", Value: "{{if eq .Metadata.clear_flag \"true\"}}__AXONHUB_CLEAR__{{else}}keep-me{{end}}"},
					{Key: "X-Keep-Header", Value: "{{if eq .Metadata.clear_flag \"false\"}}__AXONHUB_CLEAR__{{else}}keep-me{{end}}"},
				},
			},
		},
		Outbound: &mockTransformer{},
	}

	// Create processor
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest:       llmRequest,
		},
	}

	// 1. Test Body Render Clear
	middleware := applyOverrideRequestBody(outbound)
	rawRequest := &httpclient.Request{
		Body: []byte(`{"clear_body_field": "to-be-deleted", "keep_body_field": "to-be-overwritten", "other": "stay"}`),
	}

	processedRequest, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
	require.NoError(t, err)

	bodyStr := string(processedRequest.Body)
	require.False(t, gjson.Get(bodyStr, "clear_body_field").Exists(), "field should be cleared after rendering")
	require.Equal(t, "keep-me", gjson.Get(bodyStr, "keep_body_field").String())
	require.Equal(t, "stay", gjson.Get(bodyStr, "other").String())

	// 2. Test Header Render Clear
	headerMiddleware := applyOverrideRequestHeaders(outbound)
	headers := make(http.Header)
	headers.Set("X-Clear-Header", "to-be-deleted")
	headers.Set("X-Keep-Header", "to-be-overwritten")
	rawRequestWithHeaders := &httpclient.Request{
		Headers: headers,
	}

	processedRequestWithHeaders, err := headerMiddleware.OnOutboundRawRequest(ctx, rawRequestWithHeaders)
	require.NoError(t, err)

	require.Empty(t, processedRequestWithHeaders.Headers.Get("X-Clear-Header"), "header should be cleared after rendering")
	require.Equal(t, "keep-me", processedRequestWithHeaders.Headers.Get("X-Keep-Header"))
}

func TestOverrideOperationsNewFormat(t *testing.T) {
	ctx := context.Background()

	llmRequest := &llm.Request{
		Model:           "claude-3.5-sonnet",
		ReasoningEffort: "high",
		Metadata: map[string]string{
			"user_id": "u-42",
		},
	}

	t.Run("set and delete operations", func(t *testing.T) {
		channel := &biz.Channel{
			Channel: &ent.Channel{
				ID:   1,
				Name: "ops-test",
				Settings: &objects.ChannelSettings{
					OverrideParameters: `[
						{"op": "set", "path": "temperature", "value": "0.7"},
						{"op": "set", "path": "custom", "value": "model-{{.Model}}"},
						{"op": "delete", "path": "frequency_penalty"}
					]`,
				},
			},
			Outbound: &mockTransformer{},
		}

		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
				LlmRequest:       llmRequest,
				OriginalModel:    "claude-3.5-sonnet",
			},
		}

		middleware := applyOverrideRequestBody(outbound)
		rawRequest := &httpclient.Request{
			Body: []byte(`{"frequency_penalty": 0.5, "existing": "keep"}`),
		}

		result, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
		require.NoError(t, err)

		bodyStr := string(result.Body)
		require.Equal(t, 0.7, gjson.Get(bodyStr, "temperature").Float())
		require.Equal(t, "model-claude-3.5-sonnet", gjson.Get(bodyStr, "custom").String())
		require.False(t, gjson.Get(bodyStr, "frequency_penalty").Exists())
		require.Equal(t, "keep", gjson.Get(bodyStr, "existing").String())
	})

	t.Run("rename operation", func(t *testing.T) {
		channel := &biz.Channel{
			Channel: &ent.Channel{
				ID:   1,
				Name: "rename-test",
				Settings: &objects.ChannelSettings{
					OverrideParameters: `[
						{"op": "rename", "from": "max_tokens", "to": "max_completion_tokens"}
					]`,
				},
			},
			Outbound: &mockTransformer{},
		}

		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
				LlmRequest:       llmRequest,
				OriginalModel:    "claude-3.5-sonnet",
			},
		}

		middleware := applyOverrideRequestBody(outbound)
		rawRequest := &httpclient.Request{
			Body: []byte(`{"max_tokens": 4096, "model": "test"}`),
		}

		result, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
		require.NoError(t, err)

		bodyStr := string(result.Body)
		require.False(t, gjson.Get(bodyStr, "max_tokens").Exists())
		require.Equal(t, int64(4096), gjson.Get(bodyStr, "max_completion_tokens").Int())
		require.Equal(t, "test", gjson.Get(bodyStr, "model").String())
	})

	t.Run("copy operation", func(t *testing.T) {
		channel := &biz.Channel{
			Channel: &ent.Channel{
				ID:   1,
				Name: "copy-test",
				Settings: &objects.ChannelSettings{
					OverrideParameters: `[
						{"op": "copy", "from": "model", "to": "metadata.original_model"}
					]`,
				},
			},
			Outbound: &mockTransformer{},
		}

		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
				LlmRequest:       llmRequest,
				OriginalModel:    "claude-3.5-sonnet",
			},
		}

		middleware := applyOverrideRequestBody(outbound)
		rawRequest := &httpclient.Request{
			Body: []byte(`{"model": "gpt-4"}`),
		}

		result, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
		require.NoError(t, err)

		bodyStr := string(result.Body)
		require.Equal(t, "gpt-4", gjson.Get(bodyStr, "model").String())
		require.Equal(t, "gpt-4", gjson.Get(bodyStr, "metadata.original_model").String())
	})

	t.Run("rename non-existent field is no-op", func(t *testing.T) {
		channel := &biz.Channel{
			Channel: &ent.Channel{
				ID:   1,
				Name: "rename-noop-test",
				Settings: &objects.ChannelSettings{
					OverrideParameters: `[
						{"op": "rename", "from": "nonexistent", "to": "target"}
					]`,
				},
			},
			Outbound: &mockTransformer{},
		}

		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
				LlmRequest:       llmRequest,
				OriginalModel:    "claude-3.5-sonnet",
			},
		}

		middleware := applyOverrideRequestBody(outbound)
		rawRequest := &httpclient.Request{
			Body: []byte(`{"model": "gpt-4"}`),
		}

		result, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
		require.NoError(t, err)

		bodyStr := string(result.Body)
		require.Equal(t, "gpt-4", gjson.Get(bodyStr, "model").String())
		require.False(t, gjson.Get(bodyStr, "target").Exists())
	})
}

func TestOverrideOperationsWithCondition(t *testing.T) {
	ctx := context.Background()

	t.Run("condition true executes operation", func(t *testing.T) {
		llmRequest := &llm.Request{
			Model:           "claude-3.5-sonnet",
			ReasoningEffort: "high",
		}

		channel := &biz.Channel{
			Channel: &ent.Channel{
				ID:   1,
				Name: "cond-true-test",
				Settings: &objects.ChannelSettings{
					OverrideParameters: `[
						{"op": "delete", "path": "reasoning_effort", "condition": "{{if eq .ReasoningEffort \"high\"}}true{{end}}"},
						{"op": "set", "path": "thinking.type", "value": "enabled", "condition": "{{if .ReasoningEffort}}true{{end}}"}
					]`,
				},
			},
			Outbound: &mockTransformer{},
		}

		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
				LlmRequest:       llmRequest,
				OriginalModel:    "claude-3.5-sonnet",
			},
		}

		middleware := applyOverrideRequestBody(outbound)
		rawRequest := &httpclient.Request{
			Body: []byte(`{"reasoning_effort": "high", "model": "test"}`),
		}

		result, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
		require.NoError(t, err)

		bodyStr := string(result.Body)
		require.False(t, gjson.Get(bodyStr, "reasoning_effort").Exists())
		require.Equal(t, "enabled", gjson.Get(bodyStr, "thinking.type").String())
	})

	t.Run("condition false skips operation", func(t *testing.T) {
		llmRequest := &llm.Request{
			Model:           "gpt-4",
			ReasoningEffort: "low",
		}

		channel := &biz.Channel{
			Channel: &ent.Channel{
				ID:   1,
				Name: "cond-false-test",
				Settings: &objects.ChannelSettings{
					OverrideParameters: `[
						{"op": "delete", "path": "reasoning_effort", "condition": "{{if eq .ReasoningEffort \"high\"}}true{{end}}"},
						{"op": "rename", "from": "max_tokens", "to": "max_output_tokens", "condition": "{{if eq .Model \"claude-3.5-sonnet\"}}true{{end}}"}
					]`,
				},
			},
			Outbound: &mockTransformer{},
		}

		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
				LlmRequest:       llmRequest,
				OriginalModel:    "gpt-4",
			},
		}

		middleware := applyOverrideRequestBody(outbound)
		rawRequest := &httpclient.Request{
			Body: []byte(`{"reasoning_effort": "low", "max_tokens": 1000}`),
		}

		result, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
		require.NoError(t, err)

		bodyStr := string(result.Body)
		require.Equal(t, "low", gjson.Get(bodyStr, "reasoning_effort").String())
		require.Equal(t, int64(1000), gjson.Get(bodyStr, "max_tokens").Int())
		require.False(t, gjson.Get(bodyStr, "max_output_tokens").Exists())
	})

	t.Run("conditional rename with reasoning effort mapping", func(t *testing.T) {
		llmRequest := &llm.Request{
			Model:           "claude-3.5-sonnet",
			ReasoningEffort: "high",
		}

		channel := &biz.Channel{
			Channel: &ent.Channel{
				ID:   1,
				Name: "thinking-map-test",
				Settings: &objects.ChannelSettings{
					OverrideParameters: `[
						{"op": "rename", "from": "reasoning_effort", "to": "thinking.budget_tokens", "condition": "{{if .ReasoningEffort}}true{{end}}"},
						{"op": "set", "path": "thinking.type", "value": "enabled", "condition": "{{if .ReasoningEffort}}true{{end}}"},
						{"op": "set", "path": "thinking.budget_tokens", "value": "{{if eq .ReasoningEffort \"high\"}}16384{{else if eq .ReasoningEffort \"medium\"}}8192{{else}}4096{{end}}", "condition": "{{if .ReasoningEffort}}true{{end}}"}
					]`,
				},
			},
			Outbound: &mockTransformer{},
		}

		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
				LlmRequest:       llmRequest,
				OriginalModel:    "claude-3.5-sonnet",
			},
		}

		middleware := applyOverrideRequestBody(outbound)
		rawRequest := &httpclient.Request{
			Body: []byte(`{"reasoning_effort": "high", "model": "test"}`),
		}

		result, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
		require.NoError(t, err)

		bodyStr := string(result.Body)
		require.False(t, gjson.Get(bodyStr, "reasoning_effort").Exists())
		require.Equal(t, "enabled", gjson.Get(bodyStr, "thinking.type").String())
		require.Equal(t, int64(16384), gjson.Get(bodyStr, "thinking.budget_tokens").Int())
	})

	t.Run("no condition means always execute", func(t *testing.T) {
		llmRequest := &llm.Request{
			Model: "gpt-4",
		}

		channel := &biz.Channel{
			Channel: &ent.Channel{
				ID:   1,
				Name: "no-cond-test",
				Settings: &objects.ChannelSettings{
					OverrideParameters: `[
						{"op": "set", "path": "temperature", "value": "0.5"},
						{"op": "delete", "path": "top_p"}
					]`,
				},
			},
			Outbound: &mockTransformer{},
		}

		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
				LlmRequest:       llmRequest,
				OriginalModel:    "gpt-4",
			},
		}

		middleware := applyOverrideRequestBody(outbound)
		rawRequest := &httpclient.Request{
			Body: []byte(`{"top_p": 0.9, "model": "test"}`),
		}

		result, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
		require.NoError(t, err)

		bodyStr := string(result.Body)
		require.Equal(t, 0.5, gjson.Get(bodyStr, "temperature").Float())
		require.False(t, gjson.Get(bodyStr, "top_p").Exists())
	})
}

func TestOverrideLegacyFormatCompatibility(t *testing.T) {
	ctx := context.Background()

	llmRequest := &llm.Request{
		Model:           "gpt-4",
		ReasoningEffort: "high",
	}

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "legacy-test",
			Settings: &objects.ChannelSettings{
				OverrideParameters: `{"temperature": 0.7, "max_tokens": 2000, "remove_me": "__AXONHUB_CLEAR__"}`,
			},
		},
		Outbound: &mockTransformer{},
	}

	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest:       llmRequest,
			OriginalModel:    "gpt-4",
		},
	}

	middleware := applyOverrideRequestBody(outbound)
	rawRequest := &httpclient.Request{
		Body: []byte(`{"remove_me": "old_value", "keep": "yes"}`),
	}

	result, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
	require.NoError(t, err)

	bodyStr := string(result.Body)
	require.Equal(t, 0.7, gjson.Get(bodyStr, "temperature").Float())
	require.Equal(t, int64(2000), gjson.Get(bodyStr, "max_tokens").Int())
	require.False(t, gjson.Get(bodyStr, "remove_me").Exists())
	require.Equal(t, "yes", gjson.Get(bodyStr, "keep").String())
}

func TestOverrideBodySetIfAbsent(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name     string
		body     string
		op       objects.OverrideOperation
		metadata map[string]string
		expected string
	}{
		{
			name:     "sets top-level default when path is absent",
			body:     `{"model":"gpt-5.5"}`,
			op:       objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "max_output_tokens", Value: "32000"},
			expected: `{"model":"gpt-5.5","max_output_tokens":32000}`,
		},
		{
			name:     "preserves existing number",
			body:     `{"max_output_tokens":8000}`,
			op:       objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "max_output_tokens", Value: "32000"},
			expected: `{"max_output_tokens":8000}`,
		},
		{
			name:     "preserves zero",
			body:     `{"max_output_tokens":0}`,
			op:       objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "max_output_tokens", Value: "32000"},
			expected: `{"max_output_tokens":0}`,
		},
		{
			name:     "preserves false",
			body:     `{"feature":{"enabled":false}}`,
			op:       objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "feature.enabled", Value: "true"},
			expected: `{"feature":{"enabled":false}}`,
		},
		{
			name:     "preserves empty string",
			body:     `{"label":""}`,
			op:       objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "label", Value: "fallback"},
			expected: `{"label":""}`,
		},
		{
			name:     "preserves explicit null",
			body:     `{"max_output_tokens":null}`,
			op:       objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "max_output_tokens", Value: "32000"},
			expected: `{"max_output_tokens":null}`,
		},
		{
			name:     "sets nested default when path is absent",
			body:     `{"generation":{}}`,
			op:       objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "generation.max_output_tokens", Value: "32000"},
			expected: `{"generation":{"max_output_tokens":32000}}`,
		},
		{
			name:     "preserves existing nested value",
			body:     `{"generation":{"max_output_tokens":16000}}`,
			op:       objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "generation.max_output_tokens", Value: "32000"},
			expected: `{"generation":{"max_output_tokens":16000}}`,
		},
		{
			name:     "renders template when path is absent",
			body:     `{}`,
			op:       objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "max_output_tokens", Value: `{{index .Metadata "default_max"}}`},
			metadata: map[string]string{"default_max": "64000"},
			expected: `{"max_output_tokens":64000}`,
		},
		{
			name:     "respects false condition",
			body:     `{}`,
			op:       objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "max_output_tokens", Value: "32000", Condition: `{{eq .Model "other-model"}}`},
			expected: `{}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			llmRequest := &llm.Request{Model: "gpt-5.5", Metadata: tt.metadata}
			channel := &biz.Channel{
				Channel: &ent.Channel{
					ID:   1,
					Name: "set-if-absent-test",
					Settings: &objects.ChannelSettings{
						BodyOverrideOperations: []objects.OverrideOperation{tt.op},
					},
				},
				Outbound: &mockTransformer{},
			}
			outbound := &PersistentOutboundTransformer{
				wrapped: &mockTransformer{},
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
					LlmRequest:       llmRequest,
					OriginalModel:    llmRequest.Model,
				},
			}

			middleware := applyOverrideRequestBody(outbound)
			result, err := middleware.OnOutboundRawRequest(ctx, &httpclient.Request{Body: []byte(tt.body)})
			require.NoError(t, err)
			require.JSONEq(t, tt.expected, string(result.Body))
		})
	}
}

// TestOverrideBodySetIfAbsentOriginalRequest covers https://github.com/looplj/axonhub/issues/2133:
// the outbound body is produced by format transformation, so a field the client sent may not
// survive it (e.g. Anthropic `thinking` mapped to `reasoning_effort`). set_if_absent must treat
// a field present in the original inbound request body as present.
func TestOverrideBodySetIfAbsentOriginalRequest(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name         string
		originalBody string
		body         string
		op           objects.OverrideOperation
		expected     string
	}{
		{
			name:         "preserves field sent by client but dropped by transformation",
			originalBody: `{"model":"deepseek-v4-flash","thinking":{"type":"enabled","budget_tokens":13312}}`,
			body:         `{"model":"deepseek-v4-flash","reasoning_effort":"high"}`,
			op:           objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "thinking", Value: `{"type":"disabled"}`},
			expected:     `{"model":"deepseek-v4-flash","reasoning_effort":"high"}`,
		},
		{
			name:         "preserves explicit null sent by client",
			originalBody: `{"thinking":null}`,
			body:         `{}`,
			op:           objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "thinking", Value: `{"type":"disabled"}`},
			expected:     `{}`,
		},
		{
			name:         "preserves nested field sent by client",
			originalBody: `{"generation":{"max_output_tokens":16000}}`,
			body:         `{}`,
			op:           objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "generation.max_output_tokens", Value: "32000"},
			expected:     `{}`,
		},
		{
			name:         "sets default when absent from both bodies",
			originalBody: `{"model":"deepseek-v4-flash"}`,
			body:         `{"model":"deepseek-v4-flash","reasoning_effort":"high"}`,
			op:           objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "thinking", Value: `{"type":"disabled"}`},
			expected:     `{"model":"deepseek-v4-flash","reasoning_effort":"high","thinking":{"type":"disabled"}}`,
		},
		{
			name:         "preserves field present only in transformed body",
			originalBody: `{}`,
			body:         `{"max_output_tokens":8000}`,
			op:           objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "max_output_tokens", Value: "32000"},
			expected:     `{"max_output_tokens":8000}`,
		},
		{
			name:         "ignores non-JSON original body",
			originalBody: `not-json`,
			body:         `{}`,
			op:           objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "thinking", Value: `{"type":"disabled"}`},
			expected:     `{"thinking":{"type":"disabled"}}`,
		},
		{
			name:         "sets default when no original request is recorded",
			originalBody: "",
			body:         `{}`,
			op:           objects.OverrideOperation{Op: objects.OverrideOpSetIfAbsent, Path: "thinking", Value: `{"type":"disabled"}`},
			expected:     `{"thinking":{"type":"disabled"}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			llmRequest := &llm.Request{Model: "deepseek-v4-flash"}
			if tt.originalBody != "" {
				llmRequest.RawRequest = &httpclient.Request{Body: []byte(tt.originalBody)}
			}

			channel := &biz.Channel{
				Channel: &ent.Channel{
					ID:   1,
					Name: "set-if-absent-original-test",
					Settings: &objects.ChannelSettings{
						BodyOverrideOperations: []objects.OverrideOperation{tt.op},
					},
				},
				Outbound: &mockTransformer{},
			}
			outbound := &PersistentOutboundTransformer{
				wrapped: &mockTransformer{},
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
					LlmRequest:       llmRequest,
					OriginalModel:    llmRequest.Model,
				},
			}

			middleware := applyOverrideRequestBody(outbound)
			result, err := middleware.OnOutboundRawRequest(ctx, &httpclient.Request{Body: []byte(tt.body)})
			require.NoError(t, err)
			require.JSONEq(t, tt.expected, string(result.Body))
		})
	}
}

func TestParseOverrideOperations(t *testing.T) {
	t.Run("empty input", func(t *testing.T) {
		ops, err := objects.ParseOverrideOperations("")
		require.NoError(t, err)
		require.Nil(t, ops)
	})

	t.Run("empty object", func(t *testing.T) {
		ops, err := objects.ParseOverrideOperations("{}")
		require.NoError(t, err)
		require.Nil(t, ops)
	})

	t.Run("empty array", func(t *testing.T) {
		ops, err := objects.ParseOverrideOperations("[]")
		require.NoError(t, err)
		require.Nil(t, ops)
	})

	t.Run("new format array", func(t *testing.T) {
		ops, err := objects.ParseOverrideOperations(`[
			{"op": "set", "path": "temp", "value": "0.7"},
			{"op": "delete", "path": "top_p"},
			{"op": "rename", "from": "a", "to": "b", "condition": "{{if .Model}}true{{end}}"}
		]`)
		require.NoError(t, err)
		require.Len(t, ops, 3)
		require.Equal(t, objects.OverrideOpSet, ops[0].Op)
		require.Equal(t, "temp", ops[0].Path)
		require.Equal(t, objects.OverrideOpDelete, ops[1].Op)
		require.Equal(t, objects.OverrideOpRename, ops[2].Op)
		require.Equal(t, "a", ops[2].From)
		require.Equal(t, "b", ops[2].To)
		require.NotEmpty(t, ops[2].Condition)
	})

	t.Run("legacy map format", func(t *testing.T) {
		ops, err := objects.ParseOverrideOperations(`{"temperature": 0.7, "remove": "__AXONHUB_CLEAR__"}`)
		require.NoError(t, err)
		require.Len(t, ops, 2)

		setFound := false
		deleteFound := false

		for _, op := range ops {
			if op.Op == objects.OverrideOpSet && op.Path == "temperature" {
				setFound = true
			}

			if op.Op == objects.OverrideOpDelete && op.Path == "remove" {
				deleteFound = true
			}
		}

		require.True(t, setFound)
		require.True(t, deleteFound)
	})

	t.Run("invalid JSON", func(t *testing.T) {
		_, err := objects.ParseOverrideOperations(`{invalid}`)
		require.Error(t, err)
	})
}

func TestIssue632Override(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name            string
		reasoningEffort string
		expectedEnabled bool
	}{
		{
			name:            "low effort should disable thinking",
			reasoningEffort: "low",
			expectedEnabled: false,
		},
		{
			name:            "high effort should enable thinking",
			reasoningEffort: "high",
			expectedEnabled: true,
		},
		{
			name:            "medium effort should enable thinking",
			reasoningEffort: "medium",
			expectedEnabled: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create test request
			llmRequest := &llm.Request{
				Model:           "sglang-model",
				ReasoningEffort: tt.reasoningEffort,
			}

			// Override parameters to map ReasoningEffort to chat_template_kwargs
			// This matches the requirement from Issue #632
			overrideParams := map[string]string{
				"chat_template_kwargs": `{"enable_thinking": {{if eq .ReasoningEffort "low"}}false{{else}}true{{end}}}`,
			}
			overrideParamsJSON, _ := json.Marshal(overrideParams)

			channel := &biz.Channel{
				Channel: &ent.Channel{
					ID:   1,
					Name: "sglang-channel",
					Settings: &objects.ChannelSettings{
						OverrideParameters: string(overrideParamsJSON),
					},
				},
				Outbound: &mockTransformer{},
			}

			outbound := &PersistentOutboundTransformer{
				wrapped: &mockTransformer{},
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
					LlmRequest:       llmRequest,
				},
			}

			middleware := applyOverrideRequestBody(outbound)
			rawRequest := &httpclient.Request{
				Body: []byte("{}"),
			}

			processedRequest, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
			require.NoError(t, err)

			bodyStr := string(processedRequest.Body)
			// Verify chat_template_kwargs is set correctly as an object
			kwargs := gjson.Get(bodyStr, "chat_template_kwargs")
			require.True(t, kwargs.IsObject(), "chat_template_kwargs should be an object, got: %s", bodyStr)
			require.Equal(t, tt.expectedEnabled, kwargs.Get("enable_thinking").Bool(), "enable_thinking mismatch for effort %s", tt.reasoningEffort)
		})
	}
}

func TestNormalizeDeleteArrayWildcards(t *testing.T) {
	for _, tt := range []struct {
		path string
		want string
	}{
		{path: "messages.*.reasoning_content", want: "messages[*].reasoning_content"},
		{path: "input[*].internal_chat_message_metadata_passthrough", want: "input[*].internal_chat_message_metadata_passthrough"},
		{path: "input.*", want: "input[*]"},
		{path: "*", want: "[*]"},
		{path: "input.*.*.metadata", want: "input[*][*].metadata"},
		{path: "messages[*].content.*.cache_control", want: "messages[*].content[*].cache_control"},
		{path: `messages.\*.reasoning_content`, want: `messages.\*.reasoning_content`},
		{path: "input.mess*.metadata", want: "input.mess*.metadata"},
		{path: "input.*foo.metadata", want: "input.*foo.metadata"},
		{path: "input.?.metadata", want: "input.?.metadata"},
		{path: `messages.#(role=="*.*").*.reasoning_content`, want: `messages.#(role=="*.*")[*].reasoning_content`},
		{path: `inputs.#[meta.name=="a.*.b"].children[*].metadata`, want: `inputs.#[meta.name=="a.*.b"].children[*].metadata`},
		{path: `inputs.#[meta.name=="a.*.b"].children.*.metadata`, want: `inputs.#[meta.name=="a.*.b"].children[*].metadata`},
		{path: ".*.metadata", want: ".[*].metadata"},
		{path: "input..*.metadata", want: "input.[*].metadata"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			require.Equal(t, tt.want, normalizeDeleteArrayWildcards(tt.path))
		})
	}
}

func TestOverrideOperationsArrayOps(t *testing.T) {
	ctx := context.Background()

	llmRequest := &llm.Request{
		Model: "claude-sonnet-4-6",
		Metadata: map[string]string{
			"session_id": "sess-9",
		},
	}

	runMiddleware := func(t *testing.T, ops string, body string) string {
		t.Helper()

		channel := &biz.Channel{
			Channel: &ent.Channel{
				ID:   1,
				Name: "array-test",
				Settings: &objects.ChannelSettings{
					OverrideParameters: ops,
				},
			},
			Outbound: &mockTransformer{},
		}
		outbound := &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
				LlmRequest:       llmRequest,
				OriginalModel:    llmRequest.Model,
			},
		}

		middleware := applyOverrideRequestBody(outbound)

		result, err := middleware.OnOutboundRawRequest(ctx, &httpclient.Request{Body: []byte(body)})
		require.NoError(t, err)

		return string(result.Body)
	}

	t.Run("delete removes a field from every array item", func(t *testing.T) {
		body := `{"input":[{"role":"user","content":"hello","internal_chat_message_metadata_passthrough":{"id":1}},{"role":"assistant","content":"hi","internal_chat_message_metadata_passthrough":null},{"role":"user","content":"next"}],"model":"test"}`
		want := `{"input":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi"},{"role":"user","content":"next"}],"model":"test"}`

		for _, path := range []string{
			"input[*].internal_chat_message_metadata_passthrough",
			"input.*.internal_chat_message_metadata_passthrough",
		} {
			t.Run(path, func(t *testing.T) {
				ops, err := json.Marshal([]objects.OverrideOperation{{Op: objects.OverrideOpDelete, Path: path}})
				require.NoError(t, err)
				require.JSONEq(t, want, runMiddleware(t, string(ops), body))
			})
		}
	})

	t.Run("delete dot wildcard removes reasoning content from every message", func(t *testing.T) {
		ops := `[{"op":"delete","path":"messages.*.reasoning_content"}]`
		body := `{"messages":[{"role":"user","content":"remember 123"},{"role":"assistant","content":"recorded","reasoning_content":"dynamic reasoning"},{"role":"assistant","content":"next","reasoning_content":{"summary":["private"]}},{"role":"assistant","content":"null","reasoning_content":null}],"id":9007199254740993}`

		got := runMiddleware(t, ops, body)

		require.JSONEq(t, `{"messages":[{"role":"user","content":"remember 123"},{"role":"assistant","content":"recorded"},{"role":"assistant","content":"next"},{"role":"assistant","content":"null"}],"id":9007199254740993}`, got)
		require.Equal(t, "9007199254740993", gjson.Get(got, "id").Raw)
	})

	t.Run("delete traverses nested arrays and preserves other values", func(t *testing.T) {
		body := `{"messages":[{"content":[{"text":"hello","cache_control":{"type":"ephemeral"}},{"text":"next","id":9007199254740993}]},{"content":"plain text"},{"content":[null,{"text":"last","cache_control":false}]}]}`
		want := `{"messages":[{"content":[{"text":"hello"},{"text":"next","id":9007199254740993}]},{"content":"plain text"},{"content":[null,{"text":"last"}]}]}`

		for _, path := range []string{
			"messages[*].content[*].cache_control",
			"messages.*.content[*].cache_control",
			"messages[*].content.*.cache_control",
			"messages.*.content.*.cache_control",
		} {
			t.Run(path, func(t *testing.T) {
				ops, err := json.Marshal([]objects.OverrideOperation{{Op: objects.OverrideOpDelete, Path: path}})
				require.NoError(t, err)
				got := runMiddleware(t, string(ops), body)
				require.JSONEq(t, want, got)
				require.Equal(t, "9007199254740993", gjson.Get(got, "messages.0.content.1.id").Raw)
			})
		}
	})

	t.Run("delete wildcard preserves legacy query text", func(t *testing.T) {
		body := `{"inputs":[{"meta":{"name":"a.*.b"},"children":[{"metadata":"remove","keep":1}]},{"meta":{"name":"other"},"children":[{"metadata":"keep","keep":2}]}]}`
		want := `{"inputs":[{"meta":{"name":"a.*.b"},"children":[{"keep":1}]},{"meta":{"name":"other"},"children":[{"metadata":"keep","keep":2}]}]}`
		path := `inputs.#[meta.name=="a.*.b"].children[*].metadata`

		// The existing traversal handles this query when no normalization occurs.
		got, err := applyBodyDeleteNormalized([]byte(body), objects.OverrideOperation{Op: objects.OverrideOpDelete, Path: path})
		require.NoError(t, err)
		require.JSONEq(t, want, string(got))

		for _, path := range []string{
			`inputs.#[meta.name=="a.*.b"].children[*].metadata`,
			`inputs.#[meta.name=="a.*.b"].children.*.metadata`,
		} {
			t.Run(path, func(t *testing.T) {
				ops, err := json.Marshal([]objects.OverrideOperation{{Op: objects.OverrideOpDelete, Path: path}})
				require.NoError(t, err)
				require.JSONEq(t, want, runMiddleware(t, string(ops), body))
			})
		}
	})

	t.Run("delete wildcard leaves missing and non-array paths unchanged", func(t *testing.T) {
		for _, path := range []string{"input[*].metadata", "input.*.metadata"} {
			ops, err := json.Marshal([]objects.OverrideOperation{{Op: objects.OverrideOpDelete, Path: path}})
			require.NoError(t, err)
			for _, body := range []string{`{}`, `{"input":[]}`, `{"input":null}`, `{"input":{"metadata":"keep"}}`, `{"input":[null,7,"text",{}]}`} {
				require.JSONEq(t, body, runMiddleware(t, string(ops), body))
			}
		}
	})

	t.Run("delete wildcard respects escaped path characters", func(t *testing.T) {
		ops := `[{"op":"delete","path":"message\\.list[*].meta\\.data"}]`
		body := `{"message.list":[{"meta.data":"remove","keep":true}],"message":{"list":[{"meta.data":"keep"}]}}`

		got := runMiddleware(t, ops, body)

		require.JSONEq(t, `{"message.list":[{"keep":true}],"message":{"list":[{"meta.data":"keep"}]}}`, got)
	})

	t.Run("delete preserves exact indexes and escaped literal wildcards", func(t *testing.T) {
		ops := `[{"op":"delete","path":"input.1.metadata"},{"op":"delete","path":"literal\\[\\*\\].metadata"},{"op":"delete","path":"messages.\\*.reasoning_content"}]`
		body := `{"input":[{"metadata":"keep"},{"metadata":"remove","keep":true}],"literal[*]":{"metadata":"remove","keep":false},"messages":[{"reasoning_content":"keep"}]}`

		got := runMiddleware(t, ops, body)

		require.JSONEq(t, `{"input":[{"metadata":"keep"},{"keep":true}],"literal[*]":{"keep":false},"messages":[{"reasoning_content":"keep"}]}`, got)
	})

	t.Run("delete wildcard removes all selected array elements", func(t *testing.T) {
		for _, path := range []string{"input[*]", "input.*"} {
			ops, err := json.Marshal([]objects.OverrideOperation{{Op: objects.OverrideOpDelete, Path: path}})
			require.NoError(t, err)
			got := runMiddleware(t, string(ops), `{"input":[1,2,3],"keep":true}`)
			require.JSONEq(t, `{"input":[],"keep":true}`, got)
		}
	})

	t.Run("delete wildcard preserves relative paths while rebuilding arrays", func(t *testing.T) {
		for _, tt := range []struct {
			name string
			path string
			body string
			want string
		}{
			{
				name: "root array",
				path: "[*].metadata",
				body: `[{"metadata":true,"keep":9007199254740993},null,7]`,
				want: `[{"keep":9007199254740993},null,7]`,
			},
			{
				name: "adjacent wildcards",
				path: "input[*][*].metadata",
				body: `{"input":[[{"metadata":true,"keep":1},7],[{"metadata":null}],null]}`,
				want: `{"input":[[{"keep":1},7],[{}],null]}`,
			},
			{
				name: "remove nested items",
				path: "input[*][*]",
				body: `{"input":[[1,2],[3],null]}`,
				want: `{"input":[[],[],null]}`,
			},
			{
				name: "wildcard in an empty object key",
				path: "input[*].[*]",
				body: `{"input":[{"":[1,2],"keep":true}]}`,
				want: `{"input":[{"":[],"keep":true}]}`,
			},
			{
				name: "field wildcard in an empty object key",
				path: "input[*].[*].metadata",
				body: `{"input":[{"":[{"metadata":true,"keep":1}]}]}`,
				want: `{"input":[{"":[{"keep":1}]}]}`,
			},
			{
				name: "empty key wildcard does not select the array item itself",
				path: "input[*].[*]",
				body: `{"input":[[1,2],null]}`,
				want: `{"input":[[1,2],null]}`,
			},
			{
				name: "empty object key",
				path: "input[*].",
				body: `{"input":[{"":true,"keep":1},null,{"":2}]}`,
				want: `{"input":[{"keep":1},null,{}]}`,
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				ops, err := json.Marshal([]objects.OverrideOperation{{Op: objects.OverrideOpDelete, Path: tt.path}})
				require.NoError(t, err)
				got := runMiddleware(t, string(ops), tt.body)
				require.Equal(t, tt.want, got)
			})
		}
	})

	t.Run("delete wildcard without matches preserves the original bytes", func(t *testing.T) {
		body := `{ "input": [ { "keep": 1e+09 }, null, 7 ], "id": 9007199254740993 }`
		for _, path := range []string{"input[*].metadata", "input.*.metadata"} {
			ops, err := json.Marshal([]objects.OverrideOperation{{Op: objects.OverrideOpDelete, Path: path}})
			require.NoError(t, err)
			require.Equal(t, body, runMiddleware(t, string(ops), body))
		}
	})

	t.Run("array_append inserts a single object at the end", func(t *testing.T) {
		ops := `[{"op":"array_append","path":"system","value":"{\"type\":\"text\",\"text\":\"injected\"}"}]`
		got := runMiddleware(t, ops, `{"system":[{"type":"text","text":"original"}]}`)

		require.Equal(t, "original", gjson.Get(got, "system.0.text").String())
		require.Equal(t, "injected", gjson.Get(got, "system.1.text").String())
		require.Equal(t, int64(2), gjson.Get(got, "system.#").Int())
	})

	t.Run("array_prepend inserts a single object at the start", func(t *testing.T) {
		ops := `[{"op":"array_prepend","path":"system","value":"{\"type\":\"text\",\"text\":\"injected\"}"}]`
		got := runMiddleware(t, ops, `{"system":[{"type":"text","text":"original"}]}`)

		require.Equal(t, "injected", gjson.Get(got, "system.0.text").String())
		require.Equal(t, "original", gjson.Get(got, "system.1.text").String())
	})

	t.Run("array_prepend with array value spreads elements (splat default true)", func(t *testing.T) {
		ops := `[{"op":"array_prepend","path":"system","value":"[{\"text\":\"a\"},{\"text\":\"b\"}]"}]`
		got := runMiddleware(t, ops, `{"system":[{"text":"original"}]}`)

		require.Equal(t, "a", gjson.Get(got, "system.0.text").String())
		require.Equal(t, "b", gjson.Get(got, "system.1.text").String())
		require.Equal(t, "original", gjson.Get(got, "system.2.text").String())
	})

	t.Run("array_prepend with splat=false inserts the array as a single element", func(t *testing.T) {
		ops := `[{"op":"array_prepend","path":"tags","value":"[\"a\",\"b\"]","splat":false}]`
		got := runMiddleware(t, ops, `{"tags":["x"]}`)

		require.True(t, gjson.Get(got, "tags.0").IsArray())
		require.Equal(t, "a", gjson.Get(got, "tags.0.0").String())
		require.Equal(t, "b", gjson.Get(got, "tags.0.1").String())
		require.Equal(t, "x", gjson.Get(got, "tags.1").String())
	})

	t.Run("array_insert at positive index", func(t *testing.T) {
		ops := `[{"op":"array_insert","path":"items","index":1,"value":"X"}]`
		got := runMiddleware(t, ops, `{"items":["a","b","c"]}`)

		require.Equal(t, `["a","X","b","c"]`, gjson.Get(got, "items").Raw)
	})

	t.Run("array_insert with negative index counts from end", func(t *testing.T) {
		ops := `[{"op":"array_insert","path":"items","index":-1,"value":"X"}]`
		got := runMiddleware(t, ops, `{"items":["a","b","c"]}`)

		// -1 means "before last": result -> [a, b, X, c]
		require.Equal(t, `["a","b","X","c"]`, gjson.Get(got, "items").Raw)
	})

	t.Run("array_insert clamps out-of-range index", func(t *testing.T) {
		ops := `[{"op":"array_insert","path":"items","index":99,"value":"X"}]`
		got := runMiddleware(t, ops, `{"items":["a","b"]}`)

		require.Equal(t, `["a","b","X"]`, gjson.Get(got, "items").Raw)
	})

	t.Run("array_append on missing path creates new array", func(t *testing.T) {
		ops := `[{"op":"array_append","path":"system","value":"{\"type\":\"text\",\"text\":\"only\"}"}]`
		got := runMiddleware(t, ops, `{}`)

		require.Equal(t, "only", gjson.Get(got, "system.0.text").String())
		require.Equal(t, int64(1), gjson.Get(got, "system.#").Int())
	})

	t.Run("array_prepend on non-array path is a no-op with warning", func(t *testing.T) {
		ops := `[{"op":"array_prepend","path":"system","value":"X"}]`
		got := runMiddleware(t, ops, `{"system":"not-an-array"}`)

		// On error the middleware logs a warning but continues with the unchanged body.
		require.Equal(t, "not-an-array", gjson.Get(got, "system").String())
	})

	t.Run("multiple array_prepend ops apply in declared order at index 0", func(t *testing.T) {
		// Two prepends: each runs against current state and inserts at index 0.
		// First op inserts B -> [B, original]; second op inserts A -> [A, B, original].
		ops := `[
			{"op":"array_prepend","path":"system","value":"{\"text\":\"B\"}"},
			{"op":"array_prepend","path":"system","value":"{\"text\":\"A\"}"}
		]`
		got := runMiddleware(t, ops, `{"system":[{"text":"original"}]}`)

		require.Equal(t, "A", gjson.Get(got, "system.0.text").String())
		require.Equal(t, "B", gjson.Get(got, "system.1.text").String())
		require.Equal(t, "original", gjson.Get(got, "system.2.text").String())
	})

	t.Run("array_prepend supports nested cache_control objects", func(t *testing.T) {
		ops := `[{"op":"array_prepend","path":"system","value":"{\"type\":\"text\",\"text\":\"prefix\",\"cache_control\":{\"type\":\"ephemeral\"}}"}]`
		got := runMiddleware(t, ops, `{"system":[{"type":"text","text":"user"}]}`)

		require.Equal(t, "ephemeral", gjson.Get(got, "system.0.cache_control.type").String())
		require.Equal(t, "prefix", gjson.Get(got, "system.0.text").String())
		require.Equal(t, "user", gjson.Get(got, "system.1.text").String())
	})

	t.Run("array op respects condition", func(t *testing.T) {
		// Condition false: no change.
		ops := `[{"op":"array_append","path":"system","value":"X","condition":"{{eq .Model \"never\"}}"}]`
		got := runMiddleware(t, ops, `{"system":["a"]}`)
		require.Equal(t, `["a"]`, gjson.Get(got, "system").Raw)

		// Condition true: append happens.
		ops = `[{"op":"array_append","path":"system","value":"X","condition":"{{eq .Model \"claude-sonnet-4-6\"}}"}]`
		got = runMiddleware(t, ops, `{"system":["a"]}`)
		require.Equal(t, `["a","X"]`, gjson.Get(got, "system").Raw)
	})

	t.Run("array_prepend supports templated value", func(t *testing.T) {
		ops := `[{"op":"array_prepend","path":"system","value":"{\"type\":\"text\",\"text\":\"session-{{index .Metadata \"session_id\"}}\"}"}]`
		got := runMiddleware(t, ops, `{"system":[{"text":"u"}]}`)

		require.Equal(t, "session-sess-9", gjson.Get(got, "system.0.text").String())
	})

	t.Run("array_remove removes matching tool by nested name", func(t *testing.T) {
		ops := `[{
			"op":"array_remove",
			"path":"tools",
			"match":{"path":"function.name","eq":"web_search"}
		}]`
		got := runMiddleware(t, ops, `{
			"tools":[
				{"type":"function","function":{"name":"get_weather"}},
				{"type":"function","function":{"name":"web_search"}},
				{"type":"function","function":{"name":"calculate"}}
			]
		}`)

		require.Equal(t, int64(2), gjson.Get(got, "tools.#").Int())
		require.Equal(t, "get_weather", gjson.Get(got, "tools.0.function.name").String())
		require.Equal(t, "calculate", gjson.Get(got, "tools.1.function.name").String())
	})

	t.Run("array_remove keeps non-matching items", func(t *testing.T) {
		ops := `[{"op":"array_remove","path":"tools","match":{"path":"function.name","eq":"missing"}}]`
		got := runMiddleware(t, ops, `{"tools":[{"function":{"name":"web_search"}}]}`)

		require.Equal(t, int64(1), gjson.Get(got, "tools.#").Int())
		require.Equal(t, "web_search", gjson.Get(got, "tools.0.function.name").String())
	})

	t.Run("array_remove on non-array path is a no-op with warning", func(t *testing.T) {
		ops := `[{"op":"array_remove","path":"tools","match":{"path":"function.name","eq":"web_search"}}]`
		got := runMiddleware(t, ops, `{"tools":"not-an-array"}`)

		// On error the middleware logs a warning but continues with the unchanged body.
		require.Equal(t, "not-an-array", gjson.Get(got, "tools").String())
	})

	t.Run("array_remove on missing path is a no-op", func(t *testing.T) {
		ops := `[{"op":"array_remove","path":"tools","match":{"path":"function.name","eq":"web_search"}}]`
		got := runMiddleware(t, ops, `{"messages":[{"role":"user","content":"hello"}]}`)

		require.False(t, gjson.Get(got, "tools").Exists())
		require.Equal(t, "hello", gjson.Get(got, "messages.0.content").String())
	})

	t.Run("array_remove with empty match eq is a no-op with warning", func(t *testing.T) {
		ops := `[{"op":"array_remove","path":"tools","match":{"path":"function.name","eq":""}}]`
		got := runMiddleware(t, ops, `{"tools":[{"function":{"name":"web_search"}},{"function":{"name":""}}]}`)

		// Empty match.eq is rejected defensively at runtime so a malformed stored op cannot remove items accidentally.
		require.Equal(t, int64(2), gjson.Get(got, "tools.#").Int())
	})

	t.Run("array_remove trims match eq before comparing", func(t *testing.T) {
		ops := `[{"op":"array_remove","path":"tools","match":{"path":"function.name","eq":" web_search "}}]`
		got := runMiddleware(t, ops, `{"tools":[{"function":{"name":"web_search"}},{"function":{"name":"calculate"}}]}`)

		require.Equal(t, int64(1), gjson.Get(got, "tools.#").Int())
		require.Equal(t, "calculate", gjson.Get(got, "tools.0.function.name").String())
	})
}

// Models read tool parameters and fill structured outputs in the order the schema lists
// them, so an override must not reorder the fields it moves or the items next to them.
func TestOverrideOperationsKeepFieldOrderAndLargeIntegers(t *testing.T) {
	const (
		schema = `{"type":"object","properties":{"reasoning":{"type":"string"},"answer":{"type":"string"}}}`
		tool   = `{"type":"function","function":{"name":"solve","parameters":` + schema + `}}`
	)

	tests := []struct {
		name string
		body string
		op   objects.OverrideOperation
		want string
	}{
		{
			name: "array_append keeps the existing items",
			body: `{"tools":[` + tool + `]}`,
			op:   objects.OverrideOperation{Op: objects.OverrideOpArrayAppend, Path: "tools", Value: `{"type":"web_search","max_uses":3}`},
			want: `{"tools":[` + tool + `,{"type":"web_search","max_uses":3}]}`,
		},
		{
			name: "array_prepend keeps large integers and spread items",
			body: `{"messages":[{"role":"assistant","input":{"id":1234567890123456789}}]}`,
			op:   objects.OverrideOperation{Op: objects.OverrideOpArrayPrepend, Path: "messages", Value: `[{"role":"system","content":"a"},{"role":"user","content":"b"}]`},
			want: `{"messages":[{"role":"system","content":"a"},{"role":"user","content":"b"},{"role":"assistant","input":{"id":1234567890123456789}}]}`,
		},
		{
			name: "array_insert keeps both sides",
			body: `{"tools":[` + tool + `,` + tool + `]}`,
			op:   objects.OverrideOperation{Op: objects.OverrideOpArrayInsert, Path: "tools", Index: lo.ToPtr(1), Value: `{"type":"web_search"}`},
			want: `{"tools":[` + tool + `,{"type":"web_search"},` + tool + `]}`,
		},
		{
			name: "array_append inserts null as a value",
			body: `{"items":[1]}`,
			op:   objects.OverrideOperation{Op: objects.OverrideOpArrayAppend, Path: "items", Value: `null`},
			want: `{"items":[1,null]}`,
		},
		{
			name: "rename keeps a large seed",
			body: `{"seed":1234567890123456789}`,
			op:   objects.OverrideOperation{Op: objects.OverrideOpRename, From: "seed", To: "random_seed"},
			want: `{"random_seed":1234567890123456789}`,
		},
		{
			name: "copy keeps the schema order",
			body: `{"schema":` + schema + `}`,
			op:   objects.OverrideOperation{Op: objects.OverrideOpCopy, From: "schema", To: "format"},
			want: `{"schema":` + schema + `,"format":` + schema + `}`,
		},
		{
			name: "copy of a computed count",
			body: `{"messages":[1,2]}`,
			op:   objects.OverrideOperation{Op: objects.OverrideOpCopy, From: "messages.#", To: "count"},
			want: `{"messages":[1,2],"count":2}`,
		},
		{
			name: "set keeps the order of the configured value",
			body: `{"model":"m"}`,
			op:   objects.OverrideOperation{Op: objects.OverrideOpSet, Path: "schema", Value: schema},
			want: `{"model":"m","schema":` + schema + `}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := applyBodyOperation(context.Background(), []byte(tt.body), tt.op, RenderContext{}, nil)
			require.NoError(t, err)
			require.Equal(t, tt.want, string(got))
		})
	}
}

// TestOverrideBodySkipsNonJSONBody guards the image edit regression: sjson rebuilds a
// non-JSON document from scratch, so applying body overrides to a multipart payload used
// to replace the whole form with a tiny JSON object while Content-Type still advertised
// the multipart boundary, producing a truncated upstream request.
func TestOverrideBodySkipsNonJSONBody(t *testing.T) {
	ctx := context.Background()

	multipartBody := []byte("--boundary123\r\n" +
		"Content-Disposition: form-data; name=\"image\"; filename=\"image_1.png\"\r\n" +
		"Content-Type: image/png\r\n\r\n" +
		"\x89PNG\r\n\x1a\nbinary-image-bytes\r\n" +
		"--boundary123\r\n" +
		"Content-Disposition: form-data; name=\"prompt\"\r\n\r\n" +
		"make it blue\r\n" +
		"--boundary123--\r\n")

	newOutbound := func() *PersistentOutboundTransformer {
		channel := &biz.Channel{
			Channel: &ent.Channel{
				ID:              1,
				Name:            "test-channel",
				SupportedModels: []string{"gpt-image-1"},
				Settings: &objects.ChannelSettings{
					BodyOverrideOperations: []objects.OverrideOperation{
						{Op: objects.OverrideOpSet, Path: "response_format", Value: "b64_json"},
					},
				},
			},
			Outbound: &mockTransformer{},
		}

		return &PersistentOutboundTransformer{
			wrapped: &mockTransformer{},
			state: &PersistenceState{
				CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
				CurrentCandidateIndex: 0,
				CurrentModelIndex:     0,
				LlmRequest:            &llm.Request{Model: "gpt-image-1"},
			},
		}
	}

	t.Run("multipart body is left untouched", func(t *testing.T) {
		headers := make(http.Header)
		headers.Set("Content-Type", "multipart/form-data; boundary=boundary123")

		request := &httpclient.Request{
			Method:      "POST",
			URL:         "https://api.example.com/v1/images/edits",
			Headers:     headers,
			ContentType: "multipart/form-data; boundary=boundary123",
			Body:        multipartBody,
		}

		modified, err := applyOverrideRequestBody(newOutbound()).OnOutboundRawRequest(ctx, request)
		require.NoError(t, err)
		require.Equal(t, multipartBody, modified.Body)
	})

	t.Run("multipart body without explicit content type is left untouched", func(t *testing.T) {
		request := &httpclient.Request{
			Method: "POST",
			URL:    "https://api.example.com/v1/images/edits",
			Body:   multipartBody,
		}

		modified, err := applyOverrideRequestBody(newOutbound()).OnOutboundRawRequest(ctx, request)
		require.NoError(t, err)
		require.Equal(t, multipartBody, modified.Body)
	})

	t.Run("json body still gets overridden", func(t *testing.T) {
		headers := make(http.Header)
		headers.Set("Content-Type", "application/json")

		request := &httpclient.Request{
			Method:      "POST",
			URL:         "https://api.example.com/v1/images/generations",
			Headers:     headers,
			ContentType: "application/json",
			Body:        []byte(`{"model":"gpt-image-1","prompt":"a cat"}`),
		}

		modified, err := applyOverrideRequestBody(newOutbound()).OnOutboundRawRequest(ctx, request)
		require.NoError(t, err)
		require.Equal(t, "b64_json", gjson.GetBytes(modified.Body, "response_format").String())
		require.Equal(t, "a cat", gjson.GetBytes(modified.Body, "prompt").String())
	})
}

func TestOverrideDeleteWildcardAllocationBudget(t *testing.T) {
	ctx := context.Background()
	for _, path := range []string{"input[*].metadata", "input.*.metadata"} {
		t.Run(path, func(t *testing.T) {
			operations, err := json.Marshal([]objects.OverrideOperation{{Op: objects.OverrideOpDelete, Path: path}})
			require.NoError(t, err)
			channel := &biz.Channel{
				Channel: &ent.Channel{
					Settings: &objects.ChannelSettings{OverrideParameters: string(operations)},
				},
			}
			outbound := &PersistentOutboundTransformer{
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
					LlmRequest:       &llm.Request{Model: "test"},
				},
			}
			middleware := applyOverrideRequestBody(outbound)
			items := strings.TrimSuffix(strings.Repeat(`{"metadata":true,"keep":1},`, 128), ",")
			body := []byte(`{"input":[` + items + `],"padding":"` + strings.Repeat("x", 256*1024) + `"}`)
			var got []byte

			result := testing.Benchmark(func(b *testing.B) {
				b.ReportAllocs()
				for range b.N {
					request, err := middleware.OnOutboundRawRequest(ctx, &httpclient.Request{Body: body})
					if err != nil {
						b.Fatal(err)
					}
					got = request.Body
				}
			})

			require.Equal(t, int64(128), gjson.GetBytes(got, "input.#").Int())
			require.False(t, gjson.GetBytes(got, "input.0.metadata").Exists())
			require.Equal(t, int64(1), gjson.GetBytes(got, "input.127.keep").Int())
			require.Len(t, gjson.GetBytes(got, "padding").String(), 256*1024)
			// Allow ample middleware overhead, but not a full-body copy for every item.
			require.Less(t, result.AllocedBytesPerOp(), int64(8*len(body)))
			t.Logf("request bytes: %d; allocated bytes/op: %d", len(body), result.AllocedBytesPerOp())
		})
	}
}

func TestOverrideConditionTemplateFunctions(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name      string
		model     string
		condition string
		want      bool
	}{
		{name: "contains matches substring", model: "anthropic/claude-sonnet-4.5", condition: `{{contains "claude" .Model}}`, want: true},
		{name: "contains misses substring", model: "openai/gpt-4", condition: `{{contains "claude" .Model}}`, want: false},
		{name: "contains works as a pipeline", model: "anthropic/claude-sonnet-4.5", condition: `{{.Model | contains "claude"}}`, want: true},
		{name: "regexMatch matches", model: "anthropic/claude-sonnet-4.5", condition: `{{regexMatch "^anthropic/claude-" .Model}}`, want: true},
		{name: "regexMatch misses", model: "openai/gpt-4", condition: `{{regexMatch "^anthropic/claude-" .Model}}`, want: false},
		{name: "regexMatch is unanchored", model: "proxy/claude-sonnet", condition: `{{regexMatch "claude" .Model}}`, want: true},
		{name: "regexMatch ignores an invalid pattern", model: "anthropic/claude-sonnet-4.5", condition: `{{regexMatch "[" .Model}}`, want: false},
		{name: "globMatch matches", model: "anthropic/claude-sonnet-4.5", condition: `{{globMatch "**/claude-*" .Model}}`, want: true},
		{name: "globMatch keeps star within a segment", model: "anthropic/openai/claude", condition: `{{globMatch "anthropic/*" .Model}}`, want: false},
		{name: "globMatch ignores an invalid pattern", model: "model-a", condition: `{{globMatch "model-[" .Model}}`, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := &biz.Channel{
				Channel: &ent.Channel{
					ID:   1,
					Name: "condition-func-test",
					Settings: &objects.ChannelSettings{
						BodyOverrideOperations: []objects.OverrideOperation{
							{Op: objects.OverrideOpSet, Path: "matched", Value: "yes", Condition: tt.condition},
						},
					},
				},
				Outbound: &mockTransformer{},
			}
			outbound := &PersistentOutboundTransformer{
				wrapped: &mockTransformer{},
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
					LlmRequest:       &llm.Request{Model: tt.model},
					OriginalModel:    tt.model,
				},
			}

			middleware := applyOverrideRequestBody(outbound)
			result, err := middleware.OnOutboundRawRequest(ctx, &httpclient.Request{Body: []byte(`{"model":"test"}`)})
			require.NoError(t, err)
			require.Equal(t, tt.want, gjson.GetBytes(result.Body, "matched").Exists())
		})
	}
}
