package service

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func (c *contentModerationTestHashCache) StartSessionCooldown(_ context.Context, key string, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cooldowns == nil {
		c.cooldowns = make(map[string]time.Duration)
	}
	c.cooldowns[key] = ttl
	return nil
}

func (c *contentModerationTestHashCache) SessionCoolingDown(_ context.Context, key string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cooldowns[key] > 0, nil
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
			in := ContentModerationCheckInput{APIKeyID: 7, UserID: 3, Protocol: tc.protocol, ClientSessionID: ExtractClientSessionID(c), Body: []byte(tc.first)}
			svc.CooldownUpstreamSession(ctx, in)
			require.Equal(t, time.Hour, cache.cooldowns[moderationSessionKey(7, in.ClientSessionID, in.Body)])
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
			svc.CooldownUpstreamSession(ctx, in)
			require.Empty(t, cache.cooldowns)
			require.NoError(t, cache.StartSessionCooldown(ctx, moderationSessionKey(1, "abc", nil), time.Hour))
			d, err := svc.Check(ctx, in)
			require.NoError(t, err)
			require.True(t, d.Allowed)
		})
	}
}
