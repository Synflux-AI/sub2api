//go:build unit

package service

import (
	"context"
	"errors"
	"html"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type notificationLinkStub struct {
	UserRepository
	request   uuid.UUID
	email     string
	token     string
	subject   string
	body      string
	sendError error
	canceled  string
}

func (stub *notificationLinkStub) Request(_ context.Context, _ int64, email string) (uuid.UUID, string, error) {
	stub.request = uuid.New()
	stub.email = email
	stub.token = strings.Repeat("x", 43)
	return stub.request, stub.token, nil
}
func (stub *notificationLinkStub) CancelNotificationCode(_ context.Context, _ int64, id string) error {
	stub.canceled = id
	return nil
}
func (stub *notificationLinkStub) Confirm(context.Context, uuid.UUID, string) (int64, error) {
	return 0, ErrServiceUnavailable
}
func (stub *notificationLinkStub) SendEmail(_ context.Context, _ string, subject string, body string) error {
	stub.subject = subject
	stub.body = body
	return stub.sendError
}

func TestNotificationEmailLinkDelivery(t *testing.T) {
	ctx := t.Context()
	store := &notificationLinkStub{}
	settings := newNotificationEmailMemorySettingRepo()
	settings.values[SettingKeySiteName] = "Example <App>\r\n"
	settings.values[SettingKeySiteLogo] = "/images/logo.png"
	users := NewUserService(store, settings, nil, nil)
	send := func(base string) error {
		return users.RequestNotificationEmail(ctx, 42, " Alice@Example.com ", base, store, &emailCacheStub{})
	}
	for _, base := range []string{"", "http://example.com", "https://user@example.com", "https://example.com/?token=bad"} {
		require.ErrorIs(t, send(base), ErrServiceUnavailable)
		require.Equal(t, uuid.Nil, store.request)
	}
	require.NoError(t, send("https://example.com/"))
	require.Equal(t, "alice@example.com", store.email)
	require.Equal(t, "[Example <App>] 邀请您接收余额提醒", store.subject)
	require.Contains(t, store.body, "Example &lt;App&gt;")
	require.Contains(t, store.body, `src="https://example.com/images/logo.png"`)
	for _, content := range []string{store.body, htmlToPlainText(store.body, store.subject)} {
		require.Contains(t, content, "邀请您接收余额提醒")
		require.Contains(t, content, "您好！")
		require.Contains(t, content, "有人邀请您接收其账户的余额提醒。该账户余额低于预警值时，您会收到提醒邮件。")
		require.Contains(t, content, "邀请链接有效期为 24 小时。")
		require.Contains(t, content, "查看邀请")
		require.Contains(t, content, "如不想接收提醒，请忽略此邮件。")
	}
	require.NotContains(t, store.body, store.email)
	_, suffix, ok := strings.Cut(store.body, `href="`)
	require.True(t, ok)
	link, _, ok := strings.Cut(suffix, `"`)
	require.True(t, ok)
	parsed, err := url.Parse(html.UnescapeString(link))
	require.NoError(t, err)
	require.Equal(t, "/api/v1/notification-emails/confirm", parsed.Path)
	require.Empty(t, parsed.RawQuery)
	params, err := url.ParseQuery(parsed.Fragment)
	require.NoError(t, err)
	require.Equal(t, store.request.String(), params.Get("request_id"))
	require.Equal(t, store.token, params.Get("token"))
	require.NotContains(t, link, store.email)
	require.Empty(t, store.canceled)
	store.sendError = errors.New("private transport response")
	require.ErrorIs(t, send("https://example.com"), ErrServiceUnavailable)
	require.Equal(t, store.request.String(), store.canceled)
}

func TestNotificationEmailBrand(t *testing.T) {
	settings := newNotificationEmailMemorySettingRepo()
	settings.values[SettingKeyFrontendURL] = "https://example.com"
	users := NewUserService(nil, settings, nil, nil)
	for _, logo := range []string{"", "https://other.example/logo.png", "//other.example/logo.png", "javascript:alert(1)", "data:text/html;base64,WA=="} {
		settings.values[SettingKeySiteLogo] = logo
		require.Equal(t, NotificationEmailBrand{Name: defaultSiteName, Logo: "/logo.svg"}, users.NotificationEmailBrand(t.Context()))
	}
	settings.values[SettingKeySiteLogo] = "https://example.com/icon.png"
	require.Equal(t, "/icon.png", users.NotificationEmailBrand(t.Context()).Logo)
	const uploaded = "data:image/svg+xml;base64,PHN2Zy8+"
	settings.values[SettingKeySiteLogo] = uploaded
	require.Equal(t, uploaded, users.NotificationEmailBrand(t.Context()).Logo)
}

func TestNotificationEmailTemplateBrand(t *testing.T) {
	settings := newNotificationEmailMemorySettingRepo()
	key := notificationEmailTemplateKey(NotificationEmailEventNotificationEmailVerifyCode, notificationEmailLocaleChinese)
	const raw = `{"html":"<img alt='Example' src='https://example.com/email-logo.png'><p>{{verification_code}}</p>"}`
	settings.values[key] = raw
	users := NewUserService(nil, settings, nil, nil)
	brand := users.NotificationEmailBrand(t.Context())
	require.Equal(t, "Example", brand.Name)
	require.Equal(t, "/logo-mark.svg", brand.Logo)
	body := brand.invitation(&url.URL{Scheme: "https", Host: "app.example.com"})
	require.Contains(t, body, `src="https://example.com/email-logo.png"`)
	require.NotContains(t, body, "verification_code")
	settings.values[key] = strings.Replace(raw, ".png", ".png?tracking=1", 1)
	require.Empty(t, users.NotificationEmailBrand(t.Context()).emailLogo)
	settings.values[key] = raw
	settings.values[SettingKeySiteName] = "Other"
	require.Empty(t, users.NotificationEmailBrand(t.Context()).emailLogo)
}
