//go:build unit

package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/payloadspool"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRecordPayloadCaptureUpstreamHeaders(t *testing.T) {
	// 没有 collector（未命中采样 / 未开启）、nil ctx、nil resp 都是空操作
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	recordPayloadCaptureUpstreamHeaders(c, 1, &http.Response{StatusCode: 200, Header: http.Header{"A": {"b"}}})
	recordPayloadCaptureUpstreamHeaders(nil, 1, &http.Response{StatusCode: 200})
	recordPayloadCaptureUpstreamHeaders(c, 1, nil)
	_, ok := c.Get(payloadspool.UpstreamHeaderCollectorKey)
	require.False(t, ok)

	col := payloadspool.NewUpstreamHeaderCollector(nil)
	c.Set(payloadspool.UpstreamHeaderCollectorKey, col)
	recordPayloadCaptureUpstreamHeaders(c, 42, nil) // 传输层失败没有响应头，不记录
	recordPayloadCaptureUpstreamHeaders(c, 42, &http.Response{StatusCode: 503, Header: http.Header{"Retry-After": {"1"}, "X-Api-Key": {"k"}}})

	var got []struct {
		Attempt   int                 `json:"attempt"`
		AccountID int64               `json:"account_id"`
		Status    int                 `json:"status"`
		Headers   map[string][]string `json:"headers"`
	}
	require.NoError(t, json.Unmarshal(col.Encode(), &got))
	require.Len(t, got, 1)
	require.Equal(t, 1, got[0].Attempt)
	require.Equal(t, int64(42), got[0].AccountID)
	require.Equal(t, 503, got[0].Status)
	require.Equal(t, []string{"1"}, got[0].Headers["retry-after"])
	require.Equal(t, []string{payloadspool.RedactedValue}, got[0].Headers["x-api-key"])

	// 类型不对的值不 panic
	c.Set(payloadspool.UpstreamHeaderCollectorKey, "not-a-collector")
	recordPayloadCaptureUpstreamHeaders(c, 1, &http.Response{StatusCode: 200})
}
