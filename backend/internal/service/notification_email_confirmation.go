package service

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	xhtml "golang.org/x/net/html"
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

func notificationConfirmationURL(base string) (*url.URL, error) {
	target, err := url.Parse(strings.TrimSpace(base))
	if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.User != nil || target.RawQuery != "" || target.Fragment != "" {
		return nil, ErrServiceUnavailable
	}
	return target.JoinPath("api/v1/notification-emails/confirm"), nil
}

func (s *UserService) RequestNotificationEmail(ctx context.Context, userID int64, address, base string, sender notificationLinkSender, cache EmailCache) error {
	store, ok := s.userRepo.(notificationLinkStore)
	if !ok || sender == nil || cache == nil {
		return ErrServiceUnavailable
	}
	target, err := notificationConfirmationURL(base)
	if err != nil {
		return err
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
	target.Fragment = url.Values{"request_id": {requestID.String()}, "token": {token}}.Encode()
	invitation, err := s.notificationInvitation(ctx, email, target)
	if err == nil {
		body := emailBody{HTML: invitation.HTML, Text: htmlToPlainText(invitation.HTML, invitation.Subject) + "\n\n" + target.String()}
		err = sender.sendEmail(ctx, email, invitation.Subject, body)
	}
	if err != nil {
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
	Name     string
	Logo     string
	Wordmark string
	Color    string
}

var notificationLogoData = regexp.MustCompile(`^data:image/(png|jpeg|gif|webp|svg\+xml);base64,[a-zA-Z0-9+/]+=*$`)

var confirmationColorPattern = regexp.MustCompile("^#[a-fA-F0-9]{6}$")

// ValidConfirmationColor 要求主色与白色按钮文字的对比度至少为 4.5:1。
func ValidConfirmationColor(color string) bool {
	if !confirmationColorPattern.MatchString(color) {
		return false
	}
	linear := func(pair string) float64 {
		value, _ := strconv.ParseUint(pair, 16, 8)
		c := float64(value) / 255
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	luminance := 0.2126*linear(color[1:3]) + 0.7152*linear(color[3:5]) + 0.0722*linear(color[5:7])
	return 1.05/(luminance+0.05) >= 4.5
}

func ValidConfirmationWordmark(image string) bool {
	// 300 KiB 上传上限，Base64 每三个字节编码为四个字符。
	_, encoded, ok := strings.Cut(image, ",")
	return ok && len(encoded) <= 400*1024 && notificationLogoData.MatchString(image)
}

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
	values, err := repo.GetMultiple(ctx, []string{SettingKeySiteName, SettingKeySiteLogo, SettingKeyFrontendURL, SettingKeyConfirmationWordmark, SettingKeyConfirmationColor})
	if err != nil {
		return brand
	}
	if name := strings.TrimSpace(sanitizeEmailHeader(values[SettingKeySiteName])); name != "" {
		brand.Name = name
	}
	if image := values[SettingKeyConfirmationWordmark]; ValidConfirmationWordmark(image) {
		brand.Wordmark = image
	}
	if color := values[SettingKeyConfirmationColor]; ValidConfirmationColor(color) {
		brand.Color = color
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

// NotificationInvitationTTL 同时用于保存邀请和渲染邮件。
const NotificationInvitationTTL = 24 * time.Hour

func (s *UserService) notificationInvitation(ctx context.Context, email string, target *url.URL) (NotificationEmailPreview, error) {
	brand := s.NotificationEmailBrand(ctx)
	templates := NewNotificationEmailService(s.settingRepo, nil)
	// 邀请发送给新收件人，不能沿用发起人的语言。
	locale := templates.recipientLocale(ctx, 0, email, notificationEmailLocaleChinese)
	if s.settingRepo != nil {
		tmpl, err := templates.GetTemplate(ctx, NotificationEmailEventInvitation, locale)
		if err == nil {
			return brand.renderInvitation(tmpl.Subject, tmpl.HTML, target)
		}
	}
	official := notificationEmailOfficialTemplates[NotificationEmailEventInvitation][locale]
	return brand.renderInvitation(official.Subject, official.HTML, target)
}

func (brand NotificationEmailBrand) renderInvitation(subject, body string, target *url.URL) (NotificationEmailPreview, error) {
	variables := map[string]string{
		"site_name":        brand.Name,
		"confirm_url":      target.String(),
		"expires_in_hours": strconv.Itoa(int(NotificationInvitationTTL / time.Hour)),
	}
	return renderNotificationEmail(NotificationEmailEventInvitation, subject, body, variables, map[string]string{"brand_header": brand.invitationHeader(target)})
}

// 按浏览器解析后的节点校验，禁止把确认令牌拼入其他地址、图片、注释或主题。
func validateInvitation(subject, body string) error {
	for _, key := range notificationEmailPlaceholdersIn(subject) {
		if key == "confirm_url" || key == "brand_header" {
			return fmt.Errorf("{{%s}} is only allowed in the invitation body", key)
		}
	}
	marker := uuid.NewString()
	links, headers := 0, 0
	marked := notificationEmailPlaceholderPattern.ReplaceAllStringFunc(body, func(match string) string {
		switch notificationEmailPlaceholderPattern.FindStringSubmatch(match)[1] {
		case "confirm_url":
			links++
			return marker
		case "brand_header":
			headers++
			return "header-" + marker
		}
		return match
	})
	if links == 0 {
		return fmt.Errorf("invitation requires <a href=\"{{confirm_url}}\">")
	}
	doc, err := xhtml.Parse(strings.NewReader(marked))
	if err != nil {
		return err
	}
	for node := range doc.Descendants() {
		if node.Type == xhtml.TextNode {
			headers -= strings.Count(node.Data, "header-"+marker)
		}
		if node.Type != xhtml.ElementNode || node.Data != "a" {
			continue
		}
		for _, attr := range node.Attr {
			if attr.Key == "href" {
				if attr.Val == marker && !inInvitationTemplate(node) {
					links--
				}
				break
			}
		}
	}
	if links != 0 {
		return fmt.Errorf("{{confirm_url}} must be the complete href of an invitation link")
	}
	if headers != 0 {
		return fmt.Errorf("{{brand_header}} must appear in the invitation body text")
	}
	return nil
}

func inInvitationTemplate(node *xhtml.Node) bool {
	for ancestor := range node.Ancestors() {
		if ancestor.Data == "template" {
			return true
		}
	}
	return false
}

func invitationTemplate(lang, title, greeting, message, button, footer string) notificationEmailOfficialTemplate {
	return notificationEmailOfficialTemplate{
		Subject: "[{{site_name}}] " + title,
		HTML: fmt.Sprintf(`<!doctype html>
<html lang="%s"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light"></head>
<body style="margin:0;background:#f8fafc">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" bgcolor="#f8fafc"><tr><td align="center" style="padding:32px 16px">
<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" style="max-width:560px;font:15px/1.7 -apple-system,BlinkMacSystemFont,'PingFang SC','Microsoft YaHei',sans-serif;color:#475569;overflow-wrap:anywhere">
<tr><td style="padding:0 4px 16px;font-size:20px;font-weight:650;color:#1e293b">{{brand_header}}</td></tr>
<tr><td bgcolor="#ffffff" style="padding:24px;border:1px solid #e2e8f0;border-radius:12px">
<h1 style="margin:0 0 16px;font-size:22px;line-height:1.4;color:#334155">%s</h1>
<p style="margin:0 0 8px">%s</p>
<p style="margin:0;text-wrap:balance">%s</p>
<p style="margin:20px 0 0"><a href="{{confirm_url}}" style="display:inline-block;padding:10px 20px;border-radius:8px;background:#0f766e;color:#fff;text-decoration:none;font-weight:600">%s</a></p>
</td></tr>
<tr><td style="padding:14px 4px 0;font-size:13px;color:#64748b">%s</td></tr>
</table></td></tr></table></body></html>`, lang, title, greeting, message, button, footer),
	}
}
