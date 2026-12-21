package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContentModerationMetricBucketsMigration(t *testing.T) {
	content, err := FS.ReadFile("268_content_moderation_metric_buckets.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS content_moderation_metric_buckets",
		"bucket_start TIMESTAMPTZ PRIMARY KEY",
		"pre_block_checked BIGINT NOT NULL DEFAULT 0",
		"pre_block_allowed BIGINT NOT NULL DEFAULT 0",
		"pre_block_blocked BIGINT NOT NULL DEFAULT 0",
		"pre_block_errors BIGINT NOT NULL DEFAULT 0",
		"pre_block_latency_total_ms BIGINT NOT NULL DEFAULT 0",
		"updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()",
	} {
		require.Contains(t, sql, want)
	}
}

func TestContentModerationMetricBucketsUsageMigration(t *testing.T) {
	content, err := FS.ReadFile("269_content_moderation_metric_buckets_usage.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	for _, want := range []string{
		"ALTER TABLE content_moderation_metric_buckets",
		"ADD COLUMN IF NOT EXISTS audit_api_calls BIGINT NOT NULL DEFAULT 0",
		"ADD COLUMN IF NOT EXISTS audit_cache_hits BIGINT NOT NULL DEFAULT 0",
		"ADD COLUMN IF NOT EXISTS audit_input_tokens BIGINT NOT NULL DEFAULT 0",
		"ADD COLUMN IF NOT EXISTS audit_output_tokens BIGINT NOT NULL DEFAULT 0",
		"ADD COLUMN IF NOT EXISTS audit_cost_nano_usd BIGINT NOT NULL DEFAULT 0",
	} {
		require.Contains(t, sql, want)
	}
}
