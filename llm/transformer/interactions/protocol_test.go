// 职责: 验证 Interactions 与其他协议之间的参数、签名、图片和流式终态转换。
// 关联文件:
//
//	llm/transformer/interactions/generation.go
//	llm/transformer/interactions/convert.go
//	llm/transformer/interactions/stream.go
//	llm/transformer/openai/image_inbound.go
package interactions_test

import (
	"bytes"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/interactions"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func TestGenerationConfigAcrossProtocols(t *testing.T) {
	ctx := t.Context()
	in := interactions.NewInboundTransformer()
	out, err := interactions.NewOutboundTransformerWithConfig(interactions.Config{})
	require.NoError(t, err)
	chat, err := openai.NewOutboundTransformerWithConfig(&openai.Config{PlatformType: openai.PlatformOpenAI, BaseURL: "https://example.invalid/v1", APIKeyProvider: auth.NewStaticKeyProvider("test")})
	require.NoError(t, err)
	req, err := in.TransformRequest(ctx, &httpclient.Request{Body: []byte(`{
		"model":"m","input":"test","tools":[{"type":"function","name":"weather","parameters":{"type":"object"}}],
		"generation_config":{"temperature":0,"top_p":0.3,"seed":9007199254740993,"max_output_tokens":32,"stop_sequences":["STOP"],"thinking_level":"low","thinking_summaries":"auto","tool_choice":"none"},
		"response_format":{"type":"text","mime_type":"application/json","schema":{"type":"object"}}}`)})
	require.NoError(t, err)
	require.Equal(t, "auto", *req.ReasoningSummary)
	raw, err := chat.TransformRequest(ctx, req)
	require.NoError(t, err)
	for path, want := range map[string]string{"temperature": "0", "top_p": "0.3", "seed": "9007199254740993", "max_completion_tokens": "32", "stop.0": "STOP", "reasoning_effort": "low", "tool_choice": "none", "response_format.json_schema.schema.type": "object"} {
		require.Equal(t, want, gjson.GetBytes(raw.Body, path).String(), path)
	}
	back, err := openai.NewInboundTransformer().TransformRequest(ctx, raw)
	require.NoError(t, err)
	native, err := out.TransformRequest(ctx, back)
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"text","mime_type":"application/json","schema":{"type":"object"}}`, gjson.GetBytes(native.Body, "response_format").Raw)
	for _, choice := range []string{`"auto"`, `"any"`, `"none"`, `"validated"`, `{"allowed_tools":{"mode":"any","tools":["weather","forecast"]}}`} {
		r, err := in.TransformRequest(ctx, &httpclient.Request{Body: []byte(`{"model":"m","input":"test","tools":[{"type":"function","name":"weather"},{"type":"function","name":"forecast"}],"generation_config":{"tool_choice":` + choice + `}}`)})
		require.NoError(t, err)
		wire, err := out.TransformRequest(ctx, r)
		require.NoError(t, err)
		require.JSONEq(t, choice, gjson.GetBytes(wire.Body, "generation_config.tool_choice").Raw)
	}
	req.ToolChoice = &llm.ToolChoice{NamedToolChoice: &llm.NamedToolChoice{Type: "function", Function: llm.ToolFunction{Name: "weather"}}}
	native, err = out.TransformRequest(ctx, req)
	require.NoError(t, err)
	require.JSONEq(t, `{"allowed_tools":{"mode":"any","tools":["weather"]}}`, gjson.GetBytes(native.Body, "generation_config.tool_choice").Raw)
	for _, config := range []string{`{"tool_choice":"invalid"}`, `{"tool_choice":{"allowed_tools":{"tools":[]}}}`, `{"max_output_tokens":1.5}`, `{"seed":"invalid"}`, `{"unknown":true}`} {
		_, err := in.TransformRequest(ctx, &httpclient.Request{Body: []byte(`{"model":"m","input":"test","generation_config":` + config + `}`)})
		require.ErrorIs(t, err, transformer.ErrInvalidRequest)
	}
}

func TestInteractionsAllowedFunctionsAcrossProtocols(t *testing.T) {
	ctx := t.Context()
	in := interactions.NewInboundTransformer()
	claude, err := anthropic.NewOutboundTransformer("https://example.invalid", "test")
	require.NoError(t, err)
	contents, err := gemini.NewOutboundTransformerWithConfig(gemini.Config{BaseURL: "https://example.invalid", APIKeyProvider: auth.NewStaticKeyProvider("test")})
	require.NoError(t, err)
	chat, err := openai.NewOutboundTransformerWithConfig(&openai.Config{PlatformType: openai.PlatformOpenAI, BaseURL: "https://example.invalid/v1", APIKeyProvider: auth.NewStaticKeyProvider("test")})
	require.NoError(t, err)
	resp, err := responses.NewOutboundTransformer("https://example.invalid/v1", "test")
	require.NoError(t, err)
	native, err := interactions.NewOutboundTransformerWithConfig(interactions.Config{})
	require.NoError(t, err)
	request := func(mode, allowed string) (*llm.Request, error) {
		return in.TransformRequest(ctx, &httpclient.Request{Body: []byte(`{
			"model":"m","input":"weather",
			"tools":[{"type":"function","name":"excluded"},{"type":"function","name":"forecast"},{"type":"function","name":"weather"}],
			"generation_config":{"tool_choice":{"allowed_tools":{"mode":"` + mode + `","tools":` + allowed + `}}}
		}`)})
	}
	for _, mode := range []string{"auto", "any", "validated"} {
		for _, out := range []transformer.Outbound{claude, contents, chat, resp, native} {
			t.Run(mode+"/"+out.APIFormat().String(), func(t *testing.T) {
				req, err := request(mode, `["weather","forecast"]`)
				require.NoError(t, err)
				wire, err := out.TransformRequest(ctx, req)
				require.NoError(t, err)
				tools := gjson.GetBytes(wire.Body, "tools").Raw
				require.NotContains(t, tools, `"excluded"`)
				require.Contains(t, tools, `"weather"`)
				require.Contains(t, tools, `"forecast"`)
				if out == native {
					require.JSONEq(t, `{"mode":"`+mode+`","tools":["weather","forecast"]}`, gjson.GetBytes(wire.Body, "generation_config.tool_choice.allowed_tools").Raw)
				}
			})
		}
	}
	for _, names := range []string{`["unknown"]`, `["weather","unknown"]`, `["weather","weather"]`} {
		_, err = request("any", names)
		require.ErrorIs(t, err, transformer.ErrInvalidRequest)
	}
}

func TestSignedFunctionCallJSONAndSSE(t *testing.T) {
	ctx := t.Context()
	out, err := interactions.NewOutboundTransformerWithConfig(interactions.Config{})
	require.NoError(t, err)
	const call = `{"type":"function_call","id":"a","name":"weather","arguments":{"city":"Paris"},"signature":"CgR0ZXN0"}`
	r, err := out.TransformResponse(ctx, &httpclient.Response{Body: []byte(`{"id":"i","status":"requires_action","steps":[` + call + `]}`)})
	require.NoError(t, err)
	chat, err := openai.NewInboundTransformer().TransformResponse(ctx, r)
	require.NoError(t, err)
	require.Equal(t, "CgR0ZXN0", gjson.GetBytes(chat.Body, "choices.0.message.tool_calls.0.extra_content.google.thought_signature").String())
	message := gjson.GetBytes(chat.Body, "choices.0.message").Raw
	back, err := openai.NewInboundTransformer().TransformRequest(ctx, &httpclient.Request{Headers: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"model":"m","messages":[` + message + `]}`)})
	require.NoError(t, err)
	wire, err := out.TransformRequest(ctx, back)
	require.NoError(t, err)
	require.JSONEq(t, `[`+call+`]`, gjson.GetBytes(wire.Body, "input").Raw)
	events := streams.SliceStream([]*httpclient.StreamEvent{
		{Data: []byte(`{"event_type":"interaction.created","interaction":{"id":"i","model":"m"}}`)},
		{Data: []byte(`{"event_type":"step.start","index":3,"step":` + call + `}`)},
		{Data: []byte(`{"event_type":"interaction.completed","interaction":{"id":"i","status":"requires_action"}}`)},
	})
	stream, err := out.TransformStream(ctx, nil, events)
	require.NoError(t, err)
	var chunks []*llm.Response
	for stream.Next() {
		chunks = append(chunks, stream.Current())
	}
	require.NoError(t, stream.Err())
	require.Equal(t, "CgR0ZXN0", chunks[1].Choices[0].Delta.ToolCalls[0].TransformerMetadata[shared.TransformerMetadataKeyGoogleThoughtSignature])
	in := interactions.NewInboundTransformer()
	client, err := in.TransformStream(ctx, streams.SliceStream(chunks))
	require.NoError(t, err)
	var native []*httpclient.StreamEvent
	for client.Next() {
		native = append(native, client.Current())
	}
	require.NoError(t, client.Err())
	body, _, err := in.AggregateStreamChunks(ctx, native)
	require.NoError(t, err)
	require.JSONEq(t, call, gjson.GetBytes(body, "steps.0").Raw)
}

// Parallel function calls arrive as sibling function_call steps after a thought and
// some text. OpenAI-compatible upstreams reject the replay when the tool_calls are
// spread over several assistant messages, so every call must share one message.
func TestParallelFunctionCallsShareOneAssistantMessage(t *testing.T) {
	ctx := t.Context()
	req, err := interactions.NewInboundTransformer().TransformRequest(ctx, &httpclient.Request{Body: []byte(`{
		"model":"m",
		"input":[
			{"type":"user_input","content":[{"type":"text","text":"weather in NY and LA"}]},
			{"type":"thought","signature":"opaque","summary":[{"type":"text","text":"two lookups"}]},
			{"type":"model_output","content":[{"type":"text","text":"checking both"}]},
			{"type":"function_call","id":"call1","name":"weather","arguments":{"city":"NY"}},
			{"type":"function_call","id":"call2","name":"weather","arguments":{"city":"LA"}},
			{"type":"function_result","call_id":"call1","name":"weather","result":"sunny"},
			{"type":"function_result","call_id":"call2","name":"weather","result":"rain"}
		],
		"tools":[{"type":"function","name":"weather","parameters":{"type":"object"}}]}`)})
	require.NoError(t, err)
	chat, err := openai.NewOutboundTransformerWithConfig(&openai.Config{PlatformType: openai.PlatformOpenAI, BaseURL: "https://example.invalid/v1", APIKeyProvider: auth.NewStaticKeyProvider("test")})
	require.NoError(t, err)
	raw, err := chat.TransformRequest(ctx, req)
	require.NoError(t, err)
	messages := gjson.GetBytes(raw.Body, "messages").Array()
	require.Len(t, messages, 4)
	require.Equal(t, "assistant", messages[1].Get("role").String())
	require.Equal(t, "checking both", messages[1].Get("content").String())
	require.Equal(t, "two lookups", messages[1].Get("reasoning_content").String())
	require.Equal(t, []string{"call1", "call2"}, []string{messages[1].Get("tool_calls.0.id").String(), messages[1].Get("tool_calls.1.id").String()})
	require.Equal(t, []int64{0, 1}, []int64{messages[1].Get("tool_calls.0.index").Int(), messages[1].Get("tool_calls.1.index").Int()})
	require.Equal(t, "tool", messages[2].Get("role").String())
	require.Equal(t, "tool", messages[3].Get("role").String())

	// The stateless history still replays as the original steps.
	out, err := interactions.NewOutboundTransformerWithConfig(interactions.Config{})
	require.NoError(t, err)
	wire, err := out.TransformRequest(ctx, req)
	require.NoError(t, err)
	steps := gjson.GetBytes(wire.Body, "input").Array()
	var types []string
	for _, step := range steps {
		types = append(types, step.Get("type").String())
	}
	require.Equal(t, []string{"user_input", "thought", "model_output", "function_call", "function_call", "function_result", "function_result"}, types)
}

func TestImageEditInputsAndMasks(t *testing.T) {
	ctx := t.Context()
	out, err := interactions.NewOutboundTransformerWithConfig(interactions.Config{})
	require.NoError(t, err)
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	require.NoError(t, form.WriteField("prompt", "edit"))
	file, err := form.CreatePart(textproto.MIMEHeader{"Content-Type": {"image/png"}, "Content-Disposition": {`form-data; name="image"; filename="source.png"`}})
	require.NoError(t, err)
	require.NoError(t, png.Encode(file, image.NewRGBA(image.Rect(0, 0, 1, 1))))
	require.NoError(t, form.Close())
	req, err := openai.NewImageEditInboundTransformer().TransformRequest(ctx, &httpclient.Request{Headers: http.Header{"Content-Type": {form.FormDataContentType()}}, Body: buf.Bytes()})
	require.NoError(t, err)
	require.Len(t, req.Image.Images, 1)
	require.Len(t, req.Image.ImageReferences, 1)
	req.Image.ImageReferences = append(req.Image.ImageReferences, llm.ImageReference{ImageURL: "https://example.invalid/second.png"})
	wire, err := out.TransformRequest(ctx, req)
	require.NoError(t, err)
	parts := gjson.GetBytes(wire.Body, "input").Array()
	require.Len(t, parts, 3)
	require.NotEmpty(t, parts[1].Get("data").String())
	require.Equal(t, "https://example.invalid/second.png", parts[2].Get("uri").String())
	req.Image.Mask = []byte("mask")
	_, err = out.TransformRequest(ctx, req)
	require.ErrorIs(t, err, transformer.ErrInvalidRequest)
	req.Image.Mask = nil
	req.Image.MaskReference = &llm.ImageReference{ImageURL: "https://example.invalid/mask.png"}
	_, err = out.TransformRequest(ctx, req)
	require.ErrorIs(t, err, transformer.ErrInvalidRequest)
	const history = `[{"type":"user_input","content":[{"type":"text","text":"one"}]},{"type":"model_output","content":[{"type":"image","uri":"https://example.invalid/first.png"}]},{"type":"user_input","content":[{"type":"text","text":"two"}]}]`
	req, err = interactions.NewInboundTransformer().TransformRequest(ctx, &httpclient.Request{Body: []byte(`{"model":"m","input":` + history + `,"response_format":{"type":"image"}}`)})
	require.NoError(t, err)
	wire, err = out.TransformRequest(ctx, req)
	require.NoError(t, err)
	require.JSONEq(t, history, gjson.GetBytes(wire.Body, "input").Raw)
}

func TestResponsesTerminalToInteractions(t *testing.T) {
	ctx := t.Context()
	out, err := responses.NewOutboundTransformer("https://example.invalid/v1", "test")
	require.NoError(t, err)
	for _, status := range []string{"completed", "cancelled", "failed", "incomplete"} {
		source := streams.SliceStream([]*httpclient.StreamEvent{
			{Data: []byte(`{"type":"response.created","response":{"id":"r","model":"m"}}`)},
			{Data: []byte(`{"type":"response.output_text.delta","delta":"partial"}`)},
			{Data: []byte(`{"type":"response.` + status + `","response":{"id":"r","status":"` + status + `"}}`)},
		})
		mid, err := out.TransformStream(ctx, nil, source)
		require.NoError(t, err)
		s, err := interactions.NewInboundTransformer().TransformStream(ctx, mid)
		require.NoError(t, err)
		var got []string
		for s.Next() {
			if s.Current().Type == "interaction.completed" {
				got = append(got, gjson.GetBytes(s.Current().Data, "interaction.status").String())
			}
		}
		require.NoError(t, s.Err())
		require.Equal(t, []string{status}, got)
	}
}
