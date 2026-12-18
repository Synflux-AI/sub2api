ALTER TABLE content_moderation_rule_versions
    ADD COLUMN IF NOT EXISTS enabled_categories JSONB;
