package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type videoTaskRepository struct {
	db *sql.DB
}

func NewVideoTaskRepository(_ *dbent.Client, sqlDB *sql.DB) service.VideoTaskRepository {
	return &videoTaskRepository{db: sqlDB}
}

const videoTaskColumns = `id, provider, COALESCE(task_key, ''), COALESCE(upstream_task_id, ''), local_id,
	user_id, api_key_id, COALESCE(group_id, 0), COALESCE(account_id, 0), COALESCE(subscription_id, 0),
	status, COALESCE(upstream_status, ''), model, billing_model, upstream_model, original_model,
	billing_mode, requested_resolution, requested_duration_seconds, duration_max_seconds,
	price_snapshot, request_snapshot, hold_amount, hold_state,
	COALESCE(observed_units, '{}'::jsonb), COALESCE(settled_cost, '{}'::jsonb),
	attempts, next_attempt_at, COALESCE(last_error, ''), COALESCE(release_reason, ''),
	created_at, upstream_created_at, terminal_at, settled_at`

func scanVideoTask(scanner interface{ Scan(...any) error }) (*service.VideoTask, error) {
	var (
		t           service.VideoTask
		priceRaw    []byte
		reqRaw      []byte
		observedRaw []byte
		costRaw     []byte
		upstreamAt  sql.NullTime
		terminalAt  sql.NullTime
		settledAt   sql.NullTime
	)
	err := scanner.Scan(
		&t.ID, &t.Provider, &t.TaskKey, &t.UpstreamTaskID, &t.LocalID,
		&t.UserID, &t.APIKeyID, &t.GroupID, &t.AccountID, &t.SubscriptionID,
		&t.Status, &t.UpstreamStatus, &t.Model, &t.BillingModel, &t.UpstreamModel, &t.OriginalModel,
		&t.BillingMode, &t.RequestedResolution, &t.RequestedDurationSeconds, &t.DurationMaxSeconds,
		&priceRaw, &reqRaw, &t.HoldAmount, &t.HoldState,
		&observedRaw, &costRaw,
		&t.Attempts, &t.NextAttemptAt, &t.LastError, &t.ReleaseReason,
		&t.CreatedAt, &upstreamAt, &terminalAt, &settledAt,
	)
	if err != nil {
		return nil, err
	}
	t.PriceSnapshot = decodeVideoTaskJSON(priceRaw)
	t.RequestSnapshot = decodeVideoTaskJSON(reqRaw)
	t.ObservedUnits = decodeVideoTaskJSON(observedRaw)
	t.SettledCost = decodeVideoTaskJSON(costRaw)
	if upstreamAt.Valid {
		v := upstreamAt.Time
		t.UpstreamCreatedAt = &v
	}
	if terminalAt.Valid {
		v := terminalAt.Time
		t.TerminalAt = &v
	}
	if settledAt.Valid {
		v := settledAt.Time
		t.SettledAt = &v
	}
	return &t, nil
}

func decodeVideoTaskJSON(raw []byte) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

func encodeVideoTaskJSON(m map[string]any) []byte {
	if len(m) == 0 {
		return []byte("{}")
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return []byte("{}")
	}
	return raw
}

func (r *videoTaskRepository) Create(ctx context.Context, t *service.VideoTask) error {
	if r == nil || r.db == nil {
		return errors.New("video task repository db is nil")
	}
	row := r.db.QueryRowContext(ctx, `
		INSERT INTO video_tasks (
			provider, task_key, upstream_task_id, local_id, user_id, api_key_id, group_id, account_id, subscription_id,
			status, upstream_status, model, billing_model, upstream_model, original_model,
			billing_mode, requested_resolution, requested_duration_seconds, duration_max_seconds,
			price_snapshot, request_snapshot, hold_amount, hold_state,
			next_attempt_at, created_at, upstream_created_at, updated_at
		) VALUES (
			$1, NULLIF($2::text, ''), NULLIF($3::text, ''), $4, $5, $6, NULLIF($7::bigint, 0), NULLIF($8::bigint, 0), NULLIF($9::bigint, 0),
			$10, NULLIF($11::text, ''), $12, $13, $14, $15,
			$16, $17, $18, $19,
			$20, $21, $22, $23,
			$24, $25, $26, NOW()
		)
		RETURNING id
	`,
		t.Provider, t.TaskKey, t.UpstreamTaskID, t.LocalID, t.UserID, t.APIKeyID, t.GroupID, t.AccountID, t.SubscriptionID,
		t.Status, t.UpstreamStatus, t.Model, t.BillingModel, t.UpstreamModel, t.OriginalModel,
		t.BillingMode, t.RequestedResolution, t.RequestedDurationSeconds, t.DurationMaxSeconds,
		encodeVideoTaskJSON(t.PriceSnapshot), encodeVideoTaskJSON(t.RequestSnapshot), t.HoldAmount, t.HoldState,
		t.NextAttemptAt, t.CreatedAt, t.UpstreamCreatedAt,
	).Scan(&t.ID)
	return row
}

func (r *videoTaskRepository) GetByProviderTaskKey(ctx context.Context, provider, taskKey string) (*service.VideoTask, error) {
	return r.getOne(ctx, `SELECT `+videoTaskColumns+` FROM video_tasks WHERE provider = $1 AND task_key = $2`, provider, taskKey)
}

func (r *videoTaskRepository) GetByID(ctx context.Context, id int64) (*service.VideoTask, error) {
	return r.getOne(ctx, `SELECT `+videoTaskColumns+` FROM video_tasks WHERE id = $1`, id)
}

func (r *videoTaskRepository) GetByLocalID(ctx context.Context, localID string) (*service.VideoTask, error) {
	return r.getOne(ctx, `SELECT `+videoTaskColumns+` FROM video_tasks WHERE local_id = $1`, localID)
}

func (r *videoTaskRepository) getOne(ctx context.Context, query string, args ...any) (*service.VideoTask, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("video task repository db is nil")
	}
	row := r.db.QueryRowContext(ctx, query, args...)
	t, err := scanVideoTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

// ClaimDueTasks 领取到期任务并把 next_attempt_at 推后 lease，多副本安全（FOR UPDATE SKIP LOCKED）。
func (r *videoTaskRepository) ClaimDueTasks(ctx context.Context, limit int, lease time.Duration) ([]*service.VideoTask, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("video task repository db is nil")
	}
	if limit <= 0 {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		UPDATE video_tasks t
		SET next_attempt_at = NOW() + make_interval(secs => $2),
		    updated_at = NOW()
		FROM (
			SELECT id
			FROM video_tasks
			WHERE status IN ('creating', 'pending', 'settling') AND next_attempt_at <= NOW()
			ORDER BY next_attempt_at, id
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		) due
		WHERE t.id = due.id
		RETURNING `+videoTaskColumnsPrefixed("t"),
		limit, lease.Seconds())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*service.VideoTask
	for rows.Next() {
		t, err := scanVideoTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func videoTaskColumnsPrefixed(alias string) string {
	cols := []string{
		"id", "provider", "COALESCE(task_key, '')", "COALESCE(upstream_task_id, '')", "local_id",
		"user_id", "api_key_id", "COALESCE(group_id, 0)", "COALESCE(account_id, 0)", "COALESCE(subscription_id, 0)",
		"status", "COALESCE(upstream_status, '')", "model", "billing_model", "upstream_model", "original_model",
		"billing_mode", "requested_resolution", "requested_duration_seconds", "duration_max_seconds",
		"price_snapshot", "request_snapshot", "hold_amount", "hold_state",
		"COALESCE(observed_units, '{}'::jsonb)", "COALESCE(settled_cost, '{}'::jsonb)",
		"attempts", "next_attempt_at", "COALESCE(last_error, '')", "COALESCE(release_reason, '')",
		"created_at", "upstream_created_at", "terminal_at", "settled_at",
	}
	out := ""
	for i, c := range cols {
		if i > 0 {
			out += ", "
		}
		if c == "id" || c == "provider" || c == "local_id" {
			out += alias + "." + c
		} else if len(c) > 3 && c[:3] == "COA" {
			// COALESCE(column, ...) -> COALESCE(alias.column, ...)
			rest := c[len("COALESCE("):]
			comma := 0
			for j := 0; j < len(rest); j++ {
				if rest[j] == ',' {
					comma = j
					break
				}
			}
			out += "COALESCE(" + alias + "." + rest[:comma] + rest[comma:]
		} else {
			out += alias + "." + c
		}
	}
	return out
}

// UpdateAfterCreate 写入上游返回的任务 ID 与已确认的创建信息（状态改为 pending）。
func (r *videoTaskRepository) UpdateAfterCreate(ctx context.Context, id int64, taskKey, upstreamTaskID string, nextAttempt time.Time) error {
	if r == nil || r.db == nil {
		return errors.New("video task repository db is nil")
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE video_tasks
		SET task_key = COALESCE(task_key, NULLIF($2::text, '')),
		    upstream_task_id = $3,
		    status = 'pending',
		    next_attempt_at = $4,
		    updated_at = NOW()
		WHERE id = $1
	`, id, taskKey, upstreamTaskID, nextAttempt)
	return err
}

// MarkCreatingFailed 创建阶段失败（明确失败或超时），释放冻结所需的终态。
func (r *videoTaskRepository) MarkCreatingFailed(ctx context.Context, id int64, status, reason, lastError string) error {
	if r == nil || r.db == nil {
		return errors.New("video task repository db is nil")
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE video_tasks
		SET status = $2, release_reason = $3, last_error = $4, terminal_at = NOW(), updated_at = NOW()
		WHERE id = $1
	`, id, status, reason, lastError)
	return err
}

// RecordObservation 记录一次查询结果并推进状态：终态成功转 settling 并固化计费单位，
// 失败终态转 failed/cancelled，暂态 / 未知按退避更新下次处理时间。
func (r *videoTaskRepository) RecordObservation(ctx context.Context, id int64, obs *service.VideoTaskObservation) error {
	if r == nil || r.db == nil {
		return errors.New("video task repository db is nil")
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE video_tasks
		SET status = $2::varchar,
		    upstream_status = NULLIF($3::text, ''),
		    observed_units = COALESCE($4::jsonb, observed_units),
		    release_reason = COALESCE(NULLIF($5::text, ''), release_reason),
		    last_error = NULLIF($6::text, ''),
		    attempts = $7,
		    next_attempt_at = $8,
		    terminal_at = CASE WHEN $2::varchar IN ('failed', 'cancelled', 'expired') THEN NOW() ELSE terminal_at END,
		    updated_at = NOW()
		WHERE id = $1
	`,
		id, obs.Status, obs.UpstreamStatus, nullableJSON(obs.ObservedUnits), obs.ReleaseReason, obs.LastError,
		obs.Attempts, obs.NextAttemptAt)
	return err
}

func nullableJSON(m map[string]any) any {
	if len(m) == 0 {
		return nil
	}
	return encodeVideoTaskJSON(m)
}

// SaveSettledCost 固化首次计算出的费用；重放时复用同一份结果，保证记账指纹稳定。
func (r *videoTaskRepository) SaveSettledCost(ctx context.Context, id int64, cost map[string]any) error {
	if r == nil || r.db == nil {
		return errors.New("video task repository db is nil")
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE video_tasks
		SET settled_cost = $2, updated_at = NOW()
		WHERE id = $1 AND settled_cost IS NULL
	`, id, encodeVideoTaskJSON(cost))
	return err
}

// MarkSettled 记账成功后的终态。
func (r *videoTaskRepository) MarkSettled(ctx context.Context, id int64) error {
	if r == nil || r.db == nil {
		return errors.New("video task repository db is nil")
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE video_tasks
		SET status = 'settled', settled_at = NOW(), terminal_at = COALESCE(terminal_at, NOW()),
		    hold_state = CASE WHEN hold_state = 'held' THEN 'released' ELSE hold_state END,
		    updated_at = NOW()
		WHERE id = $1
	`, id)
	return err
}

func (r *videoTaskRepository) UpdateHoldState(ctx context.Context, id int64, state string) error {
	if r == nil || r.db == nil {
		return errors.New("video task repository db is nil")
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE video_tasks SET hold_state = $2, updated_at = NOW() WHERE id = $1
	`, id, state)
	return err
}

// Reschedule 记账失败或暂时无法判定时的重试安排。
func (r *videoTaskRepository) Reschedule(ctx context.Context, id int64, attempts int, nextAttempt time.Time, lastError string) error {
	if r == nil || r.db == nil {
		return errors.New("video task repository db is nil")
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE video_tasks
		SET attempts = $2, next_attempt_at = $3, last_error = $4, updated_at = NOW()
		WHERE id = $1
	`, id, attempts, nextAttempt, lastError)
	return err
}

// MarkStatus 仅更新状态（用于客户端路径提示立即处理等场景）。
func (r *videoTaskRepository) MarkStatus(ctx context.Context, id int64, status string) error {
	if r == nil || r.db == nil {
		return errors.New("video task repository db is nil")
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE video_tasks SET status = $2, updated_at = NOW() WHERE id = $1
	`, id, status)
	return err
}

// TouchNextAttempt 让 worker 尽快处理该任务（客户端观测到终态时）。
func (r *videoTaskRepository) TouchNextAttempt(ctx context.Context, id int64) error {
	if r == nil || r.db == nil {
		return errors.New("video task repository db is nil")
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE video_tasks SET next_attempt_at = LEAST(next_attempt_at, NOW()), updated_at = NOW()
		WHERE id = $1 AND status IN ('pending', 'settling')
	`, id)
	return err
}

func (r *videoTaskRepository) SetCreatedAccount(ctx context.Context, id, accountID int64, upstreamModel string) error {
	if r == nil || r.db == nil {
		return errors.New("video task repository db is nil")
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE video_tasks SET account_id = NULLIF($2::bigint, 0), upstream_model = $3, updated_at = NOW() WHERE id = $1
	`, id, accountID, upstreamModel)
	return err
}

// ListPendingHoldReleases 返回已进入失败类终态但冻结仍未释放的任务（释放曾失败），供 worker 补释放。
func (r *videoTaskRepository) ListPendingHoldReleases(ctx context.Context, limit int) ([]*service.VideoTask, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("video task repository db is nil")
	}
	if limit <= 0 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+videoTaskColumns+` FROM video_tasks
		WHERE hold_state = 'held' AND status IN ('failed', 'cancelled', 'expired', 'create_failed')
		ORDER BY updated_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*service.VideoTask
	for rows.Next() {
		t, err := scanVideoTask(rows)
		if err != nil {
			return nil, fmt.Errorf("scan video task: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
