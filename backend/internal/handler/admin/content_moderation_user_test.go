package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type customerModerationSettings struct{ moderationEngineSettings }

func (*customerModerationSettings) GetMultiple(context.Context, []string) (map[string]string, error) {
	return nil, nil
}

type myModerationRepo struct {
	service.ContentModerationRepository
	filter service.ContentModerationLogFilter
	ids    []int64
}

func (r *myModerationRepo) ListLogs(_ context.Context, f service.ContentModerationLogFilter) ([]service.ContentModerationLog, *pagination.PaginationResult, error) {
	r.filter = f
	return []service.ContentModerationLog{{
		Action:         "upstream_block",
		SessionKey:     "7:secret-key",
		InputExcerpt:   "secret",
		Error:          "secret",
		MatchedKeyword: "secret",
		UserEmail:      "secret",
		EngineMeta: &service.ContentModerationEngineMeta{
			SessionCooldown: &service.SessionCooldownMetadata{
				SessionKey:    "7:secret-key",
				MatchBy:       "header",
				SourceTraceID: "trace-secret",
			},
		},
	}}, &pagination.PaginationResult{Total: 1, Page: 1, PageSize: 20}, nil
}
func (r *myModerationRepo) ModerationKeyStats(_ context.Context, id int64, _ *service.ContentModerationConfig) ([]service.ModerationKeyStat, error) {
	r.ids = append(r.ids, id)
	return nil, nil
}
func (r *myModerationRepo) CountFlaggedByUserSince(_ context.Context, id int64, _ time.Time, _ bool, _ string) (int, bool, error) {
	r.ids = append(r.ids, id)
	return 3, false, nil
}

func TestContentModerationBanConfig(t *testing.T) {
	h := NewContentModerationHandler(service.NewContentModerationService(&moderationEngineSettings{}, nil, nil, nil, nil, nil, nil, nil))
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"ban_scope":"other"}`, 400}, {`{"burst_window_minutes":0}`, 400}, {`{"severe_ban_threshold":-1}`, 400},
		{`{"ban_scope":"api_key","burst_ban_threshold":8,"multi_key_escalation_threshold":4}`, 200},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("PUT", "/config", strings.NewReader(tc.body))
		h.UpdateConfig(c)
		require.Equal(t, tc.status, w.Code)
		if tc.status == 200 {
			require.Contains(t, w.Body.String(), `"burst_ban_threshold":8`)
			require.Contains(t, w.Body.String(), `"multi_key_escalation_threshold":4`)
		}
	}
}

func TestContentModerationSessionCooldownConfig(t *testing.T) {
	settings := &moderationEngineSettings{}
	h := NewContentModerationHandler(service.NewContentModerationService(settings, nil, nil, nil, nil, nil, nil, nil))
	const path = "/api/v1/admin/risk-control/config"
	router := gin.New()
	router.PUT(path, h.UpdateConfig)

	for _, tc := range []struct {
		body    string
		enabled bool
	}{
		{`{"session_cooldown_enabled":true,"session_cooldown_ttl_seconds":900,"multi_key_escalation_threshold":0}`, true},
		{`{"session_cooldown_enabled":false}`, false},
	} {
		req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		var stored map[string]any
		var response struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(settings.value), &stored))
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		for _, config := range []map[string]any{stored, response.Data} {
			require.Equal(t, tc.enabled, config["session_cooldown_enabled"])
			require.Equal(t, float64(900), config["session_cooldown_ttl_seconds"])
			require.Equal(t, float64(0), config["multi_key_escalation_threshold"])
		}
	}
}

func TestContentModerationCustomerIsolation(t *testing.T) {
	repo := &myModerationRepo{}
	h := NewContentModerationHandler(service.NewContentModerationService(&customerModerationSettings{}, repo, nil, nil, nil, nil, nil, nil))
	t.Cleanup(h.service.Stop)
	for _, handle := range []gin.HandlerFunc{h.MyLogs, h.MySummary} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/?user_id=99&api_key_id=7&result=pass", nil)
		handle(c)
		require.Equal(t, 401, w.Code)
		w = httptest.NewRecorder()
		c, _ = gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/?user_id=99&api_key_id=7&result=pass&session_key=attacker-key", nil)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 12})
		handle(c)
		require.Equal(t, 200, w.Code)
		require.NotContains(t, w.Body.String(), "secret")
		require.NotContains(t, w.Body.String(), "input_excerpt")
		require.NotContains(t, w.Body.String(), "session_key")
		require.NotContains(t, w.Body.String(), "engine_meta")
		require.NotContains(t, w.Body.String(), "session_cooldown")
	}
	require.Equal(t, int64(12), *repo.filter.UserID)
	require.Equal(t, int64(7), *repo.filter.APIKeyID)
	require.Equal(t, "blocked", repo.filter.Result)
	require.Empty(t, repo.filter.SessionKey)
	require.Equal(t, []int64{12, 12}, repo.ids)
}

func TestContentModerationAdminListLogsSessionKeyFilter(t *testing.T) {
	repo := &myModerationRepo{}
	h := NewContentModerationHandler(service.NewContentModerationService(&customerModerationSettings{}, repo, nil, nil, nil, nil, nil, nil))
	t.Cleanup(h.service.Stop)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/logs?session_key=7:secret-key", nil)
	h.ListLogs(c)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "7:secret-key", repo.filter.SessionKey)
	require.Contains(t, w.Body.String(), `"session_key":"7:secret-key"`)
	require.Contains(t, w.Body.String(), `"session_cooldown"`)
	require.Contains(t, w.Body.String(), `"source_trace_id":"trace-secret"`)
}

func TestContentModerationEmailOnAutoBanConfig(t *testing.T) {
	settings := &moderationEngineSettings{}
	h := NewContentModerationHandler(service.NewContentModerationService(settings, nil, nil, nil, nil, nil, nil, nil))
	const path = "/api/v1/admin/risk-control/config"
	router := gin.New()
	router.GET(path, h.GetConfig)
	router.PUT(path, h.UpdateConfig)

	getResp := httptest.NewRecorder()
	router.ServeHTTP(getResp, httptest.NewRequest(http.MethodGet, path, nil))
	require.Equal(t, http.StatusOK, getResp.Code, getResp.Body.String())
	var initial struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(getResp.Body.Bytes(), &initial))
	require.Equal(t, true, initial.Data["email_on_auto_ban"])

	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"email_on_auto_ban":false}`, false},
		{`{}`, false},
		{`{"email_on_auto_ban":true}`, true},
	} {
		req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		var stored map[string]any
		var response struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(settings.value), &stored))
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		require.Equal(t, tc.want, stored["email_on_auto_ban"])
		require.Equal(t, tc.want, response.Data["email_on_auto_ban"])
	}
}
