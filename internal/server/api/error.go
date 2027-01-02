package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

const (
	errTypeRequestTooLarge = "request_too_large"
	errCodeRequestTooLarge = "request_too_large"
)

func writeModelRequestReadError(c *gin.Context, inbound transformer.Inbound, err error) {
	ctx := c.Request.Context()

	if errors.Is(err, httpclient.ErrRequestBodyTooLarge) {
		_ = c.Error(err)
		log.Warn(ctx, "Rejected oversized model request body",
			log.String("path", c.Request.URL.Path),
			log.String("content_encoding", c.GetHeader("Content-Encoding")),
			log.Int64("content_length", c.Request.ContentLength),
			log.Cause(err),
		)

		err = &llm.ResponseError{
			StatusCode: http.StatusRequestEntityTooLarge,
			Cause:      err,
			Detail: llm.ErrorDetail{
				Message: err.Error(),
				Type:    errTypeRequestTooLarge,
				Code:    errCodeRequestTooLarge,
			},
		}
	}

	httpErr := inbound.TransformError(ctx, err)
	c.JSON(httpErr.StatusCode, json.RawMessage(httpErr.Body))
}

// JSONError returns a JSON error response and adds the error to gin context for access logging.
func JSONError(c *gin.Context, status int, err error) {
	_ = c.Error(err)
	if c.Writer.Written() {
		// Headers were already flushed (e.g. an SSE stream was committed and a
		// later error surfaced). Writing another status would trigger gin's
		// "superfluous response.WriteHeader" warning and emit garbage, so only
		// record the late error in logs.
		log.Warn(c.Request.Context(), "Skipping JSON error response, headers already written",
			log.Int("status", status),
			log.Cause(err),
		)
		return
	}
	c.JSON(status, objects.ErrorResponse{
		Error: objects.Error{
			Type:    http.StatusText(status),
			Message: err.Error(),
		},
	})
}
