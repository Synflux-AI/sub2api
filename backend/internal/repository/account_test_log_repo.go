package repository

import (
	"context"
	"database/sql"
	"encoding/json"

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
	failedRules, err := pelicanFailedRulesJSON(e.PelicanFailedRules)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `
		INSERT INTO account_test_logs (started_at, source, account_id, account_name, platform, model, mode, operator_id, operator_email,
			status, latency_ms, response_text, error_message, prompt, recovered, pelican_verdict, pelican_failed_rules,
			pelican_svg_bytes, pelican_curve_commands, pelican_primitive_count, pelican_group_count)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17,
			$18, $19, $20, $21)
	`, e.StartedAt, e.Source, e.AccountID, e.AccountName, e.Platform, e.Model, e.Mode, e.OperatorID, e.OperatorEmail,
		e.Status, e.LatencyMs, e.ResponseText, e.ErrorMessage, e.Prompt, e.Recovered, nullableString(e.PelicanVerdict), failedRules,
		e.SVGBytes, e.CurveCommands, e.PrimitiveCount, e.GroupCount)
	return err
}

// pelicanFailedRulesJSON returns untyped nil (SQL NULL) when rules is empty.
// Returning a typed []byte(nil) causes database/sql and lib/pq to send an empty
// string "" instead of NULL, which Postgres rejects for JSONB columns.
func pelicanFailedRulesJSON(rules []string) (any, error) {
	if len(rules) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(rules)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
