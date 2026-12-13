// 职责: 验证无状态消息、流和媒体转换及请求级鉴权。
// 关联文件:
//
//	llm/transformer/interactions/inbound.go
//	llm/transformer/interactions/outbound.go
//	llm/transformer/interactions/stream.go
package interactions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
)

func transformerForTest(t *testing.T) *OutboundTransformer {
	t.Helper()
	o, e := NewOutboundTransformerWithConfig(Config{APIKeyProvider: auth.NewStaticKeyProvider("secret")})
	if e != nil {
		t.Fatal(e)
	}
	return o
}
func TestStatelessMultiTurn(t *testing.T) {
	ctx := context.Background()
	in := NewInboundTransformer()
	r, e := in.TransformRequest(ctx, &httpclient.Request{Body: []byte(`{
		"model":"gemini", "system_instruction":"rules",
		"input":[
			{"type":"user_input","content":[{"type":"text","text":"weather"},{"type":"image","data":"aGVsbG8=","mime_type":"image/png"}]},
			{"type":"thought","signature":"opaque","summary":[{"type":"text","text":"thinking"}]},
			{"type":"function_call","id":"call1","name":"weather","arguments":{"city":"NY"},"signature":"sig"},
			{"type":"function_result","call_id":"call1","result":{"weather":"sunny"}}
		],
		"tools":[{"type":"function","name":"weather","parameters":{"type":"object"}}],
		"generation_config":{"max_output_tokens":300,"thinking_level":"low"}
	}`)})
	if e != nil {
		t.Fatal(e)
	}
	o := transformerForTest(t)
	h, e := o.TransformRequest(ctx, r)
	if e != nil {
		t.Fatal(e)
	}
	var w wireRequest
	if e = json.Unmarshal(h.Body, &w); e != nil {
		t.Fatal(e)
	}
	if w.Store || w.Background || w.System != "rules" || h.Auth.APIKey != "secret" {
		t.Fatalf("invalid request: %s", h.Body)
	}
	var ss []step
	_ = json.Unmarshal(w.Input, &ss)
	if len(ss) != 4 || ss[2].Signature != "sig" || ss[3].CallID != "call1" || ss[3].Name != "weather" || string(ss[3].Result) != `{"weather":"sunny"}` {
		t.Fatalf("lost history: %s", w.Input)
	}
	if o.AllowPassThroughBody(ctx, r, h) || o.AllowPassThroughResponse(ctx, r, h) {
		t.Fatal("passthrough must be disabled")
	}
}
func TestRejectStateAndBuiltinTools(t *testing.T) {
	in := NewInboundTransformer()
	for _, field := range []string{`"previous_interaction_id":"id"`, `"agent":"agent"`, `"agent_config":{}`, `"background":true`, `"store":true`, `"tools":[{"type":"google_search"}]`} {
		_, e := in.TransformRequest(context.Background(), &httpclient.Request{Body: []byte(`{"model":"m","input":"hi",` + field + `}`)})
		if e == nil {
			t.Fatalf("accepted %s", field)
		}
	}
	_, e := transformerForTest(t).TransformRequest(context.Background(), &llm.Request{Tools: []llm.Tool{{Type: "google_search"}}})
	if e == nil {
		t.Fatal("accepted outbound built-in")
	}
}
func TestMediaAndVideoTasks(t *testing.T) {
	ctx := context.Background()
	o := transformerForTest(t)
	for _, typ := range []string{"image", "video"} {
		body := `{"model":"m","input":"draw","response_format":{"type":"` + typ + `","aspect_ratio":"16:9"}}`
		r, e := NewInboundTransformer().TransformRequest(ctx, &httpclient.Request{Body: []byte(body)})
		if e != nil {
			t.Fatal(e)
		}
		h, e := o.TransformRequest(ctx, r)
		if e != nil {
			t.Fatal(e)
		}
		if h.RequestType != typ {
			t.Fatalf("route %s", h.RequestType)
		}
		var w wireRequest
		_ = json.Unmarshal(h.Body, &w)
		if typ == "video" && (!w.Background || !w.Store) {
			t.Fatal("video must persist in background")
		}
		if typ == "image" && w.Store {
			t.Fatal("image must be stateless")
		}
	}
	h, e := o.BuildGetVideoTaskRequest(ctx, "unsafe/id?query#fragment")
	if e != nil || !strings.Contains(h.URL, "unsafe%2Fid%3Fquery%23fragment") {
		t.Fatalf("unsafe URL: %v %v", h, e)
	}
	r, e := o.ParseGetVideoTaskResponse(ctx, &httpclient.Response{Body: []byte(`{"id":"provider","status":"completed","steps":[{"type":"model_output","content":[{"type":"video","uri":"gs://bucket/video.mp4","mime_type":"video/mp4"}]}]}`)})
	if e != nil || r.Video.Status != "succeeded" {
		t.Fatalf("%+v %v", r, e)
	}
	r.Video.ID = "external"
	hresp, e := NewInboundTransformer().TransformResponse(ctx, r)
	if e != nil || !strings.Contains(string(hresp.Body), `"id":"external"`) {
		t.Fatalf("lost external ID: %s %v", hresp.Body, e)
	}
	img, e := o.TransformResponse(ctx, &httpclient.Response{Request: &httpclient.Request{RequestType: "image"}, Body: []byte(`{"id":"image","status":"completed","steps":[{"type":"model_output","content":[{"type":"image","data":"aGVsbG8=","mime_type":"image/png"}]}]}`)})
	if e != nil || img.Image.Data[0].B64JSON != "aGVsbG8=" {
		t.Fatal(img, e)
	}
}

type ctxKey struct{}

func TestConcurrentCredentialsAndEndpoints(t *testing.T) {
	o, e := NewOutboundTransformerWithConfig(Config{BaseURL: "https://example.test/v1beta", EndpointPath: "custom/interactions", CredentialResolver: func(ctx context.Context) (string, *httpclient.AuthConfig, error) {
		id := ctx.Value(ctxKey{}).(int)
		return fmt.Sprintf("https://example.test/v1beta1/projects/p%d/locations/eu", id), &httpclient.AuthConfig{Type: "bearer", APIKey: fmt.Sprint(id)}, nil
	}})
	if e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	for n := 0; n < 30; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("credential test panic: %v", p)
				}
			}()
			r, e := o.TransformRequest(context.WithValue(context.Background(), ctxKey{}, n), &llm.Request{Model: "m"})
			if e != nil {
				t.Error(e)
				return
			}
			if !strings.Contains(r.URL, fmt.Sprintf("projects/p%d/locations/eu/custom/interactions", n)) || r.Auth.APIKey != fmt.Sprint(n) {
				t.Errorf("cross-request credentials: %+v", r)
			}
		}(n)
	}
	wg.Wait()
}
func TestEndpointNormalization(t *testing.T) {
	for _, tc := range []struct{ base, path, want string }{{"https://generativelanguage.googleapis.com", "", "https://generativelanguage.googleapis.com/v1beta/interactions"}, {"https://example.test/v1beta", "", "https://example.test/v1beta/interactions"}, {"https://example.test", "custom", "https://example.test/custom"}} {
		o, e := NewOutboundTransformerWithConfig(Config{BaseURL: tc.base, EndpointPath: tc.path})
		if e != nil {
			t.Fatal(e)
		}
		r, e := o.TransformRequest(context.Background(), &llm.Request{Model: "m"})
		if e != nil || r.URL != tc.want {
			t.Fatalf("%+v %v want %s", r, e, tc.want)
		}
	}
}
func TestMediaRegressions(t *testing.T) {
	ctx := context.Background()
	o := transformerForTest(t)
	r, e := NewInboundTransformer().TransformRequest(ctx, &httpclient.Request{Body: []byte(`{"model":"m","input":"video","background":true,"store":true,"response_format":[{"type":"video","delivery":"inline"}]}`)})
	if e != nil || r.RequestType != llm.RequestTypeVideo || r.APIFormat != llm.APIFormatGeminiInteractions {
		t.Fatalf("%+v %v", r, e)
	}
	h, e := o.TransformRequest(ctx, &llm.Request{Model: "m", Video: &llm.VideoRequest{Content: []llm.VideoContent{{Type: "text", Text: "video"}}}})
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(string(h.Body), `"delivery":"inline"`) || strings.Contains(string(h.Body), `"resolution":""`) {
		t.Fatal(string(h.Body))
	}
	h, e = o.TransformRequest(ctx, &llm.Request{Model: "m", Image: &llm.ImageRequest{Prompt: "draw", Size: "1024x1024", OutputFormat: "jpeg"}})
	if e != nil || !strings.Contains(string(h.Body), `"image_size":"1K"`) || !strings.Contains(string(h.Body), `"mime_type":"image/jpeg"`) {
		t.Fatalf("%s %v", h.Body, e)
	}
	jpeg := base64.StdEncoding.EncodeToString([]byte{255, 216, 255, 219, 0, 1})
	out, e := NewInboundTransformer().TransformResponse(ctx, &llm.Response{Image: &llm.ImageResponse{Data: []llm.ImageData{{B64JSON: jpeg}}}})
	if e != nil || !strings.Contains(string(out.Body), `"mime_type":"image/jpeg"`) {
		t.Fatalf("%s %v", out.Body, e)
	}
	mixed, e := decodeResponse([]byte(`{"id":"id","status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"before"}]},{"type":"model_output","content":[{"type":"image","uri":"https://image"}]},{"type":"model_output","content":[{"type":"text","text":"after"}]}]}`), nil)
	if e != nil {
		t.Fatal(e)
	}
	parts := mixed.Choices[0].Message.Content.MultipleContent
	if len(parts) != 3 || *parts[0].Text != "before" || parts[1].Type != "image_url" || *parts[2].Text != "after" {
		t.Fatalf("lost order: %+v", parts)
	}
	ms, e := fromSteps([]step{{Type: "function_result", CallID: "call", Result: json.RawMessage(`{"temperature":22}`)}})
	if e != nil || *ms[0].Content.Content != `{"temperature":22}` {
		t.Fatalf("%+v %v", ms, e)
	}
	_, e = o.TransformRequest(ctx, &llm.Request{Model: "m", ToolChoice: &llm.ToolChoice{}})
	if e == nil {
		t.Fatal("tool choice silently dropped")
	}
	_, e = o.TransformRequest(ctx, &llm.Request{Model: "m", Tools: []llm.Tool{{Type: "function", Function: llm.Function{Parameters: json.RawMessage(`{`)}}}})
	if e == nil {
		t.Fatal("invalid JSON silently dropped")
	}
}

type sliceStream[T any] struct {
	items   []T
	current T
}

func (s *sliceStream[T]) Next() bool {
	if len(s.items) == 0 {
		return false
	}
	s.current = s.items[0]
	s.items = s.items[1:]
	return true
}
func (s *sliceStream[T]) Current() T   { return s.current }
func (s *sliceStream[T]) Err() error   { return nil }
func (s *sliceStream[T]) Close() error { return nil }

func TestInteractionsTerminalStatus(t *testing.T) {
	for _, status := range []string{"failed", "cancelled", "in_progress"} {
		terminal := sse(event{Type: "interaction.completed", Interaction: &interaction{ID: "i", Status: status}})
		if _, _, err := transformerForTest(t).AggregateStreamChunks(t.Context(), nil, []*httpclient.StreamEvent{terminal}); err == nil {
			t.Fatalf("unexpected successful completion for %s", status)
		}
	}
	events := []*httpclient.StreamEvent{
		sse(event{Type: "interaction.created", Interaction: &interaction{ID: "i", Model: "m"}}),
		sse(event{Type: "step.start", Index: 2, Step: &step{Type: "model_output"}}),
		sse(event{Type: "step.delta", Index: 2, Delta: encoded(content{Type: "text", Text: "ok"})}),
		sse(event{Type: "interaction.completed", Interaction: &interaction{Status: "completed"}}),
	}
	out := transformerForTest(t)
	s, err := out.TransformStream(t.Context(), nil, &sliceStream[*httpclient.StreamEvent]{items: events})
	if err != nil {
		t.Fatal(err)
	}
	done := 0
	for s.Next() {
		if s.Current() == llm.DoneResponse {
			done++
		}
	}
	if done != 1 || s.Err() != nil {
		t.Fatalf("expected exactly one DONE after clean terminal EOF, got %d, %v", done, s.Err())
	}
	body, meta, err := out.AggregateStreamChunks(t.Context(), nil, events)
	if err != nil || !strings.Contains(string(body), `"text":"ok"`) || meta.ID != "i" {
		t.Fatalf("lost nonzero step or interaction id: %s %v", body, err)
	}
}

func TestFunctionStreamingAndAggregation(t *testing.T) {
	ctx := context.Background()
	events := []*httpclient.StreamEvent{sse(event{Type: "interaction.created", Interaction: &interaction{ID: "id", Model: "m"}}), sse(event{Type: "step.start", Index: 0, Step: &step{Type: "function_call", ID: "c", Name: "weather"}}), sse(event{Type: "step.delta", Index: 0, Delta: encoded(map[string]any{"type": "arguments_delta", "arguments": `{"city":`})}), sse(event{Type: "step.delta", Index: 0, Delta: encoded(map[string]any{"type": "arguments_delta", "arguments": `"NY"}`})}), sse(event{Type: "step.stop", Index: 0}), sse(event{Type: "interaction.completed", Interaction: &interaction{ID: "id", Status: "requires_action", Usage: &usage{Input: 10, Output: 3, Thought: 2, Total: 15}}}), {Type: "done", Data: []byte("[DONE]")}}
	o := transformerForTest(t)
	s, e := o.TransformStream(ctx, nil, &sliceStream[*httpclient.StreamEvent]{items: events})
	if e != nil {
		t.Fatal(e)
	}
	var chunks []*llm.Response
	for s.Next() {
		chunks = append(chunks, s.Current())
		first := s.Current()
		if first != s.Current() {
			t.Fatal("Current is not stable")
		}
	}
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	if len(chunks) != 6 || chunks[3].Choices[0].Delta.ToolCalls[0].Function.Arguments != `"NY"}` {
		t.Fatalf("chunks %+v", chunks)
	}
	b, meta, e := o.AggregateStreamChunks(ctx, nil, events)
	if e != nil || !meta.Completed || meta.Usage.CompletionTokens != 5 {
		t.Fatalf("%s %+v %v", b, meta, e)
	}
	var i interaction
	_ = json.Unmarshal(b, &i)
	if string(i.Steps[0].Arguments) != `{"city":"NY"}` {
		t.Fatalf("%s", b)
	}
	ins, _ := NewInboundTransformer().TransformStream(ctx, &sliceStream[*llm.Response]{items: chunks})
	var native []*httpclient.StreamEvent
	for ins.Next() {
		native = append(native, ins.Current())
	}
	if ins.Err() != nil {
		t.Fatal(ins.Err())
	}
	_, _, e = NewInboundTransformer().AggregateStreamChunks(ctx, native)
	if e != nil {
		t.Fatal(e)
	}
}
func TestStreamErrors(t *testing.T) {
	o := transformerForTest(t)
	for _, events := range [][]*httpclient.StreamEvent{{sse(event{Type: "error", Error: encoded(map[string]any{"message": "bad"})})}, {sse(event{Type: "interaction.created", Interaction: &interaction{ID: "id"}})}} {
		s, _ := o.TransformStream(context.Background(), nil, &sliceStream[*httpclient.StreamEvent]{items: events})
		for s.Next() {
		}
		if s.Err() == nil {
			t.Fatal("missing stream error")
		}
	}
}
