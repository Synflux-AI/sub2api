package handler

import (
	"fmt"
	"html"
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
	brand := h.userService.NotificationEmailBrand(c.Request.Context())
	name := html.EscapeString(brand.Name)
	header := name
	if brand.Wordmark != "" {
		header = fmt.Sprintf(`<img class="wordmark" alt="%s" src="%s">`, name, html.EscapeString(brand.Wordmark))
	} else if brand.Logo != "" {
		header = fmt.Sprintf(`<img width="28" height="28" alt="" src="%s">%s`, html.EscapeString(brand.Logo), name)
	}
	color := brand.Color
	if color == "" {
		color = "#0f766e"
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(fmt.Sprintf(confirmationPage, nonce, header, name, color)))
}

const confirmationPage = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>确认通知邮箱 · %[3]s</title>
<style nonce="%[1]s">
:root{--accent:%[4]s}
body{margin:0;padding:32px 16px;background:#f8fafc;color:#334155;font:15px/1.7 system-ui,"PingFang SC","Microsoft YaHei",sans-serif}
main{max-width:560px;margin:clamp(0px,12vh,120px) auto;overflow-wrap:anywhere}
header{display:flex;align-items:center;gap:8px;margin:0 4px 16px;font-size:20px;font-weight:650;color:#1e293b}
img{object-fit:contain}.wordmark{width:auto;height:28px;max-width:min(148px,100%%);object-position:left}
section{padding:clamp(20px,5vw,24px);background:white;border:1px solid #e2e8f0;border-radius:12px}
h1{font-size:22px;line-height:1.4;margin:0 0 12px}
p{color:#475569;margin:0;text-wrap:pretty}
button{margin-top:20px;padding:9px 22px;background:var(--accent);color:white;border:0;border-radius:8px;font:inherit;font-size:14px;font-weight:600;cursor:pointer}
button:enabled:hover{filter:brightness(.9)}button:enabled:active{filter:brightness(.8)}
button:focus-visible{outline:3px solid var(--accent);outline-offset:3px}button:disabled{opacity:.65;cursor:wait}
footer{margin:14px 4px;color:#64748b;font-size:13px;text-wrap:pretty}
.success{color:var(--accent)}.expired{color:#92400e}
@media(max-width:480px){button{width:100%%}main{margin-top:5vh}}
</style></head><body><main>
<header>%[2]s</header>
<section><div role="status"><h1>确认通知邮箱</h1>
<p>当对方的账户余额低于预警值时，我们会向此邮箱发送提醒。</p></div>
<button type="button" hidden>确认接收</button>
<noscript>请启用 JavaScript 后重新打开邮件链接。</noscript></section>
<footer>邀请链接有效期为 24 小时。如不想接收提醒，请关闭此页。</footer></main>
<script nonce="%[1]s">
const logo = document.querySelector('header img');
if (logo) {
  const fallback = () => logo.replaceWith(logo.alt);
  logo.addEventListener('error', fallback, {once: true});
  if (logo.complete && !logo.naturalWidth) fallback();
}
const params = new URLSearchParams(location.hash.slice(1));
history.replaceState(null, '', location.pathname);
const request_id = params.get('request_id');
const token = params.get('token');
const button = document.querySelector('button');
const message = document.querySelector('p');
function finish(title, detail, state) {
  const heading = document.querySelector('h1');
  heading.textContent = document.title = title;
  heading.className = state;
  message.textContent = detail;
  button.hidden = true;
  document.querySelector('footer').hidden = true;
}
if (!request_id || !token || !/^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i.test(request_id) || !/^[A-Za-z0-9_-]{43}$/.test(token)) {
  finish('邀请链接不完整', '请重新打开邮件中的完整链接。', 'expired');
} else {
  button.hidden = false;
  button.addEventListener('click', async () => {
    button.disabled = true;
    button.textContent = '正在确认…';
    try {
      const result = await fetch(location.pathname, {
        method: 'POST', credentials: 'omit', redirect: 'error',
        headers: {'Content-Type': 'application/json'}, body: JSON.stringify({request_id, token})
      });
      if (result.status === 400) {
        finish('邀请已失效', '链接已过期或已使用。如仍需确认，请联系邀请人重新发送。', 'expired');
      } else if (result.ok && (await result.json()).data?.success === true) {
        finish('通知邮箱已确认', '现在可以关闭此页。', 'success');
      } else {
        throw Error();
      }
    } catch {
      message.textContent = '暂时无法确认，请稍后重试。';
      button.textContent = '重新确认接收';
      button.disabled = false;
    }
  });
}
</script></body></html>`
