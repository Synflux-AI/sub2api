//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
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
	body      emailBody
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
func (stub *notificationLinkStub) sendEmail(_ context.Context, _ string, subject string, body emailBody) error {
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
	require.Equal(t, "[Example <App>] 邀请您确认通知邮箱", store.subject)
	require.Contains(t, store.body.HTML, "Example &lt;App&gt;")
	require.Contains(t, store.body.HTML, `src="https://example.com/images/logo.png"`)
	for _, content := range []string{store.body.HTML, store.body.Text} {
		require.Contains(t, content, "邀请您确认通知邮箱")
		require.Contains(t, content, "您好！")
		require.Contains(t, content, "有人邀请您将此邮箱设为其账户的通知邮箱。请在 24 小时内查看并确认邀请。")
		require.NotContains(t, content, "余额")
		require.Contains(t, content, "查看邀请")
		require.Contains(t, content, "如果您不希望接收通知，请忽略此邮件。")
	}
	require.NotContains(t, store.body.HTML, store.email)
	_, suffix, ok := strings.Cut(store.body.HTML, `href="`)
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
		require.Equal(t, NotificationEmailBrand{Name: defaultSiteName}, users.NotificationEmailBrand(t.Context()))
	}
	settings.values[SettingKeySiteLogo] = "https://example.com/icon.png"
	require.Equal(t, "/icon.png", users.NotificationEmailBrand(t.Context()).Logo)
	const uploaded = "data:image/svg+xml;base64,PHN2Zy8+"
	settings.values[SettingKeySiteLogo] = uploaded
	require.Equal(t, uploaded, users.NotificationEmailBrand(t.Context()).Logo)
}

type notificationBrandSettings struct {
	*notificationEmailMemorySettingRepo
	requested []string
}

func (repo *notificationBrandSettings) GetMultiple(ctx context.Context, keys []string) (map[string]string, error) {
	repo.requested = append(repo.requested, keys...)
	return repo.notificationEmailMemorySettingRepo.GetMultiple(ctx, keys)
}

func TestNotificationEmailBrandUsesOnlySiteSettings(t *testing.T) {
	settings := &notificationBrandSettings{notificationEmailMemorySettingRepo: newNotificationEmailMemorySettingRepo()}
	key := notificationEmailTemplateKey(NotificationEmailEventNotificationEmailVerifyCode, notificationEmailLocaleChinese)
	settings.values[key] = `{"html":"<img alt='Other' src='https://other.example/banner.png'>"}`
	users := NewUserService(nil, settings, nil, nil)
	brand := users.NotificationEmailBrand(t.Context())
	require.ElementsMatch(t, []string{SettingKeySiteName, SettingKeySiteLogo, SettingKeyFrontendURL}, settings.requested)
	require.Equal(t, NotificationEmailBrand{Name: defaultSiteName}, brand)

	settings.values[SettingKeySiteName] = "Example & Co"
	store := &notificationLinkStub{}
	users = NewUserService(store, settings, nil, nil)
	send := func() {
		t.Helper()
		require.NoError(t, users.RequestNotificationEmail(t.Context(), 42, "alice@example.com", "https://app.example.com", store, &emailCacheStub{}))
		require.Contains(t, store.subject, "[Example & Co]")
		require.Contains(t, store.body.HTML, "Example &amp; Co")
		require.Contains(t, store.body.Text, "Example & Co")
		require.NotContains(t, store.body.HTML, "other.example")
	}
	send()
	require.NotContains(t, store.body.HTML, "<img")
	settings.values[SettingKeySiteLogo] = "/assets/icon.png"
	send()
	require.Contains(t, store.body.HTML, `src="https://app.example.com/assets/icon.png"`)
}

func TestNotificationEmailHTTPPayload(t *testing.T) {
	payloads := make(chan httpEmailSendRequest, 1)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload httpEmailSendRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if payload.To == "reject@example.com" {
			// 模拟网关在错误信息中回显含令牌的正文。
			http.Error(w, payload.Text, http.StatusBadRequest)
			return
		}
		payloads <- payload
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer gateway.Close()
	settings := &emailHTTPSettingRepoStub{values: map[string]string{
		SettingKeyEmailTransport:     EmailTransportHTTP,
		SettingKeyEmailHTTPBaseURL:   gateway.URL,
		SettingKeyEmailHTTPAccountID: "test",
		SettingKeyEmailHTTPToken:     "test-secret",
		SettingKeySMTPFrom:           "noreply@example.com",
	}}
	sender := NewEmailService(settings, nil)
	store := &notificationLinkStub{}
	users := NewUserService(store, settings, nil, nil)
	invite := func(address string) error {
		return users.RequestNotificationEmail(t.Context(), 42, address, "https://example.com/app/", sender, &emailCacheStub{})
	}
	require.NoError(t, invite("alice@example.com"))
	payload := <-payloads
	require.Equal(t, "alice@example.com", payload.To)
	_, suffix, ok := strings.Cut(payload.HTML, `href="`)
	require.True(t, ok)
	href, _, ok := strings.Cut(suffix, `"`)
	require.True(t, ok)
	link := html.UnescapeString(href)
	require.Equal(t, "https://example.com/app/api/v1/notification-emails/confirm#request_id="+store.request.String()+"&token="+store.token, link)
	require.Contains(t, strings.Split(payload.Text, "\n"), link)
	require.Equal(t, 1, strings.Count(payload.Text, store.token))
	require.NotContains(t, payload.Text, "&amp;")
	require.NotContains(t, payload.Subject, store.token)

	// 普通邮件仍使用原有的文本提取规则。
	require.NoError(t, sender.SendEmail(t.Context(), payload.To, "Test", `<a href="https://example.com/">Example</a>`))
	require.Equal(t, "Example", (<-payloads).Text)
	err := invite("reject@example.com")
	require.ErrorIs(t, err, ErrServiceUnavailable)
	require.NotContains(t, err.Error(), store.token)
	require.Equal(t, store.request.String(), store.canceled)
}
