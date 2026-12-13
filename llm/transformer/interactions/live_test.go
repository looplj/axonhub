// 职责: 显式启用时验证 Developer 和 Vertex 的真实 Interactions 跨协议调用。
// 关联文件:
//
//	llm/transformer/interactions/outbound.go
//	llm/transformer/interactions/inbound.go
//	llm/transformer/interactions/stream.go
//
// 注意事项: 仅从环境指定文件读取凭证；失败不输出凭证、响应正文或媒体。
package interactions_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2/google"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/interactions"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

// Run explicitly with AXONHUB_INTERACTIONS_LIVE=1 and all three credential/project
// variables below. These tests create billable chat, image and video generations.
func TestInteractionsLive(t *testing.T) {
	if os.Getenv("AXONHUB_INTERACTIONS_LIVE") != "1" {
		t.Skip("set AXONHUB_INTERACTIONS_LIVE=1 to run billable integration tests")
	}
	for _, surface := range []string{"developer", "vertex"} {
		t.Run(surface, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			cfg := interactions.Config{BaseURL: "https://generativelanguage.googleapis.com"}
			gc := gemini.Config{BaseURL: cfg.BaseURL}
			if surface == "developer" {
				key := strings.TrimSpace(string(liveCredential(t, "AXONHUB_GEMINI_API_KEY_FILE")))
				if key == "" {
					t.Fatal("empty developer API key file")
				}
				cfg.APIKeyProvider = auth.NewStaticKeyProvider(key)
				gc.APIKeyProvider = cfg.APIKeyProvider
			} else {
				project := os.Getenv("AXONHUB_VERTEX_PROJECT")
				if project == "" || strings.ContainsAny(project, "/?#") {
					t.Fatal("set a valid AXONHUB_VERTEX_PROJECT")
				}
				jwt, err := google.JWTConfigFromJSON(liveCredential(t, "AXONHUB_VERTEX_SA_FILE"), "https://www.googleapis.com/auth/cloud-platform")
				liveCheck(t, "parse service account", err)
				source := jwt.TokenSource(ctx)
				root := "https://aiplatform.googleapis.com/v1beta1/projects/" + project + "/locations/global"
				cfg.BaseURL, cfg.PlatformType = root, interactions.PlatformVertex
				cfg.CredentialResolver = func(context.Context) (string, *httpclient.AuthConfig, error) {
					token, err := source.Token()
					if err != nil {
						return "", nil, errors.New("service account token exchange failed")
					}
					return root, &httpclient.AuthConfig{Type: httpclient.AuthTypeBearer, APIKey: token.AccessToken}, nil
				}
				gc.BaseURL, gc.PlatformType = strings.Replace(root, "/v1beta1/", "/v1/", 1), gemini.PlatformVertex
				gc.CredentialResolver = func(ctx context.Context) (string, *httpclient.AuthConfig, error) {
					_, credential, err := cfg.CredentialResolver(ctx)
					return gc.BaseURL, credential, err
				}
			}
			out, err := interactions.NewOutboundTransformerWithConfig(cfg)
			liveCheck(t, "construct interactions", err)
			client := httpclient.NewHttpClientWithClient(&http.Client{Timeout: 5 * time.Minute})
			call := func(t *testing.T, req *llm.Request) *llm.Response {
				t.Helper()
				h, err := out.TransformRequest(ctx, req)
				liveCheck(t, "encode interactions", err)
				if surface == "developer" && !strings.HasSuffix(h.URL, "/v1beta/interactions") {
					t.Fatal("developer version path missing")
				}
				if req.Stream != nil && *req.Stream {
					s, err := client.DoStream(ctx, h)
					liveCheck(t, "interactions SSE HTTP", err)
					defer s.Close()
					var chunks []*httpclient.StreamEvent
					for s.Next() {
						chunks = append(chunks, s.Current())
					}
					liveCheck(t, "read interactions SSE", s.Err())
					body, _, err := out.AggregateStreamChunks(ctx, h, chunks)
					liveCheck(t, "aggregate interactions SSE", err)
					r, err := out.TransformResponse(ctx, &httpclient.Response{Request: h, Body: body})
					liveCheck(t, "decode aggregated interactions", err)
					return r
				}
				hresp, err := liveDo(ctx, t, client, h)
				liveCheck(t, "interactions HTTP", err)
				r, err := out.TransformResponse(ctx, hresp)
				liveCheck(t, "decode interactions", err)
				return r
			}
			t.Run("chat", func(t *testing.T) {
				for _, streaming := range []bool{false, true} {
					name := "json"
					if streaming {
						name = "sse"
					}
					t.Run(name, func(t *testing.T) {
						req, err := openai.NewInboundTransformer().TransformRequest(ctx, &httpclient.Request{Headers: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"model":"gemini-3.8-flash","messages":[{"role":"user","content":"Reply with the word hello."}]}`)})
						liveCheck(t, "decode OpenAI chat", err)
						req.Stream = &streaming
						r := call(t, req)
						if len(r.Choices) == 0 || r.Choices[0].Message == nil {
							t.Fatal("chat returned no assistant message")
						}
						content := r.Choices[0].Message.Content
						if (content.Content == nil || *content.Content == "") && len(content.MultipleContent) == 0 {
							t.Fatal("chat returned no content")
						}
						for _, in := range []transformer.Inbound{openai.NewInboundTransformer(), anthropic.NewInboundTransformer(), gemini.NewInboundTransformer()} {
							h, err := in.TransformResponse(ctx, r)
							liveCheck(t, "encode client chat response", err)
							if !json.Valid(h.Body) {
								t.Fatal("invalid client response JSON")
							}
						}
					})
				}
			})
			t.Run("tool", func(t *testing.T) {
				req, err := openai.NewInboundTransformer().TransformRequest(ctx, &httpclient.Request{Headers: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"model":"gemini-3.8-flash","messages":[{"role":"user","content":"Call live_weather for Paris, then tell me the weather. You must call the function before answering."}],"tools":[{"type":"function","function":{"name":"live_weather","description":"Get current weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}]}`)})
				liveCheck(t, "decode tool request", err)
				r := call(t, req)
				if len(r.Choices) == 0 || len(r.Choices[0].Message.ToolCalls) == 0 {
					t.Fatal("expected actual function call")
				}
				msg := r.Choices[0].Message
				req.Messages = append(req.Messages, *msg)
				for _, tc := range msg.ToolCalls {
					text := `{"weather":"sunny","temperature_c":21}`
					id := tc.ID
					req.Messages = append(req.Messages, llm.Message{Role: "tool", ToolCallID: &id, Content: llm.MessageContent{Content: &text}})
				}
				if len(call(t, req).Choices) == 0 {
					t.Fatal("tool continuation returned no answer")
				}
			})
			t.Run("generateContent", func(t *testing.T) {
				req, err := interactions.NewInboundTransformer().TransformRequest(ctx, &httpclient.Request{Body: []byte(`{"model":"gemini-3.8-flash","input":"Reply hello."}`)})
				liveCheck(t, "decode interactions input", err)
				g, err := gemini.NewOutboundTransformerWithConfig(gc)
				liveCheck(t, "construct generateContent", err)
				h, err := g.TransformRequest(ctx, req)
				liveCheck(t, "encode generateContent", err)
				hr, err := client.Do(ctx, h)
				liveCheck(t, "generateContent HTTP", err)
				r, err := g.TransformResponse(ctx, hr)
				liveCheck(t, "decode generateContent", err)
				if len(r.Choices) == 0 {
					t.Fatal("generateContent returned no choices")
				}
				result, err := interactions.NewInboundTransformer().TransformResponse(ctx, r)
				liveCheck(t, "encode interactions response", err)
				if !json.Valid(result.Body) {
					t.Fatal("invalid interactions JSON")
				}
			})
			t.Run("generateContentImage", func(t *testing.T) {
				model := os.Getenv("AXONHUB_INTERACTIONS_IMAGE_MODEL")
				if model == "" {
					model = "gemini-nano-banana-3"
				}
				body, err := json.Marshal(map[string]any{
					"model": model, "input": "Draw a single blue circle on white.", "store": false,
					"response_format": map[string]string{"type": "image", "image_size": "1K"},
				})
				liveCheck(t, "encode native image request", err)
				in := interactions.NewInboundTransformer()
				req, err := in.TransformRequest(ctx, &httpclient.Request{Body: body})
				liveCheck(t, "decode native image request", err)
				g, err := gemini.NewOutboundTransformerWithConfig(gc)
				liveCheck(t, "construct generateContent", err)
				h, err := g.TransformRequest(ctx, req)
				liveCheck(t, "encode generateContent image", err)
				hr, err := liveDo(ctx, t, client, h)
				liveCheck(t, "generateContent image HTTP", err)
				r, err := g.TransformResponse(ctx, hr)
				liveCheck(t, "decode generateContent image", err)
				result, err := in.TransformResponse(ctx, r)
				liveCheck(t, "encode native image result", err)
				if !strings.Contains(string(result.Body), `"type":"image"`) || len(result.Body) < 1024 {
					t.Fatal("native image result missing image")
				}
			})
			t.Run("image", func(t *testing.T) {
				model := os.Getenv("AXONHUB_INTERACTIONS_IMAGE_MODEL")
				if model == "" {
					model = "gemini-nano-banana-3"
				}
				r := call(t, &llm.Request{Model: model, RequestType: llm.RequestTypeImage, Image: &llm.ImageRequest{Prompt: "A single blue circle on white.", Size: "1K"}})
				if r.Image == nil || len(r.Image.Data) != 1 {
					t.Fatal("expected one generated image")
				}
				h, err := openai.NewImageGenerationInboundTransformer().TransformResponse(ctx, r)
				liveCheck(t, "encode OpenAI image", err)
				if !json.Valid(h.Body) {
					t.Fatal("invalid OpenAI image JSON")
				}
			})
			t.Run("video", func(t *testing.T) {
				duration := "3"
				r := call(t, &llm.Request{Model: "gemini-omni-1.2-flash", RequestType: llm.RequestTypeVideo, Video: &llm.VideoRequest{Duration: &duration, Resolution: "360p", Content: []llm.VideoContent{{Type: "text", Text: "A blue ball rolls slowly on a white table."}}}})
				for r.Video != nil && (r.Video.Status == "queued" || r.Video.Status == "running") {
					select {
					case <-ctx.Done():
						t.Fatal("video polling deadline exceeded")
					case <-time.After(3 * time.Second):
					}
					h, err := out.BuildGetVideoTaskRequest(ctx, r.Video.ID)
					liveCheck(t, "encode video poll", err)
					hr, err := client.Do(ctx, h)
					liveCheck(t, "video poll HTTP", err)
					r, err = out.ParseGetVideoTaskResponse(ctx, hr)
					liveCheck(t, "decode video poll", err)
				}
				if r.Video == nil || r.Video.Status != "succeeded" || r.Video.VideoURL == "" {
					t.Fatal("video did not produce completed media")
				}
				h, err := openai.NewVideoInboundTransformer().TransformResponse(ctx, r)
				liveCheck(t, "encode OpenAI video", err)
				if !json.Valid(h.Body) {
					t.Fatal("invalid OpenAI video JSON")
				}
			})
		})
	}
}

func liveDo(ctx context.Context, t *testing.T, client *httpclient.HttpClient, req *httpclient.Request) (*httpclient.Response, error) {
	t.Helper()
	for attempt := 0; ; attempt++ {
		response, err := client.Do(ctx, req)
		if attempt >= 3 || !httpclient.IsRateLimitErr(err) || req.RequestType != llm.RequestTypeImage.String() {
			return response, err
		}
		delay := (5 * time.Second) << attempt
		if httpclient.HasRetryAfterHeader(err) {
			delay, _ = httpclient.ParseRetryAfter(err)
		}
		t.Logf("image HTTP 429, retry %d after %s", attempt+1, delay)
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func liveCredential(t *testing.T, variable string) []byte {
	t.Helper()
	path := os.Getenv(variable)
	if path == "" {
		t.Fatalf("set %s", variable)
	}
	b, err := os.ReadFile(path)
	liveCheck(t, "read "+variable, err)
	return b
}

func liveCheck(t *testing.T, operation string, err error) {
	t.Helper()
	if err == nil {
		return
	}
	var h *httpclient.Error
	if errors.As(err, &h) {
		t.Fatalf("%s: HTTP %d (body redacted)", operation, h.StatusCode)
	}
	var mismatch *json.UnmarshalTypeError
	if errors.As(err, &mismatch) {
		t.Fatalf("%s: unexpected %s in %s.%s, expected %v", operation, mismatch.Value, mismatch.Struct, mismatch.Field, mismatch.Type)
	}
	t.Fatalf("%s failed (%T; details redacted)", operation, err)
}
