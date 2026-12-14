//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/stretchr/testify/require"
)

// #189：错误处理规则接入 OpenAI 侧。
//
// 引擎原先 11 个（实测 8 个）调用点全在 *GatewayService 上，OpenAI 走独立类型
// *OpenAIGatewayService，调用点 0 —— 所以「只加一个平台勾选框」是空壳。这里补的是
// 真正的执行层：把平台中立的决策映射到既有的 UpstreamFailoverError 字段。

func newOpenAIRuleSettingService(t *testing.T, rules ...ErrorHandlingRule) *SettingService {
	t.Helper()
	payload, err := json.Marshal(ErrorHandlingRuleSettings{
		Enabled: true, DefaultRetryCount: 1, Rules: rules,
	})
	require.NoError(t, err)
	repo := &gatewayTTLSettingRepo{data: map[string]string{
		SettingKeyErrorHandlingRules: string(payload),
	}}
	return NewSettingService(repo, &config.Config{})
}

func newOpenAIRuleService(t *testing.T, upstream *failingOpenAIHTTPUpstream, rules ...ErrorHandlingRule) *OpenAIGatewayService {
	t.Helper()
	return &OpenAIGatewayService{
		accountRepo:    &openaiTransportAccountRepoStub{},
		httpUpstream:   upstream,
		settingService: newOpenAIRuleSettingService(t, rules...),
		cfg: &config.Config{
			Security: config.SecurityConfig{
				URLAllowlist: config.URLAllowlistConfig{Enabled: false},
			},
		},
	}
}

func openAIRuleAccount() *Account {
	return &Account{
		ID: 1001, Name: "upstream-img2", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
	}
}

var openAILostPingErr = errors.New(`Post "https://upstream.example.com/v1/images/edits": http2: client connection lost`)

// 事故复刻：lost-ping 是传输层错误，没有 HTTP 状态码（那批请求的
// upstream_status_code 在库里是 NULL）。合成 502 + OpenAI 形状错误体后喂给引擎，
// 规则才有东西可匹配。
func TestOpenAIErrorHandlingRule_TransportErrorMatchesSynthetic502(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
		ID: "images-lost-ping", Name: "images 连接丢失换号",
		StatusCodes: []int{502}, Keywords: []string{"connection lost"},
		Action: ErrorHandlingActionFailover, Platforms: []string{PlatformOpenAI},
	})
	c, _ := newOpenAITransportErrTestContext()

	err := svc.handleOpenAIUpstreamTransportError(context.Background(), c, openAIRuleAccount(), openAILostPingErr, false)

	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr))
	require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
	require.Equal(t, "images-lost-ping", failoverErr.ErrorRuleID)
	require.False(t, failoverErr.RetryableOnSameAccount, "failover 动作是换号，不是同号重试")

	// upstream_errors 里出现 error_handling_rule_* 是判断「引擎有没有被绕过」的唯一抓手。
	events := opsUpstreamErrorEvents(t, c)
	require.NotEmpty(t, events)
	require.Equal(t, "error_handling_rule_failover", events[len(events)-1].Kind)
}

func TestOpenAIErrorHandlingRule_BodyReadErrorMatchesSynthetic502(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
		ID: "body-read-lost-ping", Name: "body 读取中断换号",
		StatusCodes: []int{502}, Keywords: []string{"connection lost"},
		Action: ErrorHandlingActionFailover, Platforms: []string{PlatformOpenAI},
	})
	c, _ := newOpenAITransportErrTestContext()

	err := svc.handleOpenAIUpstreamResponseBodyReadError(
		context.Background(), c, openAIRuleAccount(), openAILostPingErr, true, "")

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, "body-read-lost-ping", failoverErr.ErrorRuleID)
	events := opsUpstreamErrorEvents(t, c)
	require.Len(t, events, 2)
	require.Equal(t, "request_error", events[0].Kind)
	require.Equal(t, "error_handling_rule_failover", events[1].Kind)
}

func TestOpenAIErrorHandlingRule_RetryActionSetsSameAccountBudget(t *testing.T) {
	retry := 2
	svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
		ID: "retry-rule", StatusCodes: []int{502}, Keywords: []string{"connection lost"},
		Action: ErrorHandlingActionRetry, RetryCount: &retry, Platforms: []string{PlatformOpenAI},
	})
	c, _ := newOpenAITransportErrTestContext()

	err := svc.handleOpenAIUpstreamTransportError(context.Background(), c, openAIRuleAccount(), openAILostPingErr, false)

	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr))
	require.True(t, failoverErr.RetryableOnSameAccount)
	require.NotNil(t, failoverErr.RuleRetryLimit, "规则驱动的重试预算必须显式带出来，"+
		"否则 effectiveSameAccountRetryLimit 会裸用账号的 GetPoolModeRetryCount() 兜底"+
		"（非 pool-mode 或未显式配置时是默认值 3），跟规则配的次数不一致时会被顶掉")
	require.Equal(t, 2, *failoverErr.RuleRetryLimit)
}

func TestOpenAIErrorHandlingRule_PassthroughStopsAccountRotation(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
		ID: "passthrough-rule", StatusCodes: []int{502}, Keywords: []string{"connection lost"},
		Action: ErrorHandlingActionPassthrough, Platforms: []string{PlatformOpenAI},
	})
	c, _ := newOpenAITransportErrTestContext()

	err := svc.handleOpenAIUpstreamTransportError(context.Background(), c, openAIRuleAccount(), openAILostPingErr, false)

	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr))
	require.False(t, failoverErr.ShouldRetryNextAccount(), "passthrough 必须立刻停止换号")
	require.Equal(t, ErrorHandlingExhaustedActionPassthrough, failoverErr.ExhaustedAction)
	require.NotEmpty(t, failoverErr.SafeErrorType)
	require.NotEmpty(t, failoverErr.SafeErrorMessage)
}

// 平台过滤：只勾了 anthropic 的规则不得对 OpenAI 账号生效。
func TestOpenAIErrorHandlingRule_AnthropicOnlyRuleDoesNotApply(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
		ID: "anthropic-only", StatusCodes: []int{502}, Keywords: []string{"connection lost"},
		Action: ErrorHandlingActionPassthrough, Platforms: []string{PlatformAnthropic},
	})
	c, _ := newOpenAITransportErrTestContext()

	err := svc.handleOpenAIUpstreamTransportError(context.Background(), c, openAIRuleAccount(), openAILostPingErr, false)

	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr))
	require.Empty(t, failoverErr.ErrorRuleID, "规则没勾 openai，不能命中")
	require.True(t, failoverErr.ShouldRetryNextAccount(), "未命中时保持内置行为：换号")
}

// 耗时门限：41s 才失败的那一批，图很可能已生成已计费，不该被重试型规则接住。
func TestOpenAIErrorHandlingRule_UpstreamLatencyCeiling(t *testing.T) {
	rule := ErrorHandlingRule{
		ID: "fast-fail-only", StatusCodes: []int{502}, Keywords: []string{"connection lost"},
		Action: ErrorHandlingActionPassthrough, Platforms: []string{PlatformOpenAI},
		MaxUpstreamLatencyMs: 5_000,
	}

	t.Run("耗时低于阈值时命中", func(t *testing.T) {
		svc := newOpenAIRuleService(t, nil, rule)
		c, _ := newOpenAITransportErrTestContext()
		SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, 504)

		err := svc.handleOpenAIUpstreamTransportError(context.Background(), c, openAIRuleAccount(), openAILostPingErr, false)

		var failoverErr *UpstreamFailoverError
		require.True(t, errors.As(err, &failoverErr))
		require.Equal(t, "fast-fail-only", failoverErr.ErrorRuleID)
	})

	t.Run("耗时高于阈值时不命中", func(t *testing.T) {
		svc := newOpenAIRuleService(t, nil, rule)
		c, _ := newOpenAITransportErrTestContext()
		SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, 41_000)

		err := svc.handleOpenAIUpstreamTransportError(context.Background(), c, openAIRuleAccount(), openAILostPingErr, false)

		var failoverErr *UpstreamFailoverError
		require.True(t, errors.As(err, &failoverErr))
		require.Empty(t, failoverErr.ErrorRuleID)
	})
}

// 客户端已断开时 handleOpenAIUpstreamTransportError 本来就不换号也不停号；
// 规则不得把这条路径改成 failover。
func TestOpenAIErrorHandlingRule_ContextCanceledStillSkipsRule(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
		ID: "any-502", StatusCodes: []int{502}, Action: ErrorHandlingActionFailover,
		Platforms: []string{PlatformOpenAI},
	})
	c, _ := newOpenAITransportErrTestContext()

	err := svc.handleOpenAIUpstreamTransportError(context.Background(), c, openAIRuleAccount(), context.Canceled, false)

	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr), "客户端已断开：既不换号也不套规则")
	require.ErrorIs(t, err, context.Canceled)
}

// ==================== 内置独占：规则抢不走 ====================

func TestOpenAIBuiltinOwnsError(t *testing.T) {
	cyberBody := []byte(`{"error":{"code":"cyber_policy","message":"blocked by cyber policy"}}`)
	contextWindowBody := []byte(`{"error":{"message":"Your input exceeds the context window of this model"}}`)

	tests := []struct {
		name       string
		statusCode int
		msg        string
		body       []byte
		account    *Account
		released   bool
		want       bool
	}{
		{
			// request-scoped：换号/重试都是空耗，还误伤凭据
			name: "cyber policy 归内置", statusCode: http.StatusBadRequest,
			msg:  "blocked by cyber policy",
			body: cyberBody, account: openAIRuleAccount(), want: true,
		},
		{
			// 确定性错误，换任何号都复现
			name: "context window 归内置", statusCode: http.StatusBadRequest,
			msg:  "Your input exceeds the context window of this model",
			body: contextWindowBody, account: openAIRuleAccount(), want: true,
		},
		{
			// 跨 switch 的计数器，规则插进去会算乱
			name: "OAuth 账号的 429 归内置", statusCode: http.StatusTooManyRequests,
			msg: "rate limited", body: []byte(`{"error":{"message":"rate limited"}}`),
			account: &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, want: true,
		},
		{
			name: "OAuth 429 放行给规则后不再独占", statusCode: 429, msg: "rate limited",
			body:    []byte(`{"error":{"message":"rate limited"}}`),
			account: &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, released: true, want: false,
		},
		{
			name: "放行标记不影响 body too large 独占", statusCode: 413, msg: "request body too large",
			body:    []byte(`{"error":{"message":"request body too large"}}`),
			account: &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, released: true, want: true,
		},
		{
			name: "API Key 账号的 429 规则可覆盖", statusCode: http.StatusTooManyRequests,
			msg: "rate limited", body: []byte(`{"error":{"message":"rate limited"}}`),
			account: openAIRuleAccount(), want: false,
		},
		{
			name: "普通 502 规则可覆盖", statusCode: http.StatusBadGateway,
			msg: "bad gateway", body: []byte(`{"error":{"message":"bad gateway"}}`),
			account: openAIRuleAccount(), want: false,
		},
		// 以下三类归内置：newOpenAIUpstreamFailoverError 会给它们算出
		// Reason / Scope / Stage / ClientStatusCode / ClientMessage /
		// RequestScopedTransient，而规则版错误是另起一个 UpstreamFailoverError，
		// 带不出这些字段 —— 一条宽泛规则会把 413 的专用文案、凭据失败的归因、
		// 容量削峰的「不扣账号健康分」一起清零。
		{
			name: "body too large 归内置", statusCode: http.StatusRequestEntityTooLarge,
			msg:     "request body too large",
			body:    []byte(`{"error":{"message":"request body too large"}}`),
			account: openAIRuleAccount(), want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, openAIBuiltinOwnsError(tt.statusCode, tt.msg, tt.body, tt.account, tt.released))
		})
	}
}

// Grok 内容策略拒绝同样归内置：文本推理走 OpenAIGatewayService（openai / grok /
// kimi / zhipu / deepseek 共同宿主），三道平台闸门打开之前 Platform=grok 从未到达
// 这里，isGrokContentPolicyRejection 这一条独占分支因此补在 openAIBuiltinOwnsError
// 里而不是在更早的物理 return——grok media 侧的 grokMediaBuiltinOwnsError 已经有
// 同一条判据，这里是"双保险"两端对齐，不是重复。
func TestOpenAIBuiltinOwnsError_GrokContentPolicyRejection(t *testing.T) {
	grokAccount := grokMediaRuleAccount()
	contentPolicyBody := []byte(`{"error":{"code":"new_sensitive","message":"image is sensitive"}}`)

	require.True(t, openAIBuiltinOwnsError(http.StatusForbidden, "image is sensitive", contentPolicyBody, grokAccount, false),
		"Grok 内容策略拒绝必须归内置独占，否则一条宽泛的 403 规则会把它接管")

	// 同样的 403，但 body 不是内容策略拒绝时规则仍可覆盖——不能把整个 Grok 403 都锁死。
	notContentPolicyBody := []byte(`{"error":{"code":"forbidden","message":"some other reason"}}`)
	require.False(t, openAIBuiltinOwnsError(http.StatusForbidden, "some other reason", notContentPolicyBody, grokAccount, false))

	// 非 Grok 账号即便 body 长得像内容策略拒绝也不受影响：判据里显式挂了平台条件。
	require.False(t, openAIBuiltinOwnsError(http.StatusForbidden, "image is sensitive", contentPolicyBody, openAIRuleAccount(), false))
}

// 端到端钉住测试：一条完全合理的「403 → 换号」规则（管理员视角，403 通常意味着鉴权
// 失败）打到 Grok 平台上时，不得接管内容策略拒绝——否则每一条被拒的用户 prompt 都会
// 扫空整个 Grok 账号池（同一个确定性错误在任何账号上都复现），客户端还会丢失专用的
// 403 invalid_request_error + grokContentPolicyClientMessage 文案，换成规则引擎的
// 通用耗尽错误。这条测试驱动的是真实调用序列
// （failoverOpenAIUpstreamHTTPError → handleErrorResponse，见
// openai_gateway_chat_completions.go:389-391 的实际接线），而不是单独调用
// openAIBuiltinOwnsError，用来证明"没有更早的物理 return 能救它"这条结论在集成层面
// 同样成立。
func TestOpenAIErrorHandlingRule_GrokContentPolicyRejectionBypassesEngine(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
		ID: "broad-403-failover", Name: "403 换号",
		StatusCodes: []int{403}, Action: ErrorHandlingActionFailover,
		Platforms: []string{PlatformGrok},
	})
	svc.accountRepo = &grokQuotaAccountRepo{}
	account := grokMediaRuleAccount()
	body := []byte(`{"error":{"code":"new_sensitive","message":"image is sensitive"}}`)
	c, rec := newGrokMediaRuleTestContext()

	resp := &http.Response{
		StatusCode: http.StatusForbidden,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
	}

	// 第一步：failoverOpenAIUpstreamHTTPError 是规则引擎在文本推理路径上的接线点。
	// 内置结论是不换号（isGrokContentPolicyRejection → shouldFailoverGrokUpstreamError
	// 恒 false），规则引擎必须尊重 BuiltinOwns、报告未命中，调用方才会继续走到
	// handleErrorResponse 的专用分支。
	foErr := svc.failoverOpenAIUpstreamHTTPError(context.Background(), c, account, resp,
		body, "image is sensitive", "grok-imagine")
	require.Nil(t, foErr, "内容策略拒绝不得被规则引擎接管为 failover 错误")
	events := opsUpstreamErrorEvents(t, c)
	for _, ev := range events {
		require.NotEqual(t, "error_handling_rule_failover", ev.Kind,
			"不该出现规则接管的事件——内容策略拒绝必须由内置兜底处理")
	}

	// 第二步：调用方在 foErr==nil 时会继续走 handleErrorResponse（真实序列里紧接着的
	// 下一行），断言最终交付给客户端的确实是专用文案，不是规则引擎的产物。
	resp2 := &http.Response{
		StatusCode: http.StatusForbidden,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
	result, err := svc.handleErrorResponse(context.Background(), resp2, c, account, body, "grok-imagine")
	require.Nil(t, result)
	require.Error(t, err)

	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr),
		"规则引擎产出的错误是 *UpstreamFailoverError；这里必须不是")

	require.Equal(t, http.StatusForbidden, rec.Code)
	var payload struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	require.Equal(t, "invalid_request_error", payload.Error.Type)
	require.Equal(t, grokContentPolicyClientMessage(body), payload.Error.Message,
		"客户端必须拿到专用的内容策略拒绝文案，不是规则引擎/通用错误处理链改写过的消息")
}

// access-state 与 request-scoped 容量削峰同样归内置。用各自的判定函数取真实样本，
// 避免把 marker 表硬编码进测试。
func TestOpenAIBuiltinOwnsError_TypedClassificationsReserved(t *testing.T) {
	accessStateBody := []byte(`{"error":{"message":"Your account is not active","code":"account_deactivated"}}`)
	if !isOpenAIHTTPUpstreamAccessStateError(http.StatusForbidden, "", accessStateBody) {
		t.Skip("access-state marker 表已变，样本失效")
	}
	require.True(t, openAIBuiltinOwnsError(
		http.StatusForbidden, "Your account is not active", accessStateBody, openAIRuleAccount(), false))
}

// 规则未命中时，转发路径必须一行行为不变：override 报告 handled=false。
func TestOpenAIErrorHandlingRuleOverride_NoMatchLeavesBuiltinPath(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
		ID: "only-429", StatusCodes: []int{429}, Action: ErrorHandlingActionPassthrough,
		Platforms: []string{PlatformOpenAI},
	})
	c, _ := newOpenAITransportErrTestContext()

	ruleErr, handled := svc.openAIErrorHandlingRuleOverride(context.Background(), c, openAIErrorHandlingRuleInput{
		Account: openAIRuleAccount(), StatusCode: http.StatusBadGateway,
		Body: []byte(`{"error":{"message":"bad gateway"}}`), ReqModel: "gpt-image-1", BuiltinWillFailover: true,
	})

	require.False(t, handled)
	require.Nil(t, ruleErr)
	require.Empty(t, opsUpstreamErrorEvents(t, c), "未命中不得留下规则事件")
}

func TestOpenAIErrorHandlingRuleOverride_HTTPErrorResponseMatches(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
		ID: "http-429", StatusCodes: []int{429}, Action: ErrorHandlingActionFailover,
		Platforms: []string{PlatformOpenAI},
	})
	c, _ := newOpenAITransportErrTestContext()

	ruleErr, handled := svc.openAIErrorHandlingRuleOverride(context.Background(), c, openAIErrorHandlingRuleInput{
		Account: openAIRuleAccount(), StatusCode: http.StatusTooManyRequests,
		Body: []byte(`{"error":{"message":"rate limited"}}`), ReqModel: "gpt-image-1", BuiltinWillFailover: true,
	})

	require.True(t, handled)
	require.NotNil(t, ruleErr)
	require.Equal(t, "http-429", ruleErr.ErrorRuleID)
	require.Equal(t, http.StatusTooManyRequests, ruleErr.StatusCode)
}

// ==================== 以下为 PR #194 评审后的补丁覆盖 ====================

// newMatchAllErrorPassthroughService 造一条命中 400 的「错误透传规则」。
func newMatchAllErrorPassthroughService(t *testing.T) *ErrorPassthroughService {
	t.Helper()
	respCode := http.StatusTeapot
	customMessage := "上游请求失败"
	svc := &ErrorPassthroughService{}
	svc.setLocalCache([]*model.ErrorPassthroughRule{{
		ID: 1, Name: "openai-400", Enabled: true, Priority: 1,
		ErrorCodes:   []int{http.StatusBadRequest},
		MatchMode:    model.MatchModeAll,
		Platforms:    []string{PlatformOpenAI},
		ResponseCode: &respCode, CustomMessage: &customMessage,
		// SkipMonitoring: true 与 Gemini/Antigravity/Grok media 侧的同名 helper
		// （newGeminiMatchAllErrorPassthroughService 等）保持一致：#228 task-12
		// 复核发现本测试此前没设这个字段，导致 OpsSkipPassthroughKey 这条断言在
		// OpenAI 侧从来没被真正驱动过——加上才能让下面新增的end-to-end断言成立。
		SkipMonitoring: true,
	}})
	return svc
}

// exhausted_action=passthrough 的消费点要求 SafeErrorType/Message 都非空。只在
// passthrough **动作**上填的话，「换号 + 耗尽后原样返回上游错误」这条配置会静默
// 退化成通用 502 —— 而它接近本 Issue 推荐的 images 配置。
func TestOpenAIErrorHandlingRule_SafeErrorFilledForEveryAction(t *testing.T) {
	body := []byte(`{"error":{"type":"server_error","message":"upstream exploded"}}`)
	for _, action := range []string{
		ErrorHandlingActionFailover, ErrorHandlingActionRetry, ErrorHandlingActionPassthrough,
	} {
		t.Run(action, func(t *testing.T) {
			svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
				ID: "rule-" + action, StatusCodes: []int{500}, Action: action,
				ExhaustedAction: ErrorHandlingExhaustedActionPassthrough,
				Platforms:       []string{PlatformOpenAI},
			})
			c, _ := newOpenAITransportErrTestContext()

			ruleErr, handled := svc.openAIErrorHandlingRuleOverride(context.Background(), c, openAIErrorHandlingRuleInput{
				Account: openAIRuleAccount(), StatusCode: http.StatusInternalServerError,
				Body: body, ReqModel: "gpt-4o", BuiltinWillFailover: true,
			})

			require.True(t, handled)
			require.Equal(t, "server_error", ruleErr.SafeErrorType)
			require.Equal(t, "upstream exploded", ruleErr.SafeErrorMessage)
			require.Equal(t, ErrorHandlingExhaustedActionPassthrough, ruleErr.ExhaustedAction)
		})
	}
}

// Kind / outcome 必须是**生效**动作。OpenAI 侧传 Tracker=nil，决策层会把 retry 恒
// 降级成 failover 并打 retry_tracker_missing —— 那个降级在这里是假的，直接拿来当
// outcome 会让 OpenObserve 里查不到任何 OpenAI 的规则重试。
func TestOpenAIErrorHandlingRule_KindUsesEffectiveAction(t *testing.T) {
	retry := 2
	svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
		ID: "retry-rule", StatusCodes: []int{500}, Action: ErrorHandlingActionRetry,
		RetryCount: &retry, Platforms: []string{PlatformOpenAI},
	})
	c, _ := newOpenAITransportErrTestContext()

	_, handled := svc.openAIErrorHandlingRuleOverride(context.Background(), c, openAIErrorHandlingRuleInput{
		Account: openAIRuleAccount(), StatusCode: http.StatusInternalServerError,
		Body: []byte(`{"error":{"message":"boom"}}`), ReqModel: "gpt-4o", BuiltinWillFailover: true,
	})

	require.True(t, handled)
	events := opsUpstreamErrorEvents(t, c)
	require.NotEmpty(t, events)
	require.Equal(t, "error_handling_rule_retry", events[len(events)-1].Kind)
}

// 规则接管会让调用方跳过 handleErrorResponse 那条链，而 setOpsUpstreamError 原先
// 只在那条链里调。不补的话，被规则接管的请求在 ops_error_logs 里 upstream_status_code
// 是 NULL —— 正是 #189 用来定案的那几列。
func TestOpenAIErrorHandlingRule_RecordsTopLevelOpsUpstreamError(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
		ID: "ops-rule", StatusCodes: []int{500}, Action: ErrorHandlingActionFailover,
		Platforms: []string{PlatformOpenAI},
	})
	c, _ := newOpenAITransportErrTestContext()

	_, handled := svc.openAIErrorHandlingRuleOverride(context.Background(), c, openAIErrorHandlingRuleInput{
		Account: openAIRuleAccount(), StatusCode: http.StatusInternalServerError,
		Body: []byte(`{"error":{"message":"boom"}}`), ReqModel: "gpt-4o", BuiltinWillFailover: true,
	})

	require.True(t, handled)
	status, ok := c.Get(OpsUpstreamStatusCodeKey)
	require.True(t, ok, "顶层 upstream_status_code 必须落下")
	require.Equal(t, http.StatusInternalServerError, status)
}

// 反面：传输层错误的合成 502 **绝不能**写进顶层 upstream_status_code。
// 那一列为 NULL 正是「这是传输层失败、根本没有 HTTP 响应」的判定依据 —— #189 就是靠
// `upstream_status_code IS NULL` 把那批 lost-ping 捞出来的。写成 502 会让它们
// 与真实上游 502 在库里彻底混同。
func TestOpenAIErrorHandlingRule_SyntheticStatusNotRecordedAsUpstreamStatus(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
		ID: "images-lost-ping", StatusCodes: []int{502}, Keywords: []string{"connection lost"},
		Action: ErrorHandlingActionFailover, Platforms: []string{PlatformOpenAI},
	})
	c, _ := newOpenAITransportErrTestContext()

	err := svc.handleOpenAIUpstreamTransportError(context.Background(), c, openAIRuleAccount(), openAILostPingErr, false)

	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr))
	require.Equal(t, "images-lost-ping", failoverErr.ErrorRuleID, "规则要命中，否则本用例没意义")

	_, ok := c.Get(OpsUpstreamStatusCodeKey)
	require.False(t, ok, "合成状态码只用于匹配，不得落进 ops_error_logs 顶层列")

	// upstream_errors 明细里同样保持 0（= 无 HTTP 响应），但 Kind 仍要带规则前缀。
	events := opsUpstreamErrorEvents(t, c)
	require.NotEmpty(t, events)
	last := events[len(events)-1]
	require.Equal(t, "error_handling_rule_failover", last.Kind)
	require.Zero(t, last.UpstreamStatusCode)
}

// 「错误处理规则」优先（2026-09-08 项目所有者反转 #228 非目标，旧名
// TestOpenAIErrorHandlingRule_YieldsToErrorPassthroughRule）。两个机制同时命中
// 同一个错误时规则引擎胜出：openai_gateway_forward.go 里 ruleHandled=true 会
// 直接 return ruleErr，生产路径上根本不会再调用 handleErrorResponse——所以这里
// 不能再像旧版那样直接调用 handleErrorResponse 来模拟"真实写路径"，那条调用在
// 规则命中后已经是生产不可达路径了。改为断言 openAIErrorHandlingRuleOverride
// 返回的 *UpstreamFailoverError 本身：ExhaustedAction/SafeErrorType/
// SafeErrorMessage/NextAccountAction 都是规则引擎自己算出来的，而不是透传规则
// 改写过的 CustomMessage；并确认 OpsSkipPassthroughKey 未被置位，证明
// applyErrorPassthroughRule 从未被调用到。
func TestOpenAIErrorHandlingRule_WinsOverErrorPassthroughRule(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, ErrorHandlingRule{
		ID: "broad-400", StatusCodes: []int{400}, Action: ErrorHandlingActionPassthrough,
		Platforms: []string{PlatformOpenAI},
	})
	body := []byte(`{"error":{"message":"invalid request"}}`)

	c, _ := newOpenAITransportErrTestContext()
	// 错误透传规则也命中同一个 400——用来证明两者同时命中时规则引擎胜出。
	BindErrorPassthroughService(c, newMatchAllErrorPassthroughService(t))
	failoverErr, handled := svc.openAIErrorHandlingRuleOverride(context.Background(), c, openAIErrorHandlingRuleInput{
		Account: openAIRuleAccount(), StatusCode: http.StatusBadRequest, Body: body, ReqModel: "gpt-4o",
	})
	require.True(t, handled, "两个机制同时命中时错误处理规则引擎胜出（2026-09-08 反转 #228 非目标）")
	require.NotNil(t, failoverErr)
	require.Equal(t, "broad-400", failoverErr.ErrorRuleID)
	require.Equal(t, ErrorHandlingExhaustedActionPassthrough, failoverErr.ExhaustedAction)
	require.Equal(t, NextAccountStop, failoverErr.NextAccountAction)
	// SafeErrorType/Message 来自规则引擎自己的 safeOpenAIError（从原始上游 body 里
	// 取），不是透传规则改写后的 CustomMessage："上游请求失败"——证明命中的确实是
	// 规则引擎的结果，透传规则连改写的机会都没有。
	require.Equal(t, "upstream_error", failoverErr.SafeErrorType)
	require.Equal(t, "invalid request", failoverErr.SafeErrorMessage)

	// OpsSkipPassthroughKey 只由 applyErrorPassthroughRule 置位；规则引擎胜出这条
	// 路径从未调用它，这里必须是未置位——否则说明透传规则偷偷跑过了。
	_, skipSet := c.Get(OpsSkipPassthroughKey)
	require.False(t, skipSet, "规则引擎胜出时不应该经过 applyErrorPassthroughRule")

	// 内置要换号的分支不受影响：不管透传规则命不命中，规则引擎该赢还是赢。
	c2, _ := newOpenAITransportErrTestContext()
	BindErrorPassthroughService(c2, newMatchAllErrorPassthroughService(t))
	_, handled2 := svc.openAIErrorHandlingRuleOverride(context.Background(), c2, openAIErrorHandlingRuleInput{
		Account: openAIRuleAccount(), StatusCode: http.StatusBadRequest, Body: body, ReqModel: "gpt-4o",
		BuiltinWillFailover: true,
	})
	require.True(t, handled2)
}

// TestOpenAIHandleErrorResponse_PassthroughRuleAloneStillApplies 是"透传规则单独
// 命中仍然生效"的守护测试：svc 没有绑定 settingService，错误处理规则引擎结构性
// 不可能命中（openAIErrorHandlingRulesActive 早退出），handleErrorResponse 的
// applyErrorPassthroughRule 调用是唯一活跃的机制。上面的反转只改变"两者同时命中"
// 这一种碰撞，这条覆盖率原本隐含在旧版 Yields 测试的 end-to-end 部分里，反转后
// 单独补一个，避免连带丢掉。
func TestOpenAIHandleErrorResponse_PassthroughRuleAloneStillApplies(t *testing.T) {
	svc := &OpenAIGatewayService{}
	body := []byte(`{"error":{"message":"invalid request"}}`)

	c, rec := newOpenAITransportErrTestContext()
	BindErrorPassthroughService(c, newMatchAllErrorPassthroughService(t))

	resp := &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
	}
	_, err := svc.handleErrorResponse(context.Background(), resp, c, openAIRuleAccount(), nil)
	require.Error(t, err)

	require.Equal(t, http.StatusTeapot, rec.Code)
	var payload struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	require.Equal(t, "上游请求失败", payload.Error.Message)

	skip, ok := c.Get(OpsSkipPassthroughKey)
	require.True(t, ok, "OpsSkipPassthroughKey 必须被置位，避免下游重复应用透传规则")
	require.Equal(t, true, skip)
}
