-- 256_proxy_bandwidth_1m.sql
-- 上游代理带宽的分钟级历史（Issue #206 第二阶段）。
-- 实时展示继续走进程内 proxymetrics 采集器；本表只负责历史留存与跨实例归档，
-- 字段契约跨仓库冻结：linkyrouter 的 analytics 同步按 (bucket_ts, proxy_id) 单调游标追增量。
-- 行一旦写入不再修改（写入端使用 ON CONFLICT (proxy_id, bucket_ts) DO NOTHING）。

CREATE TABLE IF NOT EXISTS proxy_bandwidth_1m (
    proxy_id            BIGINT      NOT NULL,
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
    PRIMARY KEY (proxy_id, bucket_ts)
);

CREATE INDEX IF NOT EXISTS idx_proxy_bandwidth_1m_bucket_ts ON proxy_bandwidth_1m (bucket_ts);
