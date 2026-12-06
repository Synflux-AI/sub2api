package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAccountOAuthUsage1mMigration 固定跨仓库字段契约：表名、列名、类型、主键与索引都不能漂移。
func TestAccountOAuthUsage1mMigration(t *testing.T) {
	content, err := FS.ReadFile("257_account_oauth_usage_1m.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS account_oauth_usage_1m",
		"bucket_ts TIMESTAMPTZ NOT NULL",
		"account_id BIGINT NOT NULL",
		"platform VARCHAR(32) NOT NULL DEFAULT ''",
		"status VARCHAR(32) NOT NULL DEFAULT ''",
		"schedulable BOOLEAN NOT NULL DEFAULT TRUE",
		"is_rate_limited BOOLEAN NOT NULL DEFAULT FALSE",
		"is_overloaded BOOLEAN NOT NULL DEFAULT FALSE",
		"used_5h_pct DOUBLE PRECISION NULL",
		"used_7d_pct DOUBLE PRECISION NULL",
		"reset_5h_at TIMESTAMPTZ NULL",
		"reset_7d_at TIMESTAMPTZ NULL",
		"usage_raw JSONB NOT NULL DEFAULT '{}'::jsonb",
		"updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()",
		"PRIMARY KEY (bucket_ts, account_id)",
		"CREATE INDEX IF NOT EXISTS idx_account_oauth_usage_1m_account_bucket ON account_oauth_usage_1m (account_id, bucket_ts DESC);",
		"CREATE INDEX IF NOT EXISTS idx_account_oauth_usage_1m_updated ON account_oauth_usage_1m (updated_at, account_id);",
	} {
		require.Contains(t, sql, want)
	}

	// Analytics 只读账号授权：角色存在才授权，缺失时跳过。
	require.Contains(t, sql, "IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'analytics_readonly')")
	require.Contains(t, sql, "GRANT SELECT ON account_oauth_usage_1m TO analytics_readonly;")
}
