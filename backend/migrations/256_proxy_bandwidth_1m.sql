-- 256_proxy_bandwidth_1m.sql
-- 上游代理带宽的分钟级历史（Issue #206 第二阶段）。
-- 实时展示继续走进程内 proxymetrics 采集器；本表只负责历史留存与跨实例归档，
-- 字段契约跨仓库冻结：linkyrouter 的 analytics 同步按 (bucket_ts, proxy_id) 单调游标追增量。
-- 多副本部署时每个实例只看到自己那份流量，因此按 instance_id 分行，消费端跨实例求和；
-- 同一 (proxy_id, instance_id, bucket_ts) 只写一次（ON CONFLICT DO NOTHING 保证重试幂等）。
-- 行一旦写入不再修改。

CREATE TABLE IF NOT EXISTS proxy_bandwidth_1m (
    proxy_id            BIGINT      NOT NULL,
    instance_id         TEXT        NOT NULL,   -- 写入实例标识：PROXY_BANDWIDTH_INSTANCE_ID 或 hostname
    bucket_ts           TIMESTAMPTZ NOT NULL,   -- 分钟对齐，UTC
    tx_bytes            BIGINT      NOT NULL DEFAULT 0,
    rx_bytes            BIGINT      NOT NULL DEFAULT 0,
    peak_tx_bps         BIGINT      NOT NULL DEFAULT 0,  -- 该分钟内 1 秒桶的最大上行速率
    peak_rx_bps         BIGINT      NOT NULL DEFAULT 0,
    active_conns_max    INT         NOT NULL DEFAULT 0,
    upload_p50_ms       INT,                    -- 无样本时为 NULL
    upload_p95_ms       INT,                    -- 无样本时为 NULL
    upload_sample_count INT         NOT NULL DEFAULT 0,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (proxy_id, instance_id, bucket_ts)
);

CREATE INDEX IF NOT EXISTS idx_proxy_bandwidth_1m_bucket_ts ON proxy_bandwidth_1m (bucket_ts);

-- 部署里配了 Analytics 只读账号时顺带授权；没有这个角色（未接 Analytics 的部署）就跳过。
-- 缺授权时同步侧拿到的是权限错误而不是「表不存在」，会走失败分支而不是优雅跳过。
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'analytics_readonly') THEN
        GRANT SELECT ON proxy_bandwidth_1m TO analytics_readonly;
    END IF;
END $$;
