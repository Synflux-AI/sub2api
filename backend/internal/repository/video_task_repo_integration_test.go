//go:build integration

package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func newIntegrationVideoTask(provider string) *service.VideoTask {
	now := time.Now()
	return &service.VideoTask{
		Provider: provider, LocalID: uuid.NewString(), UserID: now.UnixNano() % 1000000, APIKeyID: 2, GroupID: 3,
		Status: service.VideoTaskStatusCreating, Model: "video-model", BillingModel: "video-model",
		BillingMode: service.VideoTaskBillingModePerSecond, RequestedResolution: "720p", RequestedDurationSeconds: 5,
		DurationMaxSeconds: 3600, PriceSnapshot: map[string]any{"billing_mode": "per_second", "multiplier": 1.0, "per_second": map[string]any{"720p": 0.1}},
		RequestSnapshot: map[string]any{"user_agent": "ua"}, HoldAmount: 0.5, HoldState: service.VideoTaskHoldHeld,
		NextAttemptAt: now.Add(-time.Second), CreatedAt: now,
	}
}

func TestVideoTaskRepository_Lifecycle(t *testing.T) {
	ctx := context.Background()
	repo := NewVideoTaskRepository(testEntClient(t), integrationDB)

	// 创建时 task_key 为空：失败的创建不会占用任务 ID。
	a := newIntegrationVideoTask(service.VideoTaskProviderMuseVideo)
	b := newIntegrationVideoTask(service.VideoTaskProviderMuseVideo)
	require.NoError(t, repo.Create(ctx, a))
	require.NoError(t, repo.Create(ctx, b))

	key := "vid_" + uuid.NewString()
	require.NoError(t, repo.SetCreatedAccount(ctx, a.ID, 21, "upstream-model"))
	require.NoError(t, repo.UpdateAfterCreate(ctx, a.ID, key, "up-1", time.Now().Add(-time.Second)))
	require.Error(t, repo.UpdateAfterCreate(ctx, b.ID, key, "up-2", time.Now()), "(provider, task_key) is unique once set")
	require.NoError(t, repo.MarkCreatingFailed(ctx, b.ID, service.VideoTaskStatusCreateFailed, "create_rejected", "x"))

	got, err := repo.GetByProviderTaskKey(ctx, service.VideoTaskProviderMuseVideo, key)
	require.NoError(t, err)
	require.Equal(t, a.ID, got.ID)
	require.Equal(t, int64(21), got.AccountID)
	require.Equal(t, "up-1", got.UpstreamTaskID)
	require.Equal(t, service.VideoTaskStatusPending, got.Status)
	require.InDelta(t, 0.1, got.PriceSnapshot["per_second"].(map[string]any)["720p"], 1e-12)

	// 观测到成功：转 settling 并固化计费单位；费用只写一次。
	require.NoError(t, repo.RecordObservation(ctx, a.ID, &service.VideoTaskObservation{
		Status: service.VideoTaskStatusSettling, UpstreamStatus: "succeeded",
		ObservedUnits: map[string]any{"duration_seconds": 6, "resolution": "720p"}, Attempts: 1, NextAttemptAt: time.Now().Add(-time.Second),
	}))
	require.NoError(t, repo.SaveSettledCost(ctx, a.ID, map[string]any{"actual_cost": 0.6}))
	require.NoError(t, repo.SaveSettledCost(ctx, a.ID, map[string]any{"actual_cost": 9.9}))
	got, err = repo.GetByID(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, service.VideoTaskStatusSettling, got.Status)
	require.InDelta(t, 0.6, got.SettledCost["actual_cost"], 1e-12, "settled cost is write-once")
	require.EqualValues(t, 6, got.ObservedUnits["duration_seconds"])

	require.NoError(t, repo.MarkSettled(ctx, a.ID))
	got, _ = repo.GetByID(ctx, a.ID)
	require.Equal(t, service.VideoTaskStatusSettled, got.Status)
	require.Equal(t, service.VideoTaskHoldReleased, got.HoldState)
	require.NotNil(t, got.SettledAt)

	// 失败类终态且冻结未释放的行可被补释放扫描到。
	stranded, err := repo.ListPendingHoldReleases(ctx, 1000)
	require.NoError(t, err)
	found := false
	for _, task := range stranded {
		if task.ID == b.ID {
			found = true
		}
		require.NotEqual(t, a.ID, task.ID)
	}
	require.True(t, found)
}

// 多副本并发领取：同一到期任务只被领取一次（FOR UPDATE SKIP LOCKED + 租约）。
func TestVideoTaskRepository_ClaimDueTasksIsExclusive(t *testing.T) {
	ctx := context.Background()
	repo := NewVideoTaskRepository(testEntClient(t), integrationDB)
	ids := map[int64]bool{}
	for range 20 {
		task := newIntegrationVideoTask(service.VideoTaskProviderSeedance)
		require.NoError(t, repo.Create(ctx, task))
		require.NoError(t, repo.UpdateAfterCreate(ctx, task.ID, "seedance:"+uuid.NewString(), "up", time.Now().Add(-time.Minute)))
		ids[task.ID] = true
	}

	var mu sync.Mutex
	seen := map[int64]int{}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, err := repo.ClaimDueTasks(ctx, 1000, time.Minute)
			require.NoError(t, err)
			mu.Lock()
			defer mu.Unlock()
			for _, task := range claimed {
				seen[task.ID]++
			}
		}()
	}
	wg.Wait()
	for id := range ids {
		require.Equal(t, 1, seen[id], "task %d must be claimed exactly once", id)
	}

	// 租约内不会被再次领取。
	again, err := repo.ClaimDueTasks(ctx, 1000, time.Minute)
	require.NoError(t, err)
	for _, task := range again {
		require.False(t, ids[task.ID])
	}
}

// 视频任务的余额冻结 / 释放复用 frozen_balance：按 video_hold / video_release 幂等，重放不重复变动余额。
func TestVideoTaskHoldAndReleaseAreIdempotent(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	user := mustCreateUser(t, client, &service.User{Balance: 10})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "sk-video-" + uuid.NewString()})
	billing := NewUsageBillingRepository(client, integrationDB)
	task := &service.VideoTask{LocalID: uuid.NewString(), UserID: user.ID, APIKeyID: key.ID}

	balances := func() (float64, float64) {
		var balance, frozen float64
		require.NoError(t, integrationDB.QueryRowContext(ctx,
			`SELECT balance, COALESCE(frozen_balance, 0) FROM users WHERE id = $1`, user.ID).Scan(&balance, &frozen))
		return balance, frozen
	}

	hold := service.VideoHoldCommand(task, service.VideoHoldRequestID(task.LocalID), 2.5, 0)
	for range 2 {
		_, err := billing.ReserveBatchImageBalance(ctx, hold)
		require.NoError(t, err)
	}
	balance, frozen := balances()
	require.InDelta(t, 7.5, balance, 1e-9)
	require.InDelta(t, 2.5, frozen, 1e-9)

	release := service.VideoHoldCommand(task, service.VideoReleaseRequestID(task.LocalID), 2.5, 0)
	for range 2 {
		_, err := billing.ReleaseBatchImageBalance(ctx, release)
		require.NoError(t, err)
	}
	balance, frozen = balances()
	require.InDelta(t, 10, balance, 1e-9)
	require.InDelta(t, 0, frozen, 1e-9)

	// 余额不足以冻结时拒绝，余额不变。
	big := &service.VideoTask{LocalID: uuid.NewString(), UserID: user.ID, APIKeyID: key.ID}
	_, err := billing.ReserveBatchImageBalance(ctx, service.VideoHoldCommand(big, service.VideoHoldRequestID(big.LocalID), 100, 0))
	require.ErrorIs(t, err, service.ErrBatchImageInsufficientBalance)
	balance, _ = balances()
	require.InDelta(t, 10, balance, 1e-9)
}
