-- 253_account_test_logs.sql
-- 管理端账号测试存档：手动、批量、定时测试每次一行。这张表只写不读：后台列表读 Analytics 同步到
-- ClickHouse 的副本（account_test_events），不在这里另开查询接口。
-- created_at 是写入时刻（数据库 NOW()），也是同步游标；测试开始时刻另存 started_at。测试结束才写入，
-- 视频测试能跑几分钟，拿开始时间当游标会把晚写入的行永久漏掉。每行只 INSERT 一次，不 UPDATE。
-- 账号名与平台存快照，不加外键：账号删了旧记录照样看得懂。默认不清理。

CREATE TABLE IF NOT EXISTS account_test_logs (
    id             BIGSERIAL PRIMARY KEY,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at     TIMESTAMPTZ NOT NULL,
    source         VARCHAR(20) NOT NULL DEFAULT 'manual',
    account_id     BIGINT NOT NULL,
    account_name   VARCHAR(255) NOT NULL DEFAULT '',
    platform       VARCHAR(50) NOT NULL DEFAULT '',
    model          VARCHAR(200) NOT NULL DEFAULT '',
    mode           VARCHAR(50) NOT NULL DEFAULT '',
    operator_id    BIGINT,
    operator_email VARCHAR(255) NOT NULL DEFAULT '',
    status         VARCHAR(20) NOT NULL DEFAULT 'failed',
    latency_ms     BIGINT NOT NULL DEFAULT 0,
    response_text  TEXT NOT NULL DEFAULT '',
    error_message  TEXT NOT NULL DEFAULT '',
    prompt         TEXT NOT NULL DEFAULT '',
    recovered      BOOLEAN NOT NULL DEFAULT false,
    pelican_verdict         VARCHAR(20),
    pelican_failed_rules    JSONB,
    pelican_svg_bytes       INT,
    pelican_curve_commands  INT,
    pelican_primitive_count INT,
    pelican_group_count     INT
);

CREATE INDEX IF NOT EXISTS idx_account_test_logs_created_id ON account_test_logs (created_at, id);

-- 这些列保持 NULL 表示非 pelican 测试，便于巡检脚本按 pelican_verdict 过滤。
ALTER TABLE account_test_logs ADD COLUMN IF NOT EXISTS pelican_verdict VARCHAR(20);
ALTER TABLE account_test_logs ADD COLUMN IF NOT EXISTS pelican_failed_rules JSONB;
ALTER TABLE account_test_logs ADD COLUMN IF NOT EXISTS pelican_svg_bytes INT;
ALTER TABLE account_test_logs ADD COLUMN IF NOT EXISTS pelican_curve_commands INT;
ALTER TABLE account_test_logs ADD COLUMN IF NOT EXISTS pelican_primitive_count INT;
ALTER TABLE account_test_logs ADD COLUMN IF NOT EXISTS pelican_group_count INT;


-- 部署里配了 Analytics 只读账号时顺带授权；没有这个角色（未接 Analytics 的部署）就跳过。
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'analytics_readonly') THEN
        GRANT SELECT ON account_test_logs TO analytics_readonly;
    END IF;
END $$;
