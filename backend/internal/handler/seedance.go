package handler

import (
	"context"
	"mime"
	"net/http"
	"time"

	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// SeedanceTasks exposes Ark's native asynchronous video task protocol.
func (h *OpenAIGatewayHandler) SeedanceTasks(c *gin.Context) {
	if c.Request.Method == http.MethodPost && c.GetHeader("Content-Type") != "" {
		mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
		if err != nil || mediaType != "application/json" {
			h.errorResponse(c, http.StatusUnsupportedMediaType, "invalid_request_error", "Seedance requires application/json")
			return
		}
	}
	key, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || key.Group == nil || (key.Group.Platform != service.PlatformVolcengine && key.Group.Platform != service.PlatformComposite) {
		h.errorResponse(c, http.StatusForbidden, "permission_error", "Seedance requires a volcengine or composite group")
		return
	}
	endpoint := service.SeedanceEndpointCreate
	setActualUpstreamEndpoint(c, EndpointSeedanceTasks)
	taskID := ""
	if c.Request.Method != http.MethodPost {
		taskID = service.SeedanceTaskKey(c.Param("task_id"))
		endpoint = service.SeedanceEndpointStatus
		if c.Request.Method == http.MethodDelete {
			endpoint = service.SeedanceEndpointDelete
		}
	}
	h.handleGrokMedia(c, endpoint, taskID)
}

// SeedanceTaskContent 用任务绑定账号确认任务成功后拉取成片并流式转发，客户端不接触上游地址。
func (h *OpenAIGatewayHandler) SeedanceTaskContent(c *gin.Context) {
	key, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || key.Group == nil || (key.Group.Platform != service.PlatformVolcengine && key.Group.Platform != service.PlatformComposite) {
		h.errorResponse(c, http.StatusForbidden, "permission_error", "Seedance requires a volcengine or composite group")
		return
	}
	setActualUpstreamEndpoint(c, EndpointSeedanceTasks)
	h.handleGrokMedia(c, service.SeedanceEndpointContent, service.SeedanceTaskKey(c.Param("task_id")))
}

// prepareSeedanceCompletionBilling 在查询或下载首次观测到成功态时抢占一次性计费权。
// 计费单位由 service 按创建时冻结的口径给出：按秒（VideoCount>0）或按 token
// （usage.completion_tokens）。状态查询与成片下载共用同一抢占键，只扣一次。
// 已成功但没有任何可计费单位（token 口径下上游未返回 usage）时也抢占一次并记录
// error，避免每次轮询重复告警。
func prepareSeedanceCompletionBilling(ctx context.Context, h *OpenAIGatewayHandler, reqLog *zap.Logger, c *gin.Context, key *service.APIKey, subject middleware.AuthSubject, taskID string, result *service.OpenAIForwardResult) *service.OpenAIForwardResult {
	if result == nil || !result.VideoTaskSucceeded {
		return nil
	}
	billable := result.VideoCount > 0 || result.Usage.OutputTokens > 0
	pending, err := h.gatewayService.LoadGrokVideoPendingBilling(ctx, taskID, subject.UserID, key.ID)
	if err != nil || pending == nil {
		return nil
	}
	claimed, err := h.gatewayService.ClaimGrokVideoBilling(ctx, taskID, subject.UserID, key.ID)
	if err != nil || !claimed {
		return nil
	}
	if !billable {
		if reqLog != nil {
			reqLog.Error("seedance.completion_usage_missing",
				zap.String("task_id", taskID),
				zap.String("model", pending.Model))
		}
		service.SetOpsUpstreamError(c, 0, "seedance task succeeded without usage; not billed (configure per-second video pricing)", "")
		return nil
	}
	merged := *result
	merged.Model = pending.Model
	merged.BillingModel = firstNonEmptyString(pending.BillingModel, pending.Model)
	merged.UpstreamModel = firstNonEmptyString(pending.UpstreamModel, result.UpstreamModel)
	merged.RequestID = service.StableVideoBillingRequestID(taskID)
	merged.ResponseID = taskID
	merged.Duration = service.GrokVideoE2EDuration(pending.CreatedAt, time.Now())
	return &merged
}
