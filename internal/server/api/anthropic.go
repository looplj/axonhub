package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"

	entprivacy "github.com/looplj/axonhub/internal/ent/privacy"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/internal/server/plugin"
	"github.com/looplj/axonhub/internal/server/safeguards"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
)

type AnthropicHandlersParams struct {
	fx.In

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
	SSEKeepAliveConfig          SSEKeepAliveConfig
	SafeguardsConfig            safeguards.Config `optional:"true"`
}

type AnthropicHandlers struct {
	ChannelService         *biz.ChannelService
	ModelService           *biz.ModelService
	SystemService          *biz.SystemService
	ChatCompletionHandlers *ChatCompletionHandlers
}

func NewAnthropicHandlers(params AnthropicHandlersParams) *AnthropicHandlers {
	handlers := &AnthropicHandlers{
		ChatCompletionHandlers: &ChatCompletionHandlers{
			ChatCompletionOrchestrator: orchestrator.NewChatCompletionOrchestrator(
				params.ChannelService,
				params.DefaultSelector,
				params.RequestService,
				params.HttpClient,
				anthropic.NewInboundTransformer(),
				params.SystemService,
				params.UsageLogService,
				params.PromptService,
				params.QuotaService,
				params.PromptProtectionRuleService,
				params.LiveStreamRegistry,
				params.ChannelLimiterManager,
				params.ProviderQuotaStatusProvider,
				orchestratorPlugins(params.PluginManager)),
			sseKeepAlive:             params.SSEKeepAliveConfig,
			sseHeartbeatFormat:       sseHeartbeatAnthropic,
			safeguardsConfig:         params.SafeguardsConfig,
			safeguardsConfigProvider: params.SystemService.ClaudeCodeSafeguardsConfig,
			inputUsageCache:          newInputUsageCache(),
		},
		ChannelService: params.ChannelService,
		ModelService:   params.ModelService,
		SystemService:  params.SystemService,
	}
	handlers.ChatCompletionHandlers.StreamWriter = func(c *gin.Context, stream streams.Stream[*httpclient.StreamEvent]) {
		writeAnthropicSSEStream(c, stream, handlers.ChatCompletionHandlers.sseKeepAlive, handlers.ChatCompletionHandlers.sseHeartbeatFormat)
	}
	handlers.ChatCompletionHandlers.reviewer = newSafeguardsClassifier(handlers.ChatCompletionHandlers.ChatCompletionOrchestrator)
	return handlers
}

// writeAnthropicSSEStream renders mid-stream failures in the Anthropic event
// envelope instead of the generic OpenAI error event.
func writeAnthropicSSEStream(c *gin.Context, stream streams.Stream[*httpclient.StreamEvent], keepAlive SSEKeepAliveConfig, heartbeatFormat sseHeartbeatFormat) {
	writeEncodedSSEStream(c, stream, encodeAnthropicStreamError, keepAlive, heartbeatFormat)
}

func encodeAnthropicStreamError(ctx context.Context, err error) (*httpclient.StreamEvent, error) {
	httpErr := anthropic.NewInboundTransformer().TransformError(ctx, err)

	return &httpclient.StreamEvent{Type: "error", Data: httpErr.Body}, nil
}

func (handlers *AnthropicHandlers) CreateMessage(c *gin.Context) {
	handlers.ChatCompletionHandlers.ChatCompletion(c)
}

type AnthropicModel struct {
	ID          string    `json:"id"`
	Type        string    `json:"type"`
	DisplayName string    `json:"display_name"`
	CreatedAt   time.Time `json:"created"`
}

// ListModels returns all available models.
// It uses QueryAllChannelModels setting from system config to determine model source.
func (handlers *AnthropicHandlers) ListModels(c *gin.Context) {
	ctx := c.Request.Context()

	models, err := handlers.ModelService.ListEnabledModels(ctx)
	if err != nil {
		status := http.StatusInternalServerError
		detailType := "api_error"
		if errors.Is(err, entprivacy.Deny) {
			status = http.StatusForbidden
			detailType = "permission_error"
		}
		_ = c.Error(err)
		httpErr := anthropic.NewInboundTransformer().TransformError(ctx, &llm.ResponseError{
			StatusCode: status,
			Detail:     llm.ErrorDetail{Message: err.Error(), Type: detailType},
		})
		c.JSON(status, json.RawMessage(httpErr.Body))

		return
	}

	anthropicModels := make([]AnthropicModel, 0, len(models))
	for _, model := range models {
		anthropicModels = append(anthropicModels, AnthropicModel{
			ID:          model.ID,
			Type:        "model",
			DisplayName: model.DisplayName,
			CreatedAt:   model.CreatedAt,
		})
	}

	var firstID string
	if len(anthropicModels) > 0 {
		firstID = anthropicModels[0].ID
	}

	var lastID string
	if len(anthropicModels) > 0 {
		lastID = anthropicModels[len(anthropicModels)-1].ID
	}

	c.JSON(http.StatusOK, gin.H{
		"object":   "list",
		"data":     anthropicModels,
		"has_more": false,
		"first_id": firstID,
		"last_id":  lastID,
	})
}
