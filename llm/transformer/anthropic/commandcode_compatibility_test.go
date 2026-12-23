// Purpose: Verify that compatibility fixes apply only to selected models and preserve unrelated JSON fields.
// Related files:
//   llm/transformer/anthropic/commandcode_compatibility.go
//   llm/transformer/anthropic/outbound.go
// Applicable rules:
//   .agents/rules/go-general.md

package anthropic

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

func TestCommandCodeCompatibilityFinalizerScopesByFinalModel(t *testing.T) {
	t.Parallel()

	body := []byte(`{"model":"provider/model-v2","messages":[{"role":"system","content":"intermediate"}],"thinking":{"type":"enabled","display":"updates","budget_tokens":0}}`)
	tests := []struct {
		name       string
		platform   PlatformType
		apiFormat  string
		models     []string
		wantChange bool
	}{
		{name: "exact final upstream model", platform: PlatformCommandCode, apiFormat: llm.APIFormatAnthropicMessage.String(), models: []string{"provider/model-v2"}, wantChange: true},
		{name: "mapped alias does not match final upstream model", platform: PlatformCommandCode, apiFormat: llm.APIFormatAnthropicMessage.String(), models: []string{"client-alias"}},
		{name: "empty selection matches nothing", platform: PlatformCommandCode, apiFormat: llm.APIFormatAnthropicMessage.String()},
		{name: "other platform is unchanged", platform: PlatformDirect, apiFormat: llm.APIFormatAnthropicMessage.String(), models: []string{"provider/model-v2"}},
		{name: "other API format is unchanged", platform: PlatformCommandCode, apiFormat: llm.APIFormatOpenAIChatCompletion.String(), models: []string{"provider/model-v2"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			outbound := &OutboundTransformer{config: &Config{Type: tt.platform, CommandCodeCompatibilityModels: tt.models}}
			request := &httpclient.Request{APIFormat: tt.apiFormat, Body: append([]byte(nil), body...)}
			originalBody := append([]byte(nil), request.Body...)

			finalized := outbound.FinalizeTransportRequest(request)

			if tt.wantChange {
				require.NotSame(t, request, finalized)
				require.Equal(t, "user", gjson.GetBytes(finalized.Body, "messages.0.role").String())
				require.Equal(t, "adaptive", gjson.GetBytes(finalized.Body, "thinking.type").String())
			} else {
				require.Same(t, request, finalized)
				require.Equal(t, body, finalized.Body)
			}
			require.Equal(t, originalBody, request.Body, "finalizing must not mutate the request shared by retries")
		})
	}
}

func TestCommandCodeCompatibilityFinalizerPreservesSelectedRequestData(t *testing.T) {
	t.Parallel()

	body := []byte(`{
  "model": "provider/model-v2",
  "system": [{"type":"text","text":"top-level system"}],
  "metadata": {"keep": true},
  "messages": [
    {"role":"system","content":[{"type":"text","text":"intermediate system"}]},
    {"role":"assistant","content":[{"type":"text","text":"assistant history"}]},
    {"role":"user","content":[
      {"type":"tool_result","tool_use_id":"read-1","content":[
        {"type":"text","text":"first text"},
        {"type":"image","source":{"type":"base64","data":"image-1"}},
        {"type":"text","text":"second text"},
        {"type":"image","source":{"type":"base64","data":"image-2"}}
      ]},
      {"type":"tool_result","tool_use_id":"read-2","content":[
        {"type":"text","text":"third text"},
        {"type":"image","source":{"type":"base64","data":"image-3"}}
      ]},
      {"type":"text","text":"after tool results"}
    ]}
  ],
  "thinking": {"type":"enabled","display":"updates","budget_tokens":0,"custom":"keep"},
  "output_config": {"effort":"high","other":"keep"}
}`)
	request := &httpclient.Request{APIFormat: llm.APIFormatAnthropicMessage.String(), Body: body}
	outbound := &OutboundTransformer{config: &Config{
		Type:                           PlatformCommandCode,
		CommandCodeCompatibilityModels: []string{"provider/model-v2"},
	}}

	finalized := outbound.FinalizeTransportRequest(request)
	require.NotSame(t, request, finalized)
	require.Equal(t, "top-level system", gjson.GetBytes(finalized.Body, "system.0.text").String())
	require.True(t, gjson.GetBytes(finalized.Body, "metadata.keep").Bool())
	require.Equal(t, "user", gjson.GetBytes(finalized.Body, "messages.0.role").String())
	require.Equal(t, "intermediate system", gjson.GetBytes(finalized.Body, "messages.0.content.0.text").String())
	require.Equal(t, "assistant", gjson.GetBytes(finalized.Body, "messages.1.role").String())
	require.Equal(t, "assistant history", gjson.GetBytes(finalized.Body, "messages.1.content.0.text").String())
	require.Equal(t, "read-1", gjson.GetBytes(finalized.Body, "messages.2.content.0.tool_use_id").String())
	require.Equal(t, "read-2", gjson.GetBytes(finalized.Body, "messages.2.content.1.tool_use_id").String())
	require.Equal(t, "first text", gjson.GetBytes(finalized.Body, "messages.2.content.0.content.0.text").String())
	require.Equal(t, "second text", gjson.GetBytes(finalized.Body, "messages.2.content.0.content.1.text").String())
	require.Contains(t, gjson.GetBytes(finalized.Body, "messages.2.content.0.content.2.text").String(), "image 1, image 2")
	require.Equal(t, "third text", gjson.GetBytes(finalized.Body, "messages.2.content.1.content.0.text").String())
	require.Contains(t, gjson.GetBytes(finalized.Body, "messages.2.content.1.content.1.text").String(), "image 3")
	require.Equal(t, "after tool results", gjson.GetBytes(finalized.Body, "messages.2.content.2.text").String())
	require.Equal(t, "image-1", gjson.GetBytes(finalized.Body, "messages.2.content.3.source.data").String())
	require.Equal(t, "image-2", gjson.GetBytes(finalized.Body, "messages.2.content.4.source.data").String())
	require.Equal(t, "image-3", gjson.GetBytes(finalized.Body, "messages.2.content.5.source.data").String())
	require.Equal(t, "adaptive", gjson.GetBytes(finalized.Body, "thinking.type").String())
	require.False(t, gjson.GetBytes(finalized.Body, "thinking.budget_tokens").Exists())
	require.False(t, gjson.GetBytes(finalized.Body, "thinking.display").Exists())
	require.Equal(t, "keep", gjson.GetBytes(finalized.Body, "thinking.custom").String())
	require.Equal(t, "high", gjson.GetBytes(finalized.Body, "output_config.effort").String())
	require.Equal(t, "keep", gjson.GetBytes(finalized.Body, "output_config.other").String())
	require.Equal(t, body, request.Body, "the original request body must be retained for retry isolation")

	again := outbound.FinalizeTransportRequest(finalized)
	require.Same(t, finalized, again, "a finalized body must be idempotent")
}

func TestCommandCodeCompatibilityDropsEmptySystemMessages(t *testing.T) {
	t.Parallel()

	body := []byte(`{"model":"provider/model-v2","metadata":{"keep":true},"messages":[
		{"role":"user","content":[{"type":"text","text":"before"}]},
		{"role":"system","content":[]},
		{"role":"assistant","content":[]},
		{"role":"system","content":[{"type":"text","text":"nonempty system"}]},
		{"role":"system","content":[]},
		{"role":"user","content":[]}
	]}`)
	outbound := &OutboundTransformer{config: &Config{Type: PlatformCommandCode, CommandCodeCompatibilityModels: []string{"provider/model-v2"}}}
	request := &httpclient.Request{APIFormat: llm.APIFormatAnthropicMessage.String(), Body: body}

	finalized := outbound.FinalizeTransportRequest(request)

	require.NotSame(t, request, finalized)
	require.Equal(t, 4, len(gjson.GetBytes(finalized.Body, "messages").Array()))
	require.Equal(t, "user", gjson.GetBytes(finalized.Body, "messages.0.role").String())
	require.Equal(t, "before", gjson.GetBytes(finalized.Body, "messages.0.content.0.text").String())
	require.Equal(t, "assistant", gjson.GetBytes(finalized.Body, "messages.1.role").String())
	require.Empty(t, gjson.GetBytes(finalized.Body, "messages.1.content").Array())
	require.Equal(t, "user", gjson.GetBytes(finalized.Body, "messages.2.role").String())
	require.Equal(t, "nonempty system", gjson.GetBytes(finalized.Body, "messages.2.content.0.text").String())
	require.Equal(t, "user", gjson.GetBytes(finalized.Body, "messages.3.role").String())
	require.Empty(t, gjson.GetBytes(finalized.Body, "messages.3.content").Array())
	require.True(t, gjson.GetBytes(finalized.Body, "metadata.keep").Bool())
	require.Same(t, finalized, outbound.FinalizeTransportRequest(finalized))
}

func TestCommandCodeCompatibilityConvertsToolReferencesInToolResults(t *testing.T) {
	t.Parallel()

	body := []byte(`{"model":"provider/model-v2","metadata":{"request_id":"keep-me"},
	"tools":[{"name":"ToolSearch","defer_loading":true},{"name":"Read","input_schema":{"type":"object"},"defer_loading":true}],
	"messages":[
		{"role":"assistant","content":[{"type":"text","text":"I searched the tools."},{"type":"tool_use","id":"search-1","name":"ToolSearch","input":{"query":"Read"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"search-1","is_error":false,"content":[
			{"type":"text","text":"Found tools."},
			{"type":"tool_reference","tool_name":"Read"},
			{"type":"text","text":"More details."},
			{"type":"tool_reference","tool_name":"Write"},
			{"type":"image","source":{"type":"base64","media_type":"image/png","data":"image-data"}}
		]},{"type":"text","text":"Keep this after the tool result."}]}
	]}`)
	outbound := &OutboundTransformer{config: &Config{Type: PlatformCommandCode, CommandCodeCompatibilityModels: []string{"provider/model-v2"}}}
	request := &httpclient.Request{APIFormat: llm.APIFormatAnthropicMessage.String(), Body: body}

	finalized := outbound.FinalizeTransportRequest(request)

	require.NotSame(t, request, finalized)
	require.Equal(t, "keep-me", gjson.GetBytes(finalized.Body, "metadata.request_id").String())
	require.Equal(t, "Read", gjson.GetBytes(finalized.Body, "tools.1.name").String())
	require.True(t, gjson.GetBytes(finalized.Body, "tools.1.defer_loading").Bool())
	require.Equal(t, "object", gjson.GetBytes(finalized.Body, "tools.1.input_schema.type").String())
	require.Equal(t, "search-1", gjson.GetBytes(finalized.Body, "messages.0.content.1.id").String())
	require.Equal(t, "search-1", gjson.GetBytes(finalized.Body, "messages.1.content.0.tool_use_id").String())
	require.False(t, gjson.GetBytes(finalized.Body, "messages.1.content.0.is_error").Bool())
	require.Equal(t, "Found tools.", gjson.GetBytes(finalized.Body, "messages.1.content.0.content.0.text").String())
	require.Equal(t, "Tool reference: Read", gjson.GetBytes(finalized.Body, "messages.1.content.0.content.1.text").String())
	require.Equal(t, "More details.", gjson.GetBytes(finalized.Body, "messages.1.content.0.content.2.text").String())
	require.Equal(t, "Tool reference: Write", gjson.GetBytes(finalized.Body, "messages.1.content.0.content.3.text").String())
	require.Contains(t, gjson.GetBytes(finalized.Body, "messages.1.content.0.content.4.text").String(), "image 1")
	require.Equal(t, "Keep this after the tool result.", gjson.GetBytes(finalized.Body, "messages.1.content.1.text").String())
	require.Equal(t, "image-data", gjson.GetBytes(finalized.Body, "messages.1.content.2.source.data").String())
	require.NotContains(t, string(finalized.Body), `"type":"tool_reference"`)
	require.Equal(t, body, request.Body)
	require.Same(t, finalized, outbound.FinalizeTransportRequest(finalized))
}

func TestCommandCodeCompatibilityThinkingBudgetAndEffortOff(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		thinking     string
		outputConfig string
		wantType     string
		wantBudget   string
		wantEffort   string
		wantCustom   string
	}{
		{name: "missing budget is adaptive", thinking: `{"type":"enabled","display":"content"}`, wantType: "adaptive"},
		{name: "null budget is adaptive", thinking: `{"type":"enabled","budget_tokens":null}`, wantType: "adaptive"},
		{name: "zero budget is adaptive", thinking: `{"type":"enabled","budget_tokens":0}`, wantType: "adaptive"},
		{name: "explicit budget stays enabled", thinking: `{"type":"enabled","budget_tokens":1024}`, wantType: "enabled", wantBudget: "1024"},
		{name: "effort off disables thinking and keeps unrelated output config", thinking: `{"type":"enabled","budget_tokens":1024,"custom":"discarded"}`, outputConfig: `{"effort":"off","other":"keep"}`, wantType: "disabled", wantEffort: "", wantCustom: "keep"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(`{"model":"provider/model-v2","messages":[],"thinking":` + tt.thinking)
			if tt.outputConfig != "" {
				body = []byte(`{"model":"provider/model-v2","messages":[],"thinking":` + tt.thinking + `,"output_config":` + tt.outputConfig + `}`)
			} else {
				body = append(body, '}')
			}
			request := &httpclient.Request{APIFormat: llm.APIFormatAnthropicMessage.String(), Body: body}
			outbound := &OutboundTransformer{config: &Config{Type: PlatformCommandCode, CommandCodeCompatibilityModels: []string{"provider/model-v2"}}}

			finalized := outbound.FinalizeTransportRequest(request)

			require.Equal(t, tt.wantType, gjson.GetBytes(finalized.Body, "thinking.type").String())
			if tt.wantBudget == "" {
				require.False(t, gjson.GetBytes(finalized.Body, "thinking.budget_tokens").Exists())
			} else {
				require.Equal(t, tt.wantBudget, gjson.GetBytes(finalized.Body, "thinking.budget_tokens").Raw)
			}
			if tt.wantEffort == "" {
				require.False(t, gjson.GetBytes(finalized.Body, "output_config.effort").Exists())
			}
			if tt.wantCustom != "" {
				require.Equal(t, tt.wantCustom, gjson.GetBytes(finalized.Body, "output_config.other").String())
				require.False(t, gjson.GetBytes(finalized.Body, "thinking.custom").Exists())
			}
		})
	}
}

func TestCommandCodeCompatibilityFinalizerLeavesUnchangedBodyBytes(t *testing.T) {
	t.Parallel()

	body := []byte(` { "model" : "provider/model-v2", "messages" : [{"role":"user","content":"hello"}], "thinking":{"type":"disabled"} } `)
	outbound := &OutboundTransformer{config: &Config{Type: PlatformCommandCode, CommandCodeCompatibilityModels: []string{"provider/model-v2"}}}
	request := &httpclient.Request{APIFormat: llm.APIFormatAnthropicMessage.String(), Body: body}

	finalized := outbound.FinalizeTransportRequest(request)

	require.Same(t, request, finalized)
	require.True(t, bytes.Equal(body, finalized.Body))
}

func TestCommandCodeCompatibilityConvertedToolReferences(t *testing.T) {
	t.Parallel()

	raw := `{"model":"client-alias","max_tokens":4096,"messages":[
		{"role":"user","content":"Find the tool"},
		{"role":"assistant","content":[{"type":"tool_use","id":"search","name":"ToolSearch","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"search","content":[
			{"type":"tool_reference","tool_name":"Echo"}
		]}]},
		{"role":"assistant","content":[{"type":"tool_use","id":"search2","name":"ToolSearch","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"search2","content":[
			{"type":"text","text":"Before"},{"type":"tool_reference","tool_name":"Read"},{"type":"text","text":"After"}
		]}]}
	]}`
	request, finalizer := convertCommandCodeCompatibilityRequest(t, raw)
	const first = "messages.2.content.0.content"
	const second = "messages.4.content.0.content"
	require.Equal(t, `""`, gjson.GetBytes(request.Body, first).Raw)
	require.Same(t, request, finalizer.FinalizeTransportRequest(request))

	// Model overrides run after conversion. The final model decides whether the
	// original references are used, even if the converted model was unselected.
	body, err := sjson.SetBytes(request.Body, "model", "provider/selected")
	require.NoError(t, err)
	selected := *request
	selected.Body = body

	got := finalizer.FinalizeTransportRequest(&selected)
	require.Equal(t, "Tool reference: Echo", gjson.GetBytes(got.Body, first+".0.text").String())
	require.Equal(t, "Before", gjson.GetBytes(got.Body, second+".0.text").String())
	require.Equal(t, "Tool reference: Read", gjson.GetBytes(got.Body, second+".1.text").String())
	require.Equal(t, "After", gjson.GetBytes(got.Body, second+".2.text").String())
	require.Same(t, got, finalizer.FinalizeTransportRequest(got))
	require.Equal(t, `""`, gjson.GetBytes(selected.Body, first).Raw)

	selected.Body, err = sjson.SetBytes(body, first, "override result")
	require.NoError(t, err)
	got = finalizer.FinalizeTransportRequest(&selected)
	require.Equal(t, "override result", gjson.GetBytes(got.Body, first).String())
	require.Equal(t, "Tool reference: Read", gjson.GetBytes(got.Body, second+".1.text").String())
}

func TestCommandCodeCompatibilityConvertedThinkingBudget(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		field     string
		converted string
		want      string
	}{
		{"missing", "", "15000", ""},
		{"null", `,"budget_tokens":null`, "15000", ""},
		{"zero", `,"budget_tokens":0`, "15000", ""},
		{"explicit budget equal to default", `,"budget_tokens":15000`, "15000", "15000"},
		{"explicit positive budget", `,"budget_tokens":2048`, "2048", "2048"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"model":"client-alias","max_tokens":32000,"messages":[{"role":"user","content":"Hello"}],
			"thinking":{"type":"enabled"` + tc.field + `}}`
			request, finalizer := convertCommandCodeCompatibilityRequest(t, raw)
			require.Equal(t, tc.converted, gjson.GetBytes(request.Body, "thinking.budget_tokens").Raw)
			require.Same(t, request, finalizer.FinalizeTransportRequest(request))

			var err error
			request.Body, err = sjson.SetBytes(request.Body, "model", "provider/selected")
			require.NoError(t, err)
			got := finalizer.FinalizeTransportRequest(request)
			require.Equal(t, tc.want, gjson.GetBytes(got.Body, "thinking.budget_tokens").Raw)
			wantType := "enabled"
			if tc.want == "" {
				wantType = "adaptive"
			}
			require.Equal(t, wantType, gjson.GetBytes(got.Body, "thinking.type").String())

			request.Body, err = sjson.SetBytes(request.Body, "thinking.budget_tokens", 4096)
			require.NoError(t, err)
			got = finalizer.FinalizeTransportRequest(request)
			require.Equal(t, int64(4096), gjson.GetBytes(got.Body, "thinking.budget_tokens").Int())
		})
	}
}

func convertCommandCodeCompatibilityRequest(t *testing.T, raw string) (*httpclient.Request, transformer.TransportRequestFinalizer) {
	t.Helper()

	inbound := NewInboundTransformer()
	input, err := inbound.TransformRequest(t.Context(), &httpclient.Request{
		Headers: http.Header{"Content-Type": {"application/json"}},
		Body:    []byte(raw),
	})
	require.NoError(t, err)
	input.Model = "provider/unselected"

	outbound, err := NewOutboundTransformerWithConfig(&Config{
		Type:                           PlatformCommandCode,
		BaseURL:                        "https://example.invalid",
		CommandCodeCompatibilityModels: []string{"provider/selected"},
	})
	require.NoError(t, err)
	request, err := outbound.TransformRequest(t.Context(), input)
	require.NoError(t, err)
	return request, outbound.(transformer.TransportRequestFinalizer)
}
