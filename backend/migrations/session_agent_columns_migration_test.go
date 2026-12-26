package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSessionAgentColumnsMigration(t *testing.T) {
	content, err := FS.ReadFile("273_add_session_agent_columns.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	for _, want := range []string{
		"SET LOCAL lock_timeout = '5s';",
		"ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS agent_id VARCHAR(255);",
		"ALTER TABLE ops_error_logs ADD COLUMN IF NOT EXISTS session_id VARCHAR(255);",
		"ALTER TABLE ops_error_logs ADD COLUMN IF NOT EXISTS agent_id VARCHAR(255);",
		"ALTER TABLE batch_image_jobs ADD COLUMN IF NOT EXISTS agent_id VARCHAR(255);",
	} {
		require.Contains(t, sql, want)
	}

	upper := strings.ToUpper(sql)
	require.NotContains(t, upper, "NOT NULL", "hot table migration must keep new columns nullable to avoid table rewrite")
	require.NotContains(t, upper, "DEFAULT", "hot table migration must not add defaults on new nullable columns")
	require.NotContains(t, upper, "CREATE INDEX", "hot table transactional migration must not create blocking indexes")
}
