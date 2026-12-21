-- 260_video_tasks.sql
-- 异步视频任务的服务端结算记录（#435）：Grok / Muse / Seedance 共用。
-- 取代原先存放在 Redis 的计费快照（grok_video_pending）、一次性计费抢占（grok_video_billed）
-- 与任务账号绑定（openai:grok-video），由后台 worker 独立跟踪上游状态并结算，与客户端查询 / 下载无关。
-- 幂等执行：可重复运行。

CREATE TABLE IF NOT EXISTS video_tasks (
    id BIGSERIAL PRIMARY KEY,
    provider VARCHAR(32) NOT NULL,
    task_key VARCHAR(255),
    upstream_task_id VARCHAR(255),
    local_id VARCHAR(64) NOT NULL,
    user_id BIGINT NOT NULL,
    api_key_id BIGINT NOT NULL,
    group_id BIGINT,
    account_id BIGINT,
    subscription_id BIGINT,
    status VARCHAR(32) NOT NULL DEFAULT 'creating',
    upstream_status VARCHAR(64),
    model VARCHAR(128) NOT NULL,
    billing_model VARCHAR(128) NOT NULL DEFAULT '',
    upstream_model VARCHAR(128) NOT NULL DEFAULT '',
    original_model VARCHAR(128) NOT NULL DEFAULT '',
    billing_mode VARCHAR(32) NOT NULL DEFAULT 'per_second',
    requested_resolution VARCHAR(16) NOT NULL DEFAULT '',
    requested_duration_seconds INTEGER NOT NULL DEFAULT 0,
    duration_max_seconds INTEGER NOT NULL DEFAULT 0,
    price_snapshot JSONB NOT NULL DEFAULT '{}'::jsonb,
    request_snapshot JSONB NOT NULL DEFAULT '{}'::jsonb,
    hold_amount DECIMAL(20,10) NOT NULL DEFAULT 0,
    hold_state VARCHAR(16) NOT NULL DEFAULT 'none',
    observed_units JSONB,
    settled_cost JSONB,
    attempts INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_error TEXT,
    release_reason VARCHAR(64),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    upstream_created_at TIMESTAMPTZ,
    terminal_at TIMESTAMPTZ,
    settled_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_video_tasks_provider_task_key
    ON video_tasks (provider, task_key)
    WHERE task_key IS NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS idx_video_tasks_local_id
    ON video_tasks (local_id);

CREATE INDEX IF NOT EXISTS idx_video_tasks_due
    ON video_tasks (next_attempt_at)
    WHERE status IN ('creating', 'pending', 'settling');

CREATE INDEX IF NOT EXISTS idx_video_tasks_owner
    ON video_tasks (user_id, api_key_id, provider);

CREATE INDEX IF NOT EXISTS idx_video_tasks_status
    ON video_tasks (status);
