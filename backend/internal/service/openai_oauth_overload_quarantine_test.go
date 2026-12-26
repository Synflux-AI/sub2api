package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type overloadQuarantineSettingRepoStub struct {
	mu     sync.Mutex
	values map[string]string
}

func newOverloadQuarantineSettingRepoStub(initial map[string]string) *overloadQuarantineSettingRepoStub {
	values := make(map[string]string, len(initial))
	for k, v := range initial {
		values[k] = v
	}
	return &overloadQuarantineSettingRepoStub{values: values}
}

func (r *overloadQuarantineSettingRepoStub) Get(_ context.Context, key string) (*Setting, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.values[key]
	if !ok {
		return nil, ErrSettingNotFound
	}
	return &Setting{Key: key, Value: v}, nil
}

func (r *overloadQuarantineSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.values[key]
	if !ok {
		return "", ErrSettingNotFound
	}
	return v, nil
}

func (r *overloadQuarantineSettingRepoStub) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.values[key] = value
	return nil
}

func (r *overloadQuarantineSettingRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := r.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (r *overloadQuarantineSettingRepoStub) SetMultiple(_ context.Context, settings map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, v := range settings {
		r.values[k] = v
	}
	return nil
}

func (r *overloadQuarantineSettingRepoStub) GetAll(_ context.Context) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func (r *overloadQuarantineSettingRepoStub) Delete(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.values, key)
	return nil
}

type overloadQuarantineAccountRepoStub struct {
	AccountRepository

	mu                sync.Mutex
	accounts          map[int64]*Account
	setSchedulableLog []struct {
		id          int64
		schedulable bool
	}
	updateExtraLog []struct {
		id      int64
		updates map[string]any
	}
	setRateLimitedCalls int
	setSchedulableErr   error
}

func newOverloadQuarantineAccountRepoStub(accounts ...*Account) *overloadQuarantineAccountRepoStub {
	m := make(map[int64]*Account, len(accounts))
	for _, acc := range accounts {
		m[acc.ID] = cloneAccountSnapshotForQuarantine(acc)
	}
	return &overloadQuarantineAccountRepoStub{accounts: m}
}

func (r *overloadQuarantineAccountRepoStub) GetByID(_ context.Context, id int64) (*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	acc, ok := r.accounts[id]
	if !ok {
		return nil, ErrAccountNotFound
	}
	return cloneAccountSnapshotForQuarantine(acc), nil
}

func (r *overloadQuarantineAccountRepoStub) GetByIDs(_ context.Context, ids []int64) ([]*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*Account, 0, len(ids))
	for _, id := range ids {
		if acc, ok := r.accounts[id]; ok {
			out = append(out, cloneAccountSnapshotForQuarantine(acc))
		}
	}
	return out, nil
}

func (r *overloadQuarantineAccountRepoStub) BulkUpdate(_ context.Context, ids []int64, updates AccountBulkUpdate) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var updated int64
	for _, id := range ids {
		if acc, ok := r.accounts[id]; ok {
			if updates.Schedulable != nil {
				acc.Schedulable = *updates.Schedulable
			}
			updated++
		}
	}
	return updated, nil
}

func (r *overloadQuarantineAccountRepoStub) SetSchedulable(_ context.Context, id int64, schedulable bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.setSchedulableErr != nil {
		return r.setSchedulableErr
	}
	r.setSchedulableLog = append(r.setSchedulableLog, struct {
		id          int64
		schedulable bool
	}{id: id, schedulable: schedulable})
	if acc, ok := r.accounts[id]; ok {
		acc.Schedulable = schedulable
	}
	return nil
}

func (r *overloadQuarantineAccountRepoStub) UpdateExtra(_ context.Context, id int64, updates map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	copied := make(map[string]any, len(updates))
	for k, v := range updates {
		copied[k] = v
	}
	r.updateExtraLog = append(r.updateExtraLog, struct {
		id      int64
		updates map[string]any
	}{id: id, updates: copied})
	if acc, ok := r.accounts[id]; ok {
		if acc.Extra == nil {
			acc.Extra = make(map[string]any, len(updates))
		}
		for k, v := range updates {
			acc.Extra[k] = v
		}
	}
	return nil
}

func (r *overloadQuarantineAccountRepoStub) ListSchedulableByGroupIDAndPlatform(_ context.Context, _ int64, _ string) ([]Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Account, 0)
	for _, acc := range r.accounts {
		if acc.Schedulable {
			out = append(out, *cloneAccountSnapshotForQuarantine(acc))
		}
	}
	return out, nil
}

func (r *overloadQuarantineAccountRepoStub) ListSchedulableByPlatform(_ context.Context, _ string) ([]Account, error) {
	return r.ListSchedulableByGroupIDAndPlatform(context.Background(), 0, "")
}

func (r *overloadQuarantineAccountRepoStub) ListSchedulableByGroupIDAndPlatforms(_ context.Context, _ int64, _ []string) ([]Account, error) {
	return r.ListSchedulableByGroupIDAndPlatform(context.Background(), 0, "")
}

func (r *overloadQuarantineAccountRepoStub) ListSchedulableByPlatforms(_ context.Context, _ []string) ([]Account, error) {
	return r.ListSchedulableByGroupIDAndPlatform(context.Background(), 0, "")
}

func (r *overloadQuarantineAccountRepoStub) ListModelAvailabilityCandidates(_ context.Context, _ *int64, _ []string, _ bool) ([]Account, error) {
	return r.ListSchedulableByGroupIDAndPlatform(context.Background(), 0, "")
}

func (r *overloadQuarantineAccountRepoStub) SetRateLimited(_ context.Context, _ int64, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setRateLimitedCalls++
	return nil
}

type overloadQuarantineSchedulerCacheStub struct {
	SchedulerCache
	mu          sync.Mutex
	setAccounts []*Account
	setBuckets  []SchedulerBucket
}

func (c *overloadQuarantineSchedulerCacheStub) SetAccount(_ context.Context, account *Account) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setAccounts = append(c.setAccounts, cloneAccountSnapshotForQuarantine(account))
	return nil
}

func (c *overloadQuarantineSchedulerCacheStub) TryLockBucket(_ context.Context, _ SchedulerBucket, _ time.Duration) (bool, error) {
	return true, nil
}

func (c *overloadQuarantineSchedulerCacheStub) UnlockBucket(_ context.Context, _ SchedulerBucket) error {
	return nil
}

func (c *overloadQuarantineSchedulerCacheStub) CaptureBucketWriteToken(_ context.Context, _ SchedulerBucket) (SchedulerBucketWriteToken, error) {
	return SchedulerBucketWriteToken{Epoch: 1}, nil
}

func (c *overloadQuarantineSchedulerCacheStub) SetSnapshot(_ context.Context, bucket SchedulerBucket, _ SchedulerBucketWriteToken, _ []Account) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setBuckets = append(c.setBuckets, bucket)
	return nil
}

func newTestSettingServiceWithOverloadQuarantine(t *testing.T, settings *OpenAIOAuthOverloadQuarantineSettings, extraSettings map[string]string) *SettingService {
	t.Helper()
	initial := make(map[string]string, len(extraSettings)+1)
	for k, v := range extraSettings {
		initial[k] = v
	}
	if settings != nil {
		raw, err := json.Marshal(settings)
		require.NoError(t, err)
		initial[SettingKeyOpenAIOAuthOverloadQuarantineSettings] = string(raw)
	}
	repo := newOverloadQuarantineSettingRepoStub(initial)
	return NewSettingService(repo, &config.Config{})
}

func TestOpenAIOAuthOverloadQuarantineSettings_DefaultsAndBackwardCompatibility(t *testing.T) {
	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, nil, nil)
	got, err := settingSvc.GetOpenAIOAuthOverloadQuarantineSettings(context.Background())
	require.NoError(t, err)
	require.Equal(t, -1, got.OAuthSameAccountRetryMax)
	require.False(t, got.FeedStickyEscape)
	require.False(t, got.Enabled)
	require.Equal(t, 180, got.WindowSeconds)
	require.Equal(t, 20, got.MinSamples)
	require.InDelta(t, 0.20, got.OverloadRateThreshold, 1e-9)
	require.Equal(t, 0, got.ConsecutiveOverloadLimit)
	require.Equal(t, []string{"luna"}, got.ExcludeModelPatterns)
	require.Equal(t, 36, got.QuarantineHours)
	require.Equal(t, OpenAIOAuthOverloadActionShadow, got.Action)
	require.True(t, got.NotifyLarkEnabled)
	require.Empty(t, got.NotifyLarkWebhookURL)
	require.Equal(t, 30, got.AlertCooldownMinutes)

	// Unconfigured service preserves exact legacy same-account retry behavior for OAuth capacity shed.
	svc := &OpenAIGatewayService{settingService: settingSvc}
	oauthAcc := &Account{ID: 10, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	body := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}`)
	failoverErr := svc.newOpenAIAccountFailoverError(oauthAcc, http.StatusServiceUnavailable, nil, body, "Our servers are currently overloaded.", false, false)
	require.True(t, failoverErr.RequestScopedTransient)
	require.True(t, failoverErr.RetryableOnSameAccount)
	require.Nil(t, failoverErr.SameAccountRetryMaxOverride)
	require.True(t, failoverErr.ShouldReportAccountScheduleFailure())
}

func TestOpenAIOAuthSameAccountRetryMax_HTTP_SSE_WS_AndNonOAuthIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}`)
	ssePayload := `{"type":"error","error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}`

	for _, retryMax := range []int{-1, 0, 1} {
		t.Run(fmt.Sprintf("oauth_same_account_retry_max=%d", retryMax), func(t *testing.T) {
			cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
			cfg.OAuthSameAccountRetryMax = retryMax
			settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
			svc := &OpenAIGatewayService{
				cfg:            &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}},
				settingService: settingSvc,
			}

			oauthAcc := &Account{ID: 101, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Name: "codex-oauth"}
			apiKeyAcc := &Account{ID: 102, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Name: "third-party-apikey"}
			grokOAuthAcc := &Account{ID: 103, Platform: PlatformGrok, Type: AccountTypeOAuth, Name: "grok-oauth"}

			// 1. HTTP non-streaming path (handleFailoverErrorResponsePassthrough)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			httpErr := svc.handleFailoverErrorResponsePassthrough(
				context.Background(),
				&http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}},
				c, oauthAcc, []byte(`{"model":"gpt-5.4"}`), overloadBody,
			)
			var httpFailover *UpstreamFailoverError
			require.ErrorAs(t, httpErr, &httpFailover)
			require.True(t, httpFailover.RequestScopedTransient)
			switch retryMax {
			case -1:
				require.True(t, httpFailover.RetryableOnSameAccount)
				require.Nil(t, httpFailover.SameAccountRetryMaxOverride)
			case 0:
				require.False(t, httpFailover.RetryableOnSameAccount)
				require.NotNil(t, httpFailover.SameAccountRetryMaxOverride)
				require.Equal(t, 0, *httpFailover.SameAccountRetryMaxOverride)
			case 1:
				require.True(t, httpFailover.RetryableOnSameAccount)
				require.NotNil(t, httpFailover.SameAccountRetryMaxOverride)
				require.Equal(t, 1, *httpFailover.SameAccountRetryMaxOverride)
			}

			// 2. SSE streaming path (both native and passthrough)
			for _, passthrough := range []bool{false, true} {
				srec := httptest.NewRecorder()
				sc, _ := gin.CreateTestContext(srec)
				sc.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				stream := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\"}}\n\nevent: error\ndata: " + ssePayload + "\n\n"
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(stream))}
				var err error
				if passthrough {
					_, err = svc.handleStreamingResponsePassthrough(sc.Request.Context(), resp, sc, oauthAcc, time.Now(), "gpt-5.4", "gpt-5.4")
				} else {
					_, err = svc.handleStreamingResponse(sc.Request.Context(), resp, sc, oauthAcc, time.Now(), "gpt-5.4", "gpt-5.4")
				}
				var sseFailover *UpstreamFailoverError
				require.ErrorAs(t, err, &sseFailover)
				require.True(t, sseFailover.RequestScopedTransient)
				switch retryMax {
				case -1:
					require.True(t, sseFailover.RetryableOnSameAccount)
					require.Nil(t, sseFailover.SameAccountRetryMaxOverride)
				case 0:
					require.False(t, sseFailover.RetryableOnSameAccount)
					require.NotNil(t, sseFailover.SameAccountRetryMaxOverride)
					require.Equal(t, 0, *sseFailover.SameAccountRetryMaxOverride)
				case 1:
					require.True(t, sseFailover.RetryableOnSameAccount)
					require.NotNil(t, sseFailover.SameAccountRetryMaxOverride)
					require.Equal(t, 1, *sseFailover.SameAccountRetryMaxOverride)
				}
			}

			// 3. WS bridge path (uses newOpenAIStreamFailoverErrorWithModel with passthrough=true)
			wsFailover := svc.newOpenAIStreamFailoverErrorWithModel(nil, oauthAcc, true, "req-ws", []byte(ssePayload), "Our servers are currently overloaded.", "gpt-5.4", http.Header{})
			require.True(t, wsFailover.RequestScopedTransient)
			switch retryMax {
			case -1:
				require.True(t, wsFailover.RetryableOnSameAccount)
				require.Nil(t, wsFailover.SameAccountRetryMaxOverride)
			case 0:
				require.False(t, wsFailover.RetryableOnSameAccount)
				require.NotNil(t, wsFailover.SameAccountRetryMaxOverride)
				require.Equal(t, 0, *wsFailover.SameAccountRetryMaxOverride)
			case 1:
				require.True(t, wsFailover.RetryableOnSameAccount)
				require.NotNil(t, wsFailover.SameAccountRetryMaxOverride)
				require.Equal(t, 1, *wsFailover.SameAccountRetryMaxOverride)
			}

			// 4. Third-party APIKey and non-OpenAI accounts MUST remain completely unaffected.
			apiKeyFailover := svc.newOpenAIAccountFailoverError(apiKeyAcc, http.StatusServiceUnavailable, nil, overloadBody, "Our servers are currently overloaded.", false, false)
			require.True(t, apiKeyFailover.RetryableOnSameAccount)
			require.Nil(t, apiKeyFailover.SameAccountRetryMaxOverride)

			apiKeyStreamFailover := svc.newOpenAIStreamFailoverErrorWithModel(nil, apiKeyAcc, true, "req-ak", []byte(ssePayload), "Our servers are currently overloaded.", "gpt-5.4", http.Header{})
			require.True(t, apiKeyStreamFailover.RetryableOnSameAccount)
			require.Nil(t, apiKeyStreamFailover.SameAccountRetryMaxOverride)

			grokFailover := svc.newOpenAIAccountFailoverError(grokOAuthAcc, http.StatusServiceUnavailable, nil, overloadBody, "Our servers are currently overloaded.", false, false)
			require.True(t, grokFailover.RetryableOnSameAccount)
			require.Nil(t, grokFailover.SameAccountRetryMaxOverride)
		})
	}
}

func TestOpenAIOAuthFeedStickyEscape_ReportsFailureAndTriggersEscape(t *testing.T) {
	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}`)
	oauthAcc := &Account{ID: 201, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Name: "codex-sticky"}

	t.Run("disabled_by_default_does_not_report_to_scheduler", func(t *testing.T) {
		resetOpenAIAdvancedSchedulerSettingCacheForTest()
		defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
		settingSvc := newTestSettingServiceWithOverloadQuarantine(t, nil, map[string]string{
			openAIAdvancedSchedulerSettingKey: "true",
		})
		svc := &OpenAIGatewayService{
			cfg:              &config.Config{},
			settingService:   settingSvc,
			rateLimitService: &RateLimitService{settingService: settingSvc},
		}
		scheduler, ok := svc.getOpenAIAccountScheduler(context.Background()).(*defaultOpenAIAccountScheduler)
		require.True(t, ok)

		for i := 0; i < 6; i++ {
			require.False(t, svc.handleOpenAIAccountUpstreamError(context.Background(), oauthAcc, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4"))
		}
		errRate, _, _ := scheduler.stats.snapshot(oauthAcc.ID)
		require.Zero(t, errRate)
	})

	t.Run("enabled_reports_failure_and_triggers_sticky_escape", func(t *testing.T) {
		resetOpenAIAdvancedSchedulerSettingCacheForTest()
		defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
		cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
		cfg.FeedStickyEscape = true
		settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, map[string]string{
			openAIAdvancedSchedulerSettingKey: "true",
		})
		svc := &OpenAIGatewayService{
			cfg:              &config.Config{},
			settingService:   settingSvc,
			rateLimitService: &RateLimitService{settingService: settingSvc},
		}
		scheduler, ok := svc.getOpenAIAccountScheduler(context.Background()).(*defaultOpenAIAccountScheduler)
		require.True(t, ok)

		// alpha=0.2 -> after 4 failures: 1 - 0.8^4 = 0.5904 > 0.5 sticky escape threshold.
		for i := 0; i < 4; i++ {
			require.False(t, svc.handleOpenAIAccountUpstreamError(context.Background(), oauthAcc, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4"))
		}

		reason, errRate, _, shouldEscape := scheduler.shouldEscapeStickyAccount(oauthAcc.ID, openAIStickyEscapeConfig{
			enabled:   true,
			ttftMs:    15000,
			errorRate: 0.5,
		})
		require.True(t, shouldEscape)
		require.Equal(t, "error_rate", reason)
		require.Greater(t, errRate, 0.5)

		// Downstream failoverErr marks ScheduleFailureReported=true so handler avoids double-reporting.
		failoverErr := svc.newOpenAIAccountFailoverError(oauthAcc, http.StatusServiceUnavailable, nil, overloadBody, "Our servers are currently overloaded.", false, false)
		require.True(t, failoverErr.ScheduleFailureReported)
		require.False(t, failoverErr.ShouldReportAccountScheduleFailure())
	})
}

func TestOpenAIOAuthOverloadQuarantine_WindowFiltersExclusionsAndNonOverloadErrors(t *testing.T) {
	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.WindowSeconds = 180
	cfg.MinSamples = 5
	cfg.OverloadRateThreshold = 0.40
	cfg.ConsecutiveOverloadLimit = 3
	cfg.ExcludeModelPatterns = []string{"luna"}
	cfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
	cfg.NotifyLarkEnabled = false

	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
	oauthAcc := &Account{ID: 301, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Name: "codex-301", Schedulable: true}
	apiKeyAcc := &Account{ID: 302, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Name: "apikey-302", Schedulable: true}
	setupTokenAcc := &Account{ID: 303, Platform: PlatformOpenAI, Type: AccountTypeSetupToken, Name: "setup-303", Schedulable: true}
	accountRepo := newOverloadQuarantineAccountRepoStub(oauthAcc, apiKeyAcc, setupTokenAcc)
	svc := &OpenAIGatewayService{
		accountRepo:    accountRepo,
		settingService: settingSvc,
	}

	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}`)

	// 1. Non-OAuth accounts must never be tracked or quarantined.
	for i := 0; i < 5; i++ {
		svc.handleOpenAIAccountUpstreamError(context.Background(), apiKeyAcc, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
		svc.handleOpenAIAccountUpstreamError(context.Background(), setupTokenAcc, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	}
	svc.waitOpenAIOAuthOverloadQuarantineAsync()
	require.Empty(t, accountRepo.setSchedulableLog)

	// 2. Excluded model patterns (case-insensitive) on EITHER requestedModel OR canonicalModel must be ignored.
	for i := 0; i < 5; i++ {
		svc.handleOpenAIAccountUpstreamError(withOpenAIRequestedModel(context.Background(), "GPT-5-LUNA-preview"), oauthAcc, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
		svc.handleOpenAIAccountUpstreamError(context.Background(), oauthAcc, http.StatusServiceUnavailable, nil, overloadBody, "codex-luna-exp")
	}
	svc.waitOpenAIOAuthOverloadQuarantineAsync()
	require.Empty(t, accountRepo.setSchedulableLog)

	// 3. Non-overload errors must NEVER count toward overload window or consecutive counter:
	// ordinary 429, local concurrency limit, system memory overloaded, client cancel.
	nonOverloadPayloads := []struct {
		status int
		body   []byte
	}{
		{http.StatusTooManyRequests, []byte(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"Rate limit reached"}}`)},
		{http.StatusTooManyRequests, []byte(`{"error":{"message":"Concurrency limit exceeded for account 301"}}`)},
		{http.StatusServiceUnavailable, []byte(`{"error":{"message":"system memory overloaded"}}`)},
		{http.StatusRequestTimeout, nil},
	}
	for _, tc := range nonOverloadPayloads {
		for i := 0; i < 4; i++ {
			svc.handleOpenAIAccountUpstreamError(context.Background(), oauthAcc, tc.status, nil, tc.body, "gpt-5.4")
		}
	}
	svc.waitOpenAIOAuthOverloadQuarantineAsync()
	require.Empty(t, accountRepo.setSchedulableLog)

	// 4. Success resets consecutive overload counter (2 overloads -> 1 ok -> 2 overloads should NOT trip consecutive limit 3).
	svc.handleOpenAIAccountUpstreamError(context.Background(), oauthAcc, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.handleOpenAIAccountUpstreamError(context.Background(), oauthAcc, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	// An excluded-model success must NOT reset the streak!
	svc.ReportOpenAIAccountScheduleResultWithModel(context.Background(), oauthAcc, "gpt-luna", "gpt-5.4", true, nil)
	st := svc.getOpenAIOAuthOverloadQuarantineTracker().stateFor(oauthAcc.ID)
	require.Equal(t, 2, st.consecutiveOverloads)

	// A normal model success resets consecutive streak and records an ok sample.
	svc.ReportOpenAIAccountScheduleResultWithModel(context.Background(), oauthAcc, "gpt-5.4", "gpt-5.4", true, nil)
	require.Equal(t, 0, st.consecutiveOverloads)
	require.Equal(t, 3, len(st.samples)-st.head)
	require.Equal(t, 2, st.overloadedCount)
}

func TestOpenAIOAuthOverloadQuarantine_ShadowModeDoesNotMutateDBAndSendsLark(t *testing.T) {
	var receivedCards []map[string]any
	var mu sync.Mutex
	larkServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		receivedCards = append(receivedCards, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer larkServer.Close()

	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.WindowSeconds = 180
	cfg.MinSamples = 4
	cfg.OverloadRateThreshold = 0.50
	cfg.Action = OpenAIOAuthOverloadActionShadow
	cfg.NotifyLarkEnabled = true
	cfg.AlertCooldownMinutes = 30

	globalLarkCfg, err := json.Marshal(&OpsLarkNotificationConfig{
		Enabled:    true,
		Mode:       "webhook",
		WebhookURL: larkServer.URL + "/hook/global-secret-token-1234",
	})
	require.NoError(t, err)

	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, map[string]string{
		SettingKeyOpsLarkNotificationConfig: string(globalLarkCfg),
	})
	account := &Account{
		ID:          401,
		Name:        "codex-shadow-acc",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
		Priority:    10,
		Proxy:       &Proxy{ID: 7, Name: "jp-tokyo-01", Host: "198.51.100.7", Port: 8443},
		Extra: map[string]any{
			"codex_7d_used_percent": 43.0,
		},
	}
	accountRepo := newOverloadQuarantineAccountRepoStub(account)
	svc := &OpenAIGatewayService{
		accountRepo:    accountRepo,
		settingService: settingSvc,
	}
	svc.SetLarkService(NewLarkServiceWithHTTPClient(larkServer.Client()))

	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	tracker := svc.getOpenAIOAuthOverloadQuarantineTracker()
	tracker.nowFunc = func() time.Time { return now }

	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}`)
	svc.ReportOpenAIAccountScheduleResultWithModel(context.Background(), account, "gpt-5.4", "gpt-5.4", true, nil)
	svc.ReportOpenAIAccountScheduleResultWithModel(context.Background(), account, "gpt-5.4", "gpt-5.4", true, nil)
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	// 1/3 < min_samples(4): not yet triggered
	svc.waitOpenAIOAuthOverloadQuarantineAsync()
	require.Empty(t, receivedCards)

	// 2/4 = 50% >= 50%: triggers shadow mode!
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	// Another overload immediately within alert_cooldown_minutes must be deduplicated!
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()

	// Shadow mode MUST NOT touch DB or block scheduling!
	require.Empty(t, accountRepo.setSchedulableLog)
	require.Empty(t, accountRepo.updateExtraLog)
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))

	mu.Lock()
	require.Len(t, receivedCards, 1, "cooldown should deduplicate repeated shadow alerts")
	cardJSON, err := json.Marshal(receivedCards[0])
	mu.Unlock()
	require.NoError(t, err)
	cardText := string(cardJSON)
	require.Contains(t, cardText, "401")
	require.Contains(t, cardText, "codex-shadow-acc")
	require.Contains(t, cardText, "43%")
	require.Contains(t, cardText, "jp-tokyo-01 (198.51.100.7:8443)")
	require.Contains(t, cardText, "SHADOW")
	require.Contains(t, cardText, "2 / 4 (50.0%)")
	require.Contains(t, cardText, now.Add(36*time.Hour).Format(time.RFC3339))
	require.NotContains(t, cardText, "触发原因")
	require.NotContains(t, cardText, "sub2api codex oauth overload quarantine")

	// Advance time past cooldown (31 minutes) -> next wave can alert again.
	now = now.Add(31 * time.Minute)
	// Refill fresh window after 31 min (old samples expired).
	for i := 0; i < 4; i++ {
		svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	}
	svc.waitOpenAIOAuthOverloadQuarantineAsync()
	mu.Lock()
	require.Len(t, receivedCards, 2)
	mu.Unlock()
}

func TestOpenAIOAuthOverloadQuarantine_DisableSchedulable_IndependentOfDisableTempUnschedAndPreservesFields(t *testing.T) {
	var cardCount atomic.Int32
	var lastCardBody atomic.Value
	customLarkServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cardCount.Add(1)
		lastCardBody.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer customLarkServer.Close()

	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.WindowSeconds = 180
	cfg.MinSamples = 20
	cfg.OverloadRateThreshold = 0.20
	cfg.ConsecutiveOverloadLimit = 3
	cfg.QuarantineHours = 36
	cfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
	cfg.NotifyLarkEnabled = true
	cfg.AlertCooldownMinutes = 30
	// Store custom webhook directly in settings repo (unit test uses httptest local server).
	rawCfg, err := json.Marshal(cfg)
	require.NoError(t, err)
	rawCfgStr := strings.Replace(string(rawCfg), `"notify_lark_webhook_url":""`, `"notify_lark_webhook_url":"`+customLarkServer.URL+`/open-apis/bot/v2/hook/secret-xyz-9999"`, 1)

	// Explicitly enable global disable_temp_unschedulable = true!
	settingRepo := newOverloadQuarantineSettingRepoStub(map[string]string{
		SettingKeyDisableTempUnschedulable:              "true",
		SettingKeyOpenAIOAuthOverloadQuarantineSettings: rawCfgStr,
	})
	settingSvc := NewSettingService(settingRepo, &config.Config{})
	// Note: bypass URL validation only for test injection by seeding cache directly so httptest URL works cleanly.
	cfgWithTestWebhook := *cfg
	cfgWithTestWebhook.NotifyLarkWebhookURL = customLarkServer.URL + "/open-apis/bot/v2/hook/secret-xyz-9999"
	settingSvc.storeOpenAIOAuthOverloadQuarantineCache(cfgWithTestWebhook, time.Hour)
	require.True(t, settingSvc.IsTempUnschedDisabled(context.Background()))

	account := &Account{
		ID:          501,
		Name:        "codex-prod-501",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
		Priority:    42,
		GroupIDs:    []int64{9},
		Credentials: map[string]any{
			"model_mapping": map[string]any{"gpt-5.4": "gpt-5.4-codex"},
		},
		Extra: map[string]any{
			ExtraKeyCodexQuarantineCount: 2,
		},
	}
	accountRepo := newOverloadQuarantineAccountRepoStub(account)
	cacheStub := &overloadQuarantineSchedulerCacheStub{}
	snapshotSvc := NewSchedulerSnapshotService(cacheStub, nil, accountRepo, nil, &config.Config{})

	svc := &OpenAIGatewayService{
		accountRepo:       accountRepo,
		schedulerSnapshot: snapshotSvc,
		settingService:    settingSvc,
	}
	svc.SetLarkService(NewLarkServiceWithHTTPClient(customLarkServer.Client()))
	svc.openaiCodexTurnStateOrigins.Store("sess-1", openAICodexTurnStateOrigin{accountID: account.ID})

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	svc.getOpenAIOAuthOverloadQuarantineTracker().nowFunc = func() time.Time { return now }

	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}`)

	// Hit consecutive limit (3) concurrently with 8 extra goroutines to verify concurrency dedup!
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
		}()
	}
	wg.Wait()
	svc.waitOpenAIOAuthOverloadQuarantineAsync()

	// Must have executed SetSchedulable(501, false) and UpdateExtra EXACTLY ONCE despite global disable_temp_unschedulable=true & 8 concurrent triggers!
	require.Len(t, accountRepo.setSchedulableLog, 1)
	require.Equal(t, int64(501), accountRepo.setSchedulableLog[0].id)
	require.False(t, accountRepo.setSchedulableLog[0].schedulable)

	require.Len(t, accountRepo.updateExtraLog, 1)
	extra := accountRepo.updateExtraLog[0].updates
	require.Equal(t, now.Add(36*time.Hour).Format(time.RFC3339), extra[ExtraKeyCodexQuarantineUntil])
	require.Equal(t, 3, extra[ExtraKeyCodexQuarantineCount], "codex_quarantine_count should increment 2 -> 3")
	require.Contains(t, extra[ExtraKeyCodexQuarantineReason], "consecutive")

	// Account name, priority, and credentials.model_mapping MUST remain untouched.
	stored, err := accountRepo.GetByID(context.Background(), 501)
	require.NoError(t, err)
	require.Equal(t, "codex-prod-501", stored.Name)
	require.Equal(t, 42, stored.Priority)
	require.Equal(t, map[string]any{"gpt-5.4": "gpt-5.4-codex"}, stored.Credentials["model_mapping"])
	require.False(t, stored.Schedulable)

	// Scheduler snapshot cache & turn-state origin & runtime block must be updated/evicted immediately,
	// and the in-process runtime block must use the short 2-minute bridge cooldown (NOT 36h).
	blockSnapshot := svc.peekOpenAIAccountRuntimeBlock(account)
	require.True(t, blockSnapshot.blocked)
	require.LessOrEqual(t, time.Until(blockSnapshot.until), openAIStopSchedulingBridgeCooldown+time.Second)
	require.Less(t, time.Until(blockSnapshot.until), 10*time.Minute, "runtime block must use short bridge cooldown rather than 36h quarantine duration")
	_, turnStillPresent := svc.openaiCodexTurnStateOrigins.Load("sess-1")
	require.False(t, turnStillPresent)
	require.NotEmpty(t, cacheStub.setAccounts)
	require.False(t, cacheStub.setAccounts[0].Schedulable)
	require.NotEmpty(t, cacheStub.setBuckets)

	// Lark card sent exactly once, with "无代理", missing weekly usage "-", and "已停调度静置".
	require.Equal(t, int32(1), cardCount.Load())
	cardText, _ := lastCardBody.Load().(string)
	require.Contains(t, cardText, "501")
	require.Contains(t, cardText, "codex-prod-501")
	require.Contains(t, cardText, "**周用量 (7d)**\\n-")
	require.Contains(t, cardText, "无代理")
	require.Contains(t, cardText, "已停调度静置")
	require.Contains(t, cardText, "第 3 次静置")
	require.Contains(t, cardText, now.Add(36*time.Hour).Format(time.RFC3339))
	require.NotContains(t, cardText, "触发原因")
	require.NotContains(t, cardText, "sub2api codex oauth overload quarantine")
}

func TestOpenAIOAuthOverloadQuarantine_LarkDisabledAndNoSecretLeakInLogs(t *testing.T) {
	secretToken := "super-secret-webhook-token-9876543210"
	rawWebhook := "https://open.feishu.cn/open-apis/bot/v2/hook/" + secretToken

	// 1. Masking hides the secret token.
	masked := MaskLarkWebhookURL(rawWebhook)
	require.NotContains(t, masked, secretToken)
	require.Contains(t, masked, "****")
	require.True(t, strings.HasPrefix(masked, "https://open.feishu.cn/open-apis/bot/v2/hook/"))

	// 2. SanitizeLarkWebhookError strips secret from url.Error and plain error strings.
	failingClient := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp: connection refused")
		}),
	}
	larkSvc := NewLarkServiceWithHTTPClient(failingClient)

	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prevLogger)

	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.ConsecutiveOverloadLimit = 1
	cfg.Action = OpenAIOAuthOverloadActionShadow
	cfg.NotifyLarkEnabled = true
	cfg.NotifyLarkWebhookURL = rawWebhook
	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
	svc := &OpenAIGatewayService{
		settingService: settingSvc,
	}
	svc.SetLarkService(larkSvc)
	acc := &Account{ID: 601, Name: "codex-secret-test", Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	svc.handleOpenAIAccountUpstreamError(context.Background(), acc, http.StatusServiceUnavailable, nil, []byte(`{"error":{"code":"server_is_overloaded"}}`), "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()

	require.NotContains(t, logBuf.String(), secretToken, "raw webhook secret must NEVER appear in logs")
	require.Contains(t, logBuf.String(), "****")

	// 3. notify_lark_enabled = false sends zero HTTP calls.
	var called atomic.Int32
	countingClient := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			called.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"code":0}`))}, nil
		}),
	}
	cfgDisabled := *cfg
	cfgDisabled.NotifyLarkEnabled = false
	settingSvc2 := newTestSettingServiceWithOverloadQuarantine(t, &cfgDisabled, nil)
	svc2 := &OpenAIGatewayService{
		settingService: settingSvc2,
	}
	svc2.SetLarkService(NewLarkServiceWithHTTPClient(countingClient))
	svc2.handleOpenAIAccountUpstreamError(context.Background(), acc, http.StatusServiceUnavailable, nil, []byte(`{"error":{"code":"server_is_overloaded"}}`), "gpt-5.4")
	svc2.waitOpenAIOAuthOverloadQuarantineAsync()
	require.Zero(t, called.Load())
}

func TestOpenAIOAuthOverloadQuarantine_SetSchedulableFailureClearsRuntimeBlock(t *testing.T) {
	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.ConsecutiveOverloadLimit = 1
	cfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
	cfg.NotifyLarkEnabled = false

	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
	account := &Account{
		ID:          701,
		Name:        "codex-db-fail",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
	}
	accountRepo := newOverloadQuarantineAccountRepoStub(account)
	accountRepo.setSchedulableErr = errors.New("postgres unavailable")

	svc := &OpenAIGatewayService{
		accountRepo:    accountRepo,
		settingService: settingSvc,
	}
	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded."}}`)
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()

	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account), "failed SetSchedulable must clear the in-process bridge block")
	require.Empty(t, accountRepo.setSchedulableLog)
	require.Empty(t, accountRepo.updateExtraLog)

	// Once DB recovers, the tracker must allow a subsequent trigger.
	accountRepo.mu.Lock()
	accountRepo.setSchedulableErr = nil
	accountRepo.mu.Unlock()
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()
	require.Len(t, accountRepo.setSchedulableLog, 1)
	require.False(t, accountRepo.setSchedulableLog[0].schedulable)
}

type panickingSetSchedulableAccountRepoStub struct {
	*overloadQuarantineAccountRepoStub
}

func (r *panickingSetSchedulableAccountRepoStub) SetSchedulable(_ context.Context, _ int64, _ bool) error {
	panic("simulated async panic")
}

func TestOpenAIOAuthOverloadQuarantine_AsyncPanicClearsRuntimeBlock(t *testing.T) {
	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.ConsecutiveOverloadLimit = 1
	cfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
	cfg.NotifyLarkEnabled = false

	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
	account := &Account{
		ID:          702,
		Name:        "codex-panic",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
	}
	repo := &panickingSetSchedulableAccountRepoStub{
		overloadQuarantineAccountRepoStub: newOverloadQuarantineAccountRepoStub(account),
	}
	svc := &OpenAIGatewayService{
		accountRepo:    repo,
		settingService: settingSvc,
	}
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, []byte(`{"error":{"code":"server_is_overloaded"}}`), "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()

	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account), "recovered async panic must clear the in-process bridge block")
}

type recordingRuntimeBlockerStub struct {
	mu         sync.Mutex
	clearedIDs []int64
}

func (b *recordingRuntimeBlockerStub) BlockAccountScheduling(*Account, time.Time, string) {}

func (b *recordingRuntimeBlockerStub) ClearAccountSchedulingBlock(accountID int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.clearedIDs = append(b.clearedIDs, accountID)
}

func (b *recordingRuntimeBlockerStub) snapshotClearedIDs() []int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]int64(nil), b.clearedIDs...)
}

func TestAdminService_ReEnablingSchedulableClearsRuntimeBlock(t *testing.T) {
	acc1 := &Account{ID: 801, Name: "codex-801", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: false}
	acc2 := &Account{ID: 802, Name: "codex-802", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: false}
	repo := newOverloadQuarantineAccountRepoStub(acc1, acc2)
	blocker := &recordingRuntimeBlockerStub{}
	adminSvc := &adminServiceImpl{
		accountRepo:    repo,
		runtimeBlocker: blocker,
	}

	// Disabling schedulable must not clear runtime block.
	_, err := adminSvc.SetAccountSchedulable(context.Background(), acc1.ID, false)
	require.NoError(t, err)
	require.Empty(t, blocker.snapshotClearedIDs())

	// Re-enabling schedulable=true clears runtime block immediately.
	updated, err := adminSvc.SetAccountSchedulable(context.Background(), acc1.ID, true)
	require.NoError(t, err)
	require.True(t, updated.Schedulable)
	require.Equal(t, []int64{801}, blocker.snapshotClearedIDs())

	// BulkUpdateAccounts with schedulable=false does not clear runtime block.
	falseVal := false
	_, err = adminSvc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{
		AccountIDs:  []int64{801, 802},
		Schedulable: &falseVal,
	})
	require.NoError(t, err)
	require.Equal(t, []int64{801}, blocker.snapshotClearedIDs())

	// BulkUpdateAccounts with schedulable=true clears runtime block for every updated account.
	trueVal := true
	bulkRes, err := adminSvc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{
		AccountIDs:  []int64{801, 802},
		Schedulable: &trueVal,
	})
	require.NoError(t, err)
	require.Equal(t, 2, bulkRes.Success)
	require.Equal(t, []int64{801, 801, 802}, blocker.snapshotClearedIDs())
}

func TestHandleErrorResponsePassthrough_PropagatesRequestedModelForExcludePattern(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.ConsecutiveOverloadLimit = 1
	cfg.ExcludeModelPatterns = []string{"luna"}
	cfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
	cfg.NotifyLarkEnabled = false

	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
	account := &Account{
		ID:          901,
		Name:        "codex-passthrough-exclude",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
		Credentials: map[string]any{
			"model_mapping": map[string]any{"gpt-luna-alias": "gpt-5.4"},
		},
	}
	accountRepo := newOverloadQuarantineAccountRepoStub(account)
	svc := &OpenAIGatewayService{
		accountRepo:    accountRepo,
		settingService: settingSvc,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	resp := &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}}
	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded."}}`)
	_ = svc.handleErrorResponsePassthrough(context.Background(), resp, c, account, []byte(`{"model":"gpt-luna-alias"}`), overloadBody)
	svc.waitOpenAIOAuthOverloadQuarantineAsync()

	require.Empty(t, accountRepo.setSchedulableLog, "requestedModel matching exclude_model_patterns must be excluded even when mapped to a non-matching canonicalModel")
}

func TestOpenAIOAuthOverloadQuarantine_GetAndSetLarkServiceConcurrentRaceFree(t *testing.T) {
	svc := &OpenAIGatewayService{}
	var wg sync.WaitGroup
	results := make([]*LarkService, 32)
	for i := 0; i < 32; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[idx] = svc.getLarkService()
		}()
	}
	wg.Wait()
	require.NotNil(t, results[0])
	for i := 1; i < len(results); i++ {
		require.Same(t, results[0], results[i], "concurrent getLarkService calls must converge to a single instance")
	}

	custom := NewLarkServiceWithHTTPClient(&http.Client{})
	for i := 0; i < 16; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			svc.SetLarkService(custom)
		}()
		go func() {
			defer wg.Done()
			_ = svc.getLarkService()
		}()
	}
	wg.Wait()
	require.Same(t, custom, svc.getLarkService())
}

func TestOpenAIOAuthOverloadQuarantine_AliasModelExcludedAcrossAllEntryPoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newFixture := func(t *testing.T) (*OpenAIGatewayService, *Account, *overloadQuarantineAccountRepoStub) {
		t.Helper()
		cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
		cfg.Enabled = true
		cfg.ConsecutiveOverloadLimit = 1
		cfg.ExcludeModelPatterns = []string{"luna"}
		cfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
		cfg.NotifyLarkEnabled = false
		settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
		account := &Account{
			ID:          951,
			Name:        "codex-alias-exclude",
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Schedulable: true,
		}
		accountRepo := newOverloadQuarantineAccountRepoStub(account)
		svc := &OpenAIGatewayService{
			accountRepo:    accountRepo,
			settingService: settingSvc,
		}
		return svc, account, accountRepo
	}

	sseFailedOverload := "event: response.failed\n" +
		"data: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_1\",\"status\":\"failed\",\"model\":\"gpt-5.4\",\"error\":{\"code\":\"server_is_overloaded\",\"message\":\"Our servers are currently overloaded.\"}}}\n\n"
	wsFailedOverload := []byte(`{"type":"response.failed","response":{"id":"resp_ws","status":"failed","model":"gpt-5.4","error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded."}}}`)
	ws529Overload := []byte(`{"type":"error","error":{"type":"overloaded_error","code":"server_is_overloaded","message":"Our servers are currently overloaded."}}`)
	httpOverloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded."}}`)

	t.Run("handleSSEToJSON excludes requested alias model", func(t *testing.T) {
		svc, account, repo := newFixture(t)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}}
		_, err := svc.handleSSEToJSON(resp, c, account, []byte(sseFailedOverload), "gpt-5-luna", "gpt-5.4")
		require.Error(t, err)
		svc.waitOpenAIOAuthOverloadQuarantineAsync()
		require.Empty(t, repo.setSchedulableLog)
	})

	t.Run("handlePassthroughSSEToJSON excludes requested alias model", func(t *testing.T) {
		svc, account, repo := newFixture(t)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}}
		_, err := svc.handlePassthroughSSEToJSON(resp, c, account, []byte(sseFailedOverload), "gpt-5-luna", "gpt-5.4")
		require.Error(t, err)
		svc.waitOpenAIOAuthOverloadQuarantineAsync()
		require.Empty(t, repo.setSchedulableLog)
	})

	t.Run("handleChatBufferedStreamingResponse and handleChatStreamingResponse exclude requested alias model", func(t *testing.T) {
		svc, account, repo := newFixture(t)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(sseFailedOverload)),
		}
		_, err := svc.handleChatBufferedStreamingResponse(resp, c, account, "gpt-5-luna", "gpt-5-luna", "gpt-5.4", time.Now())
		require.Error(t, err)
		svc.waitOpenAIOAuthOverloadQuarantineAsync()
		require.Empty(t, repo.setSchedulableLog)

		rec2 := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(rec2)
		c2.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		resp2 := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(sseFailedOverload)),
		}
		_, err = svc.handleChatStreamingResponse(resp2, c2, account, "gpt-5-luna", "gpt-5-luna", "gpt-5.4", time.Now(), 128)
		require.Error(t, err)
		svc.waitOpenAIOAuthOverloadQuarantineAsync()
		require.Empty(t, repo.setSchedulableLog)
	})

	t.Run("handleAnthropicBufferedStreamingResponse and handleAnthropicStreamingResponse exclude requested alias model", func(t *testing.T) {
		svc, account, repo := newFixture(t)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(sseFailedOverload)),
		}
		_, err := svc.handleAnthropicBufferedStreamingResponse(resp, c, account, "gpt-5-luna", "gpt-5-luna", "gpt-5.4", time.Now())
		require.Error(t, err)
		svc.waitOpenAIOAuthOverloadQuarantineAsync()
		require.Empty(t, repo.setSchedulableLog)

		rec2 := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(rec2)
		c2.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		resp2 := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(sseFailedOverload)),
		}
		_, err = svc.handleAnthropicStreamingResponse(resp2, c2, account, "gpt-5-luna", "gpt-5-luna", "gpt-5.4", time.Now())
		require.Error(t, err)
		svc.waitOpenAIOAuthOverloadQuarantineAsync()
		require.Empty(t, repo.setSchedulableLog)
	})

	t.Run("handleOpenAIWSFailureAccountSideEffects preserves ctx requestedModel on both 529 and 503 paths", func(t *testing.T) {
		svc, account, repo := newFixture(t)
		ctxWithAlias := withOpenAIRequestedModel(context.Background(), "gpt-5-luna")
		applied := svc.handleOpenAIWSFailureAccountSideEffects(ctxWithAlias, account, "gpt-5.4", http.Header{}, ws529Overload)
		require.True(t, applied)
		applied = svc.handleOpenAIWSFailureAccountSideEffects(ctxWithAlias, account, "gpt-5.4", http.Header{}, wsFailedOverload)
		require.True(t, applied)
		svc.waitOpenAIOAuthOverloadQuarantineAsync()
		require.Empty(t, repo.setSchedulableLog, "WS failure paths must preserve ctx requestedModel so alias matches exclude_model_patterns")

		// Non-excluded model on the same WS path MUST still trigger quarantine.
		ctxNormal := withOpenAIRequestedModel(context.Background(), "gpt-5.4")
		applied = svc.handleOpenAIWSFailureAccountSideEffects(ctxNormal, account, "gpt-5.4", http.Header{}, ws529Overload)
		require.True(t, applied)
		svc.waitOpenAIOAuthOverloadQuarantineAsync()
		require.Len(t, repo.setSchedulableLog, 1)
	})

	t.Run("failoverOpenAIUpstreamHTTPError falls back to gin requestedModel", func(t *testing.T) {
		svc, account, repo := newFixture(t)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		setOpenAIRequestedModelOnGinContext(c, "gpt-5-luna")
		resp := &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}}
		failoverErr := svc.failoverOpenAIUpstreamHTTPError(context.Background(), c, account, resp, httpOverloadBody, "overloaded", "gpt-5.4")
		require.NotNil(t, failoverErr)
		svc.waitOpenAIOAuthOverloadQuarantineAsync()
		require.Empty(t, repo.setSchedulableLog)
	})
}

type countingOpenAISchedulerStub struct {
	mu       sync.Mutex
	failures map[int64]int
	success  map[int64]int
}

func newCountingOpenAISchedulerStub() *countingOpenAISchedulerStub {
	return &countingOpenAISchedulerStub{
		failures: make(map[int64]int),
		success:  make(map[int64]int),
	}
}

func (s *countingOpenAISchedulerStub) Select(context.Context, OpenAIAccountScheduleRequest) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	return nil, OpenAIAccountScheduleDecision{}, nil
}

func (s *countingOpenAISchedulerStub) ReportResult(accountID int64, success bool, _ *int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if success {
		s.success[accountID]++
	} else {
		s.failures[accountID]++
	}
}

func (s *countingOpenAISchedulerStub) ReportSwitch() {}

func (s *countingOpenAISchedulerStub) SnapshotMetrics() OpenAIAccountSchedulerMetricsSnapshot {
	return OpenAIAccountSchedulerMetricsSnapshot{}
}

func (s *countingOpenAISchedulerStub) failureCount(accountID int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failures[accountID]
}

func TestOpenAIOAuthOverloadQuarantine_FeedStickyEscapeReportsOncePerAttempt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.FeedStickyEscape = true
	cfg.Enabled = false

	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, map[string]string{
		openAIAdvancedSchedulerSettingKey: "true",
	})
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)

	sched := newCountingOpenAISchedulerStub()
	svc := &OpenAIGatewayService{
		settingService:   settingSvc,
		rateLimitService: &RateLimitService{settingService: settingSvc},
		openaiScheduler:  sched,
	}
	svc.openaiSchedulerOnce.Do(func() {})

	acc1 := &Account{ID: 1101, Name: "oauth-1", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Schedulable: true}
	acc2 := &Account{ID: 1102, Name: "oauth-2", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Schedulable: true}
	overloadPayload := []byte(`{"type":"response.failed","response":{"status":"failed","error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded."}}}`)
	httpOverloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded."}}`)

	// 1. Mid-stream failure after output started: handleOpenAIStreamTerminalAccountSideEffects
	// reports 1 failure, then handler calls ReportOpenAIAccountScheduleResultWithModel(..., false, ...)
	// which MUST deduplicate so total failure count for acc1 is 1 (not 2).
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	ResetOpenAIOAuthAttemptScheduleFailure(c)

	svc.handleOpenAIStreamTerminalAccountSideEffects(c, acc1, overloadPayload, "overloaded", http.Header{}, "gpt-5.4")
	svc.ReportOpenAIAccountScheduleResultWithModel(c.Request.Context(), acc1, "gpt-5.4", "gpt-5.4", false, nil, errors.New("stream failed"))
	require.Equal(t, 1, sched.failureCount(acc1.ID), "post-output SSE failure must only report 1 EWMA failure sample")

	// 2. Switching to acc2 on next attempt: failure on acc2 must NOT be suppressed.
	ResetOpenAIOAuthAttemptScheduleFailure(c)
	svc.ReportOpenAIAccountScheduleResultWithModel(c.Request.Context(), acc2, "gpt-5.4", "gpt-5.4", false, nil, errors.New("network error"))
	require.Equal(t, 1, sched.failureCount(acc2.ID), "subsequent attempt on another account must still report failure")

	// 3. WS bridge / passthrough AfterTurn: handleOpenAIWSFailureAccountSideEffects reports once,
	// then AfterTurn calls ReportOpenAIAccountScheduleResultWithModel(wsAttemptCtx, ..., false, ...)
	// which MUST deduplicate so total count increments by 1 (not 2).
	ResetOpenAIOAuthAttemptScheduleFailure(c)
	wsAttemptCtx := WithOpenAIOAuthAttemptScheduleTracker(context.Background(), c)
	applied := svc.handleOpenAIWSFailureAccountSideEffects(wsAttemptCtx, acc1, "gpt-5.4", http.Header{}, overloadPayload)
	require.True(t, applied)
	svc.ReportOpenAIAccountScheduleResultWithModel(wsAttemptCtx, acc1, "gpt-5.4", "gpt-5.4", false, nil)
	require.Equal(t, 2, sched.failureCount(acc1.ID), "WS AfterTurn must only report 1 EWMA failure sample per turn")

	// 4. ForwardAlphaSearch 503 server_is_overloaded marks ScheduleFailureReported=true
	// and deduplicates handler reporting so total failure count increments by 1 (not 2).
	svc.httpUpstream = &overloadStubHTTPUpstream{
		statusCode: http.StatusServiceUnavailable,
		body:       string(httpOverloadBody),
	}
	acc1.Credentials = map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-account"}
	ResetOpenAIOAuthAttemptScheduleFailure(c)
	_, alphaErr := svc.ForwardAlphaSearch(c.Request.Context(), c, acc1, []byte(`{"model":"gpt-5.4","commands":{"search_query":[{"q":"test"}]}}`))
	var alphaFailover *UpstreamFailoverError
	require.ErrorAs(t, alphaErr, &alphaFailover)
	require.True(t, alphaFailover.ScheduleFailureReported)
	require.False(t, alphaFailover.ShouldReportAccountScheduleFailure())
	// Even if a caller bypasses ShouldReportAccountScheduleFailure and invokes
	// ReportOpenAIAccountScheduleResultWithModel with the attempt ctx, dedup still prevents double-counting.
	svc.ReportOpenAIAccountScheduleResultWithModel(c.Request.Context(), acc1, "gpt-5.4", "gpt-5.4", false, nil, alphaErr)
	require.Equal(t, 3, sched.failureCount(acc1.ID), "ForwardAlphaSearch capacity shed must only report 1 EWMA failure sample")

	// 5. openAIOAuthCapacityShedScheduleFailureReported helper accurately marks failover errors
	// for Images/Embeddings/AlphaSearch paths.
	require.True(t, svc.openAIOAuthCapacityShedScheduleFailureReported(context.Background(), acc1, httpOverloadBody))
	apiKeyAcc := &Account{ID: 1103, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	require.False(t, svc.openAIOAuthCapacityShedScheduleFailureReported(context.Background(), apiKeyAcc, httpOverloadBody))
}

type overloadStubHTTPUpstream struct {
	HTTPUpstream
	statusCode int
	body       string
}

func (u *overloadStubHTTPUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	return &http.Response{
		StatusCode: u.statusCode,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(u.body)),
	}, nil
}

func TestOpenAIOAuthOverloadQuarantine_ManualReEnableCanReQuarantineWithinAlertCooldown(t *testing.T) {
	var cardCount atomic.Int32
	larkServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cardCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer larkServer.Close()

	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.ConsecutiveOverloadLimit = 2
	cfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
	cfg.NotifyLarkEnabled = true
	cfg.AlertCooldownMinutes = 60

	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
	cfgCached := *cfg
	cfgCached.NotifyLarkWebhookURL = larkServer.URL + "/open-apis/bot/v2/hook/re-enable-test-token-123456"
	settingSvc.storeOpenAIOAuthOverloadQuarantineCache(cfgCached, time.Hour)

	account := &Account{
		ID:          1201,
		Name:        "codex-reenable-acc",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
	}
	accountRepo := newOverloadQuarantineAccountRepoStub(account)
	svc := &OpenAIGatewayService{
		accountRepo:    accountRepo,
		settingService: settingSvc,
	}
	svc.SetLarkService(NewLarkServiceWithHTTPClient(larkServer.Client()))

	now := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
	svc.getOpenAIOAuthOverloadQuarantineTracker().nowFunc = func() time.Time { return now }

	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded."}}`)

	// First wave triggers quarantine + 1 Lark card.
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()
	require.Len(t, accountRepo.setSchedulableLog, 1)
	require.Equal(t, int32(1), cardCount.Load())

	// Admin manually re-enables account 5 minutes later (well inside 60-min alert_cooldown_minutes).
	now = now.Add(5 * time.Minute)
	svc.ClearAccountSchedulingBlock(account.ID)

	// Fresh overloads MUST immediately re-quarantine the account, while Lark alerts remain throttled!
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()
	require.Len(t, accountRepo.setSchedulableLog, 2, "manual re-enable must allow immediate re-quarantine even within alert_cooldown_minutes")
	require.Equal(t, int32(1), cardCount.Load(), "Lark notification must remain throttled by alert_cooldown_minutes")
}

func TestOpenAIOAuthOverloadQuarantine_URLValidationMaskingAndTokenSanitization(t *testing.T) {
	// P2-6: trailing dot hostnames and IPv6 Zone IDs must be rejected.
	badURLs := []string{
		"https://localhost./open-apis/bot/v2/hook/abc",
		"https://metadata.google.internal./computeMetadata/v1/",
		"https://[fe80::1%25eth0]/open-apis/bot/v2/hook/abc",
		"https://[fe80::1%eth0]/open-apis/bot/v2/hook/abc",
	}
	for _, raw := range badURLs {
		_, err := ValidateLarkWebhookURL(raw)
		require.Error(t, err, "expected ValidateLarkWebhookURL to reject %q", raw)
	}

	// Nit 8: maskSecretToken fully masks tokens <= 12 runes, and partially masks > 12 runes.
	require.Equal(t, "****", maskSecretToken("123456789012"))
	require.Equal(t, "1234****0123", maskSecretToken("1234567890123"))

	// Nit 9: SanitizeLarkWebhookError strips bare secret token even if only the token appears in error text.
	secretToken := "secret-token-abcdef-987654"
	rawWebhook := "https://open.feishu.cn/open-apis/bot/v2/hook/" + secretToken
	sanitized := SanitizeLarkWebhookError(errors.New("lark rejected hook token "+secretToken+" with 403"), rawWebhook)
	require.NotContains(t, sanitized, secretToken)
	require.Contains(t, sanitized, "secr****7654")
}

func TestOpenAIOAuthOverloadQuarantine_TrackerInitAndClearBlockConcurrentRaceFree(t *testing.T) {
	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.Action = OpenAIOAuthOverloadActionShadow
	cfg.NotifyLarkEnabled = false
	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)

	account := &Account{
		ID:          1301,
		Name:        "codex-concurrent-tracker-init",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
	}

	// Run multiple rounds on brand-new OpenAIGatewayService instances (where
	// openaiOAuthOverloadTracker starts nil) to exercise first-init vs
	// ClearAccountSchedulingBlock interleavings under -race.
	for round := 0; round < 8; round++ {
		svc := &OpenAIGatewayService{
			settingService: settingSvc,
		}
		const workers = 16
		trackers := make([]*openAIOAuthOverloadQuarantineTracker, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			idx := i
			wg.Add(3)
			go func() {
				defer wg.Done()
				svc.ClearAccountSchedulingBlock(account.ID)
			}()
			go func() {
				defer wg.Done()
				trackers[idx] = svc.getOpenAIOAuthOverloadQuarantineTracker()
			}()
			go func() {
				defer wg.Done()
				svc.observeOpenAIOAuthOverloadSuccess(context.Background(), account, "gpt-5.4", "gpt-5.4")
			}()
		}
		wg.Wait()
		require.NotNil(t, trackers[0])
		for i := 1; i < len(trackers); i++ {
			require.Same(t, trackers[0], trackers[i], "all goroutines must observe the same tracker instance")
		}
	}
}

func TestOpenAIOAuthOverloadQuarantine_SetSchedulableFailurePreservesWindowAndRetriggersOnNextOverload(t *testing.T) {
	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.WindowSeconds = 180
	cfg.MinSamples = 3
	cfg.OverloadRateThreshold = 0.5
	cfg.ConsecutiveOverloadLimit = 0
	cfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
	cfg.NotifyLarkEnabled = false

	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
	account := &Account{
		ID:          1401,
		Name:        "codex-rollback-preserve-window",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
	}
	accountRepo := newOverloadQuarantineAccountRepoStub(account)
	accountRepo.setSchedulableErr = errors.New("postgres transient timeout")

	svc := &OpenAIGatewayService{
		accountRepo:    accountRepo,
		settingService: settingSvc,
	}
	now := time.Date(2026, 12, 9, 16, 0, 0, 0, time.UTC)
	svc.getOpenAIOAuthOverloadQuarantineTracker().nowFunc = func() time.Time { return now }

	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded."}}`)

	// Build 3 samples (1 ok + 2 overloaded = 66.7% >= 50%, meets MinSamples=3).
	svc.ReportOpenAIAccountScheduleResultWithModel(context.Background(), account, "gpt-5.4", "gpt-5.4", true, nil)
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()

	// DB SetSchedulable(false) failed: runtime block MUST be cleared, and DB log remains empty.
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account), "failed SetSchedulable rollback must release in-process runtime block")
	accountRepo.mu.Lock()
	require.Empty(t, accountRepo.setSchedulableLog)
	accountRepo.setSchedulableErr = nil
	accountRepo.mu.Unlock()

	// Verify window samples were preserved (not cleared by rollback): just 1 more overload
	// (3/4 = 75% >= 50%) must immediately re-trigger SetSchedulable(false) without needing
	// to rebuild MinSamples=3 from scratch.
	now = now.Add(5 * time.Second)
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()

	accountRepo.mu.Lock()
	require.Len(t, accountRepo.setSchedulableLog, 1, "rollback must preserve sliding-window samples so next overload immediately re-triggers after DB recovery")
	require.Equal(t, account.ID, accountRepo.setSchedulableLog[0].id)
	require.False(t, accountRepo.setSchedulableLog[0].schedulable)
	accountRepo.mu.Unlock()
}

func TestExtractAccountCodexWeeklyUsedPercentAndFormat(t *testing.T) {
	cases := []struct {
		name  string
		extra map[string]any
		want  string
	}{
		{
			name:  "nil extra returns dash",
			extra: nil,
			want:  "-",
		},
		{
			name:  "empty extra returns dash",
			extra: map[string]any{},
			want:  "-",
		},
		{
			name: "codex_7d_used_percent preferred over primary",
			extra: map[string]any{
				"codex_7d_used_percent":      43.0,
				"codex_primary_used_percent": 88.0,
			},
			want: "43%",
		},
		{
			name: "codex_7d_used_percent zero does not fallback to primary",
			extra: map[string]any{
				"codex_7d_used_percent":      0,
				"codex_primary_used_percent": 75.0,
			},
			want: "0%",
		},
		{
			name: "codex_7d_used_percent decimal preserves one decimal place",
			extra: map[string]any{
				"codex_7d_used_percent": 43.54,
			},
			want: "43.5%",
		},
		{
			name: "codex_7d_used_percent string with percent sign",
			extra: map[string]any{
				"codex_7d_used_percent": "62%",
			},
			want: "62%",
		},
		{
			name: "codex_7d_used_percent json.Number",
			extra: map[string]any{
				"codex_7d_used_percent": json.Number("91.5"),
			},
			want: "91.5%",
		},
		{
			name: "fallback to codex_primary_used_percent when 7d absent",
			extra: map[string]any{
				"codex_primary_used_percent": 57.0,
			},
			want: "57%",
		},
		{
			name: "fallback to codex_primary_used_percent when 7d invalid",
			extra: map[string]any{
				"codex_7d_used_percent":      "invalid",
				"codex_primary_used_percent": 31.2,
			},
			want: "31.2%",
		},
		{
			name: "clamps values above 100",
			extra: map[string]any{
				"codex_7d_used_percent": 115.0,
			},
			want: "100%",
		},
		{
			name: "negative values ignored",
			extra: map[string]any{
				"codex_7d_used_percent":      -5.0,
				"codex_primary_used_percent": -1.0,
			},
			want: "-",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractAccountCodexWeeklyUsedPercent(tc.extra)
			require.Equal(t, tc.want, formatWeeklyUsedPercent(got))
		})
	}
}

func TestFormatAccountProxySummary_LockedExitIPAndNoCredentialLeak(t *testing.T) {
	proxyID := int64(88)
	cases := []struct {
		name    string
		account *Account
		want    string
	}{
		{
			name:    "nil account",
			account: nil,
			want:    "无代理",
		},
		{
			name:    "no proxy",
			account: &Account{ID: 1},
			want:    "无代理",
		},
		{
			name:    "unresolved proxy id",
			account: &Account{ID: 1, ProxyID: &proxyID},
			want:    "Proxy #88 (未解析地址)",
		},
		{
			name: "locked exit ip at end of gateway username",
			account: &Account{
				ID: 1,
				Proxy: &Proxy{
					Name:     "proxy-east-01",
					Host:     "gateway.example.com",
					Port:     22228,
					Username: "cust-demo-zone-static-ip-203.0.113.10",
					Password: "proxy-secret-password-abc",
				},
			},
			want: "proxy-east-01 (203.0.113.10)",
		},
		{
			name: "locked exit ip followed by session parameter",
			account: &Account{
				ID: 1,
				Proxy: &Proxy{
					Name:     "proxy-west-02",
					Host:     "superproxy.example.net",
					Port:     10001,
					Username: "user-demo-country-us-ip-198.51.100.42-session-99",
					Password: "another-secret-password",
				},
			},
			want: "proxy-west-02 (198.51.100.42)",
		},
		{
			name: "case-insensitive -IP- marker with underscore delimiter",
			account: &Account{
				ID: 1,
				Proxy: &Proxy{
					Name:     "proxy-jp-03",
					Host:     "superproxy.example.net",
					Port:     10001,
					Username: "user-demo-IP-192.0.2.15_sticky",
					Password: "secret-password-123",
				},
			},
			want: "proxy-jp-03 (192.0.2.15)",
		},
		{
			name: "multiple -ip- segments skips invalid first candidate",
			account: &Account{
				ID: 1,
				Proxy: &Proxy{
					Name:     "proxy-multi-04",
					Host:     "gateway.example.com",
					Port:     22228,
					Username: "user-ip-999.1.2.3-ip-203.0.113.25-zone-a",
					Password: "secret-password-456",
				},
			},
			want: "proxy-multi-04 (203.0.113.25)",
		},
		{
			name: "unnamed proxy with locked exit ip",
			account: &Account{
				ID: 1,
				Proxy: &Proxy{
					Host:     "gateway.example.com",
					Port:     22228,
					Username: "user-demo-ip-203.0.113.77",
					Password: "secret-password-789",
				},
			},
			want: "203.0.113.77",
		},
		{
			name: "username without -ip- keeps host:port",
			account: &Account{
				ID: 1,
				Proxy: &Proxy{
					Name:     "jp-tokyo-01",
					Host:     "198.51.100.7",
					Port:     8443,
					Username: "plain-user-vip-203.0.113.10",
					Password: "secret-password-plain",
				},
			},
			want: "jp-tokyo-01 (198.51.100.7:8443)",
		},
		{
			name: "invalid ipv4 after -ip- falls back to host:port",
			account: &Account{
				ID: 1,
				Proxy: &Proxy{
					Name:     "proxy-fallback-01",
					Host:     "gateway.example.com",
					Port:     22228,
					Username: "user-demo-ip-203.0.113.10.99",
					Password: "secret-password-invalid-1",
				},
			},
			want: "proxy-fallback-01 (gateway.example.com:22228)",
		},
		{
			name: "alphanumeric suffix on ipv4 falls back to host:port",
			account: &Account{
				ID: 1,
				Proxy: &Proxy{
					Name:     "proxy-fallback-02",
					Host:     "gateway.example.com",
					Port:     22228,
					Username: "user-demo-ip-203.0.113.10abc",
					Password: "secret-password-invalid-2",
				},
			},
			want: "proxy-fallback-02 (gateway.example.com:22228)",
		},
		{
			name: "unspecified 0.0.0.0 falls back to host:port",
			account: &Account{
				ID: 1,
				Proxy: &Proxy{
					Name:     "proxy-fallback-03",
					Host:     "gateway.example.com",
					Port:     22228,
					Username: "user-demo-ip-0.0.0.0",
					Password: "secret-password-invalid-3",
				},
			},
			want: "proxy-fallback-03 (gateway.example.com:22228)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatAccountProxySummary(tc.account)
			require.Equal(t, tc.want, got)
			if tc.account != nil && tc.account.Proxy != nil {
				if tc.account.Proxy.Password != "" {
					require.NotContains(t, got, tc.account.Proxy.Password)
				}
				if tc.account.Proxy.Username != "" {
					require.NotContains(t, got, tc.account.Proxy.Username)
				}
			}
		})
	}
}

func TestBuildOpenAIOAuthOverloadQuarantineCard_CompactLayoutWeeklyUsageAndLockedIP(t *testing.T) {
	until := time.Date(2026, 12, 15, 8, 30, 0, 0, time.UTC)
	used43 := 43.0

	t.Run("disable_schedulable card is compact and includes weekly usage and locked exit ip", func(t *testing.T) {
		card := buildOpenAIOAuthOverloadQuarantineCard(&OpenAIOAuthOverloadQuarantineNotifyInfo{
			AccountID:         777,
			AccountName:       "codex-demo-777",
			ProxySummary:      "proxy-east-01 (203.0.113.10)",
			WeeklyUsedPercent: &used43,
			Action:            OpenAIOAuthOverloadActionDisableSchedulable,
			TriggerMode:       "overload_rate",
			OverloadedCount:   5,
			TotalSamples:      20,
			OverloadRate:      0.25,
			ConsecutiveCount:  3,
			WindowSeconds:     180,
			QuarantineUntil:   until,
			QuarantineCount:   2,
			Reason:            "mode=overload_rate window=180s overloaded=5/20 (25.0%)",
		})

		header, ok := card["header"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "red", header["template"])
		titleObj, ok := header["title"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "[熔断] Codex 过载已停调度静置 · codex-demo-777", titleObj["content"])
		subtitleObj, ok := header["subtitle"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "ID 777 · 第 2 次静置", subtitleObj["content"])

		elements, ok := card["elements"].([]any)
		require.True(t, ok)
		require.Len(t, elements, 1, "card should contain only the single compact fields div without redundant blocks or boilerplate footer")
		divElem, ok := elements[0].(map[string]any)
		require.True(t, ok)
		fields, ok := divElem["fields"].([]any)
		require.True(t, ok)
		require.Len(t, fields, 6)

		raw, err := json.Marshal(card)
		require.NoError(t, err)
		cardJSON := string(raw)
		require.Contains(t, cardJSON, "**周用量 (7d)**\\n43%")
		require.Contains(t, cardJSON, "**代理**\\nproxy-east-01 (203.0.113.10)")
		require.Contains(t, cardJSON, "**今日实际用量 (账号计费)**\\n-")
		require.Contains(t, cardJSON, "**近 7 天用量 (账号计费)**\\n-")
		require.Contains(t, cardJSON, "**过载窗口 (180s)**\\n5 / 20 (25.0%) · 连续 3 次")
		require.Contains(t, cardJSON, "**静置至**\\n2026-12-15T08:30:00Z")
		require.NotContains(t, cardJSON, "触发原因")
		require.NotContains(t, cardJSON, "mode=overload_rate")
		require.NotContains(t, cardJSON, "sub2api codex oauth overload quarantine")
	})

	t.Run("shadow card renders dash when weekly usage missing", func(t *testing.T) {
		card := buildOpenAIOAuthOverloadQuarantineCard(&OpenAIOAuthOverloadQuarantineNotifyInfo{
			AccountID:       888,
			AccountName:     "codex-shadow-888",
			ProxySummary:    "proxy-west-02 (198.51.100.42:10001)",
			Action:          OpenAIOAuthOverloadActionShadow,
			OverloadedCount: 4,
			TotalSamples:    20,
			OverloadRate:    0.20,
			WindowSeconds:   180,
			QuarantineUntil: until,
		})

		header, ok := card["header"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "orange", header["template"])
		titleObj, ok := header["title"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "[SHADOW] Codex 过载观察 · codex-shadow-888", titleObj["content"])
		subtitleObj, ok := header["subtitle"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "ID 888", subtitleObj["content"])

		raw, err := json.Marshal(card)
		require.NoError(t, err)
		cardJSON := string(raw)
		require.Contains(t, cardJSON, "**周用量 (7d)**\\n-")
		require.Contains(t, cardJSON, "**预计静置至**\\n2026-12-15T08:30:00Z")
	})
}

func TestOpenAIOAuthOverloadQuarantine_LarkCardHydratesLockedExitIPAndPrimaryFallbackWithoutLeakingSecrets(t *testing.T) {
	var lastCardBody atomic.Value
	larkServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		lastCardBody.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer larkServer.Close()

	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.ConsecutiveOverloadLimit = 1
	cfg.Action = OpenAIOAuthOverloadActionShadow
	cfg.NotifyLarkEnabled = true

	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
	cfgCached := *cfg
	cfgCached.NotifyLarkWebhookURL = larkServer.URL + "/open-apis/bot/v2/hook/hydration-test-token-123456"
	settingSvc.storeOpenAIOAuthOverloadQuarantineCache(cfgCached, time.Hour)

	proxyID := int64(55)
	// Full account persisted in DB has gateway proxy with locked exit IP + codex_primary_used_percent fallback.
	persistedAccount := &Account{
		ID:          1501,
		Name:        "codex-hydrated-1501",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
		ProxyID:     &proxyID,
		Proxy: &Proxy{
			ID:       proxyID,
			Name:     "proxy-locked-55",
			Host:     "gateway.example.com",
			Port:     22228,
			Username: "cust-demo-zone-res-ip-203.0.113.55",
			Password: "super-secret-proxy-password-xyz",
		},
		Extra: map[string]any{
			"codex_primary_used_percent": 68.5,
		},
	}
	// Request-path snapshot only carries ProxyID without Proxy or Extra (e.g. partial projection).
	requestSnapshot := &Account{
		ID:          1501,
		Name:        "codex-hydrated-1501",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
		ProxyID:     &proxyID,
	}

	accountRepo := newOverloadQuarantineAccountRepoStub(persistedAccount)
	svc := &OpenAIGatewayService{
		accountRepo:    accountRepo,
		settingService: settingSvc,
	}
	svc.SetLarkService(NewLarkServiceWithHTTPClient(larkServer.Client()))

	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded."}}`)
	svc.handleOpenAIAccountUpstreamError(context.Background(), requestSnapshot, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()

	cardText, _ := lastCardBody.Load().(string)
	require.Contains(t, cardText, "68.5%")
	require.Contains(t, cardText, "proxy-locked-55 (203.0.113.55)")
	require.NotContains(t, cardText, "gateway.example.com")
	require.NotContains(t, cardText, "cust-demo-zone-res")
	require.NotContains(t, cardText, "super-secret-proxy-password-xyz")
}

func TestOpenAIOAuthRouteRateLimitExceeded_DetectionAndOrdinary429Isolation(t *testing.T) {
	routeLimitBody := []byte(`{"detail":"Rate limit exceeded","error":{"code":"route_rate_limit_exceeded","message":"Rate limit exceeded"}}`)
	require.True(t, isOpenAIRouteRateLimitExceeded(http.StatusTooManyRequests, "", routeLimitBody))
	require.True(t, isOpenAIRouteRateLimitExceeded(http.StatusTooManyRequests, "", []byte(`{"type":"response.failed","response":{"error":{"code":"route_rate_limit_exceeded","message":"Rate limit exceeded"}}}`)))
	require.True(t, isOpenAIRouteRateLimitExceeded(http.StatusTooManyRequests, "", []byte(`{"error":{"code":"ROUTE_RATE_LIMIT_EXCEEDED"}}`)))
	require.True(t, isOpenAIRouteRateLimitExceeded(http.StatusTooManyRequests, "", []byte(`{"detail":{"code":"route_rate_limit_exceeded"}}`)))
	require.True(t, isOpenAIRouteRateLimitExceeded(http.StatusTooManyRequests, "", []byte(`{"error":{"message":"hit route_rate_limit_exceeded on route"}}`)))
	require.True(t, isOpenAIRouteRateLimitExceeded(http.StatusTooManyRequests, "route_rate_limit_exceeded", nil))
	require.True(t, isOpenAIRouteRateLimitExceeded(http.StatusTooManyRequests, "", []byte(`plain text route_rate_limit_exceeded`)))

	// Ordinary 429 responses must NOT be misclassified.
	require.False(t, isOpenAIRouteRateLimitExceeded(http.StatusTooManyRequests, "", []byte(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"Rate limit reached"}}`)))
	require.False(t, isOpenAIRouteRateLimitExceeded(http.StatusTooManyRequests, "", []byte(`{"detail":"Rate limit exceeded"}`)))
	require.False(t, isOpenAIRouteRateLimitExceeded(http.StatusTooManyRequests, "", []byte(`{"error":{"message":"Concurrency limit exceeded"}}`)))

	// Non-429 status must NOT be classified as 429 route_rate_limit_exceeded.
	require.False(t, isOpenAIRouteRateLimitExceeded(http.StatusBadRequest, "", routeLimitBody))
	require.False(t, isOpenAIRouteRateLimitExceeded(http.StatusServiceUnavailable, "", routeLimitBody))
	require.False(t, isOpenAIRouteRateLimitExceeded(http.StatusInternalServerError, "", routeLimitBody))
}

func TestOpenAIOAuthRouteRateLimitExceeded_LegacyConfigCompatibilityAndToggle(t *testing.T) {
	// Legacy JSON stored in DB before include_route_rate_limit_exceeded existed must default to true.
	legacyJSON := `{"oauth_same_account_retry_max":0,"feed_sticky_escape":false,"enabled":true,"window_seconds":180,"min_samples":5,"overload_rate_threshold":0.2,"consecutive_overload_limit":2,"exclude_model_patterns":["luna"],"quarantine_hours":36,"action":"shadow","notify_lark_enabled":false,"alert_cooldown_minutes":30}`
	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, nil, map[string]string{
		SettingKeyOpenAIOAuthOverloadQuarantineSettings: legacyJSON,
	})
	got, err := settingSvc.GetOpenAIOAuthOverloadQuarantineSettings(context.Background())
	require.NoError(t, err)
	require.True(t, got.IncludeRouteRateLimitExceeded, "legacy config without include_route_rate_limit_exceeded must default to enabled")

	routeLimitBody := []byte(`{"detail":"Rate limit exceeded","error":{"code":"route_rate_limit_exceeded","message":"Rate limit exceeded"}}`)
	oauthAcc := &Account{ID: 1601, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Name: "codex-legacy-1601", Schedulable: true}
	svc := &OpenAIGatewayService{settingService: settingSvc}

	failoverErr := svc.newOpenAIAccountFailoverError(oauthAcc, http.StatusTooManyRequests, nil, routeLimitBody, "Rate limit exceeded", false, false)
	require.True(t, failoverErr.RequestScopedTransient)
	require.False(t, failoverErr.RetryableOnSameAccount)
	require.NotNil(t, failoverErr.SameAccountRetryMaxOverride)
	require.Equal(t, 0, *failoverErr.SameAccountRetryMaxOverride)

	// Explicitly disabling include_route_rate_limit_exceeded falls back to ordinary 429 behavior.
	disabledCfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	disabledCfg.OAuthSameAccountRetryMax = 0
	disabledCfg.Enabled = true
	disabledCfg.ConsecutiveOverloadLimit = 1
	disabledCfg.IncludeRouteRateLimitExceeded = false
	disabledCfg.NotifyLarkEnabled = false
	disabledSettingSvc := newTestSettingServiceWithOverloadQuarantine(t, disabledCfg, nil)
	disabledRepo := newOverloadQuarantineAccountRepoStub(oauthAcc)
	disabledSvc := &OpenAIGatewayService{
		accountRepo:    disabledRepo,
		settingService: disabledSettingSvc,
	}

	disabledSvc.handleOpenAIAccountUpstreamError(context.Background(), oauthAcc, http.StatusTooManyRequests, nil, routeLimitBody, "gpt-5.4")
	disabledSvc.waitOpenAIOAuthOverloadQuarantineAsync()
	require.Empty(t, disabledRepo.setSchedulableLog)
	st := disabledSvc.getOpenAIOAuthOverloadQuarantineTracker().stateFor(oauthAcc.ID)
	require.Zero(t, st.overloadedCount)
	require.Zero(t, st.routeRateLimitCount)

	disabledFailover := disabledSvc.newOpenAIAccountFailoverError(oauthAcc, http.StatusTooManyRequests, nil, routeLimitBody, "Rate limit exceeded", false, false)
	require.False(t, disabledFailover.RequestScopedTransient)
	require.True(t, disabledFailover.RetryableOnSameAccount)
	require.Nil(t, disabledFailover.SameAccountRetryMaxOverride)
}

func TestOpenAIOAuthRouteRateLimitExceeded_SameAccountRetryMaxFailoverAndIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	routeLimitBody := []byte(`{"detail":"Rate limit exceeded","error":{"code":"route_rate_limit_exceeded","message":"Rate limit exceeded"}}`)
	ordinary429Body := []byte(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"Rate limit reached"}}`)
	sseRouteLimitPayload := []byte(`{"type":"error","error":{"type":"rate_limit_error","code":"route_rate_limit_exceeded","message":"Rate limit exceeded"}}`)

	for _, retryMax := range []int{-1, 0, 1} {
		t.Run(fmt.Sprintf("oauth_same_account_retry_max=%d", retryMax), func(t *testing.T) {
			cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
			cfg.OAuthSameAccountRetryMax = retryMax
			cfg.FeedStickyEscape = true
			settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
			svc := &OpenAIGatewayService{
				cfg:            &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}},
				settingService: settingSvc,
			}

			oauthAcc := &Account{ID: 1701, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Name: "codex-1701"}
			apiKeyAcc := &Account{ID: 1702, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Name: "apikey-1702"}
			grokOAuthAcc := &Account{ID: 1703, Platform: PlatformGrok, Type: AccountTypeOAuth, Name: "grok-1703"}

			// 1. HTTP passthrough failover path
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			httpErr := svc.handleFailoverErrorResponsePassthrough(
				context.Background(),
				&http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}},
				c, oauthAcc, []byte(`{"model":"gpt-5.4"}`), routeLimitBody,
			)
			var httpFailover *UpstreamFailoverError
			require.ErrorAs(t, httpErr, &httpFailover)
			require.True(t, httpFailover.RequestScopedTransient)
			require.True(t, httpFailover.ScheduleFailureReported)
			switch retryMax {
			case -1:
				require.True(t, httpFailover.RetryableOnSameAccount)
				require.Nil(t, httpFailover.SameAccountRetryMaxOverride)
			case 0:
				require.False(t, httpFailover.RetryableOnSameAccount)
				require.NotNil(t, httpFailover.SameAccountRetryMaxOverride)
				require.Equal(t, 0, *httpFailover.SameAccountRetryMaxOverride)
			case 1:
				require.True(t, httpFailover.RetryableOnSameAccount)
				require.NotNil(t, httpFailover.SameAccountRetryMaxOverride)
				require.Equal(t, 1, *httpFailover.SameAccountRetryMaxOverride)
				require.Zero(t, httpFailover.SameAccountRetryMax)
			}

			// 2. SSE / WS stream failover path
			streamFailover := svc.newOpenAIStreamFailoverErrorWithModel(nil, oauthAcc, true, "req-sse-rrl", sseRouteLimitPayload, "Rate limit exceeded", "gpt-5.4", http.Header{})
			require.True(t, streamFailover.RequestScopedTransient)
			switch retryMax {
			case -1:
				require.True(t, streamFailover.RetryableOnSameAccount)
				require.Nil(t, streamFailover.SameAccountRetryMaxOverride)
			case 0:
				require.False(t, streamFailover.RetryableOnSameAccount)
				require.NotNil(t, streamFailover.SameAccountRetryMaxOverride)
				require.Equal(t, 0, *streamFailover.SameAccountRetryMaxOverride)
			case 1:
				require.True(t, streamFailover.RetryableOnSameAccount)
				require.NotNil(t, streamFailover.SameAccountRetryMaxOverride)
				require.Equal(t, 1, *streamFailover.SameAccountRetryMaxOverride)
			}

			// 3. WS rate-limit failover helper
			wsFailover := svc.newOpenAIWSRateLimitFailoverError(oauthAcc, http.Header{}, routeLimitBody, "Rate limit exceeded")
			require.True(t, wsFailover.RequestScopedTransient)
			if retryMax == 0 {
				require.False(t, wsFailover.RetryableOnSameAccount)
				require.NotNil(t, wsFailover.SameAccountRetryMaxOverride)
				require.Equal(t, 0, *wsFailover.SameAccountRetryMaxOverride)
			}

			// 4. Ordinary 429 on OpenAI OAuth must NOT be overridden by oauth_same_account_retry_max=0.
			ordinaryFailover := svc.newOpenAIAccountFailoverError(oauthAcc, http.StatusTooManyRequests, nil, ordinary429Body, "Rate limit reached", false, false)
			require.False(t, ordinaryFailover.RequestScopedTransient)
			require.True(t, ordinaryFailover.RetryableOnSameAccount)
			require.Nil(t, ordinaryFailover.SameAccountRetryMaxOverride)
			require.False(t, ordinaryFailover.ScheduleFailureReported)

			// 5. Non-OAuth accounts must remain unaffected.
			apiKeyFailover := svc.newOpenAIAccountFailoverError(apiKeyAcc, http.StatusTooManyRequests, nil, routeLimitBody, "Rate limit exceeded", false, false)
			require.False(t, apiKeyFailover.RequestScopedTransient)
			require.Nil(t, apiKeyFailover.SameAccountRetryMaxOverride)

			grokFailover := svc.newOpenAIAccountFailoverError(grokOAuthAcc, http.StatusTooManyRequests, nil, routeLimitBody, "Rate limit exceeded", false, false)
			require.False(t, grokFailover.RequestScopedTransient)
			require.Nil(t, grokFailover.SameAccountRetryMaxOverride)
		})
	}
}

func TestOpenAIOAuthRouteRateLimitExceeded_SlidingWindowQuarantineExcludeAndAlert(t *testing.T) {
	var receivedCard atomic.Value
	larkServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		receivedCard.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer larkServer.Close()

	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.WindowSeconds = 180
	cfg.MinSamples = 5
	cfg.OverloadRateThreshold = 0.60
	cfg.ConsecutiveOverloadLimit = 0
	cfg.ExcludeModelPatterns = []string{"luna"}
	cfg.QuarantineHours = 36
	cfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
	cfg.NotifyLarkEnabled = true
	cfg.AlertCooldownMinutes = 30

	globalLarkCfg, err := json.Marshal(&OpsLarkNotificationConfig{
		Enabled:    true,
		Mode:       "webhook",
		WebhookURL: larkServer.URL + "/hook/route-limit-secret-token-9999",
	})
	require.NoError(t, err)

	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, map[string]string{
		SettingKeyOpsLarkNotificationConfig: string(globalLarkCfg),
	})

	used52 := 52.0
	account := &Account{
		ID:          1801,
		Name:        "codex-rrl-1801",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
		Proxy:       &Proxy{ID: 8, Name: "sg-01", Host: "198.51.100.8", Port: 8443},
		Extra: map[string]any{
			"codex_7d_used_percent": used52,
		},
	}
	accountRepo := newOverloadQuarantineAccountRepoStub(account)
	svc := &OpenAIGatewayService{
		accountRepo:    accountRepo,
		settingService: settingSvc,
	}
	svc.SetLarkService(NewLarkServiceWithHTTPClient(larkServer.Client()))

	baseTime := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	now := baseTime
	tracker := svc.getOpenAIOAuthOverloadQuarantineTracker()
	tracker.nowFunc = func() time.Time { return now }

	routeLimitBody := []byte(`{"detail":"Rate limit exceeded","error":{"code":"route_rate_limit_exceeded","message":"Rate limit exceeded"}}`)
	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded."}}`)
	ordinary429Body := []byte(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"Rate limit reached"}}`)

	// 1. Excluded models (requested or canonical) and ordinary 429 must be ignored.
	for i := 0; i < 4; i++ {
		svc.handleOpenAIAccountUpstreamError(withOpenAIRequestedModel(context.Background(), "gpt-5-luna-preview"), account, http.StatusTooManyRequests, nil, routeLimitBody, "gpt-5.4")
		svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, nil, routeLimitBody, "codex-luna")
		svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, nil, ordinary429Body, "gpt-5.4")
		svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, nil, []byte(`{"detail":"Rate limit exceeded"}`), "gpt-5.4")
	}
	svc.waitOpenAIOAuthOverloadQuarantineAsync()
	require.Empty(t, accountRepo.setSchedulableLog)
	st := tracker.stateFor(account.ID)
	require.Zero(t, st.overloadedCount)
	require.Zero(t, st.routeRateLimitCount)

	// 2. Old route_rate_limit_exceeded sample expires out of the 180s window cleanly.
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, nil, routeLimitBody, "gpt-5.4")
	require.Equal(t, 1, st.overloadedCount)
	require.Equal(t, 1, st.routeRateLimitCount)

	now = baseTime.Add(200 * time.Second)
	// 2 ok + 1 server_is_overloaded + 2 route_rate_limit_exceeded => 3/5 (60%) triggers quarantine!
	svc.ReportOpenAIAccountScheduleResultWithModel(context.Background(), account, "gpt-5.4", "gpt-5.4", true, nil)
	svc.ReportOpenAIAccountScheduleResultWithModel(context.Background(), account, "gpt-5.4", "gpt-5.4", true, nil)
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, nil, routeLimitBody, "gpt-5.4")
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, nil, routeLimitBody, "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()

	require.Len(t, accountRepo.setSchedulableLog, 1)
	require.False(t, accountRepo.setSchedulableLog[0].schedulable)
	require.Len(t, accountRepo.updateExtraLog, 1)
	reason, _ := accountRepo.updateExtraLog[0].updates[ExtraKeyCodexQuarantineReason].(string)
	require.Contains(t, reason, "mode=overload_rate")
	require.Contains(t, reason, "overloaded=3/5 (60.0%)")
	require.Contains(t, reason, "route_rate_limit_exceeded=2")

	// 3. Lark card stays compact (6 fields, no left border) and reflects route_rate_limit_exceeded count.
	cardRaw, _ := receivedCard.Load().(string)
	require.NotEmpty(t, cardRaw)
	require.Contains(t, cardRaw, "3 / 5 (60.0%)")
	require.Contains(t, cardRaw, "429 route_rate_limit_exceeded 2 次")
	require.Contains(t, cardRaw, "**今日实际用量 (账号计费)**\\n-")
	require.Contains(t, cardRaw, "**近 7 天用量 (账号计费)**\\n-")
	require.NotContains(t, cardRaw, "border")

	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(cardRaw), &payload))
	card, ok := payload["card"].(map[string]any)
	require.True(t, ok)
	elements, ok := card["elements"].([]any)
	require.True(t, ok)
	require.Len(t, elements, 1)
	divElem, ok := elements[0].(map[string]any)
	require.True(t, ok)
	fields, ok := divElem["fields"].([]any)
	require.True(t, ok)
	require.Len(t, fields, 6)
}

type wsDial429ErrorDialer struct {
	headers http.Header
	body    []byte
	errText string
}

func (d *wsDial429ErrorDialer) Dial(context.Context, string, http.Header, string) (openAIWSClientConn, int, http.Header, error) {
	msg := d.errText
	if msg == "" {
		msg = "websocket handshake failed: HTTP 429"
	}
	return nil, http.StatusTooManyRequests, cloneHeader(d.headers), &openAIWSHandshakeError{
		Body: append([]byte(nil), d.body...),
		Err:  errors.New(msg),
	}
}

func TestOpenAIWSDial429_IngressAndPassthrough_RouteRateLimitExceededAndOrdinary429(t *testing.T) {
	gin.SetMode(gin.TestMode)

	routeLimitBody := []byte(`{"detail":"Rate limit exceeded","error":{"code":"route_rate_limit_exceeded","message":"Rate limit exceeded"}}`)
	ordinaryQuotaBody := []byte(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"Rate limit reached"}}`)
	quotaHeaders := http.Header{
		"X-Codex-Primary-Used-Percent":        []string{"100"},
		"X-Codex-Primary-Reset-After-Seconds": []string{"600"},
		"X-Codex-Primary-Window-Minutes":      []string{"300"},
	}

	modes := []struct {
		name        string
		ingressMode string
		passthrough bool
	}{
		{name: "ingress_ctx_pool", ingressMode: OpenAIWSIngressModeCtxPool, passthrough: false},
		{name: "v2_passthrough", ingressMode: OpenAIWSIngressModePassthrough, passthrough: true},
	}

	for _, mode := range modes {
		t.Run(mode.name+"_route_rate_limit_exceeded", func(t *testing.T) {
			wsCfg := passthroughLifecycleConfig()
			wsCfg.Gateway.OpenAIWS.OAuthEnabled = true
			wsCfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
			wsCfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
			wsCfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
			wsCfg.Gateway.OpenAIWS.QueueLimitPerConn = 8

			qCfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
			qCfg.OAuthSameAccountRetryMax = 0
			qCfg.Enabled = true
			qCfg.ConsecutiveOverloadLimit = 1
			qCfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
			qCfg.NotifyLarkEnabled = false
			settingSvc := newTestSettingServiceWithOverloadQuarantine(t, qCfg, nil)

			account := &Account{
				ID:          1901,
				Name:        "codex-ws-rrl-1901",
				Platform:    PlatformOpenAI,
				Type:        AccountTypeOAuth,
				Status:      StatusActive,
				Schedulable: true,
				Concurrency: 1,
				Credentials: map[string]any{"access_token": "tok-test"},
				Extra: map[string]any{
					"openai_oauth_responses_websockets_v2_mode": mode.ingressMode,
				},
			}
			accountRepo := newOverloadQuarantineAccountRepoStub(account)
			dialer := &wsDial429ErrorDialer{
				headers: http.Header{"X-Request-Id": []string{"req-ws-dial-rrl"}},
				body:    routeLimitBody,
			}

			svc := &OpenAIGatewayService{
				cfg:              wsCfg,
				accountRepo:      accountRepo,
				settingService:   settingSvc,
				rateLimitService: NewRateLimitService(accountRepo, nil, wsCfg, nil, nil),
				httpUpstream:     &httpUpstreamRecorder{},
				cache:            &stubGatewayCache{},
				openaiWSResolver: NewOpenAIWSProtocolResolver(wsCfg),
				toolCorrector:    NewCodexToolCorrector(),
			}
			if mode.passthrough {
				svc.openaiWSPassthroughDialer = dialer
			} else {
				pool := newOpenAIWSConnPool(wsCfg)
				pool.setClientDialerForTest(dialer)
				svc.openaiWSPool = pool
			}

			controlCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			wsServer, serverErr := startPassthroughLifecycleServer(t, controlCtx, svc, account)
			defer wsServer.Close()

			clientConn, _, err := coderws.Dial(controlCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
			require.NoError(t, err)
			defer func() { _ = clientConn.CloseNow() }()

			require.NoError(t, clientConn.Write(controlCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","stream":true}`)))

			var proxyErr error
			select {
			case proxyErr = <-serverErr:
			case <-controlCtx.Done():
				t.Fatal("timed out waiting for WS proxy error")
			}

			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, proxyErr, &failoverErr)
			require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
			require.True(t, failoverErr.RequestScopedTransient)
			require.False(t, failoverErr.RetryableOnSameAccount)
			require.NotNil(t, failoverErr.SameAccountRetryMaxOverride)
			require.Equal(t, 0, *failoverErr.SameAccountRetryMaxOverride)

			svc.waitOpenAIOAuthOverloadQuarantineAsync()
			require.Len(t, accountRepo.setSchedulableLog, 1)
			require.False(t, accountRepo.setSchedulableLog[0].schedulable)
			require.Len(t, accountRepo.updateExtraLog, 1)
			reason, _ := accountRepo.updateExtraLog[0].updates[ExtraKeyCodexQuarantineReason].(string)
			require.Contains(t, reason, "route_rate_limit_exceeded=1")
			require.Zero(t, accountRepo.setRateLimitedCalls)
		})

		t.Run(mode.name+"_ordinary_quota_429_preserves_handshake_headers", func(t *testing.T) {
			wsCfg := passthroughLifecycleConfig()
			wsCfg.Gateway.OpenAIWS.OAuthEnabled = true
			wsCfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
			wsCfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
			wsCfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
			wsCfg.Gateway.OpenAIWS.QueueLimitPerConn = 8

			qCfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
			qCfg.OAuthSameAccountRetryMax = 0
			qCfg.Enabled = true
			qCfg.ConsecutiveOverloadLimit = 1
			qCfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
			qCfg.NotifyLarkEnabled = false
			settingSvc := newTestSettingServiceWithOverloadQuarantine(t, qCfg, nil)

			account := &Account{
				ID:          1902,
				Name:        "codex-ws-quota-1902",
				Platform:    PlatformOpenAI,
				Type:        AccountTypeOAuth,
				Status:      StatusActive,
				Schedulable: true,
				Concurrency: 1,
				Credentials: map[string]any{"access_token": "tok-test"},
				Extra: map[string]any{
					"openai_oauth_responses_websockets_v2_mode": mode.ingressMode,
				},
			}
			accountRepo := newOverloadQuarantineAccountRepoStub(account)
			dialer := &wsDial429ErrorDialer{
				headers: quotaHeaders,
				body:    ordinaryQuotaBody,
			}

			svc := &OpenAIGatewayService{
				cfg:              wsCfg,
				accountRepo:      accountRepo,
				settingService:   settingSvc,
				rateLimitService: NewRateLimitService(accountRepo, nil, wsCfg, nil, nil),
				httpUpstream:     &httpUpstreamRecorder{},
				cache:            &stubGatewayCache{},
				openaiWSResolver: NewOpenAIWSProtocolResolver(wsCfg),
				toolCorrector:    NewCodexToolCorrector(),
			}
			if mode.passthrough {
				svc.openaiWSPassthroughDialer = dialer
			} else {
				pool := newOpenAIWSConnPool(wsCfg)
				pool.setClientDialerForTest(dialer)
				svc.openaiWSPool = pool
			}

			controlCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			wsServer, serverErr := startPassthroughLifecycleServer(t, controlCtx, svc, account)
			defer wsServer.Close()

			clientConn, _, err := coderws.Dial(controlCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
			require.NoError(t, err)
			defer func() { _ = clientConn.CloseNow() }()

			require.NoError(t, clientConn.Write(controlCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","stream":true}`)))

			var proxyErr error
			select {
			case proxyErr = <-serverErr:
			case <-controlCtx.Done():
				t.Fatal("timed out waiting for WS proxy error")
			}

			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, proxyErr, &failoverErr)
			require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
			require.False(t, failoverErr.RequestScopedTransient)
			require.Nil(t, failoverErr.SameAccountRetryMaxOverride)

			svc.waitOpenAIOAuthOverloadQuarantineAsync()
			require.Empty(t, accountRepo.setSchedulableLog)
			st := svc.getOpenAIOAuthOverloadQuarantineTracker().stateFor(account.ID)
			require.Zero(t, st.overloadedCount)
			require.Zero(t, st.routeRateLimitCount)
			require.True(t, svc.isOpenAIAccountRuntimeBlocked(account), "ordinary quota 429 during WS dial must preserve handshake headers and block scheduling")
			require.Equal(t, 1, accountRepo.setRateLimitedCalls)
		})
	}
}

type overloadQuarantineFallbackUsageRepoStub struct {
	UsageLogRepository

	mu            sync.Mutex
	todayCalls    int
	windowCalls   int
	lastAccountID int64
	lastStart     time.Time
	todayFn       func(ctx context.Context, accountID int64) (*usagestats.AccountStats, error)
	windowFn      func(ctx context.Context, accountID int64, startTime time.Time) (*usagestats.AccountStats, error)
}

func (r *overloadQuarantineFallbackUsageRepoStub) GetAccountTodayStats(ctx context.Context, accountID int64) (*usagestats.AccountStats, error) {
	r.mu.Lock()
	r.todayCalls++
	r.lastAccountID = accountID
	fn := r.todayFn
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, accountID)
	}
	return &usagestats.AccountStats{}, nil
}

func (r *overloadQuarantineFallbackUsageRepoStub) GetAccountWindowStats(ctx context.Context, accountID int64, startTime time.Time) (*usagestats.AccountStats, error) {
	r.mu.Lock()
	r.windowCalls++
	r.lastAccountID = accountID
	r.lastStart = startTime
	fn := r.windowFn
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, accountID, startTime)
	}
	return &usagestats.AccountStats{}, nil
}

type overloadQuarantineCombinedUsageRepoStub struct {
	UsageLogRepository

	mu            sync.Mutex
	combinedCalls int
	lastAccountID int64
	lastToday     time.Time
	lastWindow    time.Time
	combinedFn    func(ctx context.Context, accountID int64, todayStart, windowStart time.Time) (*usagestats.AccountStats, *usagestats.AccountStats, error)
}

func (r *overloadQuarantineCombinedUsageRepoStub) GetAccountTodayAndWindowStats(
	ctx context.Context,
	accountID int64,
	todayStart, windowStart time.Time,
) (*usagestats.AccountStats, *usagestats.AccountStats, error) {
	r.mu.Lock()
	r.combinedCalls++
	r.lastAccountID = accountID
	r.lastToday = todayStart
	r.lastWindow = windowStart
	fn := r.combinedFn
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, accountID, todayStart, windowStart)
	}
	return &usagestats.AccountStats{}, &usagestats.AccountStats{}, nil
}

func TestBuildOpenAIOAuthOverloadQuarantineCard_UsageStatsFormatting(t *testing.T) {
	require.Equal(t, "-", formatQuarantineUsageUSD(math.NaN()))
	require.Equal(t, "-", formatQuarantineUsageUSD(math.Inf(1)))
	require.Equal(t, "-", formatQuarantineUsageUSD(math.Inf(-1)))
	require.Equal(t, "$0.00", formatQuarantineUsageUSD(0))
	require.Equal(t, "$0.00", formatQuarantineUsageUSD(math.Copysign(0, -1)))
	require.Equal(t, "$0.0042", formatQuarantineUsageUSD(0.0042))
	require.Equal(t, "$18.42", formatQuarantineUsageUSD(18.42))

	require.Equal(t, "0", formatQuarantineUsageTokens(-5))
	require.Equal(t, "950", formatQuarantineUsageTokens(950))
	require.Equal(t, "12.5K", formatQuarantineUsageTokens(12_500))
	require.Equal(t, "24.50M", formatQuarantineUsageTokens(24_500_000))
	require.Equal(t, "1.25B", formatQuarantineUsageTokens(1_250_000_000))

	require.Equal(t, "-", formatQuarantineAccountUsageStats(nil))
	require.Equal(t, "-", formatQuarantineAccountUsageStats(&usagestats.AccountStats{Cost: math.NaN()}))
	require.Equal(t, "$0.00 · 0 次 / 0 tok", formatQuarantineAccountUsageStats(&usagestats.AccountStats{Requests: -3, Tokens: -1}))
	require.Equal(t, "$18.42 · 126 次 / 24.50M tok", formatQuarantineAccountUsageStats(&usagestats.AccountStats{
		Requests: 126,
		Tokens:   24_500_000,
		Cost:     18.42,
		UserCost: 18.42,
	}))
	require.Equal(t, "$128.40 (实扣 $64.20) · 842 次 / 162.30M tok", formatQuarantineAccountUsageStats(&usagestats.AccountStats{
		Requests: 842,
		Tokens:   162_300_000,
		Cost:     128.40,
		UserCost: 64.20,
	}))

	until := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	used := 52.0

	t.Run("cycle 7d label and compact 6 short fields without border or emoji", func(t *testing.T) {
		card := buildOpenAIOAuthOverloadQuarantineCard(&OpenAIOAuthOverloadQuarantineNotifyInfo{
			AccountID:         901,
			AccountName:       "codex-usage-901",
			ProxySummary:      "proxy-us-01 (203.0.113.9)",
			WeeklyUsedPercent: &used,
			TodayUsageStats: &usagestats.AccountStats{
				Requests: 126,
				Tokens:   24_500_000,
				Cost:     18.42,
				UserCost: 18.42,
			},
			SevenDayUsageStats: &usagestats.AccountStats{
				Requests: 842,
				Tokens:   162_300_000,
				Cost:     128.40,
				UserCost: 64.20,
			},
			SevenDayWindowIsCycle: true,
			Action:                OpenAIOAuthOverloadActionDisableSchedulable,
			OverloadedCount:       3,
			TotalSamples:          5,
			OverloadRate:          0.6,
			WindowSeconds:         180,
			QuarantineUntil:       until,
			QuarantineCount:       1,
		})

		elements, ok := card["elements"].([]any)
		require.True(t, ok)
		require.Len(t, elements, 1)
		divElem, ok := elements[0].(map[string]any)
		require.True(t, ok)
		fields, ok := divElem["fields"].([]any)
		require.True(t, ok)
		require.Len(t, fields, 6)
		for i, rawField := range fields {
			f, fOK := rawField.(map[string]any)
			require.True(t, fOK, "field %d must be object", i)
			require.Equal(t, true, f["is_short"], "field %d must be is_short=true", i)
		}

		raw, err := json.Marshal(card)
		require.NoError(t, err)
		cardJSON := string(raw)
		require.Contains(t, cardJSON, "**今日实际用量 (账号计费)**\\n$18.42 · 126 次 / 24.50M tok")
		require.Contains(t, cardJSON, "**7d 周期用量 (账号计费)**\\n$128.40 (实扣 $64.20) · 842 次 / 162.30M tok")
		require.NotContains(t, cardJSON, "border")
		for _, r := range cardJSON {
			require.False(t, r >= 0x1F300 && r <= 0x1FAFF, "card must not contain emoji rune %U", r)
		}
	})

	t.Run("rolling 7d label when not aligned to upstream cycle", func(t *testing.T) {
		card := buildOpenAIOAuthOverloadQuarantineCard(&OpenAIOAuthOverloadQuarantineNotifyInfo{
			AccountID:             902,
			AccountName:           "codex-usage-902",
			SevenDayWindowIsCycle: false,
			Action:                OpenAIOAuthOverloadActionShadow,
			WindowSeconds:         180,
			QuarantineUntil:       until,
		})
		raw, err := json.Marshal(card)
		require.NoError(t, err)
		require.Contains(t, string(raw), "**近 7 天用量 (账号计费)**\\n-")
	})
}

func TestResolveOpenAIOAuthOverloadSevenDayStart(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	sevenDays := 7 * 24 * time.Hour

	t.Run("valid codex_7d_reset_at aligns to cycle start", func(t *testing.T) {
		resetAt := now.Add(3 * 24 * time.Hour)
		start, isCycle := resolveOpenAIOAuthOverloadSevenDayStart(map[string]any{
			"codex_7d_used_percent": 40.0,
			"codex_7d_reset_at":     resetAt.Format(time.RFC3339),
		}, now)
		require.True(t, isCycle)
		require.True(t, resetAt.Add(-sevenDays).Equal(start))
	})

	t.Run("reset_after_seconds anchored on codex_usage_updated_at aligns to cycle start", func(t *testing.T) {
		updatedAt := now.Add(-1 * time.Hour)
		resetAt := updatedAt.Add(48 * time.Hour)
		start, isCycle := resolveOpenAIOAuthOverloadSevenDayStart(map[string]any{
			"codex_7d_used_percent":        22.0,
			"codex_7d_reset_after_seconds": float64(48 * 3600),
			"codex_usage_updated_at":       updatedAt.Format(time.RFC3339),
		}, now)
		require.True(t, isCycle)
		require.True(t, resetAt.Add(-sevenDays).Equal(start))
	})

	t.Run("expired reset falls back to rolling 7d", func(t *testing.T) {
		start, isCycle := resolveOpenAIOAuthOverloadSevenDayStart(map[string]any{
			"codex_7d_used_percent": 80.0,
			"codex_7d_reset_at":     now.Add(-time.Minute).Format(time.RFC3339),
		}, now)
		require.False(t, isCycle)
		require.True(t, now.Add(-sevenDays).Equal(start))
	})

	t.Run("future reset beyond 7d falls back to rolling 7d", func(t *testing.T) {
		start, isCycle := resolveOpenAIOAuthOverloadSevenDayStart(map[string]any{
			"codex_7d_used_percent": 10.0,
			"codex_7d_reset_at":     now.Add(8 * 24 * time.Hour).Format(time.RFC3339),
		}, now)
		require.False(t, isCycle)
		require.True(t, now.Add(-sevenDays).Equal(start))
	})

	t.Run("empty extra falls back to rolling 7d", func(t *testing.T) {
		start, isCycle := resolveOpenAIOAuthOverloadSevenDayStart(nil, now)
		require.False(t, isCycle)
		require.True(t, now.Add(-sevenDays).Equal(start))
	})
}

func TestOpenAIOAuthOverloadQuarantine_LarkCardIncludesUsageStats_CombinedFastPath(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 30, 0, 0, time.UTC)
	resetAt := now.Add(48 * time.Hour)
	var lastCardBody atomic.Value
	larkServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		lastCardBody.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer larkServer.Close()

	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.ConsecutiveOverloadLimit = 1
	cfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
	cfg.NotifyLarkEnabled = true
	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
	cfgCached := *cfg
	cfgCached.NotifyLarkWebhookURL = larkServer.URL + "/open-apis/bot/v2/hook/combined-usage-token-1234"
	settingSvc.storeOpenAIOAuthOverloadQuarantineCache(cfgCached, time.Hour)

	account := &Account{
		ID:          2101,
		Name:        "codex-combined-2101",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
		Extra: map[string]any{
			"codex_7d_used_percent": 35.0,
			"codex_7d_reset_at":     resetAt.Format(time.RFC3339),
		},
	}
	accountRepo := newOverloadQuarantineAccountRepoStub(account)
	usageRepo := &overloadQuarantineCombinedUsageRepoStub{
		combinedFn: func(_ context.Context, _ int64, _, _ time.Time) (*usagestats.AccountStats, *usagestats.AccountStats, error) {
			return &usagestats.AccountStats{Requests: 12, Tokens: 120_000, Cost: 1.5, UserCost: 1.5},
				&usagestats.AccountStats{Requests: 88, Tokens: 2_340_000, Cost: 15.2, UserCost: 7.6},
				nil
		},
	}

	tracker := newOpenAIOAuthOverloadQuarantineTracker()
	tracker.nowFunc = func() time.Time { return now }

	svc := &OpenAIGatewayService{
		accountRepo:    accountRepo,
		usageLogRepo:   usageRepo,
		settingService: settingSvc,
	}
	svc.openaiOAuthOverloadTracker.Store(tracker)
	svc.SetLarkService(NewLarkServiceWithHTTPClient(larkServer.Client()))

	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"overloaded"}}`)
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()

	require.Len(t, accountRepo.setSchedulableLog, 1)
	require.False(t, accountRepo.setSchedulableLog[0].schedulable)

	usageRepo.mu.Lock()
	require.Equal(t, 1, usageRepo.combinedCalls)
	require.Equal(t, account.ID, usageRepo.lastAccountID)
	require.True(t, timezone.StartOfDay(now).Equal(usageRepo.lastToday))
	require.True(t, resetAt.Add(-7*24*time.Hour).Equal(usageRepo.lastWindow))
	usageRepo.mu.Unlock()

	cardText, _ := lastCardBody.Load().(string)
	require.Contains(t, cardText, "**今日实际用量 (账号计费)**\\n$1.50 · 12 次 / 120.0K tok")
	require.Contains(t, cardText, "**7d 周期用量 (账号计费)**\\n$15.20 (实扣 $7.60) · 88 次 / 2.34M tok")
}

func TestOpenAIOAuthOverloadQuarantine_LarkCardIncludesUsageStats_FallbackAndPartialFailure(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 30, 0, 0, time.UTC)

	cases := []struct {
		name         string
		todayFn      func(context.Context, int64) (*usagestats.AccountStats, error)
		windowFn     func(context.Context, int64, time.Time) (*usagestats.AccountStats, error)
		wantToday    string
		wantSevenDay string
	}{
		{
			name: "both succeed",
			todayFn: func(context.Context, int64) (*usagestats.AccountStats, error) {
				return &usagestats.AccountStats{Requests: 5, Tokens: 950, Cost: 0.005, UserCost: 0.005}, nil
			},
			windowFn: func(context.Context, int64, time.Time) (*usagestats.AccountStats, error) {
				return &usagestats.AccountStats{Requests: 40, Tokens: 500_000, Cost: 4.25, UserCost: 4.25}, nil
			},
			wantToday:    "$0.0050 · 5 次 / 950 tok",
			wantSevenDay: "$4.25 · 40 次 / 500.0K tok",
		},
		{
			name: "today fails preserves seven day",
			todayFn: func(context.Context, int64) (*usagestats.AccountStats, error) {
				return nil, errors.New("today query error")
			},
			windowFn: func(context.Context, int64, time.Time) (*usagestats.AccountStats, error) {
				return &usagestats.AccountStats{Requests: 40, Tokens: 500_000, Cost: 4.25, UserCost: 4.25}, nil
			},
			wantToday:    "-",
			wantSevenDay: "$4.25 · 40 次 / 500.0K tok",
		},
		{
			name: "seven day fails preserves today",
			todayFn: func(context.Context, int64) (*usagestats.AccountStats, error) {
				return &usagestats.AccountStats{Requests: 5, Tokens: 950, Cost: 0.005, UserCost: 0.005}, nil
			},
			windowFn: func(context.Context, int64, time.Time) (*usagestats.AccountStats, error) {
				return nil, errors.New("window query error")
			},
			wantToday:    "$0.0050 · 5 次 / 950 tok",
			wantSevenDay: "-",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var lastCardBody atomic.Value
			larkServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				lastCardBody.Store(string(b))
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
			}))
			defer larkServer.Close()

			cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
			cfg.Enabled = true
			cfg.ConsecutiveOverloadLimit = 1
			cfg.Action = OpenAIOAuthOverloadActionShadow
			cfg.NotifyLarkEnabled = true
			settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
			cfgCached := *cfg
			cfgCached.NotifyLarkWebhookURL = larkServer.URL + "/open-apis/bot/v2/hook/fallback-usage-token-1234"
			settingSvc.storeOpenAIOAuthOverloadQuarantineCache(cfgCached, time.Hour)

			account := &Account{
				ID:       2102,
				Name:     "codex-fallback-2102",
				Platform: PlatformOpenAI,
				Type:     AccountTypeOAuth,
			}
			usageRepo := &overloadQuarantineFallbackUsageRepoStub{
				todayFn:  tc.todayFn,
				windowFn: tc.windowFn,
			}
			tracker := newOpenAIOAuthOverloadQuarantineTracker()
			tracker.nowFunc = func() time.Time { return now }

			svc := &OpenAIGatewayService{
				usageLogRepo:   usageRepo,
				settingService: settingSvc,
			}
			svc.openaiOAuthOverloadTracker.Store(tracker)
			svc.SetLarkService(NewLarkServiceWithHTTPClient(larkServer.Client()))

			overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"overloaded"}}`)
			svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
			svc.waitOpenAIOAuthOverloadQuarantineAsync()

			usageRepo.mu.Lock()
			require.Equal(t, 1, usageRepo.todayCalls)
			require.Equal(t, 1, usageRepo.windowCalls)
			require.True(t, now.Add(-7*24*time.Hour).Equal(usageRepo.lastStart))
			usageRepo.mu.Unlock()

			cardText, _ := lastCardBody.Load().(string)
			require.Contains(t, cardText, "**今日实际用量 (账号计费)**\\n"+tc.wantToday)
			require.Contains(t, cardText, "**近 7 天用量 (账号计费)**\\n"+tc.wantSevenDay)
		})
	}
}

func TestOpenAIOAuthOverloadQuarantine_UsageStatsTimeoutDoesNotBlockQuarantineOrLark(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 30, 0, 0, time.UTC)
	var cardCount atomic.Int32
	var lastCardBody atomic.Value
	larkServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		lastCardBody.Store(string(b))
		cardCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer larkServer.Close()

	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.ConsecutiveOverloadLimit = 1
	cfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
	cfg.NotifyLarkEnabled = true
	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)
	cfgCached := *cfg
	cfgCached.NotifyLarkWebhookURL = larkServer.URL + "/open-apis/bot/v2/hook/timeout-usage-token-1234"
	settingSvc.storeOpenAIOAuthOverloadQuarantineCache(cfgCached, time.Hour)

	account := &Account{
		ID:          2103,
		Name:        "codex-timeout-2103",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
	}
	accountRepo := newOverloadQuarantineAccountRepoStub(account)
	queryCancelled := make(chan struct{}, 1)
	var schedDisabledBeforeQuery atomic.Bool
	var extraUpdatedBeforeQuery atomic.Bool
	usageRepo := &overloadQuarantineCombinedUsageRepoStub{
		combinedFn: func(ctx context.Context, _ int64, _, _ time.Time) (*usagestats.AccountStats, *usagestats.AccountStats, error) {
			accountRepo.mu.Lock()
			schedDisabledBeforeQuery.Store(len(accountRepo.setSchedulableLog) == 1 && !accountRepo.setSchedulableLog[0].schedulable)
			extraUpdatedBeforeQuery.Store(len(accountRepo.updateExtraLog) == 1)
			accountRepo.mu.Unlock()
			<-ctx.Done()
			queryCancelled <- struct{}{}
			return nil, nil, ctx.Err()
		},
	}

	tracker := newOpenAIOAuthOverloadQuarantineTracker()
	tracker.nowFunc = func() time.Time { return now }
	tracker.usageQueryTimeout = 40 * time.Millisecond

	svc := &OpenAIGatewayService{
		accountRepo:    accountRepo,
		usageLogRepo:   usageRepo,
		settingService: settingSvc,
	}
	svc.openaiOAuthOverloadTracker.Store(tracker)
	svc.SetLarkService(NewLarkServiceWithHTTPClient(larkServer.Client()))

	start := time.Now()
	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"overloaded"}}`)
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()
	elapsed := time.Since(start)

	require.True(t, schedDisabledBeforeQuery.Load(), "SetSchedulable(false) must finish before usage query starts")
	require.True(t, extraUpdatedBeforeQuery.Load(), "UpdateExtra must finish before usage query starts")
	select {
	case <-queryCancelled:
	default:
		t.Fatal("expected slow usage query context to be cancelled by short timeout")
	}
	require.Less(t, elapsed, 2*time.Second)
	require.Equal(t, int32(1), cardCount.Load())

	cardText, _ := lastCardBody.Load().(string)
	require.Contains(t, cardText, "**今日实际用量 (账号计费)**\\n-")
	require.Contains(t, cardText, "**近 7 天用量 (账号计费)**\\n-")
}

func TestOpenAIOAuthOverloadQuarantine_LarkDisabledSkipsUsageQuery(t *testing.T) {
	cfg := DefaultOpenAIOAuthOverloadQuarantineSettings()
	cfg.Enabled = true
	cfg.ConsecutiveOverloadLimit = 1
	cfg.Action = OpenAIOAuthOverloadActionDisableSchedulable
	cfg.NotifyLarkEnabled = false
	settingSvc := newTestSettingServiceWithOverloadQuarantine(t, cfg, nil)

	account := &Account{
		ID:          2104,
		Name:        "codex-nolark-2104",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Schedulable: true,
	}
	accountRepo := newOverloadQuarantineAccountRepoStub(account)
	usageRepo := &overloadQuarantineCombinedUsageRepoStub{}

	svc := &OpenAIGatewayService{
		accountRepo:    accountRepo,
		usageLogRepo:   usageRepo,
		settingService: settingSvc,
	}

	overloadBody := []byte(`{"error":{"code":"server_is_overloaded","message":"overloaded"}}`)
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, nil, overloadBody, "gpt-5.4")
	svc.waitOpenAIOAuthOverloadQuarantineAsync()

	require.Len(t, accountRepo.setSchedulableLog, 1)
	usageRepo.mu.Lock()
	require.Zero(t, usageRepo.combinedCalls)
	usageRepo.mu.Unlock()
}
