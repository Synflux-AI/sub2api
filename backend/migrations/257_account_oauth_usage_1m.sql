-- 257_account_oauth_usage_1m.sql
-- OAuth 上游渠道账号的使用百分比与状态分钟级历史（Item #265）。
-- 实时调度继续读取 accounts 表及内存/Redis 缓存；本表负责持续分钟级快照与状态变更留存，
-- 供 linkyrouter/analytics 同步至 ClickHouse 并计算周期用量流速。
-- 字段契约跨仓库冻结：表名、列名、类型、主键与索引不可擅自修改。

CREATE TABLE IF NOT EXISTS account_oauth_usage_1m (
    bucket_ts       TIMESTAMPTZ NOT NULL,
    account_id      BIGINT NOT NULL,
    platform        VARCHAR(32) NOT NULL DEFAULT '',
    status          VARCHAR(32) NOT NULL DEFAULT '',
    schedulable     BOOLEAN NOT NULL DEFAULT TRUE,
    is_rate_limited BOOLEAN NOT NULL DEFAULT FALSE,
    is_overloaded   BOOLEAN NOT NULL DEFAULT FALSE,
    used_5h_pct     DOUBLE PRECISION NULL,
    used_7d_pct     DOUBLE PRECISION NULL,
    reset_5h_at     TIMESTAMPTZ NULL,
    reset_7d_at     TIMESTAMPTZ NULL,
    usage_raw       JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (bucket_ts, account_id)
);

CREATE INDEX IF NOT EXISTS idx_account_oauth_usage_1m_account_bucket ON account_oauth_usage_1m (account_id, bucket_ts DESC);
CREATE INDEX IF NOT EXISTS idx_account_oauth_usage_1m_updated ON account_oauth_usage_1m (updated_at, account_id);

-- 部署里配了 Analytics 只读账号时顺带授权；没有这个角色（未接 Analytics 的部署）就跳过。
-- 缺授权时同步侧拿到的是权限错误而不是「表不存在」，会走失败分支而不是优雅跳过。
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'analytics_readonly') THEN
        GRANT SELECT ON account_oauth_usage_1m TO analytics_readonly;
    END IF;
END
$$;
