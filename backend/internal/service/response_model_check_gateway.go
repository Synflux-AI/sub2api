package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// responseModelViolationFromError 取出流式循环返回的后置校验拦截；不是后置校验时返回 nil。
func responseModelViolationFromError(err error) *ResponseModelViolation {
	var violationErr *ResponseModelViolationError
	if err == nil || !errors.As(err, &violationErr) {
		return nil
	}
	return violationErr.Violation
}

// handleAnthropicPassthroughStreamResponseModelViolation 处置 Anthropic API Key 直通流式里的后置校验拦截。
// handled=false 表示 err 不是后置校验，调用方继续原有错误处理。
//
// outputStarted 由调用方按直通路径的口径给出（semanticEventForwarded：本机心跳与上游 ping
// 不算语义输出）。message_start 在写给客户端之前判定，通常走换号；已交付语义内容时写
// Anthropic event:error 并结束，部分用量照常落库、免收客户费用。
func handleAnthropicPassthroughStreamResponseModelViolation(c *gin.Context, resp *http.Response, streamResult *streamingResult, err error, outputStarted bool, originalModel, upstreamModel string, startTime time.Time) (*ForwardResult, error, bool) {
	v := responseModelViolationFromError(err)
	if v == nil {
		return nil, nil, false
	}
	action, failoverErr := ResolveResponseModelViolation(c, v, outputStarted)
	if action == ResponseModelCheckFailover {
		return nil, failoverErr, true
	}
	status, message := ResponseModelCheckBlockStatusAndMessage()
	writeGatewayErrorResponse(c, status, "api_error", message)
	return partialStreamUsageResult(c, resp, streamResult, originalModel, upstreamModel, startTime, ErrResponseModelCheckAborted), ErrResponseModelCheckAborted, true
}

// finishAnthropicCompatResponseModelViolation 是 Anthropic 上游经 Chat Completions / Responses
// 兼容入口流式转发时的后置校验收尾：未交付语义内容时返回换号错误；否则由 writeAbort 写出
// 协议内终止错误（Chat 错误帧 / response.failed），返回已观测到的部分用量（免收客户费用）。
// 与 finishAnthropicCompatStreamFailure 的口径一致：未观测到任何 usage 时结果为 nil。
func finishAnthropicCompatResponseModelViolation(c *gin.Context, v *ResponseModelViolation, outputStarted bool, partial *ForwardResult, writeAbort func(status int, message string)) (*ForwardResult, error) {
	action, failoverErr := ResolveResponseModelViolation(c, v, outputStarted)
	switch action {
	case ResponseModelCheckFailover:
		return nil, failoverErr
	case ResponseModelCheckContinue:
		// 流式闸门只交出需要拦截的不一致，走不到这里；保守按正常结果返回。
		return partial, nil
	}
	status, message := ResponseModelCheckBlockStatusAndMessage()
	writeAbort(status, message)
	if partial == nil || !partial.Usage.hasObservedTokens() {
		return nil, ErrResponseModelCheckAborted
	}
	return partial, ErrResponseModelCheckAborted
}

// handleAntigravityUpstreamResponseModelViolation 处置 Antigravity 上游透传（Claude 协议）流式里的
// 后置校验拦截，返回交给 ForwardUpstream 的错误：未交付语义内容时为换号错误；否则写出
// Anthropic event:error 后返回 ErrResponseModelCheckAborted；ForwardUpstream 据此带回已观测到的部分用量（免收客户费用）。
func handleAntigravityUpstreamResponseModelViolation(c *gin.Context, cw *antigravityClientWriter, v *ResponseModelViolation, outputStarted bool) error {
	action, failoverErr := ResolveResponseModelViolation(c, v, outputStarted)
	if action == ResponseModelCheckFailover {
		return failoverErr
	}
	status, message := ResponseModelCheckBlockStatusAndMessage()
	payload, _ := json.Marshal(map[string]any{
		"type":  "error",
		"error": map[string]any{"type": "api_error", "message": message},
	})
	MarkOpsStreamError(c, "api_error", message, status)
	cw.Fprintf("event: error\ndata: %s\n\n", payload)
	return ErrResponseModelCheckAborted
}

// handleAntigravityCompatStreamResponseModelViolation 处置 Antigravity Chat Completions / Responses
// 兼容流里的后置校验拦截：未向客户端交付语义内容时返回换号错误；否则用该路径既有的终止错误帧
// （adapter.WriteError）结束，返回 ErrResponseModelCheckAborted；consumeAntigravityCompatResponse 据此带回已观测到的部分用量（免收客户费用）。
func handleAntigravityCompatStreamResponseModelViolation(c *gin.Context, adapter antigravityCompatStreamAdapter, writer *antigravityClientWriter, v *ResponseModelViolation, outputStarted bool) error {
	action, failoverErr := ResolveResponseModelViolation(c, v, outputStarted)
	if action == ResponseModelCheckFailover {
		return failoverErr
	}
	status, message := ResponseModelCheckBlockStatusAndMessage()
	MarkOpsStreamError(c, "api_error", message, status)
	writeAntigravityCompatStreamError(c, adapter, writer, message)
	return ErrResponseModelCheckAborted
}
