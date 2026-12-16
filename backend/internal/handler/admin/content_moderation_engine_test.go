package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type moderationEngineSettings struct {
	service.SettingRepository
	value string
}

func (r *moderationEngineSettings) GetValue(context.Context, string) (string, error) {
	return r.value, nil
}
func (r *moderationEngineSettings) Set(_ context.Context, _ string, value string) error {
	r.value = value
	return nil
}

type moderationLockSettings struct {
	moderationEngineSettings
	locked []int64
}

func (r *moderationLockSettings) SetContentModerationConfig(_ context.Context, value string, ids []int64) error {
	r.value, r.locked = value, ids
	return nil
}

func TestContentModerationScopeUpdate(t *testing.T) {
	settings := &moderationLockSettings{}
	svc := service.NewContentModerationService(settings, nil, nil, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)
	router := gin.New()
	router.PUT("/config", NewContentModerationHandler(svc).UpdateConfig)
	put := func(body string) int {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPut, `/config`, strings.NewReader(body)))
		return w.Code
	}
	require.Equal(t, http.StatusBadRequest, put(`{"scope_rules":[null]}`))
	require.Empty(t, settings.value)
	require.Equal(t, http.StatusOK, put(`{"group_ids":[1],"scope_rules":[{"all_groups":false,"group_ids":[3,2]},{"all_groups":false,"group_ids":[2,4]}]}`))
	require.Equal(t, []int64{1, 2, 3, 4}, settings.locked)
	require.Equal(t, http.StatusOK, put(`{"record_non_hits":true}`))
	require.Equal(t, []int64{1, 2, 3, 4}, settings.locked)
}

func TestContentModerationEngineHandlerRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	settings := &moderationEngineSettings{value: `{"api_keys":["legacy-secret"],"model":"omni-moderation-latest"}`}
	svc := service.NewContentModerationService(settings, nil, nil, nil, nil, nil, nil, nil)
	h := NewContentModerationHandler(svc)
	router := gin.New()
	router.PUT("/config", h.UpdateConfig)
	router.GET("/config", h.GetConfig)
	body := `{"engine":"typesafe","engine_configs":{"typesafe":{"base_url":"https://api.typesafe.ai","model":"jev-latest","api_keys":["new-secret"],"thresholds":{"sexual":0.91}}}}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/config", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"engine":"typesafe"`)
	require.Contains(t, w.Body.String(), `"sexual":0.91`)
	require.NotContains(t, w.Body.String(), "new-secret")
	require.NotContains(t, w.Body.String(), "legacy-secret")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/config", nil))
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"engine_configs"`)
	require.Contains(t, w.Body.String(), `"model":"jev-latest"`)
	require.Contains(t, settings.value, "legacy-secret")
	require.Contains(t, settings.value, "new-secret")
}
