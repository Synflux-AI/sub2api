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

func TestPrepareUsageLogInsert_AgentIDArgWiring(t *testing.T) {
	agentID := "agent-persisted-1"
	prepared := prepareUsageLogInsert(&service.UsageLog{
		UserID:    1,
		APIKeyID:  2,
		AccountID: 3,
		RequestID: "client:agent-id",
		Model:     "gpt-5.4",
		AgentID:   &agentID,
		CreatedAt: time.Now().UTC(),
	})
	require.Len(t, prepared.args, len(usageLogInsertArgTypes))

	// 尾序：..., ingress_host, ingress_node, agent_id, content_kind, content_initiator, prompt_cache_key_source, prompt_cache_key_hash, prompt_cache_retention, created_at。
	agentIdx := len(prepared.args) - 7
	require.Equal(t, "text", usageLogInsertArgTypes[agentIdx])
	require.Equal(t, sql.NullString{String: agentID, Valid: true}, prepared.args[agentIdx])

	absent := prepareUsageLogInsert(&service.UsageLog{
		UserID:    1,
		APIKeyID:  2,
		RequestID: "client:agent-absent",
		Model:     "gpt-5.4",
		CreatedAt: time.Now().UTC(),
	})
	require.Equal(t, sql.NullString{}, absent.args[agentIdx])

	empty := ""
	blank := prepareUsageLogInsert(&service.UsageLog{
		UserID:    1,
		APIKeyID:  2,
		RequestID: "client:agent-blank",
		Model:     "gpt-5.4",
		AgentID:   &empty,
		CreatedAt: time.Now().UTC(),
	})
	require.Equal(t, sql.NullString{}, blank.args[agentIdx])

	key := usageLogBatchKey(prepared.requestID, 2)
	batchQuery, batchArgs := buildUsageLogBatchInsertQuery([]string{key}, map[string]usageLogInsertPrepared{key: prepared})
	bestEffortQuery, bestEffortArgs := buildUsageLogBestEffortInsertQuery([]usageLogInsertPrepared{prepared})
	require.Contains(t, usageLogSelectColumns, "agent_id")
	require.GreaterOrEqual(t, strings.Count(batchQuery, "agent_id"), 3)
	require.GreaterOrEqual(t, strings.Count(bestEffortQuery, "agent_id"), 3)
	require.Len(t, batchArgs, len(prepared.args)+1)
	require.Len(t, bestEffortArgs, len(prepared.args))
}

func TestScanUsageLog_AgentID(t *testing.T) {
	agentIdx := usageLogSelectColumnIndex(t, "agent_id")

	log, err := scanUsageLog(namedColumnScannerStub{overrides: map[int]any{
		agentIdx: sql.NullString{Valid: true, String: "agent-scan-1"},
	}})
	require.NoError(t, err)
	require.NotNil(t, log.AgentID)
	require.Equal(t, "agent-scan-1", *log.AgentID)

	legacy, err := scanUsageLog(namedColumnScannerStub{})
	require.NoError(t, err)
	require.Nil(t, legacy.AgentID)
}

func TestOpsRepo_InsertAndScanSessionAndAgent(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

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
		require.Equal(t, "sess-list-1", list.Errors[0].SessionID)
		require.Equal(t, "agent-list-1", list.Errors[0].AgentID)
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
		require.Equal(t, "sess-detail-1", detail.SessionID)
		require.Equal(t, "agent-detail-1", detail.AgentID)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
