package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type emailHTTPSettingRepoStub struct {
	values map[string]string
}

func (s *emailHTTPSettingRepoStub) Get(_ context.Context, _ string) (*Setting, error) {
	return nil, ErrSettingNotFound
}

func (s *emailHTTPSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	if s.values != nil {
		if v, ok := s.values[key]; ok {
			return v, nil
		}
	}
	return "", ErrSettingNotFound
}

func (s *emailHTTPSettingRepoStub) Set(_ context.Context, _, _ string) error {
	return nil
}

func (s *emailHTTPSettingRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, key := range keys {
		if v, ok := s.values[key]; ok {
			out[key] = v
		}
	}
	return out, nil
}

func (s *emailHTTPSettingRepoStub) SetMultiple(_ context.Context, _ map[string]string) error {
	return nil
}

func (s *emailHTTPSettingRepoStub) GetAll(_ context.Context) (map[string]string, error) {
	out := make(map[string]string, len(s.values))
	for k, v := range s.values {
		out[k] = v
	}
	return out, nil
}

func (s *emailHTTPSettingRepoStub) Delete(_ context.Context, _ string) error {
	return nil
}

func TestGetSMTPConfig_HTTPTransportValidation(t *testing.T) {
	t.Run("complete http config succeeds and normalizes transport", func(t *testing.T) {
		svc := NewEmailService(&emailHTTPSettingRepoStub{values: map[string]string{
			SettingKeyEmailTransport:     " HTTP ",
			SettingKeyEmailHTTPBaseURL:   " https://mail.example.com/gateway ",
			SettingKeyEmailHTTPAccountID: " default ",
			SettingKeyEmailHTTPToken:     " secret-token ",
			SettingKeySMTPFrom:           " noreply@example.com ",
			SettingKeySMTPFromName:       " Sub2API ",
		}}, nil)

		cfg, err := svc.GetSMTPConfig(context.Background())
		require.NoError(t, err)
		require.Equal(t, EmailTransportHTTP, cfg.Transport)
		require.Equal(t, "https://mail.example.com/gateway", cfg.HTTPBaseURL)
		require.Equal(t, "default", cfg.HTTPAccountID)
		require.Equal(t, "secret-token", cfg.HTTPToken)
		require.Equal(t, "noreply@example.com", cfg.From)
		require.Equal(t, "Sub2API", cfg.FromName)
	})

	missingCases := []struct {
		name string
		drop string
	}{
		{name: "missing base url", drop: SettingKeyEmailHTTPBaseURL},
		{name: "missing account id", drop: SettingKeyEmailHTTPAccountID},
		{name: "missing token", drop: SettingKeyEmailHTTPToken},
		{name: "missing from", drop: SettingKeySMTPFrom},
	}

	for _, tc := range missingCases {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]string{
				SettingKeyEmailTransport:     EmailTransportHTTP,
				SettingKeyEmailHTTPBaseURL:   "https://mail.example.com/gateway",
				SettingKeyEmailHTTPAccountID: "default",
				SettingKeyEmailHTTPToken:     "secret-token",
				SettingKeySMTPFrom:           "noreply@example.com",
			}
			delete(values, tc.drop)

			svc := NewEmailService(&emailHTTPSettingRepoStub{values: values}, nil)
			_, err := svc.GetSMTPConfig(context.Background())
			require.ErrorIs(t, err, ErrEmailNotConfigured)
		})
	}

	t.Run("smtp transport still requires host", func(t *testing.T) {
		svc := NewEmailService(&emailHTTPSettingRepoStub{values: map[string]string{
			SettingKeyEmailTransport: "unknown-value",
			SettingKeySMTPFrom:       "noreply@example.com",
		}}, nil)
		_, err := svc.GetSMTPConfig(context.Background())
		require.ErrorIs(t, err, ErrEmailNotConfigured)
	})
}

func TestSendEmailWithConfig_HTTP_Success(t *testing.T) {
	var gotMethod string
	var gotPath string
	var gotAuth string
	var gotContentType string
	var gotPayload map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.EscapedPath()
		gotAuth = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &gotPayload))

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":{"message_id":"msg-1","permanent_bounces":[]}}`))
	}))
	defer srv.Close()

	svc := &EmailService{httpClient: srv.Client()}
	cfg := &SMTPConfig{
		Transport:     EmailTransportHTTP,
		HTTPBaseURL:   srv.URL + "/gateway/",
		HTTPAccountID: "acct 1",
		HTTPToken:     "tok-secret-123",
		From:          "noreply@example.com",
		FromName:      "Sub2API",
	}

	htmlBody := `<html><head><style>.code{color:red}</style><title>Ignored</title></head><body><h1>Verify</h1><p>Code &amp; Token: <strong>123456</strong></p></body></html>`
	err := svc.SendEmailWithConfig(cfg, "Alice <alice@example.net>", "Test\r\nCc: bad@example.com", htmlBody)
	require.NoError(t, err)

	require.Equal(t, http.MethodPost, gotMethod)
	require.Equal(t, "/gateway/accounts/acct%201/email/sending/send", gotPath)
	require.Equal(t, "Bearer tok-secret-123", gotAuth)
	require.Equal(t, "application/json", gotContentType)
	require.Equal(t, "alice@example.net", gotPayload["to"])
	require.Equal(t, "TestCc: bad@example.com", gotPayload["subject"])
	require.Equal(t, htmlBody, gotPayload["html"])

	fromObj, ok := gotPayload["from"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "noreply@example.com", fromObj["address"])
	require.Equal(t, "Sub2API", fromObj["name"])

	textVal, ok := gotPayload["text"].(string)
	require.True(t, ok)
	require.NotEmpty(t, textVal)
	require.NotContains(t, textVal, ".code{color:red}")
	require.NotContains(t, textVal, "Ignored")
	require.Contains(t, textVal, "Verify")
	require.Contains(t, textVal, "Code & Token: 123456")
}

func TestSendEmailWithConfig_HTTP_EmptyFromNameAndEmptyHTMLFallback(t *testing.T) {
	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &gotPayload))
		_, _ = w.Write([]byte(`{"success":true,"result":{}}`))
	}))
	defer srv.Close()

	svc := &EmailService{httpClient: srv.Client()}
	cfg := &SMTPConfig{
		Transport:     EmailTransportHTTP,
		HTTPBaseURL:   srv.URL,
		HTTPAccountID: "default",
		HTTPToken:     "tok-secret-456",
		From:          "noreply@example.com",
		FromName:      "",
	}

	err := svc.SendEmailWithConfig(cfg, "user@example.com", "Verification Code", "<div><style>.x{}</style></div>")
	require.NoError(t, err)

	fromObj, ok := gotPayload["from"].(map[string]any)
	require.True(t, ok, "from should be an object")
	_, hasName := fromObj["name"]
	require.False(t, hasName, "empty fromName should omit from.name in JSON")
	require.Equal(t, "Verification Code", gotPayload["text"])
}

func TestSendEmailWithConfig_HTTP_ErrorCasesAndSecretRedaction(t *testing.T) {
	const secretToken = "super-secret-bearer-token-value"

	t.Run("non-2xx response redacts echoed token", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":10000,"message":"invalid token ` + secretToken + `"}]}`))
		}))
		defer srv.Close()

		svc := &EmailService{httpClient: srv.Client()}
		err := svc.SendEmailWithConfig(&SMTPConfig{
			Transport:     EmailTransportHTTP,
			HTTPBaseURL:   srv.URL,
			HTTPAccountID: "default",
			HTTPToken:     secretToken,
			From:          "noreply@example.com",
		}, "user@example.com", "Subj", "<p>Body</p>")

		require.Error(t, err)
		require.Contains(t, err.Error(), "401")
		require.Contains(t, err.Error(), "10000")
		require.NotContains(t, err.Error(), secretToken)
		require.Contains(t, err.Error(), "[REDACTED]")
	})

	t.Run("200 with success=false fails", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":4001,"message":"sender rejected"}]}`))
		}))
		defer srv.Close()

		svc := &EmailService{httpClient: srv.Client()}
		err := svc.SendEmailWithConfig(&SMTPConfig{
			Transport:     EmailTransportHTTP,
			HTTPBaseURL:   srv.URL,
			HTTPAccountID: "default",
			HTTPToken:     secretToken,
			From:          "noreply@example.com",
		}, "user@example.com", "Subj", "<p>Body</p>")

		require.Error(t, err)
		require.Contains(t, err.Error(), "sender rejected")
		require.NotContains(t, err.Error(), secretToken)
	})

	t.Run("200 with permanent_bounces fails", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"success":true,"errors":[],"result":{"permanent_bounces":["user@example.com"]}}`))
		}))
		defer srv.Close()

		svc := &EmailService{httpClient: srv.Client()}
		err := svc.SendEmailWithConfig(&SMTPConfig{
			Transport:     EmailTransportHTTP,
			HTTPBaseURL:   srv.URL,
			HTTPAccountID: "default",
			HTTPToken:     secretToken,
			From:          "noreply@example.com",
		}, "user@example.com", "Subj", "<p>Body</p>")

		require.Error(t, err)
		require.Contains(t, err.Error(), "permanent bounce")
	})
}

func TestSendAndTestHTTPEmailConfig_Validation(t *testing.T) {
	svc := &EmailService{}
	baseValid := func() *SMTPConfig {
		return &SMTPConfig{
			Transport:     EmailTransportHTTP,
			HTTPBaseURL:   "https://mail.example.com/gateway",
			HTTPAccountID: "default",
			HTTPToken:     "secret-token-xyz",
			From:          "noreply@example.com",
		}
	}

	require.NoError(t, svc.TestSMTPConnectionWithConfig(baseValid()))

	noFrom := baseValid()
	noFrom.From = ""
	require.NoError(t, svc.TestSMTPConnectionWithConfig(noFrom), "connection check allows empty from address")
	require.Error(t, svc.SendEmailWithConfig(noFrom, "user@example.com", "Subj", "Body"), "send requires from address")

	invalidCases := []struct {
		name   string
		mutate func(*SMTPConfig)
	}{
		{name: "empty base url", mutate: func(c *SMTPConfig) { c.HTTPBaseURL = "" }},
		{name: "ftp scheme", mutate: func(c *SMTPConfig) { c.HTTPBaseURL = "ftp://mail.example.com" }},
		{name: "missing host", mutate: func(c *SMTPConfig) { c.HTTPBaseURL = "https:///gateway" }},
		{name: "query in base url", mutate: func(c *SMTPConfig) { c.HTTPBaseURL = "https://mail.example.com?x=1" }},
		{name: "newline in base url", mutate: func(c *SMTPConfig) { c.HTTPBaseURL = "https://mail.example.com\n" }},
		{name: "empty account id", mutate: func(c *SMTPConfig) { c.HTTPAccountID = "  " }},
		{name: "newline account id", mutate: func(c *SMTPConfig) { c.HTTPAccountID = "def\rault" }},
		{name: "empty token", mutate: func(c *SMTPConfig) { c.HTTPToken = "" }},
		{name: "newline token", mutate: func(c *SMTPConfig) { c.HTTPToken = "tok\nen" }},
		{name: "invalid non-empty from", mutate: func(c *SMTPConfig) { c.From = "not-an-email" }},
		{name: "newline in from", mutate: func(c *SMTPConfig) { c.From = "noreply@example.com\r\n" }},
	}

	for _, tc := range invalidCases {
		t.Run("test connection rejects "+tc.name, func(t *testing.T) {
			cfg := baseValid()
			tc.mutate(cfg)
			err := svc.TestSMTPConnectionWithConfig(cfg)
			require.Error(t, err)
			if strings.TrimSpace(cfg.HTTPToken) != "" {
				require.NotContains(t, err.Error(), cfg.HTTPToken)
			}
		})
	}

	t.Run("send rejects invalid recipient", func(t *testing.T) {
		err := svc.SendEmailWithConfig(baseValid(), "bad\r\n@example.com", "Subj", "Body")
		require.Error(t, err)
	})
}
