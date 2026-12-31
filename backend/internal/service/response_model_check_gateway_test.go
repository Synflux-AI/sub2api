package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// ── 公共构造 ──

// anthropicLateModelTestStream 的 message_start 不带模型，模型在已输出内容之后的
// message_delta 才声明，用来覆盖「已交付语义内容后才发现不一致」的中途拦截。
func anthropicLateModelTestStream(model string) string {
	return "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_test","type":"message","role":"assistant","content":[],"usage":{"input_tokens":9,"output_tokens":1}}}` + "\n\n" +
		"event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","model":"` + model + `","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"
}

const anthropicUpstreamPingTestEvent = "event: ping\n" + `data: {"type":"ping"}` + "\n\n"

func anthropicTestNonStreamBody(model string) string {
	return `{"id":"msg_test","type":"message","role":"assistant","model":"` + model + `","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":3,"output_tokens":1}}`
}

func requireResponseModelCheckFailover(t *testing.T, result *ForwardResult, err error) *UpstreamFailoverError {
	t.Helper()
	require.Nil(t, result, "failover errors never carry a billable result")
	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "want failover error, got %v", err)
	require.True(t, failoverErr.IsResponseModelCheckFailure())
	require.True(t, failoverErr.SafeToFailoverAfterWrite)
	require.False(t, failoverErr.RetryableOnSameAccount)
	require.False(t, failoverErr.ShouldReportAccountScheduleFailure())
	return failoverErr
}

func requireResponseModelCheckAborted(t *testing.T, c *gin.Context, err error) {
	t.Helper()
	require.True(t, IsResponseModelCheckAborted(err), "want abort, got %v", err)
	require.True(t, IsResponseCommitted(c), "handler must not append another error frame")
	outcome := ResponseOutcomeFromContext(c)
	require.NotNil(t, outcome)
	require.True(t, outcome.ResponseModelCheckAborted)
	require.Equal(t, BillingWaivedReasonResponseModelMismatch, streamErrorBillingWaivedReason(true, outcome))
}

func requireNoResponseModelCheckLogs(t *testing.T, env *responseModelCheckTestEnv) {
	t.Helper()
	time.Sleep(50 * time.Millisecond)
	env.repo.mu.Lock()
	defer env.repo.mu.Unlock()
	require.Empty(t, env.repo.logs)
}

func newTestUpstreamResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
}

// ── Anthropic API Key 直通 ──

func runAnthropicPassthroughRMC(t *testing.T, c *gin.Context, upstreamBody, sentModel, clientModel string, stream bool) (*ForwardResult, error) {
	t.Helper()
	beginUpstreamResponseModelObservation(c)
	resp := newTestUpstreamResponse(upstreamBody)
	if !stream {
		resp.Header.Set("Content-Type", "application/json")
	}
	svc := &GatewayService{
		cfg:              &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}},
		httpUpstream:     &anthropicHTTPUpstreamRecorder{resp: resp},
		rateLimitService: &RateLimitService{},
	}
	body := []byte(`{"model":"` + sentModel + `","messages":[{"role":"user","content":"hello"}],"stream":` + map[bool]string{true: "true", false: "false"}[stream] + `}`)
	return svc.forwardAnthropicAPIKeyPassthrough(context.Background(), c, newAnthropicAPIKeyAccountForTest(), body, sentModel, clientModel, stream, time.Now())
}

func TestAnthropicPassthroughStreamResponseModelMismatchFailsOverBeforeOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	result, err := runAnthropicPassthroughRMC(t, c, anthropicTestStream("claude-test-haiku"), "claude-test-opus", "claude-test-opus", true)
	requireResponseModelCheckFailover(t, result, err)
	require.Empty(t, rec.Body.String(), "message_start must not reach the client")
	require.Equal(t, "claude-test-opus", c.GetString(OpsUpstreamModelKey))

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStagePreOutputFailover, logs[0].ResponseModelCheck.Stage)
	require.Equal(t, "claude-test-haiku", logs[0].ResponseModelCheck.ResponseModel)
}

func TestAnthropicPassthroughStreamResponseModelMismatchObserveOnlyKeepsStreaming(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeObserve, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	result, err := runAnthropicPassthroughRMC(t, c, anthropicTestStream("claude-test-haiku"), "claude-test-opus", "claude-test-opus", true)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Contains(t, rec.Body.String(), "message_stop")

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageObserve, logs[0].ResponseModelCheck.Stage)
}

func TestAnthropicPassthroughStreamMappedModelMatchIsUntouched(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	// 客户端请求别名，账号映射后发给上游的是 claude-test-opus：以出站模型为基准不应误报。
	c, rec := newResponseModelCheckGinContext(t, "claude-test-alias", 501)

	_, err := runAnthropicPassthroughRMC(t, c, anthropicTestStream("claude-test-opus"), "claude-test-opus", "claude-test-alias", true)
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "message_stop")
	requireNoResponseModelCheckLogs(t, env)
}

func TestAnthropicPassthroughStreamResponseModelMismatchAbortsAfterOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	result, err := runAnthropicPassthroughRMC(t, c, anthropicLateModelTestStream("claude-test-haiku"), "claude-test-opus", "claude-test-opus", true)
	requireResponseModelCheckAborted(t, c, err)
	require.NotNil(t, result, "partial usage is kept (billing waived)")
	require.Equal(t, 9, result.Usage.InputTokens)
	body := rec.Body.String()
	require.Contains(t, body, "text_delta")
	require.Contains(t, body, "event:error")
	require.Contains(t, body, defaultResponseModelCheckBlockMessage)
	require.NotContains(t, body, "message_stop")

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageMidStreamAbort, logs[0].ResponseModelCheck.Stage)
}

func TestAnthropicPassthroughNonStreamResponseModelMismatchFailsOver(t *testing.T) {
	installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	result, err := runAnthropicPassthroughRMC(t, c, anthropicTestNonStreamBody("claude-test-haiku"), "claude-test-opus", "claude-test-opus", false)
	requireResponseModelCheckFailover(t, result, err)
	require.Empty(t, rec.Body.String())
}

// ── Anthropic 上游 → Chat Completions ──

func runAnthropicCCStreamRMC(t *testing.T, c *gin.Context, upstreamBody string) (*ForwardResult, error) {
	t.Helper()
	SetOpsUpstreamModel(c, "claude-test-opus")
	svc := &GatewayService{cfg: &config.Config{}}
	return svc.handleCCStreamingFromAnthropic(newTestUpstreamResponse(upstreamBody), c, "claude-test-opus", "claude-test-opus", nil, time.Now(), false)
}

func TestAnthropicCCStreamResponseModelMismatchFailsOverAfterPingOnly(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	result, err := runAnthropicCCStreamRMC(t, c, anthropicUpstreamPingTestEvent+anthropicTestStream("claude-test-haiku"))
	requireResponseModelCheckFailover(t, result, err)
	require.Equal(t, ": ping\n\n", rec.Body.String(), "only the heartbeat reached the client")
	require.False(t, IsResponseCommitted(c))

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStagePreOutputFailover, logs[0].ResponseModelCheck.Stage)
}

func TestAnthropicCCStreamResponseModelMismatchObserveOnlyKeepsStreaming(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeObserve, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	_, err := runAnthropicCCStreamRMC(t, c, anthropicTestStream("claude-test-haiku"))
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "[DONE]")

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageObserve, logs[0].ResponseModelCheck.Stage)
}

func TestAnthropicCCStreamResponseModelMatchIsUntouched(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	_, err := runAnthropicCCStreamRMC(t, c, anthropicTestStream("claude-test-opus-20260102"))
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "[DONE]")
	requireNoResponseModelCheckLogs(t, env)
}

func TestAnthropicCCStreamResponseModelMismatchAbortsAfterOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	result, err := runAnthropicCCStreamRMC(t, c, anthropicLateModelTestStream("claude-test-haiku"))
	requireResponseModelCheckAborted(t, c, err)
	require.NotNil(t, result, "partial usage is kept (billing waived)")
	require.Equal(t, 9, result.Usage.InputTokens)
	body := rec.Body.String()
	require.Contains(t, body, `"hi"`)
	require.Contains(t, body, defaultResponseModelCheckBlockMessage)
	require.NotContains(t, body, "[DONE]")
	require.NotContains(t, body, `"finish_reason":"stop"`)

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageMidStreamAbort, logs[0].ResponseModelCheck.Stage)
}

func TestAnthropicCCBufferedResponseModelMismatchFailsOver(t *testing.T) {
	installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)
	SetOpsUpstreamModel(c, "claude-test-opus")

	svc := &GatewayService{cfg: &config.Config{}}
	result, err := svc.handleCCBufferedFromAnthropic(newTestUpstreamResponse(anthropicTestStream("claude-test-haiku")), c, "claude-test-opus", "claude-test-opus", nil, time.Now(), false)
	requireResponseModelCheckFailover(t, result, err)
	require.Empty(t, rec.Body.String())
}

// ── Anthropic 上游 → Responses ──

func runAnthropicResponsesStreamRMC(t *testing.T, c *gin.Context, upstreamBody string) (*ForwardResult, error) {
	t.Helper()
	SetOpsUpstreamModel(c, "claude-test-opus")
	svc := &GatewayService{cfg: &config.Config{}}
	return svc.handleResponsesStreamingResponse(newTestUpstreamResponse(upstreamBody), c, "claude-test-opus", "claude-test-opus", nil, time.Now(), apicompat.ResponsesClientToolMapping{}, false)
}

func TestAnthropicResponsesStreamResponseModelMismatchFailsOverBeforeOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	result, err := runAnthropicResponsesStreamRMC(t, c, anthropicUpstreamPingTestEvent+anthropicTestStream("claude-test-haiku"))
	requireResponseModelCheckFailover(t, result, err)
	require.Empty(t, rec.Body.String())

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStagePreOutputFailover, logs[0].ResponseModelCheck.Stage)
}

func TestAnthropicResponsesStreamResponseModelMismatchObserveOnlyKeepsStreaming(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeObserve, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	_, err := runAnthropicResponsesStreamRMC(t, c, anthropicTestStream("claude-test-haiku"))
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "response.completed")

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageObserve, logs[0].ResponseModelCheck.Stage)
}

func TestAnthropicResponsesStreamResponseModelMatchIsUntouched(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	_, err := runAnthropicResponsesStreamRMC(t, c, anthropicTestStream("claude-test-opus"))
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "response.completed")
	requireNoResponseModelCheckLogs(t, env)
}

func TestAnthropicResponsesStreamResponseModelMismatchAbortsAfterOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	result, err := runAnthropicResponsesStreamRMC(t, c, anthropicLateModelTestStream("claude-test-haiku"))
	requireResponseModelCheckAborted(t, c, err)
	require.NotNil(t, result, "partial usage is kept (billing waived)")
	require.Equal(t, 9, result.Usage.InputTokens)
	body := rec.Body.String()
	require.Contains(t, body, "response.output_text.delta")
	require.Contains(t, body, "event: response.failed")
	require.Contains(t, body, defaultResponseModelCheckBlockMessage)
	require.NotContains(t, body, "response.completed")

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageMidStreamAbort, logs[0].ResponseModelCheck.Stage)
}

func TestAnthropicResponsesBufferedResponseModelMismatchFailsOver(t *testing.T) {
	installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)
	SetOpsUpstreamModel(c, "claude-test-opus")

	svc := &GatewayService{cfg: &config.Config{}}
	result, err := svc.handleResponsesBufferedStreamingResponse(newTestUpstreamResponse(anthropicTestStream("claude-test-haiku")), c, "claude-test-opus", "claude-test-opus", nil, time.Now(), apicompat.ResponsesClientToolMapping{}, false)
	requireResponseModelCheckFailover(t, result, err)
	require.Empty(t, rec.Body.String())
}

// ── Antigravity 上游透传（Claude 协议） ──

func runAntigravityUpstreamRMC(t *testing.T, c *gin.Context, upstreamBody string, stream bool) (*ForwardResult, error) {
	t.Helper()
	resp := newTestUpstreamResponse(upstreamBody)
	if !stream {
		resp.Header.Set("Content-Type", "application/json")
	}
	svc := &AntigravityGatewayService{httpUpstream: &anthropicHTTPUpstreamRecorder{resp: resp}}
	account := &Account{ID: 501, Name: "ag-upstream", Platform: PlatformAntigravity, Type: AccountTypeUpstream, Credentials: map[string]any{
		"base_url": "https://upstream.example.test",
		"api_key":  "ag-fixture",
	}}
	body := []byte(`{"model":"claude-test-opus","max_tokens":16,"messages":[{"role":"user","content":"hello"}],"stream":` + map[bool]string{true: "true", false: "false"}[stream] + `}`)
	return svc.ForwardUpstream(context.Background(), c, account, body)
}

func TestAntigravityUpstreamStreamResponseModelMismatchFailsOverBeforeOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	result, err := runAntigravityUpstreamRMC(t, c, anthropicTestStream("claude-test-haiku"), true)
	requireResponseModelCheckFailover(t, result, err)
	require.Empty(t, rec.Body.String(), "the held event: line and message_start must not reach the client")
	require.Equal(t, "claude-test-opus", c.GetString(OpsUpstreamModelKey))

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStagePreOutputFailover, logs[0].ResponseModelCheck.Stage)
}

func TestAntigravityUpstreamStreamResponseModelMismatchObserveOnlyKeepsStreaming(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeObserve, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	_, err := runAntigravityUpstreamRMC(t, c, anthropicTestStream("claude-test-haiku"), true)
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "message_stop")

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageObserve, logs[0].ResponseModelCheck.Stage)
}

func TestAntigravityUpstreamStreamResponseModelMatchIsUntouched(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	_, err := runAntigravityUpstreamRMC(t, c, anthropicTestStream("claude-test-opus"), true)
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "message_stop")
	requireNoResponseModelCheckLogs(t, env)
}

func TestAntigravityUpstreamStreamResponseModelMismatchAbortsAfterOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	result, err := runAntigravityUpstreamRMC(t, c, anthropicLateModelTestStream("claude-test-haiku"), true)
	requireResponseModelCheckAborted(t, c, err)
	require.Nil(t, result, "this path never returned partial usage on stream errors")
	body := rec.Body.String()
	require.Contains(t, body, "text_delta")
	require.Contains(t, body, "event: error")
	require.Contains(t, body, defaultResponseModelCheckBlockMessage)
	require.NotContains(t, body, "message_stop")
	require.NotContains(t, body, "event: message_delta")

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageMidStreamAbort, logs[0].ResponseModelCheck.Stage)
}

func TestAntigravityUpstreamNonStreamResponseModelMismatchFailsOver(t *testing.T) {
	installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	result, err := runAntigravityUpstreamRMC(t, c, anthropicTestNonStreamBody("claude-test-haiku"), false)
	requireResponseModelCheckFailover(t, result, err)
	require.Empty(t, rec.Body.String())
}

// ── Antigravity Chat Completions / Responses 兼容流（Gemini 上游） ──

func antigravityCompatGeminiChunk(modelVersion, text string, finish bool) string {
	model := ""
	if modelVersion != "" {
		model = `"modelVersion":"` + modelVersion + `",`
	}
	finishReason := ""
	if finish {
		finishReason = `,"finishReason":"STOP"`
	}
	return `data: {"response":{"responseId":"resp_test",` + model + `"candidates":[{"content":{"parts":[{"text":"` + text + `"}]}` + finishReason + `}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":1}}}` + "\n\n"
}

func runAntigravityCompatStreamRMC(t *testing.T, c *gin.Context, upstreamBody string) (*antigravityStreamResult, error) {
	t.Helper()
	beginUpstreamResponseModelObservation(c)
	SetOpsUpstreamModel(c, "gemini-test-pro")
	svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, nil)
	return svc.handleAntigravityCompatStream(context.Background(), c, newTestUpstreamResponse(upstreamBody), nil, time.Now(), "gemini-test-pro", "gemini-test-pro", newAntigravityChatStreamAdapter("gemini-test-pro", false), "test")
}

func TestAntigravityCompatStreamResponseModelMismatchFailsOverBeforeOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "gemini-test-pro", 501)

	_, err := runAntigravityCompatStreamRMC(t, c, antigravityCompatGeminiChunk("gemini-test-flash", "hi", true))
	requireResponseModelCheckFailover(t, nil, err)
	require.Empty(t, rec.Body.String())

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStagePreOutputFailover, logs[0].ResponseModelCheck.Stage)
}

func TestAntigravityCompatStreamResponseModelMismatchObserveOnlyKeepsStreaming(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeObserve, true, false))
	c, rec := newResponseModelCheckGinContext(t, "gemini-test-pro", 501)

	_, err := runAntigravityCompatStreamRMC(t, c, antigravityCompatGeminiChunk("gemini-test-flash", "hi", true))
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "[DONE]")

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageObserve, logs[0].ResponseModelCheck.Stage)
}

func TestAntigravityCompatStreamResponseModelMatchIsUntouched(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "gemini-test-pro", 501)

	_, err := runAntigravityCompatStreamRMC(t, c, antigravityCompatGeminiChunk("gemini-test-pro", "hi", true))
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "[DONE]")
	requireNoResponseModelCheckLogs(t, env)
}

func TestAntigravityCompatStreamResponseModelMismatchAbortsAfterOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "gemini-test-pro", 501)

	_, err := runAntigravityCompatStreamRMC(t, c, antigravityCompatGeminiChunk("", "hi", false)+antigravityCompatGeminiChunk("gemini-test-flash", " there", true))
	requireResponseModelCheckAborted(t, c, err)
	body := rec.Body.String()
	require.Contains(t, body, `"hi"`)
	require.Contains(t, body, defaultResponseModelCheckBlockMessage)
	require.NotContains(t, body, "there")
	require.NotContains(t, body, "[DONE]")

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageMidStreamAbort, logs[0].ResponseModelCheck.Stage)
}
