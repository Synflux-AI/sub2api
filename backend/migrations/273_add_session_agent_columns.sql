-- 为 usage_logs、ops_error_logs、batch_image_jobs 补充 session_id / agent_id 可空无默认列，
-- 实现用量与运维错误日志的会话及子 Agent 关联。
-- PostgreSQL 11+ 对允许 NULL 且无默认值的 ADD COLUMN 仅做元数据变更，不重写大表，不建阻塞索引。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '10min';

ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS agent_id VARCHAR(255);
ALTER TABLE ops_error_logs ADD COLUMN IF NOT EXISTS session_id VARCHAR(255);
ALTER TABLE ops_error_logs ADD COLUMN IF NOT EXISTS agent_id VARCHAR(255);
ALTER TABLE batch_image_jobs ADD COLUMN IF NOT EXISTS agent_id VARCHAR(255);
