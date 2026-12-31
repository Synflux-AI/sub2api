package service

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// handleAnthropicStreamResponseModelViolation 处置 Anthropic 原生流式转发里的后置校验拦截。
// handled=false 表示 err 不是后置校验，调用方继续原有错误处理。
//
// message_start 是第一个事件且携带模型，判定发生在它写给客户端之前，绝大多数情况走换号；
// 只写过本机心跳仍可换号。已交付语义内容时写 Anthropic event:error 并结束，
// 部分用量照常落库、免收客户费用（结束原因带 ResponseModelCheckAborted）。
func (s *GatewayService) handleAnthropicStreamResponseModelViolation(c *gin.Context, resp *http.Response, streamResult *streamingResult, err error, writerSizeBeforeStream int, originalModel, mappedModel string, startTime time.Time) (*ForwardResult, error, bool) {
	var violationErr *ResponseModelViolationError
	if err == nil || !errors.As(err, &violationErr) {
		return nil, nil, false
	}
	keepaliveBytes := 0
	if streamResult != nil {
		keepaliveBytes = streamResult.keepaliveBytes
	}
	delivered := streamErrorEventSemanticOutputDelivered(c, writerSizeBeforeStream, keepaliveBytes)
	action, failoverErr := ResolveResponseModelViolation(c, violationErr.Violation, delivered)
	if action == ResponseModelCheckFailover {
		return nil, failoverErr, true
	}
	status, message := ResponseModelCheckBlockStatusAndMessage()
	writeGatewayErrorResponse(c, status, "api_error", message)
	if partial := partialStreamUsageResult(c, resp, streamResult, originalModel, mappedModel, startTime, ErrResponseModelCheckAborted); partial != nil {
		return partial, ErrResponseModelCheckAborted, true
	}
	return nil, ErrResponseModelCheckAborted, true
}
