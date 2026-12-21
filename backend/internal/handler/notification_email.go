package handler

import (
	"fmt"
	"net/http"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func (h *UserHandler) ListNotificationEmails(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	c.Header("Cache-Control", "no-store")
	list, err := h.userService.NotificationEmails(c.Request.Context(), subject.UserID)
	if response.ErrorFrom(c, err) {
		return
	}
	response.Success(c, list)
}

type notificationEmailChange struct {
	Email    string `json:"email" binding:"required,email,max=254"`
	Disabled *bool  `json:"disabled"`
}

func notificationChange(c *gin.Context, change func(int64, notificationEmailChange) error) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	var input notificationEmailChange
	if c.ShouldBindJSON(&input) != nil {
		response.BadRequest(c, "Invalid notification email")
		return
	}
	if response.ErrorFrom(c, change(subject.UserID, input)) {
		return
	}
	response.Success(c, gin.H{"success": true})
}

func (h *UserHandler) RequestNotificationEmail(settings *service.SettingService) gin.HandlerFunc {
	return func(c *gin.Context) {
		notificationChange(c, func(userID int64, input notificationEmailChange) error {
			if settings == nil || h.emailService == nil {
				return service.ErrServiceUnavailable
			}
			ctx := c.Request.Context()
			return h.userService.RequestNotificationEmail(ctx, userID, input.Email, settings.GetFrontendURL(ctx), h.emailService, h.emailCache)
		})
	}
}

func (h *UserHandler) UpdateNotificationEmail(c *gin.Context) {
	notificationChange(c, func(userID int64, input notificationEmailChange) error {
		if input.Disabled == nil {
			return infraerrors.BadRequest("DISABLED_REQUIRED", "disabled is required")
		}
		return h.userService.ToggleNotifyEmail(c.Request.Context(), userID, input.Email, *input.Disabled)
	})
}

func (h *UserHandler) DeleteNotificationEmail(c *gin.Context) {
	notificationChange(c, func(userID int64, input notificationEmailChange) error {
		return h.userService.RemoveNotifyEmail(c.Request.Context(), userID, input.Email)
	})
}

func (h *UserHandler) ConfirmNotificationEmail(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var input struct {
		RequestID uuid.UUID `json:"request_id" binding:"required"`
		Token     string    `json:"token" binding:"required,len=43"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
	if c.ContentType() != "application/json" || c.ShouldBindJSON(&input) != nil {
		response.BadRequest(c, "Invalid confirmation")
		return
	}
	if err := h.userService.ConfirmNotificationEmail(c.Request.Context(), input.RequestID, input.Token); err != nil {
		if status, _ := infraerrors.ToHTTP(err); status >= 500 {
			response.ErrorFrom(c, service.ErrServiceUnavailable)
			return
		}
		response.BadRequest(c, "Confirmation unavailable or expired")
		return
	}
	response.Success(c, gin.H{"success": true})
}

func (h *UserHandler) NotificationEmailConfirmationPage(c *gin.Context) {
	nonce, err := middleware.GenerateNonce()
	if response.ErrorFrom(c, err) {
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Content-Security-Policy", fmt.Sprintf("default-src 'none'; script-src 'nonce-%s'; style-src 'nonce-%s'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'", nonce, nonce))
	page := h.userService.RenderConfirmationPage(c.Request.Context(), c.GetHeader("Accept-Language"), nonce)
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(page))
}
