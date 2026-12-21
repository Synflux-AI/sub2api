-- Scheduled test history keeps the same pelican verdict fields as account_test_logs.
-- NULL means the result is not a pelican SVG test.
ALTER TABLE account_test_logs ADD COLUMN IF NOT EXISTS pelican_verdict VARCHAR(20);
ALTER TABLE account_test_logs ADD COLUMN IF NOT EXISTS pelican_failed_rules JSONB;
ALTER TABLE account_test_logs ADD COLUMN IF NOT EXISTS pelican_svg_bytes INT;
ALTER TABLE account_test_logs ADD COLUMN IF NOT EXISTS pelican_curve_commands INT;
ALTER TABLE account_test_logs ADD COLUMN IF NOT EXISTS pelican_primitive_count INT;
ALTER TABLE account_test_logs ADD COLUMN IF NOT EXISTS pelican_group_count INT;

ALTER TABLE scheduled_test_results ADD COLUMN IF NOT EXISTS pelican_verdict VARCHAR(20);
ALTER TABLE scheduled_test_results ADD COLUMN IF NOT EXISTS pelican_failed_rules JSONB;
ALTER TABLE scheduled_test_results ADD COLUMN IF NOT EXISTS pelican_svg_bytes INT;
ALTER TABLE scheduled_test_results ADD COLUMN IF NOT EXISTS pelican_curve_commands INT;
ALTER TABLE scheduled_test_results ADD COLUMN IF NOT EXISTS pelican_primitive_count INT;
ALTER TABLE scheduled_test_results ADD COLUMN IF NOT EXISTS pelican_group_count INT;
