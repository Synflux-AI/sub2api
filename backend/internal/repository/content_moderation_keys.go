package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// 同一请求的异步审核与上游拒绝按首次命中计时，任一高危证据均有效。
// 旧记录没有处罚标识，逐行计次。整组按最早 ID 判断是否已被上次封禁消费。
func moderationKeyStats(ctx context.Context, db sqlExecutor, userID int64, keyID *int64, cfg *service.ContentModerationConfig) ([]service.ModerationKeyStat, error) {
	now := time.Now()
	rows, err := db.QueryContext(ctx, `
 WITH hits AS (
   SELECT api_key_id,created_at,highest_category,highest_score,category_scores,id,penalty_id,
          MAX(id) FILTER (WHERE auto_banned) OVER (PARTITION BY api_key_id) AS last_ban
   FROM content_moderation_logs
   WHERE user_id=$1 AND ($2::bigint IS NULL OR api_key_id=$2) AND flagged
     AND created_at >= LEAST($3::timestamptz,$4::timestamptz,$5::timestamptz)
     AND action NOT IN ('hash_block', 'session_block', 'image_safety', 'response_model_mismatch') AND mode NOT IN ('cyber_log_only','risk_control_log_only')
     AND (NOT $6::boolean OR action NOT IN ('cyber_policy', 'claude_safeguard', 'openai_safety') OR auto_banned)
 ), penalties AS (
   SELECT api_key_id,MIN(created_at) AS occurred_at,BOOL_OR(
       (highest_category IN ('sexual/minors','illicit/violent') AND highest_score >= 0.9)
       OR (category_scores->>'sexual/minors')::numeric >= 0.9
       OR (category_scores->>'illicit/violent')::numeric >= 0.9) AS severe
   FROM hits GROUP BY api_key_id,COALESCE(NULLIF(penalty_id,''),id::text)
   HAVING MIN(id) > COALESCE(MAX(last_ban),0)
 ), counts AS (
   SELECT api_key_id,COUNT(*) FILTER (WHERE occurred_at >= $3) AS total,
     COUNT(*) FILTER (WHERE occurred_at >= $4) AS burst,
     COUNT(*) FILTER (WHERE occurred_at >= $5 AND severe) AS severe
   FROM penalties GROUP BY api_key_id
 )
 SELECT k.id,k.name,COALESCE(c.total,0),COALESCE(c.burst,0),COALESCE(c.severe,0),
        k.moderation_ban_reason,k.moderation_banned_at
 FROM api_keys k LEFT JOIN counts c ON c.api_key_id=k.id
 WHERE k.user_id=$1 AND k.deleted_at IS NULL AND ($2 IS NULL OR k.id=$2)
 ORDER BY k.id`, userID, keyID, now.Add(-time.Duration(cfg.ViolationWindowHours)*time.Hour), now.Add(-time.Duration(cfg.BurstWindowMinutes)*time.Minute), now.Add(-24*time.Hour), cfg.CyberPolicyExcludeFromBanCount)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	stats := make([]service.ModerationKeyStat, 0)
	for rows.Next() {
		var k service.ModerationKeyStat
		if err := rows.Scan(&k.APIKeyID, &k.APIKeyName, &k.ViolationCount, &k.BurstCount, &k.SevereCount, &k.BanReason, &k.BannedAt); err != nil {
			return nil, err
		}
		stats = append(stats, k)
	}
	return stats, rows.Err()
}

func (r *contentModerationRepository) ModerationKeyStats(ctx context.Context, userID int64, cfg *service.ContentModerationConfig) ([]service.ModerationKeyStat, error) {
	return moderationKeyStats(ctx, r.db, userID, nil, cfg)
}

// 按用户串行化同一用户的并发命中，确保跨 Key 升级判定能看到前一次提交。
func (r *contentModerationRepository) RecordKeyViolation(ctx context.Context, cfg *service.ContentModerationConfig, log *service.ContentModerationLog, adminFallback bool) (string, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	var role, status string
	if err := tx.QueryRowContext(ctx, "SELECT role,status FROM users WHERE id=$1 AND deleted_at IS NULL FOR UPDATE", *log.UserID).Scan(&role, &status); err != nil {
		return "", err
	}
	event := *log
	if err := insertModerationLog(ctx, tx, &event); err != nil {
		return "", err
	}
	stats, err := moderationKeyStats(ctx, tx, *log.UserID, log.APIKeyID, cfg)
	if err != nil {
		return "", err
	}
	var key, reason string
	if len(stats) > 0 {
		event.ViolationCount = stats[0].ViolationCount
		event.Trigger = stats[0].TriggerFor(cfg)
		reason = stats[0].BanReasonFor(cfg)
		if adminFallback {
			event.Trigger = log.Trigger
			reason = "cumulative"
			event.ViolationCount = log.ViolationCount
		}
	}
	if reason != "" {
		err = tx.QueryRowContext(ctx, `UPDATE api_keys SET status='inactive',moderation_ban_reason=$3,
 moderation_banned_at=clock_timestamp(),updated_at=clock_timestamp()
 WHERE id=$1 AND user_id=$2 AND deleted_at IS NULL AND status='active' RETURNING key`, *log.APIKeyID, *log.UserID, reason).Scan(&key)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}
	if key != "" {
		event.AutoBanned = true
		event.AutoBannedScope = "api_key"
		if cfg.MultiKeyEscalationThreshold > 0 && role != service.RoleAdmin && !adminFallback {
			var distinctOthers int
			err = tx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT api_key_id) FROM content_moderation_logs
 WHERE user_id=$1 AND auto_banned_scope='api_key' AND api_key_id<>$2 AND created_at >= $3
 AND id > COALESCE((SELECT MAX(id) FROM content_moderation_logs WHERE user_id=$1 AND auto_banned_scope='user'),0)`, *log.UserID, *log.APIKeyID, time.Now().Add(-time.Duration(cfg.ViolationWindowHours)*time.Hour)).Scan(&distinctOthers)
			if err != nil {
				return "", err
			}
			if status != service.StatusDisabled && distinctOthers+1 >= cfg.MultiKeyEscalationThreshold {
				if _, err := tx.ExecContext(ctx, "UPDATE users SET status=$2, updated_at=NOW() WHERE id=$1", *log.UserID, service.StatusDisabled); err != nil {
					return "", err
				}
				if err := revokeMCPGrants(ctx, tx, *log.UserID, false, time.Now().UTC()); err != nil {
					return "", err
				}
				event.AutoBannedScope = "user"
				event.Trigger = service.ModerationTrigger{Rule: "multi_key", Count: distinctOthers + 1, Threshold: cfg.MultiKeyEscalationThreshold, Window: time.Duration(cfg.ViolationWindowHours) * time.Hour}
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE content_moderation_logs SET violation_count=$2,auto_banned=$3,auto_banned_scope=$4 WHERE id=$1`, event.ID, event.ViolationCount, event.AutoBanned, event.AutoBannedScope); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	*log = event
	return key, nil
}

func (r *contentModerationRepository) UnbanModeratedKey(ctx context.Context, id int64) (string, error) {
	var key string
	err := r.db.QueryRowContext(ctx, `UPDATE api_keys SET status='active',moderation_banned_at=NULL,
 moderation_ban_reason='',updated_at=NOW() WHERE id=$1 AND deleted_at IS NULL
 AND status='inactive' AND moderation_banned_at IS NOT NULL RETURNING key`, id).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", service.ErrAPIKeyNotFound
	}
	return key, err
}

func (r *contentModerationRepository) ModerationMailStatus(ctx context.Context, userID int64, keyID *int64) (service.ModerationMailStatus, error) {
	var status service.ModerationMailStatus
	err := r.db.QueryRowContext(ctx, `SELECT CASE WHEN length(k.key)>8 THEN 'sk-•••'||right(k.key,4) ELSE '' END,
 u.role='admin', u.status<>'active', COALESCE(k.status='active',false)
 FROM users u LEFT JOIN api_keys k ON k.user_id=u.id AND k.id=$1 AND k.deleted_at IS NULL
 WHERE u.id=$2 AND u.deleted_at IS NULL`, keyID, userID).Scan(&status.Mask, &status.Admin, &status.AccountDisabled, &status.KeyActive)
	return status, err
}
