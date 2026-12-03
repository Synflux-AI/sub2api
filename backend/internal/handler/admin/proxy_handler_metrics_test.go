package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/pkg/proxymetrics"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestListProxiesIncludesRuntimeMetrics(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const proxyID int64 = 9901
	collector := proxymetrics.DefaultCollector()
	t.Cleanup(func() { collector.RemoveProxy(proxyID) })
	collector.RegisterProxyURL(proxyID, "http://proxy.example.com:8080")
	collector.RecordTX(proxyID, 2048)
	collector.RecordRX(proxyID, 4096)
	collector.AcquireConn(proxyID)
	defer collector.ReleaseConn(proxyID)
	collector.RecordUploadLatency(proxyID, 120_000_000) // 120ms

	svc := newStubAdminService()
	svc.proxyCounts = []service.ProxyWithAccountCount{{
		Proxy: service.Proxy{
			ID:       proxyID,
			Name:     "metrics-proxy",
			Protocol: "http",
			Host:     "proxy.example.com",
			Port:     8080,
			Status:   service.StatusActive,
		},
		AccountCount: 1,
	}}

	router := gin.New()
	router.GET("/api/v1/admin/proxies", NewProxyHandler(svc).List)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/proxies", nil))
	require.Equal(t, http.StatusOK, w.Code)

	var body struct {
		Data struct {
			Items []struct {
				ID                int64  `json:"id"`
				ActiveConns       int64  `json:"active_conns"`
				TxBytes           int64  `json:"tx_bytes"`
				RxBytes           int64  `json:"rx_bytes"`
				TxBps             int64  `json:"tx_bps"`
				UploadP50Ms       *int64 `json:"upload_p50_ms"`
				UploadSampleCount int64  `json:"upload_sample_count"`
			} `json:"items"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Data.Items, 1)
	item := body.Data.Items[0]
	assert.Equal(t, proxyID, item.ID)
	assert.Equal(t, int64(1), item.ActiveConns)
	assert.Equal(t, int64(2048), item.TxBytes)
	assert.Equal(t, int64(4096), item.RxBytes)
	assert.GreaterOrEqual(t, item.TxBps, int64(2048))
	assert.Equal(t, int64(1), item.UploadSampleCount)
	require.NotNil(t, item.UploadP50Ms)
	assert.Equal(t, int64(120), *item.UploadP50Ms)
}

func TestGetStatsIncludesRuntimeMetrics(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const proxyID int64 = 9902
	collector := proxymetrics.DefaultCollector()
	t.Cleanup(func() { collector.RemoveProxy(proxyID) })
	collector.RecordRX(proxyID, 512)

	router := gin.New()
	router.GET("/api/v1/admin/proxies/:id/stats", NewProxyHandler(newStubAdminService()).GetStats)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/proxies/9902/stats", nil))
	require.Equal(t, http.StatusOK, w.Code)

	var body struct {
		Data struct {
			RxBytes int64 `json:"rx_bytes"`
			RxBps   int64 `json:"rx_bps"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, int64(512), body.Data.RxBytes)
	assert.GreaterOrEqual(t, body.Data.RxBps, int64(512))
}
