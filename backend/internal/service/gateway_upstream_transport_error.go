package service

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	// gatewayTransportReachabilityCooldown is how long a non-pool account is
	// temporarily unscheduled after a reachability failure on the
	// Anthropic/Bedrock or Gemini forward path (aligned with OpenAI).
	gatewayTransportReachabilityCooldown = 30 * time.Second
	// gatewayTransportProxyAuthCooldown is how long any account (including
	// pool-mode) is temporarily unscheduled after rejected proxy credentials.
	gatewayTransportProxyAuthCooldown = 10 * time.Minute
)

// gatewayTransportFailoverBody is the Anthropic-format error body attached to
// the failover error for a transport-level failure. Kept identical to the
// legacy inline 502 body so the client-visible payload is unchanged if
// failover is ultimately exhausted.
var gatewayTransportFailoverBody = []byte(`{"type":"error","error":{"type":"upstream_error","message":"Upstream request failed"}}`)

// handleUpstreamTransportError handles a transport-level upstream failure on
// the Anthropic/Bedrock forward paths (Do/DoWithTLS returned a non-HTTP error:
// proxy / DNS / TCP / TLS). It:
//  1. records the failure in Ops error logs (status 0, kind=request_error) —
//     the caller passes path-specific fields (UpstreamURL, Passthrough) via
//     event; identity, proxy attribution and classification fields are
//     filled here from the same account snapshot that built the transport.
//     A client disconnect is not recorded (see isClientCanceledTransportError);
//  2. applies tiered cooldowns aligned with the OpenAI transport path
//     (reachability: skip pool-mode accounts, 30s otherwise; rejected proxy
//     credentials: 10m including pool-mode; transient faults: no cooldown),
//     subject to the global disable-temp-unsched switch, and logs a stable
//     warn event that alert rules can key on;
//  3. returns an error that is *UpstreamFailoverError (so the handler fails
//     over to a healthy account) for all non-canceled errors, or the original
//     error for context.Canceled (client gone — no failover, no eviction).
//
// It deliberately does NOT write to the response: the handler owns the
// response (failover, or a protocol-correct error once failover is exhausted).
func (s *GatewayService) handleUpstreamTransportError(ctx context.Context, c *gin.Context, account *Account, err error, event OpsUpstreamErrorEvent) error {
	if isClientCanceledTransportError(ctx, err) {
		return err
	}
	safeErr := sanitizeUpstreamErrorMessage(err.Error())
	setOpsUpstreamError(c, 0, safeErr, "")
	event.ProxyID, event.ProxyName = opsUpstreamProxyAttribution(account)
	event.Platform = account.Platform
	event.AccountID = account.ID
	event.AccountName = account.Name
	event.UpstreamStatusCode = 0
	event.Kind = "request_error"
	event.Message = safeErr
	appendOpsUpstreamError(c, event)

	// Client disconnected: do NOT fail over to another account and do NOT
	// evict this one — the upstream never had a chance to exhibit a fault.
	if errors.Is(err, context.Canceled) || (errors.Is(err, context.DeadlineExceeded) && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return err
	}

	// Transport attempt left local validation; count Ollama Cloud activity.
	scheduleOllamaCloudUsageActivity(s.deferredService, account)

	applyGatewayUpstreamTransportCooldown(ctx, s.accountRepo, account, err, safeErr)

	if ruleErr := s.anthropicTransportErrorRuleOverride(ctx, c, account, safeErr); ruleErr != nil {
		return ruleErr
	}

	return &UpstreamFailoverError{
		StatusCode:   http.StatusBadGateway,
		ResponseBody: gatewayTransportFailoverBody,
	}
}

func (s *GatewayService) anthropicTransportErrorRuleOverride(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	safeErr string,
) *UpstreamFailoverError {
	if s == nil || s.settingService == nil || !isErrorHandlingRuleAccount(account) {
		return nil
	}
	settings := s.settingService.GetErrorHandlingRuleSettingsCached(ctx)
	if !settings.Enabled || !HasEnabledErrorHandlingRuleForPlatform(settings.Rules, account.Platform) {
		return nil
	}
	body := syntheticTransportRuleBody(safeErr)
	if body == nil {
		return nil
	}
	failoverErr, handled := executeErrorHandlingRule(c, errorHandlingRuleExecInput{
		Settings:            settings,
		Account:             account,
		StatusCode:          http.StatusBadGateway,
		Header:              http.Header{},
		Body:                body,
		BuiltinWillFailover: true,
		SyntheticStatus:     true,
		SafeError:           safeAnthropicError,
		LogDecision: func(decision errorHandlingRuleDecision, effectiveAction string) {
			setOpsUpstreamError(c, 0, safeErr, "")
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:            opsUpstreamProxyID(account),
				ProxyName:          opsUpstreamProxyName(account),
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: 0,
				Kind:               "error_handling_rule_" + effectiveAction,
				Message:            safeErr,
			})
			gatewayLog(ctx).Warn("error_handling_rule_matched",
				zap.String("rule_id", decision.RuleID),
				zap.String("rule_name", decision.RuleName),
				zap.String("rule_action", decision.ConfiguredAction),
				zap.String("outcome", effectiveAction),
				zap.String("exhausted_action", decision.ExhaustedAction),
				zap.Int("upstream_status_code", 0),
				zap.Bool("synthetic_status", true),
				zap.Int("matched_status_code", http.StatusBadGateway),
				zap.Int64("account_id", account.ID),
				zap.String("account_name", account.Name),
				zap.String("platform", account.Platform),
				zap.Int("rule_retry_limit", decision.RetryLimit),
				zap.String("upstream_message", truncateString(safeErr, 256)),
			)
		},
	})
	if !handled {
		return nil
	}
	return failoverErr
}

// applyGatewayUpstreamTransportCooldown classifies a transport-level upstream
// error on the Anthropic/Bedrock or Gemini forward paths and applies the
// matching cooldown, aligned with the OpenAI transport error semantics:
//   - upstreamTransportReachability: skip pool-mode accounts (failover only),
//     otherwise cool down for 30s;
//   - upstreamTransportProxyAuth: cool down for 10m (including pool-mode
//     accounts, since rejected proxy credentials are a local config fault);
//   - upstreamTransportTransient: no cooldown (failover only).
func applyGatewayUpstreamTransportCooldown(ctx context.Context, repo AccountRepository, account *Account, err error, safeErr string) {
	if account == nil || repo == nil {
		return
	}
	switch classifyUpstreamTransportError(err) {
	case upstreamTransportReachability:
		// A pool-mode upstream (e.g. a self-hosted cluster restarting) is expected
		// to come back on its own, so reachability failures only fail the attempt
		// over instead of cooling the whole pool account down. Rejected proxy
		// credentials are a local configuration fault and still cool down below.
		if !account.IsPoolMode() {
			tempUnscheduleAccountForTransportError(ctx, repo, account, safeErr, gatewayTransportReachabilityCooldown)
		}
	case upstreamTransportProxyAuth:
		tempUnscheduleAccountForTransportError(ctx, repo, account, safeErr, gatewayTransportProxyAuthCooldown)
	}
}

// tempUnscheduleAccountForTransportError is the repo-level implementation
// shared by every forward path whose scheduler reads the persisted
// temp-unschedulable state (Anthropic/Bedrock and Gemini). Unlike the OpenAI
// side there is no in-memory scheduler block here: the DB write is the single
// source of truth.
//
// Log semantics:
//   - "gateway.account_temp_unscheduled_transport" — DB write succeeded.
//   - "gateway.account_temp_unschedule_transport_failed" — DB write attempted
//     but returned an error (the account remains schedulable).
func tempUnscheduleAccountForTransportError(ctx context.Context, repo AccountRepository, account *Account, safeErr string, cooldown time.Duration) {
	if account == nil || repo == nil {
		return
	}
	// 全局"禁止临时停止调度"开关（仅 Anthropic / OpenAI / Gemini 账号生效；
	// 其他平台账号由 guard 内的平台判断放行，保持原有行为）
	if tempUnschedDisabledSkip(ctx, account.Platform, account.ID, "gateway_transport_error") {
		return
	}
	until := time.Now().Add(cooldown)
	reason := "upstream transport error (proxy/network): " + safeErr

	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAIAccountStateUpdateTimeout)
	defer cancel()
	if err := repo.SetTempUnschedulable(bgCtx, account.ID, until, reason); err != nil {
		logger.L().With(zap.String("component", "service.gateway")).Warn(
			"gateway.account_temp_unschedule_transport_failed",
			zap.Int64("account_id", account.ID),
			zap.Error(err),
		)
		return
	}
	logger.L().With(zap.String("component", "service.gateway")).Warn(
		"gateway.account_temp_unscheduled_transport",
		zap.Int64("account_id", account.ID),
		zap.String("account_name", account.Name),
		zap.String("platform", account.Platform),
		zap.Time("until", until),
		zap.String("reason", reason),
	)
}
