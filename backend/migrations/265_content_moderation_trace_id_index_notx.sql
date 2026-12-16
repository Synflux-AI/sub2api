CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_content_moderation_logs_trace_id
    ON content_moderation_logs (trace_id) WHERE trace_id IS NOT NULL;
