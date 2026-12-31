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
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// ── OpenAI 网关 HTTP 路径的后置校验 ──

func rmcOpenAITestService() *OpenAIGatewayService {
	return &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
}

func rmcOpenAITestAccount(platform string) *Account {
	return &Account{ID: 501, Name: "rmc-test", Platform: platform, Type: AccountTypeAPIKey, Concurrency: 1}
}

func rmcSSEResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func rmcJSONResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func rmcResponsesStream(model string) string {
	return "event: response.created\n" +
		`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_rmc","object":"response","model":"` + model + `","status":"in_progress","output":[]}}` + "\n\n" +
		"event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_rmc","output_index":0,"content_index":0,"delta":"hello there"}` + "\n\n" +
		"event: response.completed\n" +
		`data: {"type":"response.completed","sequence_number":2,"response":{"id":"resp_rmc","object":"response","model":"` + model + `","status":"completed","output":[{"type":"message","id":"msg_rmc","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hello there"}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}` + "\n\n"
}

func rmcChatStream(model string) string {
	return `data: {"id":"chatcmpl-rmc","object":"chat.completion.chunk","created":1,"model":"` + model + `","choices":[{"index":0,"delta":{"role":"assistant","content":"hello there, this is a reply"},"finish_reason":null}]}` + "\n\n" +
		`data: {"id":"chatcmpl-rmc","object":"chat.completion.chunk","created":1,"model":"` + model + `","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		`data: {"id":"chatcmpl-rmc","object":"chat.completion.chunk","created":1,"model":"` + model + `","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":6,"total_tokens":9}}` + "\n\n" +
		"data: [DONE]\n\n"
}

func rmcAnthropicDataOnlyStream(model string) string {
	lines := strings.Split(anthropicTestStream(model), "\n")
	kept := lines[:0]
	for _, line := range lines {
		if !strings.HasPrefix(line, "event: ") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

type rmcOpenAIStreamPath struct {
	name        string
	platform    string
	clientModel string
	body        func(model string) string
	run         func(c *gin.Context, body string) (resultNil bool, err error)
	abortMarker string
	// failoverKeepsResult：流处理函数在换号错误旁带出 result，由外层 Forward 丢弃
	// （原生 Responses 的 streamEarlyErr 惯例）。
	failoverKeepsResult bool
}

func rmcOpenAIStreamPaths() []rmcOpenAIStreamPath {
	svc := rmcOpenAITestService()
	return []rmcOpenAIStreamPath{
		{
			name: "responses native", platform: PlatformOpenAI, clientModel: "gpt-test", body: rmcResponsesStream, abortMarker: "response.failed", failoverKeepsResult: true,
			run: func(c *gin.Context, body string) (bool, error) {
				r, err := svc.handleStreamingResponse(context.Background(), rmcSSEResponse(body), c, rmcOpenAITestAccount(PlatformOpenAI), time.Now(), "gpt-test", "gpt-test")
				return r == nil, err
			},
		},
		{
			name: "responses passthrough", platform: PlatformOpenAI, clientModel: "gpt-test", body: rmcResponsesStream, abortMarker: "response.failed",
			run: func(c *gin.Context, body string) (bool, error) {
				r, err := svc.handleStreamingResponsePassthrough(context.Background(), rmcSSEResponse(body), c, rmcOpenAITestAccount(PlatformOpenAI), time.Now(), "gpt-test", "gpt-test")
				return r == nil, err
			},
		},
		{
			name: "raw chat completions", platform: PlatformOpenAI, clientModel: "gpt-test", body: rmcChatStream, abortMarker: `"error"`,
			run: func(c *gin.Context, body string) (bool, error) {
				r, err := svc.streamRawChatCompletions(c, rmcSSEResponse(body), rmcOpenAITestAccount(PlatformOpenAI), "gpt-test", "gpt-test", "gpt-test", nil, nil, time.Now(), 10)
				return r == nil, err
			},
		},
		{
			name: "responses to chat completions", platform: PlatformOpenAI, clientModel: "gpt-test", body: rmcResponsesStream, abortMarker: `"error"`,
			run: func(c *gin.Context, body string) (bool, error) {
				r, err := svc.handleChatStreamingResponse(rmcSSEResponse(body), c, rmcOpenAITestAccount(PlatformOpenAI), "gpt-test", "gpt-test", "gpt-test", time.Now(), 10)
				return r == nil, err
			},
		},
		{
			name: "responses to anthropic", platform: PlatformOpenAI, clientModel: "gpt-test", body: rmcResponsesStream, abortMarker: "event: error",
			run: func(c *gin.Context, body string) (bool, error) {
				r, err := svc.handleAnthropicStreamingResponse(rmcSSEResponse(body), c, rmcOpenAITestAccount(PlatformOpenAI), "gpt-test", "gpt-test", "gpt-test", time.Now())
				return r == nil, err
			},
		},
		{
			name: "chat fallback to responses", platform: PlatformOpenAI, clientModel: "gpt-test", body: rmcChatStream, abortMarker: "response.failed",
			run: func(c *gin.Context, body string) (bool, error) {
				r, err := svc.streamChatCompletionsAsResponses(c, rmcSSEResponse(body), rmcOpenAITestAccount(PlatformOpenAI), "gpt-test", nil, nil, false, nil, "gpt-test", "gpt-test", nil, nil, time.Now())
				return r == nil, err
			},
		},
		{
			name: "chat fallback to anthropic", platform: PlatformOpenAI, clientModel: "gpt-test", body: rmcChatStream, abortMarker: "event: error",
			run: func(c *gin.Context, body string) (bool, error) {
				r, err := svc.streamChatCompletionsAsAnthropic(c, rmcSSEResponse(body), rmcOpenAITestAccount(PlatformOpenAI), "gpt-test", "gpt-test", "gpt-test", nil, nil, time.Now())
				return r == nil, err
			},
		},
		{
			// 数据行先于 event: 行之外无其它字节，仍可换号；带 event: 行的情况见下方专门用例。
			name: "cn native anthropic (data only)", platform: PlatformOpenAI, clientModel: "claude-test-opus", body: rmcAnthropicDataOnlyStream, abortMarker: "event: error",
			run: func(c *gin.Context, body string) (bool, error) {
				r, err := svc.handleNativeAnthropicStreamingResponse(context.Background(), rmcSSEResponse(body), c, rmcOpenAITestAccount(PlatformOpenAI), "claude-test-opus", "claude-test-opus", "claude-test-opus", nil, time.Now())
				return r == nil, err
			},
		},
	}
}

func rmcSwappedModel(clientModel string) string {
	if strings.HasPrefix(clientModel, "claude") {
		return "claude-test-haiku"
	}
	return "gpt-test-mini"
}

func TestOpenAIStreamResponseModelMismatchFailsOverBeforeOutput(t *testing.T) {
	for _, path := range rmcOpenAIStreamPaths() {
		t.Run(path.name, func(t *testing.T) {
			env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
			c, rec := newResponseModelCheckGinContext(t, path.clientModel, 501)
			SetOpsUpstreamModel(c, path.clientModel)
			beginUpstreamResponseModelObservation(c)

			resultNil, err := path.run(c, path.body(rmcSwappedModel(path.clientModel)))
			var failoverErr *UpstreamFailoverError
			require.True(t, errors.As(err, &failoverErr), "err=%v", err)
			require.True(t, failoverErr.IsResponseModelCheckFailure())
			require.True(t, failoverErr.SafeToFailoverAfterWrite)
			require.False(t, failoverErr.ShouldReportAccountScheduleFailure())
			require.True(t, resultNil || path.failoverKeepsResult, "failover errors never carry a billable result")
			require.Empty(t, rec.Body.String(), "nothing may reach the client before failover")
			require.Equal(t, -1, OpenAICompactKeepaliveAdjustedWrittenSize(c))
			require.False(t, IsResponseCommitted(c))

			logs := env.waitLogs(t, 1)
			require.Equal(t, ResponseModelCheckStagePreOutputFailover, logs[0].ResponseModelCheck.Stage)
			require.Equal(t, rmcSwappedModel(path.clientModel), logs[0].ResponseModelCheck.ResponseModel)
		})
	}
}

func TestOpenAIStreamResponseModelMismatchObserveOnlyKeepsStreaming(t *testing.T) {
	for _, path := range rmcOpenAIStreamPaths() {
		t.Run(path.name, func(t *testing.T) {
			env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeObserve, true, false))
			c, rec := newResponseModelCheckGinContext(t, path.clientModel, 501)
			SetOpsUpstreamModel(c, path.clientModel)
			beginUpstreamResponseModelObservation(c)

			resultNil, err := path.run(c, path.body(rmcSwappedModel(path.clientModel)))
			require.NoError(t, err)
			require.False(t, resultNil)
			require.NotEmpty(t, rec.Body.String())
			require.NotContains(t, rec.Body.String(), defaultResponseModelCheckBlockMessage)

			logs := env.waitLogs(t, 1)
			require.Equal(t, ResponseModelCheckStageObserve, logs[0].ResponseModelCheck.Stage)
		})
	}
}

func TestOpenAIStreamResponseModelMatchIsUntouched(t *testing.T) {
	for _, path := range rmcOpenAIStreamPaths() {
		t.Run(path.name, func(t *testing.T) {
			env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
			c, rec := newResponseModelCheckGinContext(t, path.clientModel, 501)
			SetOpsUpstreamModel(c, path.clientModel)
			beginUpstreamResponseModelObservation(c)

			resultNil, err := path.run(c, path.body(path.clientModel))
			require.NoError(t, err)
			require.False(t, resultNil)
			require.NotEmpty(t, rec.Body.String())
			time.Sleep(50 * time.Millisecond)
			env.repo.mu.Lock()
			defer env.repo.mu.Unlock()
			require.Empty(t, env.repo.logs)
		})
	}
}

func TestOpenAIStreamResponseModelMismatchAbortsAfterOutput(t *testing.T) {
	for _, path := range rmcOpenAIStreamPaths() {
		t.Run(path.name, func(t *testing.T) {
			env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
			c, rec := newResponseModelCheckGinContext(t, path.clientModel, 501)
			SetOpsUpstreamModel(c, path.clientModel)
			beginUpstreamResponseModelObservation(c)
			// 模拟此前已向客户端交付过语义内容（例如模型在流中途才首次声明）。
			c.Header("Content-Type", "text/event-stream")
			_, _ = c.Writer.WriteString("data: {}\n\n")

			_, err := path.run(c, path.body(rmcSwappedModel(path.clientModel)))
			require.True(t, IsResponseModelCheckAborted(err), "err=%v", err)
			require.True(t, IsResponseCommitted(c), "handler must not append another error frame")
			require.Contains(t, rec.Body.String(), path.abortMarker)
			require.Contains(t, rec.Body.String(), defaultResponseModelCheckBlockMessage)
			require.NotContains(t, rec.Body.String(), "[DONE]")
			require.NotContains(t, rec.Body.String(), "message_stop")
			require.NotContains(t, rec.Body.String(), "response.completed")

			outcome := ResponseOutcomeFromContext(c)
			require.NotNil(t, outcome)
			require.True(t, outcome.ResponseModelCheckAborted)

			logs := env.waitLogs(t, 1)
			require.Equal(t, ResponseModelCheckStageMidStreamAbort, logs[0].ResponseModelCheck.Stage)
		})
	}
}

// 流中途才出现不一致（首个声明一致、终止事件改口）：已交付内容，只能中断。
func TestOpenAIResponsesStreamTerminalModelMismatchAborts(t *testing.T) {
	installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "gpt-test", 501)
	SetOpsUpstreamModel(c, "gpt-test")
	body := rmcResponsesStream("gpt-test")
	body = body[:strings.LastIndex(body, `"model":"gpt-test"`)] + `"model":"gpt-test-mini"` + body[strings.LastIndex(body, `"model":"gpt-test"`)+len(`"model":"gpt-test"`):]

	svc := rmcOpenAITestService()
	_, err := svc.handleStreamingResponsePassthrough(context.Background(), rmcSSEResponse(body), c, rmcOpenAITestAccount(PlatformOpenAI), time.Now(), "gpt-test", "gpt-test")
	require.True(t, IsResponseModelCheckAborted(err), "err=%v", err)
	require.Contains(t, rec.Body.String(), "hello there")
	require.Contains(t, rec.Body.String(), "event: response.failed")
	require.Contains(t, rec.Body.String(), "response_model_mismatch")
	require.True(t, ResponseOutcomeFromContext(c).ResponseModelCheckAborted)
}

// CN 原生 Anthropic 逐行中继：message_start 的 event: 行在其 data 被观测前已写出，只能中断，
// 部分用量随错误带出。
func TestOpenAINativeAnthropicStreamMismatchAbortsWhenEventLineWritten(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)
	SetOpsUpstreamModel(c, "claude-test-opus")

	svc := rmcOpenAITestService()
	result, err := svc.handleNativeAnthropicStreamingResponse(context.Background(), rmcSSEResponse(anthropicTestStream("claude-test-haiku")), c, rmcOpenAITestAccount(PlatformOpenAI), "claude-test-opus", "claude-test-opus", "claude-test-opus", nil, time.Now())
	require.True(t, IsResponseModelCheckAborted(err), "err=%v", err)
	require.NotNil(t, result, "partial usage is kept")
	require.Equal(t, 9, result.Usage.InputTokens)
	require.Contains(t, rec.Body.String(), "event: error")
	require.NotContains(t, rec.Body.String(), "claude-test-haiku")
	require.NotContains(t, rec.Body.String(), "message_stop")
	require.True(t, ResponseOutcomeFromContext(c).ResponseModelCheckAborted)
	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageMidStreamAbort, logs[0].ResponseModelCheck.Stage)
}

func TestOpenAINonStreamResponseModelMismatchFailsOver(t *testing.T) {
	svc := rmcOpenAITestService()
	account := rmcOpenAITestAccount(PlatformOpenAI)
	responsesJSON := `{"id":"resp_rmc","object":"response","model":"gpt-test-mini","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}`
	chatJSON := `{"id":"chatcmpl-rmc","object":"chat.completion","created":1,"model":"gpt-test-mini","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`
	anthropicJSON := `{"id":"msg_test","type":"message","role":"assistant","model":"claude-test-haiku","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":3,"output_tokens":1}}`
	cases := []struct {
		name        string
		clientModel string
		run         func(c *gin.Context) (bool, error)
	}{
		{"responses json", "gpt-test", func(c *gin.Context) (bool, error) {
			r, err := svc.handleNonStreamingResponse(context.Background(), rmcJSONResponse(responsesJSON), c, account, "gpt-test", "gpt-test")
			return r == nil, err
		}},
		{"responses sse to json", "gpt-test", func(c *gin.Context) (bool, error) {
			r, err := svc.handleNonStreamingResponse(context.Background(), rmcSSEResponse(rmcResponsesStream("gpt-test-mini")), c, account, "gpt-test", "gpt-test")
			return r == nil, err
		}},
		{"passthrough json", "gpt-test", func(c *gin.Context) (bool, error) {
			r, err := svc.handleNonStreamingResponsePassthrough(context.Background(), rmcJSONResponse(responsesJSON), c, account, "gpt-test", "gpt-test")
			return r == nil, err
		}},
		{"raw chat completions", "gpt-test", func(c *gin.Context) (bool, error) {
			r, err := svc.bufferRawChatCompletions(c, rmcJSONResponse(chatJSON), account, "gpt-test", "gpt-test", "gpt-test", nil, nil, time.Now())
			return r == nil, err
		}},
		{"responses buffered to chat completions", "gpt-test", func(c *gin.Context) (bool, error) {
			r, err := svc.handleChatBufferedStreamingResponse(rmcSSEResponse(rmcResponsesStream("gpt-test-mini")), c, account, "gpt-test", "gpt-test", "gpt-test", time.Now())
			return r == nil, err
		}},
		{"responses buffered to anthropic", "gpt-test", func(c *gin.Context) (bool, error) {
			r, err := svc.handleAnthropicBufferedStreamingResponse(rmcSSEResponse(rmcResponsesStream("gpt-test-mini")), c, account, "gpt-test", "gpt-test", "gpt-test", time.Now())
			return r == nil, err
		}},
		{"chat fallback json to responses", "gpt-test", func(c *gin.Context) (bool, error) {
			r, err := svc.bufferChatCompletionsAsResponses(c, rmcJSONResponse(chatJSON), account, "gpt-test", nil, nil, false, nil, "gpt-test", "gpt-test", nil, nil, time.Now())
			return r == nil, err
		}},
		{"chat fallback json to anthropic", "gpt-test", func(c *gin.Context) (bool, error) {
			r, err := svc.bufferChatCompletionsAsAnthropic(c, rmcJSONResponse(chatJSON), account, "gpt-test", "gpt-test", "gpt-test", nil, nil, time.Now())
			return r == nil, err
		}},
		{"cn native anthropic json", "claude-test-opus", func(c *gin.Context) (bool, error) {
			r, err := svc.handleNativeAnthropicBufferedResponse(context.Background(), rmcJSONResponse(anthropicJSON), c, account, "claude-test-opus", "claude-test-opus", "claude-test-opus", nil, time.Now())
			return r == nil, err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
			c, rec := newResponseModelCheckGinContext(t, tc.clientModel, 501)
			SetOpsUpstreamModel(c, tc.clientModel)
			beginUpstreamResponseModelObservation(c)

			resultNil, err := tc.run(c)
			var failoverErr *UpstreamFailoverError
			require.True(t, errors.As(err, &failoverErr), "err=%v", err)
			require.True(t, failoverErr.IsResponseModelCheckFailure())
			require.True(t, resultNil)
			require.Empty(t, rec.Body.String())
		})
	}
}
