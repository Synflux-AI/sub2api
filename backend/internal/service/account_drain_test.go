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
		if v == nil {
			delete(acc.Extra, k)
		} else {
			acc.Extra[k] = v
		}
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
		if updates.DrainUntil != nil {
			acc.Extra[AccountExtraDrainUntilKey] = updates.DrainUntil.UTC().Format(time.RFC3339)
		}
		if updates.ClearDrainUntil {
			delete(acc.Extra, AccountExtraDrainUntilKey)
		}
		count++
	}
	return count, nil
}

type drainTrackingGatewayCache struct {
	GatewayCache
	sessionBindings map[string]int64
	deletedSessions map[string]int
	refreshCounts   map[string]int
	setCounts       map[string]int
}

func newDrainTrackingGatewayCache(bindings map[string]int64) *drainTrackingGatewayCache {
	copied := make(map[string]int64, len(bindings))
	for k, v := range bindings {
		copied[k] = v
	}
	return &drainTrackingGatewayCache{
		sessionBindings: copied,
		deletedSessions: make(map[string]int),
		refreshCounts:   make(map[string]int),
		setCounts:       make(map[string]int),
	}
}

func (c *drainTrackingGatewayCache) GetSessionAccountID(_ context.Context, _ int64, sessionHash string) (int64, error) {
	if id, ok := c.sessionBindings[sessionHash]; ok {
		return id, nil
	}
	return 0, ErrStickySessionNotFound
}

func (c *drainTrackingGatewayCache) SetSessionAccountID(_ context.Context, _ int64, sessionHash string, accountID int64, _ time.Duration) error {
	c.sessionBindings[sessionHash] = accountID
	c.setCounts[sessionHash]++
	return nil
}

func (c *drainTrackingGatewayCache) RefreshSessionTTL(_ context.Context, _ int64, sessionHash string, _ time.Duration) error {
	c.refreshCounts[sessionHash]++
	return nil
}

func (c *drainTrackingGatewayCache) DeleteSessionAccountID(_ context.Context, _ int64, sessionHash string) error {
	delete(c.sessionBindings, sessionHash)
	c.deletedSessions[sessionHash]++
	return nil
}

type drainTestWSStateStore struct {
	OpenAIWSStateStore
	responseAccount map[string]int64
	deleted         map[string]int
	bindCounts      map[string]int
}

func (s *drainTestWSStateStore) GetResponseAccount(_ context.Context, _ int64, responseID string) (int64, error) {
	return s.responseAccount[responseID], nil
}

func (s *drainTestWSStateStore) BindResponseAccount(_ context.Context, _ int64, responseID string, accountID int64, _ time.Duration) error {
	if s.responseAccount == nil {
		s.responseAccount = make(map[string]int64)
	}
	if s.bindCounts == nil {
		s.bindCounts = make(map[string]int)
	}
	s.responseAccount[responseID] = accountID
	s.bindCounts[responseID]++
	return nil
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
	stickyAcc, stickyHit, _, err := svc.selectAccountForModelWithExclusionsStickyHit(ctx, &groupID, PlatformOpenAI, "old-legacy", "gpt-5", nil, false, 0, "", "", false, OpenAIUpstreamTransportAny)
	require.NoError(t, err)
	require.True(t, stickyHit)
	require.Equal(t, int64(1), stickyAcc.ID)

	newAcc, newStickyHit, _, err := svc.selectAccountForModelWithExclusionsStickyHit(ctx, &groupID, PlatformOpenAI, "new-legacy", "gpt-5", nil, false, 0, "", "", false, OpenAIUpstreamTransportAny)
	require.NoError(t, err)
	require.False(t, newStickyHit)
	require.Equal(t, int64(2), newAcc.ID)

	// Load-aware legacy path: sticky hits 1, new session picks 2.
	selSticky, err := svc.selectAccountWithLoadAwareness(ctx, &groupID, PlatformOpenAI, "old-legacy", "gpt-5", nil, false, "", "", false, OpenAIUpstreamTransportAny)
	require.NoError(t, err)
	require.Equal(t, int64(1), selSticky.Account.ID)

	selNew, err := svc.selectAccountWithLoadAwareness(ctx, &groupID, PlatformOpenAI, "new-loadaware", "gpt-5", nil, false, "", "", false, OpenAIUpstreamTransportAny)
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

func TestAccountDrain_IgnoresReturnedSnapshots(t *testing.T) {
	ctx := context.Background()
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		name, key string
		value     any
	}{
		{"deadline", AccountExtraDrainUntilKey, past},
		{"action", AccountExtraDrainAfterActionKey, DrainAfterPause},
		{"null deadline", AccountExtraDrainUntilKey, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			maintenance := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
				Extra: map[string]any{AccountExtraDrainingKey: true, AccountExtraDrainUntilKey: past, AccountExtraDrainAfterActionKey: DrainAfterPause}}
			active := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}
			repo := &drainTestAccountRepo{accounts: map[int64]*Account{1: maintenance, 2: active}}
			svc := &adminServiceImpl{accountRepo: repo}
			snapshot := func() map[string]any {
				return map[string]any{AccountExtraDrainingKey: true, tc.key: tc.value, "custom_key": "updated"}
			}
			_, err := svc.BulkUpdateAccounts(ctx, &BulkUpdateAccountsInput{AccountIDs: []int64{1, 2}, Extra: snapshot()})
			require.NoError(t, err)
			require.Nil(t, repo.lastBulkUpdate.Draining)
			require.Equal(t, map[string]any{"custom_key": "updated"}, repo.lastBulkUpdate.Extra)
			require.True(t, maintenance.IsDrainExpired())
			require.False(t, maintenance.IsSchedulable())
			require.True(t, active.CanAcceptNewSessions())

			edited, err := svc.UpdateAccount(ctx, 2, &UpdateAccountInput{Extra: snapshot()})
			require.NoError(t, err)
			require.True(t, edited.CanAcceptNewSessions())
			_, err = svc.BulkUpdateAccounts(ctx, &BulkUpdateAccountsInput{AccountIDs: []int64{1}, Draining: boolPtr(true), Extra: snapshot()})
			require.NoError(t, err)
			require.Equal(t, DrainAfterResume, maintenance.Extra[AccountExtraDrainAfterActionKey])
			require.True(t, maintenance.GetDrainUntil().After(time.Now()))
			cleared, err := svc.UpdateAccount(ctx, 1, &UpdateAccountInput{Draining: boolPtr(false), Extra: snapshot()})
			require.NoError(t, err)
			require.False(t, cleared.IsDraining())
		})
	}
}

func TestAccountDrain_WhitespaceDeadline(t *testing.T) {
	past := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	account := &Account{Extra: map[string]any{
		AccountExtraDrainingKey:         true,
		AccountExtraDrainUntilKey:       " \t\u3000" + past.Format(time.RFC3339) + "\r\n ",
		AccountExtraDrainAfterActionKey: DrainAfterResume,
	}}
	require.Equal(t, &past, account.GetDrainUntil())
	require.False(t, account.IsDraining())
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

	// SetAccountDraining toggles extra["draining"] via UpdateExtra and applies default 15m deadline.
	before := time.Now().UTC()
	updated, err := svc.SetAccountDraining(ctx, 1, true, nil, nil)
	require.NoError(t, err)
	require.True(t, updated.IsDraining())
	require.Equal(t, DrainAfterResume, updated.Extra[AccountExtraDrainAfterActionKey])
	require.True(t, updated.Schedulable, "enabling drain must not alter schedulable")
	require.Equal(t, int64(1), repo.lastExtraID)
	require.Equal(t, true, repo.lastExtraPatch[AccountExtraDrainingKey])
	require.NotNil(t, updated.GetDrainUntil(), "default drain should set 15m deadline")
	require.WithinDuration(t, before.Add(15*time.Minute), *updated.GetDrainUntil(), 5*time.Second)

	// UpdateAccount preserves draining AND existing drain_until when Draining & DrainDurationMinutes are nil.
	originalUntil := *updated.GetDrainUntil()
	preserved, err := svc.UpdateAccount(ctx, 1, &UpdateAccountInput{
		Extra: map[string]any{"custom_key": "updated"},
	})
	require.NoError(t, err)
	require.True(t, preserved.IsDraining())
	require.NotNil(t, preserved.GetDrainUntil())
	require.Equal(t, originalUntil, *preserved.GetDrainUntil())
	require.Equal(t, "updated", preserved.Extra["custom_key"])

	// UpdateAccount staying draining=true without DrainDurationMinutes keeps existing drain_until.
	stayDraining, err := svc.UpdateAccount(ctx, 1, &UpdateAccountInput{
		Draining: boolPtr(true),
	})
	require.NoError(t, err)
	require.True(t, stayDraining.IsDraining())
	require.NotNil(t, stayDraining.GetDrainUntil())
	require.Equal(t, originalUntil, *stayDraining.GetDrainUntil())

	pause, resume := DrainAfterPause, DrainAfterResume
	changed, err := svc.UpdateAccount(ctx, 1, &UpdateAccountInput{DrainAfterAction: &pause})
	require.NoError(t, err)
	require.Equal(t, originalUntil, *changed.GetDrainUntil())
	require.Equal(t, pause, changed.Extra[AccountExtraDrainAfterActionKey])

	// SetAccountDraining with duration=0 means unlimited (clears drain_until).
	zero := 0
	unlimited, err := svc.SetAccountDraining(ctx, 1, true, &zero, nil)
	require.NoError(t, err)
	require.True(t, unlimited.IsDraining())
	require.Nil(t, unlimited.GetDrainUntil())
	require.Equal(t, pause, unlimited.Extra[AccountExtraDrainAfterActionKey])
	_, err = svc.SetAccountDraining(ctx, 1, true, &zero, &resume)
	require.Error(t, err)
	_, err = svc.UpdateAccount(ctx, 1, &UpdateAccountInput{DrainAfterAction: &resume})
	require.Error(t, err)
	_, err = svc.BulkUpdateAccounts(ctx, &BulkUpdateAccountsInput{AccountIDs: []int64{1}, Draining: boolPtr(true), DrainDurationMinutes: &zero, DrainAfterAction: &resume})
	require.Error(t, err)

	// Invalid negative duration is rejected.
	neg := -5
	_, err = svc.SetAccountDraining(ctx, 1, true, &neg, nil)
	require.Error(t, err)

	// Explicit top-level Draining=false overrides stale cloned extra["draining"]=true and clears drain_until.
	cleared, err := svc.UpdateAccount(ctx, 1, &UpdateAccountInput{
		Draining: boolPtr(false),
		Extra:    map[string]any{AccountExtraDrainingKey: true, "custom_key": "final"},
	})
	require.NoError(t, err)
	require.False(t, cleared.IsDraining())
	require.Nil(t, cleared.GetDrainUntil())
	require.NotContains(t, cleared.Extra, AccountExtraDrainingKey)
	require.NotContains(t, cleared.Extra, AccountExtraDrainAfterActionKey)
	require.Equal(t, "final", cleared.Extra["custom_key"])

	// An edit opened before expiry may echo the old extra after automatic recovery.
	past := time.Now().Add(-time.Minute)
	repo.accounts[1].SetDrain(true, &past)
	repo.accounts[1].Extra[AccountExtraDrainAfterActionKey] = resume
	edited, err := svc.UpdateAccount(ctx, 1, &UpdateAccountInput{Extra: repo.accounts[1].Extra})
	require.NoError(t, err)
	require.False(t, edited.IsDraining())

	// BulkUpdateAccounts defaults to 15m drain_until when draining=true and duration omitted.
	bulkRes, err := svc.BulkUpdateAccounts(ctx, &BulkUpdateAccountsInput{
		AccountIDs: []int64{1, 2},
		Draining:   boolPtr(true),
	})
	require.NoError(t, err)
	require.Equal(t, 2, bulkRes.Success)
	require.NotNil(t, repo.lastBulkUpdate.Draining)
	require.True(t, *repo.lastBulkUpdate.Draining)
	require.Equal(t, resume, repo.lastBulkUpdate.Extra[AccountExtraDrainAfterActionKey])
	require.NotNil(t, repo.lastBulkUpdate.DrainUntil)
	require.False(t, repo.lastBulkUpdate.ClearDrainUntil)
	require.Equal(t, true, repo.lastBulkUpdate.Extra[AccountExtraDrainingKey])
	require.True(t, repo.accounts[1].IsDraining())
	require.NotNil(t, repo.accounts[1].GetDrainUntil())
	require.True(t, repo.accounts[2].IsDraining())
	require.NotNil(t, repo.accounts[2].GetDrainUntil())

	// BulkUpdateAccounts with duration=0 clears drain_until (unlimited).
	_, err = svc.BulkUpdateAccounts(ctx, &BulkUpdateAccountsInput{
		AccountIDs:           []int64{1, 2},
		Draining:             boolPtr(true),
		DrainDurationMinutes: &zero,
	})
	require.NoError(t, err)
	require.Nil(t, repo.lastBulkUpdate.DrainUntil)
	require.True(t, repo.lastBulkUpdate.ClearDrainUntil)
	require.Nil(t, repo.accounts[1].GetDrainUntil())

	// BulkUpdateAccounts with draining=false disables drain and clears drain_until.
	_, err = svc.BulkUpdateAccounts(ctx, &BulkUpdateAccountsInput{
		AccountIDs: []int64{1, 2},
		Draining:   boolPtr(false),
	})
	require.NoError(t, err)
	require.True(t, repo.lastBulkUpdate.ClearDrainUntil)
	require.False(t, repo.accounts[1].IsDraining())
	require.Nil(t, repo.accounts[1].GetDrainUntil())
}

func TestAccount_DrainResumeBoundary(t *testing.T) {
	until := time.Now().UTC().Truncate(time.Second)
	account := Account{Status: StatusActive, Schedulable: true}
	account.SetDrain(true, &until)
	for _, action := range []string{"", DrainAfterPause, "unknown", DrainAfterResume} {
		if action != "" {
			account.Extra[AccountExtraDrainAfterActionKey] = action
		}
		before, _, _ := account.DrainStateAt(until.Add(-time.Nanosecond))
		require.True(t, before)
		resume := action == DrainAfterResume
		require.Equal(t, !resume, account.IsDrainExpiredAt(until))
		require.Equal(t, !resume, account.IsDraining())
		require.Equal(t, resume, account.CanAcceptNewSessions())
	}
	account.Schedulable = false
	require.False(t, account.IsSchedulable())
}

func TestAccount_DrainDeadlineAndExpiry(t *testing.T) {
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// Default 15 minutes
	until, err := ResolveDrainUntil(true, nil, base)
	require.NoError(t, err)
	require.NotNil(t, until)
	require.Equal(t, base.Add(15*time.Minute), *until)

	// Explicit 30 minutes
	thirty := 30
	until, err = ResolveDrainUntil(true, &thirty, base)
	require.NoError(t, err)
	require.NotNil(t, until)
	require.Equal(t, base.Add(30*time.Minute), *until)

	// 0 means unlimited
	zero := 0
	until, err = ResolveDrainUntil(true, &zero, base)
	require.NoError(t, err)
	require.Nil(t, until)

	// Out of range rejected
	tooLong := MaxAccountDrainDurationMinutes + 1
	_, err = ResolveDrainUntil(true, &tooLong, base)
	require.Error(t, err)

	// Expired drain_until turns IsSchedulable() false while active draining keeps it true.
	future := time.Now().UTC().Add(10 * time.Minute)
	past := time.Now().UTC().Add(-1 * time.Minute)
	acc := &Account{ID: 1, Status: StatusActive, Schedulable: true}
	acc.SetDrain(true, &future)
	require.True(t, acc.IsSchedulable())
	require.False(t, acc.IsDrainExpired())

	acc.SetDrain(true, &past)
	require.True(t, acc.IsDraining())
	require.True(t, acc.IsDrainExpired())
	require.False(t, acc.IsSchedulable(), "expired drain_until must mark account unschedulable")
	require.True(t, shouldClearStickySession(acc, ""))

	// Backward compatibility: draining=true without drain_until never expires.
	legacy := &Account{ID: 2, Status: StatusActive, Schedulable: true, Extra: map[string]any{AccountExtraDrainingKey: true}}
	require.Nil(t, legacy.GetDrainUntil())
	require.False(t, legacy.IsDrainExpired())
	require.True(t, legacy.IsSchedulable())
	require.False(t, shouldClearStickySession(legacy, ""))
}

func TestAccountDrain_ExpiredDeadlineClearsStickyAcrossPlatforms(t *testing.T) {
	ctx := context.Background()
	past := time.Now().UTC().Add(-2 * time.Minute)
	groupID := int64(42)

	t.Run("OpenAI advanced scheduler clears expired drain sticky and fails over", func(t *testing.T) {
		acc1 := Account{
			ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 5, GroupIDs: []int64{groupID},
		}
		acc1.SetDrain(true, &past)
		acc2 := Account{
			ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 50, Concurrency: 5, GroupIDs: []int64{groupID},
		}
		cache := newDrainTrackingGatewayCache(map[string]int64{"openai:expired-sess": 1})
		svc := &OpenAIGatewayService{
			accountRepo:        schedulerTestOpenAIAccountRepo{accounts: []Account{acc1, acc2}},
			cache:              cache,
			concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
			cfg:                &config.Config{RunMode: config.RunModeStandard},
		}
		sched := newDefaultOpenAIAccountScheduler(svc, newOpenAIAccountRuntimeStats())

		sel, dec, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:        &groupID,
			Platform:       PlatformOpenAI,
			SessionHash:    "expired-sess",
			RequestedModel: "gpt-5",
		})
		require.NoError(t, err)
		require.Equal(t, int64(2), sel.Account.ID)
		require.False(t, dec.StickySessionHit)
		require.GreaterOrEqual(t, cache.deletedSessions["openai:expired-sess"], 1)

		// StickyWeighted must also reject expired draining account.
		selWeighted, _, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:         &groupID,
			Platform:        PlatformOpenAI,
			SessionHash:     "expired-weighted",
			RequestedModel:  "gpt-5",
			StickyWeighted:  true,
			StickyAccountID: 1,
		})
		require.NoError(t, err)
		require.Equal(t, int64(2), selWeighted.Account.ID)
	})

	t.Run("OpenAI previous_response_id clears expired drain binding", func(t *testing.T) {
		acc1 := Account{
			ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 5, GroupIDs: []int64{groupID},
		}
		acc1.SetDrain(true, &past)
		wsStore := &drainTestWSStateStore{
			responseAccount: map[string]int64{"resp_expired": 1},
			deleted:         map[string]int{},
		}
		svc := &OpenAIGatewayService{
			accountRepo:        schedulerTestOpenAIAccountRepo{accounts: []Account{acc1}},
			openaiWSStateStore: wsStore,
			cfg:                &config.Config{RunMode: config.RunModeStandard},
		}
		accID, resolved, _, _ := svc.resolveAccountByPreviousResponseIDForCapability(ctx, &groupID, "resp_expired", "gpt-5", nil, "", false)
		require.Equal(t, int64(0), accID)
		require.Nil(t, resolved)
		require.Equal(t, 1, wsStore.deleted["resp_expired"])
	})

	t.Run("GatewayService clears expired drain sticky and fails over", func(t *testing.T) {
		acc1 := Account{
			ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 5, GroupIDs: []int64{groupID},
		}
		acc1.SetDrain(true, &past)
		acc2 := Account{
			ID: 2, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 50, Concurrency: 5, GroupIDs: []int64{groupID},
		}
		group := &Group{ID: groupID, Platform: PlatformAnthropic, Status: StatusActive}
		repo := &mockAccountRepoForPlatform{
			accounts:     []Account{acc1, acc2},
			accountsByID: map[int64]*Account{1: &acc1, 2: &acc2},
		}
		cache := newDrainTrackingGatewayCache(map[string]int64{"gw-expired": 1})
		cfg := testConfig()
		cfg.Gateway.Scheduling.LoadBatchEnabled = true
		svc := &GatewayService{
			accountRepo:        repo,
			groupRepo:          &mockGroupRepoForGemini{groups: map[int64]*Group{groupID: group}},
			cache:              cache,
			concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
			cfg:                cfg,
		}
		sel, err := svc.selectUnguardedAccountWithLoadAwareness(ctx, &groupID, "gw-expired", "claude-sonnet-4-5", nil, "", 0)
		require.NoError(t, err)
		require.Equal(t, int64(2), sel.Account.ID)
	})

	t.Run("Gemini compat clears expired drain sticky and fails over", func(t *testing.T) {
		acc1 := Account{
			ID: 1, Platform: PlatformGemini, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, GroupIDs: []int64{groupID},
		}
		acc1.SetDrain(true, &past)
		acc2 := Account{
			ID: 2, Platform: PlatformGemini, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 50, GroupIDs: []int64{groupID},
		}
		group := &Group{ID: groupID, Platform: PlatformGemini, Status: StatusActive, Hydrated: true}
		repo := &mockAccountRepoForGemini{
			accounts:     []Account{acc1, acc2},
			accountsByID: map[int64]*Account{1: &acc1, 2: &acc2},
		}
		cache := newDrainTrackingGatewayCache(map[string]int64{"gemini:gem-expired": 1})
		svc := &GeminiMessagesCompatService{
			accountRepo: repo,
			groupRepo:   &mockGroupRepoForGemini{groups: map[int64]*Group{groupID: group}},
			cache:       cache,
			cfg:         testConfig(),
		}
		got, err := svc.SelectAccountForModelWithExclusions(ctx, &groupID, "gem-expired", "gemini-2.5-pro", nil)
		require.NoError(t, err)
		require.Equal(t, int64(2), got.ID)
		require.GreaterOrEqual(t, cache.deletedSessions["gemini:gem-expired"], 1)
	})
}

func TestAccountDrain_NoStickyTTLRefreshWhileDraining_NormalRefreshWhenNotDraining(t *testing.T) {
	ctx := context.Background()
	groupID := int64(50)
	future := time.Now().UTC().Add(15 * time.Minute)

	t.Run("OpenAI advanced scheduler skips refresh while draining and refreshes when active", func(t *testing.T) {
		drainingAcc := Account{
			ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 5, GroupIDs: []int64{groupID},
		}
		drainingAcc.SetDrain(true, &future)
		normalAcc := Account{
			ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 5, GroupIDs: []int64{groupID},
		}

		past := time.Now().Add(-time.Minute)
		normalAcc.SetDrain(true, &past)
		normalAcc.Extra[AccountExtraDrainAfterActionKey] = DrainAfterResume

		cache := newDrainTrackingGatewayCache(map[string]int64{
			"openai:sess-drain":  1,
			"openai:sess-normal": 2,
		})
		wsStore := &drainTestWSStateStore{
			responseAccount: map[string]int64{
				"resp_drain":  1,
				"resp_normal": 2,
			},
		}
		svc := &OpenAIGatewayService{
			accountRepo:        schedulerTestOpenAIAccountRepo{accounts: []Account{drainingAcc, normalAcc}},
			cache:              cache,
			openaiWSStateStore: wsStore,
			concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
			cfg:                &config.Config{RunMode: config.RunModeStandard},
		}
		sched := newDefaultOpenAIAccountScheduler(svc, newOpenAIAccountRuntimeStats())

		// Session sticky hit on draining account -> NO refresh, NO re-bind.
		sel, dec, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:        &groupID,
			Platform:       PlatformOpenAI,
			SessionHash:    "sess-drain",
			RequestedModel: "gpt-5",
		})
		require.NoError(t, err)
		require.Equal(t, int64(1), sel.Account.ID)
		require.True(t, dec.StickySessionHit)
		require.Equal(t, 0, cache.refreshCounts["openai:sess-drain"], "draining account must not refresh sticky TTL")
		require.Equal(t, 0, cache.setCounts["openai:sess-drain"], "draining account must not overwrite sticky TTL")

		// previous_response_id hit on draining account -> NO response TTL refresh and NO session re-bind.
		selPrev, decPrev, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:            &groupID,
			Platform:           PlatformOpenAI,
			SessionHash:        "sess-drain",
			PreviousResponseID: "resp_drain",
			RequestedModel:     "gpt-5",
		})
		require.NoError(t, err)
		require.Equal(t, int64(1), selPrev.Account.ID)
		require.True(t, decPrev.StickyPreviousHit)
		require.Equal(t, 0, wsStore.bindCounts["resp_drain"], "previous_response_id hit on draining account must not renew response TTL")
		require.Equal(t, 0, cache.setCounts["openai:sess-drain"], "previous_response_id hit on draining account must not renew session TTL")

		// previous_response_id hit on non-draining account -> DOES refresh response TTL and session binding.
		selPrevNorm, decPrevNorm, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:            &groupID,
			Platform:           PlatformOpenAI,
			SessionHash:        "sess-normal",
			PreviousResponseID: "resp_normal",
			RequestedModel:     "gpt-5",
		})
		require.NoError(t, err)
		require.Equal(t, int64(2), selPrevNorm.Account.ID)
		require.True(t, decPrevNorm.StickyPreviousHit)
		require.Equal(t, 1, wsStore.bindCounts["resp_normal"], "non-draining previous_response_id must refresh response TTL")
		require.Equal(t, 1, cache.setCounts["openai:sess-normal"], "non-draining previous_response_id must refresh session binding")

		// StickyWeighted hit on draining account -> NO session re-bind.
		selWeighted, _, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:         &groupID,
			Platform:        PlatformOpenAI,
			SessionHash:     "sess-drain",
			RequestedModel:  "gpt-5",
			StickyWeighted:  true,
			StickyAccountID: 1,
		})
		require.NoError(t, err)
		require.Equal(t, int64(1), selWeighted.Account.ID)
		require.Equal(t, 0, cache.setCounts["openai:sess-drain"])

		// Normal non-draining account -> MUST refresh sticky TTL as usual.
		selNorm, decNorm, err := sched.Select(ctx, OpenAIAccountScheduleRequest{
			GroupID:        &groupID,
			Platform:       PlatformOpenAI,
			SessionHash:    "sess-normal",
			RequestedModel: "gpt-5",
		})
		require.NoError(t, err)
		require.Equal(t, int64(2), selNorm.Account.ID)
		require.True(t, decNorm.StickySessionHit)
		require.Equal(t, 1, cache.refreshCounts["openai:sess-normal"], "non-draining account must continue refreshing sticky TTL")
	})

	t.Run("OpenAI legacy and load-aware paths skip refresh while draining and refresh when active", func(t *testing.T) {
		drainingAcc := Account{
			ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 5, GroupIDs: []int64{groupID},
		}
		drainingAcc.SetDrain(true, &future)
		normalAcc := Account{
			ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 5, GroupIDs: []int64{groupID},
		}
		cache := newDrainTrackingGatewayCache(map[string]int64{
			"openai:legacy-drain":  1,
			"openai:legacy-normal": 2,
		})
		svc := &OpenAIGatewayService{
			accountRepo:        schedulerTestOpenAIAccountRepo{accounts: []Account{drainingAcc, normalAcc}},
			cache:              cache,
			concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
			cfg:                &config.Config{RunMode: config.RunModeStandard},
		}

		acc, hit, _, err := svc.selectAccountForModelWithExclusionsStickyHit(ctx, &groupID, PlatformOpenAI, "legacy-drain", "gpt-5", nil, false, 0, "", "", false, OpenAIUpstreamTransportAny)
		require.NoError(t, err)
		require.True(t, hit)
		require.Equal(t, int64(1), acc.ID)
		require.Equal(t, 0, cache.refreshCounts["openai:legacy-drain"])

		sel, err := svc.selectAccountWithLoadAwareness(ctx, &groupID, PlatformOpenAI, "legacy-drain", "gpt-5", nil, false, "", "", false, OpenAIUpstreamTransportAny)
		require.NoError(t, err)
		require.Equal(t, int64(1), sel.Account.ID)
		require.Equal(t, 0, cache.refreshCounts["openai:legacy-drain"])

		accNorm, hitNorm, _, err := svc.selectAccountForModelWithExclusionsStickyHit(ctx, &groupID, PlatformOpenAI, "legacy-normal", "gpt-5", nil, false, 0, "", "", false, OpenAIUpstreamTransportAny)
		require.NoError(t, err)
		require.True(t, hitNorm)
		require.Equal(t, int64(2), accNorm.ID)
		require.Equal(t, 1, cache.refreshCounts["openai:legacy-normal"])

		selNorm, err := svc.selectAccountWithLoadAwareness(ctx, &groupID, PlatformOpenAI, "legacy-normal", "gpt-5", nil, false, "", "", false, OpenAIUpstreamTransportAny)
		require.NoError(t, err)
		require.Equal(t, int64(2), selNorm.Account.ID)
		require.Equal(t, 2, cache.refreshCounts["openai:legacy-normal"])
	})

	t.Run("GatewayService skips refresh while draining and refreshes when active", func(t *testing.T) {
		drainingAcc := Account{
			ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 5, GroupIDs: []int64{groupID},
		}
		drainingAcc.SetDrain(true, &future)
		normalAcc := Account{
			ID: 2, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, Concurrency: 5, GroupIDs: []int64{groupID},
		}
		group := &Group{ID: groupID, Platform: PlatformAnthropic, Status: StatusActive}
		repo := &mockAccountRepoForPlatform{
			accounts:     []Account{drainingAcc, normalAcc},
			accountsByID: map[int64]*Account{1: &drainingAcc, 2: &normalAcc},
		}
		cache := newDrainTrackingGatewayCache(map[string]int64{
			"gw-drain":  1,
			"gw-normal": 2,
		})
		cfg := testConfig()
		cfg.Gateway.Scheduling.LoadBatchEnabled = true
		svc := &GatewayService{
			accountRepo:        repo,
			groupRepo:          &mockGroupRepoForGemini{groups: map[int64]*Group{groupID: group}},
			cache:              cache,
			concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
			cfg:                cfg,
		}

		selDrain, err := svc.selectUnguardedAccountWithLoadAwareness(ctx, &groupID, "gw-drain", "claude-sonnet-4-5", nil, "", 0)
		require.NoError(t, err)
		require.Equal(t, int64(1), selDrain.Account.ID)
		require.Equal(t, 0, cache.refreshCounts["gw-drain"])

		selNorm, err := svc.selectUnguardedAccountWithLoadAwareness(ctx, &groupID, "gw-normal", "claude-sonnet-4-5", nil, "", 0)
		require.NoError(t, err)
		require.Equal(t, int64(2), selNorm.Account.ID)
		// 上游已把粘性 TTL 续期移到转发成功之后（handler 层，带 !IsDraining 守卫），选号阶段不再续期。
		require.Equal(t, 0, cache.refreshCounts["gw-normal"])
	})

	t.Run("Gemini compat skips refresh while draining and refreshes when active", func(t *testing.T) {
		drainingAcc := Account{
			ID: 1, Platform: PlatformGemini, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, GroupIDs: []int64{groupID},
		}
		drainingAcc.SetDrain(true, &future)
		normalAcc := Account{
			ID: 2, Platform: PlatformGemini, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Priority: 1, GroupIDs: []int64{groupID},
		}
		group := &Group{ID: groupID, Platform: PlatformGemini, Status: StatusActive, Hydrated: true}
		repo := &mockAccountRepoForGemini{
			accounts:     []Account{drainingAcc, normalAcc},
			accountsByID: map[int64]*Account{1: &drainingAcc, 2: &normalAcc},
		}
		cache := newDrainTrackingGatewayCache(map[string]int64{
			"gemini:gem-drain":  1,
			"gemini:gem-normal": 2,
		})
		svc := &GeminiMessagesCompatService{
			accountRepo: repo,
			groupRepo:   &mockGroupRepoForGemini{groups: map[int64]*Group{groupID: group}},
			cache:       cache,
			cfg:         testConfig(),
		}

		gotDrain, err := svc.SelectAccountForModelWithExclusions(ctx, &groupID, "gem-drain", "gemini-2.5-pro", nil)
		require.NoError(t, err)
		require.Equal(t, int64(1), gotDrain.ID)
		require.Equal(t, 0, cache.refreshCounts["gemini:gem-drain"])

		gotNorm, err := svc.SelectAccountForModelWithExclusions(ctx, &groupID, "gem-normal", "gemini-2.5-pro", nil)
		require.NoError(t, err)
		require.Equal(t, int64(2), gotNorm.ID)
		require.Equal(t, 1, cache.refreshCounts["gemini:gem-normal"])
	})
}
