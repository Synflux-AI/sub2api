//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/pkg/responseoutcome"
)

// observeAnthropicStream 把一串 Anthropic SSE data 喂给结束原因观测器，返回快照。
func observeAnthropicStream(events ...string) *responseoutcome.Outcome {
	obs := responseoutcome.NewObserver(responseoutcome.ProtocolAnthropicMessages)
	for _, ev := range events {
		obs.ObserveAnthropicPayload([]byte(ev))
	}
	return obs.Snapshot()
}

const (
	waiverMessageStart = `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4","content":[],"usage":{"input_tokens":120000,"output_tokens":1}}}`
	waiverAPIError     = `{"type":"error","error":{"type":"api_error","message":"Stream error: ECONNRESET"}}`
	waiverThinkStart   = `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`
	waiverTextStart    = `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`
	waiverTextDelta    = `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`
	waiverMessageDelta = `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`
	waiverMessageStop  = `{"type":"message_stop"}`
)

func TestStreamErrorBillingWaivedReason(t *testing.T) {
	disconnected := observeAnthropicStream(waiverMessageStart)
	disconnected.ClientDisconnected = true

	cases := []struct {
		name    string
		stream  bool
		outcome *responseoutcome.Outcome
		want    string
	}{
		{"message_start 后 error 帧", true, observeAnthropicStream(waiverMessageStart, waiverAPIError), BillingWaivedReasonStreamErrorBeforeContent},
		{"message_start 后无终态断流", true, observeAnthropicStream(waiverMessageStart), BillingWaivedReasonStreamErrorBeforeContent},
		{"已交付 thinking 块后报错照常计费", true, observeAnthropicStream(waiverMessageStart, waiverThinkStart, waiverAPIError), ""},
		{"已交付正文后报错照常计费", true, observeAnthropicStream(waiverMessageStart, waiverTextStart, waiverTextDelta, waiverAPIError), ""},
		{"有 stop_reason 但缺 message_stop 照常计费", true, observeAnthropicStream(waiverMessageStart, waiverMessageDelta), ""},
		{"有 stop_reason 但随后报错仍免收", true, observeAnthropicStream(waiverMessageStart, waiverMessageDelta, waiverAPIError), BillingWaivedReasonStreamErrorBeforeContent},
		{"usage-only delta 后 [DONE] 照常计费", true, observeAnthropicStream(waiverMessageStart, `{"type":"message_delta","delta":{},"usage":{"output_tokens":0}}`, "[DONE]"), ""},
		{"[DONE] 之前的 error 帧仍免收", true, observeAnthropicStream(waiverMessageStart, waiverAPIError, "[DONE]"), BillingWaivedReasonStreamErrorBeforeContent},
		{"正常结束照常计费", true, observeAnthropicStream(waiverMessageStart, waiverTextStart, waiverTextDelta, waiverMessageDelta, waiverMessageStop), ""},
		{"客户端先行断开不免收", true, disconnected, ""},
		{"非流式不免收", false, observeAnthropicStream(waiverMessageStart, waiverAPIError), ""},
		{"无观测不免收", true, nil, ""},
		{"非 Anthropic 协议不免收", true, &responseoutcome.Outcome{Protocol: responseoutcome.ProtocolOpenAIResponses, ErrorType: "server_error"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, streamErrorBillingWaivedReason(tc.stream, tc.outcome))
		})
	}
}

func TestWaiveCustomerCostKeepsStandardCost(t *testing.T) {
	orig := &CostBreakdown{InputCost: 1.2, OutputCost: 0.3, TotalCost: 1.5, ActualCost: 1.65, BillingMode: "token"}
	waived := waiveCustomerCost(orig)
	require.Zero(t, waived.ActualCost)
	require.Equal(t, 1.5, waived.TotalCost)
	require.Equal(t, 1.2, waived.InputCost)
	require.Equal(t, 1.65, orig.ActualCost, "不能改写调用方持有的原成本")
	require.Nil(t, waiveCustomerCost(nil))
}

func TestGatewayServiceRecordUsage_StreamErrorBeforeContentIsNotBilled(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	userRepo := &openAIRecordUsageUserRepoStub{}
	subRepo := &openAIRecordUsageSubRepoStub{}
	quotaSvc := &openAIRecordUsageAPIKeyQuotaStub{}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, subRepo)

	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID:        "gateway_stream_error_waived",
			Usage:            ClaudeUsage{InputTokens: 120000, OutputTokens: 1},
			Model:            "claude-sonnet-4",
			Stream:           true,
			StreamIncomplete: true,
			Duration:         30 * time.Second,
			ResponseOutcome:  observeAnthropicStream(waiverMessageStart, waiverAPIError),
		},
		APIKey:        &APIKey{ID: 511, Quota: 100},
		User:          &User{ID: 611},
		Account:       &Account{ID: 711},
		APIKeyService: quotaSvc,
	})

	require.NoError(t, err)
	require.Equal(t, 1, usageRepo.calls)
	require.Equal(t, 0, userRepo.deductCalls, "报错且未交付内容的请求不能扣余额")
	require.Equal(t, 0, quotaSvc.quotaCalls)
	require.Equal(t, 0, quotaSvc.rateLimitCalls)

	log := usageRepo.lastLog
	require.NotNil(t, log)
	require.Equal(t, 120000, log.InputTokens, "token 照常落库供对账")
	require.Positive(t, log.TotalCost, "标准价照常落库供账号成本统计")
	require.Zero(t, log.ActualCost)
	require.NotNil(t, log.BillingWaivedReason)
	require.Equal(t, BillingWaivedReasonStreamErrorBeforeContent, *log.BillingWaivedReason)
	require.NotNil(t, log.FinishReason)
	require.Equal(t, responseoutcome.ReasonFailed, *log.FinishReason)
}

func TestGatewayServiceRecordUsage_StreamErrorAfterContentIsStillBilled(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	userRepo := &openAIRecordUsageUserRepoStub{}
	subRepo := &openAIRecordUsageSubRepoStub{}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, subRepo)

	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID:        "gateway_stream_error_billed",
			Usage:            ClaudeUsage{InputTokens: 120000, OutputTokens: 40},
			Model:            "claude-sonnet-4",
			Stream:           true,
			StreamIncomplete: true,
			Duration:         30 * time.Second,
			ResponseOutcome:  observeAnthropicStream(waiverMessageStart, waiverTextStart, waiverTextDelta, waiverAPIError),
		},
		APIKey:  &APIKey{ID: 512},
		User:    &User{ID: 612},
		Account: &Account{ID: 712},
	})

	require.NoError(t, err)
	require.Equal(t, 1, userRepo.deductCalls)
	require.Positive(t, usageRepo.lastLog.ActualCost)
	require.Nil(t, usageRepo.lastLog.BillingWaivedReason)
}

func TestOpenAIGatewayServiceRecordUsage_AnthropicNativeStreamErrorBeforeContentIsNotBilled(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	userRepo := &openAIRecordUsageUserRepoStub{}
	subRepo := &openAIRecordUsageSubRepoStub{}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, userRepo, subRepo, nil)

	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID:       "resp_anthropic_native_waived",
			Usage:           OpenAIUsage{InputTokens: 120000, OutputTokens: 1},
			Model:           "gpt-5.1",
			Stream:          true,
			Duration:        30 * time.Second,
			ResponseOutcome: observeAnthropicStream(waiverMessageStart, waiverAPIError),
		},
		APIKey:  &APIKey{ID: 1001, Group: &Group{RateMultiplier: 1}},
		User:    &User{ID: 2001},
		Account: &Account{ID: 3001, Type: AccountTypeAPIKey},
	})

	require.NoError(t, err)
	require.NotNil(t, billingRepo.lastCmd)
	require.Zero(t, billingRepo.lastCmd.BalanceCost)
	require.Zero(t, billingRepo.lastCmd.SubscriptionCost)
	log := usageRepo.lastLog
	require.NotNil(t, log)
	require.Positive(t, log.TotalCost)
	require.Zero(t, log.ActualCost)
	require.NotNil(t, log.BillingWaivedReason)
	require.Equal(t, BillingWaivedReasonStreamErrorBeforeContent, *log.BillingWaivedReason)
}
