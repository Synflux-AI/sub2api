package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestContentModeration_UsageSummaryFivePaths(t *testing.T) {
	var apiCalls atomic.Int32
	var mode atomic.Value
	mode.Store("passed_jev")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalls.Add(1)
		modeVal, _ := mode.Load().(string)
		switch modeVal {
		case "error":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"upstream failed"}`))
		case "flagged_jev":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":   "jev-1.13.0",
				"usage":   map[string]any{"input_tokens": 777, "output_tokens": 0},
				"answers": newTypeSafeAnswersPayload(0.91),
			})
		case "passed_openai":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[{"flagged":false,"categories":{"harassment":false},"category_scores":{"harassment":0.18}}]}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":   "jev-1.13.0",
				"usage":   map[string]any{"input_tokens": 512, "output_tokens": 0},
				"answers": newTypeSafeAnswersPayload(0.35),
			})
		}
	}))
	defer srv.Close()

	makeSvc := func(t *testing.T, cfg ContentModerationConfig, allowlistUsers string) *ContentModerationService {
		t.Helper()
		cfg.AllGroups = true
		if cfg.Engine == ContentModerationEngineTypeSafe && cfg.TypeSafe == nil {
			cfg.TypeSafe = &ContentModerationEngineConfig{
				BaseURL:    cfg.BaseURL,
				Model:      cfg.Model,
				APIKeys:    append([]string(nil), cfg.APIKeys...),
				TimeoutMS:  cfg.TimeoutMS,
				RetryCount: cfg.RetryCount,
				Thresholds: cfg.Thresholds,
			}
		}
		cfgBytes, err := json.Marshal(cfg)
		require.NoError(t, err)
		values := map[string]string{
			SettingKeyRiskControlEnabled:       "true",
			SettingKeyContentModerationConfig:  string(cfgBytes),
			SettingKeyCyberPolicyUserAllowlist: allowlistUsers,
		}
		settingRepo := &contentModerationTestSettingRepo{values: values}
		modRepo := &contentModerationTestRepo{}
		svc := NewContentModerationService(settingRepo, modRepo, nil, nil, nil, nil, nil, nil)
		svc.httpClient = srv.Client()
		t.Cleanup(svc.Stop)
		return svc
	}

	reqBody := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hello moderation summary test"}]}`)

	t.Run("passed with Jev input_tokens and cache_hit on second identical request", func(t *testing.T) {
		apiCalls.Store(0)
		mode.Store("passed_jev")
		thresholds := ContentModerationDefaultThresholds()
		for k := range thresholds {
			thresholds[k] = 0.8
		}
		svc := makeSvc(t, ContentModerationConfig{
			Enabled:       true,
			Mode:          ContentModerationModePreBlock,
			Engine:        ContentModerationEngineTypeSafe,
			BaseURL:       srv.URL,
			Model:         "jev-latest",
			APIKeys:       []string{"ts-test-key"},
			TimeoutMS:     2000,
			RetryCount:    0,
			SampleRate:    100,
			RecordNonHits: false,
			Thresholds:    thresholds,
		}, "")

		in := ContentModerationCheckInput{
			UserID:   10,
			Protocol: ContentModerationProtocolOpenAIChat,
			Model:    "gpt-5.4",
			Body:     reqBody,
		}
		first, err := svc.Check(context.Background(), in)
		require.NoError(t, err)
		require.True(t, first.Allowed)
		require.True(t, first.Audited)
		require.False(t, first.CacheHit)
		require.Equal(t, int32(1), apiCalls.Load())

		summary := first.UsageSummary()
		require.NotNil(t, summary)
		require.Equal(t, ModerationUsageStatusPassed, summary.Status)
		require.NotNil(t, summary.HighestScore)
		require.InDelta(t, 0.35, *summary.HighestScore, 1e-6)
		require.NotNil(t, summary.HighestCategory)
		require.NotEmpty(t, *summary.HighestCategory)
		require.NotNil(t, summary.InputTokens)
		require.Equal(t, 512, *summary.InputTokens)

		// Second identical request hits clean fast-path cache without calling API again.
		second, err := svc.Check(context.Background(), in)
		require.NoError(t, err)
		require.True(t, second.Allowed)
		require.True(t, second.Audited)
		require.True(t, second.CacheHit)
		require.Equal(t, int32(1), apiCalls.Load(), "clean fast path must not call API again")

		cacheSummary := second.UsageSummary()
		require.NotNil(t, cacheSummary)
		require.Equal(t, ModerationUsageStatusCacheHit, cacheSummary.Status)
		require.Nil(t, cacheSummary.HighestScore)
		require.Nil(t, cacheSummary.HighestCategory)
		require.Nil(t, cacheSummary.InputTokens)
	})

	t.Run("passed with OpenAI engine leaves input_tokens nil", func(t *testing.T) {
		apiCalls.Store(0)
		mode.Store("passed_openai")
		svc := makeSvc(t, ContentModerationConfig{
			Enabled:    true,
			Mode:       ContentModerationModePreBlock,
			Engine:     ContentModerationEngineOpenAI,
			BaseURL:    srv.URL,
			Model:      "omni-moderation-latest",
			APIKeys:    []string{"sk-test-key"},
			TimeoutMS:  2000,
			RetryCount: 0,
			SampleRate: 100,
			Thresholds: map[string]float64{"harassment": 0.8},
		}, "")

		dec, err := svc.Check(context.Background(), ContentModerationCheckInput{
			UserID:   11,
			Protocol: ContentModerationProtocolOpenAIChat,
			Model:    "gpt-5.4",
			Body:     reqBody,
		})
		require.NoError(t, err)
		summary := dec.UsageSummary()
		require.NotNil(t, summary)
		require.Equal(t, ModerationUsageStatusPassed, summary.Status)
		require.NotNil(t, summary.HighestScore)
		require.InDelta(t, 0.18, *summary.HighestScore, 1e-6)
		require.NotNil(t, summary.HighestCategory)
		require.Equal(t, "harassment", *summary.HighestCategory)
		require.Nil(t, summary.InputTokens)
	})

	t.Run("error_bypass when audit API fails open", func(t *testing.T) {
		apiCalls.Store(0)
		mode.Store("error")
		svc := makeSvc(t, ContentModerationConfig{
			Enabled:    true,
			Mode:       ContentModerationModePreBlock,
			Engine:     ContentModerationEngineTypeSafe,
			BaseURL:    srv.URL,
			Model:      "jev-latest",
			APIKeys:    []string{"ts-test-key"},
			TimeoutMS:  2000,
			RetryCount: 0,
			SampleRate: 100,
			Thresholds: map[string]float64{"violence": 0.8},
		}, "")

		dec, err := svc.Check(context.Background(), ContentModerationCheckInput{
			UserID:   12,
			Protocol: ContentModerationProtocolOpenAIChat,
			Model:    "gpt-5.4",
			Body:     reqBody,
		})
		require.NoError(t, err)
		require.True(t, dec.Allowed)
		require.True(t, dec.Audited)
		require.True(t, dec.APIError)

		summary := dec.UsageSummary()
		require.NotNil(t, summary)
		require.Equal(t, ModerationUsageStatusErrorBypass, summary.Status)
		require.Nil(t, summary.HighestScore)
		require.Nil(t, summary.HighestCategory)
		require.Nil(t, summary.InputTokens)
	})

	t.Run("log_only_flagged for allowlisted user records score, category and input_tokens", func(t *testing.T) {
		apiCalls.Store(0)
		mode.Store("flagged_jev")
		svc := makeSvc(t, ContentModerationConfig{
			Enabled:    true,
			Mode:       ContentModerationModePreBlock,
			Engine:     ContentModerationEngineTypeSafe,
			BaseURL:    srv.URL,
			Model:      "jev-latest",
			APIKeys:    []string{"ts-test-key"},
			TimeoutMS:  2000,
			RetryCount: 0,
			SampleRate: 100,
			Thresholds: map[string]float64{"violence": 0.8},
		}, "99")

		dec, err := svc.Check(context.Background(), ContentModerationCheckInput{
			UserID:   99,
			Protocol: ContentModerationProtocolOpenAIChat,
			Model:    "gpt-5.4",
			Body:     reqBody,
		})
		require.NoError(t, err)
		require.True(t, dec.Allowed)
		require.False(t, dec.Blocked)
		require.True(t, dec.Flagged)
		require.True(t, dec.Audited)

		summary := dec.UsageSummary()
		require.NotNil(t, summary)
		require.Equal(t, ModerationUsageStatusLogOnlyFlagged, summary.Status)
		require.NotNil(t, summary.HighestScore)
		require.InDelta(t, 0.91, *summary.HighestScore, 1e-6)
		require.NotNil(t, summary.HighestCategory)
		require.NotEmpty(t, *summary.HighestCategory)
		require.NotNil(t, summary.InputTokens)
		require.Equal(t, 777, *summary.InputTokens)
	})

	t.Run("skipped paths produce nil summary", func(t *testing.T) {
		// 1. keyword_only non-hit
		svcKeywordOnly := makeSvc(t, ContentModerationConfig{
			Enabled:             true,
			Mode:                ContentModerationModePreBlock,
			KeywordBlockingMode: ContentModerationKeywordModeKeywordOnly,
			BlockedKeywords:     []string{"forbidden-term"},
			Engine:              ContentModerationEngineTypeSafe,
			BaseURL:             srv.URL,
			Model:               "jev-latest",
			APIKeys:             []string{"ts-test-key"},
			SampleRate:          100,
		}, "")
		dec, err := svcKeywordOnly.Check(context.Background(), ContentModerationCheckInput{
			UserID:   13,
			Protocol: ContentModerationProtocolOpenAIChat,
			Model:    "gpt-5.4",
			Body:     reqBody,
		})
		require.NoError(t, err)
		require.True(t, dec.Allowed)
		require.False(t, dec.Audited)
		require.Nil(t, dec.UsageSummary())

		// 2. observe mode (async)
		svcObserve := makeSvc(t, ContentModerationConfig{
			Enabled:    true,
			Mode:       ContentModerationModeObserve,
			Engine:     ContentModerationEngineTypeSafe,
			BaseURL:    srv.URL,
			Model:      "jev-latest",
			APIKeys:    []string{"ts-test-key"},
			SampleRate: 100,
		}, "")
		decObs, err := svcObserve.Check(context.Background(), ContentModerationCheckInput{
			UserID:   14,
			Protocol: ContentModerationProtocolOpenAIChat,
			Model:    "gpt-5.4",
			Body:     reqBody,
		})
		require.NoError(t, err)
		require.Nil(t, decObs.UsageSummary())

		// 3. sample_rate == 0 (or disabled)
		svcDisabled := makeSvc(t, ContentModerationConfig{
			Enabled: false,
			Mode:    ContentModerationModePreBlock,
		}, "")
		decDis, err := svcDisabled.Check(context.Background(), ContentModerationCheckInput{
			UserID:   15,
			Protocol: ContentModerationProtocolOpenAIChat,
			Model:    "gpt-5.4",
			Body:     reqBody,
		})
		require.NoError(t, err)
		require.Nil(t, decDis.UsageSummary())
	})
}

func TestUsageModerationSummaryContext_OverrideAndRecordUsage(t *testing.T) {
	score := 0.44
	category := "self-harm"
	tokens := 320
	ctx := WithUsageModerationSummary(context.Background(), &UsageModerationSummary{
		Status:          ModerationUsageStatusPassed,
		HighestScore:    &score,
		HighestCategory: &category,
		InputTokens:     &tokens,
	})
	got := UsageModerationSummaryFromContext(ctx)
	require.NotNil(t, got)
	require.Equal(t, ModerationUsageStatusPassed, got.Status)
	require.Equal(t, 0.44, *got.HighestScore)
	require.Equal(t, "self-harm", *got.HighestCategory)
	require.Equal(t, 320, *got.InputTokens)

	// Explicitly setting nil must clear any inherited summary (e.g., WS next turn skipped).
	cleared := WithUsageModerationSummary(ctx, nil)
	require.Nil(t, UsageModerationSummaryFromContext(cleared))

	// Verify GatewayService.RecordUsage persists moderation summary from context.
	var captured *UsageLog
	usageRepo := &recordingUsageLogRepo{onCreate: func(log *UsageLog) {
		cloned := *log
		captured = &cloned
	}}
	userRepo := &moderationSummaryUserRepoStub{}
	gwSvc := &GatewayService{
		usageLogRepo:   usageRepo,
		userRepo:       userRepo,
		billingService: NewBillingService(nil, nil),
	}
	err := gwSvc.RecordUsage(ctx, &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "req-mod-gw-1",
			Model:     "claude-sonnet-4-5",
			Usage:     ClaudeUsage{InputTokens: 100, OutputTokens: 50},
			Duration:  120 * time.Millisecond,
		},
		APIKey:  &APIKey{ID: 5, UserID: 7},
		User:    &User{ID: 7},
		Account: &Account{ID: 9, Platform: PlatformAnthropic, Type: AccountTypeAPIKey},
	})
	require.NoError(t, err)
	require.NotNil(t, captured)
	require.NotNil(t, captured.ModerationStatus)
	require.Equal(t, ModerationUsageStatusPassed, *captured.ModerationStatus)
	require.NotNil(t, captured.ModerationHighestScore)
	require.InDelta(t, 0.44, *captured.ModerationHighestScore, 1e-9)
	require.NotNil(t, captured.ModerationHighestCategory)
	require.Equal(t, "self-harm", *captured.ModerationHighestCategory)
	require.NotNil(t, captured.ModerationInputTokens)
	require.Equal(t, 320, *captured.ModerationInputTokens)

	// Verify OpenAIGatewayService.RecordUsage also persists moderation summary from context.
	var oaCaptured *UsageLog
	oaUsageRepo := &recordingUsageLogRepo{onCreate: func(log *UsageLog) {
		cloned := *log
		oaCaptured = &cloned
	}}
	oaSvc := &OpenAIGatewayService{
		usageLogRepo:   oaUsageRepo,
		userRepo:       userRepo,
		billingService: NewBillingService(nil, nil),
	}
	err = oaSvc.RecordUsage(ctx, &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID: "req-mod-oa-1",
			Model:     "gpt-5.4",
			Usage:     OpenAIUsage{InputTokens: 80, OutputTokens: 20},
			Duration:  90 * time.Millisecond,
		},
		APIKey:  &APIKey{ID: 6, UserID: 7},
		User:    &User{ID: 7},
		Account: &Account{ID: 10, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
	})
	require.NoError(t, err)
	require.NotNil(t, oaCaptured)
	require.NotNil(t, oaCaptured.ModerationStatus)
	require.Equal(t, ModerationUsageStatusPassed, *oaCaptured.ModerationStatus)
	require.NotNil(t, oaCaptured.ModerationHighestScore)
	require.InDelta(t, 0.44, *oaCaptured.ModerationHighestScore, 1e-9)
	require.NotNil(t, oaCaptured.ModerationHighestCategory)
	require.Equal(t, "self-harm", *oaCaptured.ModerationHighestCategory)
	require.NotNil(t, oaCaptured.ModerationInputTokens)
	require.Equal(t, 320, *oaCaptured.ModerationInputTokens)
}

type moderationSummaryUserRepoStub struct {
	UserRepository
}

func (s *moderationSummaryUserRepoStub) DeductBalance(_ context.Context, _ int64, _ float64) error {
	return nil
}

func (s *moderationSummaryUserRepoStub) UpdateBalance(_ context.Context, _ int64, _ float64) error {
	return nil
}

type recordingUsageLogRepo struct {
	UsageLogRepository
	onCreate func(log *UsageLog)
}

func (r *recordingUsageLogRepo) Create(_ context.Context, log *UsageLog) (bool, error) {
	if r.onCreate != nil {
		r.onCreate(log)
	}
	return true, nil
}

func (r *recordingUsageLogRepo) CreateBestEffort(_ context.Context, log *UsageLog) error {
	if r.onCreate != nil {
		r.onCreate(log)
	}
	return nil
}
