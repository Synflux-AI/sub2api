-- 为 usage_logs 补充 prompt_cache_key_source / prompt_cache_key_hash / prompt_cache_retention
-- 可空无默认列，仅记录实际出站上游的轻量缓存诊断元数据。
-- PostgreSQL 11+ 对允许 NULL 且无默认值的 ADD COLUMN 仅做元数据变更，不重写大表，不建阻塞索引。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '10min';

ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS prompt_cache_key_source VARCHAR(32);
ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS prompt_cache_key_hash VARCHAR(16);
ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS prompt_cache_retention VARCHAR(16);
