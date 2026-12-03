package service

import (
	"context"
	"database/sql"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxymetrics"
)

func newProxyBandwidthHistoryTestService(t *testing.T, retentionDays int) (*ProxyBandwidthHistoryService, sqlmock.Sqlmock) {
	return newProxyBandwidthHistoryTestServiceWithInstance(t, retentionDays, "instance-a")
}

func newProxyBandwidthHistoryTestServiceWithInstance(t *testing.T, retentionDays int, instanceID string) (*ProxyBandwidthHistoryService, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := &config.Config{}
	cfg.ProxyBandwidth.HistoryEnabled = true
	cfg.ProxyBandwidth.HistoryRetentionDays = retentionDays
	svc := NewProxyBandwidthHistoryService(db, cfg)
	svc.instanceID = instanceID
	svc.collector = proxymetrics.NewCollector()
	return svc, mock
}

func TestProxyBandwidthHistoryWritesClosedMinute(t *testing.T) {
	svc, mock := newProxyBandwidthHistoryTestService(t, 30)

	svc.collector.RecordTX(11, 1024)
	svc.collector.RecordRX(11, 2048)
	svc.collector.RecordUploadLatency(11, 42*time.Millisecond)

	now := time.Now()
	runAt := now.Add(time.Minute)
	svc.lastMinute = now.Truncate(time.Minute).Add(-time.Minute)

	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO proxy_bandwidth_1m")).
		WithArgs(
			sqlmock.AnyArg(), "instance-a", sqlmock.AnyArg(), int64(1024), int64(2048),
			sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
			sqlmock.AnyArg(), sqlmock.AnyArg(), int64(1),
		).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM proxy_bandwidth_1m WHERE bucket_ts < $1")).
		WithArgs(runAt.UTC().Add(-30 * 24 * time.Hour)).
		WillReturnResult(sqlmock.NewResult(0, 0))

	svc.RunOnce(context.Background(), runAt)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestProxyBandwidthHistoryUsesDoNothingForIdempotency(t *testing.T) {
	svc, mock := newProxyBandwidthHistoryTestService(t, 30)
	svc.collector.RecordTX(11, 1)

	now := time.Now()
	runAt := now.Add(time.Minute)
	svc.lastMinute = now.Truncate(time.Minute).Add(-time.Minute)

	// 同一条 INSERT 必须带 ON CONFLICT (proxy_id, instance_id, bucket_ts) DO NOTHING：
	// 同实例重试时行不被改写，不同实例的行互不覆盖。
	mock.ExpectExec(`INSERT INTO proxy_bandwidth_1m .* ON CONFLICT \(proxy_id, instance_id, bucket_ts\) DO NOTHING$`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DELETE FROM proxy_bandwidth_1m").
		WillReturnResult(sqlmock.NewResult(0, 0))

	svc.RunOnce(context.Background(), runAt)

	// 同一分钟再跑一次：水位已推进且保留清理未到期，不应再产生任何写操作。
	svc.RunOnce(context.Background(), runAt)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestProxyBandwidthHistoryWritesPerInstance 验证同一 (proxy_id, bucket_ts) 在不同实例上
// 各写一行（而不是互相覆盖），且写入内容带上各自的 instance_id。
func TestProxyBandwidthHistoryWritesPerInstance(t *testing.T) {
	// 数据记在当前自然分钟，等这一分钟闭合后再聚合。
	for _, instance := range []string{"instance-a", "instance-b"} {
		svc, mock := newProxyBandwidthHistoryTestServiceWithInstance(t, 30, instance)
		svc.collector.RecordTX(11, 100)
		now := time.Now().UTC().Truncate(time.Minute).Add(time.Minute)
		bucket := now.Add(-time.Minute)
		svc.lastMinute = bucket
		svc.lastRetention = now // 跳过保留清理，只看写入

		mock.ExpectExec(`INSERT INTO proxy_bandwidth_1m .* ON CONFLICT \(proxy_id, instance_id, bucket_ts\) DO NOTHING$`).
			WithArgs(int64(11), instance, bucket, int64(100), int64(0),
				sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
				sqlmock.AnyArg(), sqlmock.AnyArg(), int64(0)).
			WillReturnResult(sqlmock.NewResult(0, 1))

		svc.RunOnce(context.Background(), now)

		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("instance %s: %v", instance, err)
		}
	}
}

func TestProxyBandwidthHistorySkipsEmptyMinutes(t *testing.T) {
	svc, mock := newProxyBandwidthHistoryTestService(t, 30)

	now := time.Now()
	svc.lastMinute = now.Truncate(time.Minute).Add(-time.Minute)

	// 没有任何流量：不写行，只做保留清理。
	mock.ExpectExec("DELETE FROM proxy_bandwidth_1m").
		WillReturnResult(sqlmock.NewResult(0, 0))

	svc.RunOnce(context.Background(), now)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestProxyBandwidthHistoryPersistFailureDoesNotAdvanceWatermark(t *testing.T) {
	svc, mock := newProxyBandwidthHistoryTestService(t, 30)
	svc.collector.RecordTX(11, 7)

	now := time.Now()
	runAt := now.Add(time.Minute)
	svc.lastMinute = now.Truncate(time.Minute).Add(-time.Minute)

	mock.ExpectExec("INSERT INTO proxy_bandwidth_1m").
		WillReturnError(sql.ErrConnDone)
	mock.ExpectExec("DELETE FROM proxy_bandwidth_1m").
		WillReturnResult(sqlmock.NewResult(0, 0))

	svc.RunOnce(context.Background(), runAt)

	// 写库失败不得越过含数据的那一分钟，否则下一分钟无法补回。
	if svc.lastMinute.After(now.Truncate(time.Minute)) {
		t.Fatalf("watermark = %s, advanced past the pending minute %s", svc.lastMinute, now.Truncate(time.Minute))
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestProxyBandwidthHistoryRetention(t *testing.T) {
	cases := []struct {
		name string
		days int
		want time.Duration
	}{
		{name: "unset falls back to default", days: 0, want: 30 * 24 * time.Hour},
		{name: "negative falls back to default", days: -5, want: 30 * 24 * time.Hour},
		{name: "explicit one day", days: 1, want: 24 * time.Hour},
		{name: "configured days", days: 7, want: 7 * 24 * time.Hour},
		{name: "huge value caps at max", days: 1_000_000, want: proxyBandwidthMaxRetentionDays * 24 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := newProxyBandwidthHistoryTestService(t, tc.days)
			if got := svc.retention(); got != tc.want {
				t.Fatalf("retention = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestResolveProxyBandwidthInstanceID(t *testing.T) {
	t.Setenv(proxyBandwidthInstanceIDEnv, "  custom-id  ")
	if got := resolveProxyBandwidthInstanceID(); got != "custom-id" {
		t.Fatalf("instance id = %q, want custom-id", got)
	}

	t.Setenv(proxyBandwidthInstanceIDEnv, "")
	host, err := os.Hostname()
	if err != nil {
		host = "unknown"
	}
	if got := resolveProxyBandwidthInstanceID(); got != strings.TrimSpace(host) {
		t.Fatalf("instance id = %q, want hostname %q", got, host)
	}
}

func TestProxyBandwidthHistoryRetentionHourly(t *testing.T) {
	svc, mock := newProxyBandwidthHistoryTestService(t, 30)
	now := time.Now().UTC().Truncate(time.Minute)
	svc.lastMinute = now
	svc.lastRetention = now.Add(-time.Hour)

	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM proxy_bandwidth_1m WHERE bucket_ts < $1")).
		WithArgs(now.Add(-30 * 24 * time.Hour)).
		WillReturnResult(sqlmock.NewResult(0, 3))

	svc.RunOnce(context.Background(), now)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
