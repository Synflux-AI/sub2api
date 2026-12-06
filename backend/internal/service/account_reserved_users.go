package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// 账号保留用户名单（account_reserved_users）。
//
// 名单为空：账号对分组内所有用户开放，行为与没有这项功能时完全一致。
// 名单不为空：只有名单内的用户能被调度到这个账号；名单只做过滤，不改变调度顺序。
// 取不到请求用户的调度一律视为名单外（宁可拒，不可漏）。

// IsReservedForUsers 账号是否配置了保留用户名单。
func (a *Account) IsReservedForUsers() bool {
	return a != nil && len(a.ReservedUserIDs) > 0
}

// ReservedAllowsUser 判断 userID 能否使用这个账号。名单为空时任何用户都可以；
// userID <= 0（取不到用户）时，只有名单为空的账号可用。
func (a *Account) ReservedAllowsUser(userID int64) bool {
	if !a.IsReservedForUsers() {
		return true
	}
	if userID <= 0 {
		return false
	}
	return slices.Contains(a.ReservedUserIDs, userID)
}

// reservedRequestUserID 读取请求所属用户（由 API Key 认证中间件写入 ctxkey.UserID）。
func reservedRequestUserID(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	userID, _ := ctx.Value(ctxkey.UserID).(int64)
	return userID
}

// WithReservedAccountUser 为不经过 API Key 认证中间件的调度（例如后台任务）补上请求用户，
// 使保留用户过滤按该用户判断。
func WithReservedAccountUser(ctx context.Context, userID int64) context.Context {
	if userID <= 0 {
		return ctx
	}
	return context.WithValue(ctx, ctxkey.UserID, userID)
}

// IsAccountReservedForOthers 当前请求的用户不能使用这个账号时返回 true。
func IsAccountReservedForOthers(ctx context.Context, account *Account) bool {
	if !account.IsReservedForUsers() {
		return false
	}
	return !account.ReservedAllowsUser(reservedRequestUserID(ctx))
}

// FilterReservedAccounts 原地剔除当前请求用户不能使用的保留账号并返回剔除后的切片；
// accounts 必须由调用方独占，调用后只能使用返回值。没有保留账号时原样返回，不做分配。
func FilterReservedAccounts(ctx context.Context, accounts []Account) []Account {
	if !hasReservedAccount(accounts) {
		return accounts
	}
	userID := reservedRequestUserID(ctx)
	filtered := accounts[:0]
	for i := range accounts {
		if !accounts[i].ReservedAllowsUser(userID) {
			continue
		}
		filtered = append(filtered, accounts[i])
	}
	clear(accounts[len(filtered):])
	return filtered
}

// FilterReservedAccountsCopy 与 FilterReservedAccounts 相同，但不改动入参（入参可能是共享缓存）。
func FilterReservedAccountsCopy(ctx context.Context, accounts []Account) []Account {
	if !hasReservedAccount(accounts) {
		return accounts
	}
	cloned := make([]Account, len(accounts))
	copy(cloned, accounts)
	return FilterReservedAccounts(ctx, cloned)
}

// FilterReservedAccountPtrs 返回当前请求用户能使用的账号指针（新切片，不改动入参）。
func FilterReservedAccountPtrs(ctx context.Context, accounts []*Account) []*Account {
	hasReserved := false
	for _, account := range accounts {
		if account.IsReservedForUsers() {
			hasReserved = true
			break
		}
	}
	if !hasReserved {
		return accounts
	}
	userID := reservedRequestUserID(ctx)
	out := make([]*Account, 0, len(accounts))
	for _, account := range accounts {
		if account == nil || !account.ReservedAllowsUser(userID) {
			continue
		}
		out = append(out, account)
	}
	return out
}

func hasReservedAccount(accounts []Account) bool {
	for i := range accounts {
		if accounts[i].IsReservedForUsers() {
			return true
		}
	}
	return false
}

// ReservedAccountGuardLatest 是选号之后、转发上游之前的终检（兜底）。
//
// 各调度入口已经按名单过滤；走到这里还被拦下，说明某个入口漏了过滤，所以打 Warn。
// 与利润控制不同，这里失败即拒：拿不到最新账号时按选号结果自带的名单判断，不跳过检查。
// latest 用于读取最新名单（可为 nil）；返回 true 表示必须放弃这个账号、换号重选。
func ReservedAccountGuardLatest(ctx context.Context, selected *Account, latest *Account, entry string) bool {
	if selected == nil {
		return false
	}
	candidate := selected
	if latest != nil && latest.ID == selected.ID {
		candidate = latest
	}
	blocked := IsAccountReservedForOthers(ctx, candidate)
	if !blocked && candidate != selected {
		// 最新名单放行但选号时的名单不放行（名单刚被放宽）：以最新为准。
		return false
	}
	if blocked {
		slog.Warn("reserved_account_guard_blocked",
			"account_id", selected.ID,
			"user_id", reservedRequestUserID(ctx),
			"entry", entry,
		)
	}
	return blocked
}

// AccountReservedUsersRepository 维护账号保留用户名单。生产仓储实现这个接口；
// 只读的网关测试替身可以不实现，但这时管理端写名单会直接报错，不会静默丢弃。
type AccountReservedUsersRepository interface {
	ReplaceReservedUsers(ctx context.Context, accountID int64, userIDs []int64) error
	FindMissingUserIDs(ctx context.Context, userIDs []int64) ([]int64, error)
}

var errReservedUsersRepoUnavailable = errors.New("account reserved users repository is not configured")

func (s *adminServiceImpl) reservedUsersRepo() (AccountReservedUsersRepository, bool) {
	repo, ok := s.accountRepo.(AccountReservedUsersRepository)
	return repo, ok
}

// normalizeReservedUserIDs 去重、去掉非正数，并校验用户都存在；不存在的用户返回 400 并列出 ID。
// keep 是账号当前名单：其中已删除（软删）的用户允许原样保留，管理员保存时不会因此被拦。
func (s *adminServiceImpl) normalizeReservedUserIDs(ctx context.Context, userIDs []int64, keep ...int64) ([]int64, error) {
	seen := make(map[int64]struct{}, len(userIDs))
	out := make([]int64, 0, len(userIDs))
	for _, id := range userIDs {
		if id <= 0 {
			return nil, infraerrors.BadRequest("ACCOUNT_RESERVED_USERS_INVALID", fmt.Sprintf("invalid reserved user id: %d", id))
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 {
		return out, nil
	}
	repo, ok := s.reservedUsersRepo()
	if !ok {
		return nil, errReservedUsersRepoUnavailable
	}
	missing, err := repo.FindMissingUserIDs(ctx, out)
	if err != nil {
		return nil, err
	}
	if len(keep) > 0 {
		missing = slices.DeleteFunc(missing, func(id int64) bool { return slices.Contains(keep, id) })
	}
	if len(missing) > 0 {
		return nil, infraerrors.BadRequest("ACCOUNT_RESERVED_USERS_NOT_FOUND",
			fmt.Sprintf("reserved users not found: %s", joinInt64s(missing)))
	}
	slices.Sort(out)
	return out, nil
}

func (s *adminServiceImpl) replaceReservedUsers(ctx context.Context, accountID int64, userIDs []int64) error {
	repo, ok := s.reservedUsersRepo()
	if !ok {
		if len(userIDs) == 0 {
			return nil
		}
		return errReservedUsersRepoUnavailable
	}
	return repo.ReplaceReservedUsers(ctx, accountID, userIDs)
}

func joinInt64s(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}

// dropMissingReservedUserIDs 导入用：去掉本实例不存在的用户，其余照常去重排序。
// 名单因此变空时账号按「不限用户」处理。
func (s *adminServiceImpl) dropMissingReservedUserIDs(ctx context.Context, userIDs []int64) ([]int64, error) {
	valid := make([]int64, 0, len(userIDs))
	for _, id := range userIDs {
		if id > 0 {
			valid = append(valid, id)
		}
	}
	if len(valid) == 0 {
		return nil, nil
	}
	repo, ok := s.reservedUsersRepo()
	if !ok {
		return nil, errReservedUsersRepoUnavailable
	}
	missing, err := repo.FindMissingUserIDs(ctx, valid)
	if err != nil {
		return nil, err
	}
	valid = slices.DeleteFunc(valid, func(id int64) bool { return slices.Contains(missing, id) })
	return s.normalizeReservedUserIDs(ctx, valid)
}

// withLatestReservedUsers 在用内存里的账号对象写调度缓存之前，从库里重读一次保留用户名单。
// 内存对象可能是名单改动之前读的，直接写会把 outbox 刚写进缓存的名单冲掉，账号对所有人开放。
// 重读失败返回 false，调用方应跳过这次缓存写入（缓存保持 outbox 写入的版本）。
func withLatestReservedUsers(ctx context.Context, repo AccountRepository, account *Account) (*Account, bool) {
	if account == nil {
		return nil, false
	}
	if repo == nil {
		return account, true
	}
	latest, err := repo.GetByID(ctx, account.ID)
	if err != nil || latest == nil {
		slog.Warn("reserved_users_cache_write_skipped", "account_id", account.ID, "error", err)
		return nil, false
	}
	clone := *account
	clone.ReservedUserIDs = slices.Clone(latest.ReservedUserIDs)
	return &clone, true
}
