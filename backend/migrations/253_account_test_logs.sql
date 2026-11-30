-- 253_account_test_logs.sql
-- 管理端账号测试存档：手动、批量、定时测试每次一行，只给管理员查看。
-- 账号名与平台存快照，不加外键：账号删了旧记录照样看得懂。
-- 不进 usage_logs / ops_error_logs，不计入错误率与告警。默认不清理。

CREATE TABLE IF NOT EXISTS account_test_logs (
    id             BIGSERIAL PRIMARY KEY,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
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
    recovered      BOOLEAN NOT NULL DEFAULT false
);

CREATE INDEX IF NOT EXISTS idx_account_test_logs_created_at ON account_test_logs (created_at DESC);
CREATE INDEX IF NOT EXISTS idx_account_test_logs_account_created ON account_test_logs (account_id, created_at DESC);
