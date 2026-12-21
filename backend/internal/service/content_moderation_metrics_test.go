package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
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
		mergeModerationMetricBucketDelta(&cur, b)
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
	svc.recordAuditCacheHitMetric()
	svc.nowFn = func() time.Time { return m2 }
	svc.recordPreBlockSyncMetric(20, ContentModerationActionBlock)
	svc.recordAuditAPICallMetric(100, 2, 4200)

	// Flush fails -> increments merged back into pending buffer.
	svc.flushMetricBuckets(time.Second)

	// Record a 3rd minute -> cap of 2 evicts oldest minute m1.
	svc.nowFn = func() time.Time { return m3 }
	svc.recordPreBlockSyncMetric(30, ContentModerationActionError)
	svc.recordAuditAPICallMetric(200, 0, 8400)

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
	require.Equal(t, int64(1), got[m2.Truncate(time.Minute)].AuditAPICalls)
	require.Equal(t, int64(100), got[m2.Truncate(time.Minute)].AuditInputTokens)
	require.Equal(t, int64(2), got[m2.Truncate(time.Minute)].AuditOutputTokens)
	require.Equal(t, int64(4200), got[m2.Truncate(time.Minute)].AuditCostNanoUSD)
	require.Equal(t, int64(1), got[m3.Truncate(time.Minute)].PreBlockErrors)
	require.Equal(t, int64(8400), got[m3.Truncate(time.Minute)].AuditCostNanoUSD)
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
		{BucketStart: tBefore, PreBlockChecked: 99, PreBlockAllowed: 99, PreBlockLatencyTotalMS: 990, AuditAPICalls: 50, AuditCacheHits: 49, AuditInputTokens: 9900, AuditCostNanoUSD: 415800},
		{BucketStart: tStart, PreBlockChecked: 4, PreBlockAllowed: 3, PreBlockBlocked: 1, PreBlockLatencyTotalMS: 400, AuditAPICalls: 3, AuditCacheHits: 1, AuditInputTokens: 1000, AuditOutputTokens: 10, AuditCostNanoUSD: 42000},
		{BucketStart: tRightEdge, PreBlockChecked: 88, PreBlockBlocked: 88, PreBlockLatencyTotalMS: 880, AuditAPICalls: 88, AuditInputTokens: 8800, AuditCostNanoUSD: 369600},
	}))

	// Unflushed in-memory increments: one inside range (tMid), one on excluded right edge (tRightEdge).
	svc.nowFn = func() time.Time { return tMid.Add(45 * time.Second) }
	svc.recordPreBlockSyncMetric(100, ContentModerationActionBlock)
	svc.recordPreBlockSyncMetric(50, ContentModerationActionError)
	svc.recordAuditAPICallMetric(500, 5, 21000)
	svc.recordAuditCacheHitMetric()
	svc.nowFn = func() time.Time { return tRightEdge.Add(5 * time.Second) }
	svc.recordPreBlockSyncMetric(999, ContentModerationActionBlock)
	svc.recordAuditAPICallMetric(999, 0, 41958)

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
	require.Equal(t, int64(2), procStatus.AuditAPICalls)
	require.Equal(t, int64(1), procStatus.AuditCacheHits)
	require.Equal(t, int64(1499), procStatus.AuditInputTokens)
	require.Equal(t, int64(5), procStatus.AuditOutputTokens)
	require.InDelta(t, float64(62958)/1e9, procStatus.AuditCostUSD, 1e-12)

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
	require.Equal(t, int64(4), rangedStatus.AuditAPICalls)
	require.Equal(t, int64(2), rangedStatus.AuditCacheHits)
	require.Equal(t, int64(1500), rangedStatus.AuditInputTokens)
	require.Equal(t, int64(15), rangedStatus.AuditOutputTokens)
	require.InDelta(t, float64(63000)/1e9, rangedStatus.AuditCostUSD, 1e-12)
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

func TestModerationAuditCostNanoUSD(t *testing.T) {
	require.Equal(t, int64(42), moderationAuditCostNanoUSD("typesafe", "jev-latest", 1, 0))
	require.Equal(t, int64(42_000_000), moderationAuditCostNanoUSD("typesafe", "jev-latest", 1_000_000, 500))
	require.InDelta(t, 0.042, nanoUSDToUSD(moderationAuditCostNanoUSD("typesafe", "jev-latest", 1_000_000, 500)), 1e-12)
	require.Equal(t, int64(4200), moderationAuditCostNanoUSD("typesafe", "jev-1.13.0", 100, 99))
	require.Equal(t, int64(4200), moderationAuditCostNanoUSD("TYPESAFE", "typesafe/jev-latest", 100, 0))
	require.Equal(t, int64(0), moderationAuditCostNanoUSD("openai", "omni-moderation-latest", 1000, 100))
	require.Equal(t, int64(0), moderationAuditCostNanoUSD("typesafe", "unknown-model", 1000, 100))
	require.Equal(t, int64(0), moderationAuditCostNanoUSD("typesafe", "jev-latest", 0, 100))
	require.Equal(t, int64(0), moderationAuditCostNanoUSD("typesafe", "jev-latest", -10, 100))
	require.Equal(t, float64(0), nanoUSDToUSD(0))
	require.Equal(t, float64(0), nanoUSDToUSD(-1))
}

func newTypeSafeAnswersPayload(sexualScore float64) map[string]any {
	answers := make(map[string]any, len(ContentModerationCategories()))
	for _, cat := range ContentModerationCategories() {
		score := 0.01
		if cat == "sexual" {
			score = sexualScore
		}
		answers[cat] = map[string]any{"type": "noul", "noul": score}
	}
	return answers
}

func TestContentModerationMetrics_SingleflightDedupAndEngineMetaUsage(t *testing.T) {
	var upstreamCalls atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{}, 1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-gate
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"model":   "jev-1.13.0",
			"usage":   map[string]any{"input_tokens": 250, "output_tokens": 3},
			"answers": newTypeSafeAnswersPayload(0.95),
		}))
	}))
	defer server.Close()

	repo := newMetricBucketTestRepo()
	fixedNow := time.Date(2026, 12, 19, 13, 0, 10, 0, time.UTC)
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{}},
		repo,
		nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(svc.Stop)
	svc.httpClient = server.Client()
	svc.nowFn = func() time.Time { return fixedNow }

	cfg := defaultContentModerationConfig()
	cfg.Engine = ContentModerationEngineTypeSafe
	cfg.Mode = ContentModerationModePreBlock
	cfg.BaseURL = server.URL
	cfg.Model = "jev-latest"
	cfg.APIKeys = []string{"ts-key-1"}

	content := ContentModerationInput{Text: "concurrent flagged payload"}
	content.Normalize()
	hashText := content.Hash()

	const concurrency = 5
	var wg sync.WaitGroup
	decisions := make([]*ContentModerationDecision, concurrency)
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			decisions[idx] = svc.checkSync(
				context.Background(),
				ContentModerationCheckInput{UserID: int64(idx + 1), Model: "gpt-5"},
				cfg,
				content,
				hashText,
				nil,
				true,
			)
		}(i)
	}

	<-started
	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()

	require.Equal(t, int32(1), upstreamCalls.Load(), "singleflight must issue exactly one upstream request")
	for _, d := range decisions {
		require.NotNil(t, d)
		require.True(t, d.Blocked)
	}

	// Process scope: 5 checked, but only 1 API call / 250 input tokens / 3 output tokens / 10500 nano-USD.
	status, err := svc.GetStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(concurrency), status.PreBlockChecked)
	require.Equal(t, int64(concurrency), status.PreBlockBlocked)
	require.Equal(t, int64(1), status.AuditAPICalls)
	require.Equal(t, int64(0), status.AuditCacheHits)
	require.Equal(t, int64(250), status.AuditInputTokens)
	require.Equal(t, int64(3), status.AuditOutputTokens)
	require.InDelta(t, float64(250*42)/1e9, status.AuditCostUSD, 1e-12)

	// Range scope (flushed to DB) matches process totals with zero duplication.
	svc.flushMetricBuckets(time.Second)
	from := fixedNow.Add(-time.Minute)
	to := fixedNow.Add(time.Minute)
	ranged, err := svc.GetStatusWithRange(context.Background(), &from, &to)
	require.NoError(t, err)
	require.Equal(t, int64(1), ranged.AuditAPICalls)
	require.Equal(t, int64(250), ranged.AuditInputTokens)
	require.Equal(t, int64(3), ranged.AuditOutputTokens)
	require.InDelta(t, float64(250*42)/1e9, ranged.AuditCostUSD, 1e-12)

	// Persisted logs still carry per-audit EngineMeta usage details.
	var logs []ContentModerationLog
	require.Eventually(t, func() bool {
		repo.contentModerationTestRepo.mu.Lock()
		defer repo.contentModerationTestRepo.mu.Unlock()
		if len(repo.logs) != concurrency {
			return false
		}
		logs = append([]ContentModerationLog(nil), repo.logs...)
		return true
	}, 2*time.Second, 10*time.Millisecond)
	require.Len(t, logs, concurrency)
	for _, l := range logs {
		require.NotNil(t, l.EngineMeta)
		require.Equal(t, 250, l.EngineMeta.InputTokens)
		require.Equal(t, 3, l.EngineMeta.OutputTokens)
		require.InDelta(t, float64(250*42)/1e9, l.EngineMeta.CostUSD, 1e-12)
	}
}

func TestContentModerationMetrics_CleanCacheHitAndZeroAPILocalPaths(t *testing.T) {
	var upstreamCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"model":   "jev-1.13.0",
			"usage":   map[string]any{"input_tokens": 120, "output_tokens": 0},
			"answers": newTypeSafeAnswersPayload(0.02),
		}))
	}))
	defer server.Close()

	repo := newMetricBucketTestRepo()
	fixedNow := time.Date(2026, 12, 19, 14, 0, 5, 0, time.UTC)
	svc := &ContentModerationService{
		settingRepo:          &contentModerationTestSettingRepo{values: map[string]string{}},
		repo:                 repo,
		httpClient:           server.Client(),
		keyHealth:            make(map[string]*contentModerationKeyHealth),
		pendingMetricBuckets: make(map[time.Time]ContentModerationMetricBucket),
		cleanCacheTTL:        time.Minute,
		nowFn:                func() time.Time { return fixedNow },
	}

	cfg := defaultContentModerationConfig()
	cfg.Engine = ContentModerationEngineTypeSafe
	cfg.Mode = ContentModerationModePreBlock
	cfg.BaseURL = server.URL
	cfg.Model = "jev-latest"
	cfg.APIKeys = []string{"ts-key-1"}
	cfg.RecordNonHits = false

	content := ContentModerationInput{Text: "benign repeated text"}
	content.Normalize()
	hashText := content.Hash()

	// 1st call: real upstream API call -> populates clean cache.
	d1 := svc.checkSync(context.Background(), ContentModerationCheckInput{UserID: 1}, cfg, content, hashText, nil, true)
	require.True(t, d1.Allowed)
	// 2nd & 3rd calls: clean cache hit -> only audit_cache_hits increments.
	d2 := svc.checkSync(context.Background(), ContentModerationCheckInput{UserID: 2}, cfg, content, hashText, nil, true)
	require.True(t, d2.Allowed)
	d3 := svc.checkSync(context.Background(), ContentModerationCheckInput{UserID: 3}, cfg, content, hashText, nil, true)
	require.True(t, d3.Allowed)

	// Image-only input on TypeSafe aborts before HTTP -> must not count as audit_api_calls.
	imgOnly := ContentModerationInput{Images: []string{"https://example.com/a.png"}}
	dImg := svc.checkSync(context.Background(), ContentModerationCheckInput{UserID: 4}, cfg, imgOnly, imgOnly.Hash(), nil, true)
	require.True(t, dImg.Allowed)

	// Local keyword_block & hash_block recordPreBlockSyncMetric directly without API or clean cache.
	svc.recordPreBlockSyncMetric(0, ContentModerationActionKeywordBlock)
	svc.recordPreBlockSyncMetric(0, ContentModerationActionHashBlock)

	require.Equal(t, int32(1), upstreamCalls.Load())
	status, err := svc.GetStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(6), status.PreBlockChecked)
	require.Equal(t, int64(3), status.PreBlockAllowed)
	require.Equal(t, int64(2), status.PreBlockBlocked)
	require.Equal(t, int64(1), status.PreBlockErrors)
	require.Equal(t, int64(1), status.AuditAPICalls)
	require.Equal(t, int64(2), status.AuditCacheHits)
	require.Equal(t, int64(120), status.AuditInputTokens)
	require.Equal(t, int64(0), status.AuditOutputTokens)
	require.InDelta(t, float64(120*42)/1e9, status.AuditCostUSD, 1e-12)
}

func TestContentModerationMetrics_RetryAndObserveAndOpenAI(t *testing.T) {
	var attempts atomic.Int32
	tsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"model":   "jev-1.13.0",
			"usage":   map[string]any{"input_tokens": 300, "output_tokens": 0},
			"answers": newTypeSafeAnswersPayload(0.05),
		}))
	}))
	defer tsServer.Close()

	openaiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewEncoder(w).Encode(moderationAPIResponse{
			Model:   "omni-moderation-latest",
			Results: []moderationAPIResult{{Flagged: false, CategoryScores: map[string]float64{"sexual": 0.01}}},
		}))
	}))
	defer openaiServer.Close()

	repo := newMetricBucketTestRepo()
	fixedNow := time.Date(2026, 12, 19, 15, 0, 5, 0, time.UTC)
	svc := &ContentModerationService{
		settingRepo:          &contentModerationTestSettingRepo{values: map[string]string{}},
		repo:                 repo,
		httpClient:           tsServer.Client(),
		keyHealth:            make(map[string]*contentModerationKeyHealth),
		pendingMetricBuckets: make(map[time.Time]ContentModerationMetricBucket),
		nowFn:                func() time.Time { return fixedNow },
	}

	// 1. Observe mode (queueDelay != nil, allowBlock = false) with 1 retry: 2 upstream HTTP attempts, 1 billed 2xx response.
	tsCfg := defaultContentModerationConfig()
	tsCfg.Engine = ContentModerationEngineTypeSafe
	tsCfg.Mode = ContentModerationModeObserve
	tsCfg.BaseURL = tsServer.URL
	tsCfg.Model = "jev-latest"
	tsCfg.APIKeys = []string{"ts-key-a", "ts-key-b"}
	tsCfg.RetryCount = 1

	queueDelay := 12
	_ = svc.checkSync(context.Background(), ContentModerationCheckInput{UserID: 10}, tsCfg, ContentModerationInput{Text: "observe retry"}, "h1", &queueDelay, false)

	// 2. OpenAI engine call: counts audit_api_calls (+1) with 0 tokens and $0 cost.
	oaCfg := defaultContentModerationConfig()
	oaCfg.Engine = ContentModerationEngineOpenAI
	oaCfg.Mode = ContentModerationModeObserve
	oaCfg.BaseURL = openaiServer.URL
	oaCfg.Model = "omni-moderation-latest"
	oaCfg.APIKeys = []string{"oa-key-1"}
	oaCfg.RetryCount = 0

	_ = svc.checkSync(context.Background(), ContentModerationCheckInput{UserID: 11}, oaCfg, ContentModerationInput{Text: "openai observe"}, "h2", &queueDelay, false)

	status, err := svc.GetStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(0), status.PreBlockChecked, "observe mode must not touch pre_block counters")
	require.Equal(t, int64(3), status.AuditAPICalls, "2 TypeSafe attempts + 1 OpenAI call")
	require.Equal(t, int64(0), status.AuditCacheHits)
	require.Equal(t, int64(300), status.AuditInputTokens)
	require.Equal(t, int64(0), status.AuditOutputTokens)
	require.InDelta(t, float64(300*42)/1e9, status.AuditCostUSD, 1e-12)
}
