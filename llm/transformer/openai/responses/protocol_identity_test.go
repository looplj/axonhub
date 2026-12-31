package responses_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/oauth"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/openai/codex"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

func TestResponsesAssistantPhaseSurvivesCodexRequestConversion(t *testing.T) {
	body := []byte(`{
		"model":"synthetic",
		"max_output_tokens":100,
		"input":[
			{"role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"Checking."}]},
			{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_lookup","output":"Found."},
			{"type":"reasoning","id":"rs_followup","summary":[],"encrypted_content":"gAAAA_FOLLOWUP"},
			{"role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"One more check."}]},
			{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Done."}]},
			{"role":"assistant","content":[{"type":"output_text","text":"Done."}]},
			{"role":"assistant","phase":"commentary","content":[]},
			{"role":"assistant","phase":"commentary","content":[{"type":"refusal","refusal":"Unsupported part"}]}
		]
	}`)
	req, err := responses.NewInboundTransformer().TransformRequest(t.Context(), &httpclient.Request{Body: body})
	require.NoError(t, err)
	require.NotNil(t, req.MaxCompletionTokens)

	outbound, err := codex.NewOutboundTransformer(codex.Params{
		BaseURL:       "https://example.invalid",
		TokenProvider: oauth.NewStaticTokenProvider(&oauth.OAuthCredentials{AccessToken: "synthetic"}),
		Transport:     responses.TransportWebSocket,
	})
	require.NoError(t, err)

	wire, err := outbound.TransformRequest(t.Context(), req)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(wire.Body, "max_output_tokens").Exists())
	require.JSONEq(t, `[
		{"type":"message","role":"assistant","phase":"commentary","status":"completed","content":[{"type":"output_text","text":"Checking."}]},
		{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_lookup","output":"Found."},
		{"type":"reasoning","id":"rs_followup","summary":[],"encrypted_content":"gAAAA_FOLLOWUP"},
		{"type":"message","role":"assistant","phase":"commentary","status":"completed","content":[{"type":"output_text","text":"One more check."}]},
		{"type":"message","role":"assistant","phase":"final_answer","status":"completed","content":[{"type":"output_text","text":"Done."}]},
		{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Done."}]},
		{"type":"message","role":"assistant","phase":"commentary","status":"completed","content":[]}
	]`, gjson.GetBytes(wire.Body, "input").Raw)
}

func TestResponsesInputOrderAcrossToolCalls(t *testing.T) {
	const reasoning = `{"type":"reasoning","id":"rs","summary":[],"encrypted_content":"gAAAA_TEST"}`
	const call = `{"type":"function_call","call_id":"a","name":"lookup","arguments":"{}"}`
	const result = `{"type":"function_call_output","call_id":"a","output":"ok"}`
	const custom = `{"type":"custom_tool_call","call_id":"b","name":"run","input":"one"}`
	const customResult = `{"type":"custom_tool_call_output","call_id":"b","output":"two"}`
	const note = `{"type":"message","role":"assistant","phase":"commentary","status":"completed","content":[{"type":"output_text","text":"checking"}]}`
	const first = `{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"first"}]}`
	const second = `{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"second"}]}`
	const empty = `{"type":"message","role":"assistant","phase":"commentary","status":"completed","content":[]}`

	out, err := responses.NewOutboundTransformer("https://example.invalid", "test")
	require.NoError(t, err)
	for _, tc := range []struct {
		name  string
		items []string
	}{
		{"call before and after commentary", []string{reasoning, call, note, custom, customResult, result}},
		{"commentary between calls and results", []string{call, custom, note, customResult, empty, result}},
		{"overlapping calls", []string{call, note, custom, result, customResult}},
		{"separate reasoning groups", []string{call, reasoning, custom, empty, result, customResult}},
		{"commentary on both sides", []string{reasoning, note, call, empty, result}},
		{"unphased text on both sides", []string{reasoning, first, call, second, result}},
		{"consecutive unphased messages", []string{reasoning, first, second, call, result}},
		{"consecutive groups", []string{call, note, result, custom, empty, customResult}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := "[" + strings.Join(tc.items, ",") + "]"
			raw := &httpclient.Request{Body: []byte(`{"model":"test","input":` + input + "}")}
			for _, inbound := range []transformer.Inbound{
				responses.NewInboundTransformer(),
				responses.NewWebSocketInboundTransformer(),
				responses.NewCompactInboundTransformer(),
			} {
				req, err := inbound.TransformRequest(t.Context(), raw)
				require.NoError(t, err)
				wire, err := out.TransformRequest(t.Context(), req)
				require.NoError(t, err)
				require.JSONEq(t, input, gjson.GetBytes(wire.Body, "input").Raw, "format %s", req.APIFormat)
			}
		})
	}
}

func TestResponsesInputOrderRespectsChatGroupingAndEdits(t *testing.T) {
	raw := &httpclient.Request{Body: []byte(`{"model":"test","input":[
		{"type":"function_call","call_id":"a","name":"lookup","arguments":"{}"},
		{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"checking"}]},
		{"type":"function_call_output","call_id":"a","output":"original"}
	]}`)}
	req, err := responses.NewInboundTransformer().TransformRequest(t.Context(), raw)
	require.NoError(t, err)
	require.Len(t, req.Messages, 3)
	require.Equal(t, "tool", req.Messages[1].Role)
	require.Equal(t, "assistant", req.Messages[2].Role)

	out, err := responses.NewOutboundTransformer("https://example.invalid", "test")
	require.NoError(t, err)
	encode := func() gjson.Result {
		t.Helper()
		wire, err := out.TransformRequest(t.Context(), req)
		require.NoError(t, err)
		return gjson.GetBytes(wire.Body, "input")
	}
	// Preserve middleware edits and keep the unified history usable by Chat retries.
	*req.Messages[1].Content.Content = "masked"
	input := encode()
	require.Equal(t, "commentary", input.Get("1.phase").String())
	require.Equal(t, "masked", input.Get("2.output").String())
	require.Equal(t, "tool", req.Messages[1].Role)

	// Continuation recovery can join independently decoded histories.
	next, err := responses.NewInboundTransformer().TransformRequest(t.Context(), raw)
	require.NoError(t, err)
	req.Messages = append(req.Messages, next.Messages...)
	input = encode()
	require.Equal(t, "masked", input.Get("2.output").String())
	require.Equal(t, "original", input.Get("5.output").String())

	// Dropping the first commentary must not displace the next call.
	req.Messages = append(req.Messages[:2], req.Messages[3:]...)
	input = encode()
	require.Equal(t, "masked", input.Get("1.output").String())
	require.Equal(t, "function_call", input.Get("2.type").String())
	require.Equal(t, "commentary", input.Get("3.phase").String())
}

func TestResponsesInputOrderAfterToolCallEdit(t *testing.T) {
	raw := &httpclient.Request{Body: []byte(`{"model":"test","input":[
		{"type":"reasoning","id":"rs","summary":[],"encrypted_content":"gAAAA_TEST"},
		{"type":"function_call","call_id":"a","name":"first","arguments":"{}"},
		{"type":"message","role":"assistant","phase":"commentary","content":[]},
		{"type":"function_call","call_id":"b","name":"second","arguments":"{}"}
	]}`)}
	req, err := responses.NewInboundTransformer().TransformRequest(t.Context(), raw)
	require.NoError(t, err)
	require.Len(t, req.Messages, 1)
	require.Len(t, req.Messages[0].ToolCalls, 2)
	req.Messages[0].ToolCalls = req.Messages[0].ToolCalls[1:]

	out, err := responses.NewOutboundTransformer("https://example.invalid", "test")
	require.NoError(t, err)
	wire, err := out.TransformRequest(t.Context(), req)
	require.NoError(t, err)
	input := gjson.GetBytes(wire.Body, "input")
	require.Len(t, input.Array(), 3)
	require.Equal(t, "commentary", input.Get("1.phase").String())
	require.Equal(t, "b", input.Get("2.call_id").String())
}

func TestResponsesInputOrderAfterSystemMessage(t *testing.T) {
	const system = `{"type":"message","role":"system","content":"inline"}`
	const opaque = `{"type":"future_item","role":"system","extra":true}`
	const history = `{"type":"function_call","call_id":"a","name":"lookup","arguments":"{}"},
		{"type":"message","role":"assistant","phase":"commentary","status":"completed","content":[{"type":"output_text","text":"checking"}]},
		{"type":"web_search_call","id":"ws","status":"completed","action":{"type":"search","query":"test"}},
		{"type":"function_call_output","call_id":"a","output":"ok"}`

	out, err := responses.NewOutboundTransformer("https://example.invalid", "test")
	require.NoError(t, err)
	for _, tc := range []struct {
		name         string
		inbound      transformer.Inbound
		instructions string
	}{
		{"http", responses.NewInboundTransformer(), "base\ninline"},
		{"websocket", responses.NewWebSocketInboundTransformer(), "base\ninline"},
		{"compact", responses.NewCompactInboundTransformer(), "base"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encode := func(items string) gjson.Result {
				t.Helper()
				raw := &httpclient.Request{Body: []byte(`{"model":"test","instructions":"base","input":[` + items + `]}`)}
				req, err := tc.inbound.TransformRequest(t.Context(), raw)
				require.NoError(t, err)
				wire, err := out.TransformRequest(t.Context(), req)
				require.NoError(t, err)
				require.Equal(t, tc.instructions, gjson.GetBytes(wire.Body, "instructions").String())
				return gjson.GetBytes(wire.Body, "input")
			}

			require.JSONEq(t, "["+history+"]", encode(system+","+history).Raw)
			require.JSONEq(t, "["+opaque+"]", encode(system+","+opaque).Raw)
			require.False(t, encode(system).Exists())
		})
	}
}

func TestResponsesInputOrderWithRawItemsAndReminder(t *testing.T) {
	raw := &httpclient.Request{Body: []byte(`{"model":"test","text":{"format":{"type":"json_object"}},"input":[
		{"type":"function_call","call_id":"a","name":"lookup","arguments":"{}"},
		{"role":"system","content":"inline"},
		{"type":"reasoning","summary":[]},
		{"type":"additional_tools","id":"at_1","tools":[]},
		{"type":"message","role":"assistant","phase":"commentary","content":[]},
		{"type":"function_call_output","call_id":"a","output":"ok"}
	]}`)}
	req, err := responses.NewInboundTransformer().TransformRequest(t.Context(), raw)
	require.NoError(t, err)
	out, err := responses.NewOutboundTransformer("https://example.invalid", "test")
	require.NoError(t, err)
	wire, err := out.TransformRequest(t.Context(), req)
	require.NoError(t, err)
	input := gjson.GetBytes(wire.Body, "input")
	require.Len(t, input.Array(), 5)
	require.Equal(t, "developer", input.Get("0.role").String())
	require.Equal(t, "function_call", input.Get("1.type").String())
	require.Equal(t, "at_1", input.Get("2.id").String())
	require.Equal(t, "commentary", input.Get("3.phase").String())
	require.Equal(t, "function_call_output", input.Get("4.type").String())
}

func TestResponsesProtocolCharacterization(t *testing.T) {
	// Given: the existing HTTP transformer and a synthetic client body.
	inbound := responses.NewInboundTransformer()
	outbound, err := responses.NewOutboundTransformer("https://example.invalid", "synthetic")
	require.NoError(t, err)
	request, err := inbound.TransformRequest(context.Background(), &httpclient.Request{Body: []byte(`{"model":"synthetic","input":"canary"}`)})
	require.NoError(t, err)
	// When: the real module surface transforms the request.
	wire, err := outbound.TransformRequest(context.Background(), request)
	// Then: HTTP identity, input and native Images rejection remain intact.
	require.NoError(t, err)
	require.Equal(t, llm.APIFormatOpenAIResponse, request.APIFormat)
	require.Equal(t, llm.APIFormatOpenAIResponse.String(), wire.APIFormat)
	require.Contains(t, string(wire.Body), "canary")
	_, err = outbound.TransformRequest(context.Background(), &llm.Request{RequestType: llm.RequestTypeImage})
	require.ErrorIs(t, err, transformer.ErrInvalidRequest)
}

func TestResponsesProtocolIdentity(t *testing.T) {
	t.Run("websocket inbound", func(t *testing.T) {
		// Given
		inbound := responses.NewWebSocketInboundTransformer()
		// When
		request, err := inbound.TransformRequest(context.Background(), &httpclient.Request{Body: []byte(`{"type":"response.create","stream_id":"lane","model":"synthetic","input":"canary"}`)})
		// Then
		require.NoError(t, err)
		require.Equal(t, llm.APIFormatOpenAIResponseWebSocket, inbound.APIFormat())
		require.Equal(t, inbound.APIFormat(), request.APIFormat)
	})
	for _, tc := range []struct {
		transport string
		format    llm.APIFormat
	}{
		{responses.TransportHTTP, llm.APIFormatOpenAIResponse},
		{responses.TransportWebSocket, llm.APIFormatOpenAIResponseWebSocket},
	} {
		t.Run(tc.transport, func(t *testing.T) {
			// Given: a transformer configured for the actual upstream transport.
			outbound, err := responses.NewOutboundTransformerWithConfig(&responses.Config{
				BaseURL: "https://example.invalid", APIKeyProvider: auth.NewStaticKeyProvider("synthetic"), Transport: tc.transport,
			})
			require.NoError(t, err)
			// When: the transformer emits an upstream request.
			wire, err := outbound.TransformRequest(context.Background(), &llm.Request{Model: "synthetic", RequestType: llm.RequestTypeChat})
			// Then: both the transformer and emitted request expose the actual protocol.
			require.NoError(t, err)
			require.Equal(t, tc.format, outbound.APIFormat())
			require.Equal(t, tc.format.String(), wire.APIFormat)
			_, err = outbound.TransformRequest(context.Background(), &llm.Request{Model: "synthetic", RequestType: llm.RequestTypeImage})
			if tc.format == llm.APIFormatOpenAIResponseWebSocket {
				require.ErrorIs(t, err, transformer.ErrUnsupportedConversion)
			} else {
				require.ErrorIs(t, err, transformer.ErrInvalidRequest)
			}
		})
	}
}

func TestResponsesProtocolIdentityRejectsWebSocketCompact(t *testing.T) {
	// Given
	outbound, err := responses.NewOutboundTransformerWithConfig(&responses.Config{
		BaseURL: "https://example.invalid", APIKeyProvider: auth.NewStaticKeyProvider("synthetic"), Transport: responses.TransportWebSocket,
	})
	require.NoError(t, err)
	// When
	wire, err := outbound.TransformRequest(context.Background(), &llm.Request{Model: "synthetic", RequestType: llm.RequestTypeCompact, Compact: &llm.CompactRequest{}})
	// Then
	require.ErrorIs(t, err, transformer.ErrUnsupportedConversion)
	require.Nil(t, wire)
}

func TestResponsesProtocolIdentityInboundStateIsolation(t *testing.T) {
	// Given: one WS transformer reused for two unrelated synthetic requests.
	inbound := responses.NewWebSocketInboundTransformer()
	first, err := inbound.TransformRequest(context.Background(), &httpclient.Request{Body: []byte(`{"type":"response.create","model":"synthetic","previous_response_id":"resp_old","input":"old"}`)})
	require.NoError(t, err)
	require.NotNil(t, first.PreviousResponseID)
	require.Equal(t, "resp_old", *first.PreviousResponseID)
	// When: the next normalized frame has no continuation ID.
	second, err := inbound.TransformRequest(context.Background(), &httpclient.Request{Body: []byte(`{"model":"synthetic","input":"new"}`)})
	// Then: stale state is not inherited by the new request.
	require.NoError(t, err)
	require.Nil(t, second.PreviousResponseID)
	require.Equal(t, llm.APIFormatOpenAIResponseWebSocket, second.APIFormat)
}
