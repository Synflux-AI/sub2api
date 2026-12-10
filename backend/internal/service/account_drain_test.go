//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type drainTestAccountRepo struct {
	AccountRepository
	accounts       map[int64]*Account
	lastExtraID    int64
	lastExtraPatch map[string]any
	lastBulkIDs    []int64
	lastBulkUpdate AccountBulkUpdate
}

func (r *drainTestAccountRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	acc, ok := r.accounts[id]
	if !ok {
		return nil, ErrAccountNotFound
	}
	copied := *acc
	if acc.Extra != nil {
		copied.Extra = make(map[string]any, len(acc.Extra))
		for k, v := range acc.Extra {
			copied.Extra[k] = v
		}
	}
	return &copied, nil
}

func (r *drainTestAccountRepo) GetByIDs(_ context.Context, ids []int64) ([]*Account, error) {
	out := make([]*Account, 0, len(ids))
	for _, id := range ids {
		if acc, ok := r.accounts[id]; ok {
			copied := *acc
			out = append(out, &copied)
		}
	}
	return out, nil
}

func (r *drainTestAccountRepo) Update(_ context.Context, account *Account) error {
	copied := *account
	r.accounts[account.ID] = &copied
	return nil
}

func (r *drainTestAccountRepo) UpdateExtra(_ context.Context, id int64, updates map[string]any) error {
	acc, ok := r.accounts[id]
	if !ok {
		return ErrAccountNotFound
	}
	r.lastExtraID = id
	r.lastExtraPatch = make(map[string]any, len(updates))
	if acc.Extra == nil {
		acc.Extra = make(map[string]any)
	}
	for k, v := range updates {
		acc.Extra[k] = v
		r.lastExtraPatch[k] = v
	}
	return nil
}

func (r *drainTestAccountRepo) BulkUpdate(_ context.Context, ids []int64, updates AccountBulkUpdate) (int64, error) {
	r.lastBulkIDs = append([]int64(nil), ids...)
	r.lastBulkUpdate = updates
	var count int64
	for _, id := range ids {
		acc, ok := r.accounts[id]
		if !ok {
			continue
		}
		if updates.Schedulable != nil {
			acc.Schedulable = *updates.Schedulable
		}
		if acc.Extra == nil {
			acc.Extra = make(map[string]any)
		}
		for k, v := range updates.Extra {
			acc.Extra[k] = v
		}
		if updates.Draining != nil {
			acc.Extra[AccountExtraDrainingKey] = *updates.Draining
		}
		count++
	}
	return count, nil
}

type drainTestWSStateStore struct {
	OpenAIWSStateStore
	responseAccount map[string]int64
	deleted         map[string]int
}

func (s *drainTestWSStateStore) GetResponseAccount(_ context.Context, _ int64, responseID string) (int64, error) {
	return s.responseAccount[responseID], nil
}

func (s *drainTestWSStateStore) DeleteResponseAccount(_ context.Context, _ int64, responseID string) error {
	if s.deleted == nil {
		s.deleted = make(map[string]int)
	}
	s.deleted[responseID]++
	delete(s.responseAccount, responseID)
	return nil
}

func TestAccount_DrainHelpers(t *testing.T) {
	acc := &Account{ID: 1, Status: StatusActive, Schedulable: true}
	require.False(t, acc.IsDraining())
	require.True(t, acc.IsSchedulable())
	require.True(t, acc.CanAcceptNewSessions())

	acc.SetDraining(true)
	require.True(t, acc.IsDraining())
	require.True(t, acc.IsSchedulable(), "draining must not turn off IsSchedulable")
	require.False(t, acc.CanAcceptNewSessions())

	acc.SetDraining(false)
	require.False(t, acc.IsDraining())
	require.True(t, acc.CanAcceptNewSessions())

	var nilAcc *Account
	require.False(t, nilAcc.IsDraining())
	require.False(t, nilAcc.CanAcceptNewSessions())
	nilAcc.SetDraining(true)
}

func TestOpenAIAccountScheduler_DrainBehavior(t *testing.T) {
	ctx := context.Background()
	groupID := int64(10)

	makeAccounts := func(draining1 bool, schedulable1 bool, rateLimit1 *time.Time, overload1 *time.Time) []Account {
		acc1 := Account{
			ID:               1,
			Name:             "high-load-draining",
			Platform:         PlatformOpenAI,
			Type:             AccountTypeAPIKey,
			Status:           StatusActive,
			Schedulable:      schedulable1,
			Priority:         1,
			Concurrency:      10,
			GroupIDs:         []int64{groupID},
			RateLimitResetAt: rateLimit1,
			OverloadUntil:    overload1,
		}
		if draining1 {
			acc1.SetDraining(true)
		}
		acc2 := Account{
			ID:          2,
			Name:        "normal-pool",
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Status:      StatusActive,
			Schedulable: true,
			Priority:    50,
			Concurrency: 10,
			GroupIDs:    []int64{groupID},
		}
		return []Account{acc1, acc2}
	}

	newScheduler := func(accounts []Account, bindings map[string]int64) (OpenAIAccountScheduler, *schedulerTestGatewayCache) {
		cache := &schedulerTestGatewayCache{
			sessionBindings: bindings,
			deletedSessions: map[string]int{},
		}
		svc := &OpenAIGatewayService{
			accountRepo:        schedulerTestOpenAIAccountRepo{accounts: accounts},
			cache:              cache,
			concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
			cfg:                &config.Config{RunMode: config.RunModeStandard},
		}
		return newDefaultOpenAIAccountScheduler(svc, newOpenAIAccountRuntimeStats()), cache
	}

	t.Run("new session skips draining account even with higher priority", func(t *testing.T) {
		sched, _ := newScheduler(makeAccounts(true, true, nil, nil), map[string]int64{})
		sel, dec, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:        &groupID,
			Platform:       PlatformOpenAI,
			SessionHash:    "new-session",
			RequestedModel: "gpt-5",
		})
		require.NoError(t, err)
		require.NotNil(t, sel)
		require.Equal(t, int64(2), sel.Account.ID)
		require.False(t, dec.StickySessionHit)
	})

	t.Run("all accounts draining rejects new session with draining diagnostic", func(t *testing.T) {
		acc1 := Account{
			ID: 1, Name: "only-draining", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 10, GroupIDs: []int64{groupID},
		}
		acc1.SetDraining(true)
		sched, _ := newScheduler([]Account{acc1}, map[string]int64{})
		_, _, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:        &groupID,
			Platform:       PlatformOpenAI,
			SessionHash:    "brand-new",
			RequestedModel: "gpt-5",
		})
		require.Error(t, err)
		require.ErrorIs(t, err, ErrNoAvailableAccounts)
		require.Contains(t, err.Error(), "draining=1")
	})

	t.Run("existing sticky session stays on draining account without clearing binding", func(t *testing.T) {
		sched, cache := newScheduler(makeAccounts(true, true, nil, nil), map[string]int64{"openai:sticky-old": 1})
		sel, dec, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:        &groupID,
			Platform:       PlatformOpenAI,
			SessionHash:    "sticky-old",
			RequestedModel: "gpt-5",
		})
		require.NoError(t, err)
		require.NotNil(t, sel)
		require.Equal(t, int64(1), sel.Account.ID)
		require.True(t, dec.StickySessionHit)
		require.Equal(t, 0, cache.deletedSessions["openai:sticky-old"])
		require.Equal(t, int64(1), cache.sessionBindings["openai:sticky-old"])
	})

	t.Run("failover re-selection skips draining account", func(t *testing.T) {
		acc1 := Account{
			ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 10, GroupIDs: []int64{groupID},
		}
		acc1.SetDraining(true)
		acc2 := Account{
			ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 10, Concurrency: 10, GroupIDs: []int64{groupID},
		}
		acc3 := Account{
			ID: 3, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 50, Concurrency: 10, GroupIDs: []int64{groupID},
		}
		sched, _ := newScheduler([]Account{acc1, acc2, acc3}, map[string]int64{"openai:sess-failover": 2})
		sel, _, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:        &groupID,
			Platform:       PlatformOpenAI,
			SessionHash:    "sess-failover",
			RequestedModel: "gpt-5",
			ExcludedIDs:    map[int64]struct{}{2: {}},
		})
		require.NoError(t, err)
		require.NotNil(t, sel)
		require.Equal(t, int64(3), sel.Account.ID, "failover must skip draining account 1 and pick 3")
	})

	t.Run("draining plus hard stop clears sticky and moves to non-draining account", func(t *testing.T) {
		sched, cache := newScheduler(makeAccounts(true, false, nil, nil), map[string]int64{"openai:sticky-hardstop": 1})
		sel, dec, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:        &groupID,
			Platform:       PlatformOpenAI,
			SessionHash:    "sticky-hardstop",
			RequestedModel: "gpt-5",
		})
		require.NoError(t, err)
		require.NotNil(t, sel)
		require.Equal(t, int64(2), sel.Account.ID)
		require.False(t, dec.StickySessionHit)
		require.GreaterOrEqual(t, cache.deletedSessions["openai:sticky-hardstop"], 1)
	})

	t.Run("draining plus rate limit or overload clears sticky", func(t *testing.T) {
		future := time.Now().Add(5 * time.Minute)
		for _, tc := range []struct {
			name      string
			rateLimit *time.Time
			overload  *time.Time
		}{
			{"rate_limited", &future, nil},
			{"overloaded", nil, &future},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sched, cache := newScheduler(makeAccounts(true, true, tc.rateLimit, tc.overload), map[string]int64{"openai:sticky-err": 1})
				sel, dec, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
					GroupID:        &groupID,
					Platform:       PlatformOpenAI,
					SessionHash:    "sticky-err",
					RequestedModel: "gpt-5",
				})
				require.NoError(t, err)
				require.NotNil(t, sel)
				require.Equal(t, int64(2), sel.Account.ID)
				require.False(t, dec.StickySessionHit)
				require.GreaterOrEqual(t, cache.deletedSessions["openai:sticky-err"], 1)
			})
		}
	})

	t.Run("sticky weighted mode allows bound draining account but skips it for new sessions", func(t *testing.T) {
		acc1 := Account{
			ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 10, GroupIDs: []int64{groupID},
		}
		acc1.SetDraining(true)
		sched, _ := newScheduler([]Account{acc1}, map[string]int64{"weighted-old": 1})

		// Bound sticky session in StickyWeighted mode can still select draining account 1.
		sel, dec, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:         &groupID,
			Platform:        PlatformOpenAI,
			SessionHash:     "weighted-old",
			RequestedModel:  "gpt-5",
			StickyWeighted:  true,
			StickyAccountID: 1,
		})
		require.NoError(t, err)
		require.NotNil(t, sel)
		require.Equal(t, int64(1), sel.Account.ID)
		require.True(t, dec.StickySessionHit)

		// Unbound new session in StickyWeighted mode skips draining account 1.
		_, _, err = sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:        &groupID,
			Platform:       PlatformOpenAI,
			SessionHash:    "weighted-new",
			RequestedModel: "gpt-5",
			StickyWeighted: true,
		})
		require.ErrorIs(t, err, ErrNoAvailableAccounts)
	})

	t.Run("stale snapshot without draining flag is rejected after DB recheck for new session", func(t *testing.T) {
		staleAcc1 := Account{
			ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 10, GroupIDs: []int64{groupID},
		}
		freshAcc1 := staleAcc1
		freshAcc1.SetDraining(true)
		acc2 := Account{
			ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 50, Concurrency: 10, GroupIDs: []int64{groupID},
		}
		snapCache := &openAISnapshotCacheStub{
			snapshotAccounts: []*Account{&staleAcc1, &acc2},
			accountsByID:     map[int64]*Account{1: &staleAcc1, 2: &acc2},
		}
		repo := schedulerTestOpenAIAccountRepo{accounts: []Account{freshAcc1, acc2}}
		snapshotSvc := NewSchedulerSnapshotService(snapCache, nil, repo, nil, &config.Config{RunMode: config.RunModeStandard})
		svc := &OpenAIGatewayService{
			accountRepo:        repo,
			schedulerSnapshot:  snapshotSvc,
			cache:              &schedulerTestGatewayCache{sessionBindings: map[string]int64{}},
			concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
			cfg:                &config.Config{RunMode: config.RunModeStandard},
		}
		sched := newDefaultOpenAIAccountScheduler(svc, newOpenAIAccountRuntimeStats())
		sel, _, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:        &groupID,
			Platform:       PlatformOpenAI,
			SessionHash:    "stale-snap-new",
			RequestedModel: "gpt-5",
		})
		require.NoError(t, err)
		require.NotNil(t, sel)
		require.Equal(t, int64(2), sel.Account.ID, "DB recheck must catch newly-draining account 1")
	})
}

func TestOpenAIGatewayService_LegacyAndPreviousResponseDrain(t *testing.T) {
	ctx := context.Background()
	groupID := int64(11)

	acc1 := Account{
		ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 5, GroupIDs: []int64{groupID},
	}
	acc1.SetDraining(true)
	acc2 := Account{
		ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Priority: 50, Concurrency: 5, GroupIDs: []int64{groupID},
	}

	cache := &schedulerTestGatewayCache{
		sessionBindings: map[string]int64{"openai:old-legacy": 1},
		deletedSessions: map[string]int{},
	}
	wsStore := &drainTestWSStateStore{
		responseAccount: map[string]int64{"resp_drain_1": 1},
		deleted:         map[string]int{},
	}
	svc := &OpenAIGatewayService{
		accountRepo:        schedulerTestOpenAIAccountRepo{accounts: []Account{acc1, acc2}},
		cache:              cache,
		concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
		openaiWSStateStore: wsStore,
		cfg:                &config.Config{RunMode: config.RunModeStandard},
	}

	// Legacy selectAccountForModelWithExclusions: sticky hits 1, new session picks 2.
	stickyAcc, stickyHit, err := svc.selectAccountForModelWithExclusionsStickyHit(ctx, &groupID, PlatformOpenAI, "old-legacy", "gpt-5", nil, false, 0, "", false)
	require.NoError(t, err)
	require.True(t, stickyHit)
	require.Equal(t, int64(1), stickyAcc.ID)

	newAcc, newStickyHit, err := svc.selectAccountForModelWithExclusionsStickyHit(ctx, &groupID, PlatformOpenAI, "new-legacy", "gpt-5", nil, false, 0, "", false)
	require.NoError(t, err)
	require.False(t, newStickyHit)
	require.Equal(t, int64(2), newAcc.ID)

	// Load-aware legacy path: sticky hits 1, new session picks 2.
	selSticky, err := svc.selectAccountWithLoadAwareness(ctx, &groupID, PlatformOpenAI, "old-legacy", "gpt-5", nil, false, "", false)
	require.NoError(t, err)
	require.Equal(t, int64(1), selSticky.Account.ID)

	selNew, err := svc.selectAccountWithLoadAwareness(ctx, &groupID, PlatformOpenAI, "new-loadaware", "gpt-5", nil, false, "", false)
	require.NoError(t, err)
	require.Equal(t, int64(2), selNew.Account.ID)

	// previous_response_id bound to draining APIKey account continues hitting account 1.
	accID, resolved, _, _ := svc.resolveAccountByPreviousResponseIDForCapability(ctx, &groupID, "resp_drain_1", "gpt-5", nil, "", false)
	require.Equal(t, int64(1), accID)
	require.NotNil(t, resolved)
	require.Equal(t, int64(1), resolved.ID)
	require.Equal(t, 0, wsStore.deleted["resp_drain_1"])
}

func TestGatewayService_DrainBehavior(t *testing.T) {
	ctx := context.Background()
	groupID := int64(20)

	acc1 := Account{
		ID: 1, Name: "claude-draining", Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 5, GroupIDs: []int64{groupID},
	}
	acc1.SetDraining(true)
	acc2 := Account{
		ID: 2, Name: "claude-normal", Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Priority: 50, Concurrency: 5, GroupIDs: []int64{groupID},
	}

	buildGateway := func(accounts []Account, group *Group, bindings map[string]int64, withConcurrency bool) (*GatewayService, *schedulerTestGatewayCache) {
		byID := make(map[int64]*Account, len(accounts))
		for i := range accounts {
			byID[accounts[i].ID] = &accounts[i]
		}
		repo := &mockAccountRepoForPlatform{accounts: accounts, accountsByID: byID}
		cache := &schedulerTestGatewayCache{sessionBindings: bindings, deletedSessions: map[string]int{}}
		var concSvc *ConcurrencyService
		if withConcurrency {
			concSvc = NewConcurrencyService(schedulerTestConcurrencyCache{})
		}
		cfg := testConfig()
		cfg.Gateway.Scheduling.LoadBatchEnabled = withConcurrency
		return &GatewayService{
			accountRepo:        repo,
			groupRepo:          &mockGroupRepoForGemini{groups: map[int64]*Group{group.ID: group}},
			cache:              cache,
			concurrencyService: concSvc,
			cfg:                cfg,
		}, cache
	}

	t.Run("load-aware keeps sticky on draining account and skips it for new sessions", func(t *testing.T) {
		group := &Group{ID: groupID, Platform: PlatformAnthropic, Status: StatusActive}
		svc, cache := buildGateway([]Account{acc1, acc2}, group, map[string]int64{"gw-sticky": 1}, true)

		selSticky, err := svc.selectUnguardedAccountWithLoadAwareness(ctx, &groupID, "gw-sticky", "claude-sonnet-4-5", nil, "", 0)
		require.NoError(t, err)
		require.Equal(t, int64(1), selSticky.Account.ID)
		require.Equal(t, 0, cache.deletedSessions["gw-sticky"])

		selNew, err := svc.selectUnguardedAccountWithLoadAwareness(ctx, &groupID, "gw-new", "claude-sonnet-4-5", nil, "", 0)
		require.NoError(t, err)
		require.Equal(t, int64(2), selNew.Account.ID)
	})

	t.Run("load-aware model routing keeps sticky on draining routed account even when all routed accounts drain", func(t *testing.T) {
		group := &Group{
			ID:                  groupID,
			Platform:            PlatformAnthropic,
			Status:              StatusActive,
			ModelRoutingEnabled: true,
			ModelRouting: map[string][]int64{
				"claude-sonnet-*": {1},
			},
		}
		svc, _ := buildGateway([]Account{acc1, acc2}, group, map[string]int64{"routed-sticky": 1}, true)

		selSticky, err := svc.selectUnguardedAccountWithLoadAwareness(ctx, &groupID, "routed-sticky", "claude-sonnet-4-5", nil, "", 0)
		require.NoError(t, err)
		require.Equal(t, int64(1), selSticky.Account.ID, "routed sticky session must continue hitting draining routed account")

		selNew, err := svc.selectUnguardedAccountWithLoadAwareness(ctx, &groupID, "routed-new", "claude-sonnet-4-5", nil, "", 0)
		require.NoError(t, err)
		require.Equal(t, int64(2), selNew.Account.ID, "new session must skip draining routed account and fall back to account 2")
	})

	t.Run("legacy mixed scheduling keeps sticky on draining account and skips it for new sessions", func(t *testing.T) {
		group := &Group{ID: groupID, Platform: PlatformAnthropic, Status: StatusActive}
		svc, _ := buildGateway([]Account{acc1, acc2}, group, map[string]int64{"legacy-sticky": 1}, false)

		gotSticky, err := svc.selectUnguardedAccountForModelWithExclusions(ctx, &groupID, "legacy-sticky", "claude-sonnet-4-5", nil)
		require.NoError(t, err)
		require.Equal(t, int64(1), gotSticky.ID)

		gotNew, err := svc.selectUnguardedAccountForModelWithExclusions(ctx, &groupID, "legacy-new", "claude-sonnet-4-5", nil)
		require.NoError(t, err)
		require.Equal(t, int64(2), gotNew.ID)
	})
}

func TestGeminiMessagesCompatService_DrainBehavior(t *testing.T) {
	ctx := context.Background()
	groupID := int64(30)
	group := &Group{ID: groupID, Platform: PlatformGemini, Status: StatusActive, Hydrated: true}

	acc1 := Account{
		ID: 1, Platform: PlatformGemini, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Priority: 1, GroupIDs: []int64{groupID},
	}
	acc1.SetDraining(true)
	acc2 := Account{
		ID: 2, Platform: PlatformGemini, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Priority: 50, GroupIDs: []int64{groupID},
	}

	repo := &mockAccountRepoForGemini{
		accounts:     []Account{acc1, acc2},
		accountsByID: map[int64]*Account{1: &acc1, 2: &acc2},
	}
	cache := &mockGatewayCacheForGemini{
		sessionBindings: map[string]int64{"gemini:gem-sticky": 1},
	}
	svc := &GeminiMessagesCompatService{
		accountRepo: repo,
		groupRepo:   &mockGroupRepoForGemini{groups: map[int64]*Group{groupID: group}},
		cache:       cache,
		cfg:         testConfig(),
	}

	gotSticky, err := svc.SelectAccountForModelWithExclusions(ctx, &groupID, "gem-sticky", "gemini-2.5-pro", nil)
	require.NoError(t, err)
	require.Equal(t, int64(1), gotSticky.ID)

	gotNew, err := svc.SelectAccountForModelWithExclusions(ctx, &groupID, "gem-new", "gemini-2.5-pro", nil)
	require.NoError(t, err)
	require.Equal(t, int64(2), gotNew.ID)

	// Draining + rate-limited clears sticky binding and falls back to account 2.
	future := time.Now().Add(10 * time.Minute)
	acc1.RateLimitResetAt = &future
	repo.accounts[0].RateLimitResetAt = &future
	gotAfterLimit, err := svc.SelectAccountForModelWithExclusions(ctx, &groupID, "gem-sticky", "gemini-2.5-pro", nil)
	require.NoError(t, err)
	require.Equal(t, int64(2), gotAfterLimit.ID)
}

func TestAdminService_AccountDrainPassThrough(t *testing.T) {
	ctx := context.Background()
	repo := &drainTestAccountRepo{
		accounts: map[int64]*Account{
			1: {
				ID:          1,
				Name:        "acc-1",
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Status:      StatusActive,
				Schedulable: true,
				Concurrency: 5,
				Priority:    10,
				Extra:       map[string]any{"custom_key": "keep"},
			},
			2: {
				ID:          2,
				Name:        "acc-2",
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Status:      StatusActive,
				Schedulable: true,
				Concurrency: 5,
				Priority:    20,
			},
		},
	}
	svc := &adminServiceImpl{accountRepo: repo}

	// SetAccountDraining toggles extra["draining"] via UpdateExtra.
	updated, err := svc.SetAccountDraining(ctx, 1, true)
	require.NoError(t, err)
	require.True(t, updated.IsDraining())
	require.True(t, updated.Schedulable, "enabling drain must not alter schedulable")
	require.Equal(t, int64(1), repo.lastExtraID)
	require.Equal(t, true, repo.lastExtraPatch[AccountExtraDrainingKey])

	// UpdateAccount preserves draining when Draining is nil even if Extra is submitted without it.
	preserved, err := svc.UpdateAccount(ctx, 1, &UpdateAccountInput{
		Extra: map[string]any{"custom_key": "updated"},
	})
	require.NoError(t, err)
	require.True(t, preserved.IsDraining())
	require.Equal(t, "updated", preserved.Extra["custom_key"])

	// Explicit top-level Draining=false overrides stale cloned extra["draining"]=true.
	cleared, err := svc.UpdateAccount(ctx, 1, &UpdateAccountInput{
		Draining: boolPtr(false),
		Extra:    map[string]any{AccountExtraDrainingKey: true, "custom_key": "final"},
	})
	require.NoError(t, err)
	require.False(t, cleared.IsDraining())
	require.Equal(t, "final", cleared.Extra["custom_key"])

	// BulkUpdateAccounts passes Draining through to repository bulk updates.
	bulkRes, err := svc.BulkUpdateAccounts(ctx, &BulkUpdateAccountsInput{
		AccountIDs: []int64{1, 2},
		Draining:   boolPtr(true),
	})
	require.NoError(t, err)
	require.Equal(t, 2, bulkRes.Success)
	require.NotNil(t, repo.lastBulkUpdate.Draining)
	require.True(t, *repo.lastBulkUpdate.Draining)
	require.Equal(t, true, repo.lastBulkUpdate.Extra[AccountExtraDrainingKey])
	require.True(t, repo.accounts[1].IsDraining())
	require.True(t, repo.accounts[2].IsDraining())
}
