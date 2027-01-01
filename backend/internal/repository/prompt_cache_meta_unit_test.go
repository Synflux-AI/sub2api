//go:build unit

package repository

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestPrepareUsageLogInsert_PromptCacheMetaArgWiring(t *testing.T) {
	source := service.PromptCacheKeySourceClient
	hash := "0123456789abcdef"
	retention := "in_memory"
	prepared := prepareUsageLogInsert(&service.UsageLog{
		UserID:               1,
		APIKeyID:             2,
		AccountID:            3,
		RequestID:            "client:prompt-cache",
		Model:                "gpt-5.4",
		PromptCacheKeySource: &source,
		PromptCacheKeyHash:   &hash,
		PromptCacheRetention: &retention,
		CreatedAt:            time.Now().UTC(),
	})
	require.Len(t, prepared.args, len(usageLogInsertArgTypes))

	// 尾序：..., content_initiator, prompt_cache_key_source, prompt_cache_key_hash, prompt_cache_retention, created_at。
	n := len(prepared.args)
	sourceIdx, hashIdx, retentionIdx := n-4, n-3, n-2
	require.Equal(t, "text", usageLogInsertArgTypes[sourceIdx])
	require.Equal(t, "text", usageLogInsertArgTypes[hashIdx])
	require.Equal(t, "text", usageLogInsertArgTypes[retentionIdx])
	require.Equal(t, sql.NullString{String: source, Valid: true}, prepared.args[sourceIdx])
	require.Equal(t, sql.NullString{String: hash, Valid: true}, prepared.args[hashIdx])
	require.Equal(t, sql.NullString{String: retention, Valid: true}, prepared.args[retentionIdx])

	absent := prepareUsageLogInsert(&service.UsageLog{
		UserID:    1,
		APIKeyID:  2,
		RequestID: "client:prompt-cache-absent",
		Model:     "gpt-5.4",
		CreatedAt: time.Now().UTC(),
	})
	require.Equal(t, sql.NullString{}, absent.args[sourceIdx])
	require.Equal(t, sql.NullString{}, absent.args[hashIdx])
	require.Equal(t, sql.NullString{}, absent.args[retentionIdx])

	empty := ""
	blank := prepareUsageLogInsert(&service.UsageLog{
		UserID:               1,
		APIKeyID:             2,
		RequestID:            "client:prompt-cache-blank",
		Model:                "gpt-5.4",
		PromptCacheKeySource: &empty,
		PromptCacheKeyHash:   &empty,
		PromptCacheRetention: &empty,
		CreatedAt:            time.Now().UTC(),
	})
	require.Equal(t, sql.NullString{}, blank.args[sourceIdx])
	require.Equal(t, sql.NullString{}, blank.args[hashIdx])
	require.Equal(t, sql.NullString{}, blank.args[retentionIdx])

	key := usageLogBatchKey(prepared.requestID, 2)
	batchQuery, batchArgs := buildUsageLogBatchInsertQuery([]string{key}, map[string]usageLogInsertPrepared{key: prepared})
	bestEffortQuery, bestEffortArgs := buildUsageLogBestEffortInsertQuery([]usageLogInsertPrepared{prepared})
	for _, col := range []string{"prompt_cache_key_source", "prompt_cache_key_hash", "prompt_cache_retention"} {
		require.Contains(t, usageLogSelectColumns, col)
		require.GreaterOrEqual(t, strings.Count(batchQuery, col), 3, "batch INSERT must include %s", col)
		require.GreaterOrEqual(t, strings.Count(bestEffortQuery, col), 3, "best-effort INSERT must include %s", col)
	}
	require.Len(t, batchArgs, len(prepared.args)+1)
	require.Len(t, bestEffortArgs, len(prepared.args))
}

func TestScanUsageLog_PromptCacheMeta(t *testing.T) {
	sourceIdx := usageLogSelectColumnIndex(t, "prompt_cache_key_source")
	hashIdx := usageLogSelectColumnIndex(t, "prompt_cache_key_hash")
	retentionIdx := usageLogSelectColumnIndex(t, "prompt_cache_retention")

	log, err := scanUsageLog(namedColumnScannerStub{overrides: map[int]any{
		sourceIdx:    sql.NullString{Valid: true, String: service.PromptCacheKeySourceAutoSticky},
		hashIdx:      sql.NullString{Valid: true, String: "abcdef0123456789"},
		retentionIdx: sql.NullString{Valid: true, String: "24h"},
	}})
	require.NoError(t, err)
	require.NotNil(t, log.PromptCacheKeySource)
	require.Equal(t, service.PromptCacheKeySourceAutoSticky, *log.PromptCacheKeySource)
	require.NotNil(t, log.PromptCacheKeyHash)
	require.Equal(t, "abcdef0123456789", *log.PromptCacheKeyHash)
	require.NotNil(t, log.PromptCacheRetention)
	require.Equal(t, "24h", *log.PromptCacheRetention)

	legacy, err := scanUsageLog(namedColumnScannerStub{})
	require.NoError(t, err)
	require.Nil(t, legacy.PromptCacheKeySource)
	require.Nil(t, legacy.PromptCacheKeyHash)
	require.Nil(t, legacy.PromptCacheRetention)
}
