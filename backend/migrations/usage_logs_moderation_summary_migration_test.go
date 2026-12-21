package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUsageLogsModerationSummaryMigration(t *testing.T) {
	content, err := FS.ReadFile("270_usage_logs_moderation_summary.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	for _, want := range []string{
		"ALTER TABLE usage_logs",
		"ADD COLUMN IF NOT EXISTS moderation_status VARCHAR(32)",
		"ADD COLUMN IF NOT EXISTS moderation_highest_score DOUBLE PRECISION",
		"ADD COLUMN IF NOT EXISTS moderation_highest_category VARCHAR(64)",
		"ADD COLUMN IF NOT EXISTS moderation_input_tokens INTEGER",
	} {
		require.Contains(t, sql, want)
	}
	upper := strings.ToUpper(sql)
	require.NotContains(t, upper, "NOT NULL", "usage_logs migration must keep new columns nullable to avoid table rewrite")
	require.NotContains(t, upper, "DEFAULT", "usage_logs migration must not add defaults on new nullable columns")
	require.NotContains(t, upper, "CREATE INDEX", "usage_logs transactional migration must not create blocking indexes")
}

func TestUsageLogsModerationErrorMigration(t *testing.T) {
	content, err := FS.ReadFile("271_usage_logs_moderation_error.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	for _, want := range []string{
		"ALTER TABLE usage_logs",
		"ADD COLUMN IF NOT EXISTS moderation_error VARCHAR(256)",
	} {
		require.Contains(t, sql, want)
	}
	upper := strings.ToUpper(sql)
	require.NotContains(t, upper, "NOT NULL", "usage_logs migration must keep moderation_error nullable to avoid table rewrite")
	require.NotContains(t, upper, "DEFAULT", "usage_logs migration must not add defaults on moderation_error")
	require.NotContains(t, upper, "CREATE INDEX", "usage_logs transactional migration must not create blocking indexes")
}
