package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

const seedreamRouteBody = `{"model":"seedream-public","prompt":"a cat"}`

func seedreamRouteRequest(path, contentType string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(seedreamRouteBody))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return req
}

func TestSeedreamNativeRoutes(t *testing.T) {
	router := newGatewayRoutesTestRouter(service.PlatformVolcengine)
	for _, path := range []string{"/api/v3/images/generations", "/v3/images/generations"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, seedreamRouteRequest(path, "application/json"))
		require.NotEqual(t, http.StatusNotFound, w.Code, path)
		require.NotEqual(t, http.StatusForbidden, w.Code, path)
		require.NotContains(t, w.Body.String(), "Seedream requires", path)
	}
}

func TestSeedreamRejectsOtherPlatforms(t *testing.T) {
	for _, platform := range []string{service.PlatformOpenAI, service.PlatformGrok, service.PlatformAnthropic, service.PlatformGemini} {
		w := httptest.NewRecorder()
		newGatewayRoutesTestRouter(platform).ServeHTTP(w, seedreamRouteRequest("/api/v3/images/generations", "application/json"))
		require.Equal(t, http.StatusForbidden, w.Code, platform)
		require.Contains(t, w.Body.String(), "Seedream requires a volcengine or composite group", platform)
	}
}

func TestSeedreamRejectsNonJSONBody(t *testing.T) {
	w := httptest.NewRecorder()
	newGatewayRoutesTestRouter(service.PlatformVolcengine).ServeHTTP(w, seedreamRouteRequest("/api/v3/images/generations", "multipart/form-data; boundary=x"))
	require.Equal(t, http.StatusUnsupportedMediaType, w.Code)
}

// OpenAI 生图入口不受影响：/v1 前缀与无前缀的 images/generations 不进入 Seedream handler。
func TestSeedreamDoesNotShadowOpenAIImages(t *testing.T) {
	router := newGatewayRoutesTestRouter(service.PlatformOpenAI)
	for _, path := range []string{"/v1/images/generations", "/images/generations"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, seedreamRouteRequest(path, "application/json"))
		require.NotContains(t, w.Body.String(), "Seedream requires", path)
	}
}
