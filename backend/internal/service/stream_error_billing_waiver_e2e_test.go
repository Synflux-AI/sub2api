//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/responseoutcome"
)

// 端到端覆盖 #409 免收：真实流处理器 → 结束原因观测快照 → RecordUsage 计费。
// 用带 `event:` 行的 SSE 与非 Claude Code UA，确保非透传快路径（不解析 JSON 的
// content_block_* / message_stop）也被观测到，正常完成的请求不会被误判为免收。

const waiverE2ENonClaudeCodeUA = "python-httpx/0.27.0"

type waiverE2EEvent struct{ name, data string }

func waiverE2ESSE(events ...waiverE2EEvent) string {
	var b strings.Builder
	for _, ev := range events {
		if ev.name != "" {
			b.WriteString("event: " + ev.name + "\n")
		}
		b.WriteString("data: " + ev.data + "\n\n")
	}
	return b.String()
}

var (
	waiverE2EStart        = waiverE2EEvent{"message_start", waiverMessageStart}
	waiverE2ETextStart    = waiverE2EEvent{"content_block_start", waiverTextStart}
	waiverE2ETextDelta    = waiverE2EEvent{"content_block_delta", waiverTextDelta}
	waiverE2EBlockStop    = waiverE2EEvent{"content_block_stop", `{"type":"content_block_stop","index":0}`}
	waiverE2EMessageDelta = waiverE2EEvent{"message_delta", waiverMessageDelta}
	waiverE2EMessageStop  = waiverE2EEvent{"message_stop", waiverMessageStop}
	waiverE2EPing         = waiverE2EEvent{"ping", `{"type":"ping"}`}
	waiverE2EError        = waiverE2EEvent{"error", waiverAPIError}
	// 不带 stop_reason 的 message_delta：只有 usage，上游并未宣告正常结束。
	waiverE2EUsageOnlyDelta = waiverE2EEvent{"message_delta", `{"type":"message_delta","delta":{},"usage":{"output_tokens":0}}`}
	waiverE2EDone           = waiverE2EEvent{"", "[DONE]"}
)

func newWaiverE2EContext(t *testing.T, userAgent string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header.Set("User-Agent", userAgent)
	return c, rec
}

func newWaiverE2EStreamService() *GatewayService {
	return &GatewayService{
		cfg:              &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}},
		rateLimitService: &RateLimitService{},
	}
}

func waiverE2EResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// runNonPassthroughStream 跑非透传 handleStreamingResponse，返回观测快照与流错误。
func runNonPassthroughStream(t *testing.T, userAgent, body string) (*responseoutcome.Outcome, *streamingResult, error) {
	t.Helper()
	c, _ := newWaiverE2EContext(t, userAgent)
	svc := newWaiverE2EStreamService()
	result, err := svc.handleStreamingResponse(context.Background(), waiverE2EResponse(body), c, &Account{ID: 1}, time.Now(), "claude-sonnet-4", "claude-sonnet-4", false)
	return ResponseOutcomeFromContext(c), result, err
}

// runPassthroughStream 跑 API Key 透传 handleStreamingResponseAnthropicAPIKeyPassthrough。
func runPassthroughStream(t *testing.T, body string) (*responseoutcome.Outcome, error) {
	t.Helper()
	c, _ := newWaiverE2EContext(t, waiverE2ENonClaudeCodeUA)
	svc := newWaiverE2EStreamService()
	_, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), waiverE2EResponse(body), c, &Account{ID: 1}, time.Now(), "claude-sonnet-4")
	return ResponseOutcomeFromContext(c), err
}

// recordStreamUsage 把观测快照交给真实 RecordUsage，返回落库行与扣余额次数。
func recordStreamUsage(t *testing.T, requestID string, outcome *responseoutcome.Outcome, incomplete bool) (*UsageLog, int) {
	t.Helper()
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	userRepo := &openAIRecordUsageUserRepoStub{}
	subRepo := &openAIRecordUsageSubRepoStub{}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, subRepo)
	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID:        requestID,
			Usage:            ClaudeUsage{InputTokens: 120000, OutputTokens: 5},
			Model:            "claude-sonnet-4",
			Stream:           true,
			StreamIncomplete: incomplete,
			Duration:         3 * time.Second,
			ResponseOutcome:  outcome,
		},
		APIKey:  &APIKey{ID: 521},
		User:    &User{ID: 621},
		Account: &Account{ID: 721},
	})
	require.NoError(t, err)
	require.Equal(t, 1, usageRepo.calls)
	require.NotNil(t, usageRepo.lastLog)
	return usageRepo.lastLog, userRepo.deductCalls
}

func requireBilled(t *testing.T, log *UsageLog, deductCalls int) {
	t.Helper()
	require.Equal(t, 1, deductCalls, "正常交付的请求必须扣费")
	require.Positive(t, log.ActualCost)
	require.Nil(t, log.BillingWaivedReason)
}

func requireWaived(t *testing.T, log *UsageLog, deductCalls int) {
	t.Helper()
	require.Equal(t, 0, deductCalls, "交付内容前报错的请求不能扣费")
	require.Zero(t, log.ActualCost)
	require.Positive(t, log.TotalCost, "标准价照常落库")
	require.NotNil(t, log.BillingWaivedReason)
	require.Equal(t, BillingWaivedReasonStreamErrorBeforeContent, *log.BillingWaivedReason)
}

func TestStreamErrorBillingWaiverE2E_NonPassthroughNormalCompletionIsBilled(t *testing.T) {
	body := waiverE2ESSE(waiverE2EStart, waiverE2ETextStart, waiverE2EPing, waiverE2ETextDelta, waiverE2EBlockStop, waiverE2EMessageDelta, waiverE2EMessageStop)
	for _, ua := range []string{waiverE2ENonClaudeCodeUA, "claude-cli/2.1.0 (external, cli)"} {
		t.Run(ua, func(t *testing.T) {
			outcome, _, err := runNonPassthroughStream(t, ua, body)
			require.NoError(t, err)
			require.NotNil(t, outcome)
			require.True(t, outcome.ContentBlock, "快路径上的 content_block_* 必须被观测")
			require.True(t, outcome.Terminal, "快路径上的 message_stop 必须被观测")
			require.True(t, outcome.HasOutput)
			require.Equal(t, responseoutcome.ReasonStop, outcome.FinishReason())

			log, deducts := recordStreamUsage(t, "e2e_nonpt_ok", outcome, false)
			requireBilled(t, log, deducts)
		})
	}
}

func TestStreamErrorBillingWaiverE2E_NonPassthroughErrorBeforeContentIsWaived(t *testing.T) {
	body := waiverE2ESSE(waiverE2EStart, waiverE2EPing, waiverE2EError)
	outcome, _, err := runNonPassthroughStream(t, waiverE2ENonClaudeCodeUA, body)
	require.Error(t, err)
	require.NotNil(t, outcome)
	require.Equal(t, "api_error", outcome.ErrorType, "event:error 提前返回前也必须被观测")
	require.False(t, outcome.ContentBlock)

	log, deducts := recordStreamUsage(t, "e2e_nonpt_err", outcome, true)
	requireWaived(t, log, deducts)
	require.NotNil(t, log.ResponseOutcome)
	require.Equal(t, "api_error", log.ResponseOutcome.ErrorType)
}

func TestStreamErrorBillingWaiverE2E_NonPassthroughErrorAfterContentIsBilled(t *testing.T) {
	body := waiverE2ESSE(waiverE2EStart, waiverE2ETextStart, waiverE2ETextDelta, waiverE2EError)
	outcome, _, err := runNonPassthroughStream(t, waiverE2ENonClaudeCodeUA, body)
	require.Error(t, err)
	require.True(t, outcome.ContentBlock)

	log, deducts := recordStreamUsage(t, "e2e_nonpt_err_after", outcome, true)
	requireBilled(t, log, deducts)
}

func TestStreamErrorBillingWaiverE2E_NonPassthroughCutBeforeContentIsWaived(t *testing.T) {
	body := waiverE2ESSE(waiverE2EStart, waiverE2EPing)
	outcome, result, err := runNonPassthroughStream(t, waiverE2ENonClaudeCodeUA, body)
	require.Error(t, err)
	require.Contains(t, err.Error(), "missing terminal event")
	require.NotNil(t, result)
	require.False(t, outcome.Terminal)
	require.Empty(t, outcome.StopReason)

	log, deducts := recordStreamUsage(t, "e2e_nonpt_cut", outcome, true)
	requireWaived(t, log, deducts)
}

func TestStreamErrorBillingWaiverE2E_StopReasonWithoutMessageStopIsBilled(t *testing.T) {
	// 中转只省略了 message_stop：上游已在 message_delta 宣告 end_turn，不算报错。
	body := waiverE2ESSE(waiverE2EStart, waiverE2EMessageDelta)
	outcome, _, _ := runNonPassthroughStream(t, waiverE2ENonClaudeCodeUA, body)
	require.False(t, outcome.Terminal)
	require.Equal(t, "end_turn", outcome.StopReason)

	log, deducts := recordStreamUsage(t, "e2e_nonpt_no_stop", outcome, true)
	requireBilled(t, log, deducts)
}

func TestStreamErrorBillingWaiverE2E_UsageOnlyDeltaWithoutTerminalIsWaived(t *testing.T) {
	body := waiverE2ESSE(waiverE2EStart, waiverE2EUsageOnlyDelta)
	outcome, _, err := runNonPassthroughStream(t, waiverE2ENonClaudeCodeUA, body)
	require.Error(t, err)
	require.Empty(t, outcome.StopReason)

	log, deducts := recordStreamUsage(t, "e2e_nonpt_usage_only", outcome, true)
	requireWaived(t, log, deducts)
}

func TestStreamErrorBillingWaiverE2E_PassthroughNormalCompletionIsBilled(t *testing.T) {
	body := waiverE2ESSE(waiverE2EStart, waiverE2ETextStart, waiverE2ETextDelta, waiverE2EBlockStop, waiverE2EMessageDelta, waiverE2EMessageStop)
	outcome, err := runPassthroughStream(t, body)
	require.NoError(t, err)
	require.True(t, outcome.ContentBlock)
	require.True(t, outcome.Terminal)

	log, deducts := recordStreamUsage(t, "e2e_pt_ok", outcome, false)
	requireBilled(t, log, deducts)
}

func TestStreamErrorBillingWaiverE2E_PassthroughErrorBeforeContentIsWaived(t *testing.T) {
	body := waiverE2ESSE(waiverE2EStart, waiverE2EError)
	outcome, _ := runPassthroughStream(t, body)
	require.Equal(t, "api_error", outcome.ErrorType)
	require.False(t, outcome.ContentBlock)

	log, deducts := recordStreamUsage(t, "e2e_pt_err", outcome, true)
	requireWaived(t, log, deducts)
}

func TestStreamErrorBillingWaiverE2E_NonPassthroughDoneSentinelIsBilled(t *testing.T) {
	// 中转以 [DONE] 收尾、没有 message_stop 也没有 stop_reason：网关按正常结束返回，
	// 观测必须与之同口径，不能把它当成「交付内容前报错」免收。
	body := waiverE2ESSE(waiverE2EStart, waiverE2EUsageOnlyDelta, waiverE2EDone)
	outcome, _, err := runNonPassthroughStream(t, waiverE2ENonClaudeCodeUA, body)
	require.NoError(t, err)
	require.True(t, outcome.Terminal)

	log, deducts := recordStreamUsage(t, "e2e_nonpt_done", outcome, false)
	requireBilled(t, log, deducts)
}

func TestStreamErrorBillingWaiverE2E_PassthroughDoneSentinelIsBilled(t *testing.T) {
	body := waiverE2ESSE(waiverE2EStart, waiverE2EUsageOnlyDelta, waiverE2EDone)
	outcome, err := runPassthroughStream(t, body)
	require.NoError(t, err)
	require.True(t, outcome.Terminal)

	log, deducts := recordStreamUsage(t, "e2e_pt_done", outcome, false)
	requireBilled(t, log, deducts)
}
