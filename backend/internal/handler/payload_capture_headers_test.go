//go:build unit

package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/payloadspool"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type payloadCaptureUpstreamAttempt struct {
	Attempt   int                 `json:"attempt"`
	AccountID int64               `json:"account_id"`
	Status    int                 `json:"status"`
	Headers   map[string][]string `json:"headers"`
}

func rowHeaderObject(t *testing.T, row map[string]any, key string) map[string][]string {
	t.Helper()
	var m map[string][]string
	require.NoError(t, json.Unmarshal([]byte(rowString(t, row, key)), &m))
	return m
}

func TestPayloadCaptureRecordsRedactedHeaders(t *testing.T) {
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.RedactHeaders = "X-Vendor-Sig" })
	r := newPayloadCaptureRouter(env, payloadCapturePreread())
	r.POST("/v1/messages", func(c *gin.Context) {
		// 转发层会改写入站头（换凭据、加 beta）：留存的必须是客户端原始头。
		c.Request.Header.Set("X-Api-Key", "upstream-credential")
		c.Request.Header.Set("Anthropic-Beta", "rewritten")

		v, ok := c.Get(payloadspool.UpstreamHeaderCollectorKey)
		require.True(t, ok, "开启头采集时应提供上游头 collector")
		col := v.(*payloadspool.UpstreamHeaderCollector)
		col.Add(114, http.StatusTooManyRequests, http.Header{"Retry-After": {"5"}, "Set-Cookie": {"sid=abc"}})
		col.Add(267, http.StatusBadRequest, http.Header{"Request-Id": {"req_up_2"}, "X-Vendor-Sig": {"sig-value"}})

		c.Header("X-Trace-Id", "t-h-1")
		c.Data(http.StatusBadRequest, "application/json", []byte(`{"type":"error"}`))
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"m"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", "sk-client-secret-1234")
	req.Header.Set("Authorization", "Bearer sk-client-secret-1234")
	req.Header.Set("Anthropic-Beta", "context-management-2025-06-27")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	req.Header.Set("User-Agent", "listener")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	rows := env.rows(t)
	require.Len(t, rows, 1)
	row := rows[0]

	reqH := rowHeaderObject(t, row, "request_headers")
	require.Equal(t, []string{"context-management-2025-06-27"}, reqH["anthropic-beta"])
	require.Equal(t, []string{"2023-06-01"}, reqH["anthropic-version"])
	require.Equal(t, []string{"listener"}, reqH["user-agent"])
	require.Equal(t, []string{payloadspool.RedactedValue}, reqH["x-api-key"])
	require.Equal(t, []string{payloadspool.RedactedValue}, reqH["authorization"])

	respH := rowHeaderObject(t, row, "response_headers")
	require.Equal(t, []string{"t-h-1"}, respH["x-trace-id"])
	require.Equal(t, []string{"application/json"}, respH["content-type"])

	var attempts []payloadCaptureUpstreamAttempt
	require.NoError(t, json.Unmarshal([]byte(rowString(t, row, "upstream_response_headers")), &attempts))
	require.Len(t, attempts, 2)
	require.Equal(t, payloadCaptureUpstreamAttempt{Attempt: 1, AccountID: 114, Status: 429,
		Headers: map[string][]string{"retry-after": {"5"}, "set-cookie": {payloadspool.RedactedValue}}}, attempts[0])
	require.Equal(t, int64(267), attempts[1].AccountID)
	require.Equal(t, []string{"req_up_2"}, attempts[1].Headers["request-id"])
	require.Equal(t, []string{payloadspool.RedactedValue}, attempts[1].Headers["x-vendor-sig"], "管理员补充的头名也要脱敏")

	raw, err := json.Marshal(row)
	require.NoError(t, err)
	for _, secret := range []string{"sk-client-secret", "upstream-credential", "sid=abc", "sig-value", "rewritten"} {
		require.NotContains(t, string(raw), secret)
	}
	require.Equal(t, int64(0), env.svc.Writer().Budget().Used())
}

func TestPayloadCaptureHeadersDisabled(t *testing.T) {
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.HeadersEnabled = false })
	r := newPayloadCaptureRouter(env, payloadCapturePreread())
	r.POST("/v1/messages", func(c *gin.Context) {
		_, ok := c.Get(payloadspool.UpstreamHeaderCollectorKey)
		require.False(t, ok, "关闭头采集时不应设置 collector")
		c.Data(http.StatusOK, "application/json", []byte(`{}`))
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{}`))
	req.Header.Set("X-Api-Key", "sk-x")
	r.ServeHTTP(httptest.NewRecorder(), req)

	rows := env.rows(t)
	require.Len(t, rows, 1)
	for _, key := range []string{"request_headers", "response_headers", "upstream_response_headers"} {
		_, ok := rows[0][key]
		require.False(t, ok, "%s 应整个省略", key)
	}
}

func TestPayloadCaptureNoUpstreamAttemptsOmitsField(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	r := newPayloadCaptureRouter(env)
	r.GET("/v1/models", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/models", nil))

	rows := env.rows(t)
	require.Len(t, rows, 1)
	_, ok := rows[0]["upstream_response_headers"]
	require.False(t, ok)
	require.NotEmpty(t, rowString(t, rows[0], "response_headers"))
}
