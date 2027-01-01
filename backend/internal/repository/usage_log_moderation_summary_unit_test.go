//go:build unit

package repository

import (
	"database/sql"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestPrepareUsageLogInsert_ModerationSummaryArgWiring(t *testing.T) {
	status := service.ModerationUsageStatusPassed
	score := 0.42
	category := "harassment"
	inputTokens := 1280
	modErr := "typesafe API status 429"
	prepared := prepareUsageLogInsert(&service.UsageLog{
		UserID:                    1,
		APIKeyID:                  2,
		AccountID:                 3,
		RequestID:                 "client:mod-summary",
		Model:                     "gpt-5.4",
		ModerationStatus:          &status,
		ModerationHighestScore:    &score,
		ModerationHighestCategory: &category,
		ModerationInputTokens:     &inputTokens,
		ModerationError:           &modErr,
		CreatedAt:                 time.Now().UTC(),
	})
	require.Len(t, prepared.args, len(usageLogInsertArgTypes))

	// 尾序：..., moderation_status, moderation_highest_score, moderation_highest_category, moderation_input_tokens, moderation_error, ingress_host, ingress_node, agent_id, content_kind, content_initiator, created_at。
	n := len(prepared.args)
	statusIdx, scoreIdx, catIdx, tokIdx, errIdx := n-14, n-13, n-12, n-11, n-10
	require.Equal(t, "text", usageLogInsertArgTypes[statusIdx])
	require.Equal(t, "double precision", usageLogInsertArgTypes[scoreIdx])
	require.Equal(t, "text", usageLogInsertArgTypes[catIdx])
	require.Equal(t, "integer", usageLogInsertArgTypes[tokIdx])
	require.Equal(t, "text", usageLogInsertArgTypes[errIdx])

	require.Equal(t, sql.NullString{String: status, Valid: true}, prepared.args[statusIdx])
	require.Equal(t, sql.NullFloat64{Float64: score, Valid: true}, prepared.args[scoreIdx])
	require.Equal(t, sql.NullString{String: category, Valid: true}, prepared.args[catIdx])
	require.Equal(t, sql.NullInt64{Int64: 1280, Valid: true}, prepared.args[tokIdx])
	require.Equal(t, sql.NullString{String: modErr, Valid: true}, prepared.args[errIdx])

	// 零分 0.0 必须保留 Valid=true，NaN 必须退化为 NULL，未审核记录全部落 NULL。
	zero := 0.0
	zeroPrepared := prepareUsageLogInsert(&service.UsageLog{
		UserID:                 1,
		APIKeyID:               2,
		RequestID:              "client:mod-zero",
		Model:                  "gpt-5.4",
		ModerationStatus:       &status,
		ModerationHighestScore: &zero,
		CreatedAt:              time.Now().UTC(),
	})
	require.Equal(t, sql.NullFloat64{Float64: 0, Valid: true}, zeroPrepared.args[scoreIdx])
	require.Equal(t, sql.NullString{}, zeroPrepared.args[catIdx])
	require.Equal(t, sql.NullInt64{}, zeroPrepared.args[tokIdx])

	nanScore := math.NaN()
	nanPrepared := prepareUsageLogInsert(&service.UsageLog{
		UserID:                 1,
		APIKeyID:               2,
		RequestID:              "client:mod-nan",
		Model:                  "gpt-5.4",
		ModerationHighestScore: &nanScore,
		CreatedAt:              time.Now().UTC(),
	})
	require.Equal(t, sql.NullFloat64{}, nanPrepared.args[scoreIdx])

	absent := prepareUsageLogInsert(&service.UsageLog{UserID: 1, APIKeyID: 2, RequestID: "client:mod-absent", Model: "m", CreatedAt: time.Now().UTC()})
	require.Equal(t, sql.NullString{}, absent.args[statusIdx])
	require.Equal(t, sql.NullFloat64{}, absent.args[scoreIdx])
	require.Equal(t, sql.NullString{}, absent.args[catIdx])
	require.Equal(t, sql.NullInt64{}, absent.args[tokIdx])
	require.Equal(t, sql.NullString{}, absent.args[errIdx])

	key := usageLogBatchKey(prepared.requestID, 2)
	batchQuery, batchArgs := buildUsageLogBatchInsertQuery([]string{key}, map[string]usageLogInsertPrepared{key: prepared})
	bestEffortQuery, bestEffortArgs := buildUsageLogBestEffortInsertQuery([]usageLogInsertPrepared{prepared})
	for _, col := range []string{"moderation_status", "moderation_highest_score", "moderation_highest_category", "moderation_input_tokens", "moderation_error"} {
		require.Contains(t, usageLogSelectColumns, col)
		require.GreaterOrEqual(t, strings.Count(batchQuery, col), 3, "batch INSERT must include %s", col)
		require.GreaterOrEqual(t, strings.Count(bestEffortQuery, col), 3, "best-effort INSERT must include %s", col)
	}
	require.Len(t, batchArgs, len(prepared.args)+1)
	require.Len(t, bestEffortArgs, len(prepared.args))
}

func TestScanUsageLog_ModerationSummary(t *testing.T) {
	statusIdx := usageLogSelectColumnIndex(t, "moderation_status")
	scoreIdx := usageLogSelectColumnIndex(t, "moderation_highest_score")
	catIdx := usageLogSelectColumnIndex(t, "moderation_highest_category")
	tokIdx := usageLogSelectColumnIndex(t, "moderation_input_tokens")
	errIdx := usageLogSelectColumnIndex(t, "moderation_error")

	log, err := scanUsageLog(namedColumnScannerStub{overrides: map[int]any{
		statusIdx: sql.NullString{Valid: true, String: service.ModerationUsageStatusLogOnlyFlagged},
		scoreIdx:  sql.NullFloat64{Valid: true, Float64: 0.78},
		catIdx:    sql.NullString{Valid: true, String: "violence"},
		tokIdx:    sql.NullInt64{Valid: true, Int64: 950},
		errIdx:    sql.NullString{Valid: true, String: "context deadline exceeded"},
	}})
	require.NoError(t, err)
	require.NotNil(t, log.ModerationStatus)
	require.Equal(t, service.ModerationUsageStatusLogOnlyFlagged, *log.ModerationStatus)
	require.NotNil(t, log.ModerationHighestScore)
	require.InDelta(t, 0.78, *log.ModerationHighestScore, 1e-9)
	require.NotNil(t, log.ModerationHighestCategory)
	require.Equal(t, "violence", *log.ModerationHighestCategory)
	require.NotNil(t, log.ModerationInputTokens)
	require.Equal(t, 950, *log.ModerationInputTokens)
	require.NotNil(t, log.ModerationError)
	require.Equal(t, "context deadline exceeded", *log.ModerationError)

	legacy, err := scanUsageLog(namedColumnScannerStub{})
	require.NoError(t, err)
	require.Nil(t, legacy.ModerationStatus)
	require.Nil(t, legacy.ModerationHighestScore)
	require.Nil(t, legacy.ModerationHighestCategory)
	require.Nil(t, legacy.ModerationInputTokens)
	require.Nil(t, legacy.ModerationError)
}

func TestAppendModerationSummaryWhereConditions(t *testing.T) {
	minScore := 0.3
	maxScore := 0.75
	conditions, args := appendModerationSummaryWhereConditions(
		[]string{"user_id = $1"},
		[]any{int64(7)},
		service.ModerationUsageStatusPassed,
		&minScore,
		&maxScore,
	)
	require.Equal(t, []string{
		"user_id = $1",
		"moderation_status = $2",
		"moderation_highest_score >= $3",
		"moderation_highest_score <= $4",
	}, conditions)
	require.Equal(t, []any{int64(7), "passed", 0.3, 0.75}, args)

	noneConds, noneArgs := appendModerationSummaryWhereConditions(nil, nil, service.ModerationUsageStatusFilterNone, nil, nil)
	require.Equal(t, []string{"moderation_status IS NULL"}, noneConds)
	require.Empty(t, noneArgs)

	emptyConds, emptyArgs := appendModerationSummaryWhereConditions(nil, nil, "", nil, nil)
	require.Empty(t, emptyConds)
	require.Empty(t, emptyArgs)
}
