package service

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	ContentModerationStatsScopeProcess = "process"
	ContentModerationStatsScopeRange   = "range"

	contentModerationMetricFlushInterval     = 5 * time.Second
	contentModerationMetricFlushTimeout      = 5 * time.Second
	contentModerationMetricStopFlushTimeout  = 3 * time.Second
	contentModerationMetricBucketRetention   = 366
	maxContentModerationStatusRange          = 366 * 24 * time.Hour
	defaultMaxPendingModerationMetricBuckets = 1440
)

type ContentModerationMetricBucket struct {
	BucketStart            time.Time
	PreBlockChecked        int64
	PreBlockAllowed        int64
	PreBlockBlocked        int64
	PreBlockErrors         int64
	PreBlockLatencyTotalMS int64
}

type ContentModerationMetricTotals struct {
	PreBlockChecked        int64
	PreBlockAllowed        int64
	PreBlockBlocked        int64
	PreBlockErrors         int64
	PreBlockLatencyTotalMS int64
}

func (b ContentModerationMetricBucket) isZero() bool {
	return b.PreBlockChecked == 0 &&
		b.PreBlockAllowed == 0 &&
		b.PreBlockBlocked == 0 &&
		b.PreBlockErrors == 0 &&
		b.PreBlockLatencyTotalMS == 0
}

func (t *ContentModerationMetricTotals) addBucket(b ContentModerationMetricBucket) {
	t.PreBlockChecked += b.PreBlockChecked
	t.PreBlockAllowed += b.PreBlockAllowed
	t.PreBlockBlocked += b.PreBlockBlocked
	t.PreBlockErrors += b.PreBlockErrors
	t.PreBlockLatencyTotalMS += b.PreBlockLatencyTotalMS
}

func (t *ContentModerationMetricTotals) addTotals(other ContentModerationMetricTotals) {
	t.PreBlockChecked += other.PreBlockChecked
	t.PreBlockAllowed += other.PreBlockAllowed
	t.PreBlockBlocked += other.PreBlockBlocked
	t.PreBlockErrors += other.PreBlockErrors
	t.PreBlockLatencyTotalMS += other.PreBlockLatencyTotalMS
}

func (s *ContentModerationService) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func (s *ContentModerationService) maxPendingMetricBuckets() int {
	if s != nil && s.maxPendingBuckets > 0 {
		return s.maxPendingBuckets
	}
	return defaultMaxPendingModerationMetricBuckets
}

func (s *ContentModerationService) recordPendingMetricBucket(
	ts time.Time,
	latencyMS int64,
	allowedDelta int64,
	blockedDelta int64,
	errorsDelta int64,
) {
	if s == nil {
		return
	}
	if latencyMS < 0 {
		latencyMS = 0
	}
	bucketStart := ts.UTC().Truncate(time.Minute)

	s.metricBucketsMu.Lock()
	if s.pendingMetricBuckets == nil {
		s.pendingMetricBuckets = make(map[time.Time]ContentModerationMetricBucket)
	}
	bucket, exists := s.pendingMetricBuckets[bucketStart]
	if !exists {
		bucket.BucketStart = bucketStart
	}
	bucket.PreBlockChecked++
	bucket.PreBlockAllowed += allowedDelta
	bucket.PreBlockBlocked += blockedDelta
	bucket.PreBlockErrors += errorsDelta
	bucket.PreBlockLatencyTotalMS += latencyMS
	s.pendingMetricBuckets[bucketStart] = bucket
	if !exists {
		s.trimPendingMetricBucketsLocked(s.maxPendingMetricBuckets())
	}
	s.metricBucketsMu.Unlock()
}

func (s *ContentModerationService) trimPendingMetricBucketsLocked(limit int) int {
	if limit <= 0 || len(s.pendingMetricBuckets) <= limit {
		return 0
	}
	keys := make([]time.Time, 0, len(s.pendingMetricBuckets))
	for k := range s.pendingMetricBuckets {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i].Before(keys[j])
	})
	evictCount := len(keys) - limit
	for i := 0; i < evictCount; i++ {
		delete(s.pendingMetricBuckets, keys[i])
	}
	return evictCount
}

func (s *ContentModerationService) metricFlushWorker() {
	interval := s.metricFlushInterval
	if interval <= 0 {
		interval = contentModerationMetricFlushInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.flushMetricBuckets(contentModerationMetricFlushTimeout)
		}
	}
}

func (s *ContentModerationService) flushMetricBuckets(timeout time.Duration) {
	if s == nil || s.repo == nil {
		return
	}
	if timeout <= 0 {
		timeout = contentModerationMetricFlushTimeout
	}

	s.metricFlushMu.Lock()
	defer s.metricFlushMu.Unlock()

	s.metricBucketsMu.Lock()
	if len(s.pendingMetricBuckets) == 0 {
		s.metricBucketsMu.Unlock()
		return
	}
	batch := s.pendingMetricBuckets
	s.pendingMetricBuckets = make(map[time.Time]ContentModerationMetricBucket)
	s.metricBucketsMu.Unlock()

	buckets := make([]ContentModerationMetricBucket, 0, len(batch))
	for _, b := range batch {
		if b.isZero() {
			continue
		}
		buckets = append(buckets, b)
	}
	if len(buckets) == 0 {
		return
	}
	sort.Slice(buckets, func(i, j int) bool {
		return buckets[i].BucketStart.Before(buckets[j].BucketStart)
	})

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if err := s.repo.UpsertMetricBuckets(ctx, buckets); err != nil {
		s.metricBucketsMu.Lock()
		if s.pendingMetricBuckets == nil {
			s.pendingMetricBuckets = make(map[time.Time]ContentModerationMetricBucket, len(buckets))
		}
		for _, b := range buckets {
			cur, exists := s.pendingMetricBuckets[b.BucketStart]
			if !exists {
				cur.BucketStart = b.BucketStart
			}
			cur.PreBlockChecked += b.PreBlockChecked
			cur.PreBlockAllowed += b.PreBlockAllowed
			cur.PreBlockBlocked += b.PreBlockBlocked
			cur.PreBlockErrors += b.PreBlockErrors
			cur.PreBlockLatencyTotalMS += b.PreBlockLatencyTotalMS
			s.pendingMetricBuckets[b.BucketStart] = cur
		}
		evicted := s.trimPendingMetricBucketsLocked(s.maxPendingMetricBuckets())
		s.metricBucketsMu.Unlock()

		slog.Warn(
			"content_moderation.metric_buckets_flush_failed",
			"bucket_count", len(buckets),
			"evicted_buckets", evicted,
			"error", err,
		)
	}
}

func (s *ContentModerationService) pendingMetricTotalsInRange(fromStart, toUTC time.Time) ContentModerationMetricTotals {
	var totals ContentModerationMetricTotals
	if s == nil {
		return totals
	}
	s.metricBucketsMu.Lock()
	for bucketStart, bucket := range s.pendingMetricBuckets {
		if !bucketStart.Before(fromStart) && bucketStart.Before(toUTC) {
			totals.addBucket(bucket)
		}
	}
	s.metricBucketsMu.Unlock()
	return totals
}

func (s *ContentModerationService) aggregateMetricTotals(
	ctx context.Context,
	fromStart time.Time,
	toUTC time.Time,
) (ContentModerationMetricTotals, error) {
	if s == nil || s.repo == nil {
		return ContentModerationMetricTotals{}, infraerrors.ServiceUnavailable(
			"CONTENT_MODERATION_METRICS_UNAVAILABLE",
			"内容审计指标存储未初始化",
		)
	}

	s.metricFlushMu.RLock()
	defer s.metricFlushMu.RUnlock()

	dbTotals, err := s.repo.AggregateMetricBuckets(ctx, fromStart, toUTC)
	if err != nil {
		return ContentModerationMetricTotals{}, fmt.Errorf("aggregate content moderation metric buckets: %w", err)
	}

	var totals ContentModerationMetricTotals
	if dbTotals != nil {
		totals.addTotals(*dbTotals)
	}
	totals.addTotals(s.pendingMetricTotalsInRange(fromStart, toUTC))
	return totals, nil
}

func validateModerationStatusRange(from, to *time.Time) (time.Time, time.Time, bool, error) {
	if from == nil && to == nil {
		return time.Time{}, time.Time{}, false, nil
	}
	if from == nil || to == nil {
		return time.Time{}, time.Time{}, false, infraerrors.BadRequest(
			"INVALID_MODERATION_STATUS_RANGE",
			"from and to must both be provided",
		)
	}
	fromUTC := from.UTC()
	toUTC := to.UTC()
	if !fromUTC.Before(toUTC) {
		return time.Time{}, time.Time{}, false, infraerrors.BadRequest(
			"INVALID_MODERATION_STATUS_RANGE",
			"from must be before to",
		)
	}
	if toUTC.Sub(fromUTC) > maxContentModerationStatusRange {
		return time.Time{}, time.Time{}, false, infraerrors.BadRequest(
			"INVALID_MODERATION_STATUS_RANGE",
			"time range cannot exceed 366 days",
		)
	}
	return fromUTC, toUTC, true, nil
}
