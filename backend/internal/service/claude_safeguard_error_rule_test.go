//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Claude Safeguard 是请求级风控命中：HTTP 错误路径上不能被错误处理规则引擎换号
// 或透传抢走，必须落到内置路径打标记、回 400、不惩罚账号。

const safeguardHTTPErrorBody = `{"type":"error","error":{"type":"invalid_request_error","message":"This request triggered cyber-related safeguards (https://www.anthropic.com/legal/aup)."}}`

const streamErrorSafeguardFrame = "event: error\ndata: " + safeguardHTTPErrorBody + "\n\n"

func safeguardCatchAllFailoverRule(statusCodes ...int) *ErrorHandlingRuleSettings {
	return &ErrorHandlingRuleSettings{
		Enabled: true,
		Rules: []ErrorHandlingRule{{
			ID: "catch-all-failover", StatusCodes: statusCodes, Action: ErrorHandlingActionFailover,
		}},
	}
}

func TestDecideErrorHandlingRuleSkipsClaudeSafeguard(t *testing.T) {
	svc := newErrorHandlingRuleService(t, safeguardCatchAllFailoverRule(http.StatusBadRequest, http.StatusForbidden))
	account := newErrorHandlingRuleForwardAccount()
	opts := errorHandlingRuleDecisionOptions{Attempt: 1, RetryStart: time.Now()}

	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden} {
		var tracker errorHandlingRuleTracker
		decision := svc.decideErrorHandlingRule(context.Background(), &tracker, account, status, []byte(safeguardHTTPErrorBody), "claude-sonnet-4-5", opts)
		require.False(t, decision.Matched, "status %d 的 Safeguard 拦截不能被规则命中", status)
	}

	// 对照：同状态码的普通错误仍然命中规则，排除只针对 Safeguard。
	var tracker errorHandlingRuleTracker
	decision := svc.decideErrorHandlingRule(context.Background(), &tracker, account, http.StatusBadRequest, []byte(`{"error":{"message":"prompt is too long"}}`), "claude-sonnet-4-5", opts)
	require.True(t, decision.Matched)
}

func TestForwardSafeguardHTTPErrorBypassesErrorHandlingRule(t *testing.T) {
	cases := []struct {
		name    string
		account *Account
		status  int
	}{
		{name: "standard-400", account: newErrorHandlingRuleForwardAccount(), status: http.StatusBadRequest},
		{name: "passthrough-400", account: newErrorHandlingRulePassthroughAccount(), status: http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &sequencedHTTPUpstream{responses: []sequencedUpstreamResponse{{status: tc.status, body: safeguardHTTPErrorBody}}}
			svc := newErrorHandlingRuleForwardService(t, upstream, safeguardCatchAllFailoverRule(tc.status))
			svc.tlsFPProfileService = &TLSFingerprintProfileService{}
			c, _ := newErrorHandlingRuleTestContextWithRecorder()

			_, err := svc.Forward(context.Background(), c, tc.account, newErrorHandlingRuleTestParsed(t))

			var failoverErr *UpstreamFailoverError
			require.False(t, errors.As(err, &failoverErr), "Safeguard 拦截不能换号重放被拦的 prompt")
			require.Equal(t, 1, upstream.calls)
			mark := GetOpsCyberPolicy(c)
			require.NotNil(t, mark, "Safeguard 标记必须打上")
			require.Equal(t, ContentModerationActionClaudeSafeguard, mark.Action)
			for _, ev := range opsUpstreamErrorEvents(t, c) {
				require.NotContains(t, ev.Kind, "error_handling_rule_", "规则引擎不应被问到")
			}
		})
	}
}

func TestAntigravityErrorHandlingRuleOverrideSkipsClaudeSafeguard(t *testing.T) {
	svc := &AntigravityGatewayService{settingService: newAntigravityRuleSettingService(t, ErrorHandlingRule{
		ID: "antigravity-catch-all", StatusCodes: []int{http.StatusBadRequest}, Action: ErrorHandlingActionFailover,
		Platforms: []string{PlatformAntigravity},
	})}

	c, _ := newAntigravityRuleTestContext()
	failoverErr, handled := svc.antigravityErrorHandlingRuleOverride(context.Background(), c, antigravityErrorHandlingRuleInput{
		Account: antigravityRuleAccount(), StatusCode: http.StatusBadRequest,
		Body: []byte(safeguardHTTPErrorBody), ReqModel: "claude-sonnet-4-5",
	})
	require.False(t, handled)
	require.Nil(t, failoverErr)

	// 对照：非 Claude 模型上的普通 content_policy 错误不属于 Safeguard，规则照常生效。
	c, _ = newAntigravityRuleTestContext()
	failoverErr, handled = svc.antigravityErrorHandlingRuleOverride(context.Background(), c, antigravityErrorHandlingRuleInput{
		Account: antigravityRuleAccount(), StatusCode: http.StatusBadRequest,
		Body:     []byte(`{"error":{"code":"content_policy_violation","message":"image rejected"}}`),
		ReqModel: "gemini-nano-banana-3",
	})
	require.True(t, handled)
	require.NotNil(t, failoverErr)
}

// 签名整流重试后的流如果被 Safeguard 拦截，同样按风控命中回 400，不换号。
func TestForwardStreamSafeguardAfterSignatureRetryDoesNotFailOver(t *testing.T) {
	upstream := &streamErrorEventUpstream{bodies: []func() io.ReadCloser{
		staticStreamBody(streamErrorSignatureFrame),
		staticStreamBody(streamErrorSafeguardFrame),
	}}
	svc := newStreamErrorEventForwardService(t, upstream, 0, apiKeySignatureRectifierOn())
	c, recorder := newErrorHandlingRuleTestContextWithRecorder()

	_, err := svc.Forward(context.Background(), c, newErrorHandlingRuleForwardAccount(), newStreamErrorEventThinkingParsed(t))

	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr), "重试后的 Safeguard 拦截不能换号")
	require.ErrorContains(t, err, "claude safeguard")
	require.Equal(t, 2, upstream.calls(), "只整流一次")
	require.NotNil(t, GetOpsCyberPolicy(c))
	require.True(t, IsResponseCommitted(c))
	require.Contains(t, recorder.Body.String(), "safeguards")
}

// NB3 在非 Gemini 分组（如 antigravity）与无分组 Key 上也能显式请求 8K，
// 预占必须按 8K 默认价估算，不能只按分组价格表的 1K/2K/4K。
func TestInflightEstimate_NanoBanana3IncludesDefault8KTier(t *testing.T) {
	svc := newInflightEstimateGateway(t, nil)
	groupID := int64(41)
	cases := map[string]*APIKey{
		"antigravity-group": {User: &User{ID: 1}, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformAntigravity, RateMultiplier: 1}},
		"no-group":          {User: &User{ID: 1}},
	}
	for name, apiKey := range cases {
		t.Run(name, func(t *testing.T) {
			est, priced := svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{Model: "gemini-nano-banana-3", Kind: InflightEstimateImage, Units: 1})
			require.True(t, priced)
			require.GreaterOrEqual(t, est, 0.3402, "预占应覆盖 NB3 默认 8K 价")
		})
	}
	// 共享的只读档位切片不能被追加污染。
	require.Equal(t, []string{ImageBillingSize1K, ImageBillingSize2K, ImageBillingSize4K}, ImageSizeTierOrder)
}
