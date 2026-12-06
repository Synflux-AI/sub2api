package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	dbaccount "github.com/Wei-Shaw/sub2api/ent/account"
	dbaccountreserveduser "github.com/Wei-Shaw/sub2api/ent/accountreserveduser"
	dbuser "github.com/Wei-Shaw/sub2api/ent/user"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// loadAccountReservedUsers 批量读取账号的保留用户名单（account_reserved_users）。
//
// 影子账号（ParentAccountID 非空）不单独存名单，返回母账号的名单：影子用的是母账号的凭据和成本。
// 用户是软删除的，软删用户的行会留在名单里，名单不会因为删用户而悄悄变空。
// 读取失败直接返回错误，不当作「名单为空」放行。
func (r *accountRepository) loadAccountReservedUsers(ctx context.Context, accounts []*service.Account) error {
	if r == nil || r.client == nil || len(accounts) == 0 {
		return nil
	}
	ownerIDs := make([]int64, 0, len(accounts))
	for _, account := range accounts {
		if account == nil {
			continue
		}
		ownerIDs = append(ownerIDs, reservedUsersOwnerID(account))
	}
	ownerIDs = uniquePositiveInt64s(ownerIDs)
	if len(ownerIDs) == 0 {
		return nil
	}

	byOwner := make(map[int64][]int64)
	for start := 0; start < len(ownerIDs); start += postgresParameterBatchSize {
		end := min(start+postgresParameterBatchSize, len(ownerIDs))
		rows, err := r.client.AccountReservedUser.Query().
			Where(dbaccountreserveduser.AccountIDIn(ownerIDs[start:end]...)).
			Order(dbaccountreserveduser.ByAccountID(), dbaccountreserveduser.ByUserID()).
			All(ctx)
		if err != nil {
			return fmt.Errorf("load account reserved users: %w", err)
		}
		for _, row := range rows {
			byOwner[row.AccountID] = append(byOwner[row.AccountID], row.UserID)
		}
	}

	for _, account := range accounts {
		if account == nil {
			continue
		}
		if ids := byOwner[reservedUsersOwnerID(account)]; len(ids) > 0 {
			account.ReservedUserIDs = slices.Clone(ids)
		} else {
			account.ReservedUserIDs = nil
		}
	}
	return nil
}

func reservedUsersOwnerID(account *service.Account) int64 {
	if account.ParentAccountID != nil && *account.ParentAccountID > 0 {
		return *account.ParentAccountID
	}
	return account.ID
}

// ReplaceReservedUsers 用 userIDs 整体替换账号的保留用户名单（空切片表示清空），
// 并在同一个事务里发出 account_changed 事件让调度快照失效。userIDs 必须已由调用方校验存在。
func (r *accountRepository) ReplaceReservedUsers(ctx context.Context, accountID int64, userIDs []int64) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.ReplaceReservedUsers(ctx, accountID, userIDs)
	}
	if accountID <= 0 {
		return service.ErrAccountNotFound
	}
	groupIDs, err := r.loadAccountGroupIDs(ctx, accountID)
	if err != nil {
		return err
	}

	tx, err := r.client.Tx(ctx)
	if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
		return err
	}
	txClient := r.client
	if err == nil {
		defer func() { _ = tx.Rollback() }()
		txClient = tx.Client()
	} else {
		tx = nil // 复用调用方已开启的事务
	}

	if _, err := txClient.AccountReservedUser.Delete().
		Where(dbaccountreserveduser.AccountIDEQ(accountID)).
		Exec(ctx); err != nil {
		return fmt.Errorf("clear account reserved users: %w", err)
	}
	if err := insertAccountReservedUsers(ctx, txClient, accountID, userIDs); err != nil {
		return err
	}

	// 影子账号读取时继承母账号的名单，母账号名单变了，影子的快照也要失效。
	shadowIDs, err := txClient.Account.Query().
		Where(dbaccount.ParentAccountIDEQ(accountID)).
		IDs(ctx)
	if err != nil {
		return fmt.Errorf("list shadows for reserved users: %w", err)
	}
	if err := enqueueSchedulerOutbox(ctx, txClient, service.SchedulerOutboxEventAccountChanged, &accountID, nil, buildSchedulerGroupPayload(groupIDs)); err != nil {
		return err
	}
	for _, shadowID := range shadowIDs {
		if err := enqueueSchedulerOutbox(ctx, txClient, service.SchedulerOutboxEventAccountChanged, &shadowID, nil, nil); err != nil {
			return err
		}
	}
	if tx != nil {
		return tx.Commit()
	}
	return nil
}

// FindMissingUserIDs 返回 userIDs 中在本实例不存在（或已删除）的用户 ID。
func (r *accountRepository) FindMissingUserIDs(ctx context.Context, userIDs []int64) ([]int64, error) {
	userIDs = uniquePositiveInt64s(userIDs)
	if len(userIDs) == 0 || r.client == nil {
		return nil, nil
	}
	foundIDs, err := r.client.User.Query().Where(dbuser.IDIn(userIDs...)).IDs(ctx)
	if err != nil {
		return nil, err
	}
	found := make(map[int64]struct{}, len(foundIDs))
	for _, id := range foundIDs {
		found[id] = struct{}{}
	}
	missing := make([]int64, 0)
	for _, id := range userIDs {
		if _, ok := found[id]; !ok {
			missing = append(missing, id)
		}
	}
	return missing, nil
}

func insertAccountReservedUsers(ctx context.Context, client *dbent.Client, accountID int64, userIDs []int64) error {
	userIDs = uniquePositiveInt64s(userIDs)
	if len(userIDs) == 0 {
		return nil
	}
	builders := make([]*dbent.AccountReservedUserCreate, 0, len(userIDs))
	for _, userID := range userIDs {
		builders = append(builders, client.AccountReservedUser.Create().
			SetAccountID(accountID).
			SetUserID(userID))
	}
	if _, err := client.AccountReservedUser.CreateBulk(builders...).Save(ctx); err != nil {
		return fmt.Errorf("insert account reserved users: %w", err)
	}
	return nil
}
