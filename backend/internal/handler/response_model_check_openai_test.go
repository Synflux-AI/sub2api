package handler

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 后置校验中途拦截：服务层已写过协议内错误事件，handler 不得补写，也不计入账号调度失败。
func TestOpenAIResponseModelCheckAbortedIsCommunicatedAndAccountNeutral(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Header("Content-Type", "text/event-stream")
	writerSizeBeforeForward := service.OpenAICompactKeepaliveAdjustedWrittenSize(c)
	_, _ = c.Writer.WriteString("data: {}\n\n")

	err := fmt.Errorf("wrapped: %w", service.ErrResponseModelCheckAborted)
	require.True(t, openAIForwardErrorAlreadyCommunicated(c, writerSizeBeforeForward, service.ErrResponseModelCheckAborted))
	require.False(t, shouldReportOpenAIHTTPAccountFailure(c, service.ErrResponseModelCheckAborted))
	require.False(t, shouldReportOpenAIHTTPAccountFailure(c, err))
}

// 后置校验换号错误：只写过心跳仍可换号；即使写出字节未被记为心跳，
// SafeToFailoverAfterWrite 也保证换号（chat completions handler 现与此同口径）。不向调度器上报失败。
func TestOpenAIResponseModelCheckFailoverAllowedAfterHeartbeat(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	writerSizeBeforeForward := service.OpenAICompactKeepaliveAdjustedWrittenSize(c)
	c.Header("Content-Type", "text/event-stream")
	n, _ := c.Writer.WriteString(":\n\n")
	service.RecordOpenAIStreamKeepaliveBytes(c, n)

	failoverErr := &service.UpstreamFailoverError{
		StatusCode:               502,
		ScheduleFailureReported:  true,
		SafeToFailoverAfterWrite: true,
		Stage:                    service.GatewayFailureStageResponseModelCheck,
	}
	require.True(t, openAIForwardMayFailover(c, writerSizeBeforeForward, failoverErr))
	_, _ = c.Writer.WriteString(": untracked\n\n")
	require.True(t, openAIForwardMayFailover(c, writerSizeBeforeForward, failoverErr))
	require.False(t, failoverErr.ShouldReportAccountScheduleFailure())
}
