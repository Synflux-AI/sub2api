package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAdminUsageList_ExposesModerationSummaryAndFilters(t *testing.T) {
	status := service.ModerationUsageStatusPassed
	score := 0.42
	category := "harassment"
	tokens := 512
	errStatus := service.ModerationUsageStatusErrorBypass
	modErr := "typesafe API status 429"

	repo := &adminUsageRepoCaptureWithRows{
		rows: []service.UsageLog{
			{
				ID:                        1,
				UserID:                    10,
				APIKeyID:                  20,
				AccountID:                 30,
				RequestID:                 "req-mod-admin-1",
				Model:                     "gpt-5.4",
				RequestedModel:            "gpt-5.4",
				ModerationStatus:          &status,
				ModerationHighestScore:    &score,
				ModerationHighestCategory: &category,
				ModerationInputTokens:     &tokens,
			},
			{
				ID:             2,
				UserID:         10,
				APIKeyID:       20,
				AccountID:      30,
				RequestID:      "req-mod-admin-2",
				Model:          "gpt-5.4",
				RequestedModel: "gpt-5.4",
			},
			{
				ID:               3,
				UserID:           10,
				APIKeyID:         20,
				AccountID:        30,
				RequestID:        "req-mod-admin-3",
				Model:            "gpt-5.4",
				RequestedModel:   "gpt-5.4",
				ModerationStatus: &errStatus,
				ModerationError:  &modErr,
			},
		},
	}

	gin.SetMode(gin.TestMode)
	h := NewUsageHandler(service.NewUsageService(repo, nil, nil, nil), nil, nil, nil)
	r := gin.New()
	r.GET("/admin/usage", h.List)
	r.GET("/admin/usage/stats", h.Stats)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/usage?moderation_status=passed&moderation_score_min=0.3&moderation_score_max=0.75", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Equal(t, service.ModerationUsageStatusPassed, repo.listFilters.ModerationStatus)
	require.NotNil(t, repo.listFilters.ModerationScoreMin)
	require.InDelta(t, 0.3, *repo.listFilters.ModerationScoreMin, 1e-9)
	require.NotNil(t, repo.listFilters.ModerationScoreMax)
	require.InDelta(t, 0.75, *repo.listFilters.ModerationScoreMax, 1e-9)

	var resp struct {
		Data struct {
			Items []map[string]any `json:"items"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data.Items, 3)
	require.Equal(t, "passed", resp.Data.Items[0]["moderation_status"])
	require.InDelta(t, 0.42, resp.Data.Items[0]["moderation_highest_score"], 1e-9)
	require.Equal(t, "harassment", resp.Data.Items[0]["moderation_highest_category"])
	require.EqualValues(t, 512, resp.Data.Items[0]["moderation_input_tokens"])
	_, hasPassedErr := resp.Data.Items[0]["moderation_error"]
	require.False(t, hasPassedErr)

	// Legacy / unaudited row omits moderation fields cleanly.
	_, hasStatus := resp.Data.Items[1]["moderation_status"]
	_, hasScore := resp.Data.Items[1]["moderation_highest_score"]
	_, hasCategory := resp.Data.Items[1]["moderation_highest_category"]
	_, hasTokens := resp.Data.Items[1]["moderation_input_tokens"]
	_, hasError := resp.Data.Items[1]["moderation_error"]
	require.False(t, hasStatus)
	require.False(t, hasScore)
	require.False(t, hasCategory)
	require.False(t, hasTokens)
	require.False(t, hasError)

	require.Equal(t, "error_bypass", resp.Data.Items[2]["moderation_status"])
	require.Equal(t, "typesafe API status 429", resp.Data.Items[2]["moderation_error"])

	// Stats endpoint also parses and forwards moderation filters.
	statsRec := httptest.NewRecorder()
	r.ServeHTTP(statsRec, httptest.NewRequest(http.MethodGet, "/admin/usage/stats?nocache=1&moderation_status=none", nil))
	require.Equal(t, http.StatusOK, statsRec.Code, statsRec.Body.String())
	require.Equal(t, service.ModerationUsageStatusFilterNone, repo.statsFilters.ModerationStatus)
}

func TestAdminUsageList_InvalidModerationFilterValuesReturn400(t *testing.T) {
	repo := &adminUsageRepoCapture{}
	router := newAdminUsageRequestTypeTestRouter(repo)

	cases := []string{
		"/admin/usage?moderation_status=unknown",
		"/admin/usage?moderation_score_min=-0.1",
		"/admin/usage?moderation_score_min=1.2",
		"/admin/usage?moderation_score_max=abc",
		"/admin/usage?moderation_score_min=0.8&moderation_score_max=0.3",
		"/admin/usage?moderation_score_min=NaN",
		"/admin/usage?moderation_score_max=Inf",
		"/admin/usage/stats?moderation_status=invalid",
		"/admin/usage/stats?moderation_score_min=0.9&moderation_score_max=0.5",
	}
	for _, url := range cases {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
		require.Equal(t, http.StatusBadRequest, rec.Code, "expected 400 for %s, got %d: %s", url, rec.Code, rec.Body.String())
	}
}

func TestUsageStatsCacheKey_DifferentiatesModerationFilters(t *testing.T) {
	minA, maxA := 0.3, 0.7
	minB := 0.4
	keyBase := usageStatsCacheKey(usagestats.UsageLogFilters{})
	keyStatus := usageStatsCacheKey(usagestats.UsageLogFilters{ModerationStatus: service.ModerationUsageStatusPassed})
	keyRangeA := usageStatsCacheKey(usagestats.UsageLogFilters{ModerationScoreMin: &minA, ModerationScoreMax: &maxA})
	keyRangeB := usageStatsCacheKey(usagestats.UsageLogFilters{ModerationScoreMin: &minB, ModerationScoreMax: &maxA})
	require.NotEqual(t, keyBase, keyStatus)
	require.NotEqual(t, keyBase, keyRangeA)
	require.NotEqual(t, keyRangeA, keyRangeB)
}

type adminUsageRepoCaptureWithRows struct {
	adminUsageRepoCapture
	rows []service.UsageLog
}

func (r *adminUsageRepoCaptureWithRows) ListWithFilters(_ context.Context, params pagination.PaginationParams, filters usagestats.UsageLogFilters) ([]service.UsageLog, *pagination.PaginationResult, error) {
	r.listParams = params
	r.listFilters = filters
	return r.rows, &pagination.PaginationResult{
		Total:    int64(len(r.rows)),
		Page:     params.Page,
		PageSize: params.PageSize,
		Pages:    1,
	}, nil
}
