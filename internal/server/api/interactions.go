// 职责: 提供 Gemini Interactions 无状态生成及持久化视频任务查询和删除接口。
// 关联文件:
//
//	internal/server/api/gemini.go
//	internal/server/biz/video.go
//	llm/transformer/interactions/inbound.go
//
// 注意事项: 仅视频任务支持查询和删除；会话状态不在此接口存储。
package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/ent"
	entprivacy "github.com/looplj/axonhub/internal/ent/privacy"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer/interactions"
)

type interactionVideoService interface {
	GetTaskByExternalID(context.Context, string) (*llm.Response, error)
	DeleteTaskByExternalID(context.Context, string) error
}

// Interactions uses the same orchestrator and task persistence as the video API.
func (handlers *GeminiHandlers) Interactions(c *gin.Context) {
	handlers.InteractionsHandlers.WithStreamWriter(WriteSSEStream).ChatCompletion(c)
}

func (handlers *GeminiHandlers) GetInteraction(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		writeInteractionError(c, http.StatusBadRequest, "invalid interaction id")
		return
	}
	response, err := handlers.VideoService.GetTaskByExternalID(c.Request.Context(), id)
	if err != nil {
		writeInteractionTaskError(c, err)
		return
	}
	if response == nil || response.Video == nil {
		writeInteractionError(c, http.StatusNotFound, "video interaction not found; stored conversations are not supported")
		return
	}
	response.APIFormat = llm.APIFormatGeminiInteractions
	httpResponse, err := interactions.NewInboundTransformer().TransformResponse(c.Request.Context(), response)
	if err != nil {
		writeInteractionTaskError(c, err)
		return
	}
	c.Data(httpResponse.StatusCode, "application/json", httpResponse.Body)
}

func (handlers *GeminiHandlers) DeleteInteraction(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		writeInteractionError(c, http.StatusBadRequest, "invalid interaction id")
		return
	}
	if err := handlers.VideoService.DeleteTaskByExternalID(c.Request.Context(), id); err != nil {
		writeInteractionTaskError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func writeInteractionTaskError(c *gin.Context, err error) {
	switch {
	case ent.IsNotFound(err):
		writeInteractionError(c, http.StatusNotFound, "video interaction not found; stored conversations are not supported")
	case errors.Is(err, entprivacy.Deny):
		writeInteractionError(c, http.StatusForbidden, "permission denied")
	default:
		_ = c.Error(err)
		writeInteractionError(c, http.StatusInternalServerError, "unable to process video interaction")
	}
}

func writeInteractionError(c *gin.Context, status int, message string) {
	c.JSON(status, gin.H{"error": gin.H{"code": status, "message": message, "status": http.StatusText(status)}})
}
