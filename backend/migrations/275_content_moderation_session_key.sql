SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '10min';
ALTER TABLE content_moderation_logs ADD COLUMN IF NOT EXISTS session_key VARCHAR(128);
