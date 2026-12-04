package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func proxyColumns() []string {
	return []string{
		"id", "created_at", "updated_at", "deleted_at", "name", "protocol", "host", "port",
		"username", "password", "status", "expires_at", "fallback_mode", "backup_proxy_id", "expiry_warn_days",
	}
}

func newSearchQueryMatcher(wantAccountID bool) sqlmock.QueryMatcher {
	return sqlmock.QueryMatcherFunc(func(expected, actual string) error {
		switch expected {
		case "count", "select":
			if !strings.Contains(actual, `"proxies"."name" ILIKE`) ||
				!strings.Contains(actual, `"proxies"."host" ILIKE`) ||
				!strings.Contains(actual, `"accounts"."deleted_at" IS NULL`) ||
				!strings.Contains(actual, `"accounts"."name" ILIKE`) ||
				!strings.Contains(actual, `"accounts"."notes" ILIKE`) ||
				!strings.Contains(actual, "EXISTS") ||
				!strings.Contains(actual, " OR ") {
				return fmt.Errorf("expected case-insensitive OR search across proxy name/host and non-deleted account name/notes, got: %s", actual)
			}
			hasAccountIDPredicate := strings.Contains(actual, `"accounts"."id" =`)
			if wantAccountID && !hasAccountIDPredicate {
				return fmt.Errorf("expected positive numeric search to match account id, got: %s", actual)
			}
			if !wantAccountID && hasAccountIDPredicate {
				return fmt.Errorf("did not expect account id predicate for non-positive/text search, got: %s", actual)
			}
		case "account_counts":
			if !strings.Contains(actual, "FROM accounts") {
				return fmt.Errorf("expected account counts query, got: %s", actual)
			}
		}
		return nil
	})
}

func TestProxyRepoSearchByNameOrHostSQL(t *testing.T) {
	t.Run("ListWithFilters matches name, host, or bound account case-insensitively", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(newSearchQueryMatcher(false)))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		t.Cleanup(func() { _ = client.Close() })

		now := time.Now()
		mock.ExpectQuery("count").
			WithArgs("%192.168.1%", "%192.168.1%", "%192.168.1%", "%192.168.1%").
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
		mock.ExpectQuery("select").
			WithArgs("%192.168.1%", "%192.168.1%", "%192.168.1%", "%192.168.1%").
			WillReturnRows(sqlmock.NewRows(proxyColumns()).AddRow(
				int64(42), now, now, nil, "tokyo-node", "socks5", "192.168.1.50", 1080,
				nil, nil, service.StatusActive, nil, service.FallbackModeNone, nil, 7,
			))

		repo := newProxyRepositoryWithSQL(client, db)
		items, page, err := repo.ListWithFilters(
			context.Background(),
			pagination.PaginationParams{Page: 1, PageSize: 20},
			"",
			"",
			" 192.168.1 ",
		)
		require.NoError(t, err)
		require.Equal(t, int64(1), page.Total)
		require.Len(t, items, 1)
		require.Equal(t, "192.168.1.50", items[0].Host)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("ListWithFiltersAndAccountCount matches name, host, or bound account case-insensitively", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(newSearchQueryMatcher(false)))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		t.Cleanup(func() { _ = client.Close() })

		now := time.Now()
		mock.ExpectQuery("count").
			WithArgs("%proxy.example%", "%proxy.example%", "%proxy.example%", "%proxy.example%").
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
		mock.ExpectQuery("select").
			WithArgs("%proxy.example%", "%proxy.example%", "%proxy.example%", "%proxy.example%").
			WillReturnRows(sqlmock.NewRows(proxyColumns()).AddRow(
				int64(7), now, now, nil, "us-west", "http", "Proxy.Example.net", 8080,
				nil, nil, service.StatusActive, nil, service.FallbackModeNone, nil, 7,
			))
		mock.ExpectQuery("account_counts").
			WillReturnRows(sqlmock.NewRows([]string{"proxy_id", "count"}).AddRow(int64(7), int64(3)))

		repo := newProxyRepositoryWithSQL(client, db)
		items, page, err := repo.ListWithFiltersAndAccountCount(
			context.Background(),
			pagination.PaginationParams{Page: 1, PageSize: 20},
			"",
			"",
			"Proxy.Example",
		)
		require.NoError(t, err)
		require.Equal(t, int64(1), page.Total)
		require.Len(t, items, 1)
		require.Equal(t, "Proxy.Example.net", items[0].Host)
		require.Equal(t, int64(3), items[0].AccountCount)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("ListWithFilters matches positive integer search against bound account ID", func(t *testing.T) {
		db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(newSearchQueryMatcher(true)))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		t.Cleanup(func() { _ = client.Close() })

		now := time.Now()
		mock.ExpectQuery("count").
			WithArgs("%1024%", "%1024%", "%1024%", "%1024%", int64(1024)).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
		mock.ExpectQuery("select").
			WithArgs("%1024%", "%1024%", "%1024%", "%1024%", int64(1024)).
			WillReturnRows(sqlmock.NewRows(proxyColumns()).AddRow(
				int64(9), now, now, nil, "node-a", "http", "192.0.2.9", 8080,
				nil, nil, service.StatusActive, nil, service.FallbackModeNone, nil, 7,
			))

		repo := newProxyRepositoryWithSQL(client, db)
		items, page, err := repo.ListWithFilters(
			context.Background(),
			pagination.PaginationParams{Page: 1, PageSize: 20},
			"",
			"",
			" 1024 ",
		)
		require.NoError(t, err)
		require.Equal(t, int64(1), page.Total)
		require.Len(t, items, 1)
		require.Equal(t, int64(9), items[0].ID)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	for _, rawSearch := range []string{"0", "-7"} {
		t.Run("ListWithFilters skips account ID predicate for non-positive "+rawSearch, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(newSearchQueryMatcher(false)))
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })

			client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			t.Cleanup(func() { _ = client.Close() })

			pattern := "%" + rawSearch + "%"
			mock.ExpectQuery("count").
				WithArgs(pattern, pattern, pattern, pattern).
				WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
			mock.ExpectQuery("select").
				WithArgs(pattern, pattern, pattern, pattern).
				WillReturnRows(sqlmock.NewRows(proxyColumns()))

			repo := newProxyRepositoryWithSQL(client, db)
			items, page, err := repo.ListWithFilters(
				context.Background(),
				pagination.PaginationParams{Page: 1, PageSize: 20},
				"",
				"",
				rawSearch,
			)
			require.NoError(t, err)
			require.Zero(t, page.Total)
			require.Empty(t, items)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestProxyRepoSearchByBoundAccountSQLite(t *testing.T) {
	db, err := sql.Open("sqlite", "file:proxy_repo_search_sqlite_test?mode=memory&cache=shared")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
	t.Cleanup(func() { _ = client.Close() })

	ctx := context.Background()
	repo := newProxyRepositoryWithSQL(client, db)

	pBound := &service.Proxy{Name: "us-node", Protocol: "http", Host: "us-edge.example.net", Port: 8080, Status: service.StatusActive}
	require.NoError(t, repo.Create(ctx, pBound))
	pDeletedAcc := &service.Proxy{Name: "eu-node", Protocol: "socks5", Host: "eu-edge.example.net", Port: 1080, Status: service.StatusActive}
	require.NoError(t, repo.Create(ctx, pDeletedAcc))
	pDirect := &service.Proxy{Name: "direct-node", Protocol: "http", Host: "direct-edge.example.net", Port: 8888, Status: service.StatusActive}
	require.NoError(t, repo.Create(ctx, pDirect))

	acc1, err := client.Account.Create().
		SetName("Alpha-Channel").
		SetNotes("vip-route-primary").
		SetPlatform(service.PlatformOpenAI).
		SetType(service.AccountTypeAPIKey).
		SetStatus(service.StatusActive).
		SetProxyID(pBound.ID).
		Save(ctx)
	require.NoError(t, err)

	// 同一代理挂两个都命中同一关键词的账号，验证 EXISTS 不会造成总数或行重复。
	_, err = client.Account.Create().
		SetName("Alpha-Channel-Backup").
		SetNotes("secondary").
		SetPlatform(service.PlatformOpenAI).
		SetType(service.AccountTypeAPIKey).
		SetStatus(service.StatusActive).
		SetProxyID(pBound.ID).
		Save(ctx)
	require.NoError(t, err)

	accDeleted, err := client.Account.Create().
		SetName("Deleted-Channel").
		SetNotes("deleted-vip-note").
		SetPlatform(service.PlatformAnthropic).
		SetType(service.AccountTypeOAuth).
		SetStatus(service.StatusActive).
		SetProxyID(pDeletedAcc.ID).
		SetDeletedAt(time.Now().UTC()).
		Save(ctx)
	require.NoError(t, err)

	tests := []struct {
		name      string
		search    string
		wantIDs   []int64
		wantTotal int64
	}{
		{name: "match proxy name", search: "direct-node", wantIDs: []int64{pDirect.ID}, wantTotal: 1},
		{name: "match proxy host", search: "direct-edge.example", wantIDs: []int64{pDirect.ID}, wantTotal: 1},
		{name: "match bound account name fold without duplicates", search: "ALPHA-CHANNEL", wantIDs: []int64{pBound.ID}, wantTotal: 1},
		{name: "match bound account notes fold", search: "VIP-ROUTE", wantIDs: []int64{pBound.ID}, wantTotal: 1},
		{name: "match bound account exact numeric id", search: " " + strconv.FormatInt(acc1.ID, 10) + " ", wantIDs: []int64{pBound.ID}, wantTotal: 1},
		{name: "exclude soft-deleted account by name", search: "Deleted-Channel", wantIDs: nil, wantTotal: 0},
		{name: "exclude soft-deleted account by notes", search: "deleted-vip-note", wantIDs: nil, wantTotal: 0},
		{name: "exclude soft-deleted account by id", search: strconv.FormatInt(accDeleted.ID, 10), wantIDs: nil, wantTotal: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			items, pageResult, listErr := repo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 20}, "", "", tt.search)
			require.NoError(t, listErr)
			require.Equal(t, tt.wantTotal, pageResult.Total)
			gotIDs := make([]int64, 0, len(items))
			for _, item := range items {
				gotIDs = append(gotIDs, item.ID)
			}
			require.ElementsMatch(t, tt.wantIDs, gotIDs)

			withCount, countPage, countErr := repo.ListWithFiltersAndAccountCount(ctx, pagination.PaginationParams{Page: 1, PageSize: 20}, "", "", tt.search)
			require.NoError(t, countErr)
			require.Equal(t, tt.wantTotal, countPage.Total)
			gotCountIDs := make([]int64, 0, len(withCount))
			for _, item := range withCount {
				gotCountIDs = append(gotCountIDs, item.ID)
			}
			require.ElementsMatch(t, tt.wantIDs, gotCountIDs)
		})
	}
}
