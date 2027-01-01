package service

import (
	"context"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/pkg/responseoutcome"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

// openAIWSResponseModelCheckCloseReason 是中途拦截后关闭客户端 WS 的原因。配置的提示语已写进
// response.failed 帧；关闭帧有 123 字节上限，这里用固定的短原因。
const openAIWSResponseModelCheckCloseReason = "upstream response model mismatch"

// newOpenAIWSResponseModelObserver 为 WS 一次尝试或一轮创建观测器并挂上后置校验。
//
// WS 路径的观测器按轮隔离、不写入 gin context，因此不经 beginUpstreamResponseModelObservation，
// 在这里单独 arm：账号取自 setOpsSelectedAccount 写入的请求上下文，发送模型在 Observe 时
// 读取 OpsUpstreamModelKey（各路径在本轮发往上游前登记）。
func newOpenAIWSResponseModelObserver(c *gin.Context) *upstreamResponseModelObserver {
	return &upstreamResponseModelObserver{check: armResponseModelCheck(c)}
}

// openAIWSResponseModelCheck 在 WS 路径每次 Observe 之后、本事件写给客户端之前调用。
//   - 没有不一致或仅记录：返回 ResponseModelCheckContinue，照常转发；
//   - 需要拦截且 outputStarted=false：返回 ResponseModelCheckFailover 与换号错误；
//   - 需要拦截且 outputStarted=true：返回 ResponseModelCheckAbort，本轮观测器已标记免单，
//     调用方写 response.failed 后结束并返回 newOpenAIWSResponseModelCheckAbortError()。
func openAIWSResponseModelCheck(c *gin.Context, observer *upstreamResponseModelObserver, outputStarted bool) (ResponseModelCheckAction, *UpstreamFailoverError) {
	if observer == nil || observer.check == nil {
		return ResponseModelCheckContinue, nil
	}
	var violationErr *ResponseModelViolationError
	if !errors.As(responseModelCheckStreamGate(observer), &violationErr) {
		return ResponseModelCheckContinue, nil
	}
	action, failoverErr := ResolveResponseModelViolation(c, violationErr.Violation, outputStarted)
	if action == ResponseModelCheckAbort {
		// Resolve 只标记 gin context 上的观测器；WS 观测器按轮独立，免单标记要落在本轮观测器上。
		observer.check.aborted = true
	}
	return action, failoverErr
}

// buildOpenAIWSResponseModelCheckFailedEvent 生成中途拦截时写给客户端的 response.failed 帧，
// 提示语取后置校验配置。
func buildOpenAIWSResponseModelCheckFailedEvent(responseID, model string) []byte {
	_, message := ResponseModelCheckBlockStatusAndMessage()
	return buildOpenAIWSHTTPBridgeFailedEvent(responseID, model, 0, nil, message)
}

// newOpenAIWSResponseModelCheckAbortError 是客户端 WS 路径中途拦截后返回的错误：本轮
// response.failed 已写出，handler 按关闭错误结束连接；errors.Is(err, ErrResponseModelCheckAborted)
// 成立，handler 据此保留本轮用量（免单）并跳过账号失败上报。
func newOpenAIWSResponseModelCheckAbortError() error {
	return NewOpenAIWSClientCloseError(coderws.StatusTryAgainLater, openAIWSResponseModelCheckCloseReason, ErrResponseModelCheckAborted)
}

// checkOpenAIWSPassthroughResponseModel 是 WS v2 透传在 BeforeWriteClient（帧写给客户端之前）
// 的后置校验。透传本身不经 upstreamResponseModelObserver，这里按轮维护一个只做模型校验的
// 观测器：未在校验范围内时只付出每轮一次 arm 的开销，不解析帧。
//   - 首轮且本轮未写出：返回换号错误，由 relay 退出后交给 handler 换号；
//   - 其余情况：写本轮 response.failed 后返回关闭错误结束会话。被拦截帧自带的 usage 由
//     buildOpenAIWSPassthroughResponseModelAbortResult 带出，交给 AfterTurn 落库（免收客户费用）。
func (s *OpenAIGatewayService) checkOpenAIWSPassthroughResponseModel(
	ctx context.Context,
	c *gin.Context,
	clientConn *coderws.Conn,
	observerRef **upstreamResponseModelObserver,
	eventType string,
	responseID string,
	payload []byte,
	outputStarted bool,
	clientModel func() string,
) error {
	if *observerRef == nil {
		*observerRef = newOpenAIWSResponseModelObserver(c)
	}
	observer := *observerRef
	terminal := isUpstreamResponseModelTerminalEvent(eventType) || eventType == "error"
	if terminal {
		*observerRef = nil
	}
	if observer.check == nil {
		return nil
	}
	observer.Observe(firstValidTrimmedGJSONString(payload, "response.model", "model"), terminal)
	action, failoverErr := openAIWSResponseModelCheck(c, observer, outputStarted)
	switch action {
	case ResponseModelCheckFailover:
		return failoverErr
	case ResponseModelCheckAbort:
		if clientConn != nil {
			writeCtx, cancel := context.WithTimeout(ctx, s.openAIWSWriteTimeout())
			_ = clientConn.Write(writeCtx, coderws.MessageText, buildOpenAIWSResponseModelCheckFailedEvent(responseID, clientModel()))
			cancel()
		}
		return newOpenAIWSResponseModelCheckAbortError()
	}
	return nil
}

// buildOpenAIWSPassthroughResponseModelAbortResult 为 WS v2 透传中途拦截的本轮构造部分用量结果。
// 被拦截的帧在 relay 观测之前就被拒绝，其 usage 不会进入 relay 的累计；这里直接从该帧解析
// （上游通常只在终止事件里回报 usage，模型中途改变时拦截恰好发生在终止事件上）。
// 没有观测到任何 token 时返回 nil，不落空用量行。ResponseOutcome 恒带后置校验免单标记。
func buildOpenAIWSPassthroughResponseModelAbortResult(payload []byte, responseID, requestModel, upstreamModel, responseModel string) *OpenAIForwardResult {
	var usage OpenAIUsage
	parseOpenAIWSResponseUsageFromCompletedEvent(payload, &usage)
	if !openAIUsageHasTokens(&usage) {
		return nil
	}
	return &OpenAIForwardResult{
		RequestID:             responseID,
		Usage:                 usage,
		Model:                 requestModel,
		UpstreamModel:         openAIWSDifferentModel(requestModel, upstreamModel),
		UpstreamResponseModel: responseModel,
		ResponseOutcome:       &responseoutcome.Outcome{ResponseModelCheckAborted: true},
		Stream:                true,
		OpenAIWSMode:          true,
	}
}
