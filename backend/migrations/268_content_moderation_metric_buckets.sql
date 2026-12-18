CREATE TABLE IF NOT EXISTS content_moderation_metric_buckets (
    bucket_start TIMESTAMPTZ PRIMARY KEY,
    pre_block_checked BIGINT NOT NULL DEFAULT 0,
    pre_block_allowed BIGINT NOT NULL DEFAULT 0,
    pre_block_blocked BIGINT NOT NULL DEFAULT 0,
    pre_block_errors BIGINT NOT NULL DEFAULT 0,
    pre_block_latency_total_ms BIGINT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
