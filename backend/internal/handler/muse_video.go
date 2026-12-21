package handler

import (
	"mime"
	"net/http"
	"strings"

	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// MuseVideoCreate 处理 Muse 视频接入（OpenAI Videos 协议）的任务创建。
// 带 Idempotency-Key 的重复提交映射到同一任务 ID：任务已存在时直接返回其当前状态，
// 不再向上游重复建任务。
func (h *OpenAIGatewayHandler) MuseVideoCreate(c *gin.Context) {
	if ct := c.GetHeader("Content-Type"); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || mediaType != "application/json" {
			h.errorResponse(c, http.StatusUnsupportedMediaType, "invalid_request_error", "Videos API requires application/json")
			return
		}
	}
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	setActualUpstreamEndpoint(c, EndpointVideos)
	idemKey := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if err := service.ValidateMuseVideoIdempotencyKey(idemKey); err != nil {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	taskID := service.NewMuseVideoTaskID()
	if idemKey != "" {
		taskID = service.MuseVideoTaskIDForIdempotencyKey(subject.UserID, apiKey.ID, idemKey)
		if existing, err := h.gatewayService.LookupOwnedVideoTaskInGroup(c.Request.Context(), service.VideoTaskProviderMuseVideo, taskID, subject.UserID, apiKey.ID, apiKey.GroupID); err == nil && existing != nil {
			h.handleGrokMedia(c, service.MuseVideoEndpointStatus, taskID)
			return
		}
	}
	h.handleGrokMedia(c, service.MuseVideoEndpointCreate, taskID)
}

// MuseVideoStatus 查询 Muse 视频任务。
func (h *OpenAIGatewayHandler) MuseVideoStatus(c *gin.Context) {
	setActualUpstreamEndpoint(c, EndpointVideos)
	h.handleGrokMedia(c, service.MuseVideoEndpointStatus, c.Param("request_id"))
}

// MuseVideoContent 用任务绑定账号向上游拉取成片并流式转发。
func (h *OpenAIGatewayHandler) MuseVideoContent(c *gin.Context) {
	setActualUpstreamEndpoint(c, EndpointVideos)
	h.handleGrokMedia(c, service.MuseVideoEndpointContent, c.Param("request_id"))
}
