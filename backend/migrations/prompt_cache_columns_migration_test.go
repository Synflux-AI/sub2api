package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPromptCacheColumnsMigration(t *testing.T) {
	content, err := FS.ReadFile("277_add_prompt_cache_columns.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	for _, want := range []string{
		"SET LOCAL lock_timeout = '5s';",
		"SET LOCAL statement_timeout = '10min';",
		"ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS prompt_cache_key_source VARCHAR(32);",
		"ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS prompt_cache_key_hash VARCHAR(16);",
		"ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS prompt_cache_retention VARCHAR(16);",
	} {
		require.Contains(t, sql, want)
	}

	upper := strings.ToUpper(sql)
	require.NotContains(t, upper, "NOT NULL", "hot table migration must keep new columns nullable to avoid table rewrite")
	require.NotContains(t, upper, "DEFAULT", "hot table migration must not add defaults on new nullable columns")
	require.NotContains(t, upper, "CREATE INDEX", "hot table transactional migration must not create blocking indexes")
	require.NotContains(t, strings.ToLower(sql), "ops_error_logs", "prompt cache columns belong only on usage_logs")
}
