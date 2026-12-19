//go:build unit

package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newOpenAIOAuthOverloadQuarantineTestHandler(t *testing.T) (*SettingHandler, *panelRateLimitHandlerRepoStub) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	repo := &panelRateLimitHandlerRepoStub{values: map[string]string{}}
	svc := service.NewSettingService(repo, &config.Config{})
	return NewSettingHandler(svc, nil, nil, nil, nil, nil, nil), repo
}

func doOpenAIOAuthOverloadQuarantineGet(t *testing.T, h *SettingHandler) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings/openai-oauth-overload-quarantine", nil)
	h.GetOpenAIOAuthOverloadQuarantineSettings(c)
	return rec
}

func doOpenAIOAuthOverloadQuarantinePut(t *testing.T, h *SettingHandler, payload map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/openai-oauth-overload-quarantine", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	h.UpdateOpenAIOAuthOverloadQuarantineSettings(c)
	return rec
}

func decodeOpenAIOAuthOverloadQuarantineResp(t *testing.T, rec *httptest.ResponseRecorder) dto.OpenAIOAuthOverloadQuarantineSettings {
	t.Helper()
	var envelope struct {
		Code int                                       `json:"code"`
		Data dto.OpenAIOAuthOverloadQuarantineSettings `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
	return envelope.Data
}

func TestOpenAIOAuthOverloadQuarantineSettings_GetDefaultsAndRoundTripAndWebhookMasking(t *testing.T) {
	h, repo := newOpenAIOAuthOverloadQuarantineTestHandler(t)

	// 1. GET returns backward-compatible defaults.
	getRec := doOpenAIOAuthOverloadQuarantineGet(t, h)
	require.Equal(t, http.StatusOK, getRec.Code)
	defaults := decodeOpenAIOAuthOverloadQuarantineResp(t, getRec)
	require.Equal(t, -1, defaults.OAuthSameAccountRetryMax)
	require.False(t, defaults.FeedStickyEscape)
	require.True(t, defaults.IncludeRouteRateLimitExceeded)
	require.False(t, defaults.Enabled)
	require.Equal(t, 180, defaults.WindowSeconds)
	require.Equal(t, 20, defaults.MinSamples)
	require.InDelta(t, 0.20, defaults.OverloadRateThreshold, 1e-9)
	require.Equal(t, 0, defaults.ConsecutiveOverloadLimit)
	require.Equal(t, []string{"luna"}, defaults.ExcludeModelPatterns)
	require.Equal(t, 36, defaults.QuarantineHours)
	require.Equal(t, service.OpenAIOAuthOverloadActionShadow, defaults.Action)
	require.True(t, defaults.NotifyLarkEnabled)
	require.Empty(t, defaults.NotifyLarkWebhookURL)
	require.False(t, defaults.NotifyLarkWebhookConfigured)
	require.Equal(t, 30, defaults.AlertCooldownMinutes)

	// 2. PUT with custom HTTPS webhook stores raw URL in DB and returns masked URL in response.
	rawWebhook := "https://open.feishu.cn/open-apis/bot/v2/hook/abcdef12-3456-7890-abcd-ef1234567890"
	putRec := doOpenAIOAuthOverloadQuarantinePut(t, h, map[string]any{
		"oauth_same_account_retry_max":      0,
		"feed_sticky_escape":                true,
		"include_route_rate_limit_exceeded": false,
		"enabled":                           true,
		"window_seconds":                    240,
		"min_samples":                       15,
		"overload_rate_threshold":           0.25,
		"consecutive_overload_limit":        5,
		"exclude_model_patterns":            []string{"luna", "preview"},
		"quarantine_hours":                  48,
		"action":                            "disable_schedulable",
		"notify_lark_enabled":               true,
		"notify_lark_webhook_url":           rawWebhook,
		"alert_cooldown_minutes":            45,
	})
	require.Equal(t, http.StatusOK, putRec.Code, putRec.Body.String())
	require.NotContains(t, putRec.Body.String(), "abcdef12-3456-7890-abcd-ef1234567890")
	updated := decodeOpenAIOAuthOverloadQuarantineResp(t, putRec)
	require.Equal(t, 0, updated.OAuthSameAccountRetryMax)
	require.True(t, updated.FeedStickyEscape)
	require.False(t, updated.IncludeRouteRateLimitExceeded)
	require.True(t, updated.Enabled)
	require.True(t, updated.NotifyLarkWebhookConfigured)
	require.Equal(t, service.MaskLarkWebhookURL(rawWebhook), updated.NotifyLarkWebhookURL)

	// 3. Re-submitting the unchanged masked URL preserves the stored secret URL!
	putMaskedRec := doOpenAIOAuthOverloadQuarantinePut(t, h, map[string]any{
		"action":                  "shadow",
		"notify_lark_webhook_url": updated.NotifyLarkWebhookURL,
	})
	require.Equal(t, http.StatusOK, putMaskedRec.Code, putMaskedRec.Body.String())
	putMasked := decodeOpenAIOAuthOverloadQuarantineResp(t, putMaskedRec)
	require.False(t, putMasked.IncludeRouteRateLimitExceeded, "omitting include_route_rate_limit_exceeded in partial PUT must preserve existing value")
	storedRaw := repo.values[service.SettingKeyOpenAIOAuthOverloadQuarantineSettings]
	require.Contains(t, storedRaw, rawWebhook)

	// 4. Clearing notify_lark_webhook_url to "" reverts to global ops_lark_notification_config.
	clearRec := doOpenAIOAuthOverloadQuarantinePut(t, h, map[string]any{
		"notify_lark_webhook_url": "",
	})
	require.Equal(t, http.StatusOK, clearRec.Code)
	cleared := decodeOpenAIOAuthOverloadQuarantineResp(t, clearRec)
	require.Empty(t, cleared.NotifyLarkWebhookURL)
	require.False(t, cleared.NotifyLarkWebhookConfigured)
}

func TestOpenAIOAuthOverloadQuarantineSettings_ValidationAndSSRFRejections(t *testing.T) {
	cases := []struct {
		name    string
		payload map[string]any
	}{
		{"retry_max_below_minus_1", map[string]any{"oauth_same_account_retry_max": -2}},
		{"retry_max_above_cap", map[string]any{"oauth_same_account_retry_max": 99}},
		{"window_too_small", map[string]any{"window_seconds": 5}},
		{"window_too_large", map[string]any{"window_seconds": 9999}},
		{"min_samples_zero", map[string]any{"min_samples": 0}},
		{"rate_threshold_zero", map[string]any{"overload_rate_threshold": 0}},
		{"rate_threshold_negative", map[string]any{"overload_rate_threshold": -0.1}},
		{"rate_threshold_above_one", map[string]any{"overload_rate_threshold": 1.01}},
		{"consecutive_negative", map[string]any{"consecutive_overload_limit": -1}},
		{"quarantine_hours_zero", map[string]any{"quarantine_hours": 0}},
		{"invalid_action", map[string]any{"action": "delete_account"}},
		{"cooldown_zero", map[string]any{"alert_cooldown_minutes": 0}},
		{"webhook_http_rejected", map[string]any{"notify_lark_webhook_url": "http://open.feishu.cn/open-apis/bot/v2/hook/abc"}},
		{"webhook_localhost_rejected", map[string]any{"notify_lark_webhook_url": "https://localhost/hook/abc"}},
		{"webhook_localhost_trailing_dot_rejected", map[string]any{"notify_lark_webhook_url": "https://localhost./hook/abc"}},
		{"webhook_loopback_ip_rejected", map[string]any{"notify_lark_webhook_url": "https://127.0.0.1/hook/abc"}},
		{"webhook_private_ip_rejected", map[string]any{"notify_lark_webhook_url": "https://10.0.0.5/hook/abc"}},
		{"webhook_ipv6_zone_id_rejected", map[string]any{"notify_lark_webhook_url": "https://[fe80::1%25eth0]/hook/abc"}},
		{"webhook_metadata_ip_rejected", map[string]any{"notify_lark_webhook_url": "https://169.254.169.254/latest/meta-data"}},
		{"webhook_metadata_host_rejected", map[string]any{"notify_lark_webhook_url": "https://metadata.google.internal/computeMetadata/v1/"}},
		{"webhook_metadata_host_trailing_dot_rejected", map[string]any{"notify_lark_webhook_url": "https://metadata.google.internal./computeMetadata/v1/"}},
		{"webhook_userinfo_rejected", map[string]any{"notify_lark_webhook_url": "https://user:pass@open.feishu.cn/hook/abc"}},
		{"webhook_invalid_mask_rejected", map[string]any{"notify_lark_webhook_url": "https://open.feishu.cn/open-apis/bot/v2/hook/fake****mask"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newOpenAIOAuthOverloadQuarantineTestHandler(t)
			rec := doOpenAIOAuthOverloadQuarantinePut(t, h, tc.payload)
			require.Equal(t, http.StatusBadRequest, rec.Code, "body=%s", rec.Body.String())
		})
	}
}

func TestOpenAIOAuthOverloadQuarantineSettings_RepoFailureReturns500(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &errorHandlingRuleFailingSetRepoStub{
		panelRateLimitHandlerRepoStub: &panelRateLimitHandlerRepoStub{values: map[string]string{}},
		setErr:                        errors.New("pg write failed: dsn=postgres://secret@db"),
	}
	svc := service.NewSettingService(repo, &config.Config{})
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)

	rec := doOpenAIOAuthOverloadQuarantinePut(t, h, map[string]any{"enabled": true})
	require.GreaterOrEqual(t, rec.Code, http.StatusInternalServerError)
	require.NotContains(t, rec.Body.String(), "postgres://")
}
