//go:build unit

package repository

import (
	"context"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/stretchr/testify/require"
)

// TestAffiliateRepository_AccrueQuotaWithCap_LocksAndTruncatesInSingleTx verifies that
// perInviteeCap enforcement acquires row-level FOR UPDATE locks in ascending user_id order,
// sums existing accruals, truncates to remaining capacity, updates user_affiliates, and inserts
// the ledger entry all inside one transaction.
func TestAffiliateRepository_AccrueQuotaWithCap_LocksAndTruncatesInSingleTx(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	repo := NewAffiliateRepository(client, db)

	orderID := int64(77)

	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT user_id\s+FROM user_affiliates\s+WHERE user_id IN \(\$1, \$2\)\s+ORDER BY user_id ASC\s+FOR UPDATE`).
		WithArgs(int64(10), int64(20)).
		WillReturnRows(sqlmock.NewRows([]string{"user_id"}).AddRow(int64(10)).AddRow(int64(20)))
	mock.ExpectQuery(`SELECT COALESCE\(SUM\(amount\), 0\)::double precision FROM user_affiliate_ledger WHERE user_id = \$1 AND source_user_id = \$2 AND action = 'accrue'`).
		WithArgs(int64(10), int64(20)).
		WillReturnRows(sqlmock.NewRows([]string{"coalesce"}).AddRow(7.5))
	mock.ExpectExec(`UPDATE user_affiliates SET aff_quota = aff_quota \+ \$1, aff_history_quota = aff_history_quota \+ \$1, updated_at = NOW\(\) WHERE user_id = \$2`).
		WithArgs(2.5, int64(10)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO user_affiliate_ledger`).
		WithArgs(int64(10), 2.5, int64(20), int64(77)).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	accrued, applied, err := repo.AccrueQuotaWithCap(context.Background(), 10, 20, 6.0, 10.0, 0, &orderID)
	require.NoError(t, err)
	require.True(t, applied)
	require.InDelta(t, 2.5, accrued, 1e-9)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestAffiliateRepository_AccrueQuotaWithCap_SkipsWhenCapReached verifies that when
// the existing accrued sum already meets or exceeds perInviteeCap, no quota update or
// ledger insert is executed.
func TestAffiliateRepository_AccrueQuotaWithCap_SkipsWhenCapReached(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	repo := NewAffiliateRepository(client, db)

	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT user_id\s+FROM user_affiliates\s+WHERE user_id IN \(\$1, \$2\)\s+ORDER BY user_id ASC\s+FOR UPDATE`).
		WithArgs(int64(10), int64(20)).
		WillReturnRows(sqlmock.NewRows([]string{"user_id"}).AddRow(int64(10)).AddRow(int64(20)))
	mock.ExpectQuery(`SELECT COALESCE\(SUM\(amount\), 0\)::double precision FROM user_affiliate_ledger WHERE user_id = \$1 AND source_user_id = \$2 AND action = 'accrue'`).
		WithArgs(int64(10), int64(20)).
		WillReturnRows(sqlmock.NewRows([]string{"coalesce"}).AddRow(10.0))
	mock.ExpectCommit()

	accrued, applied, err := repo.AccrueQuotaWithCap(context.Background(), 10, 20, 5.0, 10.0, 0, nil)
	require.NoError(t, err)
	require.False(t, applied)
	require.InDelta(t, 0.0, accrued, 1e-9)
	require.NoError(t, mock.ExpectationsWereMet())
}
