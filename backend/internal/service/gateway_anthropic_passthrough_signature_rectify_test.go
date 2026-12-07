package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const passthroughSignatureBindingError = `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid ` + "`signature`" + ` in ` + "`thinking`" + ` block. The block is bound to a different conversation."}}`

// bodyRecordingUpstream 按顺序返回预设响应，并记录每次收到的请求体。
type bodyRecordingUpstream struct {
	responses []sequencedUpstreamResponse
	bodies    []string
}

func (u *bodyRecordingUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	raw, _ := io.ReadAll(req.Body)
	u.bodies = append(u.bodies, string(raw))
	idx := len(u.bodies) - 1
	if idx >= len(u.responses) {
		idx = len(u.responses) - 1
	}
	r := u.responses[idx]
	return &http.Response{
		StatusCode: r.status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(r.body)),
	}, nil
}

func (u *bodyRecordingUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func newPassthroughSignatureParsed(t *testing.T) *ParsedRequest {
	t.Helper()
	body := []byte(`{"model":"claude-sonnet-4-5","stream":false,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[` +
		`{"role":"user","content":[{"type":"text","text":"hi"}]},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"let me think","signature":"sig-from-other-account"},{"type":"text","text":"hello"}]},` +
		`{"role":"user","content":[{"type":"text","text":"again"}]}]}`)
	parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
	require.NoError(t, err)
	return parsed
}

func newPassthroughSignatureService(t *testing.T, upstream HTTPUpstream, rectifier *RectifierSettings) *GatewayService {
	t.Helper()
	svc := newErrorHandlingRulePassthroughService(t, upstream, &ErrorHandlingRuleSettings{})
	require.NoError(t, svc.settingService.SetRectifierSettings(context.Background(), rectifier))
	return svc
}

func passthroughUpstreamErrorKinds(c *gin.Context) []string {
	value, ok := c.Get(OpsUpstreamErrorsKey)
	if !ok {
		return nil
	}
	events, _ := value.([]*OpsUpstreamErrorEvent)
	kinds := make([]string, 0, len(events))
	for _, ev := range events {
		kinds = append(kinds, ev.Kind)
	}
	return kinds
}

func TestPassthroughSignatureRectifyRetriesOnSameAccountThenSucceeds(t *testing.T) {
	upstream := &bodyRecordingUpstream{responses: []sequencedUpstreamResponse{
		{status: http.StatusBadRequest, body: passthroughSignatureBindingError},
		{status: http.StatusOK, body: errorHandlingRuleSuccessBody},
	}}
	svc := newPassthroughSignatureService(t, upstream, &RectifierSettings{
		Enabled: true, APIKeySignatureEnabled: true, APIKeySignatureFailoverEnabled: true,
	})
	c, _ := newErrorHandlingRuleTestContextWithRecorder()
	parsed := newPassthroughSignatureParsed(t)

	result, err := svc.Forward(context.Background(), c, newErrorHandlingRulePassthroughAccount(), parsed)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.bodies, 2, "签名 400 后应在同账号去签名重试一次")
	require.Contains(t, upstream.bodies[0], "sig-from-other-account", "首个请求必须原样透传")
	require.NotContains(t, upstream.bodies[1], `"type":"thinking"`)
	require.NotContains(t, upstream.bodies[1], "sig-from-other-account")
	require.Contains(t, upstream.bodies[1], "let me think", "thinking 内容应降级为 text 保留")
	require.NotContains(t, string(parsed.Body.Bytes()), "sig-from-other-account", "成功后 ParsedRequest 应同步为实际发送的 body")
	require.Equal(t, []string{"signature_error"}, passthroughUpstreamErrorKinds(c))
}

func TestPassthroughSignatureRectifyFailsOverWhenRetryStillSignatureError(t *testing.T) {
	upstream := &bodyRecordingUpstream{responses: []sequencedUpstreamResponse{
		{status: http.StatusBadRequest, body: passthroughSignatureBindingError},
		{status: http.StatusBadRequest, body: passthroughSignatureBindingError},
	}}
	svc := newPassthroughSignatureService(t, upstream, &RectifierSettings{
		Enabled: true, APIKeySignatureEnabled: true, APIKeySignatureFailoverEnabled: true,
	})
	c, _ := newErrorHandlingRuleTestContextWithRecorder()

	_, err := svc.Forward(context.Background(), c, newErrorHandlingRulePassthroughAccount(), newPassthroughSignatureParsed(t))

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusBadRequest, failoverErr.StatusCode)
	require.Len(t, upstream.bodies, 2, "整流只重试一次，之后换号")
	require.Equal(t, []string{"signature_error", "signature_failover"}, passthroughUpstreamErrorKinds(c))
	require.False(t, IsResponseCommitted(c))
}

func TestPassthroughSignatureRectifyDisabledFailsOverImmediately(t *testing.T) {
	upstream := &bodyRecordingUpstream{responses: []sequencedUpstreamResponse{
		{status: http.StatusBadRequest, body: passthroughSignatureBindingError},
	}}
	svc := newPassthroughSignatureService(t, upstream, &RectifierSettings{
		Enabled: true, APIKeySignatureEnabled: false, APIKeySignatureFailoverEnabled: true,
	})
	c, _ := newErrorHandlingRuleTestContextWithRecorder()

	_, err := svc.Forward(context.Background(), c, newErrorHandlingRulePassthroughAccount(), newPassthroughSignatureParsed(t))

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Len(t, upstream.bodies, 1, "整流关闭时直传不改写请求体，直接换号")
	require.Equal(t, []string{"signature_failover"}, passthroughUpstreamErrorKinds(c))
}

func TestPassthroughSignatureRectifySkipsWhenNothingToFilter(t *testing.T) {
	upstream := &bodyRecordingUpstream{responses: []sequencedUpstreamResponse{
		{status: http.StatusBadRequest, body: passthroughSignatureBindingError},
	}}
	svc := newPassthroughSignatureService(t, upstream, &RectifierSettings{
		Enabled: true, APIKeySignatureEnabled: true, APIKeySignatureFailoverEnabled: true,
	})
	c, _ := newErrorHandlingRuleTestContextWithRecorder()

	_, err := svc.Forward(context.Background(), c, newErrorHandlingRulePassthroughAccount(), newErrorHandlingRuleTestParsed(t))

	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Len(t, upstream.bodies, 1, "body 无可剥离内容时不应发起无意义的重试")
}
