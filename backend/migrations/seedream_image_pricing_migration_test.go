package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSeedreamImagePricingMigration(t *testing.T) {
	content, err := FS.ReadFile("259_seedream_image_pricing.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "ALTER TABLE channel_model_pricing ADD COLUMN IF NOT EXISTS image_pricing JSONB NULL")
	require.Contains(t, sql, "ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS image_reference_count INTEGER NULL")
	require.Contains(t, sql, "ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS image_mode VARCHAR(16) NULL")
	require.NotContains(t, strings.ToUpper(sql), "UPDATE ")
}
