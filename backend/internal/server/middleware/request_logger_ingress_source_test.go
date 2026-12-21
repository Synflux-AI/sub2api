package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ingresssource"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRequestLogger_ExtractsAndNormalizesIngressSourceHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.Use(RequestLogger())

	var gotHost, gotNode string
	r.GET("/v1/models", func(c *gin.Context) {
		gotHost = ingresssource.HostFromContext(c.Request.Context())
		gotNode = ingresssource.NodeFromContext(c.Request.Context())
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set(ingresssource.HostHeader, "  API.Edge.Example.COM \t ")
	req.Header.Set(ingresssource.NodeHeader, " Edge-Node-01\x1f ")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "api.edge.example.com", gotHost)
	require.Equal(t, "edge-node-01", gotNode)
}

func TestRequestLogger_OmitsMissingOrBlankIngressSourceHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.Use(RequestLogger())

	var rawHost, rawNode any
	var gotHost, gotNode string
	r.GET("/v1/models", func(c *gin.Context) {
		rawHost = c.Request.Context().Value(ctxkey.IngressHost)
		rawNode = c.Request.Context().Value(ctxkey.IngressNode)
		gotHost = ingresssource.HostFromContext(c.Request.Context())
		gotNode = ingresssource.NodeFromContext(c.Request.Context())
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set(ingresssource.HostHeader, "   \t  ")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	require.Nil(t, rawHost)
	require.Nil(t, rawNode)
	require.Empty(t, gotHost)
	require.Empty(t, gotNode)
}

func TestRequestLogger_TruncatesOversizedIngressSourceHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.Use(RequestLogger())

	var gotHost, gotNode string
	r.GET("/v1/models", func(c *gin.Context) {
		gotHost = ingresssource.HostFromContext(c.Request.Context())
		gotNode = ingresssource.NodeFromContext(c.Request.Context())
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set(ingresssource.HostHeader, strings.Repeat("H", ingresssource.MaxBytes+32))
	req.Header.Set(ingresssource.NodeHeader, strings.Repeat("N", ingresssource.MaxBytes+16))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, strings.Repeat("h", ingresssource.MaxBytes), gotHost)
	require.Equal(t, strings.Repeat("n", ingresssource.MaxBytes), gotNode)
}
