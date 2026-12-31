package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func rmcWSCreated(model string) string {
	return `{"type":"response.created","response":{"id":"resp_rmc","object":"response","status":"in_progress","model":"` + model + `"}}`
}

func rmcWSDelta() string {
	return `{"type":"response.output_text.delta","response_id":"resp_rmc","delta":"hi"}`
}

func rmcWSCompleted(model string) string {
	return `{"type":"response.completed","response":{"id":"resp_rmc","object":"response","status":"completed","model":"` + model + `","output":[],"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9}}}`
}

// withResponseModelCheckOpenAIContext 给 gin context 挂上后置校验 arm 所需的上下文：API Key、
// 客户模型与 setOpsSelectedAccount 写入的账号。
func withResponseModelCheckOpenAIContext(c *gin.Context, clientModel string, accountID int64) {
	ctx := context.WithValue(c.Request.Context(), ctxkey.Model, clientModel)
	ctx = context.WithValue(ctx, ctxkey.AccountID, accountID)
	ctx = context.WithValue(ctx, ctxkey.Platform, PlatformOpenAI)
	ctx = context.WithValue(ctx, ctxkey.RequestID, "req-rmc-ws")
	c.Request = c.Request.WithContext(ctx)
	groupID := int64(3)
	c.Set(ginContextKeyAPIKey, &APIKey{ID: 21, UserID: 31, GroupID: &groupID, Name: "test-key"})
}

func requireNoResponseModelCheckLogs(t *testing.T, env *responseModelCheckTestEnv) {
	t.Helper()
	time.Sleep(50 * time.Millisecond)
	env.repo.mu.Lock()
	defer env.repo.mu.Unlock()
	require.Empty(t, env.repo.logs)
}

// ── WS v2（HTTP 客户端、WS 上游） ──

func runResponseModelCheckForwardV2(t *testing.T, events ...string) (*OpenAIForwardResult, error, *httptest.ResponseRecorder, *gin.Context) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc, account := newSafetyReviewForwardV2Service(t, events...)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.98.0")
	withResponseModelCheckOpenAIContext(c, "gpt-test", account.ID)
	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-test","stream":true,"input":"hello"}`))
	return result, err, rec, c
}

func TestOpenAIWSv2ResponseModelMismatchFailsOverBeforeOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	result, err, rec, _ := runResponseModelCheckForwardV2(t, rmcWSCreated("gpt-test-mini"), rmcWSDelta(), rmcWSCompleted("gpt-test-mini"))

	require.Nil(t, result)
	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "err=%v", err)
	require.True(t, failoverErr.IsResponseModelCheckFailure())
	require.False(t, failoverErr.ShouldReportAccountScheduleFailure())
	require.Empty(t, rec.Body.String(), "buffered response.created must not reach the client")

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStagePreOutputFailover, logs[0].ResponseModelCheck.Stage)
	require.Equal(t, "gpt-test", logs[0].ResponseModelCheck.SentModel)
	require.Equal(t, "gpt-test-mini", logs[0].ResponseModelCheck.ResponseModel)
}

func TestOpenAIWSv2ResponseModelMismatchObserveOnlyKeepsStreaming(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeObserve, true, false))
	result, err, rec, _ := runResponseModelCheckForwardV2(t, rmcWSCreated("gpt-test-mini"), rmcWSDelta(), rmcWSCompleted("gpt-test-mini"))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Contains(t, rec.Body.String(), "response.completed")
	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageObserve, logs[0].ResponseModelCheck.Stage)
}

func TestOpenAIWSv2ResponseModelMatchIsUntouched(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	result, err, rec, _ := runResponseModelCheckForwardV2(t, rmcWSCreated("gpt-test-2026-01-02"), rmcWSDelta(), rmcWSCompleted("gpt-test-2026-01-02"))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Contains(t, rec.Body.String(), "response.completed")
	requireNoResponseModelCheckLogs(t, env)
}

func TestOpenAIWSv2ResponseModelMismatchAbortsAfterOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	// 首个事件是 token 事件（不带模型），立即写出；模型直到终止事件才声明。
	result, err, rec, c := runResponseModelCheckForwardV2(t, rmcWSDelta(), rmcWSCompleted("gpt-test-mini"))

	require.True(t, IsResponseModelCheckAborted(err), "err=%v", err)
	require.True(t, IsResponseCommitted(c))
	require.NotNil(t, result, "partial usage result is kept")
	require.NotNil(t, result.ResponseOutcome)
	require.True(t, result.ResponseOutcome.ResponseModelCheckAborted)
	require.Equal(t, BillingWaivedReasonResponseModelMismatch, streamErrorBillingWaivedReason(true, result.ResponseOutcome))
	body := rec.Body.String()
	require.Contains(t, body, `"response.output_text.delta"`)
	require.Contains(t, body, `"type":"response.failed"`)
	require.Contains(t, body, defaultResponseModelCheckBlockMessage)
	require.NotContains(t, body, `"type":"response.completed"`)

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageMidStreamAbort, logs[0].ResponseModelCheck.Stage)
}

// ── WS↔HTTP 桥接 ──

func runResponseModelCheckBridgeTurn(t *testing.T, turn int, sse string) (*OpenAIForwardResult, error, [][]byte) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(sse)),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{ID: 12, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1, Credentials: map[string]any{"api_key": "sk-test"}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	withResponseModelCheckOpenAIContext(c, "gpt-test", account.ID)
	payload := []byte(`{"type":"response.create","model":"gpt-test","input":"hi","stream":true}`)
	var writes [][]byte
	result, err := svc.proxyOpenAIWSHTTPBridgeTurn(
		context.Background(), c, account, "sk-test", payload, len(payload),
		"gpt-test", "", "", "", "", turn, nil,
		func(message []byte) error {
			writes = append(writes, append([]byte(nil), message...))
			return nil
		},
	)
	return result, err, writes
}

func rmcSSE(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		b.WriteString("data: " + e + "\n\n")
	}
	return b.String()
}

func TestOpenAIWSHTTPBridgeResponseModelMismatchFailsOverBeforeOutput(t *testing.T) {
	for _, turn := range []int{1, 2} {
		env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
		result, err, writes := runResponseModelCheckBridgeTurn(t, turn, rmcSSE(rmcWSCreated("gpt-test-mini"), rmcWSDelta(), rmcWSCompleted("gpt-test-mini")))
		require.Nil(t, result, "turn=%d", turn)
		var failoverErr *UpstreamFailoverError
		require.True(t, errors.As(err, &failoverErr), "turn=%d err=%v", turn, err)
		require.True(t, failoverErr.IsResponseModelCheckFailure())
		require.Empty(t, writes, "turn=%d: nothing may reach the client", turn)
		logs := env.waitLogs(t, 1)
		require.Equal(t, ResponseModelCheckStagePreOutputFailover, logs[0].ResponseModelCheck.Stage)
	}
}

func TestOpenAIWSHTTPBridgeResponseModelMismatchObserveOnlyKeepsStreaming(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeObserve, true, false))
	result, err, writes := runResponseModelCheckBridgeTurn(t, 1, rmcSSE(rmcWSCreated("gpt-test-mini"), rmcWSDelta(), rmcWSCompleted("gpt-test-mini")))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, writes, 3)
	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageObserve, logs[0].ResponseModelCheck.Stage)
}

func TestOpenAIWSHTTPBridgeResponseModelMatchIsUntouched(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	result, err, writes := runResponseModelCheckBridgeTurn(t, 1, rmcSSE(rmcWSCreated("gpt-test"), rmcWSDelta(), rmcWSCompleted("gpt-test")))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, writes, 3)
	requireNoResponseModelCheckLogs(t, env)
}

func TestOpenAIWSHTTPBridgeResponseModelMismatchAbortsAfterOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	result, err, writes := runResponseModelCheckBridgeTurn(t, 1, rmcSSE(rmcWSDelta(), rmcWSCompleted("gpt-test-mini")))

	require.True(t, IsResponseModelCheckAborted(err), "err=%v", err)
	var closeErr *OpenAIWSClientCloseError
	require.True(t, errors.As(err, &closeErr))
	require.Equal(t, coderws.StatusTryAgainLater, closeErr.StatusCode())
	require.NotNil(t, result)
	require.True(t, result.ResponseOutcome.ResponseModelCheckAborted)
	require.Len(t, writes, 2)
	require.Equal(t, "response.output_text.delta", gjson.GetBytes(writes[0], "type").String())
	require.Equal(t, "response.failed", gjson.GetBytes(writes[1], "type").String())
	require.Equal(t, defaultResponseModelCheckBlockMessage, gjson.GetBytes(writes[1], "response.error.message").String())
	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageMidStreamAbort, logs[0].ResponseModelCheck.Stage)
}

// ── WS ingress（客户端 WS、原生上游 WS） ──

type rmcIngressRun struct {
	frames     []string
	err        error
	turnResult *OpenAIForwardResult
	turnErr    error
}

func runResponseModelCheckIngress(t *testing.T, events ...string) rmcIngressRun {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := newOpenAIWSV2TestConfig()
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	raw := make([][]byte, 0, len(events))
	for _, e := range events {
		raw = append(raw, []byte(e))
	}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: &openAIWSCaptureConn{events: raw}})
	account := Account{
		ID: 5421, Name: "openai-ingress-rmc", Platform: PlatformOpenAI,
		Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
	}
	repo := &openAIWSIngressCapacityShedRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{account}}}
	svc := &OpenAIGatewayService{
		accountRepo: repo, rateLimitService: &RateLimitService{accountRepo: repo},
		httpUpstream: &httpUpstreamRecorder{}, cache: &stubGatewayCache{}, cfg: cfg,
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(),
		openaiWSPool: pool,
	}

	var (
		mu  sync.Mutex
		out rmcIngressRun
	)
	serverDone := make(chan struct{})
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(serverDone)
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		req := r.Clone(r.Context())
		req.Header = req.Header.Clone()
		req.Header.Set("User-Agent", "unit-test-agent/1.0")
		ginCtx.Request = req
		withResponseModelCheckOpenAIContext(ginCtx, "gpt-test", account.ID)
		readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		_, firstMessage, readErr := conn.Read(readCtx)
		cancel()
		if readErr != nil {
			return
		}
		hooks := &OpenAIWSIngressHooks{AfterTurn: func(_ int, result *OpenAIForwardResult, turnErr error) {
			mu.Lock()
			out.turnResult, out.turnErr = result, turnErr
			mu.Unlock()
		}}
		proxyErr := svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, &account, "sk-test", firstMessage, hooks)
		mu.Lock()
		out.err = proxyErr
		mu.Unlock()
	}))
	defer wsServer.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-test","stream":true}`)))
	cancelWrite()

	var frames []string
	for {
		readCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, message, readErr := clientConn.Read(readCtx)
		cancel()
		if readErr != nil {
			break
		}
		frames = append(frames, string(message))
		if t := gjson.Get(string(message), "type").String(); t == "response.completed" || t == "response.failed" {
			break
		}
	}
	_ = clientConn.CloseNow()
	select {
	case <-serverDone:
	case <-time.After(5 * time.Second):
		t.Fatal("waiting for ingress websocket shutdown timed out")
	}
	mu.Lock()
	defer mu.Unlock()
	out.frames = frames
	return out
}

func TestOpenAIWSIngressResponseModelMismatchFailsOverOnFirstTurn(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	run := runResponseModelCheckIngress(t, rmcWSCreated("gpt-test-mini"), rmcWSDelta(), rmcWSCompleted("gpt-test-mini"))

	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(run.err, &failoverErr), "err=%v", run.err)
	require.True(t, failoverErr.IsResponseModelCheckFailure())
	require.Empty(t, run.frames, "nothing may reach the client before failover")
	require.Nil(t, run.turnResult)
	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStagePreOutputFailover, logs[0].ResponseModelCheck.Stage)
}

func TestOpenAIWSIngressResponseModelMatchIsUntouched(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	run := runResponseModelCheckIngress(t, rmcWSCreated("gpt-test"), rmcWSDelta(), rmcWSCompleted("gpt-test"))

	require.Len(t, run.frames, 3)
	require.NoError(t, run.turnErr)
	requireNoResponseModelCheckLogs(t, env)
}

func TestOpenAIWSIngressResponseModelMismatchObserveOnlyKeepsStreaming(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeObserve, true, false))
	run := runResponseModelCheckIngress(t, rmcWSCreated("gpt-test-mini"), rmcWSDelta(), rmcWSCompleted("gpt-test-mini"))

	require.Len(t, run.frames, 3)
	require.NoError(t, run.turnErr)
	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageObserve, logs[0].ResponseModelCheck.Stage)
}

func TestOpenAIWSIngressResponseModelMismatchAbortsAfterOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	run := runResponseModelCheckIngress(t, rmcWSDelta(), rmcWSCompleted("gpt-test-mini"))

	require.Len(t, run.frames, 2)
	require.Equal(t, "response.output_text.delta", gjson.Get(run.frames[0], "type").String())
	require.Equal(t, "response.failed", gjson.Get(run.frames[1], "type").String())
	require.Equal(t, defaultResponseModelCheckBlockMessage, gjson.Get(run.frames[1], "response.error.message").String())

	require.True(t, IsResponseModelCheckAborted(run.err), "err=%v", run.err)
	var closeErr *OpenAIWSClientCloseError
	require.True(t, errors.As(run.err, &closeErr), "handler closes the session with the gateway-chosen code")
	require.True(t, IsResponseModelCheckAborted(run.turnErr))
	require.NotNil(t, run.turnResult, "AfterTurn receives the partial turn result for usage")
	require.True(t, run.turnResult.ResponseOutcome.ResponseModelCheckAborted)
	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageMidStreamAbort, logs[0].ResponseModelCheck.Stage)
}

// ── WS v2 透传 ──

func TestOpenAIWSPassthroughResponseModelCheck(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	newCtx := func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		withResponseModelCheckOpenAIContext(c, "gpt-test", 12)
		SetOpsUpstreamModel(c, "gpt-test")
		return c
	}
	clientModel := func() string { return "gpt-test" }
	created := []byte(rmcWSCreated("gpt-test-mini"))

	t.Run("pre-output mismatch fails over", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
		var observer *upstreamResponseModelObserver
		err := svc.checkOpenAIWSPassthroughResponseModel(context.Background(), newCtx(), nil, &observer, "response.created", "resp_rmc", created, false, clientModel)
		var failoverErr *UpstreamFailoverError
		require.True(t, errors.As(err, &failoverErr))
		require.True(t, failoverErr.IsResponseModelCheckFailure())
		require.Equal(t, ResponseModelCheckStagePreOutputFailover, env.waitLogs(t, 1)[0].ResponseModelCheck.Stage)
	})
	t.Run("later turn aborts", func(t *testing.T) {
		installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
		var observer *upstreamResponseModelObserver
		err := svc.checkOpenAIWSPassthroughResponseModel(context.Background(), newCtx(), nil, &observer, "response.created", "resp_rmc", created, true, clientModel)
		require.True(t, IsResponseModelCheckAborted(err))
		require.True(t, observer.ResponseOutcome().ResponseModelCheckAborted)
	})
	t.Run("observe only and match continue", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeObserve, true, false))
		c := newCtx()
		var observer *upstreamResponseModelObserver
		require.NoError(t, svc.checkOpenAIWSPassthroughResponseModel(context.Background(), c, nil, &observer, "response.created", "resp_rmc", created, false, clientModel))
		require.Equal(t, ResponseModelCheckStageObserve, env.waitLogs(t, 1)[0].ResponseModelCheck.Stage)
		completed := []byte(rmcWSCompleted("gpt-test-mini"))
		require.NoError(t, svc.checkOpenAIWSPassthroughResponseModel(context.Background(), c, nil, &observer, "response.completed", "resp_rmc", completed, true, clientModel))
		require.Nil(t, observer, "terminal event resets the per-turn observer")
	})
	t.Run("not armed without provider", func(t *testing.T) {
		prev := responseModelCheckProvider.Load()
		responseModelCheckProvider.Store(nil)
		t.Cleanup(func() { responseModelCheckProvider.Store(prev) })
		var observer *upstreamResponseModelObserver
		require.NoError(t, svc.checkOpenAIWSPassthroughResponseModel(context.Background(), newCtx(), nil, &observer, "response.created", "resp_rmc", created, false, clientModel))
	})
}

// ── Codex video_read（整包收齐后才回复客户端） ──

func runResponseModelCheckAPIKeyVideoRead(t *testing.T, responseModel string) (*OpenAIForwardResult, error, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	const localFileID = "file-aabbccddeeff001122334455"
	const upstreamFileID = "file-upstream998877665544"
	upstream := &scriptedVideoUpstream{}
	upstream.handler = func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
		jsonResp := func(body string) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		switch {
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/v1/files"):
			return jsonResp(`{"id":"` + upstreamFileID + `","object":"file","purpose":"user_data","status":"processed"}`)
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/v1/responses"):
			return jsonResp(`{"id":"resp_video_rmc","object":"response","status":"completed","model":"` + responseModel + `","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":40,"output_tokens":5,"total_tokens":45}}`)
		case req.Method == http.MethodDelete:
			return jsonResp(`{"id":"` + upstreamFileID + `","object":"file","deleted":true}`)
		}
		return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 701, Name: "relay-apikey", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: 4,
		Credentials: map[string]any{"api_key": "sk-upstream-relay", "base_url": "https://relay.example.com/v1"},
		Extra:       map[string]any{CodexVideoReadBridgeExtraKey: true},
	}
	reqBody := []byte(`{"model":"gpt-test","tools":[{"type":"video_read","execution":"server"}],"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"What is in the clip?"},{"type":"input_video_reference","execution":"server","file_id":"` + localFileID + `"}]}]}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
	ctx := openaivideo.WithFileWithName(req.Context(), localFileID, "sample-clip.mp4", testVideoMP4Bytes())
	lease, leaseErr := svc.VideoStore().AcquireWorkingLease()
	require.NoError(t, leaseErr)
	t.Cleanup(lease.ReleaseAll)
	ctx = openaivideo.WithWorkingLease(ctx, lease)
	c.Request = req.WithContext(ctx)
	withResponseModelCheckOpenAIContext(c, "gpt-test", account.ID)
	result, err := svc.Forward(c.Request.Context(), c, account, reqBody)
	return result, err, rec
}

func TestOpenAIAPIKeyVideoReadResponseModelMismatchFailsOver(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	result, err, rec := runResponseModelCheckAPIKeyVideoRead(t, "gpt-test-mini")
	require.Nil(t, result)
	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "err=%v", err)
	require.True(t, failoverErr.IsResponseModelCheckFailure())
	require.Empty(t, rec.Body.String())
	require.Equal(t, ResponseModelCheckStagePreOutputFailover, env.waitLogs(t, 1)[0].ResponseModelCheck.Stage)
}

func TestOpenAIAPIKeyVideoReadResponseModelMatchIsUntouched(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	result, err, rec := runResponseModelCheckAPIKeyVideoRead(t, "gpt-test")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, rec.Code)
	requireNoResponseModelCheckLogs(t, env)
}

func TestOpenAICodexVideoReadResponseModelMismatchFailsOverAndStopsTurns(t *testing.T) {
	gin.SetMode(gin.TestMode)
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	const stagedFileID = "file-aabbccddeeff001122334455"
	const remoteFileID = "file_remote_codex_rmc"
	codexTurns := 0
	upstream := &scriptedVideoUpstream{}
	upstream.handler = func(req *http.Request, _ []byte, _ int) (*http.Response, error) {
		jsonResp := func(status int, body string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		switch {
		case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
			return jsonResp(http.StatusOK, `{"status":"success","file_id":"`+remoteFileID+`","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=token"}`)
		case req.Method == http.MethodPut:
			return jsonResp(http.StatusCreated, "")
		case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files/"+remoteFileID+"/uploaded":
			return jsonResp(http.StatusOK, `{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`)
		case req.Method == http.MethodPost && req.URL.String() == chatgptCodexURL:
			codexTurns++
			sse := "event: response.completed\n" +
				`data: {"type":"response.completed","response":{"id":"resp_turn_1","object":"response","status":"completed","model":"gpt-test-mini","output":[{"id":"fc_1","type":"function_call","call_id":"call_vr_1","name":"video_read","arguments":"{\"start\":0,\"end\":2,\"fps\":1}"}],"usage":{"input_tokens":110,"output_tokens":30,"total_tokens":140}}}` + "\n\n"
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
		}
		return jsonResp(http.StatusNotFound, "")
	}
	cfg := &config.Config{}
	cfg.Gateway.CodexVideoReadBridgeEnabled = true
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
	account := &Account{
		ID: 77, Name: "codex-oauth", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Status: StatusActive, Schedulable: true, Concurrency: 2,
		Credentials: map[string]any{"access_token": "oauth-test-token", "chatgpt_account_id": "acct_codex_77"},
	}
	reqBody := []byte(`{"model":"gpt-5.4","tools":[{"type":"video_read","execution":"server"}],"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Inspect this clip."},{"type":"input_video_reference","execution":"server","file_id":"` + stagedFileID + `"}]}]}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
	c.Request = req.WithContext(openaivideo.WithFile(req.Context(), stagedFileID, testVideoMP4Bytes()))
	withResponseModelCheckOpenAIContext(c, "gpt-5.4", account.ID)

	result, err := svc.Forward(c.Request.Context(), c, account, reqBody)
	require.Nil(t, result)
	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "err=%v", err)
	require.True(t, failoverErr.IsResponseModelCheckFailure())
	require.Equal(t, 1, codexTurns, "the mismatching turn stops further internal rounds")
	require.Empty(t, rec.Body.String())
	require.Equal(t, ResponseModelCheckStagePreOutputFailover, env.waitLogs(t, 1)[0].ResponseModelCheck.Stage)
}
