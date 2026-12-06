//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAccountReservedUsers_PersistLoadReplaceAndShadowInherit(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	repo := newAccountRepositoryWithSQL(client, integrationDB, nil)
	suffix := time.Now().UnixNano()

	newUser := func(tag string) int64 {
		u, err := client.User.Create().
			SetEmail(fmt.Sprintf("reserved-%s-%d@example.com", tag, suffix)).
			SetPasswordHash("x").
			Save(ctx)
		require.NoError(t, err)
		return u.ID
	}
	alice, bob := newUser("alice"), newUser("bob")

	account := &service.Account{
		Name:            fmt.Sprintf("reserved-%d", suffix),
		Platform:        service.PlatformAnthropic,
		Type:            service.AccountTypeAPIKey,
		Status:          service.StatusActive,
		Schedulable:     true,
		Credentials:     map[string]any{"api_key": "synthetic"},
		Extra:           map[string]any{},
		ReservedUserIDs: []int64{alice},
	}
	require.NoError(t, repo.Create(ctx, account))
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = integrationDB.ExecContext(bg, "DELETE FROM account_reserved_users WHERE account_id = $1", account.ID)
		_, _ = integrationDB.ExecContext(bg, "DELETE FROM scheduler_outbox WHERE account_id = $1", account.ID)
		_, _ = integrationDB.ExecContext(bg, "DELETE FROM accounts WHERE id = $1 OR parent_account_id = $1", account.ID)
		_, _ = integrationDB.ExecContext(bg, "DELETE FROM users WHERE id = ANY($1)", []any{alice, bob})
	})

	loaded, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, []int64{alice}, loaded.ReservedUserIDs, "创建时名单与账号同一事务写入")

	byIDs, err := repo.GetByIDs(ctx, []int64{account.ID})
	require.NoError(t, err)
	require.Equal(t, []int64{alice}, byIDs[0].ReservedUserIDs)

	require.NoError(t, repo.ReplaceReservedUsers(ctx, account.ID, []int64{bob, alice}))
	loaded, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, []int64{alice, bob}, loaded.ReservedUserIDs)

	// 影子账号读取时继承母账号的名单。
	parentID := account.ID
	shadow := &service.Account{
		Name:            fmt.Sprintf("reserved-shadow-%d", suffix),
		Platform:        service.PlatformOpenAI,
		Type:            service.AccountTypeOAuth,
		Status:          service.StatusActive,
		Schedulable:     true,
		Credentials:     map[string]any{},
		Extra:           map[string]any{},
		ParentAccountID: &parentID,
		QuotaDimension:  service.QuotaDimensionSpark,
	}
	require.NoError(t, repo.Create(ctx, shadow))
	loadedShadow, err := repo.GetByID(ctx, shadow.ID)
	require.NoError(t, err)
	require.Equal(t, []int64{alice, bob}, loadedShadow.ReservedUserIDs)

	missing, err := repo.FindMissingUserIDs(ctx, []int64{alice, 1 << 40})
	require.NoError(t, err)
	require.Equal(t, []int64{1 << 40}, missing)

	require.NoError(t, repo.ReplaceReservedUsers(ctx, account.ID, []int64{}))
	loaded, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Empty(t, loaded.ReservedUserIDs, "清空名单后不限用户")
}
