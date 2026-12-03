package service

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxymetrics"
	"go.uber.org/zap"
)

const (
	// proxyBandwidthDefaultRetentionDays 是没有配置时的分钟历史保留天数。
	proxyBandwidthDefaultRetentionDays = 30
	// proxyBandwidthRetentionInterval 是保留清理的执行间隔。
	proxyBandwidthRetentionInterval = time.Hour
	// proxyBandwidthUpsertBatchSize 是单条多行 INSERT 的最大行数。
	proxyBandwidthUpsertBatchSize = 500
	// proxyBandwidthCatchUpMinutes 是最多回补的分钟数，与采集器 300 秒秒桶窗口一致。
	proxyBandwidthCatchUpMinutes = 5
	// proxyBandwidthMaxRetentionDays 是保留天数的上限，避免 Duration 溢出。
	proxyBandwidthMaxRetentionDays = 3650
	// proxyBandwidthInstanceIDEnv 覆盖实例标识，缺省用 hostname。
	proxyBandwidthInstanceIDEnv = "PROXY_BANDWIDTH_INSTANCE_ID"
)

// ProxyBandwidthHistoryService 把 proxymetrics 采集器里的内存数据按分钟聚合落库。
//
// 实时展示继续走内存快照，本服务只负责历史与跨实例留存：每分钟整点把上一个已闭合
// 分钟的数据写入 proxy_bandwidth_1m，每行写入后不再修改。多副本部署时每个副本只写
// 自己看到的数据，按 instance_id 分行，消费端跨实例求和；同一实例的重试由
// ON CONFLICT (proxy_id, instance_id, bucket_ts) DO NOTHING 保证幂等。
type ProxyBandwidthHistoryService struct {
	db         *sql.DB
	cfg        *config.Config
	collector  *proxymetrics.Collector
	instanceID string
	now        func() time.Time

	mu            sync.Mutex
	cancel        context.CancelFunc
	done          chan struct{}
	lastMinute    time.Time // 下一个待落地的分钟起点
	lastRetention time.Time
}

// NewProxyBandwidthHistoryService 创建分钟聚合服务，数据来自进程级默认采集器。
func NewProxyBandwidthHistoryService(db *sql.DB, cfg *config.Config) *ProxyBandwidthHistoryService {
	return &ProxyBandwidthHistoryService{
		db:         db,
		cfg:        cfg,
		collector:  proxymetrics.DefaultCollector(),
		instanceID: resolveProxyBandwidthInstanceID(),
		now:        time.Now,
	}
}

// resolveProxyBandwidthInstanceID 取写入实例标识：环境变量优先，缺省用 hostname。
// 进程内只解析一次（构造时），不会每次写库都取。
func resolveProxyBandwidthInstanceID() string {
	if v := strings.TrimSpace(os.Getenv(proxyBandwidthInstanceIDEnv)); v != "" {
		return v
	}
	if host, err := os.Hostname(); err == nil {
		if host = strings.TrimSpace(host); host != "" {
			return host
		}
	}
	return "unknown"
}

// Start 启动对齐到分钟整点的聚合循环，以及每小时的保留清理。
func (s *ProxyBandwidthHistoryService) Start() {
	if s == nil || s.db == nil || s.cfg == nil || !s.cfg.ProxyBandwidth.HistoryEnabled {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		for {
			now := s.now()
			next := now.Truncate(time.Minute).Add(time.Minute)
			timer := time.NewTimer(next.Sub(now))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			s.RunOnce(ctx, s.now())
		}
	}()
}

// Stop 取消后台循环并等待其退出。
func (s *ProxyBandwidthHistoryService) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	cancel := s.cancel
	done := s.done
	s.cancel = nil
	s.done = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// RunOnce 落地所有已闭合分钟并检查保留清理。失败只记日志，不影响请求路径。
func (s *ProxyBandwidthHistoryService) RunOnce(ctx context.Context, now time.Time) {
	if s == nil || s.db == nil || s.collector == nil {
		return
	}
	if err := s.persistClosedMinutes(ctx, now); err != nil {
		logger.L().Warn("proxy_bandwidth.history_persist_failed", zap.Error(err))
	}
	if s.retentionDue(now) {
		if err := s.purgeExpired(ctx, now); err != nil {
			logger.L().Warn("proxy_bandwidth.history_purge_failed", zap.Error(err))
		}
	}
}

// persistClosedMinutes 从上次落地的分钟开始，逐分钟聚合到 now 之前的最后一个闭合分钟。
// 写库失败时保持水位不动，下一分钟重试（秒桶窗口 300 秒内仍可补回）。
func (s *ProxyBandwidthHistoryService) persistClosedMinutes(ctx context.Context, now time.Time) error {
	end := now.UTC().Truncate(time.Minute)

	s.mu.Lock()
	if s.lastMinute.IsZero() {
		s.lastMinute = end.Add(-time.Minute)
	}
	// 超过秒桶窗口的分钟已无数据可读，直接跳过，避免重启后补扫大量空窗口。
	if floor := end.Add(-proxyBandwidthCatchUpMinutes * time.Minute); s.lastMinute.Before(floor) {
		s.lastMinute = floor
	}
	start := s.lastMinute
	s.mu.Unlock()

	for minute := start; minute.Before(end); minute = minute.Add(time.Minute) {
		rows := s.collector.CollectMinute(minute)
		if len(rows) > 0 {
			if err := s.upsert(ctx, rows); err != nil {
				return fmt.Errorf("minute %s: %w", minute.Format(time.RFC3339), err)
			}
		}
		s.mu.Lock()
		s.lastMinute = minute.Add(time.Minute)
		s.mu.Unlock()
	}
	return nil
}

func (s *ProxyBandwidthHistoryService) upsert(ctx context.Context, rows []proxymetrics.MinuteSnapshot) error {
	for start := 0; start < len(rows); start += proxyBandwidthUpsertBatchSize {
		end := start + proxyBandwidthUpsertBatchSize
		if end > len(rows) {
			end = len(rows)
		}
		if err := s.upsertBatch(ctx, rows[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func (s *ProxyBandwidthHistoryService) upsertBatch(ctx context.Context, rows []proxymetrics.MinuteSnapshot) error {
	var b strings.Builder
	_, _ = b.WriteString("INSERT INTO proxy_bandwidth_1m (proxy_id, instance_id, bucket_ts, tx_bytes, rx_bytes, peak_tx_bps, peak_rx_bps, active_conns_max, upload_p50_ms, upload_p95_ms, upload_sample_count) VALUES ")
	args := make([]any, 0, len(rows)*11)
	for i, row := range rows {
		if i > 0 {
			_, _ = b.WriteString(", ")
		}
		n := i * 11
		_, _ = fmt.Fprintf(&b, "($%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d)",
			n+1, n+2, n+3, n+4, n+5, n+6, n+7, n+8, n+9, n+10, n+11)
		args = append(args,
			row.ProxyID, s.instanceID, row.BucketTS.UTC(), row.TxBytes, row.RxBytes,
			row.PeakTxBps, row.PeakRxBps, row.ActiveConnsMax,
			row.UploadP50Ms, row.UploadP95Ms, row.UploadSampleCount)
	}
	_, _ = b.WriteString(" ON CONFLICT (proxy_id, instance_id, bucket_ts) DO NOTHING")
	_, err := s.db.ExecContext(ctx, b.String(), args...)
	return err
}

func (s *ProxyBandwidthHistoryService) retention() time.Duration {
	days := 0
	if s.cfg != nil {
		days = s.cfg.ProxyBandwidth.HistoryRetentionDays
	}
	// 零值（以及非法负值）视为未设置，回落到默认 30 天；显式给 1 才是 1 天。
	if days <= 0 {
		days = proxyBandwidthDefaultRetentionDays
	}
	if days > proxyBandwidthMaxRetentionDays {
		days = proxyBandwidthMaxRetentionDays
	}
	return time.Duration(days) * 24 * time.Hour
}

func (s *ProxyBandwidthHistoryService) retentionDue(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastRetention.IsZero() {
		return true
	}
	return now.Sub(s.lastRetention) >= proxyBandwidthRetentionInterval
}

func (s *ProxyBandwidthHistoryService) purgeExpired(ctx context.Context, now time.Time) error {
	cutoff := now.UTC().Add(-s.retention())
	if _, err := s.db.ExecContext(ctx, "DELETE FROM proxy_bandwidth_1m WHERE bucket_ts < $1", cutoff); err != nil {
		return err
	}
	s.mu.Lock()
	s.lastRetention = now
	s.mu.Unlock()
	return nil
}
