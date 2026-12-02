ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS model_rate_rules JSONB NOT NULL DEFAULT '[]'::jsonb;

COMMENT ON COLUMN groups.model_rate_rules IS
    'Per-group model rate rules (JSON array of {models, mode, multiplier}); exact match takes precedence over wildcards';
