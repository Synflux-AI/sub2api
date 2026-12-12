//go:build unit

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/payloadspool"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newPayloadCaptureHandlerTest(t *testing.T) (*SettingHandler, *panelRateLimitHandlerRepoStub) {
	t.Helper()
	return newPanelRateLimitHandlerTest(t, map[string]string{})
}

func doPayloadCaptureRequest(t *testing.T, h *SettingHandler, method string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, "/api/v1/admin/settings/payload-capture", reader)
	c.Request.Header.Set("Content-Type", "application/json")
	if method == http.MethodGet {
		h.GetPayloadCaptureSettings(c)
	} else {
		h.UpdatePayloadCaptureSettings(c)
	}
	return rec
}

func TestPayloadCaptureSettingsGetReturnsDefaultsBoundsStats(t *testing.T) {
	h, _ := newPayloadCaptureHandlerTest(t)

	rec := doPayloadCaptureRequest(t, h, http.MethodGet, nil)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Data struct {
			Settings     service.PayloadCaptureSettings `json:"settings"`
			Bounds       service.PayloadCaptureBounds   `json:"bounds"`
			Stats        payloadspool.StatsSnapshot     `json:"stats"`
			SpoolDir     string                         `json:"spool_dir"`
			MaxLineBytes int64                          `json:"max_line_bytes"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, service.DefaultPayloadCaptureSettings(), resp.Data.Settings)
	require.Equal(t, service.PayloadCaptureSettingBounds(), resp.Data.Bounds)
	require.Equal(t, payloadspool.DefaultDir, resp.Data.SpoolDir)
	require.EqualValues(t, payloadspool.MaxLineBytes, resp.Data.MaxLineBytes)
	// 服务为 nil 时 stats 为零快照，五个丢弃原因键仍然齐全。
	require.Len(t, resp.Data.Stats.Dropped, 5)
}

func TestPayloadCaptureSettingsPutOutOfRange400(t *testing.T) {
	h, repo := newPayloadCaptureHandlerTest(t)
	body := service.DefaultPayloadCaptureSettings()
	body.SamplePercent = 0

	rec := doPayloadCaptureRequest(t, h, http.MethodPut, body)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Empty(t, repo.values, "越界请求不得写库")
}

func TestPayloadCaptureSettingsPutInvalidJSON400(t *testing.T) {
	h, repo := newPayloadCaptureHandlerTest(t)
	rec := doPayloadCaptureRequest(t, h, http.MethodPut, "not-an-object")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Empty(t, repo.values)
}

type captureLogHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (l *captureLogHandler) Enabled(context.Context, slog.Level) bool { return true }
func (l *captureLogHandler) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, r)
	return nil
}
func (l *captureLogHandler) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *captureLogHandler) WithGroup(string) slog.Handler      { return l }

func (l *captureLogHandler) auditChanged() ([]string, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	n := 0
	for _, r := range l.records {
		if r.Message != "settings updated" {
			continue
		}
		n++
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "changed" {
				if v, ok := a.Value.Any().([]string); ok {
					out = v
				}
			}
			return true
		})
	}
	return out, n
}

func TestPayloadCaptureSettingsPutPersistsAndAudits(t *testing.T) {
	h, repo := newPayloadCaptureHandlerTest(t)
	logs := &captureLogHandler{}
	prev := slog.Default()
	slog.SetDefault(slog.New(logs))
	t.Cleanup(func() { slog.SetDefault(prev) })

	body := service.DefaultPayloadCaptureSettings()
	body.Enabled = true
	body.RetentionDays = 14

	rec := doPayloadCaptureRequest(t, h, http.MethodPut, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "true", repo.values[service.SettingKeyPayloadCaptureEnabled])
	require.Equal(t, "14", repo.values[service.SettingKeyPayloadCaptureRetentionDays])

	changed, n := logs.auditChanged()
	require.Equal(t, 1, n)
	require.Equal(t, []string{service.SettingKeyPayloadCaptureEnabled, service.SettingKeyPayloadCaptureRetentionDays}, changed)
	require.Equal(t, "payload_capture_enabled", changed[0])

	// 再次提交相同内容：无变更则不输出审计日志。
	rec = doPayloadCaptureRequest(t, h, http.MethodPut, body)
	require.Equal(t, http.StatusOK, rec.Code)
	_, n = logs.auditChanged()
	require.Equal(t, 1, n)

	// GET 回显新值。
	rec = doPayloadCaptureRequest(t, h, http.MethodGet, nil)
	require.True(t, strings.Contains(rec.Body.String(), `"retention_days":14`))
}

func TestPayloadCaptureSettingsPutKeepsOmittedHeaderFields(t *testing.T) {
	h, repo := newPayloadCaptureHandlerTest(t)
	body := service.DefaultPayloadCaptureSettings()
	body.HeadersEnabled = false
	body.RedactHeaders = "X-Vendor-Sig"
	body.PreserveInlineBase64 = true
	rec := doPayloadCaptureRequest(t, h, http.MethodPut, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "false", repo.values[service.SettingKeyPayloadCaptureHeadersEnabled])
	require.Equal(t, "x-vendor-sig", repo.values[service.SettingKeyPayloadCaptureRedactHeaders])
	require.Equal(t, "true", repo.values[service.SettingKeyPayloadCapturePreserveInlineBase64])

	// 老版本前端只提交 #352 的 9 个字段：头采集配置保持原值，不被清成零值。
	legacy := map[string]any{
		"enabled": true, "sample_percent": 50,
		"max_request_body_bytes": body.MaxRequestBodyBytes, "max_response_body_bytes": body.MaxResponseBodyBytes,
		"memory_max_bytes": body.MemoryMaxBytes, "spool_max_total_bytes": body.SpoolMaxTotalBytes,
		"spool_max_age_hours": body.SpoolMaxAgeHours, "spool_rotate_bytes": body.SpoolRotateBytes,
		"retention_days": body.RetentionDays,
	}
	rec = doPayloadCaptureRequest(t, h, http.MethodPut, legacy)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "false", repo.values[service.SettingKeyPayloadCaptureHeadersEnabled])
	require.Equal(t, "x-vendor-sig", repo.values[service.SettingKeyPayloadCaptureRedactHeaders])
	require.Equal(t, "50", repo.values[service.SettingKeyPayloadCaptureSamplePercent])
	require.Equal(t, "true", repo.values[service.SettingKeyPayloadCapturePreserveInlineBase64], "老前端不带 #405 字段时保持原值")
}

func TestPayloadCaptureSettingsPutInvalidRedactHeader400(t *testing.T) {
	h, repo := newPayloadCaptureHandlerTest(t)
	body := service.DefaultPayloadCaptureSettings()
	body.RedactHeaders = "bad name:"
	rec := doPayloadCaptureRequest(t, h, http.MethodPut, body)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Empty(t, repo.values)
}
