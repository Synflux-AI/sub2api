//go:build unit

package handler

// #420 回归：
//   - 同号重试（上游瞬时 OAuth 429 后原地再试）重新抢槽时，账号并发与等待队列
//     已满不再直接给客户端写 429 gateway_queue_full 并终止，而是换号；
//   - 同一请求同一账号第 2 次瞬时 OAuth 429 交给错误处理规则（规则端到端）。

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

const (
	retrySlotBusyTransient429Body = `{"error":{"code":"route_rate_limit_exceeded","message":"Rate limit exceeded"}}`
	retrySlotBusySuccessBody      = `{"id":"resp_retry_slot_busy","object":"response","model":"gpt-5.1","status":"completed",` +
		`"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],` +
		`"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
)

func retrySlotBusy429() *http.Response {
	return &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewBufferString(retrySlotBusyTransient429Body)),
	}
}

// retrySlotBusySSE200：Chat Completions 走 OAuth 时上游按 SSE 返回 Responses 事件流。
func retrySlotBusySSE200() *http.Response {
	body := `data: {"type":"response.completed","response":{"id":"resp_retry_slot_busy","object":"response","status":"completed","model":"gpt-5.1",` +
		`"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],` +
		`"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n"
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(bytes.NewBufferString(body)),
	}
}

func retrySlotBusy200() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewBufferString(retrySlotBusySuccessBody)),
	}
}

// retrySlotBusyConcurrencyCache 让 busyAccountID 只有第 1 次抢槽成功，之后抢槽
// 与等待计数都失败；其余账号恒可抢到。用于复刻「同号重试时该号已被别的请求占满」。
type retrySlotBusyConcurrencyCache struct {
	fakeConcurrencyCache
	busyAccountID int64
	mu            sync.Mutex
	acquireCalls  map[int64]int
}

func (c *retrySlotBusyConcurrencyCache) AcquireAccountSlot(_ context.Context, accountID int64, _ int, _ string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.acquireCalls == nil {
		c.acquireCalls = map[int64]int{}
	}
	c.acquireCalls[accountID]++
	if accountID == c.busyAccountID && c.acquireCalls[accountID] > 1 {
		return false, nil
	}
	return true, nil
}

func (c *retrySlotBusyConcurrencyCache) IncrementAccountWaitCount(_ context.Context, accountID int64, _ int) (bool, error) {
	return accountID != c.busyAccountID, nil
}

// alwaysBusyConcurrencyCache：抢槽恒失败，等待计数由 canWait 控制。
type alwaysBusyConcurrencyCache struct {
	fakeConcurrencyCache
	canWait bool
}

func (c *alwaysBusyConcurrencyCache) AcquireAccountSlot(context.Context, int64, int, string) (bool, error) {
	return false, nil
}

func (c *alwaysBusyConcurrencyCache) IncrementAccountWaitCount(context.Context, int64, int) (bool, error) {
	return c.canWait, nil
}

type retrySlotBusyHandlerOptions struct {
	concurrency  int
	cache        service.ConcurrencyCache
	ruleSettings *service.ErrorHandlingRuleSettings
}

// newRetrySlotBusyTestHandler 与 newOpenAIResponsesFailoverTestHandlerWithExtra 同形，
// 但允许给 gatewayService 与 handler 注入同一个并发缓存（调度器与 handler 抢槽共用），
// 并可注入错误处理规则设置。
func newRetrySlotBusyTestHandler(t *testing.T, upstream service.HTTPUpstream, opts retrySlotBusyHandlerOptions) *OpenAIGatewayHandler {
	t.Helper()
	accounts := []service.Account{
		{
			ID: 1, Name: "retry-slot-account-1", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: opts.concurrency, Priority: 0,
			Credentials: map[string]any{"access_token": "token-1"},
		},
		{
			ID: 2, Name: "retry-slot-account-2", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: opts.concurrency, Priority: 1,
			Credentials: map[string]any{"access_token": "token-2"},
		},
	}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	var gwConcurrency *service.ConcurrencyService
	if opts.cache != nil {
		gwConcurrency = service.NewConcurrencyService(opts.cache)
	}
	var settingService *service.SettingService
	if opts.ruleSettings != nil {
		payload, err := json.Marshal(opts.ruleSettings)
		require.NoError(t, err)
		settingService = service.NewSettingService(&contentModerationHandlerSettingRepo{values: map[string]string{
			service.SettingKeyErrorHandlingRules: string(payload),
		}}, cfg)
	}
	gatewayService := service.NewOpenAIGatewayService(
		openAIImagesFailoverAccountRepo{accounts: accounts},
		nil, nil, nil, nil, nil, nil,
		cfg,
		nil,
		gwConcurrency,
		nil, nil, nil,
		upstream,
		nil, nil, nil, nil, nil, nil,
		settingService,
		nil,
	)
	billingService := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingService.Stop)
	handler := NewOpenAIGatewayHandler(
		gatewayService,
		service.NewConcurrencyService(opts.cache),
		billingService,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg),
		nil, nil, nil, nil,
		cfg,
	)
	handler.maxAccountSwitches = 10
	return handler
}

func newRetrySlotBusyContext(t *testing.T, path, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	groupID := int64(4200)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		ID:      99,
		GroupID: &groupID,
		Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI},
		User:    &service.User{ID: 100},
	})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 100, Concurrency: 0})
	return c, rec
}

const (
	retrySlotBusyResponsesBody = `{"model":"gpt-5.1","stream":false,"input":"hi"}`
	retrySlotBusyChatBody      = `{"model":"gpt-5.1","messages":[{"role":"user","content":"hi"}]}`
)

func newSlotUnitHandler(cache service.ConcurrencyCache) *OpenAIGatewayHandler {
	return &OpenAIGatewayHandler{
		gatewayService:    &service.OpenAIGatewayService{},
		concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatClaude, 0),
	}
}

func newSlotUnitSelection() *service.AccountSelectionResult {
	account := &service.Account{
		ID: 7, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
	}
	return &service.AccountSelectionResult{
		Account:  account,
		WaitPlan: &service.AccountWaitPlan{AccountID: account.ID, MaxConcurrency: 1, MaxWaiting: 3, Timeout: time.Second},
	}
}

func TestAcquireOpenAIAccountSlot_RetryPendingQueueFullReturnsBusy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newSlotUnitHandler(&alwaysBusyConcurrencyCache{canWait: false})
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	streamStarted := false

	release, result := h.acquireOpenAIAccountSlot(c, nil, "", newSlotUnitSelection(), false, &streamStarted, zap.NewNop(), nil, true)
	require.Equal(t, openAISlotAcquireBusy, result)
	require.Nil(t, release)
	require.False(t, c.Writer.Written(), "同号重试抢槽失败不得写出任何响应")
	require.Zero(t, rec.Body.Len())
}

func TestAcquireOpenAIAccountSlot_NotPendingQueueFullStillFails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newSlotUnitHandler(&alwaysBusyConcurrencyCache{canWait: false})
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	streamStarted := false

	release, result := h.acquireOpenAIAccountSlot(c, nil, "", newSlotUnitSelection(), false, &streamStarted, zap.NewNop(), nil, false)
	require.Equal(t, openAISlotAcquireFailed, result)
	require.Nil(t, release)
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Contains(t, rec.Body.String(), "gateway_queue_full")
}

func TestAcquireOpenAIAccountSlot_RetryPendingCanceledStillFails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newSlotUnitHandler(&alwaysBusyConcurrencyCache{canWait: true})
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
	streamStarted := false

	release, result := h.acquireOpenAIAccountSlot(c, nil, "", newSlotUnitSelection(), false, &streamStarted, zap.NewNop(), nil, true)
	require.Equal(t, openAISlotAcquireFailed, result, "客户端已取消时不能当作 busy 去换号")
	require.Nil(t, release)
}

func TestOpenAIGatewayHandlerResponses_SameAccountRetrySlotBusySwitchesAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := newAstraProCapturedUpstream(retrySlotBusy429(), retrySlotBusy200())
	h := newRetrySlotBusyTestHandler(t, upstream, retrySlotBusyHandlerOptions{
		concurrency: 1,
		cache:       &retrySlotBusyConcurrencyCache{busyAccountID: 1},
	})
	c, rec := newRetrySlotBusyContext(t, "/v1/responses", retrySlotBusyResponsesBody)

	h.Responses(c)

	_, accountIDs, _ := upstream.snapshot()
	require.Equal(t, []int64{1, 2}, accountIDs)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "gateway_queue_full")
}

func TestOpenAIGatewayHandlerChatCompletions_SameAccountRetrySlotBusySwitchesAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := newAstraProCapturedUpstream(retrySlotBusy429(), retrySlotBusySSE200())
	h := newRetrySlotBusyTestHandler(t, upstream, retrySlotBusyHandlerOptions{
		concurrency: 1,
		cache:       &retrySlotBusyConcurrencyCache{busyAccountID: 1},
	})
	c, rec := newRetrySlotBusyContext(t, "/v1/chat/completions", retrySlotBusyChatBody)

	h.ChatCompletions(c)

	_, accountIDs, _ := upstream.snapshot()
	require.Equal(t, []int64{1, 2}, accountIDs)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "gateway_queue_full")
}

func TestOpenAIGatewayHandlerResponses_OAuth429SecondHitRuleFailsOver(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := newAstraProCapturedUpstream(retrySlotBusy429(), retrySlotBusy429(), retrySlotBusy200())
	h := newRetrySlotBusyTestHandler(t, upstream, retrySlotBusyHandlerOptions{
		ruleSettings: &service.ErrorHandlingRuleSettings{
			Enabled: true, DefaultRetryCount: 1,
			Rules: []service.ErrorHandlingRule{{
				ID: "oauth-429", StatusCodes: []int{http.StatusTooManyRequests},
				Action: service.ErrorHandlingActionFailover, Platforms: []string{service.PlatformOpenAI},
			}},
		},
	})
	c, rec := newRetrySlotBusyContext(t, "/v1/responses", retrySlotBusyResponsesBody)

	h.Responses(c)

	_, accountIDs, _ := upstream.snapshot()
	require.Equal(t, []int64{1, 1, 2}, accountIDs)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func TestOpenAIGatewayHandlerResponses_OAuth429NoRuleUnchanged(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := newAstraProCapturedUpstream(
		retrySlotBusy429(), retrySlotBusy429(), retrySlotBusy429(), retrySlotBusy429(), retrySlotBusy200(),
	)
	h := newRetrySlotBusyTestHandler(t, upstream, retrySlotBusyHandlerOptions{})
	c, rec := newRetrySlotBusyContext(t, "/v1/responses", retrySlotBusyResponsesBody)

	h.Responses(c)

	_, accountIDs, _ := upstream.snapshot()
	// 钉死 origin/release 上实测的序列：无规则时账号 1 连续打 4 次（首发 + 3 次同号重试）后换号。
	require.Equal(t, []int64{1, 1, 1, 1, 2}, accountIDs)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}
