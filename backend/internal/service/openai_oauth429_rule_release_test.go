//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	oauth429TransientBody = `{"error":{"code":"route_rate_limit_exceeded","message":"Rate limit exceeded"}}`
	oauth429QuotaBody     = `{"error":{"type":"usage_limit_reached","message":"limit","resets_in_seconds":3600}}`
)

func oauth429Rule() ErrorHandlingRule {
	return ErrorHandlingRule{
		ID: "oauth-429", StatusCodes: []int{429},
		Action: ErrorHandlingActionFailover, Platforms: []string{PlatformOpenAI},
	}
}

func oauth429Account(id int64) *Account {
	return &Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
}

func TestOpenAIErrorHandlingRuleOverride_OAuth429FirstStaysBuiltin(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, oauth429Rule())
	c, _ := newOpenAITransportErrTestContext()

	ruleErr, handled := svc.openAIErrorHandlingRuleOverride(context.Background(), c, openAIErrorHandlingRuleInput{
		Account: oauth429Account(7), StatusCode: 429, Body: []byte(oauth429TransientBody), BuiltinWillFailover: true,
	})
	require.False(t, handled)
	require.Nil(t, ruleErr)
}

func TestOpenAIErrorHandlingRuleOverride_OAuth429SecondReleasedToRule(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, oauth429Rule())
	c, _ := newOpenAITransportErrTestContext()
	in := openAIErrorHandlingRuleInput{
		Account: oauth429Account(7), StatusCode: 429, Body: []byte(oauth429TransientBody), BuiltinWillFailover: true,
	}

	_, handled := svc.openAIErrorHandlingRuleOverride(context.Background(), c, in)
	require.False(t, handled)
	ruleErr, handled := svc.openAIErrorHandlingRuleOverride(context.Background(), c, in)
	require.True(t, handled)
	require.NotNil(t, ruleErr)
	require.Equal(t, "oauth-429", ruleErr.ErrorRuleID)
	require.Equal(t, http.StatusTooManyRequests, ruleErr.StatusCode)
}

func TestOpenAIErrorHandlingRuleOverride_OAuth429QuotaStaysBuiltin(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, oauth429Rule())
	c, _ := newOpenAITransportErrTestContext()
	in := openAIErrorHandlingRuleInput{
		Account: oauth429Account(7), StatusCode: 429, Body: []byte(oauth429QuotaBody), BuiltinWillFailover: true,
	}

	for i := 0; i < 2; i++ {
		_, handled := svc.openAIErrorHandlingRuleOverride(context.Background(), c, in)
		require.False(t, handled, "call %d", i+1)
	}
}

func TestOpenAIErrorHandlingRuleOverride_OAuth429CountIsPerAccount(t *testing.T) {
	svc := newOpenAIRuleService(t, nil, oauth429Rule())
	c, _ := newOpenAITransportErrTestContext()
	in := openAIErrorHandlingRuleInput{
		Account: oauth429Account(7), StatusCode: 429, Body: []byte(oauth429TransientBody), BuiltinWillFailover: true,
	}
	_, handled := svc.openAIErrorHandlingRuleOverride(context.Background(), c, in)
	require.False(t, handled)

	in.Account = oauth429Account(8)
	_, handled = svc.openAIErrorHandlingRuleOverride(context.Background(), c, in)
	require.False(t, handled)
}

func TestOpenAIErrorHandlingRuleOverride_OAuth429NoRuleMatchUnchanged(t *testing.T) {
	rule := oauth429Rule()
	rule.StatusCodes = []int{502}
	svc := newOpenAIRuleService(t, nil, rule)
	c, _ := newOpenAITransportErrTestContext()
	in := openAIErrorHandlingRuleInput{
		Account: oauth429Account(7), StatusCode: 429, Body: []byte(oauth429TransientBody), BuiltinWillFailover: true,
	}

	for i := 0; i < 2; i++ {
		_, handled := svc.openAIErrorHandlingRuleOverride(context.Background(), c, in)
		require.False(t, handled, "call %d", i+1)
	}
}

func TestObserveOpenAIOAuth429ForRules_NilGinContextStaysBuiltin(t *testing.T) {
	for i := 0; i < 2; i++ {
		require.False(t, observeOpenAIOAuth429ForRules(nil, oauth429Account(7), 429, nil, []byte(oauth429TransientBody)))
	}
}

func TestObserveOpenAIOAuth429ForRules_APIKeyAccountNotCounted(t *testing.T) {
	c, _ := newOpenAITransportErrTestContext()
	for i := 0; i < 2; i++ {
		require.False(t, observeOpenAIOAuth429ForRules(c, openAIRuleAccount(), 429, nil, []byte(oauth429TransientBody)))
	}
}

func TestResetOpenAIOAuth429SeenCount_NewTurnStartsFresh(t *testing.T) {
	c, _ := newOpenAITransportErrTestContext()
	acc := oauth429Account(7)
	body := []byte(oauth429TransientBody)

	require.False(t, observeOpenAIOAuth429ForRules(c, acc, 429, nil, body))
	require.True(t, observeOpenAIOAuth429ForRules(c, acc, 429, nil, body))

	resetOpenAIOAuth429SeenCount(c)
	require.False(t, observeOpenAIOAuth429ForRules(c, acc, 429, nil, body))

	require.NotPanics(t, func() { resetOpenAIOAuth429SeenCount(nil) })
}
