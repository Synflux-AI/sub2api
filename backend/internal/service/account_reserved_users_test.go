//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	gocache "github.com/patrickmn/go-cache"
	"github.com/stretchr/testify/require"
)

// 合成数据：用户 101 在名单内，用户 202 在名单外。
const (
	reservedTestInsider  int64 = 101
	reservedTestOutsider int64 = 202
)

func reservedUserCtx(userID int64) context.Context {
	return context.WithValue(context.Background(), ctxkey.UserID, userID)
}

func TestAccountReservedAllowsUser(t *testing.T) {
	open := &Account{ID: 1}
	reserved := &Account{ID: 2, ReservedUserIDs: []int64{reservedTestInsider}}

	require.True(t, open.ReservedAllowsUser(reservedTestOutsider), "名单为空时所有用户都能用")
	require.True(t, open.ReservedAllowsUser(0), "名单为空时取不到用户也能用")
	require.True(t, reserved.ReservedAllowsUser(reservedTestInsider))
	require.False(t, reserved.ReservedAllowsUser(reservedTestOutsider))
	require.False(t, reserved.ReservedAllowsUser(0), "取不到用户视为名单外")
}

func TestFilterReservedAccounts(t *testing.T) {
	accounts := func() []Account {
		return []Account{
			{ID: 1},
			{ID: 2, ReservedUserIDs: []int64{reservedTestInsider}},
			{ID: 3},
		}
	}
	ids := func(in []Account) []int64 {
		out := make([]int64, 0, len(in))
		for _, a := range in {
			out = append(out, a.ID)
		}
		return out
	}

	require.Equal(t, []int64{1, 3}, ids(FilterReservedAccounts(reservedUserCtx(reservedTestOutsider), accounts())))
	require.Equal(t, []int64{1, 2, 3}, ids(FilterReservedAccounts(reservedUserCtx(reservedTestInsider), accounts())),
		"名单内用户看到全部账号，顺序不变")
	require.Equal(t, []int64{1, 3}, ids(FilterReservedAccounts(context.Background(), accounts())), "取不到用户视为名单外")

	shared := accounts()
	filtered := FilterReservedAccountsCopy(reservedUserCtx(reservedTestOutsider), shared)
	require.Equal(t, []int64{1, 3}, ids(filtered))
	require.Equal(t, []int64{1, 2, 3}, ids(shared), "Copy 版本不能改动共享切片")
}

func TestReservedAccountGuardLatest(t *testing.T) {
	selected := &Account{ID: 9, ReservedUserIDs: []int64{reservedTestInsider}}
	require.True(t, ReservedAccountGuardLatest(reservedUserCtx(reservedTestOutsider), selected, nil, "test"))
	require.False(t, ReservedAccountGuardLatest(reservedUserCtx(reservedTestInsider), selected, nil, "test"))

	// 最新名单已移除该用户：以最新为准拦下。
	latest := &Account{ID: 9, ReservedUserIDs: []int64{303}}
	require.True(t, ReservedAccountGuardLatest(reservedUserCtx(reservedTestInsider), selected, latest, "test"))
	// 最新名单已清空：放行。
	require.False(t, ReservedAccountGuardLatest(reservedUserCtx(reservedTestOutsider), selected, &Account{ID: 9}, "test"))
}

func newReservedClaudeService(accounts []Account, cache *mockGatewayCacheForPlatform) *GatewayService {
	repo := &mockAccountRepoForPlatform{accounts: accounts, accountsByID: map[int64]*Account{}}
	for i := range repo.accounts {
		repo.accountsByID[repo.accounts[i].ID] = &repo.accounts[i]
	}
	if cache == nil {
		cache = &mockGatewayCacheForPlatform{}
	}
	return &GatewayService{accountRepo: repo, cache: cache, cfg: testConfig()}
}

func TestGatewayService_ReservedAccountsHiddenFromOutsiders(t *testing.T) {
	// 保留账号优先级更高，名单外的用户也不能选到它。
	accounts := []Account{
		{ID: 1, Platform: PlatformAnthropic, Priority: 1, Status: StatusActive, Schedulable: true, ReservedUserIDs: []int64{reservedTestInsider}},
		{ID: 2, Platform: PlatformAnthropic, Priority: 5, Status: StatusActive, Schedulable: true},
	}

	svc := newReservedClaudeService(accounts, nil)
	acc, err := svc.SelectAccountForModelWithExclusions(reservedUserCtx(reservedTestOutsider), nil, "", "claude-sonnet-4-5", nil)
	require.NoError(t, err)
	require.Equal(t, int64(2), acc.ID)

	acc, err = svc.SelectAccountForModelWithExclusions(context.Background(), nil, "", "claude-sonnet-4-5", nil)
	require.NoError(t, err)
	require.Equal(t, int64(2), acc.ID, "取不到用户时视为名单外")

	acc, err = svc.SelectAccountForModelWithExclusions(reservedUserCtx(reservedTestInsider), nil, "", "claude-sonnet-4-5", nil)
	require.NoError(t, err)
	require.Equal(t, int64(1), acc.ID, "名单内用户按原优先级选到保留账号")
}

func TestGatewayService_ReservedInsiderKeepsOriginalOrder(t *testing.T) {
	// 名单内用户不额外优先保留账号：普通账号优先级更高时仍选普通账号。
	accounts := []Account{
		{ID: 1, Platform: PlatformAnthropic, Priority: 5, Status: StatusActive, Schedulable: true, ReservedUserIDs: []int64{reservedTestInsider}},
		{ID: 2, Platform: PlatformAnthropic, Priority: 1, Status: StatusActive, Schedulable: true},
	}
	svc := newReservedClaudeService(accounts, nil)
	acc, err := svc.SelectAccountForModelWithExclusions(reservedUserCtx(reservedTestInsider), nil, "", "claude-sonnet-4-5", nil)
	require.NoError(t, err)
	require.Equal(t, int64(2), acc.ID)
}

func TestGatewayService_ReservedOnlyAccountOutsiderGetsNoAccount(t *testing.T) {
	accounts := []Account{
		{ID: 1, Platform: PlatformAnthropic, Priority: 1, Status: StatusActive, Schedulable: true, ReservedUserIDs: []int64{reservedTestInsider}},
	}
	svc := newReservedClaudeService(accounts, nil)
	acc, err := svc.SelectAccountForModelWithExclusions(reservedUserCtx(reservedTestOutsider), nil, "", "claude-sonnet-4-5", nil)
	require.Error(t, err)
	require.Nil(t, acc)
}

func TestGatewayService_ReservedStickySessionNotReusedByOutsider(t *testing.T) {
	accounts := []Account{
		{ID: 1, Platform: PlatformAnthropic, Priority: 1, Status: StatusActive, Schedulable: true, ReservedUserIDs: []int64{reservedTestInsider}},
		{ID: 2, Platform: PlatformAnthropic, Priority: 5, Status: StatusActive, Schedulable: true},
	}
	cache := &mockGatewayCacheForPlatform{sessionBindings: map[string]int64{"session-r": 1}}
	svc := newReservedClaudeService(accounts, cache)
	acc, err := svc.SelectAccountForModelWithExclusions(reservedUserCtx(reservedTestOutsider), nil, "session-r", "claude-sonnet-4-5", nil)
	require.NoError(t, err)
	require.Equal(t, int64(2), acc.ID, "粘性会话命中保留账号时，名单外用户不能复用")
}

func TestOpenAIGatewayService_ReservedAccountsHiddenFromOutsiders(t *testing.T) {
	groupID := int64(1)
	reserved := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0, ReservedUserIDs: []int64{reservedTestInsider}}
	open := Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 1}
	svc := &OpenAIGatewayService{
		accountRepo:        stubOpenAIAccountRepo{accounts: []Account{reserved, open}},
		concurrencyService: NewConcurrencyService(stubConcurrencyCache{}),
	}

	selection, err := svc.SelectAccountWithLoadAwareness(reservedUserCtx(reservedTestOutsider), &groupID, "", "gpt-5.2", nil)
	require.NoError(t, err)
	require.Equal(t, open.ID, selection.Account.ID)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}

	selection, err = svc.SelectAccountWithLoadAwareness(reservedUserCtx(reservedTestInsider), &groupID, "", "gpt-5.2", nil)
	require.NoError(t, err)
	require.Equal(t, reserved.ID, selection.Account.ID, "名单内用户按原优先级选到保留账号")
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}

	acc, err := svc.SelectAccountForModelWithExclusions(reservedUserCtx(reservedTestOutsider), &groupID, "", "gpt-5.2", nil)
	require.NoError(t, err)
	require.Equal(t, open.ID, acc.ID)
}

func TestGeminiMessagesCompatService_ReservedAccountsHiddenFromOutsiders(t *testing.T) {
	repo := &mockAccountRepoForGemini{
		accounts: []Account{
			{ID: 1, Platform: PlatformGemini, Priority: 1, Status: StatusActive, Schedulable: true, ReservedUserIDs: []int64{reservedTestInsider}},
			{ID: 2, Platform: PlatformGemini, Priority: 2, Status: StatusActive, Schedulable: true},
		},
		accountsByID: map[int64]*Account{},
	}
	for i := range repo.accounts {
		repo.accountsByID[repo.accounts[i].ID] = &repo.accounts[i]
	}
	svc := &GeminiMessagesCompatService{
		accountRepo: repo,
		groupRepo:   &mockGroupRepoForGemini{groups: map[int64]*Group{}},
		cache:       &mockGatewayCacheForGemini{},
	}

	acc, err := svc.SelectAccountForModelWithExclusions(reservedUserCtx(reservedTestOutsider), nil, "", "gemini-2.5-flash", nil)
	require.NoError(t, err)
	require.Equal(t, int64(2), acc.ID)

	acc, err = svc.SelectAccountForModelWithExclusions(reservedUserCtx(reservedTestInsider), nil, "", "gemini-2.5-flash", nil)
	require.NoError(t, err)
	require.Equal(t, int64(1), acc.ID)
}

// 终检兜底：模拟某个入口漏了过滤、直接把保留账号交给出口。
func TestReservedGuardSelection_ReleasesSlotAndRejects(t *testing.T) {
	released := 0
	selection := &AccountSelectionResult{
		Account:     &Account{ID: 7, ReservedUserIDs: []int64{reservedTestInsider}},
		Acquired:    true,
		ReleaseFunc: func() { released++ },
	}
	require.True(t, reservedGuardSelection(reservedUserCtx(reservedTestOutsider), selection, "test"))
	require.Equal(t, 1, released, "拦下时必须释放已占的槽位")

	require.False(t, reservedGuardSelection(reservedUserCtx(reservedTestInsider), selection, "test"))
	require.Equal(t, 1, released)

	acc, err := reservedGuardAccount(reservedUserCtx(reservedTestOutsider), selection.Account, "test")
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	require.Nil(t, acc)
}

func TestGetAvailableModels_ReservedAccountModelsScopedPerUser(t *testing.T) {
	groupID := int64(9)
	repo := &modelsListAccountRepoStub{
		byGroup: map[int64][]Account{
			groupID: {
				{ID: 1, Platform: PlatformAnthropic, Credentials: map[string]any{
					"model_mapping": map[string]any{"claude-shared": "claude-shared"},
				}},
				{ID: 2, Platform: PlatformAnthropic, ReservedUserIDs: []int64{reservedTestInsider}, Credentials: map[string]any{
					"model_mapping": map[string]any{"claude-reserved-only": "claude-reserved-only"},
				}},
			},
		},
	}
	svc := &GatewayService{
		accountRepo:        repo,
		modelsListCache:    gocache.New(time.Minute, time.Minute),
		modelsListCacheTTL: time.Minute,
	}

	// 名单内用户先查，缓存不能把他的结果泄露给名单外用户。
	require.Equal(t, []string{"claude-reserved-only", "claude-shared"},
		svc.GetAvailableModels(reservedUserCtx(reservedTestInsider), &groupID, PlatformAnthropic))
	require.Equal(t, []string{"claude-shared"},
		svc.GetAvailableModels(reservedUserCtx(reservedTestOutsider), &groupID, PlatformAnthropic))
	require.Equal(t, []string{"claude-shared"},
		svc.GetAvailableModels(context.Background(), &groupID, PlatformAnthropic))
	require.Equal(t, []string{"claude-reserved-only", "claude-shared"},
		svc.GetAvailableModels(reservedUserCtx(reservedTestInsider), &groupID, PlatformAnthropic))

	svc.InvalidateAvailableModelsCache(&groupID, PlatformAnthropic)
	for key := range svc.modelsListCache.Items() {
		require.NotContains(t, key, "|reserved_user:", "按用户分出的缓存要一起失效")
	}
}

func TestBatchImageListCandidateAccounts_FiltersReservedByOwner(t *testing.T) {
	groupID := int64(3)
	repo := &mockAccountRepoForPlatform{accounts: []Account{
		{ID: 1, Platform: PlatformGemini, Status: StatusActive, Schedulable: true, ReservedUserIDs: []int64{reservedTestInsider}},
		{ID: 2, Platform: PlatformGemini, Status: StatusActive, Schedulable: true},
	}}
	svc := &BatchImagePublicService{AccountRepo: repo}

	outsider, err := svc.listCandidateAccounts(context.Background(), reservedTestOutsider, &groupID, PlatformGemini)
	require.NoError(t, err)
	require.Len(t, outsider, 1)
	require.Equal(t, int64(2), outsider[0].ID)

	insider, err := svc.listCandidateAccounts(context.Background(), reservedTestInsider, &groupID, PlatformGemini)
	require.NoError(t, err)
	require.Len(t, insider, 2)
}

type reservedUsersAdminRepoStub struct {
	*duplicateAccountRepoStub
	existingUsers map[int64]bool
	replaced      map[int64][]int64
}

func (s *reservedUsersAdminRepoStub) ReplaceReservedUsers(_ context.Context, accountID int64, userIDs []int64) error {
	if s.replaced == nil {
		s.replaced = make(map[int64][]int64)
	}
	s.replaced[accountID] = append([]int64{}, userIDs...)
	return nil
}

func (s *reservedUsersAdminRepoStub) FindMissingUserIDs(_ context.Context, userIDs []int64) ([]int64, error) {
	var missing []int64
	for _, id := range userIDs {
		if !s.existingUsers[id] {
			missing = append(missing, id)
		}
	}
	return missing, nil
}

func TestDuplicateAccountKeepsReservedUsers(t *testing.T) {
	ctx := context.Background()
	repo := newDuplicateAccountRepoStub()
	svc := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo}
	source := &Account{
		Name: "reserved-source", Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "synthetic"},
		ReservedUserIDs: []int64{reservedTestInsider},
	}
	require.NoError(t, repo.Create(ctx, source))
	repo.accounts[source.ID].ReservedUserIDs = []int64{reservedTestInsider}

	dup, err := svc.DuplicateAccount(ctx, source.ID, "", "")
	require.NoError(t, err)
	require.Equal(t, []int64{reservedTestInsider}, dup.ReservedUserIDs)
}

func TestNormalizeReservedUserIDs(t *testing.T) {
	ctx := context.Background()
	repo := &reservedUsersAdminRepoStub{
		duplicateAccountRepoStub: newDuplicateAccountRepoStub(),
		existingUsers:            map[int64]bool{reservedTestInsider: true, reservedTestOutsider: true},
	}
	svc := &adminServiceImpl{accountRepo: repo}

	ids, err := svc.normalizeReservedUserIDs(ctx, []int64{reservedTestOutsider, reservedTestInsider, reservedTestOutsider})
	require.NoError(t, err)
	require.Equal(t, []int64{reservedTestInsider, reservedTestOutsider}, ids, "去重并排序")

	_, err = svc.normalizeReservedUserIDs(ctx, []int64{reservedTestInsider, 999})
	require.Error(t, err)
	require.Contains(t, err.Error(), "999", "不存在的用户要在错误里列出")

	ids, err = svc.normalizeReservedUserIDs(ctx, []int64{reservedTestInsider, 999}, 999)
	require.NoError(t, err, "账号当前名单里已删除的用户可以原样保留")
	require.Equal(t, []int64{reservedTestInsider, 999}, ids)

	ids, err = svc.normalizeReservedUserIDs(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, ids)
}

func TestCreateAccount_ImportDropsMissingReservedUsers(t *testing.T) {
	ctx := context.Background()
	newSvc := func() (*adminServiceImpl, *reservedUsersAdminRepoStub) {
		repo := &reservedUsersAdminRepoStub{
			duplicateAccountRepoStub: newDuplicateAccountRepoStub(),
			existingUsers:            map[int64]bool{reservedTestInsider: true},
		}
		return &adminServiceImpl{accountRepo: repo}, repo
	}
	base := func(ids []int64) *CreateAccountInput {
		return &CreateAccountInput{
			Name: "imported", Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "synthetic"}, SkipDefaultGroupBind: true,
			ReservedUserIDs: ids, DropMissingReservedUsers: true,
		}
	}

	svc, _ := newSvc()
	acc, err := svc.CreateAccount(ctx, base([]int64{reservedTestInsider, 999}))
	require.NoError(t, err)
	require.Equal(t, []int64{reservedTestInsider}, acc.ReservedUserIDs)
	require.True(t, acc.Schedulable)

	svc, _ = newSvc()
	acc, err = svc.CreateAccount(ctx, base([]int64{999}))
	require.NoError(t, err)
	require.Empty(t, acc.ReservedUserIDs)
	require.False(t, acc.Schedulable, "名单里的用户全部对不上时先暂停调度，不能对所有人开放")

	svc, _ = newSvc()
	input := base([]int64{999})
	input.DropMissingReservedUsers = false
	_, err = svc.CreateAccount(ctx, input)
	require.Error(t, err, "管理端新建时用户不存在要报 400")
}

// 用名单改动之前读到的内存对象写缓存，不能把库里的名单冲掉。
func TestWithLatestReservedUsers_ReloadsListBeforeCacheWrite(t *testing.T) {
	repo := &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{
		5: {ID: 5, ReservedUserIDs: []int64{reservedTestInsider}},
	}}
	stale := &Account{ID: 5, Name: "refreshed", Credentials: map[string]any{"access_token": "synthetic"}}

	fresh, ok := withLatestReservedUsers(context.Background(), repo, stale)
	require.True(t, ok)
	require.Equal(t, []int64{reservedTestInsider}, fresh.ReservedUserIDs)
	require.Equal(t, "refreshed", fresh.Name, "其余字段保留内存对象的新值")
	require.Nil(t, stale.ReservedUserIDs, "不改动调用方的对象")

	_, ok = withLatestReservedUsers(context.Background(), repo, &Account{ID: 404})
	require.False(t, ok, "重读失败时跳过缓存写入")
}

func TestGeminiCachedContentBoundAccount_RejectsOutsider(t *testing.T) {
	account := &Account{ID: 8, Platform: PlatformGemini, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, ReservedUserIDs: []int64{reservedTestInsider}}
	require.True(t, IsAccountReservedForOthers(reservedUserCtx(reservedTestOutsider), account))
	require.False(t, IsAccountReservedForOthers(reservedUserCtx(reservedTestInsider), account))
}
