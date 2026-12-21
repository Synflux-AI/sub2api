package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ingresssource"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpsErrorLoggerMiddleware_CapturesAndNormalizesIngressSource(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupOpsErrorLogTestQueue(t, 4)

	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	t.Run("via RequestLogger context", func(t *testing.T) {
		r := gin.New()
		r.Use(middleware2.RequestLogger())
		r.POST("/v1/messages", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			c.JSON(http.StatusBadGateway, gin.H{"error": gin.H{"type": "api_error", "message": "upstream failed"}})
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.Header.Set(ingresssource.HostHeader, "  Edge.Example.COM  ")
		req.Header.Set(ingresssource.NodeHeader, " Edge-Node-01\t")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadGateway, rec.Code)
		job := <-opsErrorLogQueue
		require.Equal(t, "edge.example.com", job.entry.IngressHost)
		require.Equal(t, "edge-node-01", job.entry.IngressNode)
	})

	t.Run("direct header fallback without RequestLogger", func(t *testing.T) {
		r := gin.New()
		r.POST("/v1/responses", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"type": "api_error", "message": "boom"}})
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		req.Header.Set(ingresssource.HostHeader, "Direct.Example.COM")
		req.Header.Set(ingresssource.NodeHeader, "Direct-Node\x1f")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusInternalServerError, rec.Code)
		job := <-opsErrorLogQueue
		require.Equal(t, "direct.example.com", job.entry.IngressHost)
		require.Equal(t, "direct-node", job.entry.IngressNode)
	})

	t.Run("missing headers persist empty string", func(t *testing.T) {
		r := gin.New()
		r.Use(middleware2.RequestLogger())
		r.POST("/v1/chat/completions", OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
			c.JSON(http.StatusBadGateway, gin.H{"error": gin.H{"type": "api_error", "message": "upstream failed"}})
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadGateway, rec.Code)
		job := <-opsErrorLogQueue
		require.Empty(t, job.entry.IngressHost)
		require.Empty(t, job.entry.IngressNode)
	})
}

func TestEnqueueOpsErrorLog_NormalizesAndFallsBackToContextIngressSource(t *testing.T) {
	setupOpsErrorLogTestQueue(t, 2)
	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	ctx := ingresssource.WithContext(context.Background(), "Gateway.Example.COM", "Edge-Node-2")
	entry := &service.OpsInsertErrorLogInput{ErrorPhase: "upstream", ErrorType: "upstream_error"}
	enqueueOpsErrorLog(ctx, ops, entry)
	job := <-opsErrorLogQueue
	require.Equal(t, "gateway.example.com", job.entry.IngressHost)
	require.Equal(t, "edge-node-2", job.entry.IngressNode)

	directEntry := &service.OpsInsertErrorLogInput{
		ErrorPhase:  "upstream",
		ErrorType:   "upstream_error",
		IngressHost: "  " + strings.Repeat("A", ingresssource.MaxBytes+10) + "\r\n",
		IngressNode: " Node\x00-3 ",
	}
	enqueueOpsErrorLog(context.Background(), ops, directEntry)
	job2 := <-opsErrorLogQueue
	require.Equal(t, strings.Repeat("a", ingresssource.MaxBytes), job2.entry.IngressHost)
	require.Equal(t, "node-3", job2.entry.IngressNode)
}

func TestBuildCyberOpsEntries_PreserveIngressSource(t *testing.T) {
	meta := cyberPolicyOpsErrorMeta{
		RequestID:   "req-cyber",
		Model:       "gpt-5.4",
		IngressHost: "edge.example.com",
		IngressNode: "edge-node-1",
	}

	policyEntry := buildCyberPolicyOpsErrorEntry(meta, &service.CyberPolicyMark{UpstreamStatus: http.StatusBadRequest, Message: "blocked"})
	require.Equal(t, "edge.example.com", policyEntry.IngressHost)
	require.Equal(t, "edge-node-1", policyEntry.IngressNode)

	sessionEntry := buildCyberSessionBlockedOpsEntry(meta)
	require.Equal(t, "edge.example.com", sessionEntry.IngressHost)
	require.Equal(t, "edge-node-1", sessionEntry.IngressNode)
}
