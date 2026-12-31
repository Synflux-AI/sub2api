package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ── 后置校验中途拦截：各 Forward 层带回部分用量（免收客户费用） ──
//
// 中途拦截时客户端已收到部分语义内容，上游也已计量；产品决定保留用量行，由结束原因上的
// ResponseModelCheckAborted 自动免收客户费用。这里逐条验证 Forward 层不再丢弃流处理函数
// 带出的部分结果，且换号错误仍恒定不带 result。

// requireAbortedPartialUsage 断言中途拦截返回了带 token 的部分结果，且按结束原因免收客户费用。
func requireAbortedPartialUsage(t *testing.T, c *gin.Context, result *ForwardResult, err error, input, output int) {
	t.Helper()
	require.True(t, IsResponseModelCheckAborted(err), "want aborted, got %v", err)
	require.NotNil(t, result, "aborted stream must keep the partial usage row")
	require.Equal(t, input, result.Usage.InputTokens)
	require.Equal(t, output, result.Usage.OutputTokens)
	outcome := ResponseOutcomeFromContext(c)
	require.NotNil(t, outcome)
	require.True(t, outcome.ResponseModelCheckAborted)
	require.Equal(t, BillingWaivedReasonResponseModelMismatch, streamErrorBillingWaivedReason(result.Stream, outcome))
}

func requireOpenAIAbortedPartialUsage(t *testing.T, c *gin.Context, result *OpenAIForwardResult, err error, input, output int) {
	t.Helper()
	require.True(t, IsResponseModelCheckAborted(err), "want aborted, got %v", err)
	require.NotNil(t, result, "aborted stream must keep the partial usage row")
	require.Equal(t, input, result.Usage.InputTokens)
	require.Equal(t, output, result.Usage.OutputTokens)
	outcome := ResponseOutcomeFromContext(c)
	require.NotNil(t, outcome)
	require.True(t, outcome.ResponseModelCheckAborted)
	require.Equal(t, BillingWaivedReasonResponseModelMismatch, streamErrorBillingWaivedReason(result.Stream, outcome))
}

// rmcEchoUpstream 按出站请求体里的 model 生成上游响应：首个声明与发送模型一致（不会换号），
// 后续再改口，用来稳定触发「已交付内容后」的中途拦截，不依赖各路径的模型映射细节。
type rmcEchoUpstream struct {
	body     func(sentModel string) string
	lastBody []byte
}

func (u *rmcEchoUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if req.Body != nil {
		u.lastBody, _ = io.ReadAll(req.Body)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{"rid-rmc"}},
		Body:       io.NopCloser(strings.NewReader(u.body(gjson.GetBytes(u.lastBody, "model").String()))),
	}, nil
}

func (u *rmcEchoUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

// rmcResponsesStreamTerminalSwap：response.created 与 delta 用发送模型，终止事件改口并带 usage。
func rmcResponsesStreamTerminalSwap(sentModel string) string {
	body := rmcResponsesStream(sentModel)
	idx := strings.LastIndex(body, `"model":"`+sentModel+`"`)
	return body[:idx] + `"model":"gpt-test-mini"` + body[idx+len(`"model":"`+sentModel+`"`):]
}

// ── 1. OpenAI Responses 原生流 / 透传流 / Grok ──

//nolint:staticcheck // 测试辅助函数按「结果、错误、副产物」顺序返回，便于断言
func runOpenAIResponsesForwardRMC(t *testing.T, extra map[string]any) (*OpenAIForwardResult, error, *httptest.ResponseRecorder, *gin.Context) {
	t.Helper()
	c, rec := newResponseModelCheckGinContext(t, "gpt-test", 124)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.144.1")
	upstream := &rmcEchoUpstream{body: rmcResponsesStreamTerminalSwap}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 124, Name: "rmc-openai", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1,
		Credentials: map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-acc"},
		Extra:       extra,
		Status:      StatusActive, Schedulable: true, RateMultiplier: f64p(1),
	}
	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-test","stream":true,"instructions":"test","input":[{"type":"text","text":"hi"}]}`))
	return result, err, rec, c
}

func TestOpenAIResponsesNativeForwardAbortKeepsPartialUsage(t *testing.T) {
	installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	result, err, rec, c := runOpenAIResponsesForwardRMC(t, nil)
	requireOpenAIAbortedPartialUsage(t, c, result, err, 3, 2)
	require.Contains(t, rec.Body.String(), "hello there")
	require.Contains(t, rec.Body.String(), "response.failed")
	require.NotContains(t, rec.Body.String(), `"type":"response.completed"`)
}

func TestOpenAIResponsesPassthroughForwardAbortKeepsPartialUsage(t *testing.T) {
	installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	result, err, rec, c := runOpenAIResponsesForwardRMC(t, map[string]any{"openai_passthrough": true})
	requireOpenAIAbortedPartialUsage(t, c, result, err, 3, 2)
	require.Contains(t, rec.Body.String(), "response.failed")
	require.NotContains(t, rec.Body.String(), `"type":"response.completed"`)
}

// 换号错误仍不带 result（避免重复计费）。
func TestOpenAIResponsesForwardPreOutputFailoverHasNoResult(t *testing.T) {
	installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "gpt-test", 124)
	upstream := &rmcEchoUpstream{body: func(string) string { return rmcResponsesStream("gpt-test-mini") }}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 124, Name: "rmc-openai", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1,
		Credentials: map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-acc"},
		Status:      StatusActive, Schedulable: true, RateMultiplier: f64p(1),
	}
	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-test","stream":true,"instructions":"test","input":[{"type":"text","text":"hi"}]}`))
	_ = requireGatewayRMCFailover(t, nil, err)
	require.Nil(t, result)
	require.NotContains(t, rec.Body.String(), "hello there")
}

// ── 2. Gemini 系 ──

func rmcGeminiAPIKeyAccount() *Account {
	return &Account{ID: 601, Name: "rmc-gemini", Platform: PlatformGemini, Type: AccountTypeAPIKey,
		Concurrency: 1, Credentials: map[string]any{"api_key": "gemini-fixture"}}
}

func newGeminiRMCForwardService(body string) *GeminiMessagesCompatService {
	return &GeminiMessagesCompatService{
		cfg:          &config.Config{},
		httpUpstream: &geminiCompatHTTPUpstreamStub{response: rmcStreamResponse(body)},
	}
}

func TestGeminiMessagesForwardAbortKeepsPartialUsage(t *testing.T) {
	installResponseModelCheckProvider(t, blockGeminiConfig())
	c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
	svc := newGeminiRMCForwardService(rmcGeminiStream("", rmcGeminiSent, rmcGeminiOther, false))
	result, err := svc.Forward(context.Background(), c, rmcGeminiAPIKeyAccount(),
		[]byte(`{"model":"`+rmcGeminiSent+`","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	requireAbortedPartialUsage(t, c, result, err, 3, 2)
	require.Contains(t, rec.Body.String(), "event: error")
	require.NotContains(t, rec.Body.String(), "message_stop")
}

func TestGeminiNativeForwardAbortKeepsPartialUsage(t *testing.T) {
	installResponseModelCheckProvider(t, blockGeminiConfig())
	c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
	svc := newGeminiRMCForwardService(rmcGeminiStream("", rmcGeminiSent, rmcGeminiOther, false))
	result, err := svc.ForwardNative(context.Background(), c, rmcGeminiAPIKeyAccount(), rmcGeminiSent, "streamGenerateContent", true,
		[]byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	requireAbortedPartialUsage(t, c, result, err, 3, 2)
	require.NotContains(t, rec.Body.String(), " world")
	require.Contains(t, rec.Body.String(), defaultResponseModelCheckBlockMessage)
}

func TestGeminiNativeForwardPreOutputFailoverHasNoResult(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockGeminiConfig())
	c, _ := newGeminiResponseModelCheckContext(t, PlatformGemini)
	svc := newGeminiRMCForwardService(rmcGeminiStream("", rmcGeminiOther, rmcGeminiOther, false))
	result, err := svc.ForwardNative(context.Background(), c, rmcGeminiAPIKeyAccount(), rmcGeminiSent, "streamGenerateContent", true,
		[]byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	requireResponseModelCheckFailover(t, env, err)
	require.Nil(t, result)
}

func TestGeminiChatCompletionsForwardAbortKeepsPartialUsageWithoutDone(t *testing.T) {
	installResponseModelCheckProvider(t, blockGeminiConfig())
	c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
	svc := newGeminiRMCForwardService(rmcGeminiStream("", rmcGeminiSent, rmcGeminiOther, false))
	result, err := svc.ForwardAsChatCompletions(context.Background(), c, rmcGeminiAPIKeyAccount(),
		[]byte(`{"model":"`+rmcGeminiSent+`","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	requireAbortedPartialUsage(t, c, result, err, 3, 2)
	body := rec.Body.String()
	require.Contains(t, body, "hello")
	require.Contains(t, body, `data: {"error":`)
	require.Contains(t, body, defaultResponseModelCheckBlockMessage)
	require.NotContains(t, body, "[DONE]", "aborted chat stream must not look like a normal end")
}

// 其他调用方的 Chat 终止错误帧仍补 [DONE]，行为不变。
func TestWriteChatCompletionsStreamTerminalErrorStillWritesDone(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	writeChatCompletionsStreamTerminalError(c, http.StatusBadGateway, "boom")
	require.Contains(t, rec.Body.String(), "data: [DONE]")

	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	writeGeminiOpenAIStreamResponseModelAbort(c2, geminiOpenAIProtocolChatCompletions, http.StatusBadGateway, "boom")
	require.Contains(t, rec2.Body.String(), `data: {"error":`)
	require.NotContains(t, rec2.Body.String(), "[DONE]")
}

func TestGeminiInteractionsForwardAbortKeepsPartialUsage(t *testing.T) {
	installResponseModelCheckProvider(t, blockGeminiConfig())
	c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
	body := `data: {"event_type":"interaction.created","interaction":{"id":"v1_rmc","model":"` + rmcGeminiSent + `","status":"in_progress"}}` + "\n\n" +
		`data: {"event_type":"interaction.completed","interaction":{"id":"v1_rmc","model":"` + rmcGeminiOther + `","status":"completed","usage":{"total_input_tokens":3,"total_output_tokens":2}}}` + "\n\n"
	svc := newGeminiRMCForwardService(body)
	result, interactionID, err := svc.ForwardInteractions(context.Background(), c, rmcGeminiAPIKeyAccount(), rmcGeminiSent, true,
		[]byte(`{"model":"`+rmcGeminiSent+`","stream":true,"input":"hi"}`))
	requireAbortedPartialUsage(t, c, result, err, 3, 2)
	require.Empty(t, interactionID, "aborted interaction must not be resumable")
	require.Contains(t, rec.Body.String(), "event: error")
}

// ── Antigravity（Gemini 流、Gemini 渲染的 Claude 流、Claude 上游透传、Chat/Responses 兼容流） ──

func newAntigravityRMCService(body string) *AntigravityGatewayService {
	return &AntigravityGatewayService{
		settingService: NewSettingService(&antigravitySettingRepoStub{}, &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}),
		tokenProvider:  &AntigravityTokenProvider{},
		httpUpstream:   &queuedHTTPUpstreamStub{responses: []*http.Response{rmcStreamResponse(body)}},
	}
}

func rmcAntigravityAccount(mapping map[string]any) *Account {
	return &Account{
		ID: 601, Name: "rmc-antigravity", Platform: PlatformAntigravity, Type: AccountTypeOAuth,
		Status: StatusActive, Concurrency: 1,
		Credentials: map[string]any{
			"access_token": "token",
			antigravityProjectIDFallbackCredentialKey: "rmc-project",
			"model_mapping": mapping,
		},
	}
}

func TestAntigravityGeminiForwardAbortKeepsPartialUsage(t *testing.T) {
	installResponseModelCheckProvider(t, blockGeminiConfig())
	c, rec := newGeminiResponseModelCheckContext(t, PlatformAntigravity)
	svc := newAntigravityRMCService(rmcGeminiStream("", rmcGeminiSent, rmcGeminiOther, true))
	result, err := svc.ForwardGemini(context.Background(), c, rmcAntigravityAccount(map[string]any{rmcGeminiSent: rmcGeminiSent}),
		rmcGeminiSent, "streamGenerateContent", true, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), false)
	requireAbortedPartialUsage(t, c, result, err, 3, 2)
	require.Contains(t, rec.Body.String(), "event: error")
	require.NotContains(t, rec.Body.String(), " world")
}

func TestAntigravityClaudeForwardAbortKeepsPartialUsage(t *testing.T) {
	installResponseModelCheckProvider(t, blockGeminiConfig())
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 601)
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Platform, PlatformAntigravity))
	svc := newAntigravityRMCService(rmcGeminiStream("", rmcGeminiSent, rmcGeminiOther, true))
	result, err := svc.Forward(context.Background(), c, rmcAntigravityAccount(map[string]any{"claude-test-opus": rmcGeminiSent}),
		[]byte(`{"model":"claude-test-opus","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`), false)
	requireAbortedPartialUsage(t, c, result, err, 3, 2)
	require.Contains(t, rec.Body.String(), "event: error")
	require.NotContains(t, rec.Body.String(), "message_stop")
}

func TestAntigravityUpstreamForwardAbortKeepsPartialUsage(t *testing.T) {
	installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, _ := newResponseModelCheckGinContext(t, "claude-test-opus", 501)
	result, err := runAntigravityUpstreamRMC(t, c, anthropicLateModelTestStream("claude-test-haiku"), true)
	require.True(t, IsResponseModelCheckAborted(err), "err=%v", err)
	require.NotNil(t, result)
	require.True(t, result.Usage.hasObservedTokens())
	outcome := ResponseOutcomeFromContext(c)
	require.True(t, outcome.ResponseModelCheckAborted)
	require.Equal(t, BillingWaivedReasonResponseModelMismatch, streamErrorBillingWaivedReason(result.Stream, outcome))
}

func TestAntigravityCompatForwardAbortKeepsPartialUsage(t *testing.T) {
	for name, protocol := range map[string]antigravityCompatProtocol{"chat": antigravityCompatChatCompletions, "responses": antigravityCompatResponses} {
		t.Run(name, func(t *testing.T) {
			installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
			c, rec := newResponseModelCheckGinContext(t, "gemini-test-pro", 501)
			beginUpstreamResponseModelObservation(c)
			SetOpsUpstreamModel(c, "gemini-test-pro")
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, nil)
			call := &antigravityCompatUpstreamCall{
				request:      antigravityCompatRequest{protocol: protocol, originalModel: "gemini-test-pro", clientStream: true, startTime: time.Now()},
				billingModel: "gemini-test-pro",
				prefix:       "test",
			}
			upstream := antigravityCompatGeminiChunk("", "hi", false) + antigravityCompatGeminiChunk("gemini-test-flash", " there", true)
			result, err := svc.consumeAntigravityCompatResponse(context.Background(), c, newAntigravityCompatAccount(AccountTypeOAuth), call, newGatewayRMCUpstreamResponse(upstream))
			requireAbortedPartialUsage(t, c, result, err, 8, 1)
			require.NotContains(t, rec.Body.String(), "there")
		})
	}
}

// ── 4. OpenAI WS v2 透传：中途拦截的本轮用量交给 AfterTurn ──

func TestOpenAIWSPassthroughAbortReportsTurnPartialUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))

	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	upstreamConn := &openAIWSCaptureConn{
		events: [][]byte{
			[]byte(rmcWSCreated("gpt-test")),
			[]byte(rmcWSDelta()),
			[]byte(rmcWSCompleted("gpt-test-mini")),
		},
	}
	svc := &OpenAIGatewayService{
		cfg:                       cfg,
		httpUpstream:              &httpUpstreamRecorder{},
		cache:                     &stubGatewayCache{},
		openaiWSResolver:          NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:             NewCodexToolCorrector(),
		openaiWSPassthroughDialer: &openAIWSCaptureDialer{conn: upstreamConn},
	}
	account := &Account{
		ID: 12, Name: "rmc-ws-passthrough", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModePassthrough},
	}

	type turnReport struct {
		result *OpenAIForwardResult
		err    error
	}
	reports := make(chan turnReport, 4)
	hooks := &OpenAIWSIngressHooks{
		AfterTurn: func(_ int, result *OpenAIForwardResult, turnErr error) {
			reports <- turnReport{result: result, err: turnErr}
		},
	}
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ginCtx.Request = r.Clone(r.Context())
		withResponseModelCheckOpenAIContext(ginCtx, "gpt-test", account.ID)
		SetOpsUpstreamModel(ginCtx, "gpt-test")
		readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		_, firstMessage, readErr := conn.Read(readCtx)
		cancel()
		if readErr != nil {
			return
		}
		_ = svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, hooks)
	}))
	defer wsServer.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-test","input":"hi"}`)))
	cancelWrite()
	var frames [][]byte
	for {
		readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
		_, payload, readErr := clientConn.Read(readCtx)
		cancelRead()
		if readErr != nil {
			break
		}
		frames = append(frames, payload)
	}
	joined := string(bytes.Join(frames, []byte("\n")))
	require.Contains(t, joined, "response.failed")
	require.NotContains(t, joined, "response.completed")

	select {
	case report := <-reports:
		require.True(t, IsResponseModelCheckAborted(report.err), "err=%v", report.err)
		require.NotNil(t, report.result, "aborted turn must be recorded")
		require.Equal(t, 7, report.result.Usage.InputTokens)
		require.Equal(t, 2, report.result.Usage.OutputTokens)
		require.NotNil(t, report.result.ResponseOutcome)
		require.True(t, report.result.ResponseOutcome.ResponseModelCheckAborted)
		require.Equal(t, BillingWaivedReasonResponseModelMismatch, streamErrorBillingWaivedReason(report.result.Stream, report.result.ResponseOutcome))
	case <-time.After(5 * time.Second):
		t.Fatal("passthrough turn was not reported")
	}
}

// ── OpenAI Responses 上游 → Chat / Messages 桥：usage 只在被拦截的终止事件里 ──

//nolint:staticcheck // 测试辅助函数按「结果、错误、副产物」顺序返回，便于断言
func runOpenAIBridgeForwardRMC(t *testing.T, messages bool) (*OpenAIForwardResult, error, *httptest.ResponseRecorder, *gin.Context) {
	t.Helper()
	c, rec := newResponseModelCheckGinContext(t, "gpt-test", 125)
	upstream := &rmcEchoUpstream{body: rmcResponsesStreamTerminalSwap}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 125, Name: "rmc-openai-bridge", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1,
		Credentials: map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-acc"},
		Status:      StatusActive, Schedulable: true, RateMultiplier: f64p(1),
	}
	if messages {
		result, err := svc.ForwardAsAnthropic(context.Background(), c, account,
			[]byte(`{"model":"gpt-test","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`), "", "")
		return result, err, rec, c
	}
	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account,
		[]byte(`{"model":"gpt-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`), "", "")
	return result, err, rec, c
}

func TestOpenAIChatCompletionsBridgeAbortMergesTerminalUsage(t *testing.T) {
	installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	result, err, rec, c := runOpenAIBridgeForwardRMC(t, false)
	requireOpenAIAbortedPartialUsage(t, c, result, err, 3, 2)
	require.Contains(t, rec.Body.String(), "hello there")
	require.NotContains(t, rec.Body.String(), "[DONE]")
}

func TestOpenAIMessagesBridgeAbortMergesTerminalUsage(t *testing.T) {
	installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	result, err, rec, c := runOpenAIBridgeForwardRMC(t, true)
	requireOpenAIAbortedPartialUsage(t, c, result, err, 3, 2)
	require.Contains(t, rec.Body.String(), "event: error")
	require.NotContains(t, rec.Body.String(), "message_stop")
}
