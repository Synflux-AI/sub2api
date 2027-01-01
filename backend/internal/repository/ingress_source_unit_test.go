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

func TestPrepareUsageLogInsert_IngressSourceArgWiring(t *testing.T) {
	host := "edge.example.com"
	node := "edge-node-1"
	prepared := prepareUsageLogInsert(&service.UsageLog{
		UserID:      1,
		APIKeyID:    2,
		AccountID:   3,
		RequestID:   "client:ingress-source",
		Model:       "gpt-5.4",
		IngressHost: &host,
		IngressNode: &node,
		CreatedAt:   time.Now().UTC(),
	})
	require.Len(t, prepared.args, len(usageLogInsertArgTypes))

	// 尾序：..., moderation_error, ingress_host, ingress_node, agent_id, content_kind, content_initiator, prompt_cache_key_source, prompt_cache_key_hash, prompt_cache_retention, created_at。
	n := len(prepared.args)
	hostIdx, nodeIdx := n-9, n-8
	require.Equal(t, "text", usageLogInsertArgTypes[hostIdx])
	require.Equal(t, "text", usageLogInsertArgTypes[nodeIdx])
	require.Equal(t, sql.NullString{String: host, Valid: true}, prepared.args[hostIdx])
	require.Equal(t, sql.NullString{String: node, Valid: true}, prepared.args[nodeIdx])

	absent := prepareUsageLogInsert(&service.UsageLog{
		UserID:    1,
		APIKeyID:  2,
		RequestID: "client:ingress-absent",
		Model:     "gpt-5.4",
		CreatedAt: time.Now().UTC(),
	})
	require.Equal(t, sql.NullString{}, absent.args[hostIdx])
	require.Equal(t, sql.NullString{}, absent.args[nodeIdx])

	empty := ""
	blank := prepareUsageLogInsert(&service.UsageLog{
		UserID:      1,
		APIKeyID:    2,
		RequestID:   "client:ingress-blank",
		Model:       "gpt-5.4",
		IngressHost: &empty,
		IngressNode: &empty,
		CreatedAt:   time.Now().UTC(),
	})
	require.Equal(t, sql.NullString{}, blank.args[hostIdx])
	require.Equal(t, sql.NullString{}, blank.args[nodeIdx])

	key := usageLogBatchKey(prepared.requestID, 2)
	batchQuery, batchArgs := buildUsageLogBatchInsertQuery([]string{key}, map[string]usageLogInsertPrepared{key: prepared})
	bestEffortQuery, bestEffortArgs := buildUsageLogBestEffortInsertQuery([]usageLogInsertPrepared{prepared})
	for _, col := range []string{"ingress_host", "ingress_node"} {
		require.Contains(t, usageLogSelectColumns, col)
		require.GreaterOrEqual(t, strings.Count(batchQuery, col), 3, "batch INSERT must include %s", col)
		require.GreaterOrEqual(t, strings.Count(bestEffortQuery, col), 3, "best-effort INSERT must include %s", col)
	}
	require.Len(t, batchArgs, len(prepared.args)+1)
	require.Len(t, bestEffortArgs, len(prepared.args))
}

func TestScanUsageLog_IngressSource(t *testing.T) {
	hostIdx := usageLogSelectColumnIndex(t, "ingress_host")
	nodeIdx := usageLogSelectColumnIndex(t, "ingress_node")

	log, err := scanUsageLog(namedColumnScannerStub{overrides: map[int]any{
		hostIdx: sql.NullString{Valid: true, String: "gateway.example.com"},
		nodeIdx: sql.NullString{Valid: true, String: "edge-node-2"},
	}})
	require.NoError(t, err)
	require.NotNil(t, log.IngressHost)
	require.Equal(t, "gateway.example.com", *log.IngressHost)
	require.NotNil(t, log.IngressNode)
	require.Equal(t, "edge-node-2", *log.IngressNode)

	legacy, err := scanUsageLog(namedColumnScannerStub{})
	require.NoError(t, err)
	require.Nil(t, legacy.IngressHost)
	require.Nil(t, legacy.IngressNode)
}

func TestOpsRepo_InsertAndScanIngressSource(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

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
				"sdk/1.0", "edge.example.com", "edge-node-1", "sess-1", "agent-1", "ask", "main", int64(2), "key-1", nil, "up-req-1",
			))

		list, err := repo.ListErrorLogs(context.Background(), &service.OpsErrorLogFilter{Page: 1, PageSize: 20})
		require.NoError(t, err)
		require.Len(t, list.Errors, 1)
		require.Equal(t, "edge.example.com", list.Errors[0].IngressHost)
		require.Equal(t, "edge-node-1", list.Errors[0].IngressNode)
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
				int64(2), "sdk/1.0", "direct.example.com", "direct-node-1", "sess-2", "agent-2", "tool", "subagent",
				int64(1), int64(2), int64(3), int64(4), int64(5),
				"sk-test1", "key-1", nil, "up-req-1",
			))

		detail, err := repo.GetErrorLogByID(context.Background(), 101)
		require.NoError(t, err)
		require.Equal(t, "direct.example.com", detail.IngressHost)
		require.Equal(t, "direct-node-1", detail.IngressNode)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
