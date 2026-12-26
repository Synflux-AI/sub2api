package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRequestLogger_ExtractsClientAgentID(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name    string
		headers map[string]string
		want    string
	}{
		{
			name:    "claude code agent id",
			headers: map[string]string{"X-Claude-Code-Agent-Id": "  cc-agent-42  "},
			want:    "cc-agent-42",
		},
		{
			name: "codex subagent turn metadata",
			headers: map[string]string{
				"X-OpenAI-Subagent":     "worker",
				"X-Codex-Turn-Metadata": `{"thread_id":"thread-99"}`,
			},
			want: "thread-99",
		},
		{
			name: "ignored codex subagent omitted",
			headers: map[string]string{
				"X-OpenAI-Subagent":     "guardian",
				"X-Codex-Turn-Metadata": `{"thread_id":"thread-ignored"}`,
			},
			want: "",
		},
		{
			name:    "missing headers omitted",
			headers: nil,
			want:    "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.Use(RequestLogger())

			var raw any
			var got string
			r.POST("/v1/messages", func(c *gin.Context) {
				raw = c.Request.Context().Value(ctxkey.AgentID)
				got = service.ClientAgentIDFromContext(c.Request.Context())
				c.Status(http.StatusOK)
			})

			req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, tc.want, got)
			if tc.want == "" {
				require.Nil(t, raw)
			}
		})
	}
}

func TestRequestLogger_MountsSessionIDFallbackSlotWithoutMutatingRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.Use(RequestLogger())

	r.POST("/v1/responses", func(c *gin.Context) {
		origReq := c.Request

		service.SetOpenAIClientSessionIDFallback(c, []byte(`{"prompt_cache_key":"pck-1"}`))
		require.Same(t, origReq, c.Request)
		require.Equal(t, "pck-1", service.ExtractClientSessionID(c))

		service.SetOpenAIClientSessionIDFallback(c, []byte(`{"prompt_cache_key":"pck-2"}`))
		require.Same(t, origReq, c.Request)
		require.Equal(t, "pck-2", service.ExtractClientSessionID(c))

		service.SetOpenAIClientSessionIDFallback(c, []byte(`{}`))
		require.Same(t, origReq, c.Request)
		require.Equal(t, "", service.ExtractClientSessionID(c))

		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
}

func TestRequestLogger_MountsContentMetaSlotAndInitializesAutoHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("normal request mounts empty slot without mutating request", func(t *testing.T) {
		r := gin.New()
		r.Use(RequestLogger())

		r.POST("/v1/responses", func(c *gin.Context) {
			origReq := c.Request
			require.True(t, service.ExtractClientContentMeta(c).IsEmpty())

			service.SetOpenAIResponsesClientContentMeta(c, []byte(`{"input":"hello"}`))
			require.Same(t, origReq, c.Request)
			require.Equal(t, service.ContentMeta{
				Kind:      service.ContentKindAsk,
				Initiator: service.ContentInitiatorMain,
			}, service.ExtractClientContentMeta(c))

			service.SetClientContentMeta(c, service.ContentMeta{})
			require.Same(t, origReq, c.Request)
			require.True(t, service.ExtractClientContentMeta(c).IsEmpty())
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
	})

	t.Run("explicit auto header initializes auto metadata", func(t *testing.T) {
		r := gin.New()
		r.Use(RequestLogger())

		r.POST("/v1/messages", func(c *gin.Context) {
			require.Equal(t, service.ContentMeta{
				Kind:      service.ContentKindAuto,
				Initiator: service.ContentInitiatorAuto,
			}, service.ExtractClientContentMeta(c))
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.Header.Set("X-Claude-Code-Request-Class", "auxiliary")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
	})
}
