//go:build unit

package repository

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestPrepareUsageLogInsert_ContentMetaArgWiring(t *testing.T) {
	kind := service.ContentKindBoth
	initiator := service.ContentInitiatorSubagent
	prepared := prepareUsageLogInsert(&service.UsageLog{
		UserID:           1,
		APIKeyID:         2,
		AccountID:        3,
		RequestID:        "client:content-kind",
		Model:            "gpt-5.4",
		ContentKind:      &kind,
		ContentInitiator: &initiator,
		CreatedAt:        time.Now().UTC(),
	})
	require.Len(t, prepared.args, len(usageLogInsertArgTypes))

	// 尾序：..., agent_id, content_kind, content_initiator, prompt_cache_key_source, prompt_cache_key_hash, prompt_cache_retention, created_at。
	kindIdx, initIdx := len(prepared.args)-6, len(prepared.args)-5
	require.Equal(t, "text", usageLogInsertArgTypes[kindIdx])
	require.Equal(t, "text", usageLogInsertArgTypes[initIdx])
	require.Equal(t, sql.NullString{String: kind, Valid: true}, prepared.args[kindIdx])
	require.Equal(t, sql.NullString{String: initiator, Valid: true}, prepared.args[initIdx])

	absent := prepareUsageLogInsert(&service.UsageLog{
		UserID:    1,
		APIKeyID:  2,
		RequestID: "client:content-kind-absent",
		Model:     "gpt-5.4",
		CreatedAt: time.Now().UTC(),
	})
	require.Equal(t, sql.NullString{}, absent.args[kindIdx])
	require.Equal(t, sql.NullString{}, absent.args[initIdx])

	empty := ""
	blank := prepareUsageLogInsert(&service.UsageLog{
		UserID:           1,
		APIKeyID:         2,
		RequestID:        "client:content-kind-blank",
		Model:            "gpt-5.4",
		ContentKind:      &empty,
		ContentInitiator: &empty,
		CreatedAt:        time.Now().UTC(),
	})
	require.Equal(t, sql.NullString{}, blank.args[kindIdx])
	require.Equal(t, sql.NullString{}, blank.args[initIdx])

	key := usageLogBatchKey(prepared.requestID, 2)
	batchQuery, batchArgs := buildUsageLogBatchInsertQuery([]string{key}, map[string]usageLogInsertPrepared{key: prepared})
	bestEffortQuery, bestEffortArgs := buildUsageLogBestEffortInsertQuery([]usageLogInsertPrepared{prepared})
	require.Contains(t, usageLogSelectColumns, "content_kind, content_initiator")
	require.GreaterOrEqual(t, strings.Count(batchQuery, "content_kind"), 3)
	require.GreaterOrEqual(t, strings.Count(batchQuery, "content_initiator"), 3)
	require.GreaterOrEqual(t, strings.Count(bestEffortQuery, "content_kind"), 3)
	require.GreaterOrEqual(t, strings.Count(bestEffortQuery, "content_initiator"), 3)
	require.Len(t, batchArgs, len(prepared.args)+1)
	require.Len(t, bestEffortArgs, len(prepared.args))
}

func TestScanUsageLog_ContentMeta(t *testing.T) {
	kindIdx := usageLogSelectColumnIndex(t, "content_kind")
	initIdx := usageLogSelectColumnIndex(t, "content_initiator")

	log, err := scanUsageLog(namedColumnScannerStub{overrides: map[int]any{
		kindIdx: sql.NullString{Valid: true, String: service.ContentKindAsk},
		initIdx: sql.NullString{Valid: true, String: service.ContentInitiatorMain},
	}})
	require.NoError(t, err)
	require.NotNil(t, log.ContentKind)
	require.Equal(t, service.ContentKindAsk, *log.ContentKind)
	require.NotNil(t, log.ContentInitiator)
	require.Equal(t, service.ContentInitiatorMain, *log.ContentInitiator)

	legacy, err := scanUsageLog(namedColumnScannerStub{})
	require.NoError(t, err)
	require.Nil(t, legacy.ContentKind)
	require.Nil(t, legacy.ContentInitiator)
}

func TestOpsRepo_InsertAndScanContentMeta(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)

	t.Run("ListErrorLogs", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		repo := NewOpsRepository(db)
		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM ops_error_logs e`).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))

		cols := make([]string, 44)
		for i := range cols {
			cols[i] = "c"
		}
		mock.ExpectQuery(`SELECT`).
			WillReturnRows(sqlmock.NewRows(cols).AddRow(
				int64(101), now, "upstream", "upstream_error", "provider", "upstream_http", "P2",
				int64(502), "openai", "gpt-5.4", false, nil, nil, "",
				"client-req-1", "req-1", "trace-1", "bad gateway",
				int64(11), "u@example.com", "", int64(22), int64(33), "acct-1", int64(44), "grp-1",
				"203.0.113.1", "/v1/responses", true, "/v1/responses", "/v1/responses", "gpt-5.4", "gpt-5.4",
				"sdk/1.0", "edge.example.com", "edge-node-1", "sess-list-1", "agent-list-1", "ask", "main", int64(2), "key-1", nil, "up-req-1",
			))

		list, err := repo.ListErrorLogs(context.Background(), &service.OpsErrorLogFilter{Page: 1, PageSize: 20})
		require.NoError(t, err)
		require.Len(t, list.Errors, 1)
		require.Equal(t, service.ContentKindAsk, list.Errors[0].ContentKind)
		require.Equal(t, service.ContentInitiatorMain, list.Errors[0].ContentInitiator)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("GetErrorLogByID", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		repo := NewOpsRepository(db)
		cols := make([]string, 55)
		for i := range cols {
			cols[i] = "c"
		}
		mock.ExpectQuery(`SELECT`).
			WithArgs(int64(101)).
			WillReturnRows(sqlmock.NewRows(cols).AddRow(
				int64(101), now, "upstream", "upstream_error", "provider", "upstream_http", "P2",
				int64(502), "openai", "gpt-5.4", false, nil, nil,
				"client-req-1", "req-1", "trace-1", "bad gateway", "{}",
				int64(502), "err", "detail", "[]", false,
				int64(11), "u@example.com", "", int64(22), int64(33), "acct-1", int64(44), "grp-1",
				"203.0.113.1", "/v1/responses", true, "/v1/responses", "/v1/responses", "gpt-5.4", "gpt-5.4",
				int64(2), "sdk/1.0", "direct.example.com", "direct-node-1", "sess-detail-1", "agent-detail-1", "tool", "subagent",
				int64(1), int64(2), int64(3), int64(4), int64(5),
				"sk-test1", "key-1", nil, "up-req-1",
			))

		detail, err := repo.GetErrorLogByID(context.Background(), 101)
		require.NoError(t, err)
		require.Equal(t, service.ContentKindTool, detail.ContentKind)
		require.Equal(t, service.ContentInitiatorSubagent, detail.ContentInitiator)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
