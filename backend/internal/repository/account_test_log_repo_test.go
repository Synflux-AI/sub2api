package repository

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func intPtr(v int) *int { return &v }

func TestPelicanFailedRulesJSON(t *testing.T) {
	t.Run("nil slice returns untyped nil for SQL NULL", func(t *testing.T) {
		val, err := pelicanFailedRulesJSON(nil)
		require.NoError(t, err)
		require.Nil(t, val)
		require.True(t, val == nil, "must be untyped nil, not typed []byte(nil)")

		converted, err := driver.DefaultParameterConverter.ConvertValue(val)
		require.NoError(t, err)
		require.True(t, converted == nil, "driver parameter must be SQL NULL")
	})

	t.Run("empty slice returns untyped nil for SQL NULL", func(t *testing.T) {
		val, err := pelicanFailedRulesJSON([]string{})
		require.NoError(t, err)
		require.Nil(t, val)
		require.True(t, val == nil, "must be untyped nil, not typed []byte(nil)")

		converted, err := driver.DefaultParameterConverter.ConvertValue(val)
		require.NoError(t, err)
		require.True(t, converted == nil, "driver parameter must be SQL NULL")
	})

	t.Run("non-empty slice returns valid JSON bytes", func(t *testing.T) {
		val, err := pelicanFailedRulesJSON([]string{"svg_bytes", "group_count"})
		require.NoError(t, err)
		raw, ok := val.([]byte)
		require.True(t, ok)
		require.True(t, json.Valid(raw))
		require.Equal(t, `["svg_bytes","group_count"]`, string(raw))
	})
}

func TestAccountTestLogRepository_Create_PelicanNormalEmptyRulesPassesSQLNull(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	startedAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	entry := &service.AccountTestLog{
		StartedAt:          startedAt,
		Source:             service.AccountTestLogSourceManual,
		AccountID:          1,
		AccountName:        "pelican-normal-acc",
		Platform:           service.PlatformOpenAI,
		Model:              "gpt-5.4",
		Mode:               service.AccountTestModePelican,
		Status:             service.AccountTestLogStatusSuccess,
		LatencyMs:          1234,
		ResponseText:       "<svg>...</svg>",
		PelicanVerdict:     "normal",
		PelicanFailedRules: []string{},
		SVGBytes:           intPtr(12000),
		CurveCommands:      intPtr(90),
		PrimitiveCount:     intPtr(85),
		GroupCount:         intPtr(14),
	}

	mock.ExpectExec("(?s)INSERT INTO account_test_logs").
		WithArgs(
			startedAt,
			entry.Source,
			entry.AccountID,
			entry.AccountName,
			entry.Platform,
			entry.Model,
			entry.Mode,
			nil,
			"",
			entry.Status,
			entry.LatencyMs,
			entry.ResponseText,
			"",
			"",
			false,
			"normal",
			nil,
			12000,
			90,
			85,
			14,
		).
		WillReturnResult(sqlmock.NewResult(1, 1))

	repo := NewAccountTestLogRepository(db)
	require.NoError(t, repo.Create(context.Background(), entry))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountTestLogRepository_Create_PelicanDegradedAndSuspect(t *testing.T) {
	tests := []struct {
		name     string
		verdict  string
		rules    []string
		wantJSON string
	}{
		{
			name:     "suspect single failed rule",
			verdict:  "suspect",
			rules:    []string{"svg_bytes"},
			wantJSON: `["svg_bytes"]`,
		},
		{
			name:     "degraded multiple failed rules",
			verdict:  "degraded",
			rules:    []string{"svg_bytes", "curve_commands", "group_count"},
			wantJSON: `["svg_bytes","curve_commands","group_count"]`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()

			startedAt := time.Date(2026, 12, 20, 10, 5, 0, 0, time.UTC)
			entry := &service.AccountTestLog{
				StartedAt:          startedAt,
				Source:             service.AccountTestLogSourceManual,
				AccountID:          2,
				AccountName:        "pelican-degraded-acc",
				Platform:           service.PlatformOpenAI,
				Model:              "gpt-5.4",
				Mode:               service.AccountTestModePelican,
				Status:             service.AccountTestLogStatusSuccess,
				LatencyMs:          980,
				ResponseText:       "<svg></svg>",
				PelicanVerdict:     tt.verdict,
				PelicanFailedRules: tt.rules,
				SVGBytes:           intPtr(500),
				CurveCommands:      intPtr(10),
				PrimitiveCount:     intPtr(20),
				GroupCount:         intPtr(2),
			}

			mock.ExpectExec("(?s)INSERT INTO account_test_logs").
				WithArgs(
					startedAt,
					entry.Source,
					entry.AccountID,
					entry.AccountName,
					entry.Platform,
					entry.Model,
					entry.Mode,
					nil,
					"",
					entry.Status,
					entry.LatencyMs,
					entry.ResponseText,
					"",
					"",
					false,
					tt.verdict,
					[]byte(tt.wantJSON),
					500,
					10,
					20,
					2,
				).
				WillReturnResult(sqlmock.NewResult(1, 1))

			repo := NewAccountTestLogRepository(db)
			require.NoError(t, repo.Create(context.Background(), entry))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestAccountTestLogRepository_Create_NonPelicanAndFailedKeepSQLNull(t *testing.T) {
	tests := []struct {
		name   string
		mode   string
		status string
		errMsg string
	}{
		{
			name:   "non-pelican default mode",
			mode:   service.AccountTestModeDefault,
			status: service.AccountTestLogStatusSuccess,
		},
		{
			name:   "failed pelican test",
			mode:   service.AccountTestModePelican,
			status: service.AccountTestLogStatusFailed,
			errMsg: "upstream timeout",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()

			startedAt := time.Date(2026, 12, 20, 10, 10, 0, 0, time.UTC)
			entry := &service.AccountTestLog{
				StartedAt:    startedAt,
				Source:       service.AccountTestLogSourceManual,
				AccountID:    3,
				AccountName:  "test-acc",
				Platform:     service.PlatformOpenAI,
				Model:        "gpt-5.4",
				Mode:         tt.mode,
				Status:       tt.status,
				LatencyMs:    320,
				ErrorMessage: tt.errMsg,
			}

			mock.ExpectExec("(?s)INSERT INTO account_test_logs").
				WithArgs(
					startedAt,
					entry.Source,
					entry.AccountID,
					entry.AccountName,
					entry.Platform,
					entry.Model,
					entry.Mode,
					nil,
					"",
					entry.Status,
					entry.LatencyMs,
					"",
					tt.errMsg,
					"",
					false,
					nil,
					nil,
					nil,
					nil,
					nil,
					nil,
				).
				WillReturnResult(sqlmock.NewResult(1, 1))

			repo := NewAccountTestLogRepository(db)
			require.NoError(t, repo.Create(context.Background(), entry))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
