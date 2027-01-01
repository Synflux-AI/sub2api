-- 后置校验（响应模型一致性）命中写入 content_moderation_logs（action = response_model_mismatch），
-- 补充结构化明细列。全部允许 NULL 且无默认值（alert 的常量默认在 PG 11+ 同样只改元数据），
-- 不重写表、不建阻塞索引。
SET LOCAL lock_timeout = '5s';

ALTER TABLE content_moderation_logs ADD COLUMN IF NOT EXISTS upstream_account_id BIGINT;
ALTER TABLE content_moderation_logs ADD COLUMN IF NOT EXISTS upstream_sent_model VARCHAR(200);
ALTER TABLE content_moderation_logs ADD COLUMN IF NOT EXISTS upstream_response_model VARCHAR(200);
ALTER TABLE content_moderation_logs ADD COLUMN IF NOT EXISTS check_stage VARCHAR(32);
ALTER TABLE content_moderation_logs ADD COLUMN IF NOT EXISTS bytes_written BIGINT;
ALTER TABLE content_moderation_logs ADD COLUMN IF NOT EXISTS alert BOOLEAN NOT NULL DEFAULT FALSE;
