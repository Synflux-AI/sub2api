package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// ── Gemini 系链路后置校验 ──

const (
	rmcGeminiSent  = "gemini-test-pro"
	rmcGeminiOther = "gemini-test-flash"
)

func newGeminiResponseModelCheckContext(t *testing.T, platform string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	c, rec := newResponseModelCheckGinContext(t, rmcGeminiSent, 601)
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Platform, platform))
	SetOpsUpstreamModel(c, rmcGeminiSent)
	beginUpstreamResponseModelObservation(c)
	return c, rec
}

func rmcGeminiChunk(model, text string, finish bool) string {
	finishField := ""
	if finish {
		finishField = `,"finishReason":"STOP"`
	}
	return `{"candidates":[{"content":{"role":"model","parts":[{"text":"` + text + `"}]}` + finishField + `}],` +
		`"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5},"modelVersion":"` + model + `"}`
}

// rmcGeminiStream 生成两段 Gemini SSE；prefix 是首个数据帧之前的透传内容（心跳等）。
func rmcGeminiStream(prefix, firstModel, secondModel string, wrap bool) string {
	first := rmcGeminiChunk(firstModel, "hello", false)
	second := rmcGeminiChunk(secondModel, " world", true)
	if wrap {
		first = `{"response":` + first + `}`
		second = `{"response":` + second + `}`
	}
	return prefix + "data: " + first + "\n\n" + "data: " + second + "\n\n"
}

func rmcStreamResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func rmcJSONResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func rmcGeminiAccount() *Account {
	return &Account{ID: 601, Name: "rmc-gemini", Platform: PlatformGemini, Type: AccountTypeAPIKey}
}

func requireResponseModelCheckFailover(t *testing.T, env *responseModelCheckTestEnv, err error) {
	t.Helper()
	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr), "want failover error, got %v", err)
	require.True(t, failoverErr.IsResponseModelCheckFailure())
	require.True(t, failoverErr.SafeToFailoverAfterWrite)
	require.False(t, failoverErr.ShouldReportAccountScheduleFailure())
	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStagePreOutputFailover, logs[0].ResponseModelCheck.Stage)
	require.Equal(t, rmcGeminiSent, logs[0].ResponseModelCheck.SentModel)
	require.Equal(t, rmcGeminiOther, logs[0].ResponseModelCheck.ResponseModel)
}

func requireResponseModelCheckAborted(t *testing.T, env *responseModelCheckTestEnv, c *gin.Context, err error) {
	t.Helper()
	require.True(t, IsResponseModelCheckAborted(err), "want aborted, got %v", err)
	require.True(t, IsResponseCommitted(c))
	outcome := ResponseOutcomeFromContext(c)
	require.NotNil(t, outcome)
	require.True(t, outcome.ResponseModelCheckAborted)
	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageMidStreamAbort, logs[0].ResponseModelCheck.Stage)
}

func requireNoResponseModelCheckLogs(t *testing.T, env *responseModelCheckTestEnv) {
	t.Helper()
	time.Sleep(50 * time.Millisecond)
	env.repo.mu.Lock()
	defer env.repo.mu.Unlock()
	require.Empty(t, env.repo.logs)
}

func blockGeminiConfig() *ResponseModelCheckConfig {
	return blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false)
}

func observeGeminiConfig() *ResponseModelCheckConfig {
	return blockAllResponseModelCheckConfig(ResponseModelCheckModeObserve, true, false)
}

// ── Gemini 原生流 ──

func runGeminiNativeStream(t *testing.T, c *gin.Context, body string) error {
	t.Helper()
	svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
	_, err := svc.handleNativeStreamingResponse(context.Background(), c, rmcStreamResponse(body), rmcGeminiAccount(), time.Now(), false, rmcGeminiSent, "", nil)
	return err
}

func TestGeminiNativeStreamResponseModelCheck(t *testing.T) {
	keepalive := ": ping\n\ndata: \n\n"

	t.Run("first chunk mismatch after keepalive fails over", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		err := runGeminiNativeStream(t, c, rmcGeminiStream(keepalive, rmcGeminiOther, rmcGeminiOther, false))
		requireResponseModelCheckFailover(t, env, err)
		require.NotContains(t, rec.Body.String(), "candidates", "mismatched chunk must not reach the client")
		require.False(t, IsResponseCommitted(c))
	})

	t.Run("observe only keeps streaming", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, observeGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		err := runGeminiNativeStream(t, c, rmcGeminiStream("", rmcGeminiOther, rmcGeminiOther, false))
		require.NoError(t, err)
		require.Contains(t, rec.Body.String(), " world")
		logs := env.waitLogs(t, 1)
		require.Equal(t, ResponseModelCheckStageObserve, logs[0].ResponseModelCheck.Stage)
	})

	t.Run("thinking tier base response is untouched", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		SetOpsUpstreamModel(c, "gemini-test-pro-high")
		err := runGeminiNativeStream(t, c, rmcGeminiStream("", rmcGeminiSent, rmcGeminiSent, false))
		require.NoError(t, err)
		require.Contains(t, rec.Body.String(), " world")
		requireNoResponseModelCheckLogs(t, env)
	})

	t.Run("mid stream mismatch aborts with native error frame", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		err := runGeminiNativeStream(t, c, rmcGeminiStream("", rmcGeminiSent, rmcGeminiOther, false))
		requireResponseModelCheckAborted(t, env, c, err)
		body := rec.Body.String()
		require.Contains(t, body, "hello")
		require.NotContains(t, body, " world")
		require.Contains(t, body, `"error":{"code":502`)
		require.Contains(t, body, defaultResponseModelCheckBlockMessage)
	})
}

// ── Gemini → Claude 兼容流 ──

func TestGeminiMessagesStreamResponseModelCheck(t *testing.T) {
	run := func(t *testing.T, c *gin.Context, body string) error {
		svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
		_, err := svc.handleStreamingResponse(context.Background(), c, rmcStreamResponse(body), rmcGeminiAccount(), time.Now(), "claude-test-opus", rmcGeminiSent)
		return err
	}

	t.Run("first chunk mismatch fails over before message_start", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		err := run(t, c, rmcGeminiStream("", rmcGeminiOther, rmcGeminiOther, false))
		requireResponseModelCheckFailover(t, env, err)
		require.Empty(t, rec.Body.String())
	})

	t.Run("observe only keeps streaming", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, observeGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		require.NoError(t, run(t, c, rmcGeminiStream("", rmcGeminiOther, rmcGeminiOther, false)))
		require.Contains(t, rec.Body.String(), "message_stop")
		env.waitLogs(t, 1)
	})

	t.Run("match is untouched", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		require.NoError(t, run(t, c, rmcGeminiStream("", rmcGeminiSent, rmcGeminiSent, false)))
		require.Contains(t, rec.Body.String(), "message_stop")
		requireNoResponseModelCheckLogs(t, env)
	})

	t.Run("mid stream mismatch aborts with event error", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		err := run(t, c, rmcGeminiStream("", rmcGeminiSent, rmcGeminiOther, false))
		requireResponseModelCheckAborted(t, env, c, err)
		body := rec.Body.String()
		require.Contains(t, body, "hello")
		require.Contains(t, body, "event: error")
		require.Contains(t, body, defaultResponseModelCheckBlockMessage)
		require.NotContains(t, body, "message_stop")
	})
}

// ── Gemini → Claude 兼容流（Antigravity 渲染）与 Antigravity Claude 流共用的 streamGeminiSSEAsClaude ──

func TestGeminiMessagesAntigravityRenderStreamResponseModelCheck(t *testing.T) {
	run := func(t *testing.T, c *gin.Context, body string) error {
		svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
		_, err := svc.handleStreamingResponseWithAntigravity(context.Background(), c, rmcStreamResponse(body), rmcGeminiAccount(), time.Now(), "claude-test-opus", rmcGeminiSent)
		return err
	}

	t.Run("first chunk mismatch fails over", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		err := run(t, c, rmcGeminiStream("", rmcGeminiOther, rmcGeminiOther, false))
		requireResponseModelCheckFailover(t, env, err)
		require.Empty(t, rec.Body.String())
	})

	t.Run("match is untouched", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		require.NoError(t, run(t, c, rmcGeminiStream("", rmcGeminiSent, rmcGeminiSent, false)))
		require.Contains(t, rec.Body.String(), "message_stop")
		requireNoResponseModelCheckLogs(t, env)
	})

	t.Run("mid stream mismatch aborts with event error", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		err := run(t, c, rmcGeminiStream("", rmcGeminiSent, rmcGeminiOther, false))
		requireResponseModelCheckAborted(t, env, c, err)
		body := rec.Body.String()
		require.Contains(t, body, "event: error")
		require.Contains(t, body, defaultResponseModelCheckBlockMessage)
		require.NotContains(t, body, "message_stop")
	})
}

// ── Gemini → OpenAI Chat / Responses 兼容流 ──

func TestGeminiOpenAICompatStreamResponseModelCheck(t *testing.T) {
	protocols := []struct {
		name     string
		protocol geminiOpenAIProtocol
		errFrame string
	}{
		{"chat", geminiOpenAIProtocolChatCompletions, `data: {"error":`},
		{"responses", geminiOpenAIProtocolResponses, "event: error"},
	}
	for _, p := range protocols {
		run := func(t *testing.T, c *gin.Context, body string) error {
			svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
			_, err := svc.handleOpenAIStreamingResponseFromGemini(context.Background(), c, rmcStreamResponse(body), rmcGeminiAccount(), time.Now(), "gpt-test", rmcGeminiSent, false, geminiOpenAIForwardOptions{protocol: p.protocol})
			return err
		}
		t.Run(p.name+" first chunk mismatch fails over", func(t *testing.T) {
			env := installResponseModelCheckProvider(t, blockGeminiConfig())
			c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
			err := run(t, c, rmcGeminiStream("", rmcGeminiOther, rmcGeminiOther, false))
			requireResponseModelCheckFailover(t, env, err)
			require.Empty(t, rec.Body.String())
		})
		t.Run(p.name+" observe only keeps streaming", func(t *testing.T) {
			env := installResponseModelCheckProvider(t, observeGeminiConfig())
			c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
			require.NoError(t, run(t, c, rmcGeminiStream("", rmcGeminiOther, rmcGeminiOther, false)))
			require.Contains(t, rec.Body.String(), "world")
			env.waitLogs(t, 1)
		})
		t.Run(p.name+" mid stream mismatch aborts", func(t *testing.T) {
			env := installResponseModelCheckProvider(t, blockGeminiConfig())
			c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
			err := run(t, c, rmcGeminiStream("", rmcGeminiSent, rmcGeminiOther, false))
			requireResponseModelCheckAborted(t, env, c, err)
			body := rec.Body.String()
			require.Contains(t, body, "hello")
			require.Contains(t, body, p.errFrame)
			require.Contains(t, body, defaultResponseModelCheckBlockMessage)
			require.NotContains(t, body, "world")
		})
	}
}

// ── Gemini Interactions 流 ──

func TestGeminiInteractionsStreamResponseModelCheck(t *testing.T) {
	created := func(model string) string {
		return `data: {"event_type":"interaction.created","interaction":{"id":"v1_rmc","model":"` + model + `","status":"in_progress"}}` + "\n\n"
	}
	completed := func(model string) string {
		return `data: {"event_type":"interaction.completed","interaction":{"id":"v1_rmc","model":"` + model + `","status":"completed","usage":{"total_input_tokens":3,"total_output_tokens":2}}}` + "\n\n"
	}
	run := func(t *testing.T, c *gin.Context, body string) error {
		svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
		_, err := svc.handleInteractionsStreamingResponse(c, rmcStreamResponse(body), time.Now(), rmcGeminiAccount(), "")
		return err
	}

	t.Run("first data line mismatch after keepalive fails over", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		err := run(t, c, ": ping\n\n"+created(rmcGeminiOther)+completed(rmcGeminiOther))
		requireResponseModelCheckFailover(t, env, err)
		require.NotContains(t, rec.Body.String(), "interaction")
	})

	t.Run("event line already written aborts", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		err := run(t, c, "event: interaction.created\n"+created(rmcGeminiOther)+completed(rmcGeminiOther))
		requireResponseModelCheckAborted(t, env, c, err)
		body := rec.Body.String()
		require.Contains(t, body, "event: error")
		require.Contains(t, body, `"event_type":"error"`)
		require.Contains(t, body, defaultResponseModelCheckBlockMessage)
		require.NotContains(t, body, "interaction.completed\"")
	})

	t.Run("mid stream mismatch aborts", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		err := run(t, c, created(rmcGeminiSent)+completed(rmcGeminiOther))
		requireResponseModelCheckAborted(t, env, c, err)
		require.Contains(t, rec.Body.String(), "interaction.created")
		require.NotContains(t, rec.Body.String(), `"status":"completed"`)
	})

	t.Run("match is untouched", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
		require.NoError(t, run(t, c, created(rmcGeminiSent)+completed(rmcGeminiSent)))
		require.Contains(t, rec.Body.String(), `"status":"completed"`)
		requireNoResponseModelCheckLogs(t, env)
	})
}

// ── Antigravity Gemini 流 ──

func TestAntigravityGeminiStreamResponseModelCheck(t *testing.T) {
	run := func(t *testing.T, c *gin.Context, body string) error {
		svc := &AntigravityGatewayService{}
		_, err := svc.handleGeminiStreamingResponse(c, rmcStreamResponse(body), time.Now(), antigravityStreamRuleOptions{ctx: context.Background(), account: &Account{ID: 601, Platform: PlatformAntigravity}, reqModel: rmcGeminiSent})
		return err
	}

	t.Run("first chunk mismatch fails over", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformAntigravity)
		err := run(t, c, rmcGeminiStream(": ping\n\n", rmcGeminiOther, rmcGeminiOther, true))
		requireResponseModelCheckFailover(t, env, err)
		require.NotContains(t, rec.Body.String(), "candidates")
	})

	t.Run("match is untouched", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformAntigravity)
		require.NoError(t, run(t, c, rmcGeminiStream("", rmcGeminiSent, rmcGeminiSent, true)))
		require.Contains(t, rec.Body.String(), " world")
		requireNoResponseModelCheckLogs(t, env)
	})

	t.Run("mid stream mismatch aborts", func(t *testing.T) {
		env := installResponseModelCheckProvider(t, blockGeminiConfig())
		c, rec := newGeminiResponseModelCheckContext(t, PlatformAntigravity)
		err := run(t, c, rmcGeminiStream("", rmcGeminiSent, rmcGeminiOther, true))
		requireResponseModelCheckAborted(t, env, c, err)
		body := rec.Body.String()
		require.Contains(t, body, "hello")
		require.NotContains(t, body, " world")
		require.Contains(t, body, "event: error")
		require.Contains(t, body, defaultResponseModelCheckBlockMessage)
	})
}

// ── 非流式与整包收集路径 ──

func TestGeminiNonStreamResponseModelCheckFailsOver(t *testing.T) {
	cases := []struct {
		name     string
		platform string
		call     func(c *gin.Context) error
	}{
		{"native", PlatformGemini, func(c *gin.Context) error {
			svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
			_, err := svc.handleNativeNonStreamingResponse(c, rmcJSONResponse(rmcGeminiChunk(rmcGeminiOther, "hi", true)), false, rmcGeminiAccount(), "", nil)
			return err
		}},
		{"claude compat", PlatformGemini, func(c *gin.Context) error {
			svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
			_, err := svc.handleNonStreamingResponse(c, rmcJSONResponse(rmcGeminiChunk(rmcGeminiOther, "hi", true)), "claude-test-opus", false)
			return err
		}},
		{"openai compat", PlatformGemini, func(c *gin.Context) error {
			svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
			_, err := svc.handleOpenAINonStreamingResponseFromGemini(context.Background(), c, rmcJSONResponse(rmcGeminiChunk(rmcGeminiOther, "hi", true)), "gpt-test", false, geminiOpenAIForwardOptions{protocol: geminiOpenAIProtocolChatCompletions})
			return err
		}},
		{"interactions", PlatformGemini, func(c *gin.Context) error {
			svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
			_, _, _, err := svc.handleInteractionsNonStreamingResponse(c, rmcJSONResponse(`{"id":"v1_rmc","model":"`+rmcGeminiOther+`","status":"completed"}`), rmcGeminiAccount(), "")
			return err
		}},
		{"antigravity gemini collect", PlatformAntigravity, func(c *gin.Context) error {
			svc := &AntigravityGatewayService{}
			_, err := svc.handleGeminiStreamToNonStreaming(c, rmcStreamResponse(rmcGeminiStream("", rmcGeminiOther, rmcGeminiOther, true)), time.Now())
			return err
		}},
		{"antigravity claude collect", PlatformAntigravity, func(c *gin.Context) error {
			svc := &AntigravityGatewayService{}
			_, err := svc.handleClaudeStreamToNonStreaming(c, rmcStreamResponse(rmcGeminiStream("", rmcGeminiOther, rmcGeminiOther, true)), time.Now(), "claude-test-opus")
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := installResponseModelCheckProvider(t, blockGeminiConfig())
			c, rec := newGeminiResponseModelCheckContext(t, tc.platform)
			requireResponseModelCheckFailover(t, env, tc.call(c))
			require.Empty(t, rec.Body.String())
		})
	}
}

func TestGeminiNonStreamResponseModelCheckObserveOnlyWrites(t *testing.T) {
	env := installResponseModelCheckProvider(t, observeGeminiConfig())
	c, rec := newGeminiResponseModelCheckContext(t, PlatformGemini)
	svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
	_, err := svc.handleNativeNonStreamingResponse(c, rmcJSONResponse(rmcGeminiChunk(rmcGeminiOther, "hi", true)), false, rmcGeminiAccount(), "", nil)
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), rmcGeminiOther)
	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageObserve, logs[0].ResponseModelCheck.Stage)
}

func TestIsGeminiInteractionsKeepaliveLine(t *testing.T) {
	for _, line := range []string{"\n", "\r\n", ": ping\n", "data:\n", "data:   \n"} {
		require.True(t, isGeminiInteractionsKeepaliveLine(line), line)
	}
	for _, line := range []string{"event: interaction.created\n", `data: {"x":1}` + "\n"} {
		require.False(t, isGeminiInteractionsKeepaliveLine(line), line)
	}
}
