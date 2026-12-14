package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
)

type APIKeyHandlersParams struct {
	fx.In

	APIKeyService *biz.APIKeyService
	QuotaService  *biz.QuotaService
}

type APIKeyHandlers struct {
	APIKeyService *biz.APIKeyService
	QuotaService  *biz.QuotaService
}

func NewAPIKeyHandlers(params APIKeyHandlersParams) *APIKeyHandlers {
	return &APIKeyHandlers{
		APIKeyService: params.APIKeyService,
		QuotaService:  params.QuotaService,
	}
}

// APIKeyUsageResponse contains only aggregates for the authenticated key.
type APIKeyUsageResponse struct {
	RequestCount int64       `json:"request_count"`
	TotalTokens  int64       `json:"total_tokens"`
	TotalCost    json.Number `json:"total_cost"`
}

// Usage returns all-time usage for the authenticated API key only. Callers
// cannot select another key.
func (h *APIKeyHandlers) Usage(c *gin.Context) {
	c.Header("Cache-Control", "no-store")

	ctx := c.Request.Context()
	usage, err := h.QuotaService.CurrentAPIKeyUsage(ctx)
	if errors.Is(err, biz.ErrCurrentAPIKeyRequired) {
		JSONError(c, http.StatusUnauthorized, errors.New("API key authentication required"))
		return
	}
	if err != nil {
		log.Error(ctx, "Failed to get API key usage", log.Cause(err))
		JSONError(c, http.StatusInternalServerError, errors.New("Failed to get API key usage"))
		return
	}

	c.JSON(http.StatusOK, APIKeyUsageResponse{
		RequestCount: usage.RequestCount,
		TotalTokens:  usage.TotalTokens,
		TotalCost:    json.Number(usage.TotalCost.String()),
	})
}
