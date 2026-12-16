package admin

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *SettingHandler) ConfirmationTemplate(c *gin.Context) {
	templates := h.notificationEmailService
	if templates == nil {
		response.InternalError(c, "notification email service is not configured")
		return
	}
	locale := c.Param("locale")
	if locale != "zh" && locale != "en" {
		response.BadRequest(c, "invalid locale")
		return
	}
	ctx := c.Request.Context()
	var page service.ConfirmationTemplate
	var err error
	switch {
	case c.Request.Method == http.MethodGet:
		page, err = templates.ConfirmationTemplate(ctx, locale)
	case c.Request.Method == http.MethodPost && c.Param("state") == "":
		page, err = templates.RestoreConfirmationTemplate(ctx, locale)
	default:
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32768)
		if c.ShouldBindJSON(&page) != nil || !page.Valid() {
			response.BadRequest(c, "invalid confirmation template")
			return
		}
		if state := c.Param("state"); state != "" {
			if _, ok := page[state]; !ok {
				response.BadRequest(c, "invalid state")
				return
			}
			response.Success(c, gin.H{"html": templates.PreviewConfirmation(ctx, locale, page, state)})
			return
		}
		err = templates.SaveConfirmationTemplate(ctx, locale, page)
	}
	if !response.ErrorFrom(c, err) {
		response.Success(c, page)
	}
}
