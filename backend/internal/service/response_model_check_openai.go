package service

import (
	"encoding/json"
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// resolveOpenAIStreamResponseModelViolation 处置 OpenAI 网关 HTTP 流式路径里
// responseModelCheckStreamGate 返回的拦截。outputStarted 必须是「扣掉本机心跳后」
// 是否已向客户端交付语义内容的口径（openAIStreamClientOutputStarted 等）。
//
//   - 尚未交付：返回不带账号副作用的 *UpstreamFailoverError，调用方丢弃暂存内容、result 置 nil；
//   - 已交付：调用 writeAbort 按协议写终止错误事件，返回 ErrResponseModelCheckAborted，
//     调用方按路径惯例带出部分用量（免收客户费用由观测器的结束原因标记完成）。
func resolveOpenAIStreamResponseModelViolation(c *gin.Context, gateErr error, outputStarted bool, writeAbort func(status int, message string)) error {
	var violationErr *ResponseModelViolationError
	if !errors.As(gateErr, &violationErr) {
		return gateErr
	}
	action, failoverErr := ResolveResponseModelViolation(c, violationErr.Violation, outputStarted)
	switch action {
	case ResponseModelCheckContinue:
		return nil
	case ResponseModelCheckFailover:
		return failoverErr
	}
	status, message := ResponseModelCheckBlockStatusAndMessage()
	if writeAbort != nil {
		writeAbort(status, message)
	}
	return ErrResponseModelCheckAborted
}

// responseModelCheckReturn 统一后置校验错误的返回形态：换号错误恒定不带 result
// （避免重复计费），中途拦截带出部分用量。
func responseModelCheckReturn[T any](partial *T, err error) (*T, error) {
	if IsResponseModelCheckAborted(err) {
		return partial, err
	}
	return nil, err
}

// openAIBlockedEventSequenceNumber 取被拦截事件的 sequence_number：该事件不会写给客户端，
// 由合成的 response.failed 顶替它的序号，客户端看到的序号保持单调递增。
func openAIBlockedEventSequenceNumber(data []byte) int64 {
	return gjson.GetBytes(data, "sequence_number").Int()
}

// buildOpenAIResponsesModelCheckFailedSSE 构造后置校验中途拦截时 Responses 流的
// response.failed 终止事件。
func buildOpenAIResponsesModelCheckFailedSSE(responseID, model string, createdAt, sequenceNumber int64, message string) string {
	source := gin.H{"error": gin.H{"type": "api_error", "code": "response_model_mismatch", "message": message}}
	if sequenceNumber > 0 {
		source["sequence_number"] = sequenceNumber
	}
	payload, _ := json.Marshal(source)
	return buildOpenAIResponseFailedSSE(responseID, model, createdAt, payload, message)
}
