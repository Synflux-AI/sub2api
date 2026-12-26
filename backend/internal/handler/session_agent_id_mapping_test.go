package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpsErrorLoggerMiddleware_CapturesSessionAndAgentID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupOpsErrorLogTestQueue(t, 6)

	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	t.Run("early 401 records header session_id and agent_id", func(t *testing.T) {
		r := gin.New()
		r.Use(middleware2.RequestLogger())
		r.POST("/v1/responses", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			c.JSON(http.StatusUnauthorized, gin.H{"error": gin.H{"type": "authentication_error", "message": "unauthorized"}})
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("X-OpenAI-Session-Id", "sess-early-401")
		req.Header.Set("X-Claude-Code-Agent-Id", "agent-early-401")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnauthorized, rec.Code)
		job := <-opsErrorLogQueue
		require.Equal(t, "sess-early-401", job.entry.SessionID)
		require.Equal(t, "agent-early-401", job.entry.AgentID)
	})

	t.Run("body fallback prompt_cache_key recorded when header absent", func(t *testing.T) {
		r := gin.New()
		r.Use(middleware2.RequestLogger())
		r.POST("/v1/responses", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			service.SetOpenAIClientSessionIDFallback(c, []byte(`{"model":"gpt-5.4","prompt_cache_key":"pck-err-1"}`))
			c.JSON(http.StatusBadGateway, gin.H{"error": gin.H{"type": "api_error", "message": "upstream failed"}})
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("X-OpenAI-Subagent", "worker")
		req.Header.Set("X-Codex-Turn-Metadata", `{"thread_id":"thread-err-1"}`)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadGateway, rec.Code)
		job := <-opsErrorLogQueue
		require.Equal(t, "pck-err-1", job.entry.SessionID)
		require.Equal(t, "thread-err-1", job.entry.AgentID)
	})

	t.Run("header overrides anthropic metadata fallback", func(t *testing.T) {
		const deviceHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		const sessUUID = "550e8400-e29b-41d4-a716-446655440000"
		r := gin.New()
		r.Use(middleware2.RequestLogger())
		r.POST("/v1/messages", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			service.SetAnthropicMetadataSessionIDFallback(c, "user_"+deviceHex+"_account__session_"+sessUUID)
			c.JSON(http.StatusTooManyRequests, gin.H{"error": gin.H{"type": "rate_limit_error", "message": "rate limited"}})
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.Header.Set("X-Claude-Code-Session-Id", "cc-hdr-wins")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		job := <-opsErrorLogQueue
		require.Equal(t, "cc-hdr-wins", job.entry.SessionID)
		require.Empty(t, job.entry.AgentID)
	})

	t.Run("stream error preserves snapshotted session_id and agent_id", func(t *testing.T) {
		r := gin.New()
		r.Use(middleware2.RequestLogger())
		r.POST("/v1/responses", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			service.SetOpenAIClientSessionIDFallback(c, []byte(`{"prompt_cache_key":"pck-stream-1"}`))
			service.MarkOpsStreamError(c, "upstream_error", "stream failed", http.StatusBadGateway)
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set("X-Claude-Code-Agent-Id", "agent-stream-1")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		job := <-opsErrorLogQueue
		require.Equal(t, "pck-stream-1", job.entry.SessionID)
		require.Equal(t, "agent-stream-1", job.entry.AgentID)
	})
}

func TestEnqueueOpsErrorLog_SanitizesAndFallsBackSessionAndAgent(t *testing.T) {
	setupOpsErrorLogTestQueue(t, 2)
	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	ctx := service.WithClientSessionIDFallback(context.Background(), "sess-ctx-1")
	ctx = service.WithClientAgentID(ctx, "agent-ctx-1")
	enqueueOpsErrorLog(ctx, ops, &service.OpsInsertErrorLogInput{ErrorPhase: "upstream", ErrorType: "upstream_error"})
	job := <-opsErrorLogQueue
	require.Equal(t, "sess-ctx-1", job.entry.SessionID)
	require.Equal(t, "agent-ctx-1", job.entry.AgentID)

	enqueueOpsErrorLog(context.Background(), ops, &service.OpsInsertErrorLogInput{
		ErrorPhase: "upstream",
		ErrorType:  "upstream_error",
		SessionID:  "bad\r\nsession",
		AgentID:    strings.Repeat("a", 256),
	})
	job2 := <-opsErrorLogQueue
	require.Empty(t, job2.entry.SessionID)
	require.Empty(t, job2.entry.AgentID)
}

func TestBuildCyberOpsEntries_PreserveSessionAndAgent(t *testing.T) {
	meta := cyberPolicyOpsErrorMeta{
		RequestID: "req-cyber",
		Model:     "gpt-5.4",
		SessionID: "sess-cyber-1",
		AgentID:   "agent-cyber-1",
	}

	policyEntry := buildCyberPolicyOpsErrorEntry(meta, &service.CyberPolicyMark{UpstreamStatus: http.StatusBadRequest, Message: "blocked"})
	require.Equal(t, "sess-cyber-1", policyEntry.SessionID)
	require.Equal(t, "agent-cyber-1", policyEntry.AgentID)

	sessionEntry := buildCyberSessionBlockedOpsEntry(meta)
	require.Equal(t, "sess-cyber-1", sessionEntry.SessionID)
	require.Equal(t, "agent-cyber-1", sessionEntry.AgentID)
}

func TestOpsErrorLoggerMiddleware_WSStreamErrorDoesNotBackfillLaterTurnSessionID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupOpsErrorLogTestQueue(t, 4)

	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	t.Run("turn 1 empty snapshot is not polluted by turn 2 prompt_cache_key", func(t *testing.T) {
		r := gin.New()
		r.Use(middleware2.RequestLogger())
		r.GET("/v1/responses", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			service.SetOpenAIClientTransport(c, service.OpenAIClientTransportWS)
			origReq := c.Request

			service.BeginOpsStreamTurn(c, 1)
			service.SetOpenAIClientSessionIDFallback(c, []byte(`{"type":"response.create","model":"gpt-5.4"}`))
			service.MarkOpsStreamError(c, "upstream_error", "turn 1 failed", http.StatusBadGateway)

			service.BeginOpsStreamTurn(c, 2)
			service.SetOpenAIClientSessionIDFallback(c, []byte(`{"type":"response.create","model":"gpt-5.4","prompt_cache_key":"pck-turn-2"}`))
			service.MarkOpsStreamError(c, "upstream_error", "turn 2 failed", http.StatusBadGateway)

			require.Same(t, origReq, c.Request)
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		req.Header.Set("X-Trace-Id", "trace-ws-1")
		req.Header.Set("X-Claude-Code-Agent-Id", "agent-ws-1")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		job1 := <-opsErrorLogQueue
		job2 := <-opsErrorLogQueue
		require.Equal(t, "turn 1 failed", job1.entry.ErrorMessage)
		require.Empty(t, job1.entry.SessionID)
		require.Equal(t, "agent-ws-1", job1.entry.AgentID)
		require.Equal(t, "trace-ws-1", job1.entry.TraceID)

		require.Equal(t, "turn 2 failed", job2.entry.ErrorMessage)
		require.Equal(t, "pck-turn-2", job2.entry.SessionID)
		require.Equal(t, "agent-ws-1", job2.entry.AgentID)
		require.Equal(t, "trace-ws-1", job2.entry.TraceID)
	})

	t.Run("turn 2 missing prompt_cache_key clears turn 1 fallback slot", func(t *testing.T) {
		r := gin.New()
		r.Use(middleware2.RequestLogger())
		r.GET("/v1/responses", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			service.SetOpenAIClientTransport(c, service.OpenAIClientTransportWS)

			service.BeginOpsStreamTurn(c, 1)
			service.SetOpenAIClientSessionIDFallback(c, []byte(`{"type":"response.create","model":"gpt-5.4","prompt_cache_key":"pck-turn-1"}`))
			service.MarkOpsStreamError(c, "upstream_error", "turn 1 failed", http.StatusBadGateway)

			service.BeginOpsStreamTurn(c, 2)
			service.SetOpenAIClientSessionIDFallback(c, []byte(`{"type":"response.create","model":"gpt-5.4"}`))
			service.MarkOpsStreamError(c, "upstream_error", "turn 2 failed", http.StatusBadGateway)

			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		job1 := <-opsErrorLogQueue
		job2 := <-opsErrorLogQueue
		require.Equal(t, "pck-turn-1", job1.entry.SessionID)
		require.Empty(t, job2.entry.SessionID)
	})
}
