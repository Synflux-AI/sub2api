//go:build unit

package repository

import (
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestSafeDateFormat(t *testing.T) {
	tests := []struct {
		name        string
		granularity string
		expected    string
	}{
		// 合法值
		{"hour", "hour", "YYYY-MM-DD HH24:00"},
		{"day", "day", "YYYY-MM-DD"},
		{"week", "week", "IYYY-IW"},
		{"month", "month", "YYYY-MM"},

		// 非法值回退到默认
		{"空字符串", "", "YYYY-MM-DD"},
		{"未知粒度 year", "year", "YYYY-MM-DD"},
		{"未知粒度 minute", "minute", "YYYY-MM-DD"},

		// 恶意字符串
		{"SQL 注入尝试", "'; DROP TABLE users; --", "YYYY-MM-DD"},
		{"带引号", "day'", "YYYY-MM-DD"},
		{"带括号", "day)", "YYYY-MM-DD"},
		{"Unicode", "日", "YYYY-MM-DD"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := safeDateFormat(tc.granularity)
			require.Equal(t, tc.expected, got, "safeDateFormat(%q)", tc.granularity)
		})
	}
}

func TestBuildUsageLogBatchInsertQuery_UsesConflictDoNothing(t *testing.T) {
	log := &service.UsageLog{
		UserID:       1,
		APIKeyID:     2,
		AccountID:    3,
		RequestID:    "req-batch-no-update",
		Model:        "gpt-5",
		InputTokens:  10,
		OutputTokens: 5,
		TotalCost:    1.2,
		ActualCost:   1.2,
		CreatedAt:    time.Now().UTC(),
	}
	prepared := prepareUsageLogInsert(log)

	query, _ := buildUsageLogBatchInsertQuery([]string{usageLogBatchKey(log.RequestID, log.APIKeyID)}, map[string]usageLogInsertPrepared{
		usageLogBatchKey(log.RequestID, log.APIKeyID): prepared,
	})

	require.Contains(t, query, "ON CONFLICT (request_id, api_key_id) DO NOTHING")
	require.NotContains(t, strings.ToUpper(query), "DO UPDATE")
}

func TestResolveAccountTodayAndWindowBounds(t *testing.T) {
	baseToday := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	earlierWindow := baseToday.Add(-5 * 24 * time.Hour)
	laterWindow := baseToday.Add(2 * time.Hour)

	t.Run("window earlier than today uses window as minStart", func(t *testing.T) {
		today, window, minStart := resolveAccountTodayAndWindowBounds(baseToday, earlierWindow)
		require.True(t, baseToday.Equal(today))
		require.True(t, earlierWindow.Equal(window))
		require.True(t, earlierWindow.Equal(minStart))
	})

	t.Run("today earlier than window uses today as minStart", func(t *testing.T) {
		today, window, minStart := resolveAccountTodayAndWindowBounds(baseToday, laterWindow)
		require.True(t, baseToday.Equal(today))
		require.True(t, laterWindow.Equal(window))
		require.True(t, baseToday.Equal(minStart))
	})

	t.Run("zero window falls back to today", func(t *testing.T) {
		today, window, minStart := resolveAccountTodayAndWindowBounds(baseToday, time.Time{})
		require.True(t, baseToday.Equal(today))
		require.True(t, baseToday.Equal(window))
		require.True(t, baseToday.Equal(minStart))
	})

	t.Run("zero today falls back to timezone today", func(t *testing.T) {
		before := timezone.Today()
		today, window, minStart := resolveAccountTodayAndWindowBounds(time.Time{}, time.Time{})
		after := timezone.Today()
		require.False(t, today.IsZero())
		require.True(t, today.Equal(before) || today.Equal(after))
		require.True(t, today.Equal(window))
		require.True(t, today.Equal(minStart))
	})
}

func TestBuildAccountTodayAndWindowStatsQuery(t *testing.T) {
	query := buildAccountTodayAndWindowStatsQuery()
	require.Contains(t, query, "WHERE account_id = $1 AND created_at >= $4")
	require.NotContains(t, strings.ToUpper(query), "LEAST(")
	require.Contains(t, query, "FILTER (WHERE created_at >= $2)")
	require.Contains(t, query, "FILTER (WHERE created_at >= $3)")
	require.Contains(t, query, "COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1)")
	require.Contains(t, query, "total_cost")
	require.Contains(t, query, "actual_cost")
}
