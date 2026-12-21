package repository

import (
	"context"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAccountMetricPage(t *testing.T) {
	rows := []accountMetric{{4, 0, false}, {3, 75, true}, {5, 0, false}, {2, 0, true}, {1, 75, true}}
	for order, want := range map[string][]int64{"asc": {2, 1, 3, 4, 5}, "desc": {1, 3, 2, 4, 5}} {
		ids := sortedAccountMetricIDs(rows, pagination.PaginationParams{SortOrder: order})
		var got []int64
		for page := 1; page <= 4; page++ {
			got = append(got, accountMetricPage(ids, pagination.PaginationParams{Page: page, PageSize: 2, SortOrder: order})...)
		}
		require.Equal(t, want, got)
	}
}

func TestAccountListMetricBatches(t *testing.T) {
	client, mock := newOllamaCloudUsageRepositoryTestClient(t)
	first := sqlmock.NewRows([]string{"id"})
	for id := 1; id <= 500; id++ {
		first.AddRow(id)
	}
	query := `SELECT .* FROM "accounts" WHERE .*"id" > .* ORDER BY .*"id" LIMIT 500`
	mock.ExpectQuery(query).WithArgs(0).WillReturnRows(first)
	mock.ExpectQuery(query).WithArgs(500).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(501))
	metrics := &service.AccountListMetrics{Counts: map[int64]int{1: 0, 501: 9}}
	ids, err := collectAccountMetricIDs(context.Background(), client.Account.Query(), pagination.PaginationParams{SortBy: "capacity", SortOrder: "desc"}, metrics)
	require.NoError(t, err)
	require.Len(t, ids, 501)
	require.Equal(t, []int64{501, 1, 2}, ids[:3])
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountListMetricProjection(t *testing.T) {
	client, mock := newOllamaCloudUsageRepositoryTestClient(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mock.ExpectQuery(`SELECT .*extra.*CASE WHEN .* AS credentials FROM "accounts"`).WillReturnRows(sqlmock.NewRows([]string{"id", "platform", "type", "extra", "credentials"}).
		AddRow(1, "openai", "oauth", []byte(`{"codex_5h_used_percent":80,"codex_5h_reset_at":"2025-12-31T00:00:00Z","codex_7d_used_percent":20}`), nil).
		AddRow(2, "anthropic", "setup-token", []byte(`{"session_window_utilization":0.25,"passive_usage_7d_utilization":0.5}`), nil).
		AddRow(3, "openai", "oauth", []byte(`{"codex_5h_used_percent":"unknown"}`), nil))
	accounts, err := accountUsageBatch(context.Background(), client.Account.Query(), false, &service.AccountListMetrics{})
	require.NoError(t, err)
	for i, want := range [][2]float64{{0, 20}, {25, 50}, {0, 0}} {
		for j, percent := range want {
			value, ok := accounts[i].AccountListUsagePercent(j == 1, now)
			require.Equal(t, i != 2, ok)
			require.Equal(t, percent, value)
		}
	}
	mock.ExpectQuery(`SELECT .*jsonb_build_object.* AS extra FROM "accounts"`).WillReturnRows(sqlmock.NewRows([]string{"id", "platform", "type", "extra"}).
		AddRow(1, "openai", "oauth", []byte(`{"codex_reset_credit_snapshot":{"available_count":3,"credits":[{"expires_at":"2025-01-01"},{"expires_at":"2099-01-01"}]}}`)).
		AddRow(2, "openai", "oauth", []byte(`{"codex_reset_credit_snapshot":{"available_count":0}}`)).
		AddRow(3, "openai", "oauth", []byte(`{"codex_reset_credit_snapshot":{"available_count":1,"credits":[{"expires_at":"2000-01-01"}]}}`)).
		AddRow(4, "anthropic", "oauth", []byte(`{}`)))
	accounts, err = accountUsageBatch(context.Background(), client.Account.Query(), true, &service.AccountListMetrics{})
	require.NoError(t, err)
	for i, want := range []float64{1, 0, 0, 0} {
		value, ok := accounts[i].AccountListResetCount(now)
		require.Equal(t, i < 2, ok)
		require.Equal(t, want, value)
	}
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountListDesktopOrder(t *testing.T) {
	for _, key := range []string{"groups", "platform_type", "groups; DROP TABLE accounts"} {
		builder := entsql.Dialect(dialect.Postgres)
		selector := builder.Select().From(builder.Table("accounts"))
		for _, order := range accountListOrder(pagination.PaginationParams{SortBy: key, SortOrder: "desc"}) {
			order(selector)
		}
		query, _ := selector.Query()
		require.NotContains(t, query, "DROP")
		switch key {
		case "groups":
			require.Contains(t, query, "array_agg(g.name ORDER BY g.name)")
			require.Contains(t, query, "DESC NULLS LAST")
		case "platform_type":
			require.Contains(t, query, `"platform" DESC, "accounts"."type" DESC`)
		default:
			require.Contains(t, query, `"name" DESC`)
		}
	}
}
