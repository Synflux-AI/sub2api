//go:build unit

package admin

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func bindSMTPRequest[T any](t *testing.T, body string) T {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req

	var payload T
	require.NoError(t, c.ShouldBindJSON(&payload))
	return payload
}

func TestTestSMTPRequestUseTLSOmissionFallsBackToSavedSetting(t *testing.T) {
	req := bindSMTPRequest[TestSMTPRequest](t, `{}`)

	require.Nil(t, req.SMTPUseTLS)
	require.True(t, resolveSMTPUseTLS(req.SMTPUseTLS, &service.SMTPConfig{UseTLS: true}))
}

func TestTestSMTPRequestExplicitFalseOverridesSavedUseTLS(t *testing.T) {
	req := bindSMTPRequest[TestSMTPRequest](t, `{"smtp_use_tls":false}`)

	require.NotNil(t, req.SMTPUseTLS)
	require.False(t, resolveSMTPUseTLS(req.SMTPUseTLS, &service.SMTPConfig{UseTLS: true}))
}

func TestTestSMTPRequestExplicitTrueOverridesMissingSavedUseTLS(t *testing.T) {
	req := bindSMTPRequest[TestSMTPRequest](t, `{"smtp_use_tls":true}`)

	require.NotNil(t, req.SMTPUseTLS)
	require.True(t, resolveSMTPUseTLS(req.SMTPUseTLS, nil))
}

func TestSendTestEmailRequestPreservesUseTLSOmissionSemantics(t *testing.T) {
	omitted := bindSMTPRequest[SendTestEmailRequest](t, `{"email":"admin@example.com"}`)
	explicitFalse := bindSMTPRequest[SendTestEmailRequest](t, `{"email":"admin@example.com","smtp_use_tls":false}`)
	saved := &service.SMTPConfig{UseTLS: true}

	require.True(t, resolveSMTPUseTLS(omitted.SMTPUseTLS, saved))
	require.False(t, resolveSMTPUseTLS(explicitFalse.SMTPUseTLS, saved))
}

func newEmailHandlerTestSetup(t *testing.T, stored map[string]string) *SettingHandler {
	t.Helper()
	gin.SetMode(gin.TestMode)
	repo := &settingHandlerRepoStub{values: stored}
	settingSvc := service.NewSettingService(repo, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})
	emailSvc := service.NewEmailService(repo, nil)
	return NewSettingHandler(settingSvc, emailSvc, nil, nil, nil, nil, nil)
}

func performEmailHandlerPOST(t *testing.T, fn func(*gin.Context), payload map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw))
	c.Request.Header.Set("Content-Type", "application/json")
	fn(c)
	return rec
}

func TestSettingHandler_TestSMTPConnection_HTTPTransport(t *testing.T) {
	t.Run("succeeds without smtp_host and falls back to saved incomplete config", func(t *testing.T) {
		h := newEmailHandlerTestSetup(t, map[string]string{
			service.SettingKeyEmailTransport:     service.EmailTransportSMTP,
			service.SettingKeyEmailHTTPBaseURL:   "https://mail.example.com/gateway",
			service.SettingKeyEmailHTTPAccountID: "default",
			service.SettingKeyEmailHTTPToken:     "saved-http-token",
			// smtp_from 未保存，GetSMTPConfig 会返回 ErrEmailNotConfigured，但 GetSavedEmailConfig 仍应回填已存字段
		})

		rec := performEmailHandlerPOST(t, h.TestSMTPConnection, map[string]any{
			"email_transport": "http",
		})
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), "HTTP email configuration verified")
	})

	t.Run("rejects invalid http base url", func(t *testing.T) {
		h := newEmailHandlerTestSetup(t, map[string]string{})
		rec := performEmailHandlerPOST(t, h.TestSMTPConnection, map[string]any{
			"email_transport":       "http",
			"email_http_base_url":   "ftp://mail.example.com",
			"email_http_account_id": "default",
			"email_http_token":      "tok",
		})
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})
}

func TestSettingHandler_SendTestEmail_HTTPTransport(t *testing.T) {
	t.Run("dispatches real http post and uses stored token when input empty", func(t *testing.T) {
		var gotAuth string
		var gotPath string
		var gotPayload map[string]any

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			gotPath = r.URL.Path
			raw, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(raw, &gotPayload))
			_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":{"message_id":"id-1"}}`))
		}))
		defer srv.Close()

		h := newEmailHandlerTestSetup(t, map[string]string{
			service.SettingKeySiteName:           "Sub2API",
			service.SettingKeyEmailTransport:     service.EmailTransportHTTP,
			service.SettingKeyEmailHTTPBaseURL:   srv.URL + "/gateway",
			service.SettingKeyEmailHTTPAccountID: "default",
			service.SettingKeyEmailHTTPToken:     "saved-token-999",
			service.SettingKeySMTPFrom:           "noreply@example.com",
			service.SettingKeySMTPFromName:       "Sub2API",
		})

		rec := performEmailHandlerPOST(t, h.SendTestEmail, map[string]any{
			"email":           "admin@example.com",
			"email_transport": "http",
		})
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "/gateway/accounts/default/email/sending/send", gotPath)
		require.Equal(t, "Bearer saved-token-999", gotAuth)
		require.Equal(t, "admin@example.com", gotPayload["to"])
		require.NotEmpty(t, gotPayload["text"])
	})

	t.Run("propagates gateway failure as 400 without leaking token", func(t *testing.T) {
		const tok = "secret-handler-token"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":502,"message":"bad token ` + tok + `"}]}`))
		}))
		defer srv.Close()

		h := newEmailHandlerTestSetup(t, map[string]string{})
		rec := performEmailHandlerPOST(t, h.SendTestEmail, map[string]any{
			"email":                 "admin@example.com",
			"email_transport":       "http",
			"email_http_base_url":   srv.URL,
			"email_http_account_id": "default",
			"email_http_token":      tok,
			"smtp_from_email":       "noreply@example.com",
		})
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), "502")
		require.NotContains(t, rec.Body.String(), tok)
	})
}
