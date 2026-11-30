package repository

import (
	"context"
	"database/sql"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type accountTestLogRepository struct {
	db *sql.DB
}

func NewAccountTestLogRepository(db *sql.DB) service.AccountTestLogRepository {
	return &accountTestLogRepository{db: db}
}

// Create 只写不改：created_at 取数据库的 NOW()（写入时刻），Analytics 按它追增量同步。
func (r *accountTestLogRepository) Create(ctx context.Context, e *service.AccountTestLog) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO account_test_logs (started_at, source, account_id, account_name, platform, model, mode, operator_id, operator_email,
			status, latency_ms, response_text, error_message, prompt, recovered)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
	`, e.StartedAt, e.Source, e.AccountID, e.AccountName, e.Platform, e.Model, e.Mode, e.OperatorID, e.OperatorEmail,
		e.Status, e.LatencyMs, e.ResponseText, e.ErrorMessage, e.Prompt, e.Recovered)
	return err
}
