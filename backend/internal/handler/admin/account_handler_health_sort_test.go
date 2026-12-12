package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestSortAccountIDsByHealthScore(t *testing.T) {
	ids := []int64{30, 10, 20, 40}
	scores := map[int64]float64{
		10: 48.4, // 展示为 48
		20: 48.6, // 展示为 49
		30: 48.6, // 与 20 同分，按 ID 断开
		// 40 无记录，视为 100
	}

	asc := sortAccountIDsByHealthScore(ids, scores, "asc")
	require.Equal(t, []int64{10, 20, 30, 40}, asc)
	// 原切片不被改写，调用方还可以拿未排序的 ID。
	require.Equal(t, []int64{30, 10, 20, 40}, ids)

	desc := sortAccountIDsByHealthScore(ids, scores, "DESC")
	require.Equal(t, []int64{40, 30, 20, 10}, desc)
}

func TestSortAccountIDsByHealthScoreTreatsMissingAsFullScore(t *testing.T) {
	ids := sortAccountIDsByHealthScore([]int64{2, 1}, nil, "asc")
	require.Equal(t, []int64{1, 2}, ids)
}

func TestAccountHandlerListSortsByHealthScoreAcrossPages(t *testing.T) {
	now := time.Now().UTC()
	router, adminSvc := setupAccountListHealthRouter(
		map[int64]service.HealthScoreEntry{
			2: {Score: 20, UpdatedAt: now},
			1: {Score: 80, UpdatedAt: now},
		},
		nil,
	)
	adminSvc.accounts = []service.Account{
		{ID: 1, Name: "mid", Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, CreatedAt: now, UpdatedAt: now},
		{ID: 2, Name: "low", Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, CreatedAt: now, UpdatedAt: now},
		{ID: 3, Name: "full", Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, CreatedAt: now, UpdatedAt: now},
	}

	first := getAccountListPage(t, router, "/api/v1/admin/accounts?page=1&page_size=2&lite=1&sort_by=health&sort_order=asc")
	require.Equal(t, int64(3), first.Total)
	require.Equal(t, []int64{2, 1}, first.IDs)
	require.Equal(t, []float64{20, 80}, first.Scores)

	second := getAccountListPage(t, router, "/api/v1/admin/accounts?page=2&page_size=2&lite=1&sort_by=health_score&sort_order=asc")
	require.Equal(t, int64(3), second.Total)
	require.Equal(t, []int64{3}, second.IDs)
	require.Equal(t, []float64{100}, second.Scores)

	desc := getAccountListPage(t, router, "/api/v1/admin/accounts?page=1&page_size=2&lite=1&sort_by=health&sort_order=desc")
	require.Equal(t, []int64{3, 1}, desc.IDs)
	require.Equal(t, []float64{100, 80}, desc.Scores)
}

type accountListPage struct {
	Total  int64
	IDs    []int64
	Scores []float64
}

func getAccountListPage(t *testing.T, router http.Handler, rawURL string) accountListPage {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, rawURL, nil)
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var payload struct {
		Data struct {
			Items []map[string]any `json:"items"`
			Total int64            `json:"total"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))

	page := accountListPage{Total: payload.Data.Total}
	for _, item := range payload.Data.Items {
		id, ok := item["id"].(float64)
		require.True(t, ok)
		score, ok := item["health_score"].(float64)
		require.True(t, ok)
		page.IDs = append(page.IDs, int64(id))
		page.Scores = append(page.Scores, score)
	}
	return page
}
