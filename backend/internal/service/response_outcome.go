package service

import (
	"log/slog"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/responseoutcome"
	"github.com/gin-gonic/gin"
)

// usageFinishReasonPtr 把观测快照汇总成落库的标准化原因；未采集时为 nil。
func usageFinishReasonPtr(outcome *responseoutcome.Outcome) *string {
	if outcome == nil {
		return nil
	}
	reason := outcome.FinishReason()
	if reason == "" {
		return nil
	}
	return &reason
}

// observeAnthropicResponseOutcome 只喂入结束原因观测，不触碰上游模型/服务层级观测，
// 供自行解析 Anthropic 事件的兼容转换路径在转换前采集上游语义。
func observeAnthropicResponseOutcome(c *gin.Context, payload []byte) {
	upstreamResponseModelObserverFromContext(c).outcomeObserver().ObserveAnthropicPayload(payload)
}

// observeOpenAIResponseOutcome 同上，用于 OpenAI 载荷。
func observeOpenAIResponseOutcome(c *gin.Context, payload []byte, eventType string) {
	upstreamResponseModelObserverFromContext(c).outcomeObserver().ObserveOpenAIPayload(payload, eventType)
}

// usageResponseOutcomeForStorage 决定原始事实是否随用量行落库。正常结束（stop / tool_use）
// 的事实几乎都能由 finish_reason 推出，usage_logs 是写入最频繁的大表，因此不写；
// 但客户端中途断开属于传输层事实，仍保留。
func usageResponseOutcomeForStorage(outcome *responseoutcome.Outcome) *responseoutcome.Outcome {
	if outcome == nil {
		return nil
	}
	switch outcome.FinishReason() {
	case responseoutcome.ReasonStop, responseoutcome.ReasonToolUse:
		if !outcome.ClientDisconnected {
			return nil
		}
	}
	return outcome
}

// BillingWaivedReasonStreamErrorBeforeContent 标记「上游已在 message_start 里回报了
// input 计量，但流在交付任何 content block 之前就以错误结束」的请求：客户端看到的是
// 一次失败，因此该请求不向客户收费（actual_cost=0），token 与标准价仍照常落库供对账。
const BillingWaivedReasonStreamErrorBeforeContent = "stream_error_before_content"

// BillingWaivedReasonResponseModelMismatch 标记后置校验因上游返回模型与请求不一致而中途
// 中断的请求：客户端看到的是失败，不向客户收费，token 与标准价照常落库。
const BillingWaivedReasonResponseModelMismatch = "response_model_mismatch"

// streamErrorBillingWaivedReason 判定一条用量是否属于「报错但已回报 input」而应免收客户
// 费用，返回非空原因即免收。只认 Anthropic Messages 流式响应，并且同时满足：
//   - 流以错误结束，且有正面证据：观察到流内 error 事件；或既没有 message_stop 终态、
//     也没有在 message_delta 里拿到 stop_reason。上游已回报 stop_reason 说明它认为
//     这次正常结束了（例如只省略了 message_stop 的中转），此时照常计费；
//   - 没有交付任何 content block（含 thinking），客户端除 message_start 外一无所获；
//   - 不是客户端先行断开——那是客户端主动放弃，不是上游报错。
//
// 观测缺失（outcome 为 nil）时一律不免收，保持原有计费口径。
func streamErrorBillingWaivedReason(stream bool, outcome *responseoutcome.Outcome) string {
	// 后置校验中途拦截：网关主动中断并报错，不分协议、不分流式与否一律免收客户费用。
	if outcome != nil && outcome.ResponseModelCheckAborted {
		return BillingWaivedReasonResponseModelMismatch
	}
	if !stream || outcome == nil || outcome.Protocol != responseoutcome.ProtocolAnthropicMessages {
		return ""
	}
	if outcome.ContentBlock || outcome.ClientDisconnected {
		return ""
	}
	if outcome.ErrorType == "" && (outcome.Terminal || strings.TrimSpace(outcome.StopReason) != "") {
		return ""
	}
	return BillingWaivedReasonStreamErrorBeforeContent
}

// waiveCustomerCost 返回只把客户实付（ActualCost）清零的成本副本。各分项与 TotalCost
// 保留：它们是上游标准价口径，账号成本统计（account_stats_cost）仍以此为准——上游
// 是否向我们收费与是否向客户收费是两回事。
func waiveCustomerCost(cost *CostBreakdown) *CostBreakdown {
	if cost == nil {
		return nil
	}
	waived := *cost
	waived.ActualCost = 0
	return &waived
}

// logStreamErrorBillingWaived 为每一次免收留下可审计痕迹：免收由上游流内行为驱动，
// 必须能按账号统计，便于发现异常放大的免收量。
func logStreamErrorBillingWaived(component string, account *Account, requestID, reason string, outcome *responseoutcome.Outcome, cost *CostBreakdown) {
	attrs := []any{
		"component", component,
		"request_id", strings.TrimSpace(requestID),
		"reason", reason,
	}
	if outcome != nil {
		attrs = append(attrs, "error_type", outcome.ErrorType, "terminal", outcome.Terminal)
	}
	if cost != nil {
		attrs = append(attrs, "waived_actual_cost", cost.ActualCost)
	}
	if account != nil {
		attrs = append(attrs, "platform", account.Platform, "account_id", account.ID)
	}
	slog.Info("billing.stream_error_waived", attrs...)
}
