package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type metricBucketTestRepo struct {
	contentModerationTestRepo

	mu                 sync.Mutex
	buckets            map[time.Time]ContentModerationMetricBucket
	upsertErr          error
	upsertCalls        int
	aggregateErr       error
	cleanupErr         error
	lastCleanupBefore  time.Time
	cleanupBucketCalls int
}

func newMetricBucketTestRepo() *metricBucketTestRepo {
	return &metricBucketTestRepo{
		buckets: make(map[time.Time]ContentModerationMetricBucket),
	}
}

func (r *metricBucketTestRepo) UpsertMetricBuckets(_ context.Context, buckets []ContentModerationMetricBucket) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.upsertCalls++
	if r.upsertErr != nil {
		return r.upsertErr
	}
	for _, b := range buckets {
		key := b.BucketStart.UTC().Truncate(time.Minute)
		cur := r.buckets[key]
		cur.BucketStart = key
		cur.PreBlockChecked += b.PreBlockChecked
		cur.PreBlockAllowed += b.PreBlockAllowed
		cur.PreBlockBlocked += b.PreBlockBlocked
		cur.PreBlockErrors += b.PreBlockErrors
		cur.PreBlockLatencyTotalMS += b.PreBlockLatencyTotalMS
		r.buckets[key] = cur
	}
	return nil
}

func (r *metricBucketTestRepo) AggregateMetricBuckets(_ context.Context, from, to time.Time) (*ContentModerationMetricTotals, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.aggregateErr != nil {
		return nil, r.aggregateErr
	}
	fromStart := from.UTC().Truncate(time.Minute)
	toUTC := to.UTC()
	out := &ContentModerationMetricTotals{}
	for ts, b := range r.buckets {
		if !ts.Before(fromStart) && ts.Before(toUTC) {
			out.addBucket(b)
		}
	}
	return out, nil
}

func (r *metricBucketTestRepo) CleanupExpiredMetricBuckets(_ context.Context, before time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cleanupBucketCalls++
	r.lastCleanupBefore = before.UTC()
	if r.cleanupErr != nil {
		return 0, r.cleanupErr
	}
	var deleted int64
	for ts := range r.buckets {
		if ts.Before(before.UTC()) {
			delete(r.buckets, ts)
			deleted++
		}
	}
	return deleted, nil
}

func (r *metricBucketTestRepo) snapshotBuckets() map[time.Time]ContentModerationMetricBucket {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[time.Time]ContentModerationMetricBucket, len(r.buckets))
	for k, v := range r.buckets {
		out[k] = v
	}
	return out
}

func TestContentModerationMetrics_ConcurrentRecordAndStopFlush(t *testing.T) {
	repo := newMetricBucketTestRepo()
	settingRepo := &contentModerationTestSettingRepo{values: map[string]string{}}
	svc := NewContentModerationService(settingRepo, repo, nil, nil, nil, nil, nil, nil)

	fixedNow := time.Date(2026, 12, 19, 10, 15, 25, 0, time.UTC)
	svc.nowFn = func() time.Time { return fixedNow }

	var wg sync.WaitGroup
	const workers = 10
	const perWorker = 20
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				svc.recordPreBlockSyncMetric(10, ContentModerationActionAllow)
				svc.recordPreBlockSyncMetric(20, ContentModerationActionBlock)
				svc.recordPreBlockSyncMetric(30, ContentModerationActionError)
			}
		}()
	}
	wg.Wait()

	// Stop triggers final flush.
	svc.Stop()

	expectedBucket := time.Date(2026, 12, 19, 10, 15, 0, 0, time.UTC)
	got := repo.snapshotBuckets()
	require.Len(t, got, 1)
	b := got[expectedBucket]
	require.Equal(t, int64(workers*perWorker*3), b.PreBlockChecked)
	require.Equal(t, int64(workers*perWorker), b.PreBlockAllowed)
	require.Equal(t, int64(workers*perWorker), b.PreBlockBlocked)
	require.Equal(t, int64(workers*perWorker), b.PreBlockErrors)
	require.Equal(t, int64(workers*perWorker*60), b.PreBlockLatencyTotalMS)
}

func TestContentModerationMetrics_PeriodicFlushWorker(t *testing.T) {
	repo := newMetricBucketTestRepo()
	svc := &ContentModerationService{
		settingRepo:          &contentModerationTestSettingRepo{values: map[string]string{}},
		repo:                 repo,
		pendingMetricBuckets: make(map[time.Time]ContentModerationMetricBucket),
		metricFlushInterval:  15 * time.Millisecond,
		stopCh:               make(chan struct{}),
		nowFn:                func() time.Time { return time.Date(2026, 12, 19, 11, 0, 10, 0, time.UTC) },
	}
	svc.workers.Add(1)
	go func() {
		defer svc.workers.Done()
		svc.metricFlushWorker()
	}()
	defer svc.Stop()

	svc.recordPreBlockSyncMetric(40, ContentModerationActionAllow)

	expectedBucket := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	require.Eventually(t, func() bool {
		b, ok := repo.snapshotBuckets()[expectedBucket]
		return ok && b.PreBlockChecked == 1 && b.PreBlockAllowed == 1 && b.PreBlockLatencyTotalMS == 40
	}, time.Second, 10*time.Millisecond)
}

func TestContentModerationMetrics_FlushFailureMergeBackAndCap(t *testing.T) {
	repo := newMetricBucketTestRepo()
	repo.upsertErr = errors.New("db down")

	svc := &ContentModerationService{
		settingRepo:          &contentModerationTestSettingRepo{values: map[string]string{}},
		repo:                 repo,
		pendingMetricBuckets: make(map[time.Time]ContentModerationMetricBucket),
		maxPendingBuckets:    2,
	}

	m1 := time.Date(2026, 12, 19, 12, 1, 10, 0, time.UTC)
	m2 := time.Date(2026, 12, 19, 12, 2, 10, 0, time.UTC)
	m3 := time.Date(2026, 12, 19, 12, 3, 10, 0, time.UTC)

	svc.nowFn = func() time.Time { return m1 }
	svc.recordPreBlockSyncMetric(10, ContentModerationActionAllow)
	svc.nowFn = func() time.Time { return m2 }
	svc.recordPreBlockSyncMetric(20, ContentModerationActionBlock)

	// Flush fails -> increments merged back into pending buffer.
	svc.flushMetricBuckets(time.Second)

	// Record a 3rd minute -> cap of 2 evicts oldest minute m1.
	svc.nowFn = func() time.Time { return m3 }
	svc.recordPreBlockSyncMetric(30, ContentModerationActionError)

	// DB recovers -> flush succeeds and persists m2 + m3.
	repo.mu.Lock()
	repo.upsertErr = nil
	repo.mu.Unlock()
	svc.flushMetricBuckets(time.Second)

	got := repo.snapshotBuckets()
	require.Len(t, got, 2)
	_, hasM1 := got[m1.Truncate(time.Minute)]
	require.False(t, hasM1, "oldest bucket should be evicted when over cap")
	require.Equal(t, int64(1), got[m2.Truncate(time.Minute)].PreBlockBlocked)
	require.Equal(t, int64(1), got[m3.Truncate(time.Minute)].PreBlockErrors)
}

func TestContentModerationMetrics_GetStatusWithRange_MergesDBAndPendingHalfOpen(t *testing.T) {
	repo := newMetricBucketTestRepo()
	settingRepo := &contentModerationTestSettingRepo{values: map[string]string{}}
	svc := &ContentModerationService{
		settingRepo:          settingRepo,
		repo:                 repo,
		keyHealth:            make(map[string]*contentModerationKeyHealth),
		pendingMetricBuckets: make(map[time.Time]ContentModerationMetricBucket),
	}

	// Pre-populate persisted buckets across boundaries.
	tBefore := time.Date(2026, 12, 18, 15, 59, 0, 0, time.UTC) // before range
	tStart := time.Date(2026, 12, 18, 16, 0, 0, 0, time.UTC)   // 2026-12-19 00:00:00+08:00 (included)
	tMid := time.Date(2026, 12, 19, 5, 30, 0, 0, time.UTC)     // inside range (included)
	tRightEdge := time.Date(2026, 12, 19, 16, 0, 0, 0, time.UTC)

	require.NoError(t, repo.UpsertMetricBuckets(context.Background(), []ContentModerationMetricBucket{
		{BucketStart: tBefore, PreBlockChecked: 99, PreBlockAllowed: 99, PreBlockLatencyTotalMS: 990},
		{BucketStart: tStart, PreBlockChecked: 4, PreBlockAllowed: 3, PreBlockBlocked: 1, PreBlockLatencyTotalMS: 400},
		{BucketStart: tRightEdge, PreBlockChecked: 88, PreBlockBlocked: 88, PreBlockLatencyTotalMS: 880},
	}))

	// Unflushed in-memory increments: one inside range (tMid), one on excluded right edge (tRightEdge).
	svc.nowFn = func() time.Time { return tMid.Add(45 * time.Second) }
	svc.recordPreBlockSyncMetric(100, ContentModerationActionBlock)
	svc.recordPreBlockSyncMetric(50, ContentModerationActionError)
	svc.nowFn = func() time.Time { return tRightEdge.Add(5 * time.Second) }
	svc.recordPreBlockSyncMetric(999, ContentModerationActionBlock)

	// Simulate live runtime counter that must stay real-time regardless of query range.
	svc.preBlockActive.Store(7)

	// 1. Default GetStatus (process scope): reflects process atomics only.
	procStatus, err := svc.GetStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, ContentModerationStatsScopeProcess, procStatus.StatsScope)
	require.Nil(t, procStatus.StatsFrom)
	require.Nil(t, procStatus.StatsTo)
	require.Equal(t, int64(3), procStatus.PreBlockChecked)
	require.Equal(t, 7, procStatus.PreBlockActive)

	// 2. Natural day range [2026-12-19 00:00+08:00, 2026-12-20 00:00+08:00) = [16:00Z, next 16:00Z)
	loc := time.FixedZone("UTC+8", 8*3600)
	dayFrom := time.Date(2026, 12, 19, 0, 0, 0, 0, loc)
	dayTo := time.Date(2026, 12, 20, 0, 0, 0, 0, loc)

	rangedStatus, err := svc.GetStatusWithRange(context.Background(), &dayFrom, &dayTo)
	require.NoError(t, err)
	require.Equal(t, ContentModerationStatsScopeRange, rangedStatus.StatsScope)
	require.NotNil(t, rangedStatus.StatsFrom)
	require.NotNil(t, rangedStatus.StatsTo)
	require.True(t, rangedStatus.StatsFrom.Equal(dayFrom.UTC()))
	require.True(t, rangedStatus.StatsTo.Equal(dayTo.UTC()))
	// DB tStart (4 checked, 3 allow, 1 block, 400ms) + pending tMid (2 checked, 1 block, 1 error, 150ms)
	// Excludes tBefore and tRightEdge (both DB and pending).
	require.Equal(t, int64(6), rangedStatus.PreBlockChecked)
	require.Equal(t, int64(3), rangedStatus.PreBlockAllowed)
	require.Equal(t, int64(2), rangedStatus.PreBlockBlocked)
	require.Equal(t, int64(1), rangedStatus.PreBlockErrors)
	require.Equal(t, int64(550/6), rangedStatus.PreBlockAvgLatencyMS)
	require.Equal(t, 7, rangedStatus.PreBlockActive)

	// 3. Real-time query ending mid-minute includes current minute bucket.
	liveTo := tMid.Add(20 * time.Second)
	liveStatus, err := svc.GetStatusWithRange(context.Background(), &tMid, &liveTo)
	require.NoError(t, err)
	require.Equal(t, int64(2), liveStatus.PreBlockChecked)
	require.Equal(t, int64(1), liveStatus.PreBlockBlocked)
	require.Equal(t, int64(1), liveStatus.PreBlockErrors)
}

func TestContentModerationMetrics_GetStatusWithRange_NilRepoSafe(t *testing.T) {
	svc := NewContentModerationService(&contentModerationTestSettingRepo{values: map[string]string{}}, nil, nil, nil, nil, nil, nil, nil)

	// Process scope works even when repo is nil.
	status, err := svc.GetStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, ContentModerationStatsScopeProcess, status.StatsScope)

	// Range scope returns clear error without panicking.
	from := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	_, err = svc.GetStatusWithRange(context.Background(), &from, &to)
	require.Error(t, err)
}

func TestContentModerationMetrics_CleanupExpiredBuckets366Days(t *testing.T) {
	repo := newMetricBucketTestRepo()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	oldBucket := now.AddDate(0, 0, -367).Truncate(time.Minute)
	keepBucket := now.AddDate(0, 0, -365).Truncate(time.Minute)

	require.NoError(t, repo.UpsertMetricBuckets(context.Background(), []ContentModerationMetricBucket{
		{BucketStart: oldBucket, PreBlockChecked: 5, PreBlockAllowed: 5},
		{BucketStart: keepBucket, PreBlockChecked: 3, PreBlockAllowed: 3},
	}))

	svc := &ContentModerationService{
		settingRepo: &contentModerationTestSettingRepo{values: map[string]string{}},
		repo:        repo,
		nowFn:       func() time.Time { return now },
	}
	svc.runCleanupOnce()

	require.Equal(t, 1, repo.cleanupBucketCalls)
	require.Equal(t, now.AddDate(0, 0, -366), repo.lastCleanupBefore)
	got := repo.snapshotBuckets()
	require.Len(t, got, 1)
	_, ok := got[keepBucket]
	require.True(t, ok)
}
