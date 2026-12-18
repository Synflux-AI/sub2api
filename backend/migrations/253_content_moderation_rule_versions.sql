CREATE TABLE IF NOT EXISTS content_moderation_rule_versions (
    id BIGSERIAL PRIMARY KEY,
    engine VARCHAR(32) NOT NULL DEFAULT 'typesafe',
    version_code VARCHAR(64) NOT NULL,
    common_prefix TEXT NOT NULL,
    rules JSONB NOT NULL,
    note TEXT NOT NULL DEFAULT '',
    created_by VARCHAR(255) NOT NULL DEFAULT '',
    is_active BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_content_moderation_rule_versions_engine_code UNIQUE (engine, version_code)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_content_moderation_rule_versions_active_engine
    ON content_moderation_rule_versions (engine)
    WHERE is_active = TRUE;

CREATE INDEX IF NOT EXISTS idx_content_moderation_rule_versions_engine_created
    ON content_moderation_rule_versions (engine, created_at DESC, id DESC);
