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

func NotificationEmailConfirmationPage(c *gin.Context) {
	nonce, err := middleware.GenerateNonce()
	if response.ErrorFrom(c, err) {
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Content-Security-Policy", fmt.Sprintf("default-src 'none'; script-src 'nonce-%s'; style-src 'nonce-%s'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'", nonce, nonce))
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(fmt.Sprintf(`<!doctype html>
<html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>确认通知邮箱</title>
<style nonce="%[1]s">
body{margin:0;padding:18px;background:#f6f8fa;color:#203047;font:16px/1.7 system-ui,sans-serif}
main{margin:14vh auto;padding:clamp(24px,5vw,38px);max-width:390px;background:white;border:1px solid #dce3eb;border-radius:16px;box-shadow:0 6px 30px #20304708}
svg{display:block;color:#145d54;background:#e8f5f1;padding:12px;border-radius:14px;margin-bottom:20px}
h1{font-size:24px;margin:0}p{color:#526176;margin:12px 0 24px}button{background:#145d54;color:white;border:0;border-radius:8px;padding:10px 20px;font:inherit;cursor:pointer}button:disabled{opacity:.6}
</style><main><svg aria-hidden="true" width="26" height="26" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><rect x="2" y="4" width="20" height="16" rx="3"/><path d="m3 6 9 7 9-7"/></svg><h1>确认通知邮箱</h1>
<p role="status">确认后，你将收到申请账号的通知邮件。如果你不认识这项申请，请直接关闭页面。</p>
<button type="button" disabled>确认接收通知</button><noscript>请启用 JavaScript 后重新打开邮件链接。</noscript></main>
<script nonce="%[1]s">
const params=new URLSearchParams(location.hash.slice(1));
const request_id=params.get('request_id'),token=params.get('token');
history.replaceState(null,'',location.pathname);
const button=document.querySelector('button'),statusText=document.querySelector('p');
if(request_id && token){button.disabled=false}else{button.hidden=true;statusText.textContent='链接不完整，请重新打开邮件中的链接。'}
button.addEventListener('click',async()=>{
 button.disabled=true;
 try{
  const result=await fetch(location.pathname,{method:'POST',credentials:'omit',redirect:'error',headers:{'Content-Type':'application/json'},body:JSON.stringify({request_id,token})});
  if(result.status===429||result.status>=500)throw Error();
  const confirmed=result.ok && (await result.json()).data?.success===true;
  statusText.textContent=confirmed?'邮箱已确认，可以关闭此页面。':'申请已失效或无法确认，请联系申请人重新发送。';
  button.hidden=true;
 }catch{statusText.textContent='暂时无法确认，请稍后再试。';button.disabled=false}
});
</script></html>`, nonce)))
}
