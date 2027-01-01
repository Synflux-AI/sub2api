package repository

import (
	"context"
	"database/sql/driver"
	"regexp"
	"strings"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestModerationSessionCooldownExpires(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	cache := NewContentModerationHashCache(client)
	ctx := context.Background()
	wantMeta := &service.SessionCooldownMetadata{
		SessionKey:      "a",
		MatchBy:         "header",
		SourceTraceID:   "trace-a",
		SourceRequestID: "req-a",
		SourceAction:    "keyword_block",
		SourceCategory:  "keyword",
		SourceAt:        "2026-12-31T10:00:00Z",
		SessionID:       "sess-a",
	}
	require.NoError(t, cache.StartSessionCooldown(ctx, "a", time.Hour, wantMeta))
	server.FastForward(59 * time.Minute)
	require.NoError(t, cache.StartSessionCooldown(ctx, "a", time.Hour, &service.SessionCooldownMetadata{SourceTraceID: "should-not-overwrite"}))
	hit, gotMeta, err := cache.SessionCoolingDown(ctx, "a")
	require.NoError(t, err)
	require.True(t, hit)
	require.Equal(t, wantMeta, gotMeta)
	server.FastForward(time.Minute)
	hit, gotMeta, err = cache.SessionCoolingDown(ctx, "a")
	require.NoError(t, err)
	require.False(t, hit)
	require.Nil(t, gotMeta)

	// Legacy "1" and malformed JSON must stay hit-with-nil-metadata.
	for name, raw := range map[string]string{"legacy": "1", "invalid_json": "{broken"} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, server.Set(cooldownPrefix+name, raw))
			hit, meta, err := cache.SessionCoolingDown(ctx, name)
			require.NoError(t, err)
			require.True(t, hit)
			require.Nil(t, meta)
		})
	}
}

func TestModerationKeyBanTransaction(t *testing.T) {
	for _, tc := range []struct {
		role      string
		others    int
		scope     string
		threshold int
	}{
		{service.RoleUser, 1, "api_key", 3}, {service.RoleUser, 2, "user", 3}, {service.RoleAdmin, 2, "api_key", 3}, {service.RoleUser, 2, "api_key", 0},
	} {
		db, m, err := sqlmock.New()
		require.NoError(t, err)
		repo := NewContentModerationRepository(db)
		uid, kid := int64(8), int64(12)
		l := &service.ContentModerationLog{UserID: &uid, APIKeyID: &kid, Action: "block", Flagged: true}
		cfg := &service.ContentModerationConfig{AutoBanEnabled: true, BanThreshold: 10, BurstBanThreshold: 5, SevereBanThreshold: 2, MultiKeyEscalationThreshold: tc.threshold}
		m.ExpectBegin()
		m.ExpectQuery("SELECT role,status FROM users").WithArgs(uid).WillReturnRows(sqlmock.NewRows([]string{"role", "status"}).AddRow(tc.role, service.StatusActive))
		m.ExpectQuery("INSERT INTO content_moderation_logs").WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(1, time.Now()))
		m.ExpectQuery(regexp.QuoteMeta("action NOT IN ('hash_block', 'session_block', 'image_safety', 'response_model_mismatch')")).WithArgs(uid, kid, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), false).WillReturnRows(sqlmock.NewRows([]string{"id", "name", "total", "burst", "severe", "reason", "at"}).AddRow(kid, "test", 5, 5, 0, "", nil))
		m.ExpectQuery("UPDATE api_keys SET status='inactive'").WithArgs(kid, uid, "burst").WillReturnRows(sqlmock.NewRows([]string{"key"}).AddRow("test-key"))
		if tc.role != service.RoleAdmin && tc.threshold > 0 {
			m.ExpectQuery("SELECT COUNT.*DISTINCT api_key_id").WithArgs(uid, kid, sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(tc.others))
		}
		if tc.scope == "user" {
			m.ExpectExec("UPDATE users").WithArgs(uid, service.StatusDisabled).WillReturnResult(sqlmock.NewResult(0, 1))
			m.ExpectExec("UPDATE mcp_oauth_grants").WillReturnResult(sqlmock.NewResult(0, 1))
		}
		m.ExpectExec("UPDATE content_moderation_logs").WithArgs(1, 5, true, tc.scope).WillReturnResult(sqlmock.NewResult(0, 1))
		m.ExpectCommit()
		key, err := repo.RecordKeyViolation(context.Background(), cfg, l, false)
		require.NoError(t, err)
		require.Equal(t, "test-key", key)
		require.Equal(t, tc.scope, l.AutoBannedScope)
		if tc.scope == "user" {
			require.Equal(t, "multi_key", l.Trigger.Rule)
			require.Equal(t, 3, l.Trigger.Count)
		} else {
			require.Equal(t, "burst", l.Trigger.Rule)
			require.Equal(t, 5, l.Trigger.Count)
		}
		require.NoError(t, m.ExpectationsWereMet())
		m.ExpectClose()
		require.NoError(t, db.Close())
	}
}

func TestContentModerationUserFilter(t *testing.T) {
	uid, kid := int64(2), int64(5)
	clauses, args := buildContentModerationLogWhere(service.ContentModerationLogFilter{UserID: &uid, APIKeyID: &kid, Result: "blocked", TraceID: "trace_%", SessionKey: "7:abc"})
	require.Contains(t, clauses, "l.user_id = $1")
	require.Contains(t, clauses, "l.api_key_id = $2")
	require.Contains(t, clauses, "l.trace_id = $3")
	require.Contains(t, clauses, "l.session_key = $4")
	require.Equal(t, []any{uid, kid, "trace_%", "7:abc"}, args)
}

func TestContentModerationRepositoryEngineMetaInsert(t *testing.T) {
	for _, meta := range []*service.ContentModerationEngineMeta{nil, {Engine: "typesafe", Model: "jev-fixed", RulesVersion: "rules-v1", SkippedImages: 1}} {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		// 30 个原有列（含 session_key）+ 6 个后置校验列（非后置校验记录写 NULL / false）。
		args := make([]driver.Value, 36)
		for i := range args {
			args[i] = sqlmock.AnyArg()
		}
		if meta == nil {
			args[25] = nil
		} else {
			args[25] = `{"engine":"typesafe","model":"jev-fixed","rules_version":"rules-v1","skipped_images":1}`
		}
		args[28] = "trace-test"
		args[29] = "7:session-hash"
		args[30], args[31], args[32], args[33], args[34], args[35] = nil, nil, nil, nil, nil, false
		mock.ExpectQuery("INSERT INTO content_moderation_logs").WithArgs(args...).WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(1, time.Now()))
		err = NewContentModerationRepository(db).CreateLog(context.Background(), &service.ContentModerationLog{EngineMeta: meta, TraceID: "trace-test", SessionKey: "7:session-hash"})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
		mock.ExpectClose()
		require.NoError(t, db.Close())
	}
}

func TestContentModerationRepositoryEngineMetaRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		meta any
	}{
		{"nil", nil},
		{"typesafe", `{"engine":"typesafe","model":"jev-fixed","rules_version":"rules-v1","skipped_images":1}`},
		{"session_cooldown", `{"engine":"","model":"","rules_version":"","skipped_images":0,"session_cooldown":{"session_key":"7:session-hash","match_by":"header","source_trace_id":"trace-src"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			mock.ExpectQuery("SELECT COUNT").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
			columns := []string{"id", "request_id", "user_id", "user_email", "api_key_id", "api_key_name", "group_id", "group_name", "endpoint", "provider", "model", "mode", "action", "flagged", "highest_category", "highest_score", "category_scores", "threshold_snapshot", "input_excerpt", "upstream_latency_ms", "error", "violation_count", "auto_banned", "email_sent", "status", "queue_delay_ms", "matched_keyword", "created_at", "engine_meta", "auto_banned_scope", "trace_id", "session_key", "upstream_account_id", "account_name", "upstream_sent_model", "upstream_response_model", "check_stage", "bytes_written", "alert"}
			mock.ExpectQuery("SELECT[\\s\\S]*l.engine_meta").WillReturnRows(sqlmock.NewRows(columns).AddRow(1, "req", nil, "", nil, "", nil, "", "/v1/responses", "business", "gpt-model", "observe", "allow", false, "sexual", 0.1, `{"sexual":0.1}`, `{"sexual":0.8}`, "sample", 10, "", 0, false, false, "active", nil, "", time.Now(), tc.meta, "", "trace-test", "7:session-hash", nil, "", "", "", "", nil, false))
			logs, _, err := NewContentModerationRepository(db).ListLogs(context.Background(), service.ContentModerationLogFilter{})
			require.NoError(t, err)
			require.Len(t, logs, 1)
			require.Equal(t, "trace-test", logs[0].TraceID)
			require.Equal(t, "7:session-hash", logs[0].SessionKey)
			require.Equal(t, "gpt-model", logs[0].Model)
			require.Nil(t, logs[0].ResponseModelCheck, "only post-check rows carry the detail")
			switch tc.name {
			case "nil":
				require.Nil(t, logs[0].EngineMeta)
			case "typesafe":
				require.Equal(t, "jev-fixed", logs[0].EngineMeta.Model)
				require.Equal(t, 1, logs[0].EngineMeta.SkippedImages)
				require.Nil(t, logs[0].EngineMeta.SessionCooldown)
			case "session_cooldown":
				require.NotNil(t, logs[0].EngineMeta.SessionCooldown)
				require.Equal(t, "header", logs[0].EngineMeta.SessionCooldown.MatchBy)
				require.Equal(t, "trace-src", logs[0].EngineMeta.SessionCooldown.SourceTraceID)
			}
			require.NoError(t, mock.ExpectationsWereMet())
			mock.ExpectClose()
			require.NoError(t, db.Close())
		})
	}
}

func TestBuildContentModerationLogWhere_BlockedIncludesAllBlockActions(t *testing.T) {
	where, args := buildContentModerationLogWhere(service.ContentModerationLogFilter{Result: "blocked"})

	require.Empty(t, args)
	sql := strings.Join(where, " AND ")
	require.Contains(t, sql, "l.action IN ('block', 'keyword_block', 'hash_block', 'session_block', 'upstream_block', 'cyber_policy', 'image_safety')")
	require.NotContains(t, sql, "l.action = 'block'")
}

func TestBuildContentModerationLogWhere_ErrorExcludesImageSafetyEvidence(t *testing.T) {
	where, args := buildContentModerationLogWhere(service.ContentModerationLogFilter{Result: "error"})

	require.Empty(t, args)
	sql := strings.Join(where, " AND ")
	require.Contains(t, sql, "l.error <> ''")
	require.Contains(t, sql, "l.action NOT IN ('image_safety', 'openai_safety', 'upstream_block', 'cyber_policy', 'claude_safeguard')")
}

func TestContentModerationRepositoryCountFlaggedByUserSince_ExcludesHashBlock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := NewContentModerationRepository(db)
	since := time.Now().Add(-time.Hour)
	mock.ExpectQuery(regexp.QuoteMeta("AND action NOT IN ('hash_block', 'session_block', 'image_safety', 'response_model_mismatch')")).
		WithArgs(int64(1001), since, false, "").
		WillReturnRows(sqlmock.NewRows([]string{"count", "seen"}).AddRow(2, false))

	count, _, err := repo.CountFlaggedByUserSince(context.Background(), 1001, since, false, "")

	require.NoError(t, err)
	require.Equal(t, 2, count)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepositoryCountFlaggedByUserSince_ExcludesCyberPolicyWhenRequested(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := NewContentModerationRepository(db)
	since := time.Now().Add(-time.Hour)
	mock.ExpectQuery(regexp.QuoteMeta("AND ($3::bool IS FALSE OR action NOT IN ('cyber_policy', 'claude_safeguard', 'openai_safety'))")).
		WithArgs(int64(1001), since, true, "").
		WillReturnRows(sqlmock.NewRows([]string{"count", "seen"}).AddRow(3, false))

	count, _, err := repo.CountFlaggedByUserSince(context.Background(), 1001, since, true, "")

	require.NoError(t, err)
	require.Equal(t, 3, count)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepositoryCountFlaggedByUserSince_ExcludesCyberLogOnly(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := NewContentModerationRepository(db)
	since := time.Now().Add(-time.Hour)
	mock.ExpectQuery(regexp.QuoteMeta("AND mode <> 'cyber_log_only'\n  AND mode <> 'risk_control_log_only'")).
		WithArgs(int64(12), since, false, "").
		WillReturnRows(sqlmock.NewRows([]string{"count", "seen"}).AddRow(0, false))
	count, _, err := repo.CountFlaggedByUserSince(context.Background(), 12, since, false, "")
	require.NoError(t, err)
	require.Zero(t, count)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepositoryCountFlaggedByUserSince_ExcludesInvalidPromptCategory(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := NewContentModerationRepository(db)
	since := time.Now().Add(-time.Hour)
	mock.ExpectQuery(regexp.QuoteMeta("AND highest_category <> 'openai_safety:invalid_prompt'")).
		WithArgs(int64(88), since, false, "").
		WillReturnRows(sqlmock.NewRows([]string{"count", "seen"}).AddRow(0, false))
	count, _, err := repo.CountFlaggedByUserSince(context.Background(), 88, since, false, "")
	require.NoError(t, err)
	require.Zero(t, count)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestContentModerationRepositoryResponseModelCheckRoundTrip(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := NewContentModerationRepository(db)
	args := make([]driver.Value, 36)
	for i := range args {
		args[i] = sqlmock.AnyArg()
	}
	args[30], args[31], args[32], args[33], args[34], args[35] = int64(501), "claude-test-opus", "claude-test-haiku", service.ResponseModelCheckStageMidStreamAbort, int64(128), true
	mock.ExpectQuery("INSERT INTO content_moderation_logs").WithArgs(args...).WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(1, time.Now()))
	require.NoError(t, repo.CreateLog(context.Background(), &service.ContentModerationLog{
		Action: service.ContentModerationActionResponseModelMismatch,
		ResponseModelCheck: &service.ContentModerationResponseModelCheck{
			AccountID: 501, SentModel: "claude-test-opus", ResponseModel: "claude-test-haiku",
			Stage: service.ResponseModelCheckStageMidStreamAbort, BytesWritten: 128, Alert: true,
		},
	}))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestBuildContentModerationLogWhere_ResponseModelMismatchIsOwnCategory(t *testing.T) {
	where, _ := buildContentModerationLogWhere(service.ContentModerationLogFilter{Result: "response_model_mismatch"})
	require.Contains(t, strings.Join(where, " AND "), "l.action = 'response_model_mismatch'")
}
