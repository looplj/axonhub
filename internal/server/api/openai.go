package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/model"
	entprivacy "github.com/looplj/axonhub/internal/ent/privacy"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/internal/server/plugin"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/decisions"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

type OpenAIHandlersParams struct {
	fx.In

	VideoService                *biz.VideoService
	ChannelService              *biz.ChannelService
	ModelService                *biz.ModelService
	DefaultSelector             *orchestrator.DefaultSelector
	RequestService              *biz.RequestService
	SystemService               *biz.SystemService
	UsageLogService             *biz.UsageLogService
	PromptService               *biz.PromptService
	PromptProtectionRuleService *biz.PromptProtectionRuleService
	QuotaService                *biz.QuotaService
	HttpClient                  *httpclient.HttpClient
	LiveStreamRegistry          *biz.LiveStreamRegistry
	ChannelLimiterManager       *orchestrator.ChannelLimiterManager
	ProviderQuotaStatusProvider orchestrator.ProviderQuotaStatusProvider
	PluginManager               *plugin.Manager
	Client                      *ent.Client
	SSEKeepAliveConfig          SSEKeepAliveConfig
}

type OpenAIHandlers struct {
	ChannelService             *biz.ChannelService
	ModelService               *biz.ModelService
	SystemService              *biz.SystemService
	VideoService               *biz.VideoService
	ChatCompletionHandlers     *ChatCompletionHandlers
	CompletionHandlers         *ChatCompletionHandlers
	ResponseCompletionHandlers *ChatCompletionHandlers
	CompactHandlers            *ChatCompletionHandlers
	EmbeddingHandlers          *ChatCompletionHandlers
	ModerationHandlers         *ChatCompletionHandlers
	AlphaSearchHandlers        *ChatCompletionHandlers
	DecisionsHandlers          *ChatCompletionHandlers
	ImageGenerationHandlers    *ChatCompletionHandlers
	ImageEditHandlers          *ChatCompletionHandlers
	ImageVariationHandlers     *ChatCompletionHandlers
	VideoHandlers              *ChatCompletionHandlers
	VideoInboundTransformer    *openai.VideoInboundTransformer
	SpeechHandlers             *ChatCompletionHandlers
	TranscriptionHandlers      *ChatCompletionHandlers
	TranslationHandlers        *ChatCompletionHandlers
	SpeechInboundTransformer   *openai.AudioInboundTransformer
	EntClient                  *ent.Client
}

type speechRouteRequestBody struct {
	StreamFormat string `json:"stream_format"`
}

func NewOpenAIHandlers(params OpenAIHandlersParams) *OpenAIHandlers {
	videoInbound := openai.NewVideoInboundTransformer()
	speechInbound := openai.NewSpeechInboundTransformer()

	handlers := &OpenAIHandlers{
		ChatCompletionHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				openai.NewInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		CompletionHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				openai.NewCompletionInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		ResponseCompletionHandlers: &ChatCompletionHandlers{
			streamAdapterFactory: newResponsesStreamAdapter,
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				responses.NewInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		CompactHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				responses.NewCompactInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		EmbeddingHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				openai.NewEmbeddingInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		ModerationHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				openai.NewModerationInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		AlphaSearchHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				openai.NewAlphaSearchInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		DecisionsHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				decisions.NewInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		ImageGenerationHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				openai.NewImageGenerationInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		ImageEditHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				openai.NewImageEditInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		ImageVariationHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				openai.NewImageVariationInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		VideoHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				videoInbound,
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		VideoInboundTransformer: videoInbound,
		VideoService:            params.VideoService,
		EntClient:               params.Client,
		ChannelService:          params.ChannelService,
		ModelService:            params.ModelService,
		SystemService:           params.SystemService,
		SpeechHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				speechInbound,
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		SpeechInboundTransformer: speechInbound,
		TranscriptionHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				openai.NewTranscriptionInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
		TranslationHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				openai.NewTranslationInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
		},
	}

	for _, handler := range []*ChatCompletionHandlers{
		handlers.ChatCompletionHandlers,
		handlers.CompletionHandlers,
		handlers.ResponseCompletionHandlers,
		handlers.CompactHandlers,
		handlers.SpeechHandlers,
		handlers.TranscriptionHandlers,
		handlers.TranslationHandlers,
	} {
		handler.sseKeepAlive = params.SSEKeepAliveConfig
		handler.sseHeartbeatFormat = sseHeartbeatOpenAI
	}

	return handlers
}

func (handlers *OpenAIHandlers) ChatCompletion(c *gin.Context) {
	handlers.ChatCompletionHandlers.ChatCompletion(c)
}

func (handlers *OpenAIHandlers) Completion(c *gin.Context) {
	handlers.CompletionHandlers.ChatCompletion(c)
}

func (handlers *OpenAIHandlers) CreateResponse(c *gin.Context) {
	c.Request = c.Request.WithContext(shared.WithResponsesAPI(c.Request.Context()))
	handlers.ResponseCompletionHandlers.ChatCompletion(c)
}

func (handlers *OpenAIHandlers) CreateResponseWebSocket(streamTimeout time.Duration) gin.HandlerFunc {
	orch := handlers.ResponseCompletionHandlers.ChatCompletionOrchestrator
	return func(c *gin.Context) {
		serveResponsesWebSocket(
			c,
			streamTimeout,
			orch.Process,
			func(ctx context.Context, err error) *httpclient.Error {
				return transformOrchestratorError(ctx, err, orch)
			},
		)
	}
}

func (handlers *OpenAIHandlers) CompactResponse(c *gin.Context) {
	handlers.CompactHandlers.ChatCompletion(c)
}

func (handlers *OpenAIHandlers) CreateEmbedding(c *gin.Context) {
	handlers.EmbeddingHandlers.ChatCompletion(c)
}

// CreateModeration handles POST /v1/moderations.
func (handlers *OpenAIHandlers) CreateModeration(c *gin.Context) {
	handlers.ModerationHandlers.ChatCompletion(c)
}

// CreateAlphaSearch handles POST /v1/alpha/search.
func (handlers *OpenAIHandlers) CreateAlphaSearch(c *gin.Context) {
	handlers.AlphaSearchHandlers.ChatCompletion(c)
}

func (handlers *OpenAIHandlers) CreateDecisions(c *gin.Context) {
	handlers.DecisionsHandlers.ChatCompletion(c)
}

// CreateSpeech handles POST /v1/audio/speech (text-to-speech). The response is binary audio.
func (handlers *OpenAIHandlers) CreateSpeech(c *gin.Context) {
	ctx := c.Request.Context()

	genericReq, err := httpclient.ReadHTTPRequest(c.Request)
	if err != nil {
		httpErr := handlers.SpeechHandlers.ChatCompletionOrchestrator.Inbound.TransformError(ctx, err)
		c.JSON(httpErr.StatusCode, json.RawMessage(httpErr.Body))
		return
	}

	useBinaryStream, err := shouldUseBinarySpeechStream(genericReq)
	if err != nil {
		httpErr := handlers.SpeechHandlers.ChatCompletionOrchestrator.Inbound.TransformError(ctx, err)
		c.JSON(httpErr.StatusCode, json.RawMessage(httpErr.Body))
		return
	}

	if !useBinaryStream {
		handlers.SpeechHandlers.ChatCompletionWithRequest(c, genericReq)
		return
	}

	handlers.SpeechHandlers.WithStreamWriter(WriteBinaryStream).ChatCompletionWithRequest(c, genericReq)
}

func shouldUseBinarySpeechStream(genericReq *httpclient.Request) (bool, error) {
	if genericReq == nil {
		return false, fmt.Errorf("%w: http request is nil", transformer.ErrInvalidRequest)
	}

	if len(genericReq.Body) == 0 {
		return false, fmt.Errorf("%w: request body is empty", transformer.ErrInvalidRequest)
	}

	contentType := strings.ToLower(genericReq.Headers.Get("Content-Type"))
	if contentType != "" && !strings.Contains(contentType, "application/json") {
		return false, nil
	}

	var body speechRouteRequestBody
	if err := json.Unmarshal(genericReq.Body, &body); err != nil {
		return false, fmt.Errorf("%w: failed to decode speech request: %w", transformer.ErrInvalidRequest, err)
	}

	streamFormat := strings.ToLower(strings.TrimSpace(body.StreamFormat))

	return streamFormat != "" && streamFormat != "sse", nil
}

// CreateTranscription handles POST /v1/audio/transcriptions (speech-to-text).
func (handlers *OpenAIHandlers) CreateTranscription(c *gin.Context) {
	handlers.TranscriptionHandlers.ChatCompletion(c)
}

// CreateTranslation handles POST /v1/audio/translations (speech-to-text translation).
func (handlers *OpenAIHandlers) CreateTranslation(c *gin.Context) {
	handlers.TranslationHandlers.ChatCompletion(c)
}

func (handlers *OpenAIHandlers) CreateImage(c *gin.Context) {
	handlers.ImageGenerationHandlers.ChatCompletion(c)
}

func (handlers *OpenAIHandlers) CreateImageEdit(c *gin.Context) {
	handlers.ImageEditHandlers.ChatCompletion(c)
}

func (handlers *OpenAIHandlers) CreateImageVariation(c *gin.Context) {
	handlers.ImageVariationHandlers.ChatCompletion(c)
}

func (handlers *OpenAIHandlers) CreateVideo(c *gin.Context) {
	cancel := middleware.SelectLLMTimeout(c, false)
	defer cancel()
	ctx := c.Request.Context()

	genericReq, err := httpclient.ReadHTTPRequest(c.Request)
	if err != nil {
		httpErr := handlers.VideoHandlers.ChatCompletionOrchestrator.Inbound.TransformError(ctx, err)
		c.JSON(httpErr.StatusCode, json.RawMessage(httpErr.Body))
		return
	}

	if len(genericReq.Body) == 0 {
		JSONError(c, http.StatusBadRequest, errors.New("Request body is empty"))
		return
	}

	result, err := handlers.VideoHandlers.ChatCompletionOrchestrator.Process(ctx, genericReq)
	if err != nil {
		log.Error(ctx, "Error processing openai video create", log.Cause(err))

		httpErr := transformOrchestratorError(ctx, err, handlers.VideoHandlers.ChatCompletionOrchestrator)
		c.JSON(httpErr.StatusCode, json.RawMessage(httpErr.Body))
		return
	}

	if result.ChatCompletion == nil {
		JSONError(c, http.StatusInternalServerError, biz.ErrInternal)
		return
	}

	resp := result.ChatCompletion
	contentType := "application/json"
	if ct := resp.Headers.Get("Content-Type"); ct != "" {
		contentType = ct
	}
	c.Data(resp.StatusCode, contentType, resp.Body)
}

func (handlers *OpenAIHandlers) GetVideo(c *gin.Context) {
	ctx := c.Request.Context()

	externalID := c.Param("id")
	if externalID == "" {
		JSONError(c, http.StatusBadRequest, errors.New("invalid id"))
		return
	}

	resp, err := handlers.VideoService.GetTaskByExternalID(ctx, externalID)
	if err != nil {
		JSONError(c, http.StatusInternalServerError, err)
		return
	}

	resp.Object = "video"
	resp.APIFormat = llm.APIFormatOpenAIVideo
	resp.Choices = []llm.Choice{}

	httpResp, err := handlers.VideoInboundTransformer.TransformResponse(ctx, resp)
	if err != nil {
		JSONError(c, http.StatusInternalServerError, err)
		return
	}

	contentType := "application/json"
	if ct := httpResp.Headers.Get("Content-Type"); ct != "" {
		contentType = ct
	}
	c.Data(httpResp.StatusCode, contentType, httpResp.Body)
}

var videoContentResponseHeaders = []string{
	"Content-Type",
	"Content-Length",
	"Content-Disposition",
	"Accept-Ranges",
	"Content-Range",
	"ETag",
	"Last-Modified",
	"Cache-Control",
}

var videoContentErrorHeaders = []string{
	"Accept-Ranges",
	"Content-Range",
	"Retry-After",
	"Cache-Control",
}

func (handlers *OpenAIHandlers) GetVideoContent(c *gin.Context) {
	ctx := c.Request.Context()

	externalID := c.Param("id")
	if externalID == "" {
		JSONError(c, http.StatusBadRequest, errors.New("invalid id"))
		return
	}

	resp, err := handlers.VideoService.GetContentByExternalID(ctx, externalID, biz.VideoContentOptions{
		Method:  c.Request.Method,
		Variant: c.Query("variant"),
		Headers: c.Request.Header,
	})
	if err != nil {
		switch {
		case ent.IsNotFound(err):
			JSONError(c, http.StatusNotFound, errors.New("video not found"))
		case errors.Is(err, biz.ErrVideoContentUnsupported):
			JSONError(c, http.StatusNotImplemented, err)
		default:
			if httpErr, ok := errors.AsType[*httpclient.Error](err); ok && httpErr.StatusCode >= http.StatusBadRequest {
				dstHeader := c.Writer.Header()
				for _, key := range videoContentErrorHeaders {
					if val := httpErr.Headers.Get(key); val != "" {
						dstHeader.Set(key, val)
					}
				}
				if len(httpErr.Body) > 0 && json.Valid(httpErr.Body) {
					contentType := "application/json"
					if ct := httpErr.Headers.Get("Content-Type"); ct != "" {
						contentType = ct
					}
					c.Data(httpErr.StatusCode, contentType, httpErr.Body)
					return
				}
				JSONError(c, httpErr.StatusCode, httpErr)
				return
			}
			JSONError(c, http.StatusInternalServerError, err)
		}
		return
	}

	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			log.Warn(ctx, "Failed to close video content response body", log.Cause(closeErr))
		}
	}()

	dstHeader := c.Writer.Header()
	for _, key := range videoContentResponseHeaders {
		if val := resp.Header.Get(key); val != "" {
			dstHeader.Set(key, val)
		}
	}

	if dstHeader.Get("Content-Type") == "" {
		dstHeader.Set("Content-Type", "application/octet-stream")
	}

	c.Status(resp.StatusCode)
	if c.Request.Method == http.MethodHead {
		c.Writer.WriteHeaderNow()
		return
	}

	if _, err := io.Copy(c.Writer, resp.Body); err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Warn(ctx, "Failed to stream video content response", log.Cause(err))
		}
		panic(http.ErrAbortHandler)
	}
}

func (handlers *OpenAIHandlers) DeleteVideo(c *gin.Context) {
	ctx := c.Request.Context()

	externalID := c.Param("id")
	if externalID == "" {
		JSONError(c, http.StatusBadRequest, errors.New("invalid id"))
		return
	}

	if err := handlers.VideoService.DeleteTaskByExternalID(ctx, externalID); err != nil {
		JSONError(c, http.StatusInternalServerError, err)
		return
	}

	c.Status(http.StatusNoContent)
}

type Modalities struct {
	Input  []string `json:"input"`
	Output []string `json:"output"`
}

type Capabilities struct {
	Vision    bool `json:"vision"`
	ToolCall  bool `json:"tool_call"`
	Reasoning bool `json:"reasoning"`
}

type Pricing struct {
	Input      *float64 `json:"input,omitempty"`
	Output     *float64 `json:"output,omitempty"`
	CacheRead  *float64 `json:"cache_read,omitempty"`
	CacheWrite *float64 `json:"cache_write,omitempty"`
	Unit       string   `json:"unit"`
	Currency   string   `json:"currency"`
}

type OpenAIModel struct {
	ID              string        `json:"id"`
	Object          string        `json:"object"`
	Created         int64         `json:"created"`
	OwnedBy         string        `json:"owned_by"`
	Name            string        `json:"name,omitempty"`
	Description     string        `json:"description,omitempty"`
	ContextLength   int           `json:"context_length,omitempty"`
	MaxOutputTokens int           `json:"max_output_tokens,omitempty"`
	Modalities      *Modalities   `json:"modalities,omitempty"`
	Capabilities    *Capabilities `json:"capabilities,omitempty"`
	Pricing         *Pricing      `json:"pricing,omitempty"`
	Icon            string        `json:"icon,omitempty"`
	Type            string        `json:"type,omitempty"`
}

const (
	openAIModelObjectType         = "model"
	openAIErrorCodeInternalServer = "internal_server_error"
	openAIErrorCodeModelNotFound  = "model_not_found"
	openAIErrorTypeServer         = "server_error"
	openAIErrorTypeInvalidRequest = "invalid_request_error"
	openAIErrorParamModel         = "model"
)

func parseOpenAIModelInclude(includeParam string, defaultIncludeAll bool) (map[string]bool, bool) {
	var (
		include      map[string]bool
		needFullData bool
	)

	if includeParam == "" {
		return nil, defaultIncludeAll
	}

	if includeParam == "all" {
		return nil, true
	}

	fields := strings.Split(includeParam, ",")
	include = make(map[string]bool)
	for _, field := range fields {
		field = strings.TrimSpace(field)
		if field != "" {
			include[field] = true
		}
	}

	extendedFields := []string{"name", "description", "context_length", "max_output_tokens", "modalities", "capabilities", "pricing", "icon", "type"}
	for _, field := range extendedFields {
		if include[field] {
			needFullData = true
			break
		}
	}

	return include, needFullData
}

func convertModelFacadeToOpenAIModel(m biz.ModelFacade) OpenAIModel {
	return OpenAIModel{
		ID:      m.ID,
		Object:  openAIModelObjectType,
		Created: m.Created,
		OwnedBy: m.OwnedBy,
	}
}

// convertModelToOpenAIExtended transforms an ent.Model to OpenAIModel with extended metadata fields.
// It safely handles nil ModelCard, Cost, and Limit fields.
// The include set specifies which optional fields to populate. If nil or empty, all fields are populated.
// Supported field names: name, description, context_length, max_output_tokens, modalities, capabilities, pricing, icon, type.
func convertModelToOpenAIExtended(m *ent.Model, include map[string]bool) OpenAIModel {
	result := OpenAIModel{
		ID:      m.ModelID,
		Object:  openAIModelObjectType,
		Created: m.CreatedAt.Unix(),
		OwnedBy: m.Developer,
	}

	// Helper function to check if a field should be included
	shouldInclude := func(field string) bool {
		if include == nil {
			return true // all fields included
		}
		return include[field]
	}

	// Always include basic fields (ID, Object, Created, OwnedBy) - they're set above

	// Optional fields
	if shouldInclude("name") {
		result.Name = m.Name
	}
	if shouldInclude("icon") {
		result.Icon = m.Icon
	}
	if shouldInclude("type") {
		result.Type = string(m.Type)
	}
	if shouldInclude("description") {
		if m.Remark != nil {
			result.Description = *m.Remark
		}
	}

	if m.ModelCard != nil {
		// Modalities, Capabilities, ContextLength, MaxOutputTokens, Pricing come from ModelCard
		if shouldInclude("modalities") {
			input := m.ModelCard.Modalities.Input
			if input == nil {
				input = []string{}
			}
			output := m.ModelCard.Modalities.Output
			if output == nil {
				output = []string{}
			}
			result.Modalities = &Modalities{
				Input:  input,
				Output: output,
			}
		}
		if shouldInclude("capabilities") {
			caps := Capabilities{
				Vision:    m.ModelCard.Vision,
				ToolCall:  m.ModelCard.ToolCall,
				Reasoning: m.ModelCard.Reasoning.Supported,
			}
			result.Capabilities = &caps
		}
		if shouldInclude("context_length") {
			result.ContextLength = m.ModelCard.Limit.Context
		}
		if shouldInclude("max_output_tokens") {
			result.MaxOutputTokens = m.ModelCard.Limit.Output
		}
		if shouldInclude("pricing") {
			pricing := Pricing{
				Input:      m.ModelCard.ReferencePrice("input"),
				Output:     m.ModelCard.ReferencePrice("output"),
				CacheRead:  m.ModelCard.ReferencePrice("cacheRead"),
				CacheWrite: m.ModelCard.ReferencePrice("cacheWrite"),
				Unit:       "per_1m_tokens",
				Currency:   "USD",
			}
			result.Pricing = &pricing
		}
	}
	return result
}

func (handlers *OpenAIHandlers) writeOpenAIInternalError(c *gin.Context, requestID string, err error) {
	_ = c.Error(err)

	c.JSON(http.StatusInternalServerError, openai.OpenAIError{
		StatusCode: http.StatusInternalServerError,
		Detail: llm.ErrorDetail{
			Code:      openAIErrorCodeInternalServer,
			Message:   err.Error(),
			Type:      openAIErrorTypeServer,
			RequestID: requestID,
		},
	})
}

func (handlers *OpenAIHandlers) writeOpenAIPermissionDeniedError(c *gin.Context, requestID string, err error) {
	_ = c.Error(err)

	c.JSON(http.StatusForbidden, openai.OpenAIError{
		StatusCode: http.StatusForbidden,
		Detail: llm.ErrorDetail{
			Code:      "permission_denied",
			Message:   "insufficient permissions to access this resource",
			Type:      "authentication_error",
			RequestID: requestID,
		},
	})
}

func (handlers *OpenAIHandlers) writeOpenAIModelNotFoundError(c *gin.Context, requestID, modelID string) {
	message := "The model does not exist or you do not have access to it."
	if modelID != "" {
		message = fmt.Sprintf("The model `%s` does not exist or you do not have access to it.", modelID)
	}

	c.JSON(http.StatusNotFound, openai.OpenAIError{
		StatusCode: http.StatusNotFound,
		Detail: llm.ErrorDetail{
			Code:      openAIErrorCodeModelNotFound,
			Message:   message,
			Type:      openAIErrorTypeInvalidRequest,
			Param:     openAIErrorParamModel,
			RequestID: requestID,
		},
	})
}

// RetrieveModel returns a single available model.
// This endpoint is compatible with OpenAI's /v1/models/{model} API.
func (handlers *OpenAIHandlers) RetrieveModel(c *gin.Context) {
	ctx := c.Request.Context()

	requestID, _ := contexts.GetRequestID(ctx)
	modelID := strings.TrimPrefix(c.Param("model"), "/")
	if modelID == "" {
		handlers.writeOpenAIModelNotFoundError(c, requestID, "")
		return
	}

	include, needFullData := parseOpenAIModelInclude(c.Query("include"), false)

	models, err := handlers.ModelService.ListEnabledModels(ctx)
	if err != nil {
		if errors.Is(err, entprivacy.Deny) {
			handlers.writeOpenAIPermissionDeniedError(c, requestID, err)
		} else {
			handlers.writeOpenAIInternalError(c, requestID, err)
		}
		return
	}

	visibleModel, found := lo.Find(models, func(m biz.ModelFacade) bool {
		return m.ID == modelID
	})
	if !found {
		handlers.writeOpenAIModelNotFoundError(c, requestID, modelID)
		return
	}

	if !needFullData {
		c.JSON(http.StatusOK, convertModelFacadeToOpenAIModel(visibleModel))
		return
	}

	configuredModel, err := handlers.EntClient.Model.Query().
		Where(
			model.ModelID(modelID),
			model.StatusEQ(model.StatusEnabled),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			c.JSON(http.StatusOK, convertModelFacadeToOpenAIModel(visibleModel))
			return
		}

		handlers.writeOpenAIInternalError(c, requestID, err)
		return
	}

	c.JSON(http.StatusOK, convertModelToOpenAIExtended(configuredModel, include))
}

// ListModels returns all available models.
// This endpoint is compatible with OpenAI's /v1/models API.
// It uses QueryAllChannelModels setting from system config to determine model source.
func (handlers *OpenAIHandlers) ListModels(c *gin.Context) {
	ctx := c.Request.Context()

	requestID, _ := contexts.GetRequestID(ctx)

	include, needFullData := parseOpenAIModelInclude(c.Query("include"), handlers.SystemService.ModelSettingsOrDefault(ctx).DefaultModelAPIIncludeAll)

	var openaiModels []OpenAIModel

	visibleModels, err := handlers.ModelService.ListEnabledModels(ctx)
	if err != nil {
		if errors.Is(err, entprivacy.Deny) {
			handlers.writeOpenAIPermissionDeniedError(c, requestID, err)
		} else {
			handlers.writeOpenAIInternalError(c, requestID, err)
		}
		return
	}

	if len(visibleModels) == 0 {
		c.JSON(http.StatusOK, gin.H{
			"object": "list",
			"data":   []OpenAIModel{},
		})

		return
	}

	if !needFullData {
		openaiModels = lo.Map(visibleModels, func(m biz.ModelFacade, _ int) OpenAIModel {
			return convertModelFacadeToOpenAIModel(m)
		})
	} else {
		visibleIDs := lo.Map(visibleModels, func(m biz.ModelFacade, _ int) string {
			return m.ID
		})

		dbModels, err := handlers.EntClient.Model.Query().
			Where(
				model.StatusEQ(model.StatusEnabled),
				model.ModelIDIn(visibleIDs...),
			).
			All(ctx)
		if err != nil {
			handlers.writeOpenAIInternalError(c, requestID, err)
			return
		}

		dbModelMap := make(map[string]*ent.Model, len(dbModels))
		for _, m := range dbModels {
			dbModelMap[m.ModelID] = m
		}

		openaiModels = lo.Map(visibleModels, func(m biz.ModelFacade, _ int) OpenAIModel {
			if dbModel, ok := dbModelMap[m.ID]; ok {
				return convertModelToOpenAIExtended(dbModel, include)
			}

			return convertModelFacadeToOpenAIModel(m)
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"object": "list",
		"data":   openaiModels,
	})
}
