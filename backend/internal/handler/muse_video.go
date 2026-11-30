package handler

import (
	"context"
	"mime"
	"net/http"
	"strings"

	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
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
		if pending, err := h.gatewayService.LoadGrokVideoPendingBilling(c.Request.Context(), taskID, subject.UserID, apiKey.ID); err == nil && pending != nil {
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

// prepareMuseVideoCompletionBilling 在查询或下载首次观测到完成态时抢占一次性计费权。
// 计费单位（秒数、分辨率档、时长上限）已由 service 按创建时快照算好。
func prepareMuseVideoCompletionBilling(ctx context.Context, h *OpenAIGatewayHandler, reqLog *zap.Logger, key *service.APIKey, subject middleware.AuthSubject, taskID string, result *service.OpenAIForwardResult) *service.OpenAIForwardResult {
	if h == nil || h.gatewayService == nil || key == nil || result == nil || result.VideoCount <= 0 {
		return nil
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil
	}
	claimed, err := h.gatewayService.ClaimGrokVideoBilling(ctx, taskID, subject.UserID, key.ID)
	if err != nil {
		reqLog.Warn("muse_video.billing_claim_failed", zap.String("task_id", taskID), zap.Error(err))
		return nil
	}
	if !claimed {
		return nil
	}
	merged := *result
	merged.ResponseID = taskID
	merged.RequestID = service.StableGrokVideoBillingRequestID(taskID)
	merged.ImageCount = 0
	return &merged
}
