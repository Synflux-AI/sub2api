package service

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

type notificationLinkStore interface {
	Request(context.Context, int64, string) (uuid.UUID, string, error)
	Confirm(context.Context, uuid.UUID, string) (int64, error)
	CancelNotificationCode(context.Context, int64, string) error
}

type notificationLinkSender interface {
	sendEmail(context.Context, string, string, emailBody) error
}

func reserveNotificationSend(ctx context.Context, userID int64, email string, cache EmailCache) error {
	cooldownKey := NotifyVerifyCodeCooldownKey(email)
	acquired, err := cache.AcquireVerifyCodeCooldownLock(ctx, cooldownKey, verifyCodeCooldown)
	if err != nil {
		slog.Error("failed to acquire notification cooldown", "user_id", userID)
		return ErrServiceUnavailable
	}
	if !acquired {
		return ErrVerifyCodeTooFrequent
	}
	count, err := cache.IncrNotifyCodeUserRate(ctx, userID, notifyCodeUserRateWindow)
	if err != nil || count > notifyCodeUserRateLimit {
		_ = cache.ReleaseVerifyCodeCooldownLock(ctx, cooldownKey)
		if err != nil {
			return ErrServiceUnavailable
		}
		return ErrNotifyCodeUserRateLimit
	}
	return nil
}

func (s *UserService) RequestNotificationEmail(ctx context.Context, userID int64, address, base string, sender notificationLinkSender, cache EmailCache) error {
	store, ok := s.userRepo.(notificationLinkStore)
	if !ok || sender == nil || cache == nil {
		return ErrServiceUnavailable
	}
	target, err := url.Parse(strings.TrimSpace(base))
	if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.User != nil || target.RawQuery != "" || target.Fragment != "" {
		return ErrServiceUnavailable
	}
	email := strings.ToLower(strings.TrimSpace(address))
	if err := reserveNotificationSend(ctx, userID, email, cache); err != nil {
		return err
	}
	requestID, token, err := store.Request(ctx, userID, email)
	if err != nil {
		_ = cache.ReleaseVerifyCodeCooldownLock(ctx, NotifyVerifyCodeCooldownKey(email))
		return err
	}
	target = target.JoinPath("api/v1/notification-emails/confirm")
	target.Fragment = url.Values{"request_id": {requestID.String()}, "token": {token}}.Encode()
	brand := s.NotificationEmailBrand(ctx)
	subject := "[" + brand.Name + "] " + invitationTitle
	if err := sender.sendEmail(ctx, email, subject, brand.invitation(target)); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = store.CancelNotificationCode(cleanup, userID, requestID.String())
		return ErrServiceUnavailable
	}
	return nil
}

func (s *UserService) ConfirmNotificationEmail(ctx context.Context, requestID uuid.UUID, token string) error {
	store, ok := s.userRepo.(notificationLinkStore)
	if !ok {
		return ErrServiceUnavailable
	}
	userID, err := store.Confirm(ctx, requestID, token)
	if err != nil {
		return err
	}
	if s.authCacheInvalidator != nil {
		s.authCacheInvalidator.InvalidateAuthCacheByUserID(ctx, userID)
	}
	return nil
}

// NotificationEmailBrand 仅包含公开品牌信息。
type NotificationEmailBrand struct {
	Name string
	Logo string
}

var notificationLogoData = regexp.MustCompile(`^data:image/(png|jpeg|gif|webp|svg\+xml);base64,[a-zA-Z0-9+/]+=*$`)

func (s *UserService) NotificationEmailBrand(ctx context.Context) NotificationEmailBrand {
	if s == nil {
		return loadNotificationEmailBrand(ctx, nil)
	}
	return loadNotificationEmailBrand(ctx, s.settingRepo)
}

func loadNotificationEmailBrand(ctx context.Context, repo SettingRepository) NotificationEmailBrand {
	brand := NotificationEmailBrand{Name: defaultSiteName}
	if repo == nil {
		return brand
	}
	values, err := repo.GetMultiple(ctx, []string{SettingKeySiteName, SettingKeySiteLogo, SettingKeyFrontendURL})
	if err != nil {
		return brand
	}
	if name := strings.TrimSpace(sanitizeEmailHeader(values[SettingKeySiteName])); name != "" {
		brand.Name = name
	}
	// 邮件和确认页仅加载后台上传的图片或本站资源，缺图时显示站名。
	logo := strings.TrimSpace(values[SettingKeySiteLogo])
	if notificationLogoData.MatchString(logo) {
		brand.Logo = logo
		return brand
	}
	u, err := url.Parse(logo)
	if err != nil || u.User != nil || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") || strings.Contains(u.Path, `\`) {
		return brand
	}
	if u.IsAbs() || u.Host != "" {
		base, err := url.Parse(values[SettingKeyFrontendURL])
		if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, base.Host) {
			return brand
		}
	}
	brand.Logo = u.EscapedPath()
	return brand
}

const (
	invitationTitle   = "邀请您确认通知邮箱"
	invitationMessage = "有人邀请您将此邮箱设为其账户的通知邮箱。请在 24 小时内查看并确认邀请。"
	invitationFooter  = "如果您不希望接收通知，请忽略此邮件。"
)

func (brand NotificationEmailBrand) invitationHeader(target *url.URL) string {
	name := html.EscapeString(brand.Name)
	logo := brand.Logo
	if logo == "" {
		return name
	}
	if strings.HasPrefix(logo, "/") {
		logo = target.Scheme + "://" + target.Host + logo
	}
	return fmt.Sprintf(`<img src="%s" width="28" height="28" alt="" style="vertical-align:middle;margin-right:8px;object-fit:contain">%s`, html.EscapeString(logo), name)
}

// 表格和内联样式兼容会移除 style 标签的邮件客户端。
func (brand NotificationEmailBrand) invitation(target *url.URL) emailBody {
	link := target.String()
	// 纯文本必须保留完整片段，通用 HTML 转换只会提取按钮文字。
	text := strings.Join([]string{brand.Name, invitationTitle, "您好！", invitationMessage, "查看邀请", link, invitationFooter}, "\n\n")
	body := fmt.Sprintf(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light"></head>
<body style="margin:0;background:#f8fafc">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" bgcolor="#f8fafc"><tr><td align="center" style="padding:32px 16px">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" style="max-width:560px;font:15px/1.7 -apple-system,BlinkMacSystemFont,'PingFang SC','Microsoft YaHei',sans-serif;color:#475569;overflow-wrap:anywhere">
<tr><td style="padding:0 4px 16px;font-size:20px;font-weight:650;color:#1e293b">%s</td></tr>
<tr><td bgcolor="#ffffff" style="padding:24px;border:1px solid #e2e8f0;border-radius:12px">
<h1 style="margin:0 0 16px;font-size:22px;line-height:1.4;color:#334155">`+invitationTitle+`</h1>
<p style="margin:0 0 8px">您好！</p>
<p style="margin:0;text-wrap:balance">`+invitationMessage+`</p>
<p style="margin:20px 0 0"><a href="%s" style="display:inline-block;padding:10px 20px;border-radius:8px;background:#0f766e;color:#fff;text-decoration:none;font-weight:600">查看邀请</a></p>
</td></tr>
<tr><td style="padding:14px 4px 0;font-size:13px;color:#64748b">`+invitationFooter+`</td></tr>
</table></td></tr></table></body></html>`, brand.invitationHeader(target), html.EscapeString(link))
	return emailBody{HTML: body, Text: text}
}
