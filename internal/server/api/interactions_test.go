// 职责: 验证 Interactions 视频任务端点的服务调用、响应和错误边界。
// 关联文件:
//
//	internal/server/api/interactions.go
//	internal/server/api/gemini.go
package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	entprivacy "github.com/looplj/axonhub/internal/ent/privacy"
	"github.com/looplj/axonhub/llm"
)

type interactionVideoStub struct {
	response *llm.Response
	err      error
	gotID    string
	deleted  bool
}

func (s *interactionVideoStub) GetTaskByExternalID(_ context.Context, id string) (*llm.Response, error) {
	s.gotID = id
	return s.response, s.err
}

func (s *interactionVideoStub) DeleteTaskByExternalID(_ context.Context, id string) error {
	s.gotID = id
	s.deleted = true
	return s.err
}

func TestInteractionVideoTaskErrors(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		for _, tc := range []struct {
			name   string
			err    error
			status int
		}{
			{"missing", &ent.NotFoundError{}, http.StatusNotFound},
			{"forbidden", entprivacy.Deny, http.StatusForbidden},
			{"upstream failure", errors.New("secret provider credential"), http.StatusInternalServerError},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				service := &interactionVideoStub{err: tc.err}
				handlers := &GeminiHandlers{VideoService: service}
				router := gin.New()
				router.GET("/interactions/:id", handlers.GetInteraction)
				router.DELETE("/interactions/:id", handlers.DeleteInteraction)
				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequest(method, "/interactions/provider-task", nil))
				require.Equal(t, tc.status, w.Code)
				require.Equal(t, "provider-task", service.gotID)
				require.NotContains(t, w.Body.String(), "secret provider credential")
				var body map[string]any
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
				require.Contains(t, body, "error")
			})
		}
	}
}

func TestDeleteInteractionVideoTask(t *testing.T) {
	service := &interactionVideoStub{}
	handlers := &GeminiHandlers{VideoService: service}
	router := gin.New()
	router.DELETE("/interactions/:id", handlers.DeleteInteraction)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/interactions/provider-task", nil))
	require.Equal(t, http.StatusNoContent, w.Code)
	require.Empty(t, w.Body.String())
	require.True(t, service.deleted)
	require.Equal(t, "provider-task", service.gotID)
}

func TestGetInteractionRejectsNonVideoResponse(t *testing.T) {
	service := &interactionVideoStub{response: &llm.Response{ID: "chat-id"}}
	handlers := &GeminiHandlers{VideoService: service}
	router := gin.New()
	router.GET("/interactions/:id", handlers.GetInteraction)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/interactions/chat-id", nil))
	require.Equal(t, http.StatusNotFound, w.Code)
	require.Contains(t, w.Body.String(), "stored conversations are not supported")
}

func TestGetInteractionVideoTask(t *testing.T) {
	service := &interactionVideoStub{response: &llm.Response{
		ID:    "provider-task",
		Video: &llm.VideoResponse{ID: "provider-task", Status: "succeeded", VideoURL: "https://example.com/video.mp4"},
	}}
	handlers := &GeminiHandlers{VideoService: service}
	router := gin.New()
	router.GET("/interactions/:id", handlers.GetInteraction)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/interactions/provider-task", nil))
	require.Equal(t, http.StatusOK, w.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, "provider-task", body["id"])
	require.Equal(t, "completed", body["status"])
	require.Contains(t, w.Body.String(), "https://example.com/video.mp4")
}
