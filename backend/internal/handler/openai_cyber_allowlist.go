package handler

import (
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func (h *OpenAIGatewayHandler) cyberPolicyLogOnly(c *gin.Context, apiKey *service.APIKey, model string) bool {
	if h == nil || c == nil || c.Request == nil || apiKey == nil {
		return false
	}
	ctx := c.Request.Context()
	return h.gatewayService.CyberPolicyLogOnly(ctx, apiKey) || h.contentModerationService.UpstreamLogOnly(ctx, apiKey.UserID, apiKey.GroupID, model)
}

// HTTP 和 WebSocket 均跳过仅留证用户的会话封禁。
func (h *OpenAIGatewayHandler) findBlockedCyberSessionForAPIKey(c *gin.Context, apiKey *service.APIKey, body []byte) *service.CyberSessionBlockHit {
	if apiKey == nil || h.cyberPolicyLogOnly(c, apiKey, gjson.GetBytes(body, "model").String()) {
		return nil
	}
	return findBlockedCyberSessionKey(c.Request.Context(), h.gatewayService, apiKey.ID, c, body)
}
