//go:build integration

package service

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/migrations"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// TestAccountOAuthUsageHistoryIntegration 在真实 PostgreSQL 上验证：
//  1. 257_account_oauth_usage_1m.sql 幂等执行与 analytics_readonly 授权；
//  2. RunOnce 仅记录未软删除的 type='oauth' 账号并保留 NULL 与 0.0 语义；
//  3. 同分钟内 FlushAccounts 的 ON CONFLICT DO UPDATE 覆写状态与 updated_at；
//  4. 跨分钟新桶写入与过期保留清理。
func TestAccountOAuthUsageHistoryIntegration(t *testing.T) {
	ctx := context.Background()
	pg, err := tcpostgres.Run(ctx, "postgres:18.1-alpine3.23",
		tcpostgres.WithDatabase("sub2api_test"),
		tcpostgres.WithUsername("postgres"),
		tcpostgres.WithPassword("postgres"),
		tcpostgres.BasicWaitStrategies(),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = pg.Terminate(context.Background()) })

	dsn, err := pg.ConnectionString(ctx, "sslmode=disable", "TimeZone=UTC")
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	schemaBytes, err := migrations.FS.ReadFile("257_account_oauth_usage_1m.sql")
	require.NoError(t, err)
	schemaSQL := string(schemaBytes)

	// 首次应用（无 analytics_readonly 角色）：不应报错。
	_, err = db.ExecContext(ctx, schemaSQL)
	require.NoError(t, err)

	// 创建 analytics_readonly 角色后再次幂等应用，并验证只读角色可读。
	_, err = db.ExecContext(ctx, `CREATE ROLE analytics_readonly NOLOGIN;`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, schemaSQL)
	require.NoError(t, err)

	// 创建满足查询字段的最小 accounts 表。
	_, err = db.ExecContext(ctx, `
		CREATE TABLE accounts (
			id BIGINT PRIMARY KEY,
			platform VARCHAR(64) NOT NULL,
			type VARCHAR(32) NOT NULL,
			status VARCHAR(32) NOT NULL DEFAULT 'active',
			schedulable BOOLEAN NOT NULL DEFAULT TRUE,
			rate_limit_reset_at TIMESTAMPTZ NULL,
			overload_until TIMESTAMPTZ NULL,
			session_window_start TIMESTAMPTZ NULL,
			session_window_end TIMESTAMPTZ NULL,
			session_window_status VARCHAR(32) NULL,
			extra JSONB NOT NULL DEFAULT '{}'::jsonb,
			deleted_at TIMESTAMPTZ NULL
		);
	`)
	require.NoError(t, err)

	now := time.Date(2026, 5, 1, 12, 34, 15, 0, time.UTC)
	bucket1 := now.Truncate(time.Minute)
	future := now.Add(20 * time.Minute)
	past := now.Add(-10 * time.Minute)

	_, err = db.ExecContext(ctx, `
		INSERT INTO accounts (id, platform, type, status, schedulable, rate_limit_reset_at, overload_until, session_window_end, session_window_status, extra, deleted_at)
		VALUES
			(1, 'openai', 'oauth', 'active', TRUE, NULL, $1, NULL, NULL, '{"codex_5h_used_percent":0,"codex_7d_used_percent":12.5}'::jsonb, NULL),
			(2, 'anthropic', 'oauth', 'active', TRUE, $2, NULL, $1, 'allowed_warning', '{"session_window_utilization":0.25,"passive_usage_7d_utilization":0.5}'::jsonb, NULL),
			(3, 'gemini', 'oauth', 'active', TRUE, NULL, NULL, NULL, NULL, '{}'::jsonb, NULL),
			(4, 'openai', 'oauth', 'disabled', FALSE, NULL, NULL, NULL, NULL, '{"codex_5h_used_percent":99}'::jsonb, $2),
			(5, 'openai', 'apikey', 'active', TRUE, NULL, NULL, NULL, NULL, '{}'::jsonb, NULL);
	`, future, past)
	require.NoError(t, err)

	cfg := &config.Config{}
	cfg.AccountOAuthUsage.HistoryEnabled = true
	cfg.AccountOAuthUsage.HistoryRetentionDays = 30
	svc := NewAccountOAuthUsageHistoryService(db, cfg)

	svc.RunOnce(ctx, now)

	var totalRows int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_oauth_usage_1m WHERE bucket_ts = $1`, bucket1).Scan(&totalRows))
	require.Equal(t, 3, totalRows)

	// 验证 account 1: used_5h_pct = 0.0, is_rate_limited = false, is_overloaded = true
	var (
		p1          string
		rl1, ov1    bool
		u5_1, u7_1  sql.NullFloat64
		prevUpdated time.Time
	)
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT platform, is_rate_limited, is_overloaded, used_5h_pct, used_7d_pct, updated_at FROM account_oauth_usage_1m WHERE bucket_ts = $1 AND account_id = 1`,
		bucket1).Scan(&p1, &rl1, &ov1, &u5_1, &u7_1, &prevUpdated))
	require.Equal(t, "openai", p1)
	require.False(t, rl1)
	require.True(t, ov1)
	require.True(t, u5_1.Valid)
	require.Equal(t, 0.0, u5_1.Float64)
	require.True(t, u7_1.Valid)
	require.Equal(t, 12.5, u7_1.Float64)

	// 验证 account 3 (gemini, 空 extra): 百分比与重置时间均为 NULL（非 0）
	var u5_3, u7_3 sql.NullFloat64
	var r5_3, r7_3 sql.NullTime
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT used_5h_pct, used_7d_pct, reset_5h_at, reset_7d_at FROM account_oauth_usage_1m WHERE bucket_ts = $1 AND account_id = 3`,
		bucket1).Scan(&u5_3, &u7_3, &r5_3, &r7_3))
	require.False(t, u5_3.Valid)
	require.False(t, u7_3.Valid)
	require.False(t, r5_3.Valid)
	require.False(t, r7_3.Valid)

	// 验证 analytics_readonly 角色可读
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `SET LOCAL ROLE analytics_readonly`)
	require.NoError(t, err)
	var roCount int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM account_oauth_usage_1m`).Scan(&roCount))
	require.Equal(t, 3, roCount)
	require.NoError(t, tx.Rollback())

	// 同分钟内更新 account 1 的状态与用量并 FlushAccounts：行数不变，字段与 updated_at 更新。
	_, err = db.ExecContext(ctx, `
		UPDATE accounts
		SET rate_limit_reset_at = $1,
			schedulable = FALSE,
			status = 'error',
			extra = '{"codex_5h_used_percent":88.5,"codex_7d_used_percent":12.5}'::jsonb
		WHERE id = 1;
	`, future)
	require.NoError(t, err)

	time.Sleep(15 * time.Millisecond)
	svc.FlushAccounts(ctx, []int64{1, 4, 5}, now.Add(20*time.Second))

	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_oauth_usage_1m WHERE bucket_ts = $1`, bucket1).Scan(&totalRows))
	require.Equal(t, 3, totalRows)

	var (
		st1        string
		sch1       bool
		newUpdated time.Time
		u5After    sql.NullFloat64
	)
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT status, schedulable, is_rate_limited, used_5h_pct, updated_at FROM account_oauth_usage_1m WHERE bucket_ts = $1 AND account_id = 1`,
		bucket1).Scan(&st1, &sch1, &rl1, &u5After, &newUpdated))
	require.Equal(t, "error", st1)
	require.False(t, sch1)
	require.True(t, rl1)
	require.True(t, u5After.Valid)
	require.Equal(t, 88.5, u5After.Float64)
	require.True(t, newUpdated.After(prevUpdated))

	// 插入 31 天前的历史行，跨分钟调用 RunOnce 后验证旧行被清理、新桶落库。
	oldBucket := bucket1.Add(-31 * 24 * time.Hour)
	_, err = db.ExecContext(ctx, `
		INSERT INTO account_oauth_usage_1m (bucket_ts, account_id, platform, status, schedulable)
		VALUES ($1, 1, 'openai', 'active', TRUE)
	`, oldBucket)
	require.NoError(t, err)

	// 强制触发保留清理
	svc.mu.Lock()
	svc.lastRetention = time.Time{}
	svc.mu.Unlock()
	bucket2Time := now.Add(time.Minute)
	svc.RunOnce(ctx, bucket2Time)

	var oldCount, newBucketCount int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_oauth_usage_1m WHERE bucket_ts = $1`, oldBucket).Scan(&oldCount))
	require.Equal(t, 0, oldCount)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_oauth_usage_1m WHERE bucket_ts = $1`, bucket2Time.Truncate(time.Minute)).Scan(&newBucketCount))
	require.Equal(t, 3, newBucketCount)
}
