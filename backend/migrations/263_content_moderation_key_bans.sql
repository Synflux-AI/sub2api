ALTER TABLE api_keys
    ADD COLUMN IF NOT EXISTS moderation_banned_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS moderation_ban_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE content_moderation_logs
    ADD COLUMN IF NOT EXISTS penalty_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS auto_banned_scope VARCHAR(16) NOT NULL DEFAULT '';
