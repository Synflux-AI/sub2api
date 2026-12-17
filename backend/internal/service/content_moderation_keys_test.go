package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestModerationKeyPolicy(t *testing.T) {
	cfg, err := parseContentModerationConfig("")
	require.NoError(t, err)
	require.Equal(t, "api_key", cfg.BanScope)
	require.False(t, cfg.AutoBanEnabled)
	cfg.AutoBanEnabled = true
	legacy, err := parseContentModerationConfig(`{"ban_threshold":7}`)
	require.NoError(t, err)
	require.Equal(t, "user", legacy.BanScope)
	for _, tc := range []struct {
		k      ModerationKeyStat
		reason string
	}{
		{ModerationKeyStat{BurstCount: 4, ViolationCount: 9, SevereCount: 1}, ""},
		{ModerationKeyStat{BurstCount: 5}, "burst"},
		{ModerationKeyStat{ViolationCount: 10}, "cumulative"},
		{ModerationKeyStat{SevereCount: 2}, "severe"},
	} {
		require.Equal(t, tc.reason, tc.k.BanReasonFor(cfg))
	}
	cfg.AutoBanEnabled = false
	require.Empty(t, (ModerationKeyStat{SevereCount: 3}).BanReasonFor(cfg))
}

func TestContentModerationConfigMultiKeyEscalationThreshold(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want int
	}{
		{name: "missing uses default", raw: `{"auto_ban_enabled":true}`, want: 3},
		{name: "explicit zero disables", raw: `{"auto_ban_enabled":true,"multi_key_escalation_threshold":0}`, want: 0},
		{name: "positive value preserved", raw: `{"auto_ban_enabled":true,"multi_key_escalation_threshold":5}`, want: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := parseContentModerationConfig(tc.raw)
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.MultiKeyEscalationThreshold)
		})
	}
}

func TestOpenAIContentPolicyNoFailover(t *testing.T) {
	for _, tt := range []struct {
		status  int
		payload string
	}{
		{403, `{"error":{"code":"content_policy_violation","message":"blocked"}}`},
		{400, `{"error":{"type":"moderation_blocked"}}`},
		{403, `{"error":{"message":"Request blocked by content policy"}}`},
		{502, `{"error":{"code":"moderation_blocked"}}`},
	} {
		upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: tt.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tt.payload))}}
		svc := &OpenAIGatewayService{httpUpstream: upstream}
		account := compatCyberOAuthAccount()
		require.True(t, openAIBuiltinOwnsError(tt.status, "", []byte(tt.payload), account))
		require.False(t, svc.shouldFailoverOpenAIUpstreamResponse(account, tt.status, "", []byte(tt.payload)))
		require.False(t, shouldFailoverOpenAIPassthroughResponse(account, tt.status, []byte(tt.payload)))
		body := []byte(`{"model":"gpt-5.5","messages":[{"role":"user","content":"hi"}]}`)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
		_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "gpt-5.5")
		require.Error(t, err)
		var failover *UpstreamFailoverError
		require.NotErrorAs(t, err, &failover)
		require.Len(t, upstream.requests, 1)
		require.Equal(t, tt.status, w.Code)
		require.NotNil(t, GetOpsCyberPolicy(c))
		require.Equal(t, "content_policy", GetOpsCyberPolicy(c).Code)
	}
	hit, _, _ := detectOpenAIBlockingPolicy([]byte(`{"error":{"code":"invalid_api_key","message":"account policy violation"}}`))
	require.False(t, hit)
}

type keyBanTestRepo struct{ contentModerationTestRepo }

func (r *keyBanTestRepo) RecordKeyViolation(ctx context.Context, cfg *ContentModerationConfig, l *ContentModerationLog, admin bool) (string, error) {
	l.ID = 1
	l.AutoBanned = true
	l.AutoBannedScope = "api_key"
	if !admin {
		l.AutoBannedScope = "user"
	}
	return "key-value", r.CreateLog(ctx, l)
}
func (r *keyBanTestRepo) UnbanModeratedKey(context.Context, int64) (string, error) {
	return "key-value", nil
}

func TestModerationKeyInvalidationAndEscalation(t *testing.T) {
	repo := &keyBanTestRepo{}
	cache := &contentModerationTestAuthCacheInvalidator{}
	users := &contentModerationTestUserRepo{user: &User{ID: 1, Role: RoleAdmin, Status: StatusActive}}
	settings := &contentModerationTestSettingRepo{values: map[string]string{SettingKeyRiskControlEnabled: "true", SettingKeyContentModerationConfig: `{"ban_scope":"api_key","auto_ban_enabled":true}`}}
	svc := NewContentModerationService(settings, repo, nil, nil, users, nil, cache, nil)
	t.Cleanup(svc.Stop)
	ctx := context.Background()
	svc.RecordCyberPolicyEvent(ctx, CyberPolicyRecordInput{ContentBlocked: true, UserID: 1, APIKeyID: 2})
	require.Len(t, repo.logs, 1)
	require.Equal(t, "upstream_block", repo.logs[0].Action)
	require.Equal(t, []int64{1}, cache.userIDs)
	require.Equal(t, []string{"key-value"}, cache.keys)
	require.NoError(t, svc.UnbanKey(ctx, 2))
	require.Len(t, cache.keys, 2)
	cfg := defaultContentModerationConfig()
	cfg.AutoBanEnabled = true
	cfg.BanThreshold = 1
	l := newContentModerationFlaggedLog(1)
	id := int64(2)
	l.APIKeyID = &id
	svc.persistContentModerationLog(ctx, cfg, l, "", false, true)
	require.Equal(t, "api_key", l.AutoBannedScope)
	require.Len(t, cache.keys, 3)
	require.Empty(t, users.updated)
}
