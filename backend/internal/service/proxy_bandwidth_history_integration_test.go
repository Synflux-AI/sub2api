//go:build integration

package service

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxymetrics"
	"github.com/Wei-Shaw/sub2api/migrations"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// TestProxyBandwidthHistoryMultiInstance 在真实 PG 上验证多副本语义：
// 不同 instance_id 写同一 (proxy_id, bucket_ts) 各落一行，同实例重复写不重复计数。
func TestProxyBandwidthHistoryMultiInstance(t *testing.T) {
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

	schema, err := migrations.FS.ReadFile("256_proxy_bandwidth_1m.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(schema))
	require.NoError(t, err)

	bucket := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	write := func(instance string, txBytes int64) {
		svc := NewProxyBandwidthHistoryService(db, &config.Config{})
		svc.instanceID = instance
		err := svc.upsert(ctx, []proxymetrics.MinuteSnapshot{{
			ProxyID:  11,
			BucketTS: bucket,
			TxBytes:  txBytes,
		}})
		require.NoError(t, err)
	}

	count := func() (rows int, total int64) {
		require.NoError(t, db.QueryRowContext(ctx,
			"SELECT count(*), COALESCE(sum(tx_bytes), 0) FROM proxy_bandwidth_1m WHERE proxy_id = 11 AND bucket_ts = $1",
			bucket).Scan(&rows, &total))
		return rows, total
	}

	write("instance-a", 100)
	rows, total := count()
	require.Equal(t, 1, rows)
	require.Equal(t, int64(100), total)

	// 第二个实例写同一分钟：不能被先写者挤掉。
	write("instance-b", 250)
	rows, total = count()
	require.Equal(t, 2, rows)
	require.Equal(t, int64(350), total)

	// 同实例重试：不重复计数。
	write("instance-a", 100)
	rows, total = count()
	require.Equal(t, 2, rows)
	require.Equal(t, int64(350), total)
}
