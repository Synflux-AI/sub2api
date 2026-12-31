package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type cooldownTestCache struct {
	service.ContentModerationHashCache
	keys sync.Map
	meta sync.Map
}

func (c *cooldownTestCache) StartSessionCooldown(_ context.Context, key string, _ time.Duration, meta *service.SessionCooldownMetadata) error {
	c.keys.Store(key, true)
	if meta != nil {
		cp := *meta
		c.meta.Store(key, &cp)
	}
	return nil
}

func (c *cooldownTestCache) SessionCoolingDown(_ context.Context, key string) (bool, *service.SessionCooldownMetadata, error) {
	_, hit := c.keys.Load(key)
	if !hit {
		return false, nil, nil
	}
	if v, ok := c.meta.Load(key); ok {
		if m, ok := v.(*service.SessionCooldownMetadata); ok && m != nil {
			cp := *m
			return true, &cp, nil
		}
	}
	return true, nil, nil
}

type cooldownAuditRepo struct {
	contentModerationHandlerTestRepo
	violations atomic.Int32
}

func (r *cooldownAuditRepo) RecordKeyViolation(ctx context.Context, cfg *service.ContentModerationConfig, log *service.ContentModerationLog, admin bool) (string, error) {
	r.violations.Add(1)
	return r.contentModerationHandlerTestRepo.RecordKeyViolation(ctx, cfg, log, admin)
}

func newCooldownAudit(t *testing.T) (*service.ContentModerationService, *cooldownAuditRepo) {
	t.Helper()
	repo := &cooldownAuditRepo{}
	settings := &contentModerationHandlerSettingRepo{values: map[string]string{
		service.SettingKeyRiskControlEnabled:      "true",
		service.SettingKeyContentModerationConfig: `{"session_cooldown_enabled":true,"ban_scope":"api_key","auto_ban_enabled":true,"all_groups":true,"block_message":"session cooling down","block_status":403}`,
	}}
	svc := service.NewContentModerationService(settings, repo, &cooldownTestCache{}, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)
	return svc, repo
}

func (r *cooldownAuditRepo) requireSessionBlock(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool { return len(r.logSnapshot()) == 1 }, time.Second, 10*time.Millisecond)
	log := r.logSnapshot()[0]
	require.Equal(t, service.ContentModerationActionSessionBlock, log.Action)
	require.NotEmpty(t, log.SessionKey)
	require.NotNil(t, log.EngineMeta)
	require.NotNil(t, log.EngineMeta.SessionCooldown)
	require.Equal(t, log.SessionKey, log.EngineMeta.SessionCooldown.SessionKey)
	require.Equal(t, "upstream_block", log.EngineMeta.SessionCooldown.SourceAction)
	require.Zero(t, log.ViolationCount)
	require.Zero(t, r.violations.Load())
}

func TestModerationSessionHTTP(t *testing.T) {
	for _, tc := range []struct {
		path, header, body string
		handle             func(*OpenAIGatewayHandler, *gin.Context)
	}{
		{"/v1/chat/completions", "Conversation_ID", `"messages":[{"role":"user","content":"retry"}]`, (*OpenAIGatewayHandler).ChatCompletions},
		{"/v1/responses", "Session_ID", `"input":"retry"`, (*OpenAIGatewayHandler).Responses},
		{"/v1/messages", "X-Claude-Code-Session-Id", `"messages":[{"role":"user","content":"retry"}]`, (*OpenAIGatewayHandler).Messages},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.path, stream), func(t *testing.T) {
				svc, repo := newCooldownAudit(t)
				svc.CooldownUpstreamSession(context.Background(), service.ContentModerationCheckInput{APIKeyID: 101, UserID: 1, ClientSessionID: "blocked"})
				var slots atomic.Int32
				cache := &concurrencyCacheMock{
					acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
						slots.Add(1)
						return false, nil
					},
				}
				h := &OpenAIGatewayHandler{
					gatewayService:           &service.OpenAIGatewayService{},
					billingCacheService:      &service.BillingCacheService{},
					apiKeyService:            &service.APIKeyService{},
					contentModerationService: svc,
					securityAuditCoordinator: securityaudit.NewCoordinator(securityaudit.NewLegacyModerationAdapter(svc), nil),
					concurrencyHelper:        NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second),
				}
				router := gin.New()
				router.POST(tc.path, func(c *gin.Context) {
					c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 101, UserID: 1, User: &service.User{ID: 1}})
					c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})
					tc.handle(h, c)
				})
				body := fmt.Sprintf(`{"model":"gpt-5.4","stream":%t,%s}`, stream, tc.body)
				req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set(tc.header, "blocked")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
				require.Equal(t, "content_policy_violation", gjson.Get(rec.Body.String(), "error.type").String())
				require.Zero(t, slots.Load())
				repo.requireSessionBlock(t)
			})
		}
	}
}

func TestModerationSessionWSSubsequentTurn(t *testing.T) {
	for _, mode := range []string{service.OpenAIWSIngressModePassthrough, service.OpenAIWSIngressModeDedicated} {
		t.Run(mode, func(t *testing.T) {
			svc, repo := newCooldownAudit(t)
			runOpenAIResponsesWebSocketUsageLogCase(t, openAIResponsesWSUsageLogCase{
				moderation: svc, ingressMode: mode,
				firstPayload:  `{"type":"response.create","model":"gpt-5.4","input":"hello"}`,
				secondPayload: `{"type":"response.create","model":"gpt-5.4","input":[{"role":"user","content":"hello"},{"role":"user","content":"retry"}]}`,
				afterFirstUpstreamRequest: func(*service.ChannelService) error {
					svc.CooldownUpstreamSession(context.Background(), service.ContentModerationCheckInput{APIKeyID: 1801, UserID: 1701, Body: []byte(`{"input":"hello"}`)})
					return nil
				},
				secondTurnCloseExpected: true, closeReason: "session cooling down",
			})
			repo.requireSessionBlock(t)
		})
	}
}
