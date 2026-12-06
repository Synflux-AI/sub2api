package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

const (
	// accountOAuthUsageDefaultRetentionDays 是未配置或配置 <=0 时的默认保留天数。
	accountOAuthUsageDefaultRetentionDays = 30
	// accountOAuthUsageMaxRetentionDays 是保留天数上限，防止 Duration 溢出。
	accountOAuthUsageMaxRetentionDays = 3650
	// accountOAuthUsageRetentionInterval 是过期清理的执行周期。
	accountOAuthUsageRetentionInterval = time.Hour
	// accountOAuthUsageUpsertBatchSize 是单条多行 INSERT ... ON CONFLICT 的最大行数。
	accountOAuthUsageUpsertBatchSize = 500
	// accountOAuthUsageQueryBatchSize 是按 ID 增量刷新时单次 SELECT 的最大账号数。
	accountOAuthUsageQueryBatchSize = 500
	// accountOAuthUsageDefaultFlushDebounce 是异步变更触发的合并防抖窗口。
	accountOAuthUsageDefaultFlushDebounce = 250 * time.Millisecond
	// accountOAuthUsageDBTimeout 是单次读/写 DB 操作的超时上限。
	accountOAuthUsageDBTimeout = 15 * time.Second
	// accountOAuthUsageMaxPendingIDs 是待刷账号 ID 集合的保护上限，避免异常风暴无限膨胀。
	accountOAuthUsageMaxPendingIDs = 20000
	// accountOAuthUsagePurgeBatchSize 是单次分批 DELETE 过期记录的行数上限。
	accountOAuthUsagePurgeBatchSize = 5000
	// accountOAuthUsagePurgeMaxBatchesPerRun 是单轮保留清理最多执行的批次数，避免长事务阻塞。
	accountOAuthUsagePurgeMaxBatchesPerRun = 20
	// accountOAuthUsageStopFlushTimeout 是 Stop() 退出前最终尽力刷库的超时上限。
	accountOAuthUsageStopFlushTimeout = 3 * time.Second
	// antigravityUsageSnapshotExtraKey 存储 Antigravity 主动额度查询的持久化快照，供分钟表提取。
	antigravityUsageSnapshotExtraKey = "antigravity_usage_snapshot"
)

type accountOAuthUsageSourceRow struct {
	ID                  int64
	Platform            string
	Status              string
	Schedulable         bool
	RateLimitResetAt    *time.Time
	OverloadUntil       *time.Time
	SessionWindowStart  *time.Time
	SessionWindowEnd    *time.Time
	SessionWindowStatus string
	Extra               map[string]any
}

type accountOAuthUsageSnapshotRow struct {
	BucketTS      time.Time
	AccountID     int64
	Platform      string
	Status        string
	Schedulable   bool
	IsRateLimited bool
	IsOverloaded  bool
	Used5hPct     *float64
	Used7dPct     *float64
	Reset5hAt     *time.Time
	Reset7dAt     *time.Time
	UsageRawJSON  string
}

var accountOAuthUsageNotifierRegistry struct {
	sync.RWMutex
	service *AccountOAuthUsageHistoryService
}

func setAccountOAuthUsageNotifier(s *AccountOAuthUsageHistoryService) {
	accountOAuthUsageNotifierRegistry.Lock()
	accountOAuthUsageNotifierRegistry.service = s
	accountOAuthUsageNotifierRegistry.Unlock()
}

func clearAccountOAuthUsageNotifier(s *AccountOAuthUsageHistoryService) {
	accountOAuthUsageNotifierRegistry.Lock()
	if accountOAuthUsageNotifierRegistry.service == s {
		accountOAuthUsageNotifierRegistry.service = nil
	}
	accountOAuthUsageNotifierRegistry.Unlock()
}

// NotifyAccountOAuthUsageChanged 非阻塞地通知分钟记录服务有 OAuth 账号状态或用量发生更新。
// 若历史记录服务未启动或未启用，立即空操作返回，绝不阻塞转发或仓储热路径。
func NotifyAccountOAuthUsageChanged(accountIDs ...int64) {
	if len(accountIDs) == 0 {
		return
	}
	accountOAuthUsageNotifierRegistry.RLock()
	svc := accountOAuthUsageNotifierRegistry.service
	accountOAuthUsageNotifierRegistry.RUnlock()
	if svc != nil {
		svc.Notify(accountIDs...)
	}
}

// IsOAuthUsageRelevantExtraUpdate 报告 UpdateExtra 的键集合是否包含影响 OAuth 用量/限流历史记录的字段。
func IsOAuthUsageRelevantExtraUpdate(updates map[string]any) bool {
	for key := range updates {
		if oauthUsageIsRelevantExtraKey(key) {
			return true
		}
	}
	return false
}

// AccountOAuthUsageHistoryService 持续将 type='oauth' 账号的 5h/7d 使用百分比、重置时间与
// 调度/限流/过载状态按 UTC 分钟桶写入 PostgreSQL 表 account_oauth_usage_1m。
//
// 同时支持两种写入路径：
//  1. 每分钟整点全量扫描所有未软删除的 type='oauth' 账号并 UPSERT 当前分钟桶；
//  2. 账号状态、限流、过载或 Extra 用量快照变更时，通过非阻塞防抖队列触发即时增量 UPSERT。
type AccountOAuthUsageHistoryService struct {
	db               *sql.DB
	cfg              *config.Config
	now              func() time.Time
	flushDebounce    time.Duration
	purgeBatchSize   int
	purgeMaxBatches  int
	stopFlushTimeout time.Duration

	mu            sync.Mutex
	cancel        context.CancelFunc
	done          chan struct{}
	lastRetention time.Time

	pendingMu  sync.Mutex
	pendingIDs map[int64]struct{}
	notifyCh   chan struct{}
}

// NewAccountOAuthUsageHistoryService 创建 OAuth 账号分钟级用量与状态历史记录服务。
func NewAccountOAuthUsageHistoryService(db *sql.DB, cfg *config.Config) *AccountOAuthUsageHistoryService {
	return &AccountOAuthUsageHistoryService{
		db:            db,
		cfg:           cfg,
		now:           time.Now,
		flushDebounce: accountOAuthUsageDefaultFlushDebounce,
		pendingIDs:    make(map[int64]struct{}),
		notifyCh:      make(chan struct{}, 1),
	}
}

// Notify 将变更的账号 ID 入队等待防抖合并刷库；队列满或入队失败时不阻塞调用方。
func (s *AccountOAuthUsageHistoryService) Notify(accountIDs ...int64) {
	if s == nil || len(accountIDs) == 0 {
		return
	}
	enqueued := false
	s.pendingMu.Lock()
	if s.pendingIDs == nil {
		s.pendingIDs = make(map[int64]struct{})
	}
	for _, id := range accountIDs {
		if id <= 0 {
			continue
		}
		if _, exists := s.pendingIDs[id]; !exists && len(s.pendingIDs) >= accountOAuthUsageMaxPendingIDs {
			continue
		}
		s.pendingIDs[id] = struct{}{}
		enqueued = true
	}
	s.pendingMu.Unlock()

	if !enqueued || s.notifyCh == nil {
		return
	}
	select {
	case s.notifyCh <- struct{}{}:
	default:
	}
}

func (s *AccountOAuthUsageHistoryService) drainPendingIDs() []int64 {
	if s == nil {
		return nil
	}
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if len(s.pendingIDs) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(s.pendingIDs))
	for id := range s.pendingIDs {
		if id > 0 {
			ids = append(ids, id)
		}
	}
	clear(s.pendingIDs)
	slices.Sort(ids)
	return ids
}

func (s *AccountOAuthUsageHistoryService) requeuePendingIDs(ctx context.Context, ids []int64) {
	if s == nil || len(ids) == 0 {
		return
	}
	enqueued := false
	s.pendingMu.Lock()
	if s.pendingIDs == nil {
		s.pendingIDs = make(map[int64]struct{})
	}
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, exists := s.pendingIDs[id]; !exists && len(s.pendingIDs) >= accountOAuthUsageMaxPendingIDs {
			continue
		}
		s.pendingIDs[id] = struct{}{}
		enqueued = true
	}
	s.pendingMu.Unlock()

	if enqueued && ctx != nil && ctx.Err() == nil && s.notifyCh != nil {
		select {
		case s.notifyCh <- struct{}{}:
		default:
		}
	}
}

// Start 启动分钟级全量快照循环、变更防抖增量刷库循环与每小时保留清理。
func (s *AccountOAuthUsageHistoryService) Start() {
	if s == nil || s.db == nil || s.cfg == nil || !s.cfg.AccountOAuthUsage.HistoryEnabled {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return
	}

	debounce := s.flushDebounce
	if debounce <= 0 {
		debounce = accountOAuthUsageDefaultFlushDebounce
	}
	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.done = make(chan struct{})
	setAccountOAuthUsageNotifier(s)

	go func() {
		defer close(s.done)

		// 启动后立即采集一次当前 UTC 分钟桶，避免刚启动时出现整分钟空白；
		// 若全量快照失败，则把本轮抽空的待刷 ID 放回队列由后续防抖继续兜底。
		drained := s.drainPendingIDs()
		if !s.runOnce(ctx, nowFn()) && len(drained) > 0 {
			s.requeuePendingIDs(ctx, drained)
		}

		minuteTimer := time.NewTimer(oauthUsageNextMinuteDelay(nowFn()))
		defer minuteTimer.Stop()

		var debounceTimer *time.Timer
		var debounceCh <-chan time.Time
		stopDebounce := func() {
			if debounceTimer != nil {
				debounceTimer.Stop()
				debounceTimer = nil
				debounceCh = nil
			}
		}
		defer stopDebounce()

		for {
			select {
			case <-ctx.Done():
				return
			case <-minuteTimer.C:
				// 在全量扫描前先清空待刷队列，这样扫描期间新到的变更仍会留在下次增量刷库中；
				// 若全量扫描失败则放回待刷 ID，防止变更丢失。
				drained := s.drainPendingIDs()
				if !s.runOnce(ctx, nowFn()) && len(drained) > 0 {
					s.requeuePendingIDs(ctx, drained)
				}
				minuteTimer.Reset(oauthUsageNextMinuteDelay(nowFn()))
			case <-s.notifyCh:
				if debounceTimer == nil {
					debounceTimer = time.NewTimer(debounce)
					debounceCh = debounceTimer.C
				}
			case <-debounceCh:
				debounceTimer = nil
				debounceCh = nil
				if ids := s.drainPendingIDs(); len(ids) > 0 {
					s.FlushAccounts(ctx, ids, nowFn())
				}
			}
		}
	}()
}

// Stop 注销变更通知并停止后台循环，等待退出后使用独立短超时尽力刷新剩余待落库 ID。
func (s *AccountOAuthUsageHistoryService) Stop() {
	if s == nil {
		return
	}
	clearAccountOAuthUsageNotifier(s)

	s.mu.Lock()
	cancel := s.cancel
	done := s.done
	nowFn := s.now
	flushTimeout := s.stopFlushTimeout
	s.cancel = nil
	s.done = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	if (cancel != nil || done != nil) && s.db != nil {
		if ids := s.drainPendingIDs(); len(ids) > 0 {
			if nowFn == nil {
				nowFn = time.Now
			}
			if flushTimeout <= 0 {
				flushTimeout = accountOAuthUsageStopFlushTimeout
			}
			flushCtx, flushCancel := context.WithTimeout(context.Background(), flushTimeout)
			s.FlushAccounts(flushCtx, ids, nowFn())
			flushCancel()
		}
	}
}

// RunOnce 执行一次全量 OAuth 账号分钟快照与按小时触发的保留清理。失败仅记日志。
func (s *AccountOAuthUsageHistoryService) RunOnce(ctx context.Context, now time.Time) {
	_ = s.runOnce(ctx, now)
}

func (s *AccountOAuthUsageHistoryService) runOnce(ctx context.Context, now time.Time) bool {
	if s == nil || s.db == nil {
		return true
	}
	snapshotOK := true
	if err := s.snapshotAll(ctx, now); err != nil {
		snapshotOK = false
		if ctx.Err() == nil {
			logger.L().Warn("account_oauth_usage.history_persist_failed", zap.Error(err))
		}
	}
	if ctx.Err() == nil && s.retentionDue(now) {
		if err := s.purgeExpired(ctx, now); err != nil && ctx.Err() == nil {
			logger.L().Warn("account_oauth_usage.history_purge_failed", zap.Error(err))
		}
	}
	return snapshotOK
}

// FlushAccounts 按账号 ID 增量查询未软删除的 OAuth 账号并 UPSERT 到当前 UTC 分钟桶。
func (s *AccountOAuthUsageHistoryService) FlushAccounts(ctx context.Context, accountIDs []int64, now time.Time) {
	if s == nil || s.db == nil || len(accountIDs) == 0 {
		return
	}
	uniqueIDs := oauthUsageUniquePositiveIDs(accountIDs)
	if len(uniqueIDs) == 0 {
		return
	}

	bucketTS := now.UTC().Truncate(time.Minute)
	evalNow := now.UTC()
	for start := 0; start < len(uniqueIDs); start += accountOAuthUsageQueryBatchSize {
		if ctx.Err() != nil {
			return
		}
		end := start + accountOAuthUsageQueryBatchSize
		if end > len(uniqueIDs) {
			end = len(uniqueIDs)
		}
		dbCtx, cancel := context.WithTimeout(ctx, accountOAuthUsageDBTimeout)
		sources, err := s.loadOAuthAccountsByIDs(dbCtx, uniqueIDs[start:end])
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return
			}
			logger.L().Warn("account_oauth_usage.flush_load_failed", zap.Error(err))
			continue
		}
		if len(sources) > 0 {
			rows := make([]accountOAuthUsageSnapshotRow, 0, len(sources))
			for _, src := range sources {
				rows = append(rows, buildAccountOAuthUsageSnapshotRow(src, bucketTS, evalNow))
			}
			if err := s.upsert(dbCtx, rows); err != nil {
				cancel()
				if ctx.Err() != nil {
					return
				}
				logger.L().Warn("account_oauth_usage.flush_upsert_failed", zap.Error(err))
				continue
			}
		}
		cancel()
	}
}

func (s *AccountOAuthUsageHistoryService) snapshotAll(ctx context.Context, now time.Time) error {
	dbCtx, cancel := context.WithTimeout(ctx, accountOAuthUsageDBTimeout)
	defer cancel()

	sources, err := s.loadAllOAuthAccounts(dbCtx)
	if err != nil {
		return err
	}
	if len(sources) == 0 {
		return nil
	}

	bucketTS := now.UTC().Truncate(time.Minute)
	evalNow := now.UTC()
	rows := make([]accountOAuthUsageSnapshotRow, 0, len(sources))
	for _, src := range sources {
		rows = append(rows, buildAccountOAuthUsageSnapshotRow(src, bucketTS, evalNow))
	}
	return s.upsert(dbCtx, rows)
}

const accountOAuthUsageSelectColumns = `SELECT id, platform, status, schedulable, rate_limit_reset_at, overload_until, session_window_start, session_window_end, COALESCE(session_window_status, ''), COALESCE(extra, '{}'::jsonb) FROM accounts`

func (s *AccountOAuthUsageHistoryService) loadAllOAuthAccounts(ctx context.Context) ([]accountOAuthUsageSourceRow, error) {
	query := accountOAuthUsageSelectColumns + ` WHERE deleted_at IS NULL AND type = 'oauth' ORDER BY id ASC`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanAccountOAuthUsageSourceRows(rows)
}

func (s *AccountOAuthUsageHistoryService) loadOAuthAccountsByIDs(ctx context.Context, ids []int64) ([]accountOAuthUsageSourceRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var b strings.Builder
	_, _ = b.WriteString(accountOAuthUsageSelectColumns)
	_, _ = b.WriteString(" WHERE id IN (")
	args := make([]any, len(ids))
	for i, id := range ids {
		if i > 0 {
			_, _ = b.WriteString(", ")
		}
		_, _ = fmt.Fprintf(&b, "$%d", i+1)
		args[i] = id
	}
	_, _ = b.WriteString(") AND deleted_at IS NULL AND type = 'oauth' ORDER BY id ASC")

	rows, err := s.db.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanAccountOAuthUsageSourceRows(rows)
}

func scanAccountOAuthUsageSourceRows(rows *sql.Rows) ([]accountOAuthUsageSourceRow, error) {
	var out []accountOAuthUsageSourceRow
	for rows.Next() {
		var (
			src                accountOAuthUsageSourceRow
			rateLimitResetAt   sql.NullTime
			overloadUntil      sql.NullTime
			sessionWindowStart sql.NullTime
			sessionWindowEnd   sql.NullTime
			extraRaw           []byte
		)
		if err := rows.Scan(
			&src.ID,
			&src.Platform,
			&src.Status,
			&src.Schedulable,
			&rateLimitResetAt,
			&overloadUntil,
			&sessionWindowStart,
			&sessionWindowEnd,
			&src.SessionWindowStatus,
			&extraRaw,
		); err != nil {
			return nil, err
		}
		if rateLimitResetAt.Valid {
			t := rateLimitResetAt.Time.UTC()
			src.RateLimitResetAt = &t
		}
		if overloadUntil.Valid {
			t := overloadUntil.Time.UTC()
			src.OverloadUntil = &t
		}
		if sessionWindowStart.Valid {
			t := sessionWindowStart.Time.UTC()
			src.SessionWindowStart = &t
		}
		if sessionWindowEnd.Valid {
			t := sessionWindowEnd.Time.UTC()
			src.SessionWindowEnd = &t
		}
		if len(extraRaw) > 0 {
			var extra map[string]any
			if err := json.Unmarshal(extraRaw, &extra); err != nil {
				logger.L().Warn("account_oauth_usage.extra_unmarshal_failed",
					zap.Int64("account_id", src.ID),
					zap.Error(err),
				)
			} else {
				src.Extra = extra
			}
		}
		out = append(out, src)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *AccountOAuthUsageHistoryService) upsert(ctx context.Context, rows []accountOAuthUsageSnapshotRow) error {
	normalized := deduplicateAndSortOAuthUsageRows(rows)
	if len(normalized) == 0 {
		return nil
	}
	for start := 0; start < len(normalized); start += accountOAuthUsageUpsertBatchSize {
		end := start + accountOAuthUsageUpsertBatchSize
		if end > len(normalized) {
			end = len(normalized)
		}
		if err := s.upsertBatch(ctx, normalized[start:end]); err != nil {
			return err
		}
	}
	return nil
}

// deduplicateAndSortOAuthUsageRows 对同一 (bucket_ts, account_id) 去重并按主键顺序排序，
// 防止 PostgreSQL 报 SQLSTATE 21000（同一语句多次修改同一冲突行）并避免多副本并发写死锁。
func deduplicateAndSortOAuthUsageRows(rows []accountOAuthUsageSnapshotRow) []accountOAuthUsageSnapshotRow {
	if len(rows) == 0 {
		return nil
	}
	type key struct {
		bucketUnix int64
		accountID  int64
	}
	dedup := make(map[key]accountOAuthUsageSnapshotRow, len(rows))
	for _, row := range rows {
		if row.AccountID <= 0 {
			continue
		}
		row.BucketTS = row.BucketTS.UTC().Truncate(time.Minute)
		dedup[key{bucketUnix: row.BucketTS.Unix(), accountID: row.AccountID}] = row
	}
	if len(dedup) == 0 {
		return nil
	}
	out := make([]accountOAuthUsageSnapshotRow, 0, len(dedup))
	for _, row := range dedup {
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b accountOAuthUsageSnapshotRow) int {
		if a.BucketTS.Before(b.BucketTS) {
			return -1
		}
		if a.BucketTS.After(b.BucketTS) {
			return 1
		}
		if a.AccountID < b.AccountID {
			return -1
		}
		if a.AccountID > b.AccountID {
			return 1
		}
		return 0
	})
	return out
}

func (s *AccountOAuthUsageHistoryService) upsertBatch(ctx context.Context, rows []accountOAuthUsageSnapshotRow) error {
	if len(rows) == 0 {
		return nil
	}
	const colsPerRow = 12
	var b strings.Builder
	_, _ = b.WriteString("INSERT INTO account_oauth_usage_1m (bucket_ts, account_id, platform, status, schedulable, is_rate_limited, is_overloaded, used_5h_pct, used_7d_pct, reset_5h_at, reset_7d_at, usage_raw, updated_at) VALUES ")
	args := make([]any, 0, len(rows)*colsPerRow)
	for i, row := range rows {
		if i > 0 {
			_, _ = b.WriteString(", ")
		}
		n := i * colsPerRow
		_, _ = fmt.Fprintf(&b, "($%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d::jsonb, NOW())",
			n+1, n+2, n+3, n+4, n+5, n+6, n+7, n+8, n+9, n+10, n+11, n+12)
		usageRaw := row.UsageRawJSON
		if strings.TrimSpace(usageRaw) == "" {
			usageRaw = "{}"
		}
		args = append(args,
			row.BucketTS.UTC(),
			row.AccountID,
			oauthUsageTruncateVarchar(row.Platform, 32),
			oauthUsageTruncateVarchar(row.Status, 32),
			row.Schedulable,
			row.IsRateLimited,
			row.IsOverloaded,
			oauthUsageNullableFloat64(row.Used5hPct),
			oauthUsageNullableFloat64(row.Used7dPct),
			oauthUsageNullableUTCTime(row.Reset5hAt),
			oauthUsageNullableUTCTime(row.Reset7dAt),
			usageRaw,
		)
	}
	_, _ = b.WriteString(" ON CONFLICT (bucket_ts, account_id) DO UPDATE SET platform = EXCLUDED.platform, status = EXCLUDED.status, schedulable = EXCLUDED.schedulable, is_rate_limited = EXCLUDED.is_rate_limited, is_overloaded = EXCLUDED.is_overloaded, used_5h_pct = EXCLUDED.used_5h_pct, used_7d_pct = EXCLUDED.used_7d_pct, reset_5h_at = EXCLUDED.reset_5h_at, reset_7d_at = EXCLUDED.reset_7d_at, usage_raw = EXCLUDED.usage_raw, updated_at = NOW()")
	_, err := s.db.ExecContext(ctx, b.String(), args...)
	return err
}

func (s *AccountOAuthUsageHistoryService) retention() time.Duration {
	days := 0
	if s.cfg != nil {
		days = s.cfg.AccountOAuthUsage.HistoryRetentionDays
	}
	// 零值或负值视为未设置，回落到默认 30 天；显式给 1 才是 1 天。
	if days <= 0 {
		days = accountOAuthUsageDefaultRetentionDays
	}
	if days > accountOAuthUsageMaxRetentionDays {
		days = accountOAuthUsageMaxRetentionDays
	}
	return time.Duration(days) * 24 * time.Hour
}

func (s *AccountOAuthUsageHistoryService) retentionDue(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastRetention.IsZero() {
		return true
	}
	return now.Sub(s.lastRetention) >= accountOAuthUsageRetentionInterval
}

func (s *AccountOAuthUsageHistoryService) purgeExpired(ctx context.Context, now time.Time) error {
	const purgeSQL = `DELETE FROM account_oauth_usage_1m WHERE ctid IN (SELECT ctid FROM account_oauth_usage_1m WHERE bucket_ts < $1 LIMIT $2)`

	batchSize := s.purgeBatchSize
	if batchSize <= 0 {
		batchSize = accountOAuthUsagePurgeBatchSize
	}
	maxBatches := s.purgeMaxBatches
	if maxBatches <= 0 {
		maxBatches = accountOAuthUsagePurgeMaxBatchesPerRun
	}

	cutoff := now.UTC().Add(-s.retention())
	for batch := 0; batch < maxBatches; batch++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		dbCtx, cancel := context.WithTimeout(ctx, accountOAuthUsageDBTimeout)
		res, err := s.db.ExecContext(dbCtx, purgeSQL, cutoff, batchSize)
		cancel()
		if err != nil {
			return err
		}
		affected, affErr := res.RowsAffected()
		if affErr != nil || affected < int64(batchSize) {
			s.mu.Lock()
			s.lastRetention = now
			s.mu.Unlock()
			return nil
		}
	}
	// 仍有更多历史积压未删完：不推进 lastRetention，允许下一分钟继续平滑清理。
	return nil
}

func oauthUsageNextMinuteDelay(now time.Time) time.Duration {
	next := now.Truncate(time.Minute).Add(time.Minute)
	delay := next.Sub(now)
	if delay <= 0 {
		return time.Second
	}
	return delay
}

func oauthUsageUniquePositiveIDs(ids []int64) []int64 {
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func oauthUsageNullableFloat64(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

func oauthUsageNullableUTCTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC()
}

func oauthUsageTruncateVarchar(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func buildAccountOAuthUsageSnapshotRow(src accountOAuthUsageSourceRow, bucketTS, now time.Time) accountOAuthUsageSnapshotRow {
	used5h, used7d, reset5h, reset7d := extractOAuthUsageWindows(src, now)
	usageRaw := oauthUsageMarshalRawMap(src)
	return accountOAuthUsageSnapshotRow{
		BucketTS:      bucketTS.UTC().Truncate(time.Minute),
		AccountID:     src.ID,
		Platform:      strings.ToLower(strings.TrimSpace(src.Platform)),
		Status:        strings.TrimSpace(src.Status),
		Schedulable:   src.Schedulable,
		IsRateLimited: src.RateLimitResetAt != nil && src.RateLimitResetAt.After(now),
		IsOverloaded:  src.OverloadUntil != nil && src.OverloadUntil.After(now),
		Used5hPct:     used5h,
		Used7dPct:     used7d,
		Reset5hAt:     reset5h,
		Reset7dAt:     reset7d,
		UsageRawJSON:  usageRaw,
	}
}

func extractOAuthUsageWindows(src accountOAuthUsageSourceRow, now time.Time) (used5h, used7d *float64, reset5h, reset7d *time.Time) {
	platform := strings.ToLower(strings.TrimSpace(src.Platform))
	extra := src.Extra

	switch platform {
	case PlatformOpenAI:
		used5h, used7d, reset5h, reset7d = extractOpenAIOAuthUsageWindows(extra)
	case PlatformAnthropic:
		used5h, used7d, reset5h, reset7d = extractAnthropicOAuthUsageWindows(src)
	case PlatformGrok:
		used5h, used7d, reset5h, reset7d = extractGrokOAuthUsageWindows(extra)
	case PlatformAntigravity:
		used5h, used7d, reset5h, reset7d = extractAntigravityOAuthUsageWindows(extra, now)
	default:
		used5h, used7d, reset5h, reset7d = extractPlatformGenericOAuthUsageWindows(platform, extra)
	}

	// 兜底：任何平台若仍缺省，再尝试读取嵌套的通用 five_hour / seven_day 对象。
	if len(extra) > 0 {
		if f5h, r5h := oauthUsageExtractWindowMap(extra["five_hour"]); f5h != nil || r5h != nil {
			if used5h == nil {
				used5h = f5h
			}
			if reset5h == nil {
				reset5h = r5h
			}
		}
		if f7d, r7d := oauthUsageExtractWindowMap(extra["seven_day"]); f7d != nil || r7d != nil {
			if used7d == nil {
				used7d = f7d
			}
			if reset7d == nil {
				reset7d = r7d
			}
		}
	}

	// 若窗口重置时间已过期（<= now），把旧高占比归零为 0.0（不置 nil，防止下游 argMaxIf 回溯到旧 100%），并清空已过期重置时间。
	used5h, reset5h = oauthUsageNormalizeExpiredWindow(used5h, reset5h, now)
	used7d, reset7d = oauthUsageNormalizeExpiredWindow(used7d, reset7d, now)

	return used5h, used7d, reset5h, reset7d
}

func oauthUsageNormalizeExpiredWindow(used *float64, resetAt *time.Time, now time.Time) (*float64, *time.Time) {
	if resetAt == nil || now.Before(*resetAt) {
		return used, resetAt
	}
	if used != nil {
		zero := 0.0
		return &zero, nil
	}
	return nil, nil
}

func extractOpenAIOAuthUsageWindows(extra map[string]any) (used5h, used7d *float64, reset5h, reset7d *time.Time) {
	if len(extra) == 0 {
		return nil, nil, nil, nil
	}

	used5h = oauthUsageNormalizePercent(extra["codex_5h_used_percent"], false)
	used7d = oauthUsageNormalizePercent(extra["codex_7d_used_percent"], false)

	updatedAt := oauthUsageParseResetAt(extra["codex_usage_updated_at"])
	reset5h = oauthUsageParseResetAt(extra["codex_5h_reset_at"])
	if reset5h == nil && updatedAt != nil {
		if sec, ok := oauthUsageParsePositiveInt(extra["codex_5h_reset_after_seconds"]); ok {
			t := updatedAt.Add(time.Duration(sec) * time.Second).UTC()
			reset5h = &t
		}
	}

	reset7d = oauthUsageParseResetAt(extra["codex_7d_reset_at"])
	if reset7d == nil && updatedAt != nil {
		if sec, ok := oauthUsageParsePositiveInt(extra["codex_7d_reset_after_seconds"]); ok {
			t := updatedAt.Add(time.Duration(sec) * time.Second).UTC()
			reset7d = &t
		}
	}

	if used5h != nil && used7d != nil && reset5h != nil && reset7d != nil {
		return used5h, used7d, reset5h, reset7d
	}

	// 兼容旧版或仅写入 codex_primary_* / codex_secondary_* 原始字段的快照。
	snap := &OpenAICodexUsageSnapshot{}
	hasLegacy := false
	if v, ok := oauthUsageParseNumber(extra["codex_primary_used_percent"]); ok {
		snap.PrimaryUsedPercent = &v
		hasLegacy = true
	}
	if v, ok := oauthUsageParsePositiveInt(extra["codex_primary_reset_after_seconds"]); ok {
		snap.PrimaryResetAfterSeconds = &v
		hasLegacy = true
	}
	if v, ok := oauthUsageParsePositiveInt(extra["codex_primary_window_minutes"]); ok {
		snap.PrimaryWindowMinutes = &v
		hasLegacy = true
	}
	if v, ok := oauthUsageParseNumber(extra["codex_secondary_used_percent"]); ok {
		snap.SecondaryUsedPercent = &v
		hasLegacy = true
	}
	if v, ok := oauthUsageParsePositiveInt(extra["codex_secondary_reset_after_seconds"]); ok {
		snap.SecondaryResetAfterSeconds = &v
		hasLegacy = true
	}
	if v, ok := oauthUsageParsePositiveInt(extra["codex_secondary_window_minutes"]); ok {
		snap.SecondaryWindowMinutes = &v
		hasLegacy = true
	}
	if !hasLegacy {
		return used5h, used7d, reset5h, reset7d
	}

	if normalized := snap.Normalize(); normalized != nil {
		if used5h == nil && normalized.Used5hPercent != nil {
			used5h = oauthUsageNormalizePercent(*normalized.Used5hPercent, false)
		}
		if reset5h == nil && updatedAt != nil && normalized.Reset5hSeconds != nil && *normalized.Reset5hSeconds > 0 {
			t := updatedAt.Add(time.Duration(*normalized.Reset5hSeconds) * time.Second).UTC()
			reset5h = &t
		}
		if used7d == nil && normalized.Used7dPercent != nil {
			used7d = oauthUsageNormalizePercent(*normalized.Used7dPercent, false)
		}
		if reset7d == nil && updatedAt != nil && normalized.Reset7dSeconds != nil && *normalized.Reset7dSeconds > 0 {
			t := updatedAt.Add(time.Duration(*normalized.Reset7dSeconds) * time.Second).UTC()
			reset7d = &t
		}
	}

	return used5h, used7d, reset5h, reset7d
}

func extractAnthropicOAuthUsageWindows(src accountOAuthUsageSourceRow) (used5h, used7d *float64, reset5h, reset7d *time.Time) {
	if len(src.Extra) > 0 {
		// Anthropic 被动/主动回写的 session_window_utilization 与 passive_usage_7d_utilization 均为 0..1 小数。
		used5h = oauthUsageNormalizePercent(src.Extra["session_window_utilization"], true)
		used7d = oauthUsageNormalizePercent(src.Extra["passive_usage_7d_utilization"], true)
		reset7d = oauthUsageParseResetAt(src.Extra["passive_usage_7d_reset"])
	}
	if src.SessionWindowEnd != nil && !src.SessionWindowEnd.IsZero() {
		t := src.SessionWindowEnd.UTC()
		reset5h = &t
	}
	return used5h, used7d, reset5h, reset7d
}

func extractGrokOAuthUsageWindows(extra map[string]any) (used5h, used7d *float64, reset5h, reset7d *time.Time) {
	if len(extra) == 0 {
		return nil, nil, nil, nil
	}
	billing, err := grokBillingSnapshotFromExtra(extra)
	if err == nil && billing != nil && billing.UsagePercent != nil &&
		strings.EqualFold(strings.TrimSpace(billing.PeriodType), "weekly") {
		used7d = oauthUsageNormalizePercent(*billing.UsagePercent, false)
		reset7d = oauthUsageParseResetAt(billing.PeriodEnd)
	}
	return nil, used7d, nil, reset7d
}

func extractAntigravityOAuthUsageWindows(extra map[string]any, now time.Time) (used5h, used7d *float64, reset5h, reset7d *time.Time) {
	if len(extra) == 0 {
		return nil, nil, nil, nil
	}

	if snapRaw, ok := extra[antigravityUsageSnapshotExtraKey]; ok {
		if snap, ok := snapRaw.(map[string]any); ok {
			if m5h, ok := snap["five_hour"].(map[string]any); ok {
				used5h, reset5h = oauthUsageExtractAntigravityWindowMap(m5h)
				used5h, reset5h = oauthUsageNormalizeExpiredWindow(used5h, reset5h, now)
			}
			if m7d, ok := snap["seven_day"].(map[string]any); ok {
				used7d, reset7d = oauthUsageExtractAntigravityWindowMap(m7d)
				used7d, reset7d = oauthUsageNormalizeExpiredWindow(used7d, reset7d, now)
			}

			for _, groupMap := range oauthUsageSliceOfMaps(snap["quota_groups"]) {
				for _, wMap := range oauthUsageSliceOfMaps(groupMap["windows"]) {
					winName, _ := wMap["window"].(string)
					winName = strings.ToLower(strings.TrimSpace(winName))
					pct, resetAt := oauthUsageExtractAntigravityWindowMap(wMap)
					pct, resetAt = oauthUsageNormalizeExpiredWindow(pct, resetAt, now)
					switch winName {
					case "5h":
						if pct != nil && (used5h == nil || *pct > *used5h) {
							used5h = pct
							reset5h = resetAt
						} else if reset5h == nil && resetAt != nil {
							reset5h = resetAt
						}
					case "weekly", "7d":
						if pct != nil && (used7d == nil || *pct > *used7d) {
							used7d = pct
							reset7d = resetAt
						} else if reset7d == nil && resetAt != nil {
							reset7d = resetAt
						}
					}
				}
			}
		}
	}

	if used5h == nil {
		used5h = oauthUsageNormalizePercent(extra["antigravity_5h_used_percent"], false)
	}
	if reset5h == nil {
		reset5h = oauthUsageParseResetAt(extra["antigravity_5h_reset_at"])
	}
	if used7d == nil {
		used7d = oauthUsageNormalizePercent(extra["antigravity_7d_used_percent"], false)
	}
	if reset7d == nil {
		reset7d = oauthUsageParseResetAt(extra["antigravity_7d_reset_at"])
	}

	return used5h, used7d, reset5h, reset7d
}

func extractPlatformGenericOAuthUsageWindows(platform string, extra map[string]any) (used5h, used7d *float64, reset5h, reset7d *time.Time) {
	if len(extra) == 0 || platform == "" {
		return nil, nil, nil, nil
	}
	used5h = oauthUsageNormalizePercent(extra[platform+"_5h_used_percent"], false)
	reset5h = oauthUsageParseResetAt(extra[platform+"_5h_reset_at"])

	used7d = oauthUsageNormalizePercent(extra[platform+"_7d_used_percent"], false)
	if used7d == nil {
		used7d = oauthUsageNormalizePercent(extra[platform+"_weekly_used_percent"], false)
	}
	reset7d = oauthUsageParseResetAt(extra[platform+"_7d_reset_at"])
	if reset7d == nil {
		reset7d = oauthUsageParseResetAt(extra[platform+"_weekly_reset_at"])
	}
	return used5h, used7d, reset5h, reset7d
}

func oauthUsageSliceOfMaps(raw any) []map[string]any {
	switch typed := raw.(type) {
	case []map[string]any:
		return typed
	case []any:
		out := make([]map[string]any, 0, len(typed))
		for _, item := range typed {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func oauthUsageExtractAntigravityWindowMap(wMap map[string]any) (*float64, *time.Time) {
	if len(wMap) == 0 {
		return nil, nil
	}
	// Antigravity 的 UsageProgress.Utilization 与 AntigravityQuotaWindow.Utilization 均为 0..100 百分比。
	var pct *float64
	for _, key := range []string{"used_percent", "used_pct", "percent", "pct", "utilization"} {
		if v, exists := wMap[key]; exists {
			if parsed := oauthUsageNormalizePercent(v, false); parsed != nil {
				pct = parsed
				break
			}
		}
	}
	if pct == nil {
		return oauthUsageExtractWindowMap(wMap)
	}
	return pct, oauthUsageExtractWindowResetAt(wMap)
}

func oauthUsageExtractWindowMap(raw any) (*float64, *time.Time) {
	wMap, ok := raw.(map[string]any)
	if !ok || len(wMap) == 0 {
		return nil, nil
	}

	var pct *float64
	for _, key := range []string{"used_percent", "used_pct", "percent", "pct"} {
		if v, exists := wMap[key]; exists {
			if parsed := oauthUsageNormalizePercent(v, false); parsed != nil {
				pct = parsed
				break
			}
		}
	}
	if pct == nil {
		for _, key := range []string{"utilization", "usage_ratio", "ratio"} {
			if v, exists := wMap[key]; exists {
				if parsed := oauthUsageNormalizePercent(v, true); parsed != nil {
					pct = parsed
					break
				}
			}
		}
	}
	if pct == nil {
		if rem, exists := wMap["remaining_fraction"]; exists {
			if frac, ok := oauthUsageParseNumber(rem); ok {
				if frac > 1 {
					frac = frac / 100
				}
				used := oauthUsageClampPercent((1.0 - frac) * 100)
				pct = &used
			}
		}
	}

	return pct, oauthUsageExtractWindowResetAt(wMap)
}

func oauthUsageExtractWindowResetAt(wMap map[string]any) *time.Time {
	for _, key := range []string{"resets_at", "reset_at", "reset_time", "reset"} {
		if v, exists := wMap[key]; exists {
			if ts := oauthUsageParseResetAt(v); ts != nil {
				return ts
			}
		}
	}
	return nil
}

func oauthUsageNormalizePercent(raw any, ratioScale bool) *float64 {
	v, ok := oauthUsageParseNumber(raw)
	if !ok {
		return nil
	}
	if ratioScale {
		v *= 100
	}
	clamped := oauthUsageClampPercent(v)
	return &clamped
}

func oauthUsageClampPercent(v float64) float64 {
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	// 消除 0.29 * 100 = 28.999999999999996 这类浮点舍入误差。
	return math.Round(v*1e6) / 1e6
}

func oauthUsageParseNumber(raw any) (float64, bool) {
	if raw == nil {
		return 0, false
	}
	var value float64
	switch v := raw.(type) {
	case float64:
		value = v
	case float32:
		value = float64(v)
	case int:
		value = float64(v)
	case int64:
		value = float64(v)
	case int32:
		value = float64(v)
	case uint:
		value = float64(v)
	case uint64:
		value = float64(v)
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return 0, false
		}
		value = parsed
	case string:
		trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "%"))
		if trimmed == "" {
			return 0, false
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return 0, false
		}
		value = parsed
	default:
		return 0, false
	}
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, false
	}
	return value, true
}

func oauthUsageParsePositiveInt(raw any) (int, bool) {
	v, ok := oauthUsageParseNumber(raw)
	if !ok || v <= 0 || v > math.MaxInt32 {
		return 0, false
	}
	return int(math.Round(v)), true
}

func oauthUsageParseResetAt(raw any) *time.Time {
	switch v := raw.(type) {
	case nil:
		return nil
	case time.Time:
		if v.IsZero() {
			return nil
		}
		t := v.UTC()
		return &t
	case *time.Time:
		if v == nil || v.IsZero() {
			return nil
		}
		t := v.UTC()
		return &t
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return nil
		}
		if ts, err := parseTime(trimmed); err == nil && !ts.IsZero() {
			u := ts.UTC()
			return &u
		}
		if num, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return oauthUsageUnixNumberToTime(num)
		}
		return nil
	case json.Number:
		if num, err := v.Int64(); err == nil {
			return oauthUsageUnixIntToTime(num)
		}
		if num, err := v.Float64(); err == nil {
			return oauthUsageUnixNumberToTime(num)
		}
		return nil
	case float64:
		return oauthUsageUnixNumberToTime(v)
	case float32:
		return oauthUsageUnixNumberToTime(float64(v))
	case int:
		return oauthUsageUnixIntToTime(int64(v))
	case int64:
		return oauthUsageUnixIntToTime(v)
	case int32:
		return oauthUsageUnixIntToTime(int64(v))
	default:
		return nil
	}
}

func oauthUsageUnixNumberToTime(num float64) *time.Time {
	if math.IsNaN(num) || math.IsInf(num, 0) || num <= 0 {
		return nil
	}
	return oauthUsageUnixIntToTime(int64(num))
}

func oauthUsageUnixIntToTime(sec int64) *time.Time {
	if sec <= 0 {
		return nil
	}
	// 大于 1e11 视为毫秒时间戳。
	if sec > 1e11 {
		sec = sec / 1000
	}
	t := time.Unix(sec, 0).UTC()
	return &t
}

func oauthUsageMarshalRawMap(src accountOAuthUsageSourceRow) string {
	raw := make(map[string]any)
	platform := strings.ToLower(strings.TrimSpace(src.Platform))

	for k, v := range src.Extra {
		if v == nil {
			continue
		}
		if !oauthUsageIsRawAllowlistedKey(k, platform) {
			continue
		}
		if k == "model_rate_limits" {
			m, ok := v.(map[string]any)
			if !ok || len(m) == 0 {
				continue
			}
		}
		raw[k] = v
	}

	if src.SessionWindowStatus != "" {
		raw["session_window_status"] = src.SessionWindowStatus
	}
	if src.SessionWindowStart != nil && !src.SessionWindowStart.IsZero() {
		raw["session_window_start"] = src.SessionWindowStart.UTC().Format(time.RFC3339)
	}
	if src.SessionWindowEnd != nil && !src.SessionWindowEnd.IsZero() {
		raw["session_window_end"] = src.SessionWindowEnd.UTC().Format(time.RFC3339)
	}

	if len(raw) == 0 {
		return "{}"
	}
	data, err := json.Marshal(raw)
	if err != nil || len(data) == 0 {
		return "{}"
	}
	return string(data)
}

var oauthUsageExactExtraKeys = map[string]struct{}{
	"codex_usage_updated_at":        {},
	"codex_credits_snapshot":        {},
	"session_window_utilization":    {},
	"seven_day_sonnet":              {},
	"seven_day_overage_included":    {},
	"grok_billing_snapshot":         {},
	"grok_usage_snapshot":           {},
	"antigravity_usage_snapshot":    {},
	"antigravity_quota_scopes":      {},
	"antigravity_credits_overages":  {},
	"drive_tier_updated_at":         {},
	"five_hour":                     {},
	"seven_day":                     {},
	"model_rate_limits":             {},
	"codex_reset_credit_state":      {},
	"codex_reset_credit_last_state": {},
}

var oauthUsageExtraPrefixes = []string{
	"codex_5h_",
	"codex_7d_",
	"codex_primary_",
	"codex_secondary_",
	"passive_usage_",
	"grok_sched_",
	"antigravity_sched_",
	"antigravity_5h_",
	"antigravity_7d_",
	"drive_storage_",
	"gemini_5h_",
	"gemini_7d_",
	"gemini_usage_",
	"gemini_quota_",
}

var oauthUsageExtraSuffixes = []string{
	"_5h_used_percent",
	"_7d_used_percent",
	"_weekly_used_percent",
	"_5h_reset_at",
	"_7d_reset_at",
	"_weekly_reset_at",
}

func oauthUsageIsRelevantExtraKey(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	if _, ok := oauthUsageExactExtraKeys[key]; ok {
		return true
	}
	for _, prefix := range oauthUsageExtraPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	for _, suffix := range oauthUsageExtraSuffixes {
		if strings.HasSuffix(key, suffix) {
			return true
		}
	}
	return false
}

func oauthUsageIsRawAllowlistedKey(key, platform string) bool {
	if oauthUsageIsRelevantExtraKey(key) {
		return true
	}
	if platform != "" {
		for _, prefix := range []string{platform + "_5h_", platform + "_7d_", platform + "_weekly_"} {
			if strings.HasPrefix(key, prefix) {
				return true
			}
		}
	}
	return false
}
