package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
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
