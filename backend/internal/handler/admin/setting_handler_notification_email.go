package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

func (h *SettingHandler) GetNotificationEmailLimit(c *gin.Context) {
	limit, err := h.settingService.GetNotificationEmailLimit(c.Request.Context())
	if response.ErrorFrom(c, err) {
		return
	}
	response.Success(c, gin.H{"limit": limit})
}

func (h *SettingHandler) UpdateNotificationEmailLimit(c *gin.Context) {
	var request struct {
		Limit *int `json:"limit"`
	}
	if err := c.ShouldBindJSON(&request); err != nil || request.Limit == nil {
		response.BadRequest(c, "integer limit required")
		return
	}
	if response.ErrorFrom(c, h.settingService.SetNotificationEmailLimit(c.Request.Context(), *request.Limit)) {
		return
	}
	response.Success(c, gin.H{"limit": *request.Limit})
}
