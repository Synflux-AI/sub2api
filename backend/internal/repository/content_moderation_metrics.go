package repository

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

const contentModerationMetricUpsertBatchSize = 500

func (r *contentModerationRepository) UpsertMetricBuckets(
	ctx context.Context,
	buckets []service.ContentModerationMetricBucket,
) error {
	if r == nil || r.db == nil || len(buckets) == 0 {
		return nil
	}

	merged := make(map[time.Time]service.ContentModerationMetricBucket, len(buckets))
	for _, b := range buckets {
		if b.PreBlockChecked == 0 &&
			b.PreBlockAllowed == 0 &&
			b.PreBlockBlocked == 0 &&
			b.PreBlockErrors == 0 &&
			b.PreBlockLatencyTotalMS == 0 &&
			b.AuditAPICalls == 0 &&
			b.AuditCacheHits == 0 &&
			b.AuditInputTokens == 0 &&
			b.AuditOutputTokens == 0 &&
			b.AuditCostNanoUSD == 0 {
			continue
		}
		key := b.BucketStart.UTC().Truncate(time.Minute)
		cur, exists := merged[key]
		if !exists {
			cur.BucketStart = key
		}
		cur.PreBlockChecked += b.PreBlockChecked
		cur.PreBlockAllowed += b.PreBlockAllowed
		cur.PreBlockBlocked += b.PreBlockBlocked
		cur.PreBlockErrors += b.PreBlockErrors
		cur.PreBlockLatencyTotalMS += b.PreBlockLatencyTotalMS
		cur.AuditAPICalls += b.AuditAPICalls
		cur.AuditCacheHits += b.AuditCacheHits
		cur.AuditInputTokens += b.AuditInputTokens
		cur.AuditOutputTokens += b.AuditOutputTokens
		cur.AuditCostNanoUSD += b.AuditCostNanoUSD
		merged[key] = cur
	}
	if len(merged) == 0 {
		return nil
	}

	normalized := make([]service.ContentModerationMetricBucket, 0, len(merged))
	for _, b := range merged {
		normalized = append(normalized, b)
	}
	sort.Slice(normalized, func(i, j int) bool {
		return normalized[i].BucketStart.Before(normalized[j].BucketStart)
	})

	for start := 0; start < len(normalized); start += contentModerationMetricUpsertBatchSize {
		end := start + contentModerationMetricUpsertBatchSize
		if end > len(normalized) {
			end = len(normalized)
		}
		chunk := normalized[start:end]

		var sb strings.Builder
		_, _ = sb.WriteString(`INSERT INTO content_moderation_metric_buckets (
    bucket_start,
    pre_block_checked,
    pre_block_allowed,
    pre_block_blocked,
    pre_block_errors,
    pre_block_latency_total_ms,
    audit_api_calls,
    audit_cache_hits,
    audit_input_tokens,
    audit_output_tokens,
    audit_cost_nano_usd,
    updated_at
) VALUES `)
		args := make([]any, 0, len(chunk)*11)
		for i, b := range chunk {
			if i > 0 {
				_, _ = sb.WriteString(", ")
			}
			base := i*11 + 1
			fmt.Fprintf(
				&sb,
				"($%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, NOW())",
				base, base+1, base+2, base+3, base+4, base+5, base+6, base+7, base+8, base+9, base+10,
			)
			args = append(
				args,
				b.BucketStart,
				b.PreBlockChecked,
				b.PreBlockAllowed,
				b.PreBlockBlocked,
				b.PreBlockErrors,
				b.PreBlockLatencyTotalMS,
				b.AuditAPICalls,
				b.AuditCacheHits,
				b.AuditInputTokens,
				b.AuditOutputTokens,
				b.AuditCostNanoUSD,
			)
		}
		_, _ = sb.WriteString(`
ON CONFLICT (bucket_start) DO UPDATE SET
    pre_block_checked = content_moderation_metric_buckets.pre_block_checked + EXCLUDED.pre_block_checked,
    pre_block_allowed = content_moderation_metric_buckets.pre_block_allowed + EXCLUDED.pre_block_allowed,
    pre_block_blocked = content_moderation_metric_buckets.pre_block_blocked + EXCLUDED.pre_block_blocked,
    pre_block_errors = content_moderation_metric_buckets.pre_block_errors + EXCLUDED.pre_block_errors,
    pre_block_latency_total_ms = content_moderation_metric_buckets.pre_block_latency_total_ms + EXCLUDED.pre_block_latency_total_ms,
    audit_api_calls = content_moderation_metric_buckets.audit_api_calls + EXCLUDED.audit_api_calls,
    audit_cache_hits = content_moderation_metric_buckets.audit_cache_hits + EXCLUDED.audit_cache_hits,
    audit_input_tokens = content_moderation_metric_buckets.audit_input_tokens + EXCLUDED.audit_input_tokens,
    audit_output_tokens = content_moderation_metric_buckets.audit_output_tokens + EXCLUDED.audit_output_tokens,
    audit_cost_nano_usd = content_moderation_metric_buckets.audit_cost_nano_usd + EXCLUDED.audit_cost_nano_usd,
    updated_at = NOW()`)

		if _, err := r.db.ExecContext(ctx, sb.String(), args...); err != nil {
			return fmt.Errorf("upsert content moderation metric buckets: %w", err)
		}
	}
	return nil
}

func (r *contentModerationRepository) AggregateMetricBuckets(
	ctx context.Context,
	from time.Time,
	to time.Time,
) (*service.ContentModerationMetricTotals, error) {
	totals := &service.ContentModerationMetricTotals{}
	if r == nil || r.db == nil {
		return totals, nil
	}
	fromStart := from.UTC().Truncate(time.Minute)
	toUTC := to.UTC()
	if !fromStart.Before(toUTC) {
		return totals, nil
	}

	err := r.db.QueryRowContext(ctx, `
SELECT
    COALESCE(SUM(pre_block_checked), 0),
    COALESCE(SUM(pre_block_allowed), 0),
    COALESCE(SUM(pre_block_blocked), 0),
    COALESCE(SUM(pre_block_errors), 0),
    COALESCE(SUM(pre_block_latency_total_ms), 0),
    COALESCE(SUM(audit_api_calls), 0),
    COALESCE(SUM(audit_cache_hits), 0),
    COALESCE(SUM(audit_input_tokens), 0),
    COALESCE(SUM(audit_output_tokens), 0),
    COALESCE(SUM(audit_cost_nano_usd), 0)
FROM content_moderation_metric_buckets
WHERE bucket_start >= $1 AND bucket_start < $2
`, fromStart, toUTC).Scan(
		&totals.PreBlockChecked,
		&totals.PreBlockAllowed,
		&totals.PreBlockBlocked,
		&totals.PreBlockErrors,
		&totals.PreBlockLatencyTotalMS,
		&totals.AuditAPICalls,
		&totals.AuditCacheHits,
		&totals.AuditInputTokens,
		&totals.AuditOutputTokens,
		&totals.AuditCostNanoUSD,
	)
	if err != nil {
		return nil, fmt.Errorf("aggregate content moderation metric buckets: %w", err)
	}
	return totals, nil
}

func (r *contentModerationRepository) CleanupExpiredMetricBuckets(
	ctx context.Context,
	before time.Time,
) (int64, error) {
	if r == nil || r.db == nil {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
DELETE FROM content_moderation_metric_buckets
WHERE bucket_start < $1
`, before.UTC())
	if err != nil {
		return 0, fmt.Errorf("delete expired content moderation metric buckets: %w", err)
	}
	deleted, _ := res.RowsAffected()
	return deleted, nil
}
