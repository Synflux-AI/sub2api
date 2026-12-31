package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
)

// resolveGeminiStreamResponseModelViolation 处置 Gemini 系流式转发（原生透传、Claude/OpenAI 兼容渲染、
// Interactions、Antigravity）里 responseModelCheckStreamGate 返回的拦截。
//
// Gemini 每个 chunk 都声明 modelVersion，判定发生在该 chunk 写给客户端之前：
//   - outputStarted=false（只写过本机心跳/空行/注释或什么都没写）：返回换号错误；
//   - outputStarted=true：用 writeAbort 写该协议的终止错误事件，返回 ErrResponseModelCheckAborted。
//
// gateErr 不是后置校验拦截时原样返回。调用方按各自路径的既有习惯带上部分结果返回即可。
func resolveGeminiStreamResponseModelViolation(c *gin.Context, gateErr error, outputStarted bool, writeAbort func(c *gin.Context, status int, message string)) error {
	var violationErr *ResponseModelViolationError
	if !errors.As(gateErr, &violationErr) {
		return gateErr
	}
	action, failoverErr := ResolveResponseModelViolation(c, violationErr.Violation, outputStarted)
	switch action {
	case ResponseModelCheckFailover:
		return failoverErr
	case ResponseModelCheckAbort:
		status, message := ResponseModelCheckBlockStatusAndMessage()
		if writeAbort != nil {
			writeAbort(c, status, message)
		}
		return ErrResponseModelCheckAborted
	default:
		return nil
	}
}

// geminiResponseModelCheckAbortKeepsUsage 报告流式转发返回的错误是否为后置校验中途拦截、且已观测到
// 上游计量的 token：是则 Forward 带着部分用量组装结果，与该错误一并返回，由 handler 照常落库
// （结束原因带免单标记，免收客户费用）。其余错误（含换号错误）一律不带结果，保持原有口径。
func geminiResponseModelCheckAbortKeepsUsage(err error, usage *ClaudeUsage) bool {
	return IsResponseModelCheckAborted(err) && usage.hasObservedTokens()
}

// geminiCollectResponseModelCheck 用于「收集完整上游流再整包写出」的路径：逐 chunk 观测后调用，
// 发现需要拦截的不一致立即返回换号错误，不必等上游生成完；仅记录时返回 nil。
func geminiCollectResponseModelCheck(c *gin.Context, observer *upstreamResponseModelObserver) *UpstreamFailoverError {
	v := observer.TakeResponseModelViolation()
	if v == nil {
		return nil
	}
	_, failoverErr := ResolveResponseModelViolation(c, v, false)
	return failoverErr
}

// writeGeminiNativeStreamResponseModelAbort 适配 writeGeminiNativeStreamTerminalError 的签名。
func writeGeminiNativeStreamResponseModelAbort(c *gin.Context, _ int, message string) {
	writeGeminiNativeStreamTerminalError(c, message)
}

// writeGeminiOpenAIStreamResponseModelAbort 是 Gemini→Chat/Responses 兼容流的后置校验中途拦截终止帧：
// Responses 沿用流内 error 事件；Chat 只写错误帧、不补 data: [DONE]，避免客户端把中断当成正常结束。
func writeGeminiOpenAIStreamResponseModelAbort(c *gin.Context, protocol geminiOpenAIProtocol, status int, message string) {
	if protocol == geminiOpenAIProtocolResponses {
		writeResponsesStreamTerminalError(c, status, message)
		return
	}
	writeChatCompletionsStreamTerminalErrorFrame(c, status, message, false)
}

// WriteGeminiStreamResponseModelCheckExhausted 供 handler 在「后置校验换号耗尽、但流式响应已提交」
// 时写流内终止错误帧：此时 200 SSE 已经写出（只写过心跳），不能再写 JSON 错误体。
func WriteGeminiStreamResponseModelCheckExhausted(c *gin.Context, interactions bool, status int, message string) {
	if interactions {
		writeGeminiInteractionsStreamTerminalError(c, status, message)
		return
	}
	writeGeminiNativeStreamTerminalError(c, message)
}

// writeGeminiInteractionsStreamTerminalError 写 Interactions 流内终止错误事件，格式与上游
// Interactions SSE 的错误事件一致（event: error + event_type=error）。
func writeGeminiInteractionsStreamTerminalError(c *gin.Context, _ int, message string) {
	if c == nil || c.Writer == nil {
		return
	}
	message = sanitizeUpstreamErrorMessage(strings.TrimSpace(message))
	if message == "" {
		message = "Upstream stream failed"
	}
	payload, _ := json.Marshal(map[string]any{
		"event_type": "error",
		"error":      map[string]any{"code": "upstream_error", "message": message},
	})
	_, _ = fmt.Fprintf(c.Writer, "event: error\ndata: %s\n\n", payload)
	c.Writer.Flush()
	MarkResponseCommitted(c)
}

// isGeminiInteractionsKeepaliveLine 报告透传的一行是否只是心跳/分隔（空行、SSE 注释、空 data）。
func isGeminiInteractionsKeepaliveLine(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" || strings.HasPrefix(t, ":") {
		return true
	}
	if rest, ok := strings.CutPrefix(t, "data:"); ok {
		return strings.TrimSpace(rest) == ""
	}
	return false
}
