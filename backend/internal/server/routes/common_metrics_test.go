package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/pkg/proxymetrics"
)

func TestMetricsRouteExportsProxyMetricsWithoutCredentials(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const proxyID int64 = 9903
	collector := proxymetrics.DefaultCollector()
	t.Cleanup(func() { collector.RemoveProxy(proxyID) })
	collector.RegisterProxyURL(proxyID, "socks5h://user:secret@proxy.example.com:1080")
	collector.RecordTX(proxyID, 1024)
	collector.RecordUploadLatency(proxyID, 80_000_000)

	router := gin.New()
	RegisterCommonRoutes(router)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "text/plain")

	body := w.Body.String()
	assert.Contains(t, body, `sub2api_proxy_tx_bytes_total{proxy_id="9903"} 1024`)
	assert.Contains(t, body, `sub2api_proxy_upload_p95_ms{proxy_id="9903"}`)
	assert.NotContains(t, body, "secret")
	assert.NotContains(t, body, "proxy.example.com")
	assert.False(t, strings.Contains(body, "user:"))
}
