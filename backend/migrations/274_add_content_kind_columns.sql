-- 为 usage_logs、ops_error_logs 补充 content_kind / content_initiator 可空无默认列，
-- 仅记录纯内存分类枚举元数据，不落盘正文或摘要。
-- PostgreSQL 11+ 对允许 NULL 且无默认值的 ADD COLUMN 仅做元数据变更，不重写大表，不建阻塞索引。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '10min';

ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS content_kind VARCHAR(32);
ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS content_initiator VARCHAR(32);
ALTER TABLE ops_error_logs ADD COLUMN IF NOT EXISTS content_kind VARCHAR(32);
ALTER TABLE ops_error_logs ADD COLUMN IF NOT EXISTS content_initiator VARCHAR(32);
