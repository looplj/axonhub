package gemini

import (
	"net/http"
	"strings"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

// Clients may send a tool result as a list of content parts instead of a plain
// string. The text must reach Gemini either way: an empty result looks like a
// tool that succeeded without output.
func TestOutboundTransformer_ToolResultContentParts(t *testing.T) {
	anthropicBody := func(content string) string {
		return `{"model":"gemini-3-pro","max_tokens":64,"messages":[
			{"role":"user","content":"How many rows?"},
			{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"mcp__db__query","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":` + content + `}]}]}`
	}
	openaiBody := func(content string) string {
		return `{"model":"gemini-3-pro","messages":[
			{"role":"user","content":"How many rows?"},
			{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"mcp__db__query","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_1","content":` + content + `}]}`
	}

	tests := []struct {
		name    string
		inbound transformer.Inbound
		body    string
		want    string
	}{
		{
			name:    "anthropic single text block",
			inbound: anthropic.NewInboundTransformer(),
			body:    anthropicBody(`[{"type":"text","text":"42 rows"}]`),
			want:    `{"result":"42 rows"}`,
		},
		{
			name:    "anthropic several text blocks",
			inbound: anthropic.NewInboundTransformer(),
			body:    anthropicBody(`[{"type":"text","text":"42 rows"},{"type":"text","text":"took 3 ms"}]`),
			want:    `{"result":"42 rows\ntook 3 ms"}`,
		},
		{
			name:    "anthropic text block holding a JSON object",
			inbound: anthropic.NewInboundTransformer(),
			body:    anthropicBody(`[{"type":"text","text":"{\"rows\":42}"}]`),
			want:    `{"rows":42}`,
		},
		{
			name:    "openai text parts",
			inbound: openai.NewInboundTransformer(),
			body:    openaiBody(`[{"type":"text","text":"42 rows"}]`),
			want:    `{"result":"42 rows"}`,
		},
		{
			name:    "plain string is unchanged",
			inbound: anthropic.NewInboundTransformer(),
			body:    anthropicBody(`"42 rows"`),
			want:    `{"result":"42 rows"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			llmReq, err := tt.inbound.TransformRequest(t.Context(), &httpclient.Request{
				Headers: http.Header{"Content-Type": []string{"application/json"}},
				Body:    []byte(tt.body),
			})
			require.NoError(t, err)

			outbound, err := NewOutboundTransformer("https://generativelanguage.googleapis.com", "test-api-key")
			require.NoError(t, err)

			req, err := outbound.TransformRequest(t.Context(), llmReq)
			require.NoError(t, err)

			response := gjson.GetBytes(req.Body, "contents.2.parts.0.functionResponse.response")
			require.True(t, response.Exists(), "request body: %s", req.Body)
			require.JSONEq(t, tt.want, response.Raw)
		})
	}
}

// functionCallContents builds Gemini contents from a compact script: "call" and
// "result" parts are written as kind:city or kind:city:id, one turn per string.
func functionCallContents(turns ...string) string {
	contents := []string{`{"role":"user","parts":[{"text":"Compare the weather."}]}`}

	for _, turn := range turns {
		role := "model"
		parts := lo.Map(strings.Fields(turn), func(field string, _ int) string {
			kind, rest, _ := strings.Cut(field, ":")
			city, id, _ := strings.Cut(rest, ":")

			if id != "" {
				id = `"id":"` + id + `",`
			}

			if kind == "call" {
				return `{"functionCall":{` + id + `"name":"get_weather","args":{"city":"` + city + `"}}}`
			}

			role = "user"

			return `{"functionResponse":{` + id + `"name":"get_weather","response":{"city":"` + city + `"}}}`
		})
		contents = append(contents, `{"role":"`+role+`","parts":[`+strings.Join(parts, ",")+`]}`)
	}

	return `{"contents":[` + strings.Join(contents, ",") + `]}`
}

func transformGeminiRequest(t *testing.T, outbound transformer.Outbound, body string) []byte {
	t.Helper()

	llmReq, err := NewInboundTransformer().TransformRequest(t.Context(), &httpclient.Request{
		Path:    "/v1beta/models/test-model:generateContent",
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(body),
	})
	require.NoError(t, err)

	req, err := outbound.TransformRequest(t.Context(), llmReq)
	require.NoError(t, err)

	return req.Body
}

// Gemini matches a function response by ID and otherwise by name, in the order
// of the calls. The other API formats only match by ID, so every result has to
// carry the ID of its own call.
func TestTransformRequest_FunctionResponsesKeepTheirCall(t *testing.T) {
	tests := []struct {
		name  string
		turns []string
		// Cities whose result must reach the provider.
		want []string
		// IDs expected on the calls, when the client sent them.
		wantIDs []string
	}{
		{
			name:    "ids on both sides",
			turns:   []string{"call:Paris:call_1 call:London:call_2", "result:Paris:call_1 result:London:call_2"},
			want:    []string{"Paris", "London"},
			wantIDs: []string{"call_1", "call_2"},
		},
		{
			name:    "ids on both sides, results in another order",
			turns:   []string{"call:Paris:call_1 call:London:call_2", "result:London:call_2 result:Paris:call_1"},
			want:    []string{"Paris", "London"},
			wantIDs: []string{"call_1", "call_2"},
		},
		{
			name:    "ids only on calls",
			turns:   []string{"call:Paris:call_1 call:London:call_2", "result:Paris result:London"},
			want:    []string{"Paris", "London"},
			wantIDs: []string{"call_1", "call_2"},
		},
		{
			name:    "a result with an id does not shift the others",
			turns:   []string{"call:Paris:call_1 call:London:call_2", "result:London result:Paris:call_1"},
			want:    []string{"Paris", "London"},
			wantIDs: []string{"call_1", "call_2"},
		},
		{
			name:  "no ids",
			turns: []string{"call:Paris call:London", "result:Paris result:London"},
			want:  []string{"Paris", "London"},
		},
		{
			name:  "no ids, calls and results in separate contents",
			turns: []string{"call:Paris", "call:London", "result:Paris", "result:London"},
			want:  []string{"Paris", "London"},
		},
		{
			name: "same function again in later turns",
			turns: []string{
				"call:Paris:call_1 call:London:call_2", "result:Paris result:London",
				"call:Rome:call_3 call:Oslo:call_4", "result:Rome result:Oslo",
			},
			want:    []string{"Paris", "London", "Rome", "Oslo"},
			wantIDs: []string{"call_1", "call_2", "call_3", "call_4"},
		},
		{
			name: "same function again in later turns, no ids",
			turns: []string{
				"call:Paris call:London", "result:Paris result:London",
				"call:Rome call:Oslo", "result:Rome result:Oslo",
			},
			want: []string{"Paris", "London", "Rome", "Oslo"},
		},
		{
			name: "unanswered call does not take a later result",
			turns: []string{
				"call:Paris:call_1 call:London:call_2", "result:Paris",
				"call:Rome:call_3", "result:Rome",
			},
			want:    []string{"Paris", "Rome"},
			wantIDs: []string{"call_1", "call_2", "call_3"},
		},
		{
			name:  "client id equal to the first choice for a generated id",
			turns: []string{"call:Paris:gemini_call_1_1 call:London", "result:London result:Paris:gemini_call_1_1"},
			want:  []string{"Paris", "London"},
		},
	}

	formats := []struct {
		name        string
		newOutbound func() (transformer.Outbound, error)
		calls       string
		callID      string
		args        string
		results     string
		resultID    string
		output      string
	}{
		{
			name: "openai chat completions",
			newOutbound: func() (transformer.Outbound, error) {
				return openai.NewOutboundTransformer("https://example.com/v1", "test-api-key")
			},
			calls: "messages.#.tool_calls|@flatten", callID: "id", args: "function.arguments",
			results: `messages.#(role=="tool")#`, resultID: "tool_call_id", output: "content",
		},
		{
			name: "openai responses",
			newOutbound: func() (transformer.Outbound, error) {
				return responses.NewOutboundTransformer("https://example.com/v1", "test-api-key")
			},
			calls: `input.#(type=="function_call")#`, callID: "call_id", args: "arguments",
			results: `input.#(type=="function_call_output")#`, resultID: "call_id", output: "output",
		},
		{
			name: "anthropic messages",
			newOutbound: func() (transformer.Outbound, error) {
				return anthropic.NewOutboundTransformer("https://example.com", "test-api-key")
			},
			calls: `messages.#.content|@flatten|#(type=="tool_use")#`, callID: "id", args: "input",
			results: `messages.#.content|@flatten|#(type=="tool_result")#`, resultID: "tool_use_id", output: "content",
		},
	}

	city := func(value gjson.Result) string {
		return gjson.Get(value.String(), "city").String()
	}

	for _, format := range formats {
		for _, tt := range tests {
			t.Run(format.name+"/"+tt.name, func(t *testing.T) {
				outbound, err := format.newOutbound()
				require.NoError(t, err)

				body := transformGeminiRequest(t, outbound, functionCallContents(tt.turns...))

				cityByID := map[string]string{}
				ids := []string{}

				for _, call := range gjson.GetBytes(body, format.calls).Array() {
					id := call.Get(format.callID).String()
					require.NotEmpty(t, id, "request body: %s", body)
					require.NotContains(t, cityByID, id, "request body: %s", body)
					cityByID[id] = city(call.Get(format.args))
					ids = append(ids, id)
				}

				if tt.wantIDs != nil {
					require.Equal(t, tt.wantIDs, ids)
				}

				answered := []string{}

				for _, result := range gjson.GetBytes(body, format.results).Array() {
					got := city(result.Get(format.output))
					require.Equal(t, cityByID[result.Get(format.resultID).String()], got, "request body: %s", body)
					answered = append(answered, got)
				}

				require.ElementsMatch(t, tt.want, answered, "request body: %s", body)
			})
		}
	}
}

// The client resends its history on every turn, so the IDs filled in for
// earlier calls must not change when the conversation grows.
func TestTransformRequest_GeneratedFunctionCallIDsAreStable(t *testing.T) {
	outbound, err := openai.NewOutboundTransformer("https://example.com/v1", "test-api-key")
	require.NoError(t, err)

	for _, turns := range [][]string{
		{"call:Paris call:London", "result:Paris result:London", "call:Rome", "result:Rome"},
		{"call:Paris:gemini_call_1_1 call:London", "result:Paris result:London", "call:Rome", "result:Rome"},
	} {
		first := gjson.GetBytes(transformGeminiRequest(t, outbound, functionCallContents(turns[:2]...)), "messages").Array()
		second := gjson.GetBytes(transformGeminiRequest(t, outbound, functionCallContents(turns...)), "messages").Array()

		require.Len(t, first, 4)
		require.Len(t, second, 6)

		for i := range first {
			require.Equal(t, first[i].Raw, second[i].Raw)
		}
	}
}

// A response that answers no open call keeps the behavior it always had.
func TestTransformRequest_FunctionResponseWithoutOpenCall(t *testing.T) {
	outbound, err := openai.NewOutboundTransformer("https://example.com/v1", "test-api-key")
	require.NoError(t, err)

	tests := []struct {
		name  string
		turns []string
		want  []string
	}{
		{name: "no call with that name", turns: []string{"result:Paris"}, want: []string{""}},
		{name: "second response to one call", turns: []string{"call:Paris:call_1", "result:Paris result:Paris"}, want: []string{"call_1", "call_1"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := transformGeminiRequest(t, outbound, functionCallContents(tt.turns...))
			ids := lo.Map(gjson.GetBytes(body, `messages.#(role=="tool")#.tool_call_id`).Array(), func(id gjson.Result, _ int) string {
				return id.String()
			})
			require.Equal(t, tt.want, ids)
		})
	}
}

// Not every Gemini API version accepts the id field, so a Gemini channel must
// only receive the IDs that the client sent.
func TestTransformRequest_GeminiChannelGetsNoGeneratedFunctionCallIDs(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://generativelanguage.googleapis.com", "test-api-key")
	require.NoError(t, err)

	tests := []struct {
		name  string
		turns []string
		want  []string
	}{
		{name: "no ids", turns: []string{"call:Paris call:London", "result:Paris result:London"}, want: []string{}},
		{
			name:  "ids only on calls",
			turns: []string{"call:Paris:call_1 call:London:call_2", "result:Paris result:London"},
			want:  []string{"call_1", "call_2", "call_1", "call_2"},
		},
		{
			name: "client ids that look like generated ones",
			turns: []string{
				"call:Paris:gemini_call_a call:London:gemini_call_b",
				"result:London:gemini_call_b result:Paris:gemini_call_a",
			},
			want: []string{"gemini_call_a", "gemini_call_b", "gemini_call_b", "gemini_call_a"},
		},
		{
			name:  "client id equal to the first choice for a generated id",
			turns: []string{"call:Paris:gemini_call_1_1 call:London", "result:London result:Paris:gemini_call_1_1"},
			want:  []string{"gemini_call_1_1", "gemini_call_1_1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := transformGeminiRequest(t, outbound, functionCallContents(tt.turns...))
			ids := []string{}

			for _, part := range gjson.GetBytes(body, "contents.#.parts|@flatten").Array() {
				for _, path := range []string{"functionCall.id", "functionResponse.id"} {
					if id := part.Get(path); id.Exists() {
						ids = append(ids, id.String())
					}
				}
			}

			require.Equal(t, tt.want, ids, "request body: %s", body)
		})
	}
}
