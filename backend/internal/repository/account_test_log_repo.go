package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type accountTestLogRepository struct {
	db *sql.DB
}

func NewAccountTestLogRepository(db *sql.DB) service.AccountTestLogRepository {
	return &accountTestLogRepository{db: db}
}

func (r *accountTestLogRepository) Create(ctx context.Context, e *service.AccountTestLog) (int64, error) {
	createdAt := e.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	var id int64
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO account_test_logs (created_at, source, account_id, account_name, platform, model, mode, operator_id, operator_email,
			status, latency_ms, response_text, error_message, prompt)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		RETURNING id
	`, createdAt, e.Source, e.AccountID, e.AccountName, e.Platform, e.Model, e.Mode, e.OperatorID, e.OperatorEmail,
		e.Status, e.LatencyMs, e.ResponseText, e.ErrorMessage, e.Prompt).Scan(&id)
	return id, err
}

func (r *accountTestLogRepository) MarkRecovered(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE account_test_logs SET recovered = true WHERE id = $1`, id)
	return err
}

func (r *accountTestLogRepository) List(ctx context.Context, f service.AccountTestLogFilter) ([]service.AccountTestLog, int64, error) {
	var conds []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, fmt.Sprintf(cond, len(args)))
	}
	if f.StartTime != nil {
		add("created_at >= $%d", *f.StartTime)
	}
	if f.EndTime != nil {
		add("created_at < $%d", *f.EndTime)
	}
	if f.AccountID > 0 {
		add("account_id = $%d", f.AccountID)
	}
	if s := strings.TrimSpace(f.AccountName); s != "" {
		add("account_name ILIKE $%d", "%"+escapeLikePattern(s)+"%")
	}
	if s := strings.TrimSpace(f.Model); s != "" {
		add("model ILIKE $%d", "%"+escapeLikePattern(s)+"%")
	}
	if f.Status != "" {
		add("status = $%d", f.Status)
	}
	if f.Source != "" {
		add("source = $%d", f.Source)
	}
	if s := strings.TrimSpace(f.Operator); s != "" {
		add("operator_email ILIKE $%d", "%"+escapeLikePattern(s)+"%")
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}

	var total int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM account_test_logs "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	page, size := f.Page, f.PageSize
	if page < 1 {
		page = 1
	}
	if size < 1 || size > 100 {
		size = 20
	}
	args = append(args, size, (page-1)*size)
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT id, created_at, source, account_id, account_name, platform, model, mode, operator_id, operator_email,
			status, latency_ms, response_text, error_message, prompt, recovered
		FROM account_test_logs %s
		ORDER BY created_at DESC, id DESC
		LIMIT $%d OFFSET $%d
	`, where, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	items := []service.AccountTestLog{}
	for rows.Next() {
		var e service.AccountTestLog
		var operatorID sql.NullInt64
		if err := rows.Scan(&e.ID, &e.CreatedAt, &e.Source, &e.AccountID, &e.AccountName, &e.Platform, &e.Model, &e.Mode,
			&operatorID, &e.OperatorEmail, &e.Status, &e.LatencyMs, &e.ResponseText, &e.ErrorMessage, &e.Prompt, &e.Recovered); err != nil {
			return nil, 0, err
		}
		if operatorID.Valid {
			id := operatorID.Int64
			e.OperatorID = &id
		}
		items = append(items, e)
	}
	return items, total, rows.Err()
}
