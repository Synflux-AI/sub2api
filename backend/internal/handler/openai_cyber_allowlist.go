package handler

import (
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *OpenAIGatewayHandler) cyberPolicyLogOnly(c *gin.Context, apiKey *service.APIKey) bool {
	if h == nil || c == nil || c.Request == nil || apiKey == nil {
		return false
	}
	ctx := c.Request.Context()
	return h.gatewayService.CyberPolicyLogOnly(ctx, apiKey) || h.contentModerationService.UpstreamLogOnly(ctx, apiKey.UserID)
}

// HTTP 和 WebSocket 均跳过仅留证用户的会话封禁。
func (h *OpenAIGatewayHandler) findBlockedCyberSessionForAPIKey(c *gin.Context, apiKey *service.APIKey, body []byte) string {
	if apiKey == nil || h.cyberPolicyLogOnly(c, apiKey) {
		return ""
	}
	return findBlockedCyberSessionKey(c.Request.Context(), h.gatewayService, apiKey.ID, c, body)
}
