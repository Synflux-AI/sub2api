package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestContentModerationRepository_UpsertMetricBuckets(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := NewContentModerationRepository(db)
	loc := time.FixedZone("UTC+8", 8*3600)
	t1 := time.Date(2026, 12, 19, 10, 5, 42, 0, loc) // 02:05:00Z
	t1Dup := time.Date(2026, 12, 19, 2, 5, 11, 0, time.UTC)
	t2 := time.Date(2026, 12, 19, 2, 4, 59, 0, time.UTC) // 02:04:00Z (earlier, should be sorted first)

	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO content_moderation_metric_buckets")+
		`[\s\S]*`+
		regexp.QuoteMeta("ON CONFLICT (bucket_start) DO UPDATE SET")+
		`[\s\S]*`+
		regexp.QuoteMeta("pre_block_checked = content_moderation_metric_buckets.pre_block_checked + EXCLUDED.pre_block_checked")).
		WithArgs(
			time.Date(2026, 12, 19, 2, 4, 0, 0, time.UTC), int64(2), int64(1), int64(1), int64(0), int64(30),
			time.Date(2026, 12, 19, 2, 5, 0, 0, time.UTC), int64(5), int64(2), int64(2), int64(1), int64(150),
		).
		WillReturnResult(sqlmock.NewResult(0, 2))

	err = repo.UpsertMetricBuckets(context.Background(), []service.ContentModerationMetricBucket{
		{
			BucketStart:            t1,
			PreBlockChecked:        3,
			PreBlockAllowed:        1,
			PreBlockBlocked:        2,
			PreBlockErrors:         0,
			PreBlockLatencyTotalMS: 90,
		},
		{
			BucketStart:            t1Dup,
			PreBlockChecked:        2,
			PreBlockAllowed:        1,
			PreBlockBlocked:        0,
			PreBlockErrors:         1,
			PreBlockLatencyTotalMS: 60,
		},
		{
			BucketStart: t2,
			// zero row should be skipped
		},
		{
			BucketStart:            t2,
			PreBlockChecked:        2,
			PreBlockAllowed:        1,
			PreBlockBlocked:        1,
			PreBlockErrors:         0,
			PreBlockLatencyTotalMS: 30,
		},
	})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepository_UpsertMetricBuckets_EmptyNoop(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := NewContentModerationRepository(db)
	require.NoError(t, repo.UpsertMetricBuckets(context.Background(), nil))
	require.NoError(t, repo.UpsertMetricBuckets(context.Background(), []service.ContentModerationMetricBucket{{BucketStart: time.Now()}}))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepository_AggregateMetricBuckets(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := NewContentModerationRepository(db)
	loc := time.FixedZone("UTC+8", 8*3600)
	from := time.Date(2026, 12, 19, 8, 15, 35, 0, loc) // 00:15:35Z -> truncates to 00:15:00Z
	to := time.Date(2026, 12, 19, 10, 20, 45, 0, loc)  // 02:20:45Z (not truncated)

	mock.ExpectQuery(regexp.QuoteMeta("WHERE bucket_start >= $1 AND bucket_start < $2")).
		WithArgs(
			time.Date(2026, 12, 19, 0, 15, 0, 0, time.UTC),
			time.Date(2026, 12, 19, 2, 20, 45, 0, time.UTC),
		).
		WillReturnRows(sqlmock.NewRows([]string{
			"pre_block_checked",
			"pre_block_allowed",
			"pre_block_blocked",
			"pre_block_errors",
			"pre_block_latency_total_ms",
		}).AddRow(int64(10), int64(6), int64(3), int64(1), int64(850)))

	totals, err := repo.AggregateMetricBuckets(context.Background(), from, to)
	require.NoError(t, err)
	require.Equal(t, &service.ContentModerationMetricTotals{
		PreBlockChecked:        10,
		PreBlockAllowed:        6,
		PreBlockBlocked:        3,
		PreBlockErrors:         1,
		PreBlockLatencyTotalMS: 850,
	}, totals)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepository_CleanupExpiredMetricBuckets(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := NewContentModerationRepository(db)
	cutoff := time.Date(2025, 12, 18, 8, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))

	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM content_moderation_metric_buckets") +
		`[\s\S]*` +
		regexp.QuoteMeta("WHERE bucket_start < $1")).
		WithArgs(cutoff.UTC()).
		WillReturnResult(sqlmock.NewResult(0, 42))

	deleted, err := repo.CleanupExpiredMetricBuckets(context.Background(), cutoff)
	require.NoError(t, err)
	require.Equal(t, int64(42), deleted)
	require.NoError(t, mock.ExpectationsWereMet())
}
