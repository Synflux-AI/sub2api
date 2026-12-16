package admin

import (
	"context"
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
	return []service.ContentModerationLog{{Action: "upstream_block", InputExcerpt: "secret", Error: "secret", MatchedKeyword: "secret", UserEmail: "secret"}}, &pagination.PaginationResult{Total: 1, Page: 1, PageSize: 20}, nil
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
		c.Request = httptest.NewRequest("GET", "/?user_id=99&api_key_id=7&result=pass", nil)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 12})
		handle(c)
		require.Equal(t, 200, w.Code)
		require.NotContains(t, w.Body.String(), "secret")
		require.NotContains(t, w.Body.String(), "input_excerpt")
	}
	require.Equal(t, int64(12), *repo.filter.UserID)
	require.Equal(t, int64(7), *repo.filter.APIKeyID)
	require.Equal(t, "blocked", repo.filter.Result)
	require.Equal(t, []int64{12, 12}, repo.ids)
}
