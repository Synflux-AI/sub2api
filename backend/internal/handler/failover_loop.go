package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"go.uber.org/zap"
)

// TempUnscheduler 用于 HandleFailoverError 中同账号重试耗尽后的临时封禁。
// GatewayService 隐式实现此接口。
type TempUnscheduler interface {
	TempUnscheduleRetryableError(ctx context.Context, accountID int64, platform string, failoverErr *service.UpstreamFailoverError)
}

// FailoverAction 表示 failover 错误处理后的下一步动作
type FailoverAction int

const (
	// FailoverContinue 继续循环（同账号重试或切换账号，调用方统一 continue）
	FailoverContinue FailoverAction = iota
	// FailoverExhausted 切换次数耗尽（调用方应返回错误响应）
	FailoverExhausted
	// FailoverCanceled context 已取消（调用方应直接 return）
	FailoverCanceled
)

const (
	// maxSameAccountRetries 同账号重试次数默认上限（针对 RetryableOnSameAccount 错误）。
	// 生产调用方通常传入账号级配置 account.GetPoolModeRetryCount()，该常量仅作兜底/测试默认值。
	maxSameAccountRetries = 3
	// sameAccountRetryDelay 同账号重试间隔
	sameAccountRetryDelay = 500 * time.Millisecond
	// maxRequestScopedRetryDelay 限制请求级瞬时错误的指数退避上限，避免高重试配置
	// 将单次请求拖入分钟级等待。
	maxRequestScopedRetryDelay = 8 * time.Second
	// singleAccountBackoffDelay 单账号分组 503 退避重试固定延时。
	// Service 层在 SingleAccountRetry 模式下已做充分原地重试（最多 3 次、总等待 30s），
	// Handler 层只需短暂间隔后重新进入 Service 层即可。
	singleAccountBackoffDelay = 2 * time.Second
	// maxProfitVetoAttempts 单次请求内允许的分组利润门终检否决次数上限。
	// 利润否决不产生上游请求，因此不会推进 SwitchCount；没有独立上限的话，
	// 「选号 → 终检否决 → 重选」在候选池与账号快照短暂不一致时可以空转很久。
	// 取值与 maxAccountSwitches 默认值一致：混合定价的大分组仍有充分重选机会，
	// 同时把整池越线时的无谓选号开销限制在常数级。
	maxProfitVetoAttempts = 10

	// componentGatewayFailover 是本文件日志的 component。
	//
	// 这些日志原先靠 RequestLogger() 在 base logger 上预绑的 component="http" 兜着；
	// #103 取消预绑后必须自己带，否则会落进空 component 桶，
	// 且 ops_system_logs 会把它们记成 component="app"（见 ops_repo.go 的空值兜底），
	// Ops 后台按 component 就筛不出来了。
	componentGatewayFailover = "handler.gateway.failover"
)

// profitVetoExhaustedMessage 是利润否决次数耗尽时返回给客户端的文案。
// 语义上等同于「无可用账号」：候选账号都不满足分组的利润约束。
const profitVetoExhaustedMessage = "No available accounts: all candidates rejected by group profit control"

// failoverLog 返回带 component 的 request-scoped logger。
func failoverLog(ctx context.Context) *zap.Logger {
	return logger.FromContext(ctx).With(zap.String("component", componentGatewayFailover))
}

func appendUpstreamRetryAfterField(fields []zap.Field, failoverErr *service.UpstreamFailoverError) []zap.Field {
	if failoverErr != nil && failoverErr.UpstreamRetryAfter > 0 {
		return append(fields, zap.Duration("upstream_retry_after", failoverErr.UpstreamRetryAfter))
	}
	return fields
}

func sameAccountRetryDelayFor(failoverErr *service.UpstreamFailoverError, retryCount int) time.Duration {
	if failoverErr == nil {
		return sameAccountRetryDelay
	}
	if failoverErr.SameAccountRetryDelay > 0 {
		return failoverErr.SameAccountRetryDelay
	}
	if !failoverErr.RequestScopedTransient || retryCount <= 1 {
		return sameAccountRetryDelay
	}

	delay := sameAccountRetryDelay
	for i := 1; i < retryCount; i++ {
		if delay >= maxRequestScopedRetryDelay/2 {
			return maxRequestScopedRetryDelay
		}
		delay *= 2
	}
	return delay
}

// wsSameAccountRetryAllowed preserves the WebSocket retry contract: an OAuth
// 429 deadline, a request-scoped transient failure, or an error-handling rule
// that configured a same-account retry budget may use the existing retry
// budget. The caller checks that the current turn can be replayed.
func wsSameAccountRetryAllowed(account *service.Account, failoverErr *service.UpstreamFailoverError, retryCount int) bool {
	if account == nil || failoverErr == nil {
		return false
	}
	legacyOAuthRetry := failoverErr.StatusCode == http.StatusTooManyRequests && !failoverErr.SameAccountRetryDeadline.IsZero()
	ruleRetry := failoverErr.RuleRetryLimit != nil
	if !legacyOAuthRetry && !ruleRetry && !failoverErr.RequestScopedTransient {
		return false
	}
	return sameAccountRetryAllowed(failoverErr, retryCount, effectiveSameAccountRetryLimit(failoverErr, account))
}

func sameAccountRetryAllowed(failoverErr *service.UpstreamFailoverError, retryCount, retryLimit int) bool {
	if failoverErr == nil || !failoverErr.RetryableOnSameAccount {
		return false
	}
	if failoverErr.RuleRetryLimit == nil && failoverErr.SameAccountRetryMaxOverride != nil && *failoverErr.SameAccountRetryMaxOverride <= 0 {
		return false
	}
	if !sameAccountRetryDeadlineAllows(failoverErr) {
		return false
	}
	// Error-specific caps (Grok capacity/stream-idle) remain hard limits even
	// when the error also carries a freshly reconstructed deadline.
	if failoverErr.SameAccountRetryMax > 0 {
		if retryLimit <= 0 {
			return false
		}
		if failoverErr.SameAccountRetryMax < retryLimit {
			retryLimit = failoverErr.SameAccountRetryMax
		}
		return retryCount < retryLimit
	}
	// SameAccountRetryDeadline 只表达「多久之内还可以重试」，不表达「可以重试多少次」。
	// 它曾经在这里无条件 return true，于是 OAuth 429 的 2 分钟窗口整块绕过了
	// retryLimit：单账号能以 Retry-After（上限 8s）的节奏原地打十几次，而同一请求
	// 里的 503 走 RequestScopedTransient 退避时只有 3 次，两类错误的上限不一致让
	// 行为看起来随机，管理台配的重试次数也对 429 完全失效（#248）。
	// 现在窗口只负责时间边界，次数一律回落到 retryLimit。
	return retryLimit > 0 && retryCount < retryLimit
}

// sameAccountRetryDeadlineAllows prevents a retry from starting after the
// service-provided same-account retry window has elapsed.
func sameAccountRetryDeadlineAllows(failoverErr *service.UpstreamFailoverError) bool {
	return failoverErr == nil || failoverErr.SameAccountRetryDeadline.IsZero() || time.Now().Before(failoverErr.SameAccountRetryDeadline)
}

// sameAccountRetryDeadlineBound reports whether the same-account retry budget
// also carries an OAuth 429 deadline window. 本仓（#248）里窗口只负责时间边界，
// 次数仍受 retryLimit 约束（见 sameAccountRetryAllowed），所以这里只用于输出
// 剩余窗口，不改变日志里的次数上限。
//
// Like sameAccountRetryLogLimit it describes the budget shape only: it is meant
// to be called once sameAccountRetryAllowed has accepted the attempt, so it does
// not re-check RetryableOnSameAccount or an already elapsed deadline.
func sameAccountRetryDeadlineBound(failoverErr *service.UpstreamFailoverError) bool {
	return failoverErr != nil &&
		failoverErr.SameAccountRetryMax <= 0 &&
		!failoverErr.SameAccountRetryDeadline.IsZero()
}

// sameAccountRetryLogLimit reports the retry cap that actually applies, so the
// structured retry logs never print a retry_count above the retry_limit they
// report (see upstream #9245). 本仓 OAuth 429 窗口同样按次数封顶（#248），
// 因此不会出现上游那种「窗口内不限次数、记 -1」的情况。
func sameAccountRetryLogLimit(failoverErr *service.UpstreamFailoverError, retryLimit int) int {
	if failoverErr == nil || failoverErr.SameAccountRetryMax <= 0 {
		return retryLimit
	}
	if retryLimit <= 0 {
		return retryLimit
	}
	if failoverErr.SameAccountRetryMax < retryLimit {
		return failoverErr.SameAccountRetryMax
	}
	return retryLimit
}

// sameAccountRetryBudgetRemaining reports how much of the OAuth 429 deadline
// window is left. It is zero for budgets without a window and for windows that
// already elapsed, matching sameAccountRetryDeadlineAllows.
//
// The log field is emitted unconditionally so the event schema stays fixed for
// log pipelines.
func sameAccountRetryBudgetRemaining(failoverErr *service.UpstreamFailoverError) time.Duration {
	if !sameAccountRetryDeadlineBound(failoverErr) {
		return 0
	}
	remaining := time.Until(failoverErr.SameAccountRetryDeadline)
	if remaining <= 0 {
		return 0
	}
	return remaining
}

// effectiveSameAccountRetryLimit resolves the same-account retry budget.
//
// 两条来源，优先级不同：
//   - failoverErr.RuleRetryLimit（错误处理规则显式配的）—— **覆盖**账号基数，
//     不管那个基数取的是哪个值：非 pool-mode 或未显式配置时基数是默认的
//     defaultPoolModeRetryCount=3，管理员把 pool_mode_retry_count 显式设成
//     0/负数时基数是 0（禁用原地重试）。两种情况裸传 GetPoolModeRetryCount()
//     都会顶掉规则预算而错：基数默认 3、规则配了 5 时只会重试 3 次；基数为 0
//     时规则重试会静默退化成换号。
//   - failoverErr.SameAccountRetryMax（错误特有的上限，如 Grok 容量/流空闲）——
//     只能往下夹，且不覆盖账号显式设成 0（那表示禁用原地重试）。
func effectiveSameAccountRetryLimit(failoverErr *service.UpstreamFailoverError, account *service.Account) int {
	if account == nil {
		return 0
	}
	if failoverErr != nil && failoverErr.RuleRetryLimit != nil {
		return *failoverErr.RuleRetryLimit
	}
	if failoverErr != nil && failoverErr.SameAccountRetryMaxOverride != nil {
		if *failoverErr.SameAccountRetryMaxOverride <= 0 {
			return 0
		}
		limit := *failoverErr.SameAccountRetryMaxOverride
		if failoverErr.SameAccountRetryMax > 0 && failoverErr.SameAccountRetryMax < limit {
			return failoverErr.SameAccountRetryMax
		}
		return limit
	}
	limit := account.GetPoolModeRetryCount()
	if limit > 0 && failoverErr != nil && failoverErr.SameAccountRetryMax > 0 && failoverErr.SameAccountRetryMax < limit {
		return failoverErr.SameAccountRetryMax
	}
	return limit
}

// FailoverState 跨循环迭代共享的 failover 状态
type FailoverState struct {
	SwitchCount           int
	MaxSwitches           int
	FailedAccountIDs      map[int64]struct{}
	SameAccountRetryCount map[int64]int
	LastFailoverErr       *service.UpstreamFailoverError
	ForceCacheBilling     bool
	hasBoundSession       bool
	// boundAccountID 是请求开始时粘性会话绑定的账号（无绑定为 0），
	// 供 ForceCacheBillingFor 判断最终服务账号是否就是原绑定账号。
	boundAccountID int64

	// profitVetoedAccountIDs 记录被分组利润门终检否决的账号，是 FailedAccountIDs
	// 的子集。之所以单独维护：HandleSelectionExhausted 的 503 退避分支会清空
	// FailedAccountIDs，而利润否决在同一请求内的判定不会改变（下游倍率 D 已在
	// 请求开始冻结），被清空的账号会被立即重选并再次否决，形成没有任何上游请求、
	// SwitchCount 也不前进的活锁。清空后必须把它们放回排除集。
	profitVetoedAccountIDs map[int64]struct{}
	// profitVetoCount 本次请求累计的利润否决次数，用于 maxProfitVetoAttempts 上限。
	profitVetoCount int

	// attempts 请求级上游尝试总预算。nil 表示不限（未装配），行为与接入本预算
	// 之前一致。刻意用指针：Anthropic Messages 的兜底分组重试会在同一次请求里
	// 重建 FailoverState，预算必须跨重建共享，否则「原分组打满 + 兜底分组再打满」
	// 能让单次请求用掉两倍额度。
	attempts *requestAttemptBudget
}

// NewFailoverState 创建 failover 状态
func NewFailoverState(maxSwitches int, hasBoundSession bool) *FailoverState {
	return &FailoverState{
		MaxSwitches:            maxSwitches,
		FailedAccountIDs:       make(map[int64]struct{}),
		SameAccountRetryCount:  make(map[int64]int),
		hasBoundSession:        hasBoundSession,
		profitVetoedAccountIDs: make(map[int64]struct{}),
	}
}

// WithUpstreamAttemptBudget 装配一个新的请求级上游尝试总预算
// （limit <= 0 表示不限）。调用方在单次请求里只构造一次 FailoverState 时用它。
// 设计成链式可选装配而非构造参数：未装配的测试用例仍按「不限」保持原语义。
func (s *FailoverState) WithUpstreamAttemptBudget(limit int) *FailoverState {
	if s == nil {
		return nil
	}
	budget := newRequestAttemptBudget(limit)
	s.attempts = &budget
	return s
}

// WithSharedUpstreamAttemptBudget 复用调用方持有的预算。单次请求里会重建
// FailoverState 的路径（Anthropic Messages 的兜底分组重试）必须走这个，
// 让重建前后共用同一个额度。
func (s *FailoverState) WithSharedUpstreamAttemptBudget(budget *requestAttemptBudget) *FailoverState {
	if s == nil {
		return nil
	}
	s.attempts = budget
	return s
}

// UpstreamAttempts 返回本次请求已消耗的上游尝试数（供日志与测试使用）。
func (s *FailoverState) UpstreamAttempts() int { return s.attempts.Used() }

// SetBoundAccountID 记录请求开始时粘性会话绑定的账号 ID。
// 仅在 hasBoundSession 为 true 时生效；调用方传入的 ID 必须在 failover
// 循环改写本地绑定变量之前取得。
func (s *FailoverState) SetBoundAccountID(accountID int64) {
	if s.hasBoundSession && accountID > 0 {
		s.boundAccountID = accountID
	}
}

// ForceCacheBillingFor 返回由 accountID 完成本次请求时是否强制缓存计费。
// failover 后最终回到粘性会话原绑定账号时，该账号的上游 usage 已如实反映
// 缓存命中，不再把 input_tokens 转为 cache_read 计费；其余情况沿用
// ForceCacheBilling。
func (s *FailoverState) ForceCacheBillingFor(accountID int64) bool {
	if !s.ForceCacheBilling {
		return false
	}
	return s.boundAccountID == 0 || accountID != s.boundAccountID
}

// RecordProfitVeto 记录一次分组利润门终检否决：把账号加入排除列表（同时登记到
// 利润否决集，使其不被 503 退避分支清掉）并递增否决计数。
//
// 返回 FailoverContinue 表示调用方可以继续重选下一个账号；返回 FailoverExhausted
// 表示本次请求的利润否决次数已达上限，调用方应按「无可用账号」终止，
// 不得继续 continue。
func (s *FailoverState) RecordProfitVeto(accountID int64) FailoverAction {
	s.FailedAccountIDs[accountID] = struct{}{}
	if s.profitVetoedAccountIDs == nil {
		s.profitVetoedAccountIDs = make(map[int64]struct{})
	}
	s.profitVetoedAccountIDs[accountID] = struct{}{}
	s.profitVetoCount++
	if s.profitVetoCount >= maxProfitVetoAttempts {
		return FailoverExhausted
	}
	return FailoverContinue
}

// ProfitVetoCount 返回本次请求累计的利润否决次数（供日志使用）。
func (s *FailoverState) ProfitVetoCount() int { return s.profitVetoCount }

// allExclusionsAreProfitVetoed 判断排除列表是否已全部由利润门否决贡献。
// 此时清空 FailedAccountIDs 会被原样恢复，退避重试不会带来任何新候选。
func (s *FailoverState) allExclusionsAreProfitVetoed() bool {
	if len(s.profitVetoedAccountIDs) == 0 || len(s.FailedAccountIDs) == 0 {
		return false
	}
	for id := range s.FailedAccountIDs {
		if _, ok := s.profitVetoedAccountIDs[id]; !ok {
			return false
		}
	}
	return true
}

// HandleFailoverError 处理 UpstreamFailoverError，返回下一步动作。
// 包含：缓存计费判断、同账号重试、临时封禁、切换计数、Antigravity 延时。
func (s *FailoverState) HandleFailoverError(
	ctx context.Context,
	gatewayService TempUnscheduler,
	accountID int64,
	platform string,
	retryLimit int,
	failoverErr *service.UpstreamFailoverError,
) FailoverAction {
	// 客户端已断开：failover 只会用已取消的 context 重新选号并必然失败，
	// 不应再被当成账号耗尽处理（误报 502）。
	if ctx != nil && ctx.Err() != nil {
		return FailoverCanceled
	}
	s.LastFailoverErr = failoverErr
	if failoverErr == nil || !failoverErr.ShouldRetryNextAccount() {
		return FailoverExhausted
	}

	// 请求级总预算：走到这里说明本次上游尝试已经失败且允许继续推进。无论下一步
	// 是同号原地重试还是换号，都先消耗同一个额度——这是唯一能同时兜住两个维度
	// 的闸门（#248）。
	//
	// 耗尽时抢在下面全部分支之前终止，两个都是有意的：
	//   - 不设 ForceCacheBilling：该标记只被后续尝试的计费读到（调用方都在循环
	//     开头或 usage 提交处读），耗尽后不存在后续尝试。
	//   - 不做临时封禁：这是请求级闸门，「本请求已经烧掉多少次尝试」与账号健康
	//     无关，不该顺手把账号摘出候选池。
	if !s.attempts.Consume() {
		logAttemptBudgetExhausted(failoverLog(ctx), "gateway.failover_upstream_attempt_budget_exhausted",
			accountID, failoverErr.StatusCode, s.attempts)
		return FailoverExhausted
	}

	// 同账号重试不算切换账号，粘性会话仅在实际切换时强制缓存计费。
	retryCount := s.SameAccountRetryCount[accountID]
	sameAccountRetry := sameAccountRetryAllowed(failoverErr, retryCount, retryLimit)
	if needForceCacheBilling(s.hasBoundSession, failoverErr, sameAccountRetry) {
		s.ForceCacheBilling = true
	}

	// 同账号重试：对 RetryableOnSameAccount 的临时性错误，先在同一账号上重试。
	// 重试次数上限 retryLimit 由调用方传入（账号级 pool_mode_retry_count 配置）。
	if sameAccountRetry {
		s.SameAccountRetryCount[accountID]++
		retryDelay := sameAccountRetryDelayFor(failoverErr, s.SameAccountRetryCount[accountID])
		retryFields := appendUpstreamRetryAfterField([]zap.Field{
			zap.Int64("account_id", accountID),
			zap.Int("upstream_status", failoverErr.StatusCode),
			zap.Int("same_account_retry_count", s.SameAccountRetryCount[accountID]),
			zap.Int("same_account_retry_max", sameAccountRetryLogLimit(failoverErr, retryLimit)),
			zap.Duration("retry_delay", retryDelay),
			zap.Duration("retry_budget_remaining", sameAccountRetryBudgetRemaining(failoverErr)),
		}, failoverErr)
		failoverLog(ctx).Warn("gateway.failover_same_account_retry", retryFields...)
		if !sleepWithContext(ctx, retryDelay) {
			return FailoverCanceled
		}
		return FailoverContinue
	}

	// 同账号重试用尽，执行临时封禁
	if failoverErr.RetryableOnSameAccount {
		gatewayService.TempUnscheduleRetryableError(ctx, accountID, platform, failoverErr)
	}

	// 加入失败列表
	s.FailedAccountIDs[accountID] = struct{}{}

	// 检查是否耗尽
	if s.SwitchCount >= s.MaxSwitches {
		return FailoverExhausted
	}

	// 递增切换计数
	s.SwitchCount++
	switchFields := appendUpstreamRetryAfterField([]zap.Field{
		zap.Int64("account_id", accountID),
		zap.Int("upstream_status", failoverErr.StatusCode),
		zap.Int("switch_count", s.SwitchCount),
		zap.Int("max_switches", s.MaxSwitches),
	}, failoverErr)
	failoverLog(ctx).Warn("gateway.failover_switch_account", switchFields...)

	// Antigravity 平台换号线性递增延时
	if platform == service.PlatformAntigravity {
		delay := time.Duration(s.SwitchCount-1) * time.Second
		if !sleepWithContext(ctx, delay) {
			return FailoverCanceled
		}
	}

	return FailoverContinue
}

// HandleSelectionExhausted 处理选号失败（所有候选账号都在排除列表中）时的退避重试决策。
// 针对 Antigravity 单账号分组的 503 (MODEL_CAPACITY_EXHAUSTED) 场景：
// 清除排除列表、等待退避后重新选号。
//
// 返回 FailoverContinue 时，调用方应设置 SingleAccountRetry context 并 continue。
// 返回 FailoverExhausted 时，调用方应返回错误响应。
// 返回 FailoverCanceled 时，调用方应直接 return。
func (s *FailoverState) HandleSelectionExhausted(ctx context.Context) FailoverAction {
	// 客户端已断开时选号失败是 context canceled 的必然结果，
	// 不代表账号耗尽，直接按取消终止。
	if ctx.Err() != nil {
		return FailoverCanceled
	}

	if s.LastFailoverErr != nil &&
		s.LastFailoverErr.StatusCode == http.StatusServiceUnavailable &&
		s.SwitchCount <= s.MaxSwitches {

		// 排除列表全由利润门否决贡献时，清空后会被原样恢复：退避重试拿不到
		// 任何新候选，而利润否决不推进 SwitchCount，退避条件将永远成立。
		// 这里直接判定耗尽，避免每 2s 空转一轮的活锁。
		if s.allExclusionsAreProfitVetoed() {
			failoverLog(ctx).Warn("gateway.failover_selection_exhausted_by_profit_veto",
				zap.Int("profit_veto_count", s.profitVetoCount),
				zap.Int("excluded_accounts", len(s.FailedAccountIDs)),
			)
			return FailoverExhausted
		}

		failoverLog(ctx).Warn("gateway.failover_single_account_backoff",
			zap.Duration("backoff_delay", singleAccountBackoffDelay),
			zap.Int("switch_count", s.SwitchCount),
			zap.Int("max_switches", s.MaxSwitches),
		)
		if !sleepWithContext(ctx, singleAccountBackoffDelay) {
			return FailoverCanceled
		}
		failoverLog(ctx).Warn("gateway.failover_single_account_retry",
			zap.Int("switch_count", s.SwitchCount),
			zap.Int("max_switches", s.MaxSwitches),
		)
		s.FailedAccountIDs = make(map[int64]struct{})
		// 利润门否决的账号不参与退避重试的解除：判定依据（冻结的下游倍率）在
		// 同一请求内不变，放它们回池只会被再次否决。
		for id := range s.profitVetoedAccountIDs {
			s.FailedAccountIDs[id] = struct{}{}
		}
		return FailoverContinue
	}
	return FailoverExhausted
}

// needForceCacheBilling 判断 failover 时是否需要强制缓存计费。
// 粘性会话实际切换账号、或上游明确标记时，将 input_tokens 转为 cache_read 计费。
func needForceCacheBilling(hasBoundSession bool, failoverErr *service.UpstreamFailoverError, sameAccountRetry bool) bool {
	return (hasBoundSession && !sameAccountRetry) || (failoverErr != nil && failoverErr.ForceCacheBilling)
}

// failoverClientGone 判断下游客户端是否已断开（请求 context 已取消）。
// 客户端断开后 failover 必须静默终止：用已取消的 context 重新选号只会得到
// context.Canceled，并被误报成账号耗尽（通用 502）；上游 detach 的在途请求
// 照常完成计费，但不再为无人接收的响应启动新的上游尝试。
// 响应尚未提交时把状态码标记为 499（client closed request），供访问日志归类。
func failoverClientGone(c *gin.Context) bool {
	if c == nil || c.Request == nil || c.Request.Context().Err() == nil {
		return false
	}
	// 先停 compact 心跳（接管 ResponseWriter，建立 happens-before），与
	// handleStreamingAwareError/errorResponse 等终结路径对齐，避免心跳
	// goroutine 与下面的状态标记并发触碰同一 writer。心跳已提交 200 时
	// 状态码已固化，不再标 499。
	if service.StopOpenAICompactSSEKeepaliveCommitted(c) {
		return true
	}
	if !c.Writer.Written() {
		c.Status(statusClientClosedRequest)
	}
	return true
}

// sleepWithContext 等待指定时长，返回 false 表示 context 已取消。
func sleepWithContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
