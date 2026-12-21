package repository

import (
	"context"
	"database/sql"
	"regexp"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestContentModerationRuleVersionsRepoListAndActive(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := &contentModerationRepository{db: db}
	now := time.Now().UTC()
	cols := []string{"id", "engine", "version_code", "common_prefix", "rules", "enabled_categories", "note", "created_by", "is_active", "created_at"}

	mock.ExpectQuery(regexp.QuoteMeta("FROM content_moderation_rule_versions")).
		WithArgs("typesafe").
		WillReturnRows(sqlmock.NewRows(cols).
			AddRow(2, "typesafe", "v3", "prefix-3", `{"sexual":"rule-3"}`, `["illicit","sexual/minors"]`, "note-3", "admin@example.com", true, now).
			AddRow(1, "typesafe", "v2", "prefix-2", `{"sexual":"rule-2"}`, nil, "note-2", "admin@example.com", false, now.Add(-time.Minute)))

	list, err := repo.ListRuleVersions(context.Background(), "typesafe")
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, "v3", list[0].VersionCode)
	require.True(t, list[0].IsActive)
	require.Equal(t, "rule-3", list[0].Rules["sexual"])
	require.Equal(t, []string{"illicit", "sexual/minors"}, list[0].EnabledCategories)
	require.Nil(t, list[1].EnabledCategories)
	require.NotNil(t, list[0].CreatedAt)

	mock.ExpectQuery(regexp.QuoteMeta("WHERE engine = $1 AND is_active = TRUE")).
		WithArgs("typesafe").
		WillReturnError(sql.ErrNoRows)

	active, err := repo.GetActiveRuleVersion(context.Background(), "typesafe")
	require.NoError(t, err)
	require.Nil(t, active)

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRuleVersionsRepoCreateActiveAndConflict(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := &contentModerationRepository{db: db}
	now := time.Now().UTC()

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock")).
		WithArgs("typesafe").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SET is_active = FALSE, updated_at = NOW()")).
		WithArgs("typesafe").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(regexp.QuoteMeta("INSERT INTO content_moderation_rule_versions")).
		WithArgs("typesafe", "v2", "prefix", `{"sexual":"rule"}`, `["sexual"]`, "note", "admin@example.com").
		WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(10, now))
	mock.ExpectCommit()

	created, err := repo.CreateRuleVersion(context.Background(), &service.ContentModerationRuleVersion{
		Engine:            "typesafe",
		VersionCode:       "v2",
		CommonPrefix:      "prefix",
		Rules:             map[string]string{"sexual": "rule"},
		EnabledCategories: []string{"sexual"},
		Note:              "note",
		CreatedBy:         "admin@example.com",
		IsActive:          true,
	})
	require.NoError(t, err)
	require.Equal(t, int64(10), created.ID)
	require.True(t, created.IsActive)
	require.False(t, created.IsBuiltin)
	require.Equal(t, []string{"sexual"}, created.EnabledCategories)

	// Duplicate version_code translates 23505 to ErrContentModerationRuleVersionConflict.
	mock.ExpectQuery(regexp.QuoteMeta("INSERT INTO content_moderation_rule_versions")).
		WithArgs("typesafe", "v2", "prefix", `{"sexual":"rule"}`, nil, "note", "admin@example.com").
		WillReturnError(&pq.Error{Code: "23505"})

	_, err = repo.CreateRuleVersion(context.Background(), &service.ContentModerationRuleVersion{
		Engine:       "typesafe",
		VersionCode:  "v2",
		CommonPrefix: "prefix",
		Rules:        map[string]string{"sexual": "rule"},
		Note:         "note",
		CreatedBy:    "admin@example.com",
		IsActive:     false,
	})
	require.ErrorIs(t, err, service.ErrContentModerationRuleVersionConflict)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRuleVersionsRepoActivateAndDeactivate(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := &contentModerationRepository{db: db}
	now := time.Now().UTC()
	cols := []string{"id", "engine", "version_code", "common_prefix", "rules", "enabled_categories", "note", "created_by", "is_active", "created_at"}

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock")).
		WithArgs("typesafe").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("FOR UPDATE")).
		WithArgs("typesafe", "v2").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(5))
	mock.ExpectExec(regexp.QuoteMeta("AND version_code <> $2")).
		WithArgs("typesafe", "v2").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(regexp.QuoteMeta("SET is_active = TRUE, updated_at = NOW()")).
		WithArgs("typesafe", "v2").
		WillReturnRows(sqlmock.NewRows(cols).AddRow(5, "typesafe", "v2", "prefix", `{"sexual":"rule"}`, `["sexual"]`, "note", "admin@example.com", true, now))
	mock.ExpectCommit()

	activated, err := repo.ActivateRuleVersion(context.Background(), "typesafe", "v2")
	require.NoError(t, err)
	require.Equal(t, "v2", activated.VersionCode)
	require.True(t, activated.IsActive)
	require.Equal(t, []string{"sexual"}, activated.EnabledCategories)

	// Missing version returns ErrContentModerationRuleVersionNotFound without modifying active rows.
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock")).
		WithArgs("typesafe").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(regexp.QuoteMeta("FOR UPDATE")).
		WithArgs("typesafe", "missing").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectRollback()

	_, err = repo.ActivateRuleVersion(context.Background(), "typesafe", "missing")
	require.ErrorIs(t, err, service.ErrContentModerationRuleVersionNotFound)

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_xact_lock")).
		WithArgs("typesafe").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("SET is_active = FALSE, updated_at = NOW()")).
		WithArgs("typesafe").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, repo.DeactivateRuleVersions(context.Background(), "typesafe"))
	require.NoError(t, mock.ExpectationsWereMet())
}
