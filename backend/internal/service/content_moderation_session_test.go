package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func (c *contentModerationTestHashCache) StartSessionCooldown(_ context.Context, key string, ttl time.Duration, meta *SessionCooldownMetadata) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cooldowns == nil {
		c.cooldowns = make(map[string]time.Duration)
	}
	if c.cooldownMeta == nil {
		c.cooldownMeta = make(map[string]*SessionCooldownMetadata)
	}
	if c.cooldowns[key] > 0 {
		return nil
	}
	c.cooldowns[key] = ttl
	if meta != nil {
		cp := *meta
		c.cooldownMeta[key] = &cp
	}
	return nil
}

func (c *contentModerationTestHashCache) SessionCoolingDown(_ context.Context, key string) (bool, *SessionCooldownMetadata, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cooldowns[key] <= 0 {
		return false, nil, nil
	}
	if meta := c.cooldownMeta[key]; meta != nil {
		cp := *meta
		return true, &cp, nil
	}
	return true, nil, nil
}

func sessionTestService(t *testing.T, cfg *ContentModerationConfig, risk, allowlist string) (*ContentModerationService, *contentModerationTestHashCache, *contentModerationTestRepo) {
	t.Helper()
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	repo := &contentModerationTestRepo{}
	cache := &contentModerationTestHashCache{}
	svc := NewContentModerationService(&contentModerationTestSettingRepo{values: map[string]string{
		SettingKeyRiskControlEnabled: risk, SettingKeyContentModerationConfig: string(raw), SettingKeyCyberPolicyUserAllowlist: allowlist,
	}}, repo, cache, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)
	return svc, cache, repo
}

func TestModerationSessionConfig(t *testing.T) {
	cfg, err := parseContentModerationConfig("{}")
	require.NoError(t, err)
	require.False(t, cfg.SessionCooldownEnabled)
	require.Equal(t, 3600, cfg.SessionCooldownTTLSeconds)
	svc, _, _ := sessionTestService(t, cfg, "true", "")
	enabled := true
	for _, ttl := range []int{-1, 0, 86401, 1, 86400} {
		view, err := svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{SessionCooldownEnabled: &enabled, SessionCooldownTTLSeconds: &ttl})
		if ttl < 1 || ttl > 86400 {
			require.Error(t, err)
			continue
		}
		require.NoError(t, err)
		require.True(t, view.SessionCooldownEnabled)
		require.Equal(t, ttl, view.SessionCooldownTTLSeconds)
	}
}

func TestModerationSessionUpstream(t *testing.T) {
	ctx := context.Background()
	cfg := defaultContentModerationConfig()
	cfg.SessionCooldownEnabled = true
	for _, tc := range []struct{ name, header, protocol, first, next string }{
		{"responses", "Session_ID", ContentModerationProtocolOpenAIResponses, `{"input":"one"}`, `{"input":"two"}`},
		{"chat", "Conversation_ID", ContentModerationProtocolOpenAIChat, `{}`, `{}`},
		{"messages", "X-Claude-Code-Session-Id", ContentModerationProtocolAnthropicMessages, `{}`, `{}`},
		{"ws", "Session_ID", ContentModerationProtocolOpenAIResponses, `{"type":"response.create","response":{"input":"A"}}`, `{"type":"response.create","input":"B"}`},
		{"ws prefix", "", ContentModerationProtocolOpenAIResponses, `{"type":"response.create","response":{"input":"hello"}}`, `{"input":[{"role":"user","content":[{"type":"input_text","text":"hello"}]},{"role":"user","content":"again"}]}`},
		{"cache", "", ContentModerationProtocolOpenAIResponses, `{"prompt_cache_key":"abc","input":"hello"}`, `{"type":"response.create","response":{"prompt_cache_key":"abc","input":[{"role":"user","content":"hello"},{"role":"user","content":"next"}]}}`},
		{"previous", "", ContentModerationProtocolOpenAIResponses, `{"previous_response_id":"resp_1"}`, `{"previous_response_id":"resp_1","input":"next"}`},
		{"metadata", "", ContentModerationProtocolAnthropicMessages, `{"metadata":{"user_id":"{\"device_id\":\"a\",\"session_id\":\"session-1\"}"}}`, `{"metadata":{"user_id":"{\"device_id\":\"b\",\"session_id\":\"session-1\"}"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, cache, _ := sessionTestService(t, cfg, "true", "")
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/", nil)
			if tc.header != "" {
				c.Request.Header.Set(tc.header, "test-session")
				require.Equal(t, "test-session", ExtractClientSessionID(c))
			}
			in := ContentModerationCheckInput{APIKeyID: 7, UserID: 3, TraceID: "trace-up-" + tc.name, RequestID: "req-up-" + tc.name, Protocol: tc.protocol, ClientSessionID: ExtractClientSessionID(c), Body: []byte(tc.first)}
			sessionKey := svc.CooldownUpstreamSession(ctx, in)
			expectedKey := moderationSessionKey(7, in.ClientSessionID, in.Body)
			require.Equal(t, expectedKey, sessionKey)
			require.Equal(t, time.Hour, cache.cooldowns[expectedKey])
			meta := cache.cooldownMeta[expectedKey]
			require.NotNil(t, meta)
			require.Equal(t, expectedKey, meta.SessionKey)
			require.Equal(t, "trace-up-"+tc.name, meta.SourceTraceID)
			require.Equal(t, "req-up-"+tc.name, meta.SourceRequestID)
			require.Equal(t, "upstream_block", meta.SourceAction)
			require.Equal(t, "content_policy", meta.SourceCategory)
			require.NotEmpty(t, meta.SourceAt)
			in.Body = []byte(tc.next)
			d, err := svc.Check(ctx, in)
			require.NoError(t, err)
			require.True(t, d.Blocked)
			require.Equal(t, ContentModerationActionSessionBlock, d.Action)
			in.APIKeyID++
			d, err = svc.Check(ctx, in)
			require.NoError(t, err)
			require.True(t, d.Allowed)
		})
	}
}

func TestModerationSessionSharedIdentifiers(t *testing.T) {
	for _, field := range []string{`"prompt_cache_key":"shared"`, `"metadata":{"user_id":"shared"}`} {
		key := func(content string) string {
			return moderationSessionKey(7, "", []byte(`{`+field+`,"messages":[{"role":"user","content":`+content+`}]}`))
		}
		require.NotEmpty(t, key(`"alice"`))
		require.NotEqual(t, key(`"alice"`), key(`"bob"`))
		require.Empty(t, key(`[{"type":"image","source":{"data":"abc"}}]`))
		require.Empty(t, key(`" "`))
	}
	require.NotEqual(t, moderationSessionKey(7, "", []byte(`{"prompt_cache_key":"a","input":"hello"}`)), moderationSessionKey(7, "", []byte(`{"prompt_cache_key":"b","input":"hello"}`)))
	require.Equal(t, moderationSessionKey(7, "resp_1", nil), moderationSessionKey(7, "", []byte(`{"previous_response_id":"resp_1","prompt_cache_key":"shared"}`)))
}

func TestModerationSessionPreBlock(t *testing.T) {
	cfg := defaultContentModerationConfig()
	cfg.Enabled = true
	cfg.SessionCooldownEnabled = true
	cfg.Mode = ContentModerationModePreBlock
	cfg.KeywordBlockingMode = ContentModerationKeywordModeKeywordOnly
	cfg.BlockedKeywords = []string{"forbidden"}
	svc, _, repo := sessionTestService(t, cfg, "true", "")
	ctx := context.Background()
	check := func(body string) *ContentModerationDecision {
		d, err := svc.Check(ctx, ContentModerationCheckInput{APIKeyID: 1, UserID: 2, Protocol: ContentModerationProtocolAnthropicMessages, Body: []byte(body)})
		require.NoError(t, err)
		return d
	}
	require.Equal(t, ContentModerationActionKeywordBlock, check(`{"system":"shared","messages":[{"role":"user","content":"forbidden"}]}`).Action)
	for range 3 {
		require.Equal(t, ContentModerationActionSessionBlock, check(`{"system":"shared","messages":[{"role":"user","content":"forbidden"},{"role":"assistant","content":"no"},{"role":"user","content":"again"}]}`).Action)
	}
	require.EqualValues(t, 4, svc.preBlockChecked.Load())
	require.EqualValues(t, 4, svc.preBlockBlocked.Load())
	require.Zero(t, svc.preBlockAllowed.Load())
	require.True(t, check(`{"system":"shared","messages":[{"role":"user","content":"other"}]}`).Allowed)
	requireContentModerationLogCount(t, repo, 4)
	// 模拟数据库写入时自动填充的创建时间。
	repo.mu.Lock()
	for i := range repo.logs {
		repo.logs[i].CreatedAt = time.Now()
	}
	repo.mu.Unlock()
	n, _, err := repo.CountFlaggedByUserSince(ctx, 2, time.Time{}, false, "")
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

func TestModerationSessionExemptions(t *testing.T) {
	for _, body := range []string{`{"system":"shared"}`, `{"messages":[{"role":"system","content":"common"},{"role":"user","content":" "}]}`, `{"input":[{"role":"assistant","content":"response"}]}`, `{"messages":[{"role":"user","content":[{"type":"tool_result","content":"result"}]}]}`} {
		require.Empty(t, moderationSessionKey(1, "", []byte(body)))
	}
	ctx := context.Background()
	for _, reason := range []string{"disabled", "global", "excluded", "log_only", "scope"} {
		t.Run(reason, func(t *testing.T) {
			cfg := defaultContentModerationConfig()
			cfg.SessionCooldownEnabled = reason != "disabled"
			risk, allowlist := "true", ""
			switch reason {
			case "global":
				risk = "false"
			case "excluded":
				cfg.ExcludedUserIDs = []int64{3}
			case "log_only":
				allowlist = "3"
			case "scope":
				cfg.AllGroups = false
				cfg.GroupIDs = []int64{55}
			}
			svc, cache, _ := sessionTestService(t, cfg, risk, allowlist)
			in := ContentModerationCheckInput{APIKeyID: 1, UserID: 3, ClientSessionID: "abc"}
			require.Empty(t, svc.CooldownUpstreamSession(ctx, in))
			require.Empty(t, cache.cooldowns)
			require.NoError(t, cache.StartSessionCooldown(ctx, moderationSessionKey(1, "abc", nil), time.Hour, nil))
			d, err := svc.Check(ctx, in)
			require.NoError(t, err)
			require.True(t, d.Allowed)
		})
	}
}

func TestResolveModerationSessionMatchByAndExplicitSessionID(t *testing.T) {
	cases := []struct {
		name      string
		header    string
		body      string
		matchBy   string
		sessionID string
	}{
		{"header", "sess-header", `{"session_id":"sess-body"}`, "header", "sess-header"},
		{"header_bad_ctrl", "sess\nbad", `{"session_id":"sess-body"}`, "header", ""},
		{"header_too_long", strings.Repeat("a", maxPersistedSessionIDLength+1), `{}`, "header", ""},
		{"body_session", "", `{"session_id":"sess-body"}`, "body_session", "sess-body"},
		{"metadata_user_id", "", `{"metadata":{"user_id":"{\"device_id\":\"d\",\"session_id\":\"sess-meta\"}"}}`, "metadata_user_id", "sess-meta"},
		{"prompt_cache_user_text", "", `{"prompt_cache_key":"shared-pck","messages":[{"role":"user","content":"sensitive text"}]}`, "prompt_cache_user_text", ""},
		{"first_user_text", "", `{"messages":[{"role":"user","content":"first user text"}]}`, "first_user_text", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			match := resolveModerationSession(9, tc.header, []byte(tc.body))
			require.Equal(t, moderationSessionKey(9, tc.header, []byte(tc.body)), match.Key)
			require.NotEmpty(t, match.Key)
			require.Equal(t, tc.matchBy, match.MatchBy)
			require.Equal(t, tc.sessionID, match.ExplicitSessionID)
		})
	}
}

func TestModerationSessionPreBlockTraceabilityAndLegacyHit(t *testing.T) {
	ctx := context.Background()
	fixedNow := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)

	t.Run("keyword_block", func(t *testing.T) {
		cfg := defaultContentModerationConfig()
		cfg.Enabled = true
		cfg.SessionCooldownEnabled = true
		cfg.Mode = ContentModerationModePreBlock
		cfg.KeywordBlockingMode = ContentModerationKeywordModeKeywordOnly
		cfg.BlockedKeywords = []string{"forbidden"}
		svc, cache, repo := sessionTestService(t, cfg, "true", "")
		svc.nowFn = func() time.Time { return fixedNow }

		firstBody := []byte(`{"messages":[{"role":"user","content":"forbidden"}]}`)
		expectedKey := moderationSessionKey(1, "", firstBody)
		d, err := svc.Check(ctx, ContentModerationCheckInput{APIKeyID: 1, UserID: 2, TraceID: "trace-kw-src", RequestID: "req-kw-src", Protocol: ContentModerationProtocolAnthropicMessages, Body: firstBody})
		require.NoError(t, err)
		require.Equal(t, ContentModerationActionKeywordBlock, d.Action)
		require.Equal(t, "trace-kw-src", cache.cooldownMeta[expectedKey].SourceTraceID)
		require.Equal(t, "keyword_block", cache.cooldownMeta[expectedKey].SourceAction)
		require.Equal(t, "keyword", cache.cooldownMeta[expectedKey].SourceCategory)
		require.Equal(t, "first_user_text", cache.cooldownMeta[expectedKey].MatchBy)
		require.Empty(t, cache.cooldownMeta[expectedKey].SessionID)
		require.Equal(t, fixedNow.Format(time.RFC3339Nano), cache.cooldownMeta[expectedKey].SourceAt)

		nextBody := []byte(`{"messages":[{"role":"user","content":"forbidden"},{"role":"user","content":"retry"}]}`)
		d, err = svc.Check(ctx, ContentModerationCheckInput{APIKeyID: 1, UserID: 2, TraceID: "trace-kw-hit", RequestID: "req-kw-hit", Protocol: ContentModerationProtocolAnthropicMessages, Body: nextBody})
		require.NoError(t, err)
		require.Equal(t, ContentModerationActionSessionBlock, d.Action)

		logs := requireContentModerationLogCount(t, repo, 2)
		var srcLog, hitLog ContentModerationLog
		for _, l := range logs {
			switch l.Action {
			case ContentModerationActionKeywordBlock:
				srcLog = l
			case ContentModerationActionSessionBlock:
				hitLog = l
			}
		}
		require.Equal(t, expectedKey, srcLog.SessionKey)
		require.Equal(t, "trace-kw-src", srcLog.TraceID)
		require.Equal(t, expectedKey, hitLog.SessionKey)
		require.Equal(t, "trace-kw-hit", hitLog.TraceID)
		require.NotNil(t, hitLog.EngineMeta)
		require.NotNil(t, hitLog.EngineMeta.SessionCooldown)
		require.Equal(t, &SessionCooldownMetadata{
			SessionKey:      expectedKey,
			MatchBy:         "first_user_text",
			SourceTraceID:   "trace-kw-src",
			SourceRequestID: "req-kw-src",
			SourceAction:    "keyword_block",
			SourceCategory:  "keyword",
			SourceAt:        fixedNow.Format(time.RFC3339Nano),
		}, hitLog.EngineMeta.SessionCooldown)
	})

	t.Run("hash_block", func(t *testing.T) {
		cfg := defaultContentModerationConfig()
		cfg.Enabled = true
		cfg.SessionCooldownEnabled = true
		cfg.PreHashCheckEnabled = true
		cfg.Mode = ContentModerationModePreBlock
		cfg.KeywordBlockingMode = ContentModerationKeywordModeAPIOnly
		svc, cache, repo := sessionTestService(t, cfg, "true", "")
		svc.nowFn = func() time.Time { return fixedNow }

		body := []byte(`{"session_id":"sess-hash","messages":[{"role":"user","content":"blocked-text"}]}`)
		content := ContentModerationInput{Text: "blocked-text"}
		content.Normalize()
		require.NoError(t, cache.RecordFlaggedInputHash(ctx, content.Hash()))

		expectedKey := moderationSessionKey(1, "", body)
		d, err := svc.Check(ctx, ContentModerationCheckInput{APIKeyID: 1, UserID: 2, TraceID: "trace-hash-src", RequestID: "req-hash-src", Protocol: ContentModerationProtocolAnthropicMessages, Body: body})
		require.NoError(t, err)
		require.Equal(t, ContentModerationActionHashBlock, d.Action)
		require.Equal(t, "trace-hash-src", cache.cooldownMeta[expectedKey].SourceTraceID)
		require.Equal(t, "hash_block", cache.cooldownMeta[expectedKey].SourceAction)
		require.Equal(t, "hash", cache.cooldownMeta[expectedKey].SourceCategory)
		require.Equal(t, "body_session", cache.cooldownMeta[expectedKey].MatchBy)
		require.Equal(t, "sess-hash", cache.cooldownMeta[expectedKey].SessionID)

		d, err = svc.Check(ctx, ContentModerationCheckInput{APIKeyID: 1, UserID: 2, TraceID: "trace-hash-hit", RequestID: "req-hash-hit", ClientSessionID: "sess-hash", Protocol: ContentModerationProtocolAnthropicMessages, Body: []byte(`{"messages":[{"role":"user","content":"later"}]}`)})
		require.NoError(t, err)
		require.Equal(t, ContentModerationActionSessionBlock, d.Action)

		logs := requireContentModerationLogCount(t, repo, 2)
		var srcLog, hitLog ContentModerationLog
		for _, l := range logs {
			switch l.Action {
			case ContentModerationActionHashBlock:
				srcLog = l
			case ContentModerationActionSessionBlock:
				hitLog = l
			}
		}
		require.Equal(t, expectedKey, srcLog.SessionKey)
		require.Equal(t, "trace-hash-src", srcLog.TraceID)
		require.Equal(t, expectedKey, hitLog.SessionKey)
		require.Equal(t, "header", hitLog.EngineMeta.SessionCooldown.MatchBy)
		require.Equal(t, "trace-hash-src", hitLog.EngineMeta.SessionCooldown.SourceTraceID)
		require.Equal(t, "sess-hash", hitLog.EngineMeta.SessionCooldown.SessionID)
	})

	t.Run("api_block", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model":"omni-moderation-latest","results":[{"flagged":true,"categories":{"sexual":true},"category_scores":{"sexual":0.99}}]}`))
		}))
		defer server.Close()

		cfg := defaultContentModerationConfig()
		cfg.Enabled = true
		cfg.SessionCooldownEnabled = true
		cfg.Mode = ContentModerationModePreBlock
		cfg.KeywordBlockingMode = ContentModerationKeywordModeAPIOnly
		cfg.BaseURL = server.URL
		cfg.APIKeys = []string{"test-key"}
		svc, cache, repo := sessionTestService(t, cfg, "true", "")
		svc.httpClient = server.Client()
		svc.nowFn = func() time.Time { return fixedNow }

		body := []byte(`{"messages":[{"role":"user","content":"api-flagged"}]}`)
		expectedKey := moderationSessionKey(1, "sess-api", body)
		d, err := svc.Check(ctx, ContentModerationCheckInput{APIKeyID: 1, UserID: 2, TraceID: "trace-api-src", RequestID: "req-api-src", ClientSessionID: "sess-api", Protocol: ContentModerationProtocolAnthropicMessages, Body: body})
		require.NoError(t, err)
		require.Equal(t, ContentModerationActionBlock, d.Action)
		require.Equal(t, "trace-api-src", cache.cooldownMeta[expectedKey].SourceTraceID)
		require.Equal(t, "block", cache.cooldownMeta[expectedKey].SourceAction)
		require.Equal(t, "sexual", cache.cooldownMeta[expectedKey].SourceCategory)

		d, err = svc.Check(ctx, ContentModerationCheckInput{APIKeyID: 1, UserID: 2, TraceID: "trace-api-hit", RequestID: "req-api-hit", ClientSessionID: "sess-api", Protocol: ContentModerationProtocolAnthropicMessages, Body: body})
		require.NoError(t, err)
		require.Equal(t, ContentModerationActionSessionBlock, d.Action)

		logs := requireContentModerationLogCount(t, repo, 2)
		var srcLog, hitLog ContentModerationLog
		for _, l := range logs {
			switch l.Action {
			case ContentModerationActionBlock:
				srcLog = l
			case ContentModerationActionSessionBlock:
				hitLog = l
			}
		}
		require.Equal(t, expectedKey, srcLog.SessionKey)
		require.Equal(t, "trace-api-src", srcLog.TraceID)
		require.Equal(t, expectedKey, hitLog.SessionKey)
		require.Equal(t, "trace-api-src", hitLog.EngineMeta.SessionCooldown.SourceTraceID)
		require.Equal(t, "block", hitLog.EngineMeta.SessionCooldown.SourceAction)
		require.Equal(t, "sexual", hitLog.EngineMeta.SessionCooldown.SourceCategory)
	})

	t.Run("legacy_hit_without_metadata", func(t *testing.T) {
		cfg := defaultContentModerationConfig()
		cfg.SessionCooldownEnabled = true
		svc, cache, repo := sessionTestService(t, cfg, "true", "")
		body := []byte(`{"messages":[{"role":"user","content":"legacy-text"}]}`)
		expectedKey := moderationSessionKey(1, "", body)
		require.NoError(t, cache.StartSessionCooldown(ctx, expectedKey, time.Hour, nil))

		d, err := svc.Check(ctx, ContentModerationCheckInput{APIKeyID: 1, UserID: 2, TraceID: "trace-legacy", Protocol: ContentModerationProtocolAnthropicMessages, Body: body})
		require.NoError(t, err)
		require.Equal(t, ContentModerationActionSessionBlock, d.Action)
		logs := requireContentModerationLogCount(t, repo, 1)
		require.Equal(t, expectedKey, logs[0].SessionKey)
		require.Equal(t, &SessionCooldownMetadata{SessionKey: expectedKey, MatchBy: "first_user_text"}, logs[0].EngineMeta.SessionCooldown)
	})

	t.Run("upstream_cooldown_and_record_share_key_and_trace", func(t *testing.T) {
		cfg := defaultContentModerationConfig()
		cfg.SessionCooldownEnabled = true
		svc, cache, repo := sessionTestService(t, cfg, "true", "")
		svc.nowFn = func() time.Time { return fixedNow }

		in := ContentModerationCheckInput{APIKeyID: 5, UserID: 9, TraceID: "trace-upstream-1", RequestID: "req-upstream-1", ClientSessionID: "sess-up"}
		sessionKey := svc.CooldownUpstreamSession(ctx, in)
		require.NotEmpty(t, sessionKey)
		svc.RecordCyberPolicyEvent(ctx, CyberPolicyRecordInput{
			ContentBlocked: true,
			TraceID:        "trace-upstream-1",
			SessionKey:     sessionKey,
			RequestID:      "req-upstream-1",
			UserID:         9,
			APIKeyID:       5,
		})
		logs := requireContentModerationLogCount(t, repo, 1)
		require.Equal(t, sessionKey, logs[0].SessionKey)
		require.Equal(t, "trace-upstream-1", logs[0].TraceID)
		require.Equal(t, sessionKey, cache.cooldownMeta[sessionKey].SessionKey)
		require.Equal(t, "trace-upstream-1", cache.cooldownMeta[sessionKey].SourceTraceID)
	})
}

func TestModerationSessionPreBlockTiering(t *testing.T) {
	ctx := context.Background()

	runCase := func(t *testing.T, scores map[string]float64, thresholds map[string]float64, expectCooldown bool) {
		t.Helper()
		first := true
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			respScores := scores
			respFlagged := true
			if !first {
				respScores = map[string]float64{"sexual": 0.01}
				respFlagged = false
			}
			first = false
			_ = json.NewEncoder(w).Encode(moderationAPIResponse{
				Model: "omni-moderation-latest",
				Results: []moderationAPIResult{{
					Flagged:        respFlagged,
					CategoryScores: respScores,
				}},
			})
		}))
		defer server.Close()

		cfg := defaultContentModerationConfig()
		cfg.Enabled = true
		cfg.SessionCooldownEnabled = true
		cfg.Mode = ContentModerationModePreBlock
		cfg.KeywordBlockingMode = ContentModerationKeywordModeAPIOnly
		cfg.BaseURL = server.URL
		cfg.APIKeys = []string{"test-key"}
		if thresholds != nil {
			cfg.Thresholds = thresholds
		}
		svc, cache, _ := sessionTestService(t, cfg, "true", "")
		svc.httpClient = server.Client()

		body := []byte(`{"messages":[{"role":"user","content":"turn-one"}]}`)
		d, err := svc.Check(ctx, ContentModerationCheckInput{
			APIKeyID:        1,
			UserID:          2,
			ClientSessionID: "sess-tier",
			Protocol:        ContentModerationProtocolAnthropicMessages,
			Body:            body,
		})
		require.NoError(t, err)
		require.True(t, d.Blocked)
		require.Equal(t, ContentModerationActionBlock, d.Action)

		expectedKey := moderationSessionKey(1, "sess-tier", body)
		nextDecision, err := svc.Check(ctx, ContentModerationCheckInput{
			APIKeyID:        1,
			UserID:          2,
			ClientSessionID: "sess-tier",
			Protocol:        ContentModerationProtocolAnthropicMessages,
			Body:            []byte(`{"messages":[{"role":"user","content":"turn-two-clean"}]}`),
		})
		require.NoError(t, err)
		if expectCooldown {
			require.NotZero(t, cache.cooldowns[expectedKey])
			require.True(t, nextDecision.Blocked)
			require.Equal(t, ContentModerationActionSessionBlock, nextDecision.Action)
		} else {
			require.Zero(t, cache.cooldowns[expectedKey])
			require.True(t, nextDecision.Allowed)
		}
	}

	t.Run("borderline sexual does not start cooldown", func(t *testing.T) {
		runCase(t, map[string]float64{"sexual": 0.94}, map[string]float64{"sexual": 0.94}, false)
	})
	t.Run("high confidence sexual starts cooldown", func(t *testing.T) {
		runCase(t, map[string]float64{"sexual": 0.98}, map[string]float64{"sexual": 0.88}, true)
	})
	t.Run("borderline severe does not start cooldown", func(t *testing.T) {
		runCase(t, map[string]float64{"sexual/minors": 0.92}, map[string]float64{"sexual/minors": 0.92}, false)
	})
	t.Run("severe with margin starts cooldown", func(t *testing.T) {
		runCase(t, map[string]float64{"sexual/minors": 0.95}, map[string]float64{"sexual/minors": 0.90}, true)
		runCase(t, map[string]float64{"self-harm/instructions": 0.96}, map[string]float64{"self-harm/instructions": 0.90}, true)
	})
}
