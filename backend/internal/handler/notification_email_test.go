//go:build unit

package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type notificationHandlerRepo struct {
	service.UserRepository
	confirmed bool
	owner     int64
}

func (repo *notificationHandlerRepo) NotificationEmails(_ context.Context, id int64) (*service.NotificationEmailList, error) {
	repo.owner = id
	return &service.NotificationEmailList{Limit: 2, Used: 1, Remaining: 1, Items: []service.NotificationEmailItem{{NotifyEmailEntry: service.NotifyEmailEntry{Email: "alice@example.com"}, Pending: true}}}, nil
}
func (*notificationHandlerRepo) Request(context.Context, int64, string) (uuid.UUID, string, error) {
	panic("unexpected request")
}
func (*notificationHandlerRepo) CancelNotificationCode(context.Context, int64, string) error {
	panic("unexpected cancel")
}
func (repo *notificationHandlerRepo) Confirm(context.Context, uuid.UUID, string) (int64, error) {
	if repo.confirmed {
		return 0, service.ErrInvalidVerifyCode
	}
	repo.confirmed = true
	return 42, nil
}

type notificationHandlerInvalidator struct {
	service.APIKeyAuthCacheInvalidator
	id int64
}

func (spy *notificationHandlerInvalidator) InvalidateAuthCacheByUserID(_ context.Context, id int64) {
	spy.id = id
}

func TestNotificationEmailPublicConfirmation(t *testing.T) {
	repo := &notificationHandlerRepo{}
	spy := &notificationHandlerInvalidator{}
	settings := &settingHandlerPublicRepoStub{values: map[string]string{service.SettingKeySiteName: "Example <App>", service.SettingKeySiteLogo: "/icon.png"}}
	users := &UserHandler{userService: service.NewUserService(repo, settings, spy, nil)}
	router := gin.New()
	const path = "/api/v1/notification-emails/confirm"
	router.GET(path, users.NotificationEmailConfirmationPage)
	router.POST(path, users.ConfirmNotificationEmail)
	token := strings.Repeat("a", 43)
	body := fmt.Sprintf(`{"request_id":"%s","token":"%s"}`, uuid.New(), token)
	call := func(method, contentType, raw string, status int) *httptest.ResponseRecorder {
		t.Helper()
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(method, path, strings.NewReader(raw))
		request.Header.Set("Content-Type", contentType)
		router.ServeHTTP(recorder, request)
		require.Equal(t, status, recorder.Code)
		require.NotContains(t, recorder.Body.String(), token)
		require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
		return recorder
	}
	page := call(http.MethodGet, "", "", 200)
	require.Contains(t, page.Header().Get("Content-Security-Policy"), "default-src 'none'")
	require.Equal(t, "no-referrer", page.Header().Get("Referrer-Policy"))
	require.Contains(t, page.Body.String(), "确认通知邮箱")
	require.Contains(t, page.Body.String(), "有人邀请您通过此邮箱接收账户通知。")
	require.Contains(t, page.Body.String(), ">确认接收</button>")
	require.Contains(t, page.Body.String(), "通知邮箱已确认")
	for _, raw := range []string{"", "{", `{"confirm":{"title":"broken"}}`} {
		settings.values["notification_confirmation_page:zh"] = raw
		fallback := call(http.MethodGet, "", "", 200)
		require.Contains(t, fallback.Body.String(), "确认通知邮箱")
		require.NotContains(t, fallback.Body.String(), "broken")
	}
	require.Contains(t, page.Body.String(), "Example &lt;App&gt;")
	require.Contains(t, page.Body.String(), `src="/icon.png"`)
	settings.values[service.SettingKeyConfirmationWordmark] = "data:image/png;base64,AAAA"
	settings.values[service.SettingKeyConfirmationColor] = "#123ABC"
	branded := call(http.MethodGet, "", "", 200)
	require.Contains(t, branded.Body.String(), `<header><img class="wordmark" alt="Example &lt;App&gt;" src="data:image/png;base64,AAAA"></header>`)
	require.Contains(t, branded.Body.String(), "--accent:#123ABC")
	require.NotContains(t, branded.Body.String(), "/icon.png")
	settings.values[service.SettingKeyConfirmationWordmark] = "https://other.example/logo.png"
	settings.values[service.SettingKeyConfirmationColor] = "</style>"
	delete(settings.values, service.SettingKeySiteLogo)
	withoutLogo := call(http.MethodGet, "", "", 200)
	require.Contains(t, withoutLogo.Body.String(), "<header>Example &lt;App&gt;</header>")
	require.NotContains(t, withoutLogo.Body.String(), "<img")
	require.Contains(t, withoutLogo.Body.String(), "--accent:#0f766e")
	require.Contains(t, page.Header().Get("Content-Security-Policy"), "img-src 'self' data:")
	require.Contains(t, page.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'")
	require.False(t, repo.confirmed)
	call("POST", "text/plain", body, 400)
	call("POST", "application/json", "{}", 400)
	require.False(t, repo.confirmed)
	require.Zero(t, spy.id)
	call("POST", "application/json", body, 200)
	require.True(t, repo.confirmed)
	require.Equal(t, int64(42), spy.id)
	call("POST", "application/json", body, 400)
}

func TestNotificationEmailListOwner(t *testing.T) {
	repo := &notificationHandlerRepo{}
	users := &UserHandler{userService: service.NewUserService(repo, nil, nil, nil)}
	for _, authenticated := range []bool{false, true} {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest("GET", "/api/v1/user/notification-emails?user_id=123", nil)
		if authenticated {
			ctx.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 42})
		}
		users.ListNotificationEmails(ctx)
		if !authenticated {
			require.Equal(t, 401, recorder.Code)
			require.Zero(t, repo.owner)
			continue
		}
		require.Equal(t, 200, recorder.Code)
		require.Equal(t, int64(42), repo.owner)
		for _, expected := range []string{`"limit":2`, `"used":1`, `"remaining":1`, `"pending":true`} {
			require.Contains(t, recorder.Body.String(), expected)
		}
		require.NotContains(t, recorder.Body.String(), "token")
	}
}
