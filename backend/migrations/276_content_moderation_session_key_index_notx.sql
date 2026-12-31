CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_content_moderation_logs_session_key_created_at
    ON content_moderation_logs (session_key, created_at DESC)
    WHERE session_key IS NOT NULL;
