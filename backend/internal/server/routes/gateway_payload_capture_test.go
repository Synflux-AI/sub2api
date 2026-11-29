//go:build unit

package routes

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/payloadspool"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// captureTestSettingRepo 是内存版 settings 表（仅供本文件构造 SettingService）。
type captureTestSettingRepo struct {
	mu     sync.Mutex
	values map[string]string
}

func (r *captureTestSettingRepo) Get(context.Context, string) (*service.Setting, error) {
	return nil, service.ErrSettingNotFound
}

func (r *captureTestSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.values[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return v, nil
}

func (r *captureTestSettingRepo) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.values[key] = value
	return nil
}

func (r *captureTestSettingRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := r.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (r *captureTestSettingRepo) SetMultiple(_ context.Context, settings map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, v := range settings {
		r.values[k] = v
	}
	return nil
}

func (r *captureTestSettingRepo) GetAll(context.Context) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func (r *captureTestSettingRepo) Delete(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.values, key)
	return nil
}

func newCaptureTestService(t *testing.T) (*service.PayloadCaptureService, string) {
	t.Helper()
	settings := service.NewSettingService(&captureTestSettingRepo{values: map[string]string{}}, &config.Config{})
	p := service.DefaultPayloadCaptureSettings()
	p.Enabled = true
	p.SamplePercent = 100
	require.NoError(t, settings.SetPayloadCaptureSettings(context.Background(), p))
	dir := t.TempDir()
	svc := service.NewPayloadCaptureServiceWithDir(settings, dir)
	t.Cleanup(svc.Stop)
	return svc, dir
}

func readCaptureRows(t *testing.T, svc *service.PayloadCaptureService, dir string) []map[string]any {
	t.Helper()
	svc.Stop()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var out []map[string]any
	for _, ent := range entries {
		if !strings.HasSuffix(ent.Name(), ".ndjson") {
			continue
		}
		f, err := os.Open(filepath.Join(dir, ent.Name()))
		require.NoError(t, err)
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 1<<20), payloadspool.MaxLineBytes)
		for sc.Scan() {
			var row map[string]any
			require.NoError(t, json.Unmarshal(sc.Bytes(), &row))
			out = append(out, row)
		}
		require.NoError(t, sc.Err())
		require.NoError(t, f.Close())
	}
	return out
}

func newCaptureRoutesRouter(svc *service.PayloadCaptureService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	RegisterGatewayRoutes(
		router,
		&handler.Handlers{
			Gateway:       &handler.GatewayHandler{},
			OpenAIGateway: &handler.OpenAIGatewayHandler{},
			AsyncImage:    handler.NewAsyncImageHandler(nil, nil),
		},
		servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
			c.AbortWithStatus(http.StatusUnauthorized)
		}),
		nil, nil, nil, nil, nil,
		&config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20, TextMaxBodySize: 1 << 20}},
		svc,
	)
	return router
}

var captureParamRe = regexp.MustCompile(`[:*][A-Za-z0-9_]+`)

func TestPayloadCaptureMountedOnEveryGatewayRoute(t *testing.T) {
	svc, dir := newCaptureTestService(t)
	router := newCaptureRoutesRouter(svc)
	routes := router.Routes()
	require.NotEmpty(t, routes)

	want := map[string]int{}
	for _, rt := range routes {
		actual := captureParamRe.ReplaceAllString(rt.Path, "x")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(rt.Method, actual, nil))
		require.Equal(t, http.StatusUnauthorized, rec.Code, "%s %s", rt.Method, rt.Path)
		want[rt.Method+" "+rt.Path]++
	}
	// WebSocket 升级请求不产生记录。
	for _, rt := range routes {
		if rt.Method != http.MethodGet {
			continue
		}
		req := httptest.NewRequest(rt.Method, captureParamRe.ReplaceAllString(rt.Path, "x"), nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		router.ServeHTTP(httptest.NewRecorder(), req)
	}

	got := map[string]int{}
	for _, row := range readCaptureRows(t, svc, dir) {
		got[row["method"].(string)+" "+row["path"].(string)]++
	}
	require.Equal(t, want, got)
}

func TestPayloadCaptureNotMountedOnNonGatewayRoutes(t *testing.T) {
	svc, dir := newCaptureTestService(t)
	router := newCaptureRoutesRouter(svc)
	ok := func(c *gin.Context) { c.String(http.StatusOK, "ok") }
	router.POST("/api/v1/auth/login", ok)
	router.GET("/api/v1/admin/settings", ok)
	router.GET("/health", ok)

	for _, tc := range [][2]string{
		{http.MethodPost, "/api/v1/auth/login"},
		{http.MethodGet, "/api/v1/admin/settings"},
		{http.MethodGet, "/health"},
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(tc[0], tc[1], nil))
		require.Equal(t, http.StatusOK, rec.Code)
	}
	require.Empty(t, readCaptureRows(t, svc, dir))
}
