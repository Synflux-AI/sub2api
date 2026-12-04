package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
)

const parameterLimitTestDriverName = "sub2api_param_limit_test"

var registerParameterLimitTestDriverOnce sync.Once

func TestAccountsToService_LargeActiveAccountSetDoesNotExceedPostgresParameterLimit(t *testing.T) {
	repo := newParameterLimitAccountRepo(t)

	accounts := make([]*dbent.Account, 0, 65536)
	for i := range 65536 {
		accounts = append(accounts, &dbent.Account{
			ID:          int64(i + 1),
			Name:        "large-active",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeOAuth,
			Credentials: map[string]any{},
			Extra:       map[string]any{},
			Status:      service.StatusActive,
			Schedulable: true,
		})
	}

	got, err := repo.accountsToService(context.Background(), accounts)
	require.NoError(t, err)
	require.Len(t, got, len(accounts))
}

func newParameterLimitAccountRepo(t *testing.T) *accountRepository {
	t.Helper()

	registerParameterLimitTestDriverOnce.Do(func() {
		sql.Register(parameterLimitTestDriverName, parameterLimitDriver{})
	})

	db, err := sql.Open(parameterLimitTestDriverName, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	drv := entsql.OpenDB(dialect.Postgres, db)
	client := dbent.NewClient(dbent.Driver(drv))
	t.Cleanup(func() { _ = client.Close() })

	return newAccountRepositoryWithSQL(client, nil, nil)
}

type parameterLimitDriver struct{}

func (parameterLimitDriver) Open(string) (driver.Conn, error) {
	return parameterLimitConn{}, nil
}

type parameterLimitConn struct{}

func (parameterLimitConn) Prepare(query string) (driver.Stmt, error) {
	return parameterLimitStmt{query: query}, nil
}

func (parameterLimitConn) Close() error {
	return nil
}

func (parameterLimitConn) Begin() (driver.Tx, error) {
	return parameterLimitTx{}, nil
}

func (parameterLimitConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return queryWithParameterLimit(query, args)
}

type parameterLimitStmt struct {
	query string
}

func (s parameterLimitStmt) Close() error {
	return nil
}

func (s parameterLimitStmt) NumInput() int {
	return -1
}

func (s parameterLimitStmt) Exec(args []driver.Value) (driver.Result, error) {
	return driver.RowsAffected(0), parameterLimitError(len(args))
}

func (s parameterLimitStmt) Query(args []driver.Value) (driver.Rows, error) {
	namedArgs := make([]driver.NamedValue, len(args))
	for i, arg := range args {
		namedArgs[i] = driver.NamedValue{Ordinal: i + 1, Value: arg}
	}
	return queryWithParameterLimit(s.query, namedArgs)
}

type parameterLimitTx struct{}

func (parameterLimitTx) Commit() error {
	return nil
}

func (parameterLimitTx) Rollback() error {
	return nil
}

func queryWithParameterLimit(query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := parameterLimitError(len(args)); err != nil {
		return nil, err
	}
	return parameterLimitRows{columns: columnsForParameterLimitQuery(query)}, nil
}

func parameterLimitError(paramCount int) error {
	if paramCount <= 65535 {
		return nil
	}
	return fmt.Errorf("pq: got %d parameters but PostgreSQL only supports 65535 parameters", paramCount)
}

func columnsForParameterLimitQuery(query string) []string {
	if query == "" {
		return nil
	}
	return []string{"account_id", "group_id", "priority", "created_at"}
}

type parameterLimitRows struct {
	columns []string
}

func (r parameterLimitRows) Columns() []string {
	return r.columns
}

func (parameterLimitRows) Close() error {
	return nil
}

func (parameterLimitRows) Next([]driver.Value) error {
	return io.EOF
}

func TestAccountRepoListWithFilters_ProxyIDSQL(t *testing.T) {
	proxyID := int64(12)
	zero := int64(0)

	tests := []struct {
		name      string
		proxyID   *int64
		wantCheck func(query string) error
		wantArgs  []driver.Value
	}{
		{
			name:    "omitted proxy_id skips proxy predicate",
			proxyID: nil,
			wantCheck: func(query string) error {
				if strings.Contains(query, `"accounts"."proxy_id" =`) || strings.Contains(query, `"accounts"."proxy_id" IS NULL`) {
					return fmt.Errorf("unexpected proxy_id WHERE predicate: %s", query)
				}
				return nil
			},
			wantArgs: nil,
		},
		{
			name:    "positive proxy_id matches exact proxy",
			proxyID: &proxyID,
			wantCheck: func(query string) error {
				if !strings.Contains(query, `"accounts"."proxy_id" =`) {
					return fmt.Errorf("expected proxy_id equality predicate: %s", query)
				}
				return nil
			},
			wantArgs: []driver.Value{int64(12)},
		},
		{
			name:    "zero proxy_id matches direct accounts (IS NULL)",
			proxyID: &zero,
			wantCheck: func(query string) error {
				if !strings.Contains(query, `"accounts"."proxy_id" IS NULL`) {
					return fmt.Errorf("expected proxy_id IS NULL predicate: %s", query)
				}
				return nil
			},
			wantArgs: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matcher := sqlmock.QueryMatcherFunc(func(_, actual string) error {
				return tt.wantCheck(actual)
			})
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(matcher))
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })

			client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			t.Cleanup(func() { _ = client.Close() })

			mock.ExpectQuery("count").
				WithArgs(tt.wantArgs...).
				WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
			mock.ExpectQuery("select").
				WithArgs(tt.wantArgs...).
				WillReturnRows(sqlmock.NewRows([]string{"id"}))

			repo := newAccountRepositoryWithSQL(client, db, nil)
			items, page, err := repo.ListWithFilters(
				context.Background(),
				pagination.PaginationParams{Page: 1, PageSize: 20},
				"", "", "", "", 0, "", tt.proxyID,
			)
			require.NoError(t, err)
			require.Zero(t, page.Total)
			require.Empty(t, items)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestAccountRepoListWithFilters_ProxyIDSQLite(t *testing.T) {
	db, err := sql.Open("sqlite", "file:account_repo_proxy_filter_test?mode=memory&cache=shared")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
	t.Cleanup(func() { _ = client.Close() })

	ctx := context.Background()
	proxy1, err := client.Proxy.Create().
		SetName("proxy-one").
		SetProtocol("http").
		SetHost("192.0.2.1").
		SetPort(8080).
		SetStatus(service.StatusActive).
		Save(ctx)
	require.NoError(t, err)
	proxy2, err := client.Proxy.Create().
		SetName("proxy-two").
		SetProtocol("socks5").
		SetHost("192.0.2.2").
		SetPort(1080).
		SetStatus(service.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.Account.Create().
		SetName("acc-proxy-1").
		SetPlatform(service.PlatformOpenAI).
		SetType(service.AccountTypeAPIKey).
		SetStatus(service.StatusActive).
		SetProxyID(proxy1.ID).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.Account.Create().
		SetName("acc-proxy-2").
		SetPlatform(service.PlatformOpenAI).
		SetType(service.AccountTypeAPIKey).
		SetStatus(service.StatusActive).
		SetProxyID(proxy2.ID).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.Account.Create().
		SetName("acc-direct").
		SetPlatform(service.PlatformOpenAI).
		SetType(service.AccountTypeAPIKey).
		SetStatus(service.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	repo := newAccountRepositoryWithSQL(client, db, nil)
	zero := int64(0)

	allItems, allPage, err := repo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 20}, "", "", "", "", 0, "")
	require.NoError(t, err)
	require.Equal(t, int64(3), allPage.Total)
	require.Len(t, allItems, 3)

	boundItems, boundPage, err := repo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 20}, "", "", "", "", 0, "", &proxy1.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), boundPage.Total)
	require.Len(t, boundItems, 1)
	require.Equal(t, "acc-proxy-1", boundItems[0].Name)
	require.NotNil(t, boundItems[0].ProxyID)
	require.Equal(t, proxy1.ID, *boundItems[0].ProxyID)
	require.NotNil(t, boundItems[0].Proxy)
	require.Equal(t, "proxy-one", boundItems[0].Proxy.Name)

	directItems, directPage, err := repo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 20}, "", "", "", "", 0, "", &zero)
	require.NoError(t, err)
	require.Equal(t, int64(1), directPage.Total)
	require.Len(t, directItems, 1)
	require.Equal(t, "acc-direct", directItems[0].Name)
	require.Nil(t, directItems[0].ProxyID)
	require.Nil(t, directItems[0].Proxy)

	allDirect, err := repo.ListAllWithFilters(ctx, "", "", "", "", 0, "", &zero)
	require.NoError(t, err)
	require.Len(t, allDirect, 1)
	require.Equal(t, "acc-direct", allDirect[0].Name)
}
