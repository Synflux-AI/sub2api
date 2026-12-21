package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.ContentModerationRuleVersionRepository = (*contentModerationRepository)(nil)

func (r *contentModerationRepository) ListRuleVersions(ctx context.Context, engine string) ([]service.ContentModerationRuleVersion, error) {
	if r == nil || r.db == nil {
		return []service.ContentModerationRuleVersion{}, nil
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT id, engine, version_code, common_prefix, rules, enabled_categories, note, created_by, is_active, created_at
FROM content_moderation_rule_versions
WHERE engine = $1
ORDER BY created_at DESC, id DESC`, engine)
	if err != nil {
		return nil, fmt.Errorf("list content moderation rule versions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	items := make([]service.ContentModerationRuleVersion, 0)
	for rows.Next() {
		item, scanErr := scanContentModerationRuleVersion(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		items = append(items, *item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate content moderation rule versions: %w", err)
	}
	return items, nil
}

func (r *contentModerationRepository) GetActiveRuleVersion(ctx context.Context, engine string) (*service.ContentModerationRuleVersion, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	row := r.db.QueryRowContext(ctx, `
SELECT id, engine, version_code, common_prefix, rules, enabled_categories, note, created_by, is_active, created_at
FROM content_moderation_rule_versions
WHERE engine = $1 AND is_active = TRUE
LIMIT 1`, engine)
	item, err := scanContentModerationRuleVersion(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return item, nil
}

func (r *contentModerationRepository) CreateRuleVersion(ctx context.Context, version *service.ContentModerationRuleVersion) (*service.ContentModerationRuleVersion, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("content moderation database unavailable")
	}
	if version == nil {
		return nil, errors.New("content moderation rule version is nil")
	}
	rulesJSON, err := json.Marshal(version.Rules)
	if err != nil {
		return nil, fmt.Errorf("marshal content moderation rules: %w", err)
	}
	var enabledCategoriesArg any
	if len(version.EnabledCategories) > 0 {
		enabledJSON, marshalErr := json.Marshal(version.EnabledCategories)
		if marshalErr != nil {
			return nil, fmt.Errorf("marshal content moderation enabled categories: %w", marshalErr)
		}
		enabledCategoriesArg = string(enabledJSON)
	}

	out := *version
	out.IsBuiltin = false
	var createdAt time.Time

	if version.IsActive {
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, fmt.Errorf("begin create active rule version tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('content_moderation_rule_versions:' || $1))`, version.Engine); err != nil {
			return nil, fmt.Errorf("lock rule version engine: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE content_moderation_rule_versions
SET is_active = FALSE, updated_at = NOW()
WHERE engine = $1 AND is_active = TRUE`, version.Engine); err != nil {
			return nil, fmt.Errorf("deactivate existing rule versions: %w", err)
		}
		err = tx.QueryRowContext(ctx, `
INSERT INTO content_moderation_rule_versions (
    engine, version_code, common_prefix, rules, enabled_categories, note, created_by, is_active
) VALUES (
    $1, $2, $3, $4::jsonb, $5::jsonb, $6, $7, TRUE
) RETURNING id, created_at`,
			version.Engine, version.VersionCode, version.CommonPrefix, string(rulesJSON), enabledCategoriesArg, version.Note, version.CreatedBy,
		).Scan(&out.ID, &createdAt)
		if err != nil {
			return nil, translatePersistenceError(err, nil, service.ErrContentModerationRuleVersionConflict)
		}
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("commit create active rule version tx: %w", err)
		}
	} else {
		err = r.db.QueryRowContext(ctx, `
INSERT INTO content_moderation_rule_versions (
    engine, version_code, common_prefix, rules, enabled_categories, note, created_by, is_active
) VALUES (
    $1, $2, $3, $4::jsonb, $5::jsonb, $6, $7, FALSE
) RETURNING id, created_at`,
			version.Engine, version.VersionCode, version.CommonPrefix, string(rulesJSON), enabledCategoriesArg, version.Note, version.CreatedBy,
		).Scan(&out.ID, &createdAt)
		if err != nil {
			return nil, translatePersistenceError(err, nil, service.ErrContentModerationRuleVersionConflict)
		}
	}
	ts := createdAt
	out.CreatedAt = &ts
	return &out, nil
}

func (r *contentModerationRepository) ActivateRuleVersion(ctx context.Context, engine string, versionCode string) (*service.ContentModerationRuleVersion, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("content moderation database unavailable")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin activate rule version tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('content_moderation_rule_versions:' || $1))`, engine); err != nil {
		return nil, fmt.Errorf("lock rule version engine: %w", err)
	}
	var targetID int64
	if err := tx.QueryRowContext(ctx, `
SELECT id
FROM content_moderation_rule_versions
WHERE engine = $1 AND version_code = $2
FOR UPDATE`, engine, versionCode).Scan(&targetID); err != nil {
		return nil, translatePersistenceError(err, service.ErrContentModerationRuleVersionNotFound, nil)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE content_moderation_rule_versions
SET is_active = FALSE, updated_at = NOW()
WHERE engine = $1 AND is_active = TRUE AND version_code <> $2`, engine, versionCode); err != nil {
		return nil, fmt.Errorf("deactivate other rule versions: %w", err)
	}
	row := tx.QueryRowContext(ctx, `
UPDATE content_moderation_rule_versions
SET is_active = TRUE, updated_at = NOW()
WHERE engine = $1 AND version_code = $2
RETURNING id, engine, version_code, common_prefix, rules, enabled_categories, note, created_by, is_active, created_at`,
		engine, versionCode,
	)
	item, err := scanContentModerationRuleVersion(row)
	if err != nil {
		return nil, translatePersistenceError(err, service.ErrContentModerationRuleVersionNotFound, nil)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit activate rule version tx: %w", err)
	}
	return item, nil
}

func (r *contentModerationRepository) DeactivateRuleVersions(ctx context.Context, engine string) error {
	if r == nil || r.db == nil {
		return errors.New("content moderation database unavailable")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin deactivate rule versions tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('content_moderation_rule_versions:' || $1))`, engine); err != nil {
		return fmt.Errorf("lock rule version engine: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE content_moderation_rule_versions
SET is_active = FALSE, updated_at = NOW()
WHERE engine = $1 AND is_active = TRUE`, engine); err != nil {
		return fmt.Errorf("deactivate content moderation rule versions: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit deactivate rule versions tx: %w", err)
	}
	return nil
}

type ruleVersionRowScanner interface {
	Scan(dest ...any) error
}

func scanContentModerationRuleVersion(scanner ruleVersionRowScanner) (*service.ContentModerationRuleVersion, error) {
	var (
		item       service.ContentModerationRuleVersion
		rulesRaw   []byte
		enabledRaw []byte
		createdAt  time.Time
	)
	if err := scanner.Scan(
		&item.ID,
		&item.Engine,
		&item.VersionCode,
		&item.CommonPrefix,
		&rulesRaw,
		&enabledRaw,
		&item.Note,
		&item.CreatedBy,
		&item.IsActive,
		&createdAt,
	); err != nil {
		return nil, err
	}
	item.Rules = map[string]string{}
	if len(rulesRaw) > 0 {
		if err := json.Unmarshal(rulesRaw, &item.Rules); err != nil {
			return nil, fmt.Errorf("decode content moderation rules: %w", err)
		}
	}
	if len(enabledRaw) > 0 && string(enabledRaw) != "null" {
		if err := json.Unmarshal(enabledRaw, &item.EnabledCategories); err != nil {
			return nil, fmt.Errorf("decode content moderation enabled categories: %w", err)
		}
	}
	item.IsBuiltin = false
	ts := createdAt
	item.CreatedAt = &ts
	return &item, nil
}
