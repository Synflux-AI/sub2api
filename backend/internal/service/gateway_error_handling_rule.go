package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

type anthropicSafeError struct {
	Type  string `json:"type"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

const (
	anthropicStreamMissingTerminalMessage = "stream usage incomplete: missing terminal event"
	anthropicStreamMissingTerminalBody    = `{"type":"error","error":{"type":"stream_error","message":"stream usage incomplete: missing terminal event"}}`
)

func syntheticAnthropicStreamRuleError(err error) (body []byte, errType, message string, ok bool) {
	if err == nil {
		return nil, "", "", false
	}

	message = err.Error()
	switch {
	case message == anthropicStreamMissingTerminalMessage:
		return []byte(anthropicStreamMissingTerminalBody), "stream_error", message, true
	case strings.HasPrefix(message, "stream usage incomplete: "),
		strings.HasPrefix(message, "stream read error: "),
		message == "stream data interval timeout":
	default:
		return nil, "", "", false
	}

	payload := struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}{Type: "error"}
	payload.Error.Type = "stream_error"
	payload.Error.Message = message
	body, marshalErr := json.Marshal(payload)
	if marshalErr != nil {
		return nil, "", "", false
	}
	return body, "stream_error", message, true
}

// streamOnlyWroteKeepalive 报告本次流除了本机注入的 keepalive 心跳之外，没有向
// 客户端写出任何字节 —— 也就是「还可以干净换号」。
//
// 不能直接用 c.Writer.Size() == before：stream_keepalive_interval 默认 10s 且默认
// 开启，任何静默超过一个心跳周期的流中断都会先被写进一帧 event: ping，裸比较会
// 把这些请求全部误判为「已交付内容」，从而让规则引擎的换号钩子在最常见的场景上
// 彻底失效（#204）。心跳不是语义输出，扣掉它才是真正的「已写出内容」口径，与
// OpenAI 侧 OpenAICompactKeepaliveAdjustedWrittenSize 的处理一致。
//
// 两侧都要 clamp 到非负：gin 的 Writer.Size() 在首次写入前是 noWritten(-1)，而
// 心跳的 Flush() 会先 WriteHeaderNow() 把它置 0 再累加，直接相减永远不相等。
func streamOnlyWroteKeepalive(c *gin.Context, writerSizeBeforeStream, keepaliveBytes int) bool {
	if c == nil || c.Writer == nil {
		return false
	}
	baseline := max(writerSizeBeforeStream, 0)
	written := max(c.Writer.Size()-keepaliveBytes, 0)
	return written <= baseline
}

func safeAnthropicError(body []byte) (string, string) {
	var payload anthropicSafeError
	if json.Unmarshal(body, &payload) == nil && payload.Error != nil {
		errType := strings.TrimSpace(payload.Error.Type)
		message := sanitizeUpstreamErrorMessage(strings.TrimSpace(payload.Error.Message))
		if errType != "" && message != "" {
			return errType, message
		}
	}
	message := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(body)))
	if message == "" {
		message = "Upstream request failed"
	}
	return "upstream_error", message
}

// isErrorHandlingRuleAccount 报告该账号是否适用错误处理规则。
//
// Anthropic 保留 Type == AccountTypeAPIKey 的要求，纯为「存量行为零变化」：那是当年
// 用账号类型给 OAuth 做的粗粒度兜底，放开会改变已上线规则在 OAuth 账号上的行为。
// 其余具体平台不卡账号类型（按 OpenAI 侧做法）：OAuth 的真正风险点是各平台的 429
// 状态机，已经列进各自的 BuiltinOwns 独占，不必再用账号类型二次设限。
func isErrorHandlingRuleAccount(account *Account) bool {
	if account == nil || !isConcreteRequestPlatform(account.Platform) {
		return false
	}
	if account.Platform == PlatformAnthropic {
		return account.Type == AccountTypeAPIKey
	}
	return true
}

func (s *GatewayService) errorHandlingRulesActive(ctx context.Context, account *Account) bool {
	if !isErrorHandlingRuleAccount(account) || s == nil || s.settingService == nil {
		return false
	}
	settings := s.settingService.GetErrorHandlingRuleSettingsCached(ctx)
	return settings.Enabled && HasEnabledErrorHandlingRuleForPlatform(settings.Rules, account.Platform)
}

func (s *GatewayService) matchErrorHandlingRuleForAccount(ctx context.Context, account *Account, statusCode int, respBody []byte) (*ErrorHandlingRule, int) {
	if !isErrorHandlingRuleAccount(account) || s == nil || s.settingService == nil {
		return nil, 0
	}
	settings := s.settingService.GetErrorHandlingRuleSettingsCached(ctx)
	if !settings.Enabled {
		return nil, 0
	}
	rule := matchErrorHandlingRuleFiltered(settings.Rules, errorHandlingRuleMatchFilter{Platform: account.Platform}, statusCode, respBody)
	if rule == nil {
		return nil, 0
	}
	return rule, rule.RetryLimit(settings.DefaultRetryCount)
}

// builtinSignatureHandlingOwns 判断这条响应是否归内置的 Thinking 签名逻辑处理。
//
// issue #122 决策 5：内置签名整流/换号保持原样、优先于新引擎。规则如果宽泛匹配
// 400/422，会把签名错误从内置换号手里抢走——签名错误在同一个账号上原样重发必然
// 再次失败，配成 passthrough 更是直接把它吐给客户端。
// 只对 400/422 做这个判断，其余状态码不会付出读配置的代价。
func (s *GatewayService) builtinSignatureHandlingOwns(ctx context.Context, account *Account, statusCode int, respBody []byte, reqModel string) bool {
	return isSignatureFailoverStatus(statusCode) && s.shouldFailoverSignatureError(ctx, account, respBody, reqModel)
}

func restoreErrorHandlingRuleBody(resp *http.Response, respBody []byte) {
	resp.Body = io.NopCloser(bytes.NewReader(respBody))
}

// decideErrorHandlingRule 是 Anthropic 侧对平台中立决策层的薄包装：只负责
// 「这条错误归不归内置签名逻辑管」「这个账号适不适用规则」两个平台特有判断，
// 其余全部交给 decideErrorHandlingRuleFrom（见 error_handling_rule_decider.go）。
//
// 两个前置判断的先后顺序不能调换：builtinSignatureHandlingOwns 先于账号 gate，
// 与拆分前逐条一致。
func (s *GatewayService) decideErrorHandlingRule(
	ctx context.Context,
	tracker *errorHandlingRuleTracker,
	account *Account,
	statusCode int,
	respBody []byte,
	reqModel string,
	opts errorHandlingRuleDecisionOptions,
) errorHandlingRuleDecision {
	if s.builtinSignatureHandlingOwns(ctx, account, statusCode, respBody, reqModel) {
		return errorHandlingRuleDecision{}
	}
	// Claude Safeguard 拦截是请求级风控命中：不交给规则引擎换号/透传，留给
	// handleErrorResponse 打标记并原样回 400，避免把被拦的 prompt 发给其他账号。
	// 只在 Anthropic 侧包装层排除；OpenAI 侧的 content_policy 口径不受影响。
	if hit, _, _ := DetectClaudeSafeguardError(statusCode, respBody); hit {
		return errorHandlingRuleDecision{}
	}
	if !isErrorHandlingRuleAccount(account) || s == nil || s.settingService == nil {
		return errorHandlingRuleDecision{}
	}
	return decideErrorHandlingRuleFrom(errorHandlingRuleDeciderInput{
		Settings:   s.settingService.GetErrorHandlingRuleSettingsCached(ctx),
		Tracker:    tracker,
		StatusCode: statusCode,
		Body:       respBody,
		Opts:       opts,
		Platform:   account.Platform,
	})
}

func (s *GatewayService) applyErrorHandlingRule(
	ctx context.Context,
	c *gin.Context,
	tracker *errorHandlingRuleTracker,
	account *Account,
	resp *http.Response,
	respBody []byte,
	reqModel string,
	attempt int,
	retryStart time.Time,
	passthroughPath bool,
) (errorHandlingRuleOutcome, *ForwardResult, error) {
	tracker.markEvaluated(resp)
	decision := s.decideErrorHandlingRule(ctx, tracker, account, resp.StatusCode, respBody, reqModel, errorHandlingRuleDecisionOptions{
		Attempt: attempt, RetryStart: retryStart,
		// 「上游耗时」在这条 HTTP 错误响应路径上就是本次上游调用的耗时（由各转发
		// 路径的 SetOpsLatencyMs(OpsUpstreamLatencyMsKey) 落下）。取不到就是未知，
		// 已配置耗时门限的规则届时不命中。
		UpstreamLatencyMs: opsUpstreamLatencyMs(c),
	})
	if !decision.Matched {
		return errorHandlingRuleOutcomeNone, nil, nil
	}
	s.logErrorHandlingRuleDecision(ctx, c, account, resp.StatusCode, resp.Header, respBody, attempt, passthroughPath, decision)

	switch decision.EffectiveAction {
	case ErrorHandlingActionPassthrough:
		return errorHandlingRuleOutcomeDone, nil, s.writeErrorHandlingRulePassthrough(ctx, c, resp, respBody, account, reqModel)
	case ErrorHandlingActionFailover:
		// synthetic=false：resp 是这条 HTTP 响应级接线点上的真实上游响应。
		return errorHandlingRuleOutcomeDone, nil, s.errorHandlingRuleFailover(ctx, resp, respBody, account, reqModel, decision, false, false)
	case ErrorHandlingActionRetry:
		if decision.RetryDelay > 0 {
			if err := sleepWithContext(ctx, decision.RetryDelay); err != nil {
				return errorHandlingRuleOutcomeDone, nil, err
			}
		}
		return errorHandlingRuleOutcomeRetry, nil, nil
	default:
		gatewayLog(ctx).Warn("error_handling_rule_unknown_action",
			zap.String("rule_id", decision.RuleID), zap.String("rule_action", decision.ConfiguredAction))
		return errorHandlingRuleOutcomeNone, nil, nil
	}
}

func (s *GatewayService) logErrorHandlingRuleDecision(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	statusCode int,
	respHeader http.Header,
	respBody []byte,
	attempt int,
	passthroughPath bool,
	decision errorHandlingRuleDecision,
) {
	if !decision.Matched {
		return
	}

	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: statusCode,
		UpstreamRequestID:  respHeader.Get("x-request-id"),
		Passthrough:        passthroughPath,
		Kind:               "error_handling_rule_" + decision.EffectiveAction,
		Message:            extractUpstreamErrorMessage(respBody),
		Detail: func() string {
			if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
				return truncateString(string(respBody), s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes)
			}
			return ""
		}(),
	})

	// 触发日志：走 gatewayLog(ctx)，trace_id / request_id / client_request_id 由
	// request-scoped logger 自动带上（业务侧重复绑会产生重复 JSON key，见
	// gateway_logging_baseline_test.go）。字段命名对齐既有网关日志：上游的
	// x-request-id 是 upstream_request_id，不是 request_id。
	//
	// 级别取 warn 而不是 info，有两个硬约束：OpsSystemLogSink.shouldIndex 只把
	// warn+ 写进 ops_system_logs；生产把 log.level 调到 warn 时 info 行会被 zap
	// 直接丢掉，Vector 也就没得采。引擎只在上游报错时才触发，warn 不会刷屏。
	fields := []zap.Field{
		zap.String("rule_id", decision.RuleID),
		zap.String("rule_name", decision.RuleName),
		zap.String("rule_action", decision.ConfiguredAction),
		zap.String("outcome", decision.EffectiveAction),
		zap.String("exhausted_action", decision.ExhaustedAction),
		zap.Int("upstream_status_code", statusCode),
		zap.String("upstream_request_id", respHeader.Get("x-request-id")),
		zap.Int64("account_id", account.ID),
		zap.String("account_name", account.Name),
		zap.String("platform", account.Platform),
		zap.Bool("passthrough_path", passthroughPath),
		zap.Int("attempt", attempt),
		zap.Duration("retry_elapsed", decision.RetryElapsed),
		zap.String("upstream_message", truncateString(sanitizeUpstreamErrorMessage(extractUpstreamErrorMessage(respBody)), 256)),
	}
	if decision.ConfiguredAction == ErrorHandlingActionRetry {
		fields = append(fields, zap.Int("rule_retry_used", decision.RetryUsed), zap.Int("rule_retry_limit", decision.RetryLimit))
	}
	if decision.DowngradeReason != "" {
		fields = append(fields, zap.String("downgrade_reason", decision.DowngradeReason))
	}
	gatewayLog(ctx).Warn("error_handling_rule_matched", fields...)
}

// writeErrorHandlingRulePassthrough commits the exact upstream status and body.
// It intentionally does not use handleErrorResponse: that helper rewrites most
// statuses and can turn account side effects into a failover error.
func (s *GatewayService) writeErrorHandlingRulePassthrough(ctx context.Context, c *gin.Context, resp *http.Response, respBody []byte, account *Account, reqModel string) error {
	scheduleOllamaCloudUsageActivity(s.deferredService, account)
	if s.rateLimitService != nil {
		// Preserve account health/rate-limit bookkeeping, but passthrough semantics
		// always win even if the account was disabled as a side effect.
		_ = s.rateLimitService.HandleUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, reqModel)
	}

	message := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))
	// 与其他「已提交响应」的终态出口对齐：ops_error_logs 的顶层上游字段靠这一步填，
	// 漏掉的话 Ops 后台看不到这些请求的上游状态码/错误消息。
	detail := ""
	if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
		detail = truncateString(string(respBody), s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes)
	}
	setOpsUpstreamError(c, resp.StatusCode, message, detail)

	writeAnthropicPassthroughResponseHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	contentType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if contentType == "" {
		contentType = "application/json"
	}
	MarkResponseCommitted(c)
	c.Data(resp.StatusCode, contentType, respBody)

	if message == "" {
		return fmt.Errorf("upstream error: %d (error handling rule passthrough)", resp.StatusCode)
	}
	return fmt.Errorf("upstream error: %d (error handling rule passthrough) message=%s", resp.StatusCode, message)
}

// synthetic 表示 resp.StatusCode 是合成的（没有真实上游 HTTP 响应，为了喂规则引擎
// 才编出一个虚拟状态码——流中断/缺失 terminal 事件走的都是这条路）。必须是独立于
// streamRule 的显式参数：两者语义不重合——同为流式规则命中（streamRule=true）时，
// 真实的 SSE error 事件（如 429/400）与缺失 terminal 事件合成的 502 都会走到这里，
// 前者 synthetic 必须是 false（那是上游给的真实状态码），后者才是 true。调用方必须
// 按错误的真实来源传值，不能用 streamRule 兜底推断。
func (s *GatewayService) errorHandlingRuleFailover(
	ctx context.Context,
	resp *http.Response,
	respBody []byte,
	account *Account,
	reqModel string,
	decision errorHandlingRuleDecision,
	streamRule bool,
	synthetic bool,
) error {
	restoreErrorHandlingRuleBody(resp, respBody)
	s.handleFailoverSideEffects(ctx, resp, account, reqModel)
	errType, errMessage := safeAnthropicError(respBody)
	retryableOnSameAccount := account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode)
	nextAccountAction := NextAccountLegacyRetry
	if streamRule {
		// SSE rule retries are fully owned by retry_count inside the service attempt
		// loop. Pool-mode retries must not stack when the rule switches account.
		retryableOnSameAccount = false
		nextAccountAction = NextAccountRetry
	}
	return &UpstreamFailoverError{
		StatusCode:             resp.StatusCode,
		ResponseBody:           respBody,
		ResponseHeaders:        resp.Header.Clone(),
		RetryableOnSameAccount: retryableOnSameAccount,
		NextAccountAction:      nextAccountAction,
		ErrorRuleID:            decision.RuleID,
		ExhaustedAction:        decision.ExhaustedAction,
		SafeErrorType:          errType,
		SafeErrorMessage:       errMessage,
		SyntheticStatus:        synthetic,
	}
}
