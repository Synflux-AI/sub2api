package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestProxyBandwidth1mMigration 固定跨仓库字段契约：表名、列名、类型、主键与索引都不能漂移。
func TestProxyBandwidth1mMigration(t *testing.T) {
	content, err := FS.ReadFile("256_proxy_bandwidth_1m.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS proxy_bandwidth_1m",
		"proxy_id BIGINT NOT NULL",
		"instance_id TEXT NOT NULL",
		"bucket_ts TIMESTAMPTZ NOT NULL",
		"tx_bytes BIGINT NOT NULL DEFAULT 0",
		"rx_bytes BIGINT NOT NULL DEFAULT 0",
		"peak_tx_bps BIGINT NOT NULL DEFAULT 0",
		"peak_rx_bps BIGINT NOT NULL DEFAULT 0",
		"active_conns_max INT NOT NULL DEFAULT 0",
		"upload_p50_ms INT",
		"upload_p95_ms INT",
		"upload_sample_count INT NOT NULL DEFAULT 0",
		"created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()",
		"PRIMARY KEY (proxy_id, instance_id, bucket_ts)",
		"CREATE INDEX IF NOT EXISTS idx_proxy_bandwidth_1m_bucket_ts ON proxy_bandwidth_1m (bucket_ts)",
	} {
		require.Contains(t, sql, want)
	}

	// Analytics 只读账号的授权与 253 同款：角色存在才授权，缺失时跳过。
	require.Contains(t, sql, "IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'analytics_readonly')")
	require.Contains(t, sql, "GRANT SELECT ON proxy_bandwidth_1m TO analytics_readonly;")
}
