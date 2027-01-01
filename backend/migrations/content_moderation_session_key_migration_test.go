package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContentModerationSessionKeyMigrations(t *testing.T) {
	colRaw, err := FS.ReadFile("275_content_moderation_session_key.sql")
	require.NoError(t, err)
	colSQL := strings.ToUpper(strings.Join(strings.Fields(string(colRaw)), " "))
	require.Contains(t, colSQL, "SET LOCAL LOCK_TIMEOUT = '5S';")
	require.Contains(t, colSQL, "SET LOCAL STATEMENT_TIMEOUT = '10MIN';")
	require.Contains(t, colSQL, "ALTER TABLE CONTENT_MODERATION_LOGS ADD COLUMN IF NOT EXISTS SESSION_KEY VARCHAR(128);")
	for _, disallowed := range []string{"NOT NULL", "DEFAULT", "CHECK (", "DROP COLUMN", "UPDATE CONTENT_MODERATION_LOGS", "CONCURRENTLY"} {
		require.NotContains(t, colSQL, disallowed)
	}

	idxName := "276_content_moderation_session_key_index_notx.sql"
	require.True(t, strings.HasSuffix(idxName, "_notx.sql"))
	idxRaw, err := FS.ReadFile(idxName)
	require.NoError(t, err)
	idxSQL := strings.Join(strings.Fields(string(idxRaw)), " ")
	require.Contains(t, idxSQL, "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_content_moderation_logs_session_key_created_at ON content_moderation_logs (session_key, created_at DESC) WHERE session_key IS NOT NULL")
	upperIdx := strings.ToUpper(idxSQL)
	for _, disallowed := range []string{"BEGIN", "COMMIT", "SET LOCAL"} {
		require.NotContains(t, upperIdx, disallowed)
	}
}
