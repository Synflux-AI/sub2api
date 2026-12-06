package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func newAccountOAuthUsageHistoryTestService(t *testing.T, retentionDays int) (*AccountOAuthUsageHistoryService, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	cfg := &config.Config{}
	cfg.AccountOAuthUsage.HistoryEnabled = true
	cfg.AccountOAuthUsage.HistoryRetentionDays = retentionDays
	svc := NewAccountOAuthUsageHistoryService(db, cfg)
	return svc, mock
}

func TestExtractOAuthUsage_OpenAICanonical(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 30, 15, 0, time.UTC)
	bucket := now.Truncate(time.Minute)
	reset5h := now.Add(3 * time.Hour)
	reset7d := now.Add(5 * 24 * time.Hour)

	row := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:               101,
		Platform:         PlatformOpenAI,
		Status:           StatusActive,
		Schedulable:      true,
		RateLimitResetAt: &reset5h,
		Extra: map[string]any{
			"codex_5h_used_percent":        float64(0),
			"codex_5h_reset_at":            reset5h.Format(time.RFC3339),
			"codex_7d_used_percent":        float64(1), // 1% 不得被误当 100%
			"codex_7d_reset_after_seconds": float64(432000),
			"codex_usage_updated_at":       now.Format(time.RFC3339),
			"email":                        "user@example.com",
			"chatgpt_account_id":           "acct_secret",
		},
	}, bucket, now)

	require.Equal(t, bucket, row.BucketTS)
	require.Equal(t, int64(101), row.AccountID)
	require.Equal(t, PlatformOpenAI, row.Platform)
	require.True(t, row.IsRateLimited)
	require.False(t, row.IsOverloaded)
	require.NotNil(t, row.Used5hPct)
	require.InDelta(t, 0.0, *row.Used5hPct, 1e-9)
	require.NotNil(t, row.Used7dPct)
	require.InDelta(t, 1.0, *row.Used7dPct, 1e-9)
	require.NotNil(t, row.Reset5hAt)
	require.True(t, row.Reset5hAt.Equal(reset5h))
	require.NotNil(t, row.Reset7dAt)
	require.True(t, row.Reset7dAt.Equal(reset7d))

	// >100 钳制为 100；缺 codex_usage_updated_at 时不得用当前时间伪造漂移的重置时间。
	clampedRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       102,
		Platform: PlatformOpenAI,
		Status:   StatusActive,
		Extra: map[string]any{
			"codex_5h_used_percent":        float64(125.5),
			"codex_5h_reset_after_seconds": float64(1800),
		},
	}, bucket, now)
	require.NotNil(t, clampedRow.Used5hPct)
	require.InDelta(t, 100.0, *clampedRow.Used5hPct, 1e-9)
	require.Nil(t, clampedRow.Reset5hAt)
	require.Nil(t, clampedRow.Used7dPct)
	require.Nil(t, clampedRow.Reset7dAt)
}

func TestExtractOAuthUsage_OpenAILegacyPrimarySecondary(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	// 标准布局：primary=7d (10080m), secondary=5h (300m)
	stdRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       1,
		Platform: PlatformOpenAI,
		Status:   StatusActive,
		Extra: map[string]any{
			"codex_primary_used_percent":          float64(42.5),
			"codex_primary_reset_after_seconds":   float64(36000),
			"codex_primary_window_minutes":        float64(10080),
			"codex_secondary_used_percent":        float64(12.0),
			"codex_secondary_reset_after_seconds": float64(7200),
			"codex_secondary_window_minutes":      float64(300),
			"codex_usage_updated_at":              now.Format(time.RFC3339),
		},
	}, now, now)
	require.NotNil(t, stdRow.Used5hPct)
	require.InDelta(t, 12.0, *stdRow.Used5hPct, 1e-9)
	require.NotNil(t, stdRow.Used7dPct)
	require.InDelta(t, 42.5, *stdRow.Used7dPct, 1e-9)
	require.NotNil(t, stdRow.Reset5hAt)
	require.True(t, stdRow.Reset5hAt.Equal(now.Add(7200*time.Second)))
	require.NotNil(t, stdRow.Reset7dAt)
	require.True(t, stdRow.Reset7dAt.Equal(now.Add(36000*time.Second)))

	// 反转布局：primary=5h (300m), secondary=7d (10080m)
	swappedRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       2,
		Platform: PlatformOpenAI,
		Status:   StatusActive,
		Extra: map[string]any{
			"codex_primary_used_percent":          float64(66.0),
			"codex_primary_reset_after_seconds":   float64(1800),
			"codex_primary_window_minutes":        float64(300),
			"codex_secondary_used_percent":        float64(88.0),
			"codex_secondary_reset_after_seconds": float64(86400),
			"codex_secondary_window_minutes":      float64(10080),
			"codex_usage_updated_at":              now.Format(time.RFC3339),
		},
	}, now, now)
	require.NotNil(t, swappedRow.Used5hPct)
	require.InDelta(t, 66.0, *swappedRow.Used5hPct, 1e-9)
	require.NotNil(t, swappedRow.Used7dPct)
	require.InDelta(t, 88.0, *swappedRow.Used7dPct, 1e-9)
}

func TestExtractOAuthUsage_Anthropic(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	winStart := now.Add(-1 * time.Hour)
	winEnd := now.Add(4 * time.Hour)
	reset7d := now.Add(6 * 24 * time.Hour)

	row := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:                  201,
		Platform:            PlatformAnthropic,
		Status:              StatusActive,
		Schedulable:         true,
		SessionWindowStart:  &winStart,
		SessionWindowEnd:    &winEnd,
		SessionWindowStatus: "allowed_warning",
		Extra: map[string]any{
			"session_window_utilization":      float64(0.29), // 避免 28.999999999999996
			"passive_usage_7d_utilization":    float64(1.0),
			"passive_usage_7d_reset":          float64(reset7d.UnixMilli()), // 毫秒时间戳应被正确换算
			"passive_usage_7d_oi_utilization": float64(0.15),
			"passive_usage_7d_oi_reset":       float64(reset7d.Unix()),
		},
	}, now, now)

	require.NotNil(t, row.Used5hPct)
	require.Equal(t, 29.0, *row.Used5hPct)
	require.NotNil(t, row.Used7dPct)
	require.Equal(t, 100.0, *row.Used7dPct)
	require.NotNil(t, row.Reset5hAt)
	require.True(t, row.Reset5hAt.Equal(winEnd))
	require.NotNil(t, row.Reset7dAt)
	require.Equal(t, reset7d.Unix(), row.Reset7dAt.Unix())

	var rawMap map[string]any
	require.NoError(t, json.Unmarshal([]byte(row.UsageRawJSON), &rawMap))
	require.Equal(t, "allowed_warning", rawMap["session_window_status"])
	require.Equal(t, winStart.Format(time.RFC3339), rawMap["session_window_start"])
	require.Equal(t, winEnd.Format(time.RFC3339), rawMap["session_window_end"])
	require.Contains(t, rawMap, "passive_usage_7d_oi_utilization")

	// 显式 0 保留 0.0；nil/缺失返回 nil
	zeroRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       202,
		Platform: PlatformAnthropic,
		Status:   StatusActive,
		Extra: map[string]any{
			"session_window_utilization":   float64(0),
			"passive_usage_7d_utilization": nil,
		},
	}, now, now)
	require.NotNil(t, zeroRow.Used5hPct)
	require.Equal(t, 0.0, *zeroRow.Used5hPct)
	require.Nil(t, zeroRow.Used7dPct)
	require.Nil(t, zeroRow.Reset5hAt)
	require.Nil(t, zeroRow.Reset7dAt)

	// 429 超限场景：ratioScale 必须无条件乘 100 再钳制到 100.0，避免 >1.0 被误写为 1.05%。
	overLimitRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:               203,
		Platform:         PlatformAnthropic,
		Status:           StatusActive,
		SessionWindowEnd: &winEnd,
		Extra: map[string]any{
			"session_window_utilization":   float64(1.05),
			"passive_usage_7d_utilization": float64(1.02),
			"passive_usage_7d_reset":       float64(reset7d.Unix()),
		},
	}, now, now)
	require.NotNil(t, overLimitRow.Used5hPct)
	require.Equal(t, 100.0, *overLimitRow.Used5hPct)
	require.NotNil(t, overLimitRow.Used7dPct)
	require.Equal(t, 100.0, *overLimitRow.Used7dPct)

	// 通用 five_hour map 中的比例超限（>1.0）同样应归一化并钳制为 100.0。
	genericOverRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       204,
		Platform: PlatformGemini,
		Status:   StatusActive,
		Extra: map[string]any{
			"five_hour": map[string]any{
				"utilization": 1.08,
				"resets_at":   winEnd.Format(time.RFC3339),
			},
		},
	}, now, now)
	require.NotNil(t, genericOverRow.Used5hPct)
	require.Equal(t, 100.0, *genericOverRow.Used5hPct)
}

func TestExtractOAuthUsage_Grok(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	weeklyEnd := now.Add(4 * 24 * time.Hour)

	weeklyRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       301,
		Platform: PlatformGrok,
		Status:   StatusActive,
		Extra: map[string]any{
			"grok_billing_snapshot": map[string]any{
				"period_type":   "weekly",
				"usage_percent": float64(37.5),
				"period_end":    weeklyEnd.Format(time.RFC3339),
			},
			"grok_sched_utilization": float64(82.0),
			"grok_sched_reset_at":    now.Add(2 * time.Hour).Format(time.RFC3339),
			"grok_usage_snapshot": map[string]any{
				"status_code": 200,
			},
		},
	}, now, now)

	// 24h 调度百分比不得污染 used_5h_pct，保留在 usage_raw 中。
	require.Nil(t, weeklyRow.Used5hPct)
	require.Nil(t, weeklyRow.Reset5hAt)
	require.NotNil(t, weeklyRow.Used7dPct)
	require.Equal(t, 37.5, *weeklyRow.Used7dPct)
	require.NotNil(t, weeklyRow.Reset7dAt)
	require.True(t, weeklyRow.Reset7dAt.Equal(weeklyEnd))

	var rawMap map[string]any
	require.NoError(t, json.Unmarshal([]byte(weeklyRow.UsageRawJSON), &rawMap))
	require.Contains(t, rawMap, "grok_billing_snapshot")
	require.Contains(t, rawMap, "grok_sched_utilization")
	require.Contains(t, rawMap, "grok_usage_snapshot")

	// 月度账单与非 weekly 口径不应写入 used_7d_pct 或 reset_7d_at。
	for _, pt := range []string{"monthly", "daily", ""} {
		nonWeeklyRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
			ID:       302,
			Platform: PlatformGrok,
			Status:   StatusActive,
			Extra: map[string]any{
				"grok_billing_snapshot": map[string]any{
					"period_type":   pt,
					"usage_percent": float64(12.5),
					"period_end":    now.Add(20 * 24 * time.Hour).Format(time.RFC3339),
				},
			},
		}, now, now)
		require.Nil(t, nonWeeklyRow.Used7dPct, "period_type=%q should not populate used_7d_pct", pt)
		require.Nil(t, nonWeeklyRow.Reset7dAt, "period_type=%q should not populate reset_7d_at", pt)
	}
}

func TestExtractOAuthUsage_AntigravityAndBuilder(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	reset5h := now.Add(2 * time.Hour)
	resetWeekly := now.Add(6 * 24 * time.Hour)

	usage := &UsageInfo{
		UpdatedAt:        &now,
		SubscriptionTier: "PRO",
		FiveHour: &UsageProgress{
			Utilization: 18.5,
			ResetsAt:    &reset5h,
		},
		AntigravityQuotaGroups: []*AntigravityQuotaGroup{
			{
				Key:  "gemini",
				Name: "Gemini",
				Windows: []*AntigravityQuotaWindow{
					{Window: "5h", Utilization: 45.0, ResetsAt: &reset5h},
					{Window: "weekly", Utilization: 20.0, ResetsAt: &resetWeekly},
				},
			},
			{
				Key:  "3p",
				Name: "Claude",
				Windows: []*AntigravityQuotaWindow{
					{Window: "5h", Utilization: 0.5, ResetsAt: &reset5h},
					{Window: "weekly", Utilization: 71.25, ResetsAt: &resetWeekly},
				},
			},
		},
		AntigravityQuota: map[string]*AntigravityModelQuota{
			"gemini-2.5-pro": {Utilization: 45.0, ResetTime: reset5h.Format(time.RFC3339)},
		},
	}

	snapshot := buildAntigravityUsageSnapshotExtra(usage, now)
	require.NotNil(t, snapshot)

	row := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       401,
		Platform: PlatformAntigravity,
		Status:   StatusActive,
		Extra: map[string]any{
			antigravityUsageSnapshotExtraKey: snapshot,
		},
	}, now, now)

	require.NotNil(t, row.Used5hPct)
	require.Equal(t, 45.0, *row.Used5hPct)
	require.NotNil(t, row.Used7dPct)
	require.Equal(t, 71.25, *row.Used7dPct)
	require.NotNil(t, row.Reset5hAt)
	require.True(t, row.Reset5hAt.Equal(reset5h))
	require.NotNil(t, row.Reset7dAt)
	require.True(t, row.Reset7dAt.Equal(resetWeekly))

	var rawMap map[string]any
	require.NoError(t, json.Unmarshal([]byte(row.UsageRawJSON), &rawMap))
	require.Contains(t, rawMap, antigravityUsageSnapshotExtraKey)

	// 验证仅存在 five_hour 且带有 0.5%（非比例小数）时的提取不误放缩。
	fallbackSnap := buildAntigravityUsageSnapshotExtra(&UsageInfo{
		UpdatedAt: &now,
		FiveHour:  &UsageProgress{Utilization: 0.5, ResetsAt: &reset5h},
	}, now)
	fallbackRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       402,
		Platform: PlatformAntigravity,
		Status:   StatusActive,
		Extra: map[string]any{
			antigravityUsageSnapshotExtraKey: fallbackSnap,
		},
	}, now, now)
	require.NotNil(t, fallbackRow.Used5hPct)
	require.Equal(t, 0.5, *fallbackRow.Used5hPct)
	require.Nil(t, fallbackRow.Used7dPct)
}

func TestExtractOAuthUsage_GeminiAndMissingValues(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	emptyRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:          501,
		Platform:    PlatformGemini,
		Status:      StatusActive,
		Schedulable: true,
		Extra: map[string]any{
			"drive_storage_limit": float64(15000000000),
			"drive_storage_usage": float64(123456),
		},
	}, now, now)
	require.Nil(t, emptyRow.Used5hPct)
	require.Nil(t, emptyRow.Used7dPct)
	require.Nil(t, emptyRow.Reset5hAt)
	require.Nil(t, emptyRow.Reset7dAt)

	var rawMap map[string]any
	require.NoError(t, json.Unmarshal([]byte(emptyRow.UsageRawJSON), &rawMap))
	require.Equal(t, float64(15000000000), rawMap["drive_storage_limit"])
	require.Equal(t, float64(123456), rawMap["drive_storage_usage"])

	noExtraRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       502,
		Platform: PlatformGemini,
		Status:   StatusActive,
	}, now, now)
	require.Equal(t, "{}", noExtraRow.UsageRawJSON)
	require.Nil(t, noExtraRow.Used5hPct)
	require.Nil(t, noExtraRow.Used7dPct)

	// 通用 five_hour / seven_day map 兜底（含 0..1 utilization 归一化）。
	nestedReset := now.Add(90 * time.Minute)
	genericRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       503,
		Platform: PlatformGemini,
		Status:   StatusActive,
		Extra: map[string]any{
			"five_hour": map[string]any{
				"utilization": 0.42,
				"resets_at":   nestedReset.Format(time.RFC3339),
			},
			"seven_day": map[string]any{
				"used_percent": 15.0,
			},
		},
	}, now, now)
	require.NotNil(t, genericRow.Used5hPct)
	require.Equal(t, 42.0, *genericRow.Used5hPct)
	require.NotNil(t, genericRow.Reset5hAt)
	require.True(t, genericRow.Reset5hAt.Equal(nestedReset))
	require.NotNil(t, genericRow.Used7dPct)
	require.Equal(t, 15.0, *genericRow.Used7dPct)
}

func TestExtractOAuthUsage_PrivacyAllowlistAndRateLimitFlags(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	future := now.Add(time.Minute)
	past := now.Add(-time.Minute)

	row := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:               601,
		Platform:         PlatformOpenAI,
		Status:           StatusError,
		Schedulable:      false,
		RateLimitResetAt: &now,    // == now 不算限流（仅 > NOW()）
		OverloadUntil:    &future, // > now 算过载
		Extra: map[string]any{
			"codex_5h_used_percent":      float64(55.0),
			"codex_fingerprint_seed":     "seed-secret",
			"email":                      "user@example.com",
			"chatgpt_account_id":         "acct-123",
			"workspace_id":               "ws-123",
			"organization_id":            "org-123",
			"custom_headers":             map[string]any{"x-secret": "abc"},
			"session_window_utilization": nil, // nil 键不得进入 usage_raw
		},
	}, now, now)

	require.False(t, row.IsRateLimited)
	require.True(t, row.IsOverloaded)
	require.False(t, row.Schedulable)
	require.Equal(t, StatusError, row.Status)

	var rawMap map[string]any
	require.NoError(t, json.Unmarshal([]byte(row.UsageRawJSON), &rawMap))
	require.Contains(t, rawMap, "codex_5h_used_percent")
	for _, forbidden := range []string{
		"codex_fingerprint_seed",
		"email",
		"chatgpt_account_id",
		"workspace_id",
		"organization_id",
		"custom_headers",
		"session_window_utilization",
	} {
		require.NotContains(t, rawMap, forbidden)
	}

	pastRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:               602,
		Platform:         PlatformOpenAI,
		Status:           StatusActive,
		RateLimitResetAt: &past,
		OverloadUntil:    nil,
	}, now, now)
	require.False(t, pastRow.IsRateLimited)
	require.False(t, pastRow.IsOverloaded)
}

func TestAccountOAuthUsageHistoryRunOnce(t *testing.T) {
	svc, mock := newAccountOAuthUsageHistoryTestService(t, 30)
	now := time.Date(2026, 5, 1, 12, 34, 45, 0, time.UTC)
	bucket := now.Truncate(time.Minute)
	reset5h := now.Add(2 * time.Hour)

	cols := []string{
		"id", "platform", "status", "schedulable",
		"rate_limit_reset_at", "overload_until",
		"session_window_start", "session_window_end",
		"session_window_status", "extra",
	}
	rows := sqlmock.NewRows(cols).
		AddRow(
			int64(11), "openai", "active", true,
			reset5h, nil,
			nil, nil,
			"", []byte(`{"codex_5h_used_percent":0,"codex_5h_reset_at":"2026-05-01T14:34:45Z"}`),
		).
		AddRow(
			int64(12), "gemini", "active", true,
			nil, nil,
			nil, nil,
			"", []byte(`{}`),
		)

	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, platform, status, schedulable, rate_limit_reset_at, overload_until, session_window_start, session_window_end, COALESCE(session_window_status, ''), COALESCE(extra, '{}'::jsonb) FROM accounts WHERE deleted_at IS NULL AND type = 'oauth' ORDER BY id ASC")).
		WillReturnRows(rows)

	mock.ExpectExec(`INSERT INTO account_oauth_usage_1m .* ON CONFLICT \(bucket_ts, account_id\) DO UPDATE SET .* updated_at = NOW\(\)$`).
		WithArgs(
			// row 1: account 11, used_5h_pct = 0.0 (非 nil), used_7d_pct = nil
			bucket, int64(11), "openai", "active", true, true, false,
			float64(0), nil, reset5h, nil, sqlmock.AnyArg(),
			// row 2: account 12, used_5h_pct = nil, used_7d_pct = nil
			bucket, int64(12), "gemini", "active", true, false, false,
			nil, nil, nil, nil, "{}",
		).
		WillReturnResult(sqlmock.NewResult(0, 2))

	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM account_oauth_usage_1m WHERE ctid IN (SELECT ctid FROM account_oauth_usage_1m WHERE bucket_ts < $1 LIMIT $2)")).
		WithArgs(now.UTC().Add(-30*24*time.Hour), accountOAuthUsagePurgeBatchSize).
		WillReturnResult(sqlmock.NewResult(0, 0))

	svc.RunOnce(context.Background(), now)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountOAuthUsageHistoryDeduplicateAndSort(t *testing.T) {
	b1 := time.Date(2026, 5, 1, 12, 0, 15, 0, time.UTC)
	b2 := time.Date(2026, 5, 1, 12, 1, 0, 0, time.UTC)
	p1 := 10.0
	p2 := 25.0

	got := deduplicateAndSortOAuthUsageRows([]accountOAuthUsageSnapshotRow{
		{BucketTS: b2, AccountID: 5, Platform: "openai", Used5hPct: &p1},
		{BucketTS: b1, AccountID: 9, Platform: "openai", Used5hPct: &p1},
		{BucketTS: b1, AccountID: 9, Platform: "openai", Used5hPct: &p2},
		{BucketTS: b1, AccountID: 2, Platform: "anthropic"},
		{BucketTS: b1, AccountID: 0, Platform: "invalid"},
	})
	require.Len(t, got, 3)
	require.Equal(t, int64(2), got[0].AccountID)
	require.Equal(t, b1.Truncate(time.Minute), got[0].BucketTS)
	require.Equal(t, int64(9), got[1].AccountID)
	require.NotNil(t, got[1].Used5hPct)
	require.Equal(t, 25.0, *got[1].Used5hPct)
	require.Equal(t, int64(5), got[2].AccountID)
}

func TestAccountOAuthUsageHistoryFlushAccounts(t *testing.T) {
	svc, mock := newAccountOAuthUsageHistoryTestService(t, 30)
	now := time.Date(2026, 5, 1, 12, 5, 30, 0, time.UTC)
	bucket := now.Truncate(time.Minute)

	cols := []string{
		"id", "platform", "status", "schedulable",
		"rate_limit_reset_at", "overload_until",
		"session_window_start", "session_window_end",
		"session_window_status", "extra",
	}
	rows := sqlmock.NewRows(cols).
		AddRow(
			int64(7), "anthropic", "active", false,
			nil, nil,
			nil, nil,
			"", []byte(`{"session_window_utilization":0.5}`),
		)

	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, platform, status, schedulable, rate_limit_reset_at, overload_until, session_window_start, session_window_end, COALESCE(session_window_status, ''), COALESCE(extra, '{}'::jsonb) FROM accounts WHERE id IN ($1, $2) AND deleted_at IS NULL AND type = 'oauth' ORDER BY id ASC")).
		WithArgs(int64(7), int64(9)).
		WillReturnRows(rows)

	mock.ExpectExec(`INSERT INTO account_oauth_usage_1m .* ON CONFLICT \(bucket_ts, account_id\) DO UPDATE SET .* updated_at = NOW\(\)$`).
		WithArgs(
			bucket, int64(7), "anthropic", "active", false, false, false,
			float64(50), nil, nil, nil, sqlmock.AnyArg(),
		).
		WillReturnResult(sqlmock.NewResult(0, 1))

	svc.FlushAccounts(context.Background(), []int64{9, 7, 7, -1, 0}, now)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountOAuthUsageHistoryNotifyLifecycle(t *testing.T) {
	svc, mock := newAccountOAuthUsageHistoryTestService(t, 30)
	fixedNow := time.Date(2026, 5, 1, 12, 0, 10, 0, time.UTC)
	svc.now = func() time.Time { return fixedNow }
	svc.flushDebounce = 15 * time.Millisecond

	cols := []string{
		"id", "platform", "status", "schedulable",
		"rate_limit_reset_at", "overload_until",
		"session_window_start", "session_window_end",
		"session_window_status", "extra",
	}
	// 启动时立即执行的 RunOnce：返回 0 行并执行一次保留清理。
	mock.ExpectQuery("SELECT .* FROM accounts WHERE deleted_at IS NULL AND type = 'oauth'").
		WillReturnRows(sqlmock.NewRows(cols))
	mock.ExpectExec("DELETE FROM account_oauth_usage_1m").
		WillReturnResult(sqlmock.NewResult(0, 0))

	// 防抖合并后的一批 FlushAccounts 查询与 UPSERT。
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, platform, status, schedulable, rate_limit_reset_at, overload_until, session_window_start, session_window_end, COALESCE(session_window_status, ''), COALESCE(extra, '{}'::jsonb) FROM accounts WHERE id IN ($1, $2) AND deleted_at IS NULL AND type = 'oauth' ORDER BY id ASC")).
		WithArgs(int64(11), int64(22)).
		WillReturnRows(sqlmock.NewRows(cols).AddRow(
			int64(11), "openai", "active", true,
			nil, nil, nil, nil, "", []byte(`{"codex_5h_used_percent":33}`),
		))
	mock.ExpectExec(`INSERT INTO account_oauth_usage_1m .* ON CONFLICT \(bucket_ts, account_id\) DO UPDATE SET .* updated_at = NOW\(\)$`).
		WillReturnResult(sqlmock.NewResult(0, 1))

	svc.Start()
	t.Cleanup(func() { svc.Stop() })

	// 等待启动时的初始 RunOnce（包含 drainPendingIDs + purgeExpired）完全结束。
	require.Eventually(t, func() bool {
		svc.mu.Lock()
		done := !svc.lastRetention.IsZero()
		svc.mu.Unlock()
		return done
	}, 2*time.Second, 5*time.Millisecond)

	// 并发触发多次变更通知，应合并为一次 FlushAccounts。
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			NotifyAccountOAuthUsageChanged(11, 22, 11, 0, -5)
		}()
	}
	wg.Wait()

	require.Eventually(t, func() bool {
		return mock.ExpectationsWereMet() == nil
	}, 2*time.Second, 10*time.Millisecond)

	svc.Stop()
	// 停止后调用通知必须为无阻塞空操作，不再触发 SQL。
	NotifyAccountOAuthUsageChanged(11)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountOAuthUsageHistoryRetention(t *testing.T) {
	cases := []struct {
		name string
		days int
		want time.Duration
	}{
		{name: "unset falls back to default", days: 0, want: 30 * 24 * time.Hour},
		{name: "negative falls back to default", days: -5, want: 30 * 24 * time.Hour},
		{name: "explicit one day", days: 1, want: 24 * time.Hour},
		{name: "configured days", days: 7, want: 7 * 24 * time.Hour},
		{name: "huge value caps at max", days: 1_000_000, want: accountOAuthUsageMaxRetentionDays * 24 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := newAccountOAuthUsageHistoryTestService(t, tc.days)
			require.Equal(t, tc.want, svc.retention())
		})
	}

	nilCfgSvc := NewAccountOAuthUsageHistoryService(nil, nil)
	require.Equal(t, 30*24*time.Hour, nilCfgSvc.retention())
}

func TestAccountOAuthUsageHistoryRetentionHourly(t *testing.T) {
	svc, mock := newAccountOAuthUsageHistoryTestService(t, 30)
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	cols := []string{
		"id", "platform", "status", "schedulable",
		"rate_limit_reset_at", "overload_until",
		"session_window_start", "session_window_end",
		"session_window_status", "extra",
	}

	// 第一次触发清理
	svc.lastRetention = now.Add(-time.Hour)
	mock.ExpectQuery("SELECT .* FROM accounts WHERE deleted_at IS NULL AND type = 'oauth'").
		WillReturnRows(sqlmock.NewRows(cols))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM account_oauth_usage_1m WHERE ctid IN (SELECT ctid FROM account_oauth_usage_1m WHERE bucket_ts < $1 LIMIT $2)")).
		WithArgs(now.Add(-30*24*time.Hour), accountOAuthUsagePurgeBatchSize).
		WillReturnResult(sqlmock.NewResult(0, 3))
	svc.RunOnce(context.Background(), now)

	// 10 分钟后再次运行：不应触发 DELETE
	mock.ExpectQuery("SELECT .* FROM accounts WHERE deleted_at IS NULL AND type = 'oauth'").
		WillReturnRows(sqlmock.NewRows(cols))
	svc.RunOnce(context.Background(), now.Add(10*time.Minute))

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountOAuthUsageHistoryDisabledStartIsNoop(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	cfg := &config.Config{}
	cfg.AccountOAuthUsage.HistoryEnabled = false
	svc := NewAccountOAuthUsageHistoryService(db, cfg)
	svc.Start()
	svc.Stop()

	accountOAuthUsageNotifierRegistry.RLock()
	registered := accountOAuthUsageNotifierRegistry.service
	accountOAuthUsageNotifierRegistry.RUnlock()
	require.Nil(t, registered)
	require.NoError(t, mock.ExpectationsWereMet())

	// 确保 Persist failure 场景下也不 panic、不阻塞
	svcEnabled, mockEnabled := newAccountOAuthUsageHistoryTestService(t, 30)
	mockEnabled.ExpectQuery("SELECT .* FROM accounts").WillReturnError(sql.ErrConnDone)
	mockEnabled.ExpectExec("DELETE FROM account_oauth_usage_1m").WillReturnResult(sqlmock.NewResult(0, 0))
	svcEnabled.RunOnce(context.Background(), time.Now().UTC())
	require.NoError(t, mockEnabled.ExpectationsWereMet())
}

func TestIsOAuthUsageRelevantExtraUpdate(t *testing.T) {
	require.True(t, IsOAuthUsageRelevantExtraUpdate(map[string]any{"codex_5h_used_percent": 10}))
	require.True(t, IsOAuthUsageRelevantExtraUpdate(map[string]any{"session_window_utilization": 0.5}))
	require.True(t, IsOAuthUsageRelevantExtraUpdate(map[string]any{"passive_usage_7d_utilization": 0.2}))
	require.True(t, IsOAuthUsageRelevantExtraUpdate(map[string]any{"grok_billing_snapshot": map[string]any{}}))
	require.True(t, IsOAuthUsageRelevantExtraUpdate(map[string]any{"antigravity_usage_snapshot": map[string]any{}}))
	require.True(t, IsOAuthUsageRelevantExtraUpdate(map[string]any{"gemini_5h_used_percent": 1}))
	require.True(t, IsOAuthUsageRelevantExtraUpdate(map[string]any{"model_rate_limits": map[string]any{}}))

	require.False(t, IsOAuthUsageRelevantExtraUpdate(nil))
	require.False(t, IsOAuthUsageRelevantExtraUpdate(map[string]any{}))
	require.False(t, IsOAuthUsageRelevantExtraUpdate(map[string]any{"codex_fingerprint_seed": "uuid"}))
	require.False(t, IsOAuthUsageRelevantExtraUpdate(map[string]any{"openai_compact_checked_at": "2026-05-01T00:00:00Z"}))
}

func TestExtractOAuthUsage_ExpiredWindowsResetToZero(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	expired := now.Add(-time.Minute)
	equalNow := now
	future := now.Add(2 * time.Hour)

	// OpenAI: 已过期 5h 归零为 0.0 且清空 reset；未过期 7d 保持原值；边界 == now 也算过期。
	openAIRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       701,
		Platform: PlatformOpenAI,
		Status:   StatusActive,
		Extra: map[string]any{
			"codex_5h_used_percent": 95.0,
			"codex_5h_reset_at":     expired.Format(time.RFC3339),
			"codex_7d_used_percent": 40.0,
			"codex_7d_reset_at":     future.Format(time.RFC3339),
		},
	}, now, now)
	require.NotNil(t, openAIRow.Used5hPct)
	require.Equal(t, 0.0, *openAIRow.Used5hPct)
	require.Nil(t, openAIRow.Reset5hAt)
	require.NotNil(t, openAIRow.Used7dPct)
	require.Equal(t, 40.0, *openAIRow.Used7dPct)
	require.NotNil(t, openAIRow.Reset7dAt)

	// Anthropic: reset == now 的 5h 与过期 7d 均归零为 0.0 并清空 reset。
	anthropicRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:               702,
		Platform:         PlatformAnthropic,
		Status:           StatusActive,
		SessionWindowEnd: &equalNow,
		Extra: map[string]any{
			"session_window_utilization":   0.98,
			"passive_usage_7d_utilization": 0.77,
			"passive_usage_7d_reset":       float64(expired.Unix()),
		},
	}, now, now)
	require.NotNil(t, anthropicRow.Used5hPct)
	require.Equal(t, 0.0, *anthropicRow.Used5hPct)
	require.Nil(t, anthropicRow.Reset5hAt)
	require.NotNil(t, anthropicRow.Used7dPct)
	require.Equal(t, 0.0, *anthropicRow.Used7dPct)
	require.Nil(t, anthropicRow.Reset7dAt)

	// Grok: weekly 已过期时 7d 归零并清空 reset。
	grokRow := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       703,
		Platform: PlatformGrok,
		Status:   StatusActive,
		Extra: map[string]any{
			"grok_billing_snapshot": map[string]any{
				"period_type":   "weekly",
				"usage_percent": 88.0,
				"period_end":    expired.Format(time.RFC3339),
			},
		},
	}, now, now)
	require.NotNil(t, grokRow.Used7dPct)
	require.Equal(t, 0.0, *grokRow.Used7dPct)
	require.Nil(t, grokRow.Reset7dAt)

	// Antigravity: 混合过期高占用组与未过期低占用组时，过期组归零，不应掩盖未过期组。
	antigravityMixed := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       704,
		Platform: PlatformAntigravity,
		Status:   StatusActive,
		Extra: map[string]any{
			antigravityUsageSnapshotExtraKey: map[string]any{
				"five_hour": map[string]any{
					"used_percent": 99.0,
					"resets_at":    expired.Format(time.RFC3339),
				},
				"quota_groups": []any{
					map[string]any{
						"key": "expired-group",
						"windows": []any{
							map[string]any{"window": "5h", "used_percent": 90.0, "resets_at": expired.Format(time.RFC3339)},
							map[string]any{"window": "weekly", "used_percent": 80.0, "resets_at": expired.Format(time.RFC3339)},
						},
					},
					map[string]any{
						"key": "active-group",
						"windows": []any{
							map[string]any{"window": "5h", "used_percent": 30.0, "resets_at": future.Format(time.RFC3339)},
						},
					},
				},
			},
		},
	}, now, now)
	require.NotNil(t, antigravityMixed.Used5hPct)
	require.Equal(t, 30.0, *antigravityMixed.Used5hPct)
	require.NotNil(t, antigravityMixed.Reset5hAt)
	require.True(t, antigravityMixed.Reset5hAt.Equal(future))
	require.NotNil(t, antigravityMixed.Used7dPct)
	require.Equal(t, 0.0, *antigravityMixed.Used7dPct)
	require.Nil(t, antigravityMixed.Reset7dAt)

	// 仅存在过期 reset 但 used 缺失时，仍保留 nil，不得凭空造出 0.0。
	missingUsed := buildAccountOAuthUsageSnapshotRow(accountOAuthUsageSourceRow{
		ID:       705,
		Platform: PlatformOpenAI,
		Status:   StatusActive,
		Extra: map[string]any{
			"codex_5h_reset_at": expired.Format(time.RFC3339),
		},
	}, now, now)
	require.Nil(t, missingUsed.Used5hPct)
	require.Nil(t, missingUsed.Reset5hAt)
}

func TestAccountOAuthUsageHistoryPurgeBatched(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-30 * 24 * time.Hour)
	deleteSQL := regexp.QuoteMeta("DELETE FROM account_oauth_usage_1m WHERE ctid IN (SELECT ctid FROM account_oauth_usage_1m WHERE bucket_ts < $1 LIMIT $2)")

	// 1. 多批删除直到不足 batchSize 时完成并推进 lastRetention
	svc, mock := newAccountOAuthUsageHistoryTestService(t, 30)
	svc.purgeBatchSize = 2
	svc.purgeMaxBatches = 5
	mock.ExpectExec(deleteSQL).WithArgs(cutoff, 2).WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(deleteSQL).WithArgs(cutoff, 2).WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(deleteSQL).WithArgs(cutoff, 2).WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, svc.purgeExpired(context.Background(), now))
	require.Equal(t, now, svc.lastRetention)
	require.NoError(t, mock.ExpectationsWereMet())

	// 2. 达到单轮最大批数上限时暂停，不推进 lastRetention 以便下一轮继续清理
	svcCap, mockCap := newAccountOAuthUsageHistoryTestService(t, 30)
	svcCap.purgeBatchSize = 2
	svcCap.purgeMaxBatches = 2
	mockCap.ExpectExec(deleteSQL).WithArgs(cutoff, 2).WillReturnResult(sqlmock.NewResult(0, 2))
	mockCap.ExpectExec(deleteSQL).WithArgs(cutoff, 2).WillReturnResult(sqlmock.NewResult(0, 2))

	require.NoError(t, svcCap.purgeExpired(context.Background(), now))
	require.True(t, svcCap.lastRetention.IsZero())
	require.NoError(t, mockCap.ExpectationsWereMet())

	// 3. 中途某批失败返回错误且不推进 lastRetention，此前已提交批不回滚
	svcErr, mockErr := newAccountOAuthUsageHistoryTestService(t, 30)
	svcErr.purgeBatchSize = 2
	svcErr.purgeMaxBatches = 5
	mockErr.ExpectExec(deleteSQL).WithArgs(cutoff, 2).WillReturnResult(sqlmock.NewResult(0, 2))
	mockErr.ExpectExec(deleteSQL).WithArgs(cutoff, 2).WillReturnError(sql.ErrConnDone)

	require.ErrorIs(t, svcErr.purgeExpired(context.Background(), now), sql.ErrConnDone)
	require.True(t, svcErr.lastRetention.IsZero())
	require.NoError(t, mockErr.ExpectationsWereMet())
}

func TestAccountOAuthUsageHistoryStopFinalFlush(t *testing.T) {
	svc, mock := newAccountOAuthUsageHistoryTestService(t, 30)
	fixedNow := time.Date(2026, 5, 1, 12, 0, 10, 0, time.UTC)
	svc.now = func() time.Time { return fixedNow }
	svc.flushDebounce = time.Hour // 长防抖窗口，确保只能靠 Stop() 触发最终 flush
	svc.stopFlushTimeout = time.Second

	cols := []string{
		"id", "platform", "status", "schedulable",
		"rate_limit_reset_at", "overload_until",
		"session_window_start", "session_window_end",
		"session_window_status", "extra",
	}
	mock.ExpectQuery("SELECT .* FROM accounts WHERE deleted_at IS NULL AND type = 'oauth'").
		WillReturnRows(sqlmock.NewRows(cols))
	mock.ExpectExec("DELETE FROM account_oauth_usage_1m").
		WillReturnResult(sqlmock.NewResult(0, 0))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, platform, status, schedulable, rate_limit_reset_at, overload_until, session_window_start, session_window_end, COALESCE(session_window_status, ''), COALESCE(extra, '{}'::jsonb) FROM accounts WHERE id IN ($1) AND deleted_at IS NULL AND type = 'oauth' ORDER BY id ASC")).
		WithArgs(int64(42)).
		WillReturnRows(sqlmock.NewRows(cols).AddRow(
			int64(42), "openai", "active", true,
			nil, nil, nil, nil, "", []byte(`{"codex_5h_used_percent":19}`),
		))
	mock.ExpectExec(`INSERT INTO account_oauth_usage_1m .* ON CONFLICT \(bucket_ts, account_id\) DO UPDATE SET .* updated_at = NOW\(\)$`).
		WillReturnResult(sqlmock.NewResult(0, 1))

	svc.Start()
	require.Eventually(t, func() bool {
		svc.mu.Lock()
		done := !svc.lastRetention.IsZero()
		svc.mu.Unlock()
		return done
	}, 2*time.Second, 5*time.Millisecond)

	NotifyAccountOAuthUsageChanged(42)
	svc.Stop()

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountOAuthUsageHistorySnapshotFailurePreservesPendingIDs(t *testing.T) {
	svc, mock := newAccountOAuthUsageHistoryTestService(t, 30)
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	svc.Notify(88, 99)
	drained := svc.drainPendingIDs()

	mock.ExpectQuery("SELECT .* FROM accounts").WillReturnError(sql.ErrConnDone)
	mock.ExpectExec("DELETE FROM account_oauth_usage_1m").WillReturnResult(sqlmock.NewResult(0, 0))

	ok := svc.runOnce(context.Background(), now)
	require.False(t, ok)
	svc.requeuePendingIDs(context.Background(), drained)

	got := svc.drainPendingIDs()
	require.Equal(t, []int64{88, 99}, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountOAuthUsageHistoryFlushAccountsStopsOnCanceledContext(t *testing.T) {
	svc, mock := newAccountOAuthUsageHistoryTestService(t, 30)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	svc.FlushAccounts(ctx, []int64{1, 2, 3}, time.Now().UTC())
	require.NoError(t, mock.ExpectationsWereMet())
}
