// 职责: 通过真实 HTTP 处理器验证 Interactions 与 OpenAI 协议的端到端转换。
// 关联文件:
//
//	internal/server/api/interactions.go
//	internal/server/api/openai.go
//	internal/server/biz/video.go
//
// 注意事项: 视频轮询必须使用创建接口返回的外部任务 ID。
package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func geminiIntegrationHandlers(client *ent.Client, openai *OpenAIHandlers) *GeminiHandlers {
	o := openai.ChatCompletionHandlers.ChatCompletionOrchestrator
	return NewGeminiHandlers(GeminiHandlersParams{
		ChannelService: o.ChannelService, ModelService: openai.ModelService, VideoService: openai.VideoService,
		DefaultSelector: orchestrator.NewDefaultSelector(o.ChannelService, openai.ModelService, o.SystemService),
		RequestService:  o.RequestService, SystemService: o.SystemService, UsageLogService: o.UsageLogService,
		PromptService: biz.NewPromptService(biz.PromptServiceParams{Ent: client}), QuotaService: o.QuotaService,
		PromptProtectionRuleService: o.PromptProtecter.(*biz.PromptProtectionRuleService),
		HttpClient:                  httpclient.NewHttpClient(), LiveStreamRegistry: o.LiveStreamRegistry,
		ChannelLimiterManager: orchestrator.NewChannelLimiterManager(),
	})
}

func interactionsIntegrationRouter(t *testing.T, upstream string, nativeUpstream bool) *gin.Engine {
	t.Helper()
	client, openai, project := newResponsesIntegrationFixture(t, upstream, func(c *ent.ChannelCreate) {
		if nativeUpstream {
			c.SetType(channel.TypeOpenai).SetEndpoints([]objects.ChannelEndpoint{{APIFormat: llm.APIFormatOpenAIChatCompletion.String()}})
		} else {
			c.SetType(channel.TypeGemini).SetEndpoints([]objects.ChannelEndpoint{{APIFormat: llm.APIFormatGeminiInteractions.String()}})
			c.SetSettings(&objects.ChannelSettings{ModelProtocols: []objects.ModelProtocol{{Model: "synthetic-model", APIFormats: []string{llm.APIFormatGeminiInteractions.String()}}}})
		}
	})
	o := openai.ChatCompletionHandlers.ChatCompletionOrchestrator
	video := biz.NewVideoService(o.ChannelService, o.RequestService)
	openai.VideoService = video
	gemini := geminiIntegrationHandlers(client, openai)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		ctx := authz.WithTestBypass(ent.NewContext(c.Request.Context(), client))
		ctx = contexts.WithAPIKey(ctx, &ent.APIKey{ProjectID: project.ID})
		c.Request = c.Request.WithContext(contexts.WithProjectID(ctx, project.ID))
		c.Next()
	})
	router.POST("/v1/chat/completions", openai.ChatCompletion)
	router.POST("/v1/images/generations", openai.CreateImage)
	router.POST("/v1/videos", openai.CreateVideo)
	router.GET("/v1/videos/:id", openai.GetVideo)
	router.POST("/v1beta/interactions", gemini.Interactions)
	router.GET("/v1beta/interactions/:id", gemini.GetInteraction)
	return router
}

func interactionsIntegrationRequest(router *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	return recorder
}

func TestInteractionsIntegrationOpenAIToInteractions(t *testing.T) {
	for _, tc := range []struct{ name, path, request, response, field, want string }{
		{"chat", "/v1/chat/completions", `{"model":"synthetic-model","messages":[{"role":"user","content":"hello"}]}`, `{"id":"provider-chat","status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"answer"}]}]}`, "choices.0.message.content", "answer"},
		{"image", "/v1/images/generations", `{"model":"synthetic-model","prompt":"draw a cat"}`, `{"id":"provider-image","status":"completed","steps":[{"type":"model_output","content":[{"type":"image","data":"aGVsbG8=","mime_type":"image/png"}]}]}`, "data.0.b64_json", "aGVsbG8="},
		{"video", "/v1/videos", `{"model":"synthetic-model","prompt":"a running cat"}`, `{"id":"provider-video","status":"in_progress"}`, "status", "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := make(chan []byte, 4)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "synthetic-key", r.Header.Get("X-Goog-Api-Key"))
				require.Contains(t, r.URL.Path, "/interactions")
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				if r.Method == http.MethodPost {
					calls <- body
				}
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, `{"id":"provider-video","status":"completed","steps":[{"type":"model_output","content":[{"type":"video","uri":"https://example.test/video.mp4","mime_type":"video/mp4"}]}]}`)
					return
				}
				_, _ = io.WriteString(w, tc.response)
			}))
			t.Cleanup(upstream.Close)
			router := interactionsIntegrationRouter(t, upstream.URL, false)
			res := interactionsIntegrationRequest(router, http.MethodPost, tc.path, tc.request)
			require.Equal(t, http.StatusOK, res.Code, res.Body.String())
			require.Equal(t, tc.want, gjson.GetBytes(res.Body.Bytes(), tc.field).String(), res.Body.String())
			var sent map[string]any
			select {
			case body := <-calls:
				require.NoError(t, json.Unmarshal(body, &sent))
			default:
				t.Fatal("upstream was not called")
			}
			require.Equal(t, "synthetic-model", sent["model"])
			require.Equal(t, tc.name == "video", sent["store"])
			require.Equal(t, tc.name == "video", gjson.GetBytes(mustInteractionsJSON(t, sent), "background").Bool())
			if tc.name == "video" {
				id := gjson.GetBytes(res.Body.Bytes(), "id").String()
				require.NotEmpty(t, id)
				poll := interactionsIntegrationRequest(router, http.MethodGet, "/v1/videos/"+id, "")
				require.Equal(t, http.StatusOK, poll.Code, poll.Body.String())
				require.Equal(t, "completed", gjson.GetBytes(poll.Body.Bytes(), "status").String(), poll.Body.String())
			}
		})
	}
}

func mustInteractionsJSON(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	require.NoError(t, err)
	return body
}

func TestInteractionsIntegrationNativeToOpenAI(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer synthetic-key", r.Header.Get("Authorization"))
		require.Equal(t, "/v1/chat/completions", r.URL.Path)
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.Equal(t, "hello", gjson.GetBytes(body, "messages.0.content").String())
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chat-native","object":"chat.completion","model":"synthetic-model","choices":[{"index":0,"message":{"role":"assistant","content":"native answer"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(upstream.Close)
	router := interactionsIntegrationRouter(t, upstream.URL, true)
	res := interactionsIntegrationRequest(router, http.MethodPost, "/v1beta/interactions", `{"model":"synthetic-model","input":"hello","store":false}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Equal(t, "native answer", gjson.GetBytes(res.Body.Bytes(), "steps.0.content.0.text").String(), res.Body.String())
	for _, field := range []string{`"store":true`, `"background":true`, `"previous_interaction_id":"old"`} {
		res := interactionsIntegrationRequest(router, http.MethodPost, "/v1beta/interactions", `{"model":"synthetic-model","input":"hello",`+field+`}`)
		require.Equal(t, http.StatusBadRequest, res.Code, res.Body.String())
	}
}

func TestInteractionsIntegrationSSE(t *testing.T) {
	for _, native := range []bool{false, true} {
		name := "openai-client"
		if native {
			name = "interactions-client"
		}
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				require.True(t, gjson.GetBytes(body, "stream").Bool())
				w.Header().Set("Content-Type", "text/event-stream")
				if native {
					require.Equal(t, "Bearer synthetic-key", r.Header.Get("Authorization"))
					_, _ = io.WriteString(w, "data: {\"id\":\"stream-1\",\"object\":\"chat.completion.chunk\",\"model\":\"synthetic-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"stream answer\"}}]}\n\ndata: {\"id\":\"stream-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				} else {
					require.Equal(t, "synthetic-key", r.Header.Get("X-Goog-Api-Key"))
					_, _ = io.WriteString(w, "event: interaction.created\ndata: {\"event_type\":\"interaction.created\",\"interaction\":{\"id\":\"stream-1\",\"model\":\"synthetic-model\"}}\n\nevent: step.start\ndata: {\"event_type\":\"step.start\",\"index\":0,\"step\":{\"type\":\"model_output\",\"content\":[]}}\n\nevent: step.delta\ndata: {\"event_type\":\"step.delta\",\"index\":0,\"delta\":{\"type\":\"text\",\"text\":\"stream answer\"}}\n\nevent: interaction.completed\ndata: {\"event_type\":\"interaction.completed\",\"interaction\":{\"id\":\"stream-1\",\"status\":\"completed\"}}\n\n")
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
				}
			}))
			t.Cleanup(upstream.Close)
			router := interactionsIntegrationRouter(t, upstream.URL, native)
			path, body := "/v1/chat/completions", `{"model":"synthetic-model","messages":[{"role":"user","content":"hello"}],"stream":true}`
			terminal := "[DONE]"
			if native {
				path, body, terminal = "/v1beta/interactions", `{"model":"synthetic-model","input":"hello","stream":true}`, "interaction.completed"
			}
			res := interactionsIntegrationRequest(router, http.MethodPost, path, body)
			require.Equal(t, http.StatusOK, res.Code, res.Body.String())
			require.Contains(t, res.Header().Get("Content-Type"), "text/event-stream")
			require.Contains(t, res.Body.String(), "stream answer")
			require.Contains(t, res.Body.String(), terminal)
		})
	}
}

func TestInteractionsIntegrationNativeVideoPolling(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "synthetic-key", r.Header.Get("X-Goog-Api-Key"))
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			require.Equal(t, "/v1beta/interactions/provider-video", r.URL.Path)
			_, _ = io.WriteString(w, `{"id":"provider-video","status":"completed","steps":[{"type":"model_output","content":[{"type":"video","uri":"https://example.test/video.mp4","mime_type":"video/mp4"}]}]}`)
			return
		}
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.True(t, gjson.GetBytes(body, "store").Bool())
		require.True(t, gjson.GetBytes(body, "background").Bool())
		_, _ = io.WriteString(w, `{"id":"provider-video","status":"in_progress"}`)
	}))
	t.Cleanup(upstream.Close)
	router := interactionsIntegrationRouter(t, upstream.URL, false)
	res := interactionsIntegrationRequest(router, http.MethodPost, "/v1beta/interactions", `{"model":"synthetic-model","input":"animate a cat","response_format":{"type":"video"}}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	id := gjson.GetBytes(res.Body.Bytes(), "id").String()
	require.NotEmpty(t, id)
	poll := interactionsIntegrationRequest(router, http.MethodGet, "/v1beta/interactions/"+id, "")
	require.Equal(t, http.StatusOK, poll.Code, poll.Body.String())
	require.Equal(t, "completed", gjson.GetBytes(poll.Body.Bytes(), "status").String(), poll.Body.String())
	require.Equal(t, id, gjson.GetBytes(poll.Body.Bytes(), "id").String())
	require.Equal(t, "https://example.test/video.mp4", gjson.GetBytes(poll.Body.Bytes(), "steps.0.content.0.uri").String())
}

func TestInteractionsIntegrationNativeImage(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1beta/interactions", r.URL.Path)
		require.Equal(t, "synthetic-key", r.Header.Get("X-Goog-Api-Key"))
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.Equal(t, "image", gjson.GetBytes(body, "response_format.type").String())
		require.False(t, gjson.GetBytes(body, "store").Bool())
		require.False(t, gjson.GetBytes(body, "background").Bool())
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"provider-image","status":"completed","steps":[{"type":"model_output","content":[{"type":"image","data":"aGVsbG8=","mime_type":"image/png"}]}]}`)
	}))
	t.Cleanup(upstream.Close)
	router := interactionsIntegrationRouter(t, upstream.URL, false)
	res := interactionsIntegrationRequest(router, http.MethodPost, "/v1beta/interactions", `{"model":"synthetic-model","input":"draw a cat","response_format":{"type":"image"}}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Equal(t, "image", gjson.GetBytes(res.Body.Bytes(), "steps.0.content.0.type").String())
	require.Equal(t, "aGVsbG8=", gjson.GetBytes(res.Body.Bytes(), "steps.0.content.0.data").String())
}
