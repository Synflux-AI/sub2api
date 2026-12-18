package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContentModerationRuleVersionsMigration(t *testing.T) {
	content, err := FS.ReadFile("266_content_moderation_rule_versions.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "CREATE TABLE IF NOT EXISTS content_moderation_rule_versions")
	require.Contains(t, sql, "UNIQUE (engine, version_code)")
	require.Contains(t, sql, "CREATE UNIQUE INDEX IF NOT EXISTS idx_content_moderation_rule_versions_active_engine ON content_moderation_rule_versions (engine) WHERE is_active = TRUE")
	require.Contains(t, sql, "CREATE INDEX IF NOT EXISTS idx_content_moderation_rule_versions_engine_created ON content_moderation_rule_versions (engine, created_at DESC, id DESC)")
}

func TestContentModerationRuleVersionsEnabledCategoriesMigration(t *testing.T) {
	content, err := FS.ReadFile("267_content_moderation_rule_versions_enabled_categories.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "ALTER TABLE content_moderation_rule_versions ADD COLUMN IF NOT EXISTS enabled_categories JSONB")
}
