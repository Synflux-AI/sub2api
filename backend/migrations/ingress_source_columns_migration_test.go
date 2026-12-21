package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIngressSourceColumnsMigration(t *testing.T) {
	content, err := FS.ReadFile("272_add_ingress_source_columns.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	for _, want := range []string{
		"SET LOCAL lock_timeout = '5s';",
		"ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS ingress_host VARCHAR(128), ADD COLUMN IF NOT EXISTS ingress_node VARCHAR(128);",
		"ALTER TABLE ops_error_logs ADD COLUMN IF NOT EXISTS ingress_host VARCHAR(128), ADD COLUMN IF NOT EXISTS ingress_node VARCHAR(128);",
	} {
		require.Contains(t, sql, want)
	}

	upper := strings.ToUpper(sql)
	require.NotContains(t, upper, "NOT NULL", "hot table migration must keep new columns nullable to avoid table rewrite")
	require.NotContains(t, upper, "DEFAULT", "hot table migration must not add defaults on new nullable columns")
	require.NotContains(t, upper, "CREATE INDEX", "hot table transactional migration must not create blocking indexes")
}
