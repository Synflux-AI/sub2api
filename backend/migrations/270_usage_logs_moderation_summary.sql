-- usage_logs 轻量内容风控摘要列（全部允许 NULL，PG 11+ 元数据级瞬时变更，不触发大表重写）。
-- 禁止在此事务迁移中为 usage_logs 新建阻塞索引。
-- moderation_status 取值：
--   passed           —— 审核 API 实审通过（flagged=false）
--   cache_hit        —— 命中干净内容本地快速缓存放行
--   error_bypass     —— 审核 API 报错/超时后 fail-open 降级放行
--   log_only_flagged —— 仅记录白名单用户命中风控规则但放行
--   NULL             —— 未纳入风控、采样跳过、异步观察模式或历史记录
ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS moderation_status VARCHAR(32),
    ADD COLUMN IF NOT EXISTS moderation_highest_score DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS moderation_highest_category VARCHAR(64),
    ADD COLUMN IF NOT EXISTS moderation_input_tokens INTEGER;
