package service

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/payloadspool"
	"github.com/gin-gonic/gin"
)

// recordPayloadCaptureUpstreamHeaders 把本次上游尝试的响应头交给请求原文留存（#384）。
//
// 只有命中留存采样且开启了头采集的请求，PayloadCaptureMiddleware 才会在 gin.Context 里放
// collector；其余请求这里只是一次 map 查找，不拷贝任何头。collector 内部先脱敏再保存。
// 没拿到响应（网络错误、超时）的尝试不记录：那种情况没有响应头可看，错误信息在 upstream_errors 里。
func recordPayloadCaptureUpstreamHeaders(c *gin.Context, accountID int64, resp *http.Response) {
	if c == nil || resp == nil {
		return
	}
	v, ok := c.Get(payloadspool.UpstreamHeaderCollectorKey)
	if !ok {
		return
	}
	collector, _ := v.(*payloadspool.UpstreamHeaderCollector)
	collector.Add(accountID, resp.StatusCode, resp.Header)
}
