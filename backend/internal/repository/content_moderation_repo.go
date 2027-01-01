package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type contentModerationRepository struct {
	db *sql.DB
}

func NewContentModerationRepository(db *sql.DB) service.ContentModerationRepository {
	return &contentModerationRepository{db: db}
}

func (r *contentModerationRepository) CreateLog(ctx context.Context, log *service.ContentModerationLog) error {
	return insertModerationLog(ctx, r.db, log)
}

func insertModerationLog(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, log *service.ContentModerationLog) error {
	if log == nil {
		return nil
	}
	categoryScores, err := json.Marshal(log.CategoryScores)
	if err != nil {
		return fmt.Errorf("marshal moderation category scores: %w", err)
	}
	thresholdSnapshot, err := json.Marshal(log.ThresholdSnapshot)
	if err != nil {
		return fmt.Errorf("marshal moderation thresholds: %w", err)
	}
	var engineMeta any
	if log.EngineMeta != nil {
		raw, err := json.Marshal(log.EngineMeta)
		if err != nil {
			return fmt.Errorf("marshal moderation engine metadata: %w", err)
		}
		engineMeta = string(raw)
	}
	var userID any
	if log.UserID != nil {
		userID = *log.UserID
	}
	var apiKeyID any
	if log.APIKeyID != nil {
		apiKeyID = *log.APIKeyID
	}
	var groupID any
	if log.GroupID != nil {
		groupID = *log.GroupID
	}
	var latency any
	if log.UpstreamLatencyMS != nil {
		latency = *log.UpstreamLatencyMS
	}
	var checkAccountID, checkSentModel, checkResponseModel, checkStage, checkBytes any
	checkAlert := false
	if rc := log.ResponseModelCheck; rc != nil {
		if rc.AccountID > 0 {
			checkAccountID = rc.AccountID
		}
		checkSentModel = rc.SentModel
		checkResponseModel = rc.ResponseModel
		checkStage = rc.Stage
		checkBytes = rc.BytesWritten
		checkAlert = rc.Alert
	}
	err = db.QueryRowContext(ctx, `
INSERT INTO content_moderation_logs (
    request_id, user_id, user_email, api_key_id, api_key_name, group_id, group_name,
    endpoint, provider, model, mode, action, flagged, highest_category, highest_score,
    category_scores, threshold_snapshot, input_excerpt, upstream_latency_ms, error,
    violation_count, auto_banned, email_sent, queue_delay_ms, matched_keyword, engine_meta, auto_banned_scope, penalty_id, trace_id, session_key,
    upstream_account_id, upstream_sent_model, upstream_response_model, check_stage, bytes_written, alert
) VALUES (
    $1, $2, $3, $4, $5, $6, $7,
    $8, $9, $10, $11, $12, $13, $14, $15,
    $16::jsonb, $17::jsonb, $18, $19, $20,
    $21, $22, $23, $24, $25, $26::jsonb, $27, $28, NULLIF($29, ''), NULLIF($30, ''),
    $31, $32, $33, $34, $35, $36
) RETURNING id, created_at`,
		log.RequestID, userID, log.UserEmail, apiKeyID, log.APIKeyName, groupID, log.GroupName,
		log.Endpoint, log.Provider, log.Model, log.Mode, log.Action, log.Flagged, log.HighestCategory, log.HighestScore,
		string(categoryScores), string(thresholdSnapshot), log.InputExcerpt, latency, log.Error,
		log.ViolationCount, log.AutoBanned, log.EmailSent, nullableIntPtr(log.QueueDelayMS), log.MatchedKeyword, engineMeta, log.AutoBannedScope, log.PenaltyID, log.TraceID, log.SessionKey,
		checkAccountID, checkSentModel, checkResponseModel, checkStage, checkBytes, checkAlert,
	).Scan(&log.ID, &log.CreatedAt)
	if err != nil {
		return fmt.Errorf("insert content moderation log: %w", err)
	}
	return nil
}

func (r *contentModerationRepository) ListLogs(ctx context.Context, filter service.ContentModerationLogFilter) ([]service.ContentModerationLog, *pagination.PaginationResult, error) {
	where, args := buildContentModerationLogWhere(filter)
	whereSQL := "WHERE " + strings.Join(where, " AND ")

	var total int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM content_moderation_logs l "+whereSQL, args...).Scan(&total); err != nil {
		return nil, nil, fmt.Errorf("count content moderation logs: %w", err)
	}

	params := filter.Pagination
	if params.Page <= 0 {
		params.Page = 1
	}
	if params.PageSize <= 0 {
		params.PageSize = 20
	}
	if params.PageSize > 100 {
		params.PageSize = 100
	}
	queryArgs := append([]any{}, args...)
	queryArgs = append(queryArgs, params.Limit(), params.Offset())
	rows, err := r.db.QueryContext(ctx, `
SELECT
    l.id, l.request_id, l.user_id, l.user_email, l.api_key_id, l.api_key_name, l.group_id, l.group_name,
    l.endpoint, l.provider, l.model, l.mode, l.action, l.flagged, l.highest_category, l.highest_score,
    l.category_scores, l.threshold_snapshot, l.input_excerpt, l.upstream_latency_ms, l.error,
    l.violation_count, l.auto_banned, l.email_sent, COALESCE(u.status, ''), l.queue_delay_ms, l.matched_keyword, l.created_at, l.engine_meta, CASE WHEN l.auto_banned AND l.auto_banned_scope='' THEN 'user' ELSE l.auto_banned_scope END, COALESCE(l.trace_id, ''), COALESCE(l.session_key, ''),
    l.upstream_account_id, COALESCE(a.name, ''), COALESCE(l.upstream_sent_model, ''), COALESCE(l.upstream_response_model, ''), COALESCE(l.check_stage, ''), l.bytes_written, l.alert
FROM content_moderation_logs l
LEFT JOIN users u ON u.id = l.user_id
LEFT JOIN accounts a ON a.id = l.upstream_account_id `+whereSQL+`
ORDER BY l.created_at DESC, l.id DESC
LIMIT $`+fmt.Sprint(len(queryArgs)-1)+` OFFSET $`+fmt.Sprint(len(queryArgs)),
		queryArgs...,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("list content moderation logs: %w", err)
	}
	defer func() { _ = rows.Close() }()

	items := make([]service.ContentModerationLog, 0)
	for rows.Next() {
		var item service.ContentModerationLog
		var userID, apiKeyID, groupID, latency, queueDelay sql.NullInt64
		var scoresRaw, thresholdsRaw, engineRaw []byte
		var checkAccountID, checkBytes sql.NullInt64
		var checkAccountName, checkSentModel, checkResponseModel, checkStage string
		var checkAlert bool
		if err := rows.Scan(
			&item.ID,
			&item.RequestID,
			&userID,
			&item.UserEmail,
			&apiKeyID,
			&item.APIKeyName,
			&groupID,
			&item.GroupName,
			&item.Endpoint,
			&item.Provider,
			&item.Model,
			&item.Mode,
			&item.Action,
			&item.Flagged,
			&item.HighestCategory,
			&item.HighestScore,
			&scoresRaw,
			&thresholdsRaw,
			&item.InputExcerpt,
			&latency,
			&item.Error,
			&item.ViolationCount,
			&item.AutoBanned,
			&item.EmailSent,
			&item.UserStatus,
			&queueDelay,
			&item.MatchedKeyword,
			&item.CreatedAt,
			&engineRaw, &item.AutoBannedScope, &item.TraceID, &item.SessionKey,
			&checkAccountID, &checkAccountName, &checkSentModel, &checkResponseModel, &checkStage, &checkBytes, &checkAlert,
		); err != nil {
			return nil, nil, fmt.Errorf("scan content moderation log: %w", err)
		}
		if userID.Valid {
			v := userID.Int64
			item.UserID = &v
		}
		if apiKeyID.Valid {
			v := apiKeyID.Int64
			item.APIKeyID = &v
		}
		if groupID.Valid {
			v := groupID.Int64
			item.GroupID = &v
		}
		if latency.Valid {
			v := int(latency.Int64)
			item.UpstreamLatencyMS = &v
		}
		if queueDelay.Valid {
			v := int(queueDelay.Int64)
			item.QueueDelayMS = &v
		}
		item.CategoryScores = map[string]float64{}
		_ = json.Unmarshal(scoresRaw, &item.CategoryScores)
		item.ThresholdSnapshot = map[string]float64{}
		_ = json.Unmarshal(thresholdsRaw, &item.ThresholdSnapshot)
		if len(engineRaw) > 0 {
			if err := json.Unmarshal(engineRaw, &item.EngineMeta); err != nil {
				return nil, nil, fmt.Errorf("decode moderation engine metadata: %w", err)
			}
		}
		if item.Action == service.ContentModerationActionResponseModelMismatch || checkStage != "" {
			item.ResponseModelCheck = &service.ContentModerationResponseModelCheck{
				AccountID:     checkAccountID.Int64,
				AccountName:   checkAccountName,
				SentModel:     checkSentModel,
				ResponseModel: checkResponseModel,
				Stage:         checkStage,
				BytesWritten:  checkBytes.Int64,
				Alert:         checkAlert,
			}
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate content moderation logs: %w", err)
	}
	return items, paginationResultFromTotal(total, params), nil
}

func (r *contentModerationRepository) CountFlaggedByUserSince(ctx context.Context, userID int64, since time.Time, excludeCyberPolicy bool, currentPenaltyID string) (int, bool, error) {
	if userID <= 0 {
		return 0, false, nil
	}
	// SQL 中的上游拒绝 action / highest_category 字面量须与 service.ContentModeration* 保持一致。
	// 'cyber_log_only' / 'risk_control_log_only' 为白名单或仅留证模式；这些事件（含历史已落库的
	// openai_safety:invalid_prompt）保留证据但绝不转化为封号处罚。
	var count int
	var seen bool
	// 先按请求归组，再比较窗口和封号边界。延迟落库的观察结果沿用首次命中的时间。
	err := r.db.QueryRowContext(ctx, `
WITH last_auto_ban AS (
    SELECT MAX(created_at) AS at
    FROM content_moderation_logs
    WHERE user_id = $1 AND auto_banned = TRUE AND auto_banned_scope <> 'api_key'
), penalties AS (
    SELECT penalty_id, MIN(created_at) AS first_hit
    FROM content_moderation_logs
    WHERE user_id = $1
      AND flagged = TRUE
      AND action NOT IN ('hash_block', 'session_block', 'image_safety', 'response_model_mismatch')
      AND highest_category <> 'openai_safety:invalid_prompt'
      AND mode <> 'cyber_log_only'
      AND mode <> 'risk_control_log_only'
      AND ($3::bool IS FALSE OR action NOT IN ('cyber_policy', 'claude_safeguard', 'openai_safety'))
    GROUP BY penalty_id, CASE WHEN penalty_id = '' THEN id END
)
SELECT COUNT(*) FILTER (WHERE first_hit >= $2 AND first_hit > COALESCE((SELECT at FROM last_auto_ban), '-infinity'::timestamptz)),
       COUNT(*) FILTER (WHERE $4 <> '' AND penalty_id = $4) > 0
FROM penalties
`, userID, since, excludeCyberPolicy, currentPenaltyID).Scan(&count, &seen)
	if err != nil {
		return 0, false, fmt.Errorf("count user content moderation flagged logs: %w", err)
	}
	return count, seen, nil
}

func (r *contentModerationRepository) UpdateLogEmailSent(ctx context.Context, id int64, sent bool) error {
	_, err := r.db.ExecContext(ctx, `UPDATE content_moderation_logs SET email_sent = $1 WHERE id = $2`, sent, id)
	if err != nil {
		return fmt.Errorf("update content moderation log email_sent: %w", err)
	}
	return nil
}

func (r *contentModerationRepository) CleanupExpiredLogs(ctx context.Context, hitBefore time.Time, nonHitBefore time.Time) (*service.ContentModerationCleanupResult, error) {
	result := &service.ContentModerationCleanupResult{FinishedAt: time.Now()}
	if r == nil || r.db == nil {
		return result, nil
	}
	hitExec, err := r.db.ExecContext(ctx, `
DELETE FROM content_moderation_logs
WHERE flagged = TRUE AND created_at < $1
`, hitBefore)
	if err != nil {
		return nil, fmt.Errorf("delete expired hit content moderation logs: %w", err)
	}
	result.DeletedHit, _ = hitExec.RowsAffected()

	nonHitExec, err := r.db.ExecContext(ctx, `
DELETE FROM content_moderation_logs
WHERE flagged = FALSE AND created_at < $1
`, nonHitBefore)
	if err != nil {
		return nil, fmt.Errorf("delete expired non-hit content moderation logs: %w", err)
	}
	result.DeletedNonHit, _ = nonHitExec.RowsAffected()

	result.FinishedAt = time.Now()
	return result, nil
}

func nullableIntPtr(value *int) any {
	if value == nil {
		return nil
	}
	return *value
}

func buildContentModerationLogWhere(filter service.ContentModerationLogFilter) ([]string, []any) {
	where := []string{"l.id IS NOT NULL"}
	args := make([]any, 0)
	add := func(expr string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf(expr, len(args)))
	}
	if filter.UserID != nil {
		add("l.user_id = $%d", *filter.UserID)
	}
	if filter.APIKeyID != nil {
		add("l.api_key_id = $%d", *filter.APIKeyID)
	}
	if filter.TraceID != "" {
		add("l.trace_id = $%d", filter.TraceID)
	}
	if sessionKey := strings.TrimSpace(filter.SessionKey); sessionKey != "" {
		add("l.session_key = $%d", sessionKey)
	}
	switch strings.ToLower(strings.TrimSpace(filter.Result)) {
	case "hit", "flagged":
		where = append(where, "l.flagged = TRUE")
	case "blocked", "block":
		where = append(where, "l.action IN ('block', 'keyword_block', 'hash_block', 'session_block', 'upstream_block', 'cyber_policy', 'image_safety')")
	case "pass", "allow":
		where = append(where, "l.flagged = FALSE AND l.error = ''")
	case "response_model_mismatch":
		// 后置校验命中独立成类：不属于内容拦截，也不是审核引擎错误。
		where = append(where, "l.action = 'response_model_mismatch'")
	case "error":
		// Post-upstream safety/cyber/safeguard hits keep the upstream rejection in
		// error; they are flagged hits, not moderation engine failures. Literals
		// must match the service.ContentModerationAction* constants.
		where = append(where, "l.error <> '' AND l.action NOT IN ('image_safety', 'openai_safety', 'upstream_block', 'cyber_policy', 'claude_safeguard')")
	}
	if filter.GroupID != nil {
		add("l.group_id = $%d", *filter.GroupID)
	}
	if endpoint := strings.TrimSpace(filter.Endpoint); endpoint != "" {
		add("l.endpoint = $%d", endpoint)
	}
	if search := strings.TrimSpace(filter.Search); search != "" {
		like := "%" + search + "%"
		args = append(args, like, like, like, like, like, like, like)
		idx := len(args) - 6
		where = append(where, fmt.Sprintf("(l.request_id ILIKE $%d OR l.user_email ILIKE $%d OR l.api_key_name ILIKE $%d OR l.model ILIKE $%d OR l.input_excerpt ILIKE $%d OR l.upstream_sent_model ILIKE $%d OR l.upstream_response_model ILIKE $%d)", idx, idx+1, idx+2, idx+3, idx+4, idx+5, idx+6))
	}
	if filter.From != nil && !filter.From.IsZero() {
		add("l.created_at >= $%d", *filter.From)
	}
	if filter.To != nil && !filter.To.IsZero() {
		add("l.created_at <= $%d", *filter.To)
	}
	return where, args
}
