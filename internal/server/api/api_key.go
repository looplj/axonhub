package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/pkg/xtime"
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
	RequestCount int64                       `json:"request_count"`
	TotalTokens  int64                       `json:"total_tokens"`
	TotalCost    json.Number                 `json:"total_cost"`
	StartTime    *time.Time                  `json:"start_time,omitempty"`
	EndTime      *time.Time                  `json:"end_time,omitempty"`
	Bucket       string                      `json:"bucket,omitempty"`
	Buckets      []APIKeyUsageBucketResponse `json:"buckets,omitempty"`
}

type APIKeyUsageBucketResponse struct {
	StartTime    time.Time   `json:"start_time"`
	EndTime      time.Time   `json:"end_time"`
	RequestCount int64       `json:"request_count"`
	TotalTokens  int64       `json:"total_tokens"`
	TotalCost    json.Number `json:"total_cost"`
}

// Usage returns usage for the authenticated API key only. Callers can filter a
// range or request UTC buckets, but cannot select another key.
func (h *APIKeyHandlers) Usage(c *gin.Context) {
	c.Header("Cache-Control", "no-store")

	ctx := c.Request.Context()
	query, err := parseAPIKeyUsageQuery(c.Request.URL.Query(), xtime.UTCNow())
	if err != nil {
		JSONError(c, http.StatusBadRequest, err)
		return
	}

	if query.bucket != nil {
		series, err := h.QuotaService.CurrentAPIKeyUsageSeries(ctx, *query.window, *query.bucket)
		if err != nil {
			writeAPIKeyUsageError(c, err)
			return
		}

		response := newAPIKeyUsageResponse(series.Usage)
		response.StartTime = query.window.Start
		response.EndTime = query.window.End
		response.Bucket = string(*query.bucket)
		response.Buckets = make([]APIKeyUsageBucketResponse, 0, len(series.Buckets))
		for _, bucket := range series.Buckets {
			response.Buckets = append(response.Buckets, APIKeyUsageBucketResponse{
				StartTime:    bucket.Start,
				EndTime:      bucket.End,
				RequestCount: bucket.Usage.RequestCount,
				TotalTokens:  bucket.Usage.TotalTokens,
				TotalCost:    json.Number(bucket.Usage.TotalCost.String()),
			})
		}
		c.JSON(http.StatusOK, response)

		return
	}

	var usage biz.QuotaUsage
	if query.window == nil {
		usage, err = h.QuotaService.CurrentAPIKeyUsage(ctx)
	} else {
		usage, err = h.QuotaService.CurrentAPIKeyUsageInWindow(ctx, *query.window)
	}
	if err != nil {
		writeAPIKeyUsageError(c, err)
		return
	}

	c.JSON(http.StatusOK, newAPIKeyUsageResponse(usage))
}

func newAPIKeyUsageResponse(usage biz.QuotaUsage) APIKeyUsageResponse {
	return APIKeyUsageResponse{
		RequestCount: usage.RequestCount,
		TotalTokens:  usage.TotalTokens,
		TotalCost:    json.Number(usage.TotalCost.String()),
	}
}

func writeAPIKeyUsageError(c *gin.Context, err error) {
	if errors.Is(err, biz.ErrCurrentAPIKeyRequired) {
		JSONError(c, http.StatusUnauthorized, errors.New("API key authentication required"))
		return
	}
	if errors.Is(err, biz.ErrInvalidAPIKeyUsageRange) {
		JSONError(c, http.StatusBadRequest, err)
		return
	}

	log.Error(c.Request.Context(), "Failed to get API key usage", log.Cause(err))
	JSONError(c, http.StatusInternalServerError, errors.New("Failed to get API key usage"))
}
