package repository

import (
	"context"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

var scheduledTestResultColumns = []string{
	"id", "plan_id", "status", "response_text", "error_message",
	"latency_ms", "started_at", "finished_at", "created_at",
	"pelican_verdict", "pelican_failed_rules",
	"pelican_svg_bytes", "pelican_curve_commands", "pelican_primitive_count", "pelican_group_count",
}

func TestScheduledTestResultRepository_Create_PelicanNormalEmptyRules(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	startedAt := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	finishedAt := startedAt.Add(2 * time.Second)
	createdAt := finishedAt

	input := &service.ScheduledTestResult{
		PlanID:             12,
		Status:             "success",
		ResponseText:       "<svg>...</svg>",
		LatencyMs:          2000,
		StartedAt:          startedAt,
		FinishedAt:         finishedAt,
		PelicanVerdict:     "normal",
		PelicanFailedRules: []string{},
		SVGBytes:           intPtr(11500),
		CurveCommands:      intPtr(92),
		PrimitiveCount:     intPtr(88),
		GroupCount:         intPtr(15),
	}

	mock.ExpectQuery("(?s)INSERT INTO scheduled_test_results").
		WithArgs(
			input.PlanID,
			input.Status,
			input.ResponseText,
			"",
			input.LatencyMs,
			startedAt,
			finishedAt,
			"normal",
			nil,
			11500,
			92,
			88,
			15,
		).
		WillReturnRows(sqlmock.NewRows(scheduledTestResultColumns).AddRow(
			int64(42), input.PlanID, input.Status, input.ResponseText, "",
			input.LatencyMs, startedAt, finishedAt, createdAt,
			"normal", nil, 11500, 92, 88, 15,
		))

	repo := NewScheduledTestResultRepository(db)
	got, err := repo.Create(context.Background(), input)
	require.NoError(t, err)
	require.Equal(t, int64(42), got.ID)
	require.Equal(t, "normal", got.PelicanVerdict)
	require.Empty(t, got.PelicanFailedRules)
	require.Equal(t, 11500, *got.SVGBytes)
	require.Equal(t, 92, *got.CurveCommands)
	require.Equal(t, 88, *got.PrimitiveCount)
	require.Equal(t, 15, *got.GroupCount)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestScheduledTestResultRepository_CreateAndList_PelicanDegradedAndSuspect(t *testing.T) {
	tests := []struct {
		name     string
		verdict  string
		rules    []string
		wantJSON string
	}{
		{
			name:     "suspect",
			verdict:  "suspect",
			rules:    []string{"group_count"},
			wantJSON: `["group_count"]`,
		},
		{
			name:     "degraded",
			verdict:  "degraded",
			rules:    []string{"svg_bytes", "primitive_count"},
			wantJSON: `["svg_bytes","primitive_count"]`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()

			startedAt := time.Date(2026, 12, 20, 11, 5, 0, 0, time.UTC)
			finishedAt := startedAt.Add(time.Second)
			createdAt := finishedAt

			input := &service.ScheduledTestResult{
				PlanID:             15,
				Status:             "success",
				ResponseText:       "<svg></svg>",
				LatencyMs:          1000,
				StartedAt:          startedAt,
				FinishedAt:         finishedAt,
				PelicanVerdict:     tt.verdict,
				PelicanFailedRules: tt.rules,
				SVGBytes:           intPtr(800),
				CurveCommands:      intPtr(20),
				PrimitiveCount:     intPtr(15),
				GroupCount:         intPtr(3),
			}

			mock.ExpectQuery("(?s)INSERT INTO scheduled_test_results").
				WithArgs(
					input.PlanID,
					input.Status,
					input.ResponseText,
					"",
					input.LatencyMs,
					startedAt,
					finishedAt,
					tt.verdict,
					[]byte(tt.wantJSON),
					800,
					20,
					15,
					3,
				).
				WillReturnRows(sqlmock.NewRows(scheduledTestResultColumns).AddRow(
					int64(77), input.PlanID, input.Status, input.ResponseText, "",
					input.LatencyMs, startedAt, finishedAt, createdAt,
					tt.verdict, []byte(tt.wantJSON), 800, 20, 15, 3,
				))

			repo := NewScheduledTestResultRepository(db)
			got, err := repo.Create(context.Background(), input)
			require.NoError(t, err)
			require.Equal(t, tt.verdict, got.PelicanVerdict)
			require.Equal(t, tt.rules, got.PelicanFailedRules)
			require.Equal(t, 800, *got.SVGBytes)

			mock.ExpectQuery("(?s)FROM scheduled_test_results").
				WithArgs(input.PlanID, 10).
				WillReturnRows(sqlmock.NewRows(scheduledTestResultColumns).
					AddRow(
						int64(77), input.PlanID, input.Status, input.ResponseText, "",
						input.LatencyMs, startedAt, finishedAt, createdAt,
						tt.verdict, []byte(tt.wantJSON), 800, 20, 15, 3,
					).
					AddRow(
						int64(78), input.PlanID, "success", "<svg>ok</svg>", "",
						int64(900), startedAt, finishedAt, createdAt,
						"normal", nil, 12000, 90, 90, 14,
					))

			list, err := repo.ListByPlanID(context.Background(), input.PlanID, 10)
			require.NoError(t, err)
			require.Len(t, list, 2)
			require.Equal(t, tt.verdict, list[0].PelicanVerdict)
			require.Equal(t, tt.rules, list[0].PelicanFailedRules)
			require.Equal(t, "normal", list[1].PelicanVerdict)
			require.Empty(t, list[1].PelicanFailedRules)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestScheduledTestResultRepository_Create_NonPelicanAndFailedKeepSQLNull(t *testing.T) {
	tests := []struct {
		name   string
		status string
		errMsg string
	}{
		{
			name:   "non-pelican success",
			status: "success",
		},
		{
			name:   "failed test",
			status: "failed",
			errMsg: "upstream 500",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()

			startedAt := time.Date(2026, 12, 20, 11, 10, 0, 0, time.UTC)
			finishedAt := startedAt.Add(500 * time.Millisecond)
			createdAt := finishedAt

			input := &service.ScheduledTestResult{
				PlanID:       19,
				Status:       tt.status,
				ErrorMessage: tt.errMsg,
				LatencyMs:    500,
				StartedAt:    startedAt,
				FinishedAt:   finishedAt,
			}

			mock.ExpectQuery("(?s)INSERT INTO scheduled_test_results").
				WithArgs(
					input.PlanID,
					input.Status,
					"",
					tt.errMsg,
					input.LatencyMs,
					startedAt,
					finishedAt,
					nil,
					nil,
					nil,
					nil,
					nil,
					nil,
				).
				WillReturnRows(sqlmock.NewRows(scheduledTestResultColumns).AddRow(
					int64(99), input.PlanID, input.Status, "", tt.errMsg,
					input.LatencyMs, startedAt, finishedAt, createdAt,
					nil, nil, nil, nil, nil, nil,
				))

			repo := NewScheduledTestResultRepository(db)
			got, err := repo.Create(context.Background(), input)
			require.NoError(t, err)
			require.Empty(t, got.PelicanVerdict)
			require.Nil(t, got.PelicanFailedRules)
			require.Nil(t, got.SVGBytes)
			require.Nil(t, got.CurveCommands)
			require.Nil(t, got.PrimitiveCount)
			require.Nil(t, got.GroupCount)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
