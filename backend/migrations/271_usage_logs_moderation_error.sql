-- usage_logs 补充内容风控失败降级原因（仅 moderation_status = 'error_bypass' 时写入安全截断摘要，允许 NULL）。
-- PG 11+ 元数据级瞬时加列，不带默认值重写，不建阻塞索引。
ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS moderation_error VARCHAR(256);
