package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpsErrorLoggerMiddleware_CapturesContentMeta(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupOpsErrorLogTestQueue(t, 6)

	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	t.Run("conversation endpoint records classified content meta", func(t *testing.T) {
		r := gin.New()
		r.Use(middleware2.RequestLogger())
		r.POST("/v1/responses", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			service.SetOpenAIResponsesClientContentMeta(c, []byte(`{"input":"hello"}`))
			c.JSON(http.StatusBadGateway, gin.H{"error": gin.H{"type": "api_error", "message": "upstream failed"}})
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadGateway, rec.Code)
		job := <-opsErrorLogQueue
		require.Equal(t, service.ContentKindAsk, job.entry.ContentKind)
		require.Equal(t, service.ContentInitiatorMain, job.entry.ContentInitiator)
	})

	t.Run("non-conversation endpoint without auto header stays empty", func(t *testing.T) {
		r := gin.New()
		r.Use(middleware2.RequestLogger())
		r.POST("/v1/embeddings", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			c.JSON(http.StatusUnauthorized, gin.H{"error": gin.H{"type": "authentication_error", "message": "unauthorized"}})
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnauthorized, rec.Code)
		job := <-opsErrorLogQueue
		require.Empty(t, job.entry.ContentKind)
		require.Empty(t, job.entry.ContentInitiator)
	})

	t.Run("early rejection with auto header records auto", func(t *testing.T) {
		r := gin.New()
		r.Use(middleware2.RequestLogger())
		r.POST("/v1/messages", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			c.JSON(http.StatusUnauthorized, gin.H{"error": gin.H{"type": "authentication_error", "message": "unauthorized"}})
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.Header.Set("X-Claude-Code-Request-Class", "compaction")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnauthorized, rec.Code)
		job := <-opsErrorLogQueue
		require.Equal(t, service.ContentKindAuto, job.entry.ContentKind)
		require.Equal(t, service.ContentInitiatorAuto, job.entry.ContentInitiator)
	})
}

func TestEnqueueOpsErrorLog_NormalizesAndFallsBackContentMeta(t *testing.T) {
	setupOpsErrorLogTestQueue(t, 2)
	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	ctx := service.WithClientContentMeta(context.Background(), service.ContentMeta{
		Kind:      service.ContentKindSubagent,
		Initiator: service.ContentInitiatorSubagent,
	})
	enqueueOpsErrorLog(ctx, ops, &service.OpsInsertErrorLogInput{ErrorPhase: "upstream", ErrorType: "upstream_error"})
	job := <-opsErrorLogQueue
	require.Equal(t, service.ContentKindSubagent, job.entry.ContentKind)
	require.Equal(t, service.ContentInitiatorSubagent, job.entry.ContentInitiator)

	enqueueOpsErrorLog(context.Background(), ops, &service.OpsInsertErrorLogInput{
		ErrorPhase:       "upstream",
		ErrorType:        "upstream_error",
		ContentKind:      "not-a-valid-kind",
		ContentInitiator: "not-a-valid-initiator",
	})
	job2 := <-opsErrorLogQueue
	require.Empty(t, job2.entry.ContentKind)
	require.Empty(t, job2.entry.ContentInitiator)
}

func TestBuildCyberOpsEntries_PreserveContentMeta(t *testing.T) {
	meta := cyberPolicyOpsErrorMeta{
		RequestID:        "req-cyber-kind",
		Model:            "gpt-5.4",
		ContentKind:      service.ContentKindBoth,
		ContentInitiator: service.ContentInitiatorSubagent,
	}

	policyEntry := buildCyberPolicyOpsErrorEntry(meta, &service.CyberPolicyMark{UpstreamStatus: http.StatusBadRequest, Message: "blocked"})
	require.Equal(t, service.ContentKindBoth, policyEntry.ContentKind)
	require.Equal(t, service.ContentInitiatorSubagent, policyEntry.ContentInitiator)

	sessionEntry := buildCyberSessionBlockedOpsEntry(meta)
	require.Equal(t, service.ContentKindBoth, sessionEntry.ContentKind)
	require.Equal(t, service.ContentInitiatorSubagent, sessionEntry.ContentInitiator)
}

func TestOpsErrorLoggerMiddleware_WSStreamErrorContentMetaIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupOpsErrorLogTestQueue(t, 4)

	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	t.Run("turn 1 empty snapshot is not backfilled by turn 2 ask", func(t *testing.T) {
		r := gin.New()
		r.Use(middleware2.RequestLogger())
		r.GET("/v1/responses", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			service.SetOpenAIClientTransport(c, service.OpenAIClientTransportWS)
			origReq := c.Request

			service.BeginOpsStreamTurn(c, 1)
			service.SetClientContentMeta(c, service.ContentMeta{})
			service.MarkOpsStreamError(c, "upstream_error", "turn 1 failed", http.StatusBadGateway)

			service.BeginOpsStreamTurn(c, 2)
			service.SetOpenAIResponsesClientContentMeta(c, []byte(`{"type":"response.create","input":"hello"}`))
			service.MarkOpsStreamError(c, "upstream_error", "turn 2 failed", http.StatusBadGateway)

			require.Same(t, origReq, c.Request)
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		job1 := <-opsErrorLogQueue
		job2 := <-opsErrorLogQueue
		require.Equal(t, "turn 1 failed", job1.entry.ErrorMessage)
		require.Empty(t, job1.entry.ContentKind)
		require.Empty(t, job1.entry.ContentInitiator)

		require.Equal(t, "turn 2 failed", job2.entry.ErrorMessage)
		require.Equal(t, service.ContentKindAsk, job2.entry.ContentKind)
		require.Equal(t, service.ContentInitiatorMain, job2.entry.ContentInitiator)
	})

	t.Run("turn 2 cleared slot does not inherit turn 1 ask", func(t *testing.T) {
		r := gin.New()
		r.Use(middleware2.RequestLogger())
		r.GET("/v1/responses", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			service.SetOpenAIClientTransport(c, service.OpenAIClientTransportWS)
			origReq := c.Request

			service.BeginOpsStreamTurn(c, 1)
			service.SetOpenAIResponsesClientContentMeta(c, []byte(`{"type":"response.create","input":"hello"}`))
			service.MarkOpsStreamError(c, "upstream_error", "turn 1 failed", http.StatusBadGateway)

			service.BeginOpsStreamTurn(c, 2)
			service.SetClientContentMeta(c, service.ContentMeta{})
			service.MarkOpsStreamError(c, "upstream_error", "turn 2 failed", http.StatusBadGateway)

			require.Same(t, origReq, c.Request)
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		job1 := <-opsErrorLogQueue
		job2 := <-opsErrorLogQueue
		require.Equal(t, service.ContentKindAsk, job1.entry.ContentKind)
		require.Equal(t, service.ContentInitiatorMain, job1.entry.ContentInitiator)
		require.Empty(t, job2.entry.ContentKind)
		require.Empty(t, job2.entry.ContentInitiator)
	})
}

func TestOpenAIResponses_NativeCompactionV2ReorderedTriggerClassifiedAsAuto(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupOpsErrorLogTestQueue(t, 2)

	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	h := &OpenAIGatewayHandler{
		gatewayService:      &service.OpenAIGatewayService{},
		billingCacheService: &service.BillingCacheService{},
		apiKeyService:       &service.APIKeyService{},
		concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(&concurrencyCacheMock{}), SSEPingFormatNone, time.Second),
	}
	groupID := int64(4401)
	apiKey := &service.APIKey{
		ID:      1901,
		UserID:  1801,
		GroupID: &groupID,
		Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI},
		User:    &service.User{ID: 1801, Status: service.StatusActive},
	}

	var observedNativeV2 bool
	var observedMeta service.ContentMeta
	r := gin.New()
	r.Use(middleware2.RequestLogger())
	r.Use(OpsErrorLoggerMiddleware(ops))
	r.Use(func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: apiKey.User.ID, Concurrency: 1})
		c.Next()
		observedNativeV2 = service.IsOpenAINativeCompactionV2(c)
		observedMeta = service.ExtractClientContentMeta(c)
	})
	r.POST("/v1/responses", h.Responses)

	body := []byte(`{"stream":true,"input":[{"type":"message","role":"user","content":"hi"},{"type":"compaction_trigger"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a"}]},{"type":"reasoning","id":"rs_1"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.True(t, observedNativeV2)
	require.Equal(t, service.ContentMeta{
		Kind:      service.ContentKindAuto,
		Initiator: service.ContentInitiatorAuto,
	}, observedMeta)

	job := <-opsErrorLogQueue
	require.Equal(t, service.ContentKindAuto, job.entry.ContentKind)
	require.Equal(t, service.ContentInitiatorAuto, job.entry.ContentInitiator)
}

func TestOpenAIResponsesWebSocket_BeforeRequestTurn2EarlyExitClearsContentMeta(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstreamDone := make(chan struct{})
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(upstreamDone)
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		require.NoError(t, err)
		defer func() { _ = conn.CloseNow() }()

		readCtx, cancelRead := context.WithTimeout(r.Context(), 3*time.Second)
		_, _, err = conn.Read(readCtx)
		cancelRead()
		require.NoError(t, err)

		failed := []byte(`{"type":"response.failed","response":{"id":"resp_cyber_clear","model":"gpt-5.1","error":{"code":"cyber_policy","message":"blocked by upstream policy"},"usage":{"input_tokens":11,"output_tokens":3}}}`)
		writeCtx, cancelWrite := context.WithTimeout(r.Context(), 3*time.Second)
		err = conn.Write(writeCtx, coderws.MessageText, failed)
		cancelWrite()
		require.NoError(t, err)

		readCtx, cancelRead = context.WithTimeout(r.Context(), 3*time.Second)
		_, _, _ = conn.Read(readCtx)
		cancelRead()
	}))
	defer upstreamServer.Close()

	gatewayCache := testutil.NewRedisGatewayCache(t)
	settingRepo := &contentModerationHandlerSettingRepo{values: map[string]string{
		service.SettingKeyRiskControlEnabled:          "true",
		service.SettingKeyCyberSessionBlockEnabled:    "true",
		service.SettingKeyCyberSessionBlockTTLSeconds: "60",
	}}
	moderationRepo := &contentModerationHandlerTestRepo{}
	moderationSvc := service.NewContentModerationService(settingRepo, moderationRepo, nil, nil, nil, nil, nil, nil)
	settingSvc := service.NewSettingService(settingRepo, nil)

	groupID := int64(4302)
	account := service.Account{
		ID:          9952,
		Name:        "openai-ws-turn2-clear",
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": upstreamServer.URL},
		Extra: map[string]any{
			"openai_apikey_responses_websockets_v2_enabled": true,
			"openai_apikey_responses_websockets_v2_mode":    service.OpenAIWSIngressModePassthrough,
		},
	}
	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 3

	accountRepo := &openAIWSUsageHandlerAccountRepoStub{account: account}
	usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 2)}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)
	gatewaySvc := service.NewOpenAIGatewayService(
		accountRepo, usageRepo, nil, nil, nil, nil, gatewayCache, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCacheSvc, nil, &service.DeferredService{},
		nil, nil, nil, nil, nil, settingSvc, nil,
	)
	concurrencyCache := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := &OpenAIGatewayHandler{
		cfg:                      cfg,
		gatewayService:           gatewaySvc,
		billingCacheService:      billingCacheSvc,
		apiKeyService:            &service.APIKeyService{},
		contentModerationService: moderationSvc,
		concurrencyHelper:        NewConcurrencyHelper(service.NewConcurrencyService(concurrencyCache), SSEPingFormatNone, time.Second),
	}
	apiKey := &service.APIKey{
		ID:      1852,
		UserID:  1752,
		Name:    "ws-turn2-clear-key",
		Key:     "sk-handler-turn2-clear-test",
		GroupID: &groupID,
		User:    &service.User{ID: 1752, Status: service.StatusActive},
	}

	var slotPtr atomic.Pointer[atomic.Pointer[service.ContentMeta]]
	var finalMeta service.ContentMeta
	handlerDone := make(chan struct{})
	r := gin.New()
	r.Use(middleware2.RequestLogger())
	r.Use(func(c *gin.Context) {
		slot, ok := c.Request.Context().Value(ctxkey.ContentMeta).(*atomic.Pointer[service.ContentMeta])
		require.True(t, ok)
		slotPtr.Store(slot)
		c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: apiKey.User.ID, Concurrency: 1})
		c.Next()
	})
	r.GET("/openai/v1/responses", func(c *gin.Context) {
		h.ResponsesWebSocket(c)
		finalMeta = service.ExtractClientContentMeta(c)
		close(handlerDone)
	})
	handlerServer := httptest.NewServer(r)
	t.Cleanup(handlerServer.Close)

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(handlerServer.URL, "http")+"/openai/v1/responses", nil)
	cancelDial()
	require.NoError(t, err)
	t.Cleanup(func() { _ = clientConn.CloseNow() })

	turn1 := `{"type":"response.create","model":"gpt-5.1","prompt_cache_key":"cyber-turn2-clear","input":"hello"}`
	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(turn1)))
	cancelWrite()

	readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
	_, event, err := clientConn.Read(readCtx)
	cancelRead()
	require.NoError(t, err)
	require.Equal(t, "response.failed", gjson.GetBytes(event, "type").String())

	// Confirm Turn 1 populated the slot with ask/main before Turn 2 triggers early return.
	require.Eventually(t, func() bool {
		slot := slotPtr.Load()
		if slot == nil {
			return false
		}
		meta := slot.Load()
		return meta != nil && *meta == (service.ContentMeta{Kind: service.ContentKindAsk, Initiator: service.ContentInitiatorMain})
	}, 3*time.Second, 10*time.Millisecond)

	require.Eventually(t, func() bool {
		return len(moderationRepo.logSnapshot()) == 1
	}, 3*time.Second, 10*time.Millisecond)

	turn2 := `{"type":"response.create","model":"gpt-5.1","prompt_cache_key":"cyber-turn2-clear","input":"turn 2"}`
	writeCtx, cancelWrite = context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(turn2)))
	cancelWrite()

	readCtx, cancelRead = context.WithTimeout(context.Background(), 3*time.Second)
	_, _, err = clientConn.Read(readCtx)
	cancelRead()
	var closeErr coderws.CloseError
	require.ErrorAs(t, err, &closeErr)
	require.Equal(t, coderws.StatusPolicyViolation, closeErr.Code)

	select {
	case <-handlerDone:
	case <-time.After(3 * time.Second):
		t.Fatal("websocket handler did not exit")
	}
	select {
	case <-upstreamDone:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream websocket did not exit")
	}
	require.True(t, finalMeta.IsEmpty(), "turn 2 early exit must clear turn 1 ContentMeta slot, got %+v", finalMeta)
}
