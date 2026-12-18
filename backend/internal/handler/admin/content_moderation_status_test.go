package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type moderationStatusHandlerSettingRepo struct {
	service.SettingRepository
	values map[string]string
}

func (r *moderationStatusHandlerSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	if v, ok := r.values[key]; ok {
		return v, nil
	}
	return "", service.ErrSettingNotFound
}

func (r *moderationStatusHandlerSettingRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, key := range keys {
		if v, ok := r.values[key]; ok {
			out[key] = v
		}
	}
	return out, nil
}

type moderationStatusHandlerStubRepo struct {
	service.ContentModerationRepository
	totals   *service.ContentModerationMetricTotals
	lastFrom time.Time
	lastTo   time.Time
	aggCalls int
}

func (r *moderationStatusHandlerStubRepo) UpsertMetricBuckets(context.Context, []service.ContentModerationMetricBucket) error {
	return nil
}

func (r *moderationStatusHandlerStubRepo) AggregateMetricBuckets(_ context.Context, from, to time.Time) (*service.ContentModerationMetricTotals, error) {
	r.aggCalls++
	r.lastFrom = from
	r.lastTo = to
	if r.totals == nil {
		return &service.ContentModerationMetricTotals{}, nil
	}
	cp := *r.totals
	return &cp, nil
}

func (r *moderationStatusHandlerStubRepo) CleanupExpiredMetricBuckets(context.Context, time.Time) (int64, error) {
	return 0, nil
}

func TestContentModerationHandler_GetStatusRangeAndValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	settingRepo := &moderationStatusHandlerSettingRepo{values: map[string]string{}}
	modRepo := &moderationStatusHandlerStubRepo{
		totals: &service.ContentModerationMetricTotals{
			PreBlockChecked:        12,
			PreBlockAllowed:        8,
			PreBlockBlocked:        3,
			PreBlockErrors:         1,
			PreBlockLatencyTotalMS: 1200,
			AuditAPICalls:          9,
			AuditCacheHits:         3,
			AuditInputTokens:       25000,
			AuditOutputTokens:      40,
			AuditCostNanoUSD:       1_050_000,
		},
	}
	svc := service.NewContentModerationService(settingRepo, modRepo, nil, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)
	h := NewContentModerationHandler(svc)

	router := gin.New()
	router.GET("/admin/risk-control/status", h.GetStatus)

	t.Run("process scope without query params", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin/risk-control/status", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		var resp struct {
			Code int `json:"code"`
			Data struct {
				StatsScope        string  `json:"stats_scope"`
				StatsFrom         *string `json:"stats_from"`
				StatsTo           *string `json:"stats_to"`
				PreBlockChecked   int64   `json:"pre_block_checked"`
				AuditAPICalls     int64   `json:"audit_api_calls"`
				AuditCacheHits    int64   `json:"audit_cache_hits"`
				AuditInputTokens  int64   `json:"audit_input_tokens"`
				AuditOutputTokens int64   `json:"audit_output_tokens"`
				AuditCostUSD      float64 `json:"audit_cost_usd"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, service.ContentModerationStatsScopeProcess, resp.Data.StatsScope)
		require.Nil(t, resp.Data.StatsFrom)
		require.Nil(t, resp.Data.StatsTo)
		require.Equal(t, int64(0), resp.Data.PreBlockChecked)
		require.Equal(t, int64(0), resp.Data.AuditAPICalls)
		require.Equal(t, int64(0), resp.Data.AuditCacheHits)
		require.Equal(t, int64(0), resp.Data.AuditInputTokens)
		require.Equal(t, int64(0), resp.Data.AuditOutputTokens)
		require.Equal(t, float64(0), resp.Data.AuditCostUSD)
		require.Equal(t, 0, modRepo.aggCalls)
	})

	t.Run("range scope with RFC3339Nano and timezone offset", func(t *testing.T) {
		q := url.Values{}
		q.Set("from", "2026-12-19T00:00:00.123456Z")
		q.Set("to", "2026-12-19T12:00:00+08:00")
		req := httptest.NewRequest(http.MethodGet, "/admin/risk-control/status?"+q.Encode(), nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		var resp struct {
			Code int `json:"code"`
			Data struct {
				StatsScope           string  `json:"stats_scope"`
				StatsFrom            *string `json:"stats_from"`
				StatsTo              *string `json:"stats_to"`
				PreBlockChecked      int64   `json:"pre_block_checked"`
				PreBlockAllowed      int64   `json:"pre_block_allowed"`
				PreBlockBlocked      int64   `json:"pre_block_blocked"`
				PreBlockErrors       int64   `json:"pre_block_errors"`
				PreBlockAvgLatencyMS int64   `json:"pre_block_avg_latency_ms"`
				AuditAPICalls        int64   `json:"audit_api_calls"`
				AuditCacheHits       int64   `json:"audit_cache_hits"`
				AuditInputTokens     int64   `json:"audit_input_tokens"`
				AuditOutputTokens    int64   `json:"audit_output_tokens"`
				AuditCostUSD         float64 `json:"audit_cost_usd"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, service.ContentModerationStatsScopeRange, resp.Data.StatsScope)
		require.NotNil(t, resp.Data.StatsFrom)
		require.NotNil(t, resp.Data.StatsTo)
		require.Equal(t, int64(12), resp.Data.PreBlockChecked)
		require.Equal(t, int64(8), resp.Data.PreBlockAllowed)
		require.Equal(t, int64(3), resp.Data.PreBlockBlocked)
		require.Equal(t, int64(1), resp.Data.PreBlockErrors)
		require.Equal(t, int64(100), resp.Data.PreBlockAvgLatencyMS)
		require.Equal(t, int64(9), resp.Data.AuditAPICalls)
		require.Equal(t, int64(3), resp.Data.AuditCacheHits)
		require.Equal(t, int64(25000), resp.Data.AuditInputTokens)
		require.Equal(t, int64(40), resp.Data.AuditOutputTokens)
		require.InDelta(t, 0.00105, resp.Data.AuditCostUSD, 1e-12)
		require.Equal(t, 1, modRepo.aggCalls)
	})

	t.Run("exact 366 day range is allowed", func(t *testing.T) {
		q := url.Values{}
		q.Set("from", "2025-12-18T00:00:00Z")
		q.Set("to", "2026-12-19T00:00:00Z")
		req := httptest.NewRequest(http.MethodGet, "/admin/risk-control/status?"+q.Encode(), nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
	})

	invalidCases := []struct {
		name  string
		query url.Values
	}{
		{name: "only from", query: url.Values{"from": {"2026-12-19T00:00:00Z"}}},
		{name: "only to", query: url.Values{"to": {"2026-12-19T01:00:00Z"}}},
		{name: "invalid from format", query: url.Values{"from": {"2026-12-19"}, "to": {"2026-12-20T00:00:00Z"}}},
		{name: "invalid to format", query: url.Values{"from": {"2026-12-19T00:00:00Z"}, "to": {"not-a-time"}}},
		{name: "from equals to", query: url.Values{"from": {"2026-12-19T00:00:00Z"}, "to": {"2026-12-19T00:00:00Z"}}},
		{name: "from after to", query: url.Values{"from": {"2026-12-19T02:00:00Z"}, "to": {"2026-12-19T01:00:00Z"}}},
		{name: "exceeds 366 days", query: url.Values{"from": {"2025-12-18T00:00:00Z"}, "to": {"2026-12-19T00:00:01Z"}}},
	}

	for _, tc := range invalidCases {
		t.Run("bad request: "+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/admin/risk-control/status?"+tc.query.Encode(), nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusBadRequest, rec.Code)
		})
	}
}
