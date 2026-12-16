//go:build unit

package admin

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/stretchr/testify/require"
)

// Saving settings is a whole-document PUT. A client that sends only the field it
// cares about must not reset everything else: a payload as small as
// `{"risk_control_enabled":true}` used to clear site_name, after which
// getStringOrDefault rendered the empty value as the built-in default and the
// login page silently changed name.

func TestUpdateSettingsPartialPayloadKeepsUnsentKeys(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeySiteName:         "Example Gateway",
		service.SettingKeySiteSubtitle:     "Example Gateway Platform",
		service.SettingKeySMTPHost:         "smtp.example.com",
		service.SettingKeySMTPFrom:         "noreply@example.com",
		service.SettingKeyTurnstileEnabled: "true",
	})

	rec := doUpdateSettings(t, h, map[string]any{"risk_control_enabled": true}, nil)
	require.Equal(t, http.StatusOK, rec.Code)

	require.Equal(t, "true", repo.values[service.SettingKeyRiskControlEnabled],
		"the field the caller actually sent must be written")

	require.Equal(t, "Example Gateway", repo.values[service.SettingKeySiteName])
	require.Equal(t, "Example Gateway Platform", repo.values[service.SettingKeySiteSubtitle])
	require.Equal(t, "smtp.example.com", repo.values[service.SettingKeySMTPHost])
	require.Equal(t, "noreply@example.com", repo.values[service.SettingKeySMTPFrom])
	require.Equal(t, "true", repo.values[service.SettingKeyTurnstileEnabled])
}

// A full payload keeps whole-document semantics: fields explicitly set to their
// zero value are still cleared.
func TestUpdateSettingsFullPayloadStillClearsSentEmptyFields(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeySiteName: "Example Gateway",
	})

	rec := doUpdateSettings(t, h, map[string]any{"site_name": ""}, nil)
	require.Equal(t, http.StatusOK, rec.Code)

	require.Equal(t, "", repo.values[service.SettingKeySiteName],
		"an explicitly sent empty value is a deliberate clear, not an omission")
}

// smtp_from_email is the one request field whose JSON name differs from its
// setting key; the alias keeps it from being treated as always-omitted.
func TestUpdateSettingsSMTPFromAliasIsWritable(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeySMTPFrom: "old@example.com",
	})

	rec := doUpdateSettings(t, h, map[string]any{"smtp_from_email": "new@example.com"}, nil)
	require.Equal(t, http.StatusOK, rec.Code)

	require.Equal(t, "new@example.com", repo.values[service.SettingKeySMTPFrom])
}

func TestUpdateSettingsGrokDefaultBaseURLModeIsWritable(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeyGrokDefaultBaseURLMode: service.GrokDefaultBaseURLModeCLI,
	})

	rec := doUpdateSettings(t, h, map[string]any{
		"grok_default_base_url_mode": service.GrokDefaultBaseURLModeEUWest1,
	}, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, service.GrokDefaultBaseURLModeEUWest1, repo.values[service.SettingKeyGrokDefaultBaseURLMode])
}

func TestUpdateSettingsTTFTTogglesAreWritableAndPreserveUnsentValue(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeySchedulingTTFTMonitorEnabled: "false",
		service.SettingKeySchedulingTTFTDegradeEnabled: "true",
	})

	rec := doUpdateSettings(t, h, map[string]any{
		"scheduling_ttft_monitor_enabled": true,
	}, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "true", repo.values[service.SettingKeySchedulingTTFTMonitorEnabled])
	require.Equal(t, "true", repo.values[service.SettingKeySchedulingTTFTDegradeEnabled],
		"an omitted TTFT toggle must retain its stored value")
}

func TestUpdateSettingsRejectsTwoCaptchaProviders(t *testing.T) {
	h, _ := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeyTurnstileEnabled:   "true",
		service.SettingKeyTurnstileSiteKey:   "site-key",
		service.SettingKeyTurnstileSecretKey: "turnstile-secret",
	})

	rec := doUpdateSettings(t, h, map[string]any{
		"turnstile_enabled":                true,
		"turnstile_site_key":               "site-key",
		"turnstile_secret_key":             "turnstile-secret",
		"tencent_captcha_enabled":          true,
		"tencent_captcha_app_id":           "123456789",
		"tencent_captcha_app_secret_key":   "app-secret",
		"tencent_captcha_cloud_secret_id":  "cloud-secret-id",
		"tencent_captcha_cloud_secret_key": "cloud-secret-key",
	}, nil)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "cannot be enabled at the same time")
}

func TestUpdateSettingsRequiresFourTencentCaptchaCredentialsWhenEnabled(t *testing.T) {
	h, _ := newStepUpSwitchTestHandler(t, map[string]string{})

	rec := doUpdateSettings(t, h, map[string]any{
		"tencent_captcha_enabled": true,
		"tencent_captcha_app_id":  "123456789",
	}, nil)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "AppSecretKey")
}

func TestUpdateSettingsRetainsStoredTencentCaptchaCredentialsWhenInputsEmpty(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeyTencentCaptchaAppSecretKey:   "stored-app-secret",
		service.SettingKeyTencentCaptchaCloudSecretID:  "stored-cloud-secret-id",
		service.SettingKeyTencentCaptchaCloudSecretKey: "stored-cloud-secret-key",
	})

	rec := doUpdateSettings(t, h, map[string]any{
		"tencent_captcha_enabled":          true,
		"tencent_captcha_app_id":           "123456789",
		"tencent_captcha_app_secret_key":   "",
		"tencent_captcha_cloud_secret_id":  "",
		"tencent_captcha_cloud_secret_key": "",
	}, nil)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "stored-app-secret", repo.values[service.SettingKeyTencentCaptchaAppSecretKey])
	require.Equal(t, "stored-cloud-secret-id", repo.values[service.SettingKeyTencentCaptchaCloudSecretID])
	require.Equal(t, "stored-cloud-secret-key", repo.values[service.SettingKeyTencentCaptchaCloudSecretKey])
}

// 天御站点决定前端加载哪个 SDK 与服务端打哪个接入点，两端必须一致。
// 部分载荷把它重置回中国站，会让已配国际站的部署在下一次任意保存后整体失效。
func TestUpdateSettingsPartialPayloadKeepsTencentCaptchaRegion(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeyTencentCaptchaRegion: service.TencentCaptchaRegionINTL,
	})

	rec := doUpdateSettings(t, h, map[string]any{"risk_control_enabled": true}, nil)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, service.TencentCaptchaRegionINTL,
		repo.values[service.SettingKeyTencentCaptchaRegion])
}

func TestUpdateSettingsNormalizesUnknownTencentCaptchaRegion(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeyTencentCaptchaRegion: service.TencentCaptchaRegionINTL,
	})

	rec := doUpdateSettings(t, h, map[string]any{"tencent_captcha_region": "sgp"}, nil)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, service.TencentCaptchaRegionCN,
		repo.values[service.SettingKeyTencentCaptchaRegion],
		"未知站点必须落回中国站，不能写入无法识别的值")
}

func TestUpdateSettingsWritesTencentCaptchaRegionWhenSent(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{})

	rec := doUpdateSettings(t, h, map[string]any{"tencent_captcha_region": "intl"}, nil)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, service.TencentCaptchaRegionINTL,
		repo.values[service.SettingKeyTencentCaptchaRegion])
}

func TestUpdateSettingsValidatesTencentCaptchaAppIDWhenEnabledFlagIsOmitted(t *testing.T) {
	h, _ := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeyTencentCaptchaEnabled:        "true",
		service.SettingKeyTencentCaptchaAppID:          "123456789",
		service.SettingKeyTencentCaptchaAppSecretKey:   "stored-app-secret",
		service.SettingKeyTencentCaptchaCloudSecretID:  "stored-cloud-secret-id",
		service.SettingKeyTencentCaptchaCloudSecretKey: "stored-cloud-secret-key",
	})

	rec := doUpdateSettings(t, h, map[string]any{
		"tencent_captcha_app_id": "not-a-number",
	}, nil)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "positive integer")
}

// subscription_enabled is an opt-out switch: an explicit false is written as-is,
// and a later payload that omits the field keeps the stored value.
func TestUpdateSettingsSubscriptionEnabledIsWritableAndKeptWhenOmitted(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeySubscriptionEnabled: "true",
	})

	rec := doUpdateSettings(t, h, map[string]any{"subscription_enabled": false}, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "false", repo.values[service.SettingKeySubscriptionEnabled])

	rec = doUpdateSettings(t, h, map[string]any{"site_name": "Example Gateway"}, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "false", repo.values[service.SettingKeySubscriptionEnabled],
		"a payload without subscription_enabled must not flip the stored value back to true")
}

func TestUpdateSettingsPartialPayloadKeepsUnsentEmailHTTPFields(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeyEmailTransport:     service.EmailTransportHTTP,
		service.SettingKeyEmailHTTPBaseURL:   "https://mail.example.com/gateway",
		service.SettingKeyEmailHTTPAccountID: "default",
		service.SettingKeyEmailHTTPToken:     "stored-http-token",
		service.SettingKeySMTPFrom:           "noreply@example.com",
	})

	rec := doUpdateSettings(t, h, map[string]any{"risk_control_enabled": true}, nil)
	require.Equal(t, http.StatusOK, rec.Code)

	require.Equal(t, service.EmailTransportHTTP, repo.values[service.SettingKeyEmailTransport])
	require.Equal(t, "https://mail.example.com/gateway", repo.values[service.SettingKeyEmailHTTPBaseURL])
	require.Equal(t, "default", repo.values[service.SettingKeyEmailHTTPAccountID])
	require.Equal(t, "stored-http-token", repo.values[service.SettingKeyEmailHTTPToken])
	require.Equal(t, "noreply@example.com", repo.values[service.SettingKeySMTPFrom])
	require.NotContains(t, rec.Body.String(), "stored-http-token")
}

func TestUpdateSettingsHTTPTransportNormalizesAndRetainsTokenWhenEmpty(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeySMTPHost:       "smtp.example.com",
		service.SettingKeySMTPFrom:       "old@example.com",
		service.SettingKeySMTPFromName:   "OldSender",
		service.SettingKeyEmailHTTPToken: "stored-http-token",
	})

	// 1. 切换到 HTTP 通道时，更新发件人字段不应被旧 smtp_host 保护逻辑覆盖，空白 token 保留旧值。
	rec := doUpdateSettings(t, h, map[string]any{
		"email_transport":       " HTTP ",
		"email_http_base_url":   "https://mail.example.com/gateway",
		"email_http_account_id": "acct-1",
		"email_http_token":      "",
		"smtp_from_email":       "new@example.com",
		"smtp_from_name":        "NewSender",
	}, nil)
	require.Equal(t, http.StatusOK, rec.Code)

	require.Equal(t, service.EmailTransportHTTP, repo.values[service.SettingKeyEmailTransport])
	require.Equal(t, "https://mail.example.com/gateway", repo.values[service.SettingKeyEmailHTTPBaseURL])
	require.Equal(t, "acct-1", repo.values[service.SettingKeyEmailHTTPAccountID])
	require.Equal(t, "stored-http-token", repo.values[service.SettingKeyEmailHTTPToken])
	require.Equal(t, "new@example.com", repo.values[service.SettingKeySMTPFrom])
	require.Equal(t, "NewSender", repo.values[service.SettingKeySMTPFromName])
	require.Equal(t, "smtp.example.com", repo.values[service.SettingKeySMTPHost])
	require.Contains(t, rec.Body.String(), `"email_http_token_configured":true`)
	require.NotContains(t, rec.Body.String(), "stored-http-token")

	// 2. 非法 email_transport 值应落回 smtp。
	rec = doUpdateSettings(t, h, map[string]any{
		"email_transport": "invalid-transport",
	}, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, service.EmailTransportSMTP, repo.values[service.SettingKeyEmailTransport])
}

func TestDiffSettingsIncludesEmailHTTPFieldsWithoutExposingToken(t *testing.T) {
	before := &service.SystemSettings{
		EmailTransport:     service.EmailTransportSMTP,
		EmailHTTPBaseURL:   "",
		EmailHTTPAccountID: "",
	}
	after := &service.SystemSettings{
		EmailTransport:     service.EmailTransportHTTP,
		EmailHTTPBaseURL:   "https://mail.example.com/gateway",
		EmailHTTPAccountID: "default",
	}
	changed := diffSettings(before, after, &service.AuthSourceDefaultSettings{}, &service.AuthSourceDefaultSettings{}, UpdateSettingsRequest{
		EmailHTTPToken: "secret-token",
	})
	require.Contains(t, changed, "email_transport")
	require.Contains(t, changed, "email_http_base_url")
	require.Contains(t, changed, "email_http_account_id")
	require.Contains(t, changed, "email_http_token")
	require.NotContains(t, changed, "secret-token")
}

func TestUpdateSettingsConfirmationBrand(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{})
	const image = "data:image/svg+xml;base64,PHN2Zy8+"
	rec := doUpdateSettings(t, h, map[string]any{"confirmation_wordmark": image, "confirmation_color": "#123ABC"}, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "#123ABC")
	require.Equal(t, http.StatusOK, doUpdateSettings(t, h, map[string]any{"site_name": "Example"}, nil).Code)
	for _, payload := range []map[string]any{
		{"confirmation_color": "#ffffff"}, {"confirmation_color": "#123456;display:none"},
		{"confirmation_wordmark": "https://example.com/logo.png"},
	} {
		require.Equal(t, http.StatusBadRequest, doUpdateSettings(t, h, payload, nil).Code)
	}
	require.Equal(t, image, repo.values[service.SettingKeyConfirmationWordmark])
	require.Equal(t, "#123ABC", repo.values[service.SettingKeyConfirmationColor])
	rec = doUpdateSettings(t, h, map[string]any{"confirmation_wordmark": "", "confirmation_color": ""}, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Empty(t, repo.values[service.SettingKeyConfirmationWordmark])
	require.Empty(t, repo.values[service.SettingKeyConfirmationColor])
}
