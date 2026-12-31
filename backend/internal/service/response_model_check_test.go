package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/responseoutcome"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newResponseModelCheckTestSnapshot(t *testing.T, cfg *ResponseModelCheckConfig) *responseModelCheckSnapshot {
	t.Helper()
	cfg.normalize()
	return compileResponseModelCheckSnapshot(cfg)
}

func TestResponseModelCheckMatches(t *testing.T) {
	cfg := DefaultResponseModelCheckConfig()
	cfg.Mode = ResponseModelCheckModeBlock
	cfg.EquivalentPairs = []ResponseModelEquivalentPair{
		{Sent: "gpt-test-codex", Response: "gpt-test-codex-*"},
		{Sent: "gemini-flash-latest", Response: "gemini-*-flash", Platform: "gemini"},
	}
	snap := newResponseModelCheckTestSnapshot(t, cfg)

	cases := []struct {
		name                       string
		platform, sent, client, at string
		want                       bool
	}{
		{"exact", "anthropic", "claude-test-opus", "claude-test-opus", "claude-test-opus", true},
		{"case insensitive", "anthropic", "claude-test-opus", "", "Claude-Test-Opus", true},
		{"undeclared passes", "anthropic", "claude-test-opus", "", "", true},
		{"swapped model", "anthropic", "claude-test-opus", "claude-test-opus", "claude-test-haiku", false},
		{"date snapshot", "openai", "gpt-test", "gpt-test", "gpt-test-2026-01-02", true},
		{"compact date snapshot", "anthropic", "claude-test-opus", "", "claude-test-opus-20260102", true},
		{"latest alias", "openai", "gpt-test-latest", "", "gpt-test", true},
		{"models prefix", "gemini", "gemini-test-pro", "", "models/gemini-test-pro", true},
		{"mapping returns client model", "anthropic", "claude-test-opus-tag", "claude-test-opus", "claude-test-opus", true},
		{"mapping returns sent model", "anthropic", "claude-test-opus-tag", "claude-test-opus", "claude-test-opus-tag", true},
		{"falls back to client model", "anthropic", "", "claude-test-opus", "claude-test-opus", true},
		{"equivalent pair wildcard", "openai", "gpt-test-codex", "", "gpt-test-codex-build7", true},
		{"equivalent pair platform scoped", "gemini", "gemini-flash-latest", "", "gemini-9-flash", true},
		{"equivalent pair other platform", "antigravity", "gemini-flash-latest", "", "gemini-9-flash", false},
		{"gemini thinking tier base", "gemini", "gemini-4-neon-high", "", "gemini-4-neon", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, snap.matches(tc.platform, tc.sent, tc.client, tc.at))
		})
	}
}

func TestResponseModelCheckMatchesRespectsToggles(t *testing.T) {
	cfg := DefaultResponseModelCheckConfig()
	cfg.IgnoreVersionVariants = false
	cfg.IgnoreMapping = false
	snap := newResponseModelCheckTestSnapshot(t, cfg)
	require.False(t, snap.matches("openai", "gpt-test", "", "gpt-test-2026-01-02"))
	require.False(t, snap.matches("anthropic", "claude-test-opus-tag", "claude-test-opus", "claude-test-opus"))
}

func TestResponseModelCheckResolve(t *testing.T) {
	groupA, groupB := int64(11), int64(12)
	cfg := DefaultResponseModelCheckConfig()
	cfg.Mode = ResponseModelCheckModeBlock
	cfg.ExcludedAccountIDs = []int64{99}
	cfg.Rules = []ResponseModelCheckRule{
		{Name: "observe all", AllGroups: true, ModelFilter: ContentModerationModelFilter{Type: "all"}, UserFilter: ContentModerationUserFilter{Mode: "all"}},
		{Name: "block group a", GroupIDs: []int64{groupA}, ModelFilter: ContentModerationModelFilter{Type: "all"}, UserFilter: ContentModerationUserFilter{Mode: "all"}, Block: true},
		{Name: "alert one user", AllGroups: true, ModelFilter: ContentModerationModelFilter{Type: "include", Models: []string{"claude-test-opus"}}, UserFilter: ContentModerationUserFilter{Mode: "include", UserIDs: []int64{7}}, Alert: true},
	}
	snap := newResponseModelCheckTestSnapshot(t, cfg)

	matched, block, alert := snap.resolve(1, &groupA, "any", 5)
	require.True(t, matched)
	require.True(t, block)
	require.False(t, alert)

	matched, block, alert = snap.resolve(7, &groupB, "claude-test-opus", 5)
	require.True(t, matched)
	require.False(t, block)
	require.True(t, alert, "strictest action is merged across matching rules")

	matched, _, _ = snap.resolve(1, &groupA, "any", 99)
	require.False(t, matched, "excluded accounts are never checked")

	cfg.Mode = ResponseModelCheckModeObserve
	snap = newResponseModelCheckTestSnapshot(t, cfg)
	matched, block, _ = snap.resolve(1, &groupA, "any", 5)
	require.True(t, matched)
	require.False(t, block, "observe mode never blocks")

	cfg.Mode = ResponseModelCheckModeOff
	snap = newResponseModelCheckTestSnapshot(t, cfg)
	matched, _, _ = snap.resolve(1, &groupA, "any", 5)
	require.False(t, matched)
}

func TestResponseModelCheckConfigValidation(t *testing.T) {
	svc := &ContentModerationService{settingRepo: &contentModerationTestSettingRepo{}}
	ctx := context.Background()

	cfg := DefaultResponseModelCheckConfig()
	cfg.Mode = ResponseModelCheckModeBlock
	cfg.EquivalentPairs = []ResponseModelEquivalentPair{{Sent: "*", Response: "*"}}
	_, err := svc.UpdateResponseModelCheckConfig(ctx, cfg)
	require.Error(t, err, "* -> * would disable the check")

	cfg = DefaultResponseModelCheckConfig()
	cfg.BlockStatus = 200
	_, err = svc.UpdateResponseModelCheckConfig(ctx, cfg)
	require.Error(t, err)

	cfg = DefaultResponseModelCheckConfig()
	cfg.Mode = "bogus"
	_, err = svc.UpdateResponseModelCheckConfig(ctx, cfg)
	require.Error(t, err)

	cfg = DefaultResponseModelCheckConfig()
	cfg.Mode = ResponseModelCheckModeObserve
	cfg.BlockMessage = "  "
	cfg.EquivalentPairs = []ResponseModelEquivalentPair{{Sent: " GPT-Test ", Response: "gpt-test-*"}, {Sent: "gpt-test", Response: "GPT-TEST-*"}}
	saved, err := svc.UpdateResponseModelCheckConfig(ctx, cfg)
	require.NoError(t, err)
	require.Equal(t, defaultResponseModelCheckBlockMessage, saved.BlockMessage)
	require.Len(t, saved.EquivalentPairs, 1, "pairs are lower-cased and de-duplicated")

	loaded, err := svc.GetResponseModelCheckConfig(ctx)
	require.NoError(t, err)
	require.Equal(t, ResponseModelCheckModeObserve, loaded.Mode)
	require.True(t, loaded.IgnoreVersionVariants)
}

func TestResponseModelCheckDefaultsWhenUnset(t *testing.T) {
	svc := &ContentModerationService{settingRepo: &contentModerationTestSettingRepo{}}
	cfg, err := svc.GetResponseModelCheckConfig(context.Background())
	require.NoError(t, err)
	require.Equal(t, ResponseModelCheckModeOff, cfg.Mode)
	require.Equal(t, http.StatusBadGateway, cfg.BlockStatus)
}

func TestStreamErrorBillingWaivedReasonResponseModelMismatch(t *testing.T) {
	outcome := &responseoutcome.Outcome{Protocol: responseoutcome.ProtocolOpenAIChatCompletions, ResponseModelCheckAborted: true, HasOutput: true}
	require.Equal(t, BillingWaivedReasonResponseModelMismatch, streamErrorBillingWaivedReason(false, outcome))
	require.Equal(t, responseoutcome.ReasonFailed, outcome.FinishReason())
}

// ── 运行时（Anthropic 原生流式） ──

type responseModelCheckTestEnv struct {
	repo *contentModerationTestRepo
}

func installResponseModelCheckProvider(t *testing.T, cfg *ResponseModelCheckConfig) *responseModelCheckTestEnv {
	t.Helper()
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	repo := &contentModerationTestRepo{}
	svc := &ContentModerationService{
		settingRepo: &contentModerationTestSettingRepo{values: map[string]string{SettingKeyResponseModelCheckConfig: string(raw)}},
		repo:        repo,
	}
	prev := responseModelCheckProvider.Load()
	responseModelCheckProvider.Store(svc)
	t.Cleanup(func() { responseModelCheckProvider.Store(prev) })
	return &responseModelCheckTestEnv{repo: repo}
}

func (e *responseModelCheckTestEnv) waitLogs(t *testing.T, n int) []ContentModerationLog {
	t.Helper()
	require.Eventually(t, func() bool {
		e.repo.mu.Lock()
		defer e.repo.mu.Unlock()
		return len(e.repo.logs) >= n
	}, 2*time.Second, 10*time.Millisecond)
	e.repo.mu.Lock()
	defer e.repo.mu.Unlock()
	return append([]ContentModerationLog(nil), e.repo.logs...)
}

func blockAllResponseModelCheckConfig(mode string, block, alert bool) *ResponseModelCheckConfig {
	cfg := DefaultResponseModelCheckConfig()
	cfg.Mode = mode
	cfg.Rules = []ResponseModelCheckRule{{AllGroups: true, ModelFilter: ContentModerationModelFilter{Type: "all"}, UserFilter: ContentModerationUserFilter{Mode: "all"}, Block: block, Alert: alert}}
	return cfg
}

func newResponseModelCheckGinContext(t *testing.T, clientModel string, accountID int64) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	ctx := context.WithValue(req.Context(), ctxkey.Model, clientModel)
	ctx = context.WithValue(ctx, ctxkey.AccountID, accountID)
	ctx = context.WithValue(ctx, ctxkey.Platform, PlatformAnthropic)
	ctx = context.WithValue(ctx, ctxkey.RequestID, "req-test-1")
	c.Request = req.WithContext(ctx)
	groupID := int64(3)
	c.Set(ginContextKeyAPIKey, &APIKey{ID: 21, UserID: 31, GroupID: &groupID, Name: "test-key"})
	return c, rec
}

func anthropicTestStream(model string) string {
	return "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_test","type":"message","role":"assistant","model":"` + model + `","content":[],"usage":{"input_tokens":9,"output_tokens":1}}}` + "\n\n" +
		"event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}` + "\n\n" +
		"event: content_block_stop\n" +
		`data: {"type":"content_block_stop","index":0}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"
}

func runAnthropicTestStream(t *testing.T, c *gin.Context, body string) (*streamingResult, error) {
	t.Helper()
	svc := &GatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}, rateLimitService: &RateLimitService{}}
	beginUpstreamResponseModelObservation(c)
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
	return svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 501, Platform: PlatformAnthropic}, time.Now(), "claude-test-opus", "claude-test-opus", false)
}

func TestAnthropicStreamResponseModelMismatchFailsOverBeforeOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, true))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)
	SetOpsUpstreamModel(c, "claude-test-opus")

	before := c.Writer.Size()
	streamResult, err := runAnthropicTestStream(t, c, anthropicTestStream("claude-test-haiku"))
	var violationErr *ResponseModelViolationError
	require.True(t, errors.As(err, &violationErr))
	require.Empty(t, rec.Body.String(), "message_start must not reach the client")

	svc := &GatewayService{}
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}}
	result, err, handled := svc.handleAnthropicStreamResponseModelViolation(c, resp, streamResult, err, before, "claude-test-opus", "claude-test-opus", time.Now())
	require.True(t, handled)
	require.Nil(t, result, "failover errors never carry a billable result")
	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr))
	require.True(t, failoverErr.IsResponseModelCheckFailure())
	require.False(t, failoverErr.RetryableOnSameAccount, "no same-account retry, so no temp unschedule")
	require.False(t, failoverErr.ShouldReportAccountScheduleFailure(), "account health is untouched")
	require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
	require.Equal(t, defaultResponseModelCheckBlockMessage, failoverErr.ClientMessage)

	logs := env.waitLogs(t, 1)
	require.Equal(t, ContentModerationActionResponseModelMismatch, logs[0].Action)
	require.Equal(t, ContentModerationModeRiskControlLogOnly, logs[0].Mode)
	require.NotNil(t, logs[0].ResponseModelCheck)
	require.Equal(t, ResponseModelCheckStagePreOutputFailover, logs[0].ResponseModelCheck.Stage)
	require.Equal(t, "claude-test-opus", logs[0].ResponseModelCheck.SentModel)
	require.Equal(t, "claude-test-haiku", logs[0].ResponseModelCheck.ResponseModel)
	require.Equal(t, int64(501), logs[0].ResponseModelCheck.AccountID)
	require.True(t, logs[0].ResponseModelCheck.Alert)
	require.Equal(t, int64(31), *logs[0].UserID)
}

func TestAnthropicStreamResponseModelMismatchObserveOnlyKeepsStreaming(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeObserve, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	result, err := runAnthropicTestStream(t, c, anthropicTestStream("claude-test-haiku"))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Contains(t, rec.Body.String(), "claude-test-haiku")
	require.Contains(t, rec.Body.String(), "message_stop")

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageObserve, logs[0].ResponseModelCheck.Stage)
}

func TestAnthropicStreamResponseModelMatchIsUntouched(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, true))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)

	_, err := runAnthropicTestStream(t, c, anthropicTestStream("claude-test-opus-20260102"))
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "message_stop")
	time.Sleep(50 * time.Millisecond)
	env.repo.mu.Lock()
	defer env.repo.mu.Unlock()
	require.Empty(t, env.repo.logs)
}

func TestAnthropicStreamResponseModelMismatchAbortsAfterOutput(t *testing.T) {
	env := installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)
	// 模拟此前已向客户端交付过语义内容（例如另一种协议在中途才声明模型）。
	c.Header("Content-Type", "text/event-stream")
	_, _ = c.Writer.WriteString("event: content_block_delta\ndata: {}\n\n")
	before := 0

	streamResult, err := runAnthropicTestStream(t, c, anthropicTestStream("claude-test-haiku"))
	svc := &GatewayService{}
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}}
	_, err, handled := svc.handleAnthropicStreamResponseModelViolation(c, resp, streamResult, err, before, "claude-test-opus", "claude-test-opus", time.Now())
	require.True(t, handled)
	require.True(t, IsResponseModelCheckAborted(err))
	require.True(t, IsResponseCommitted(c), "handler must not append another error frame")
	require.Contains(t, rec.Body.String(), "event:error")
	require.Contains(t, rec.Body.String(), defaultResponseModelCheckBlockMessage)
	require.NotContains(t, rec.Body.String(), "message_stop")

	outcome := ResponseOutcomeFromContext(c)
	require.NotNil(t, outcome)
	require.True(t, outcome.ResponseModelCheckAborted)
	require.Equal(t, BillingWaivedReasonResponseModelMismatch, streamErrorBillingWaivedReason(true, outcome))

	logs := env.waitLogs(t, 1)
	require.Equal(t, ResponseModelCheckStageMidStreamAbort, logs[0].ResponseModelCheck.Stage)
	require.Positive(t, logs[0].ResponseModelCheck.BytesWritten)
}

func TestResponseModelCheckNotArmedWithoutProvider(t *testing.T) {
	prev := responseModelCheckProvider.Load()
	responseModelCheckProvider.Store(nil)
	t.Cleanup(func() { responseModelCheckProvider.Store(prev) })
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)
	_, err := runAnthropicTestStream(t, c, anthropicTestStream("claude-test-haiku"))
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "message_stop")
}

func TestAnthropicNonStreamResponseModelMismatchFailsOver(t *testing.T) {
	installResponseModelCheckProvider(t, blockAllResponseModelCheckConfig(ResponseModelCheckModeBlock, true, false))
	c, rec := newResponseModelCheckGinContext(t, "claude-test-opus", 501)
	beginUpstreamResponseModelObservation(c)
	svc := &GatewayService{cfg: &config.Config{}, rateLimitService: &RateLimitService{}}
	body := `{"id":"msg_test","type":"message","model":"claude-test-haiku","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":3,"output_tokens":1}}`
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
	usage, err := svc.handleNonStreamingResponse(context.Background(), resp, c, &Account{ID: 501, Platform: PlatformAnthropic}, "claude-test-opus", "claude-test-opus")
	require.Nil(t, usage)
	var failoverErr *UpstreamFailoverError
	require.True(t, errors.As(err, &failoverErr))
	require.True(t, failoverErr.IsResponseModelCheckFailure())
	require.Empty(t, rec.Body.String())
}

func requireNoResponseModelCheckLogs(t *testing.T, env *responseModelCheckTestEnv) {
	t.Helper()
	time.Sleep(50 * time.Millisecond)
	env.repo.mu.Lock()
	defer env.repo.mu.Unlock()
	require.Empty(t, env.repo.logs)
}

func TestResponseModelCheckWildcardRunsCannotBypassStarPair(t *testing.T) {
	svc := &ContentModerationService{settingRepo: &contentModerationTestSettingRepo{}}
	ctx := context.Background()

	for _, pair := range []ResponseModelEquivalentPair{{Sent: "**", Response: "*"}, {Sent: "*", Response: "***"}, {Sent: "**", Response: "**"}} {
		cfg := DefaultResponseModelCheckConfig()
		cfg.EquivalentPairs = []ResponseModelEquivalentPair{pair}
		_, err := svc.UpdateResponseModelCheckConfig(ctx, cfg)
		require.Error(t, err, "%+v must be rejected like * -> *", pair)
	}

	cfg := DefaultResponseModelCheckConfig()
	cfg.EquivalentPairs = []ResponseModelEquivalentPair{{Sent: "claude-**", Response: "glm-*"}}
	saved, err := svc.UpdateResponseModelCheckConfig(ctx, cfg)
	require.NoError(t, err)
	require.Equal(t, "claude-*", saved.EquivalentPairs[0].Sent)
}

func TestResponseModelCheckPairPlatformValidated(t *testing.T) {
	svc := &ContentModerationService{settingRepo: &contentModerationTestSettingRepo{}}
	ctx := context.Background()

	cfg := DefaultResponseModelCheckConfig()
	cfg.EquivalentPairs = []ResponseModelEquivalentPair{{Sent: "a", Response: "b", Platform: "anthropc"}}
	_, err := svc.UpdateResponseModelCheckConfig(ctx, cfg)
	require.Error(t, err, "misspelled platform would silently never match")

	cfg.EquivalentPairs = []ResponseModelEquivalentPair{{Sent: "a", Response: "b", Platform: " Anthropic "}}
	saved, err := svc.UpdateResponseModelCheckConfig(ctx, cfg)
	require.NoError(t, err)
	require.Equal(t, PlatformAnthropic, saved.EquivalentPairs[0].Platform)
}

// 首次加载失败时缓存一份 off 快照：放行流量，且后续请求不再同步查库排队。
func TestResponseModelCheckSnapshotFirstLoadFailureCachesOff(t *testing.T) {
	svc := &ContentModerationService{settingRepo: &contentModerationTestSettingRepo{values: map[string]string{SettingKeyResponseModelCheckConfig: "{not json"}}}
	snap := svc.loadResponseModelCheckSnapshot()
	require.NotNil(t, snap)
	require.Equal(t, ResponseModelCheckModeOff, snap.config.Mode)
	require.Same(t, snap, svc.responseModelCheck.snapshot.Load(), "fallback must be cached")
	require.Same(t, snap, svc.loadResponseModelCheckSnapshot(), "within TTL no further synchronous load")
}
