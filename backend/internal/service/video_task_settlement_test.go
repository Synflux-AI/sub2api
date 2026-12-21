//go:build unit

package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// videoHoldBillingRepo 记录冻结 / 释放调用，按 request_id 幂等（与 usage_billing_dedup 一致）。
type videoHoldBillingRepo struct {
	UsageBillingRepository
	mu          sync.Mutex
	seen        map[string]bool
	reserved    float64
	released    float64
	failRelease int
}

func (r *videoHoldBillingRepo) ReserveBatchImageBalance(_ context.Context, cmd *BatchImageBalanceHoldCommand) (*BatchImageBalanceHoldResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = map[string]bool{}
	}
	if !r.seen[cmd.RequestID] {
		r.seen[cmd.RequestID] = true
		r.reserved += cmd.HoldAmount
	}
	return &BatchImageBalanceHoldResult{}, nil
}

func (r *videoHoldBillingRepo) ReleaseBatchImageBalance(_ context.Context, cmd *BatchImageBalanceHoldCommand) (*BatchImageBalanceHoldResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failRelease > 0 {
		r.failRelease--
		return nil, errors.New("db unavailable")
	}
	if r.seen == nil {
		r.seen = map[string]bool{}
	}
	// 与真实仓储一致：只释放确实以 HoldRequestID 冻结过的金额（防幻影释放）。
	holdID := cmd.HoldRequestID
	if holdID == "" {
		holdID = BatchImageHoldRequestID(cmd.BatchID)
	}
	if !r.seen[holdID] {
		return &BatchImageBalanceHoldResult{}, nil
	}
	if !r.seen[cmd.RequestID] {
		r.seen[cmd.RequestID] = true
		r.released += cmd.HoldAmount
	}
	return &BatchImageBalanceHoldResult{}, nil
}

// videoSettlementHarness 组装 worker：查询与记账由测试控制，记账按 video:<task> 幂等计数。
type videoSettlementHarness struct {
	repo    *MemoryVideoTaskRepository
	billing *videoHoldBillingRepo
	svc     *VideoTaskSettlementService
	now     time.Time

	mu        sync.Mutex
	query     func(task *VideoTask) (*VideoTaskQueryResult, error)
	recordErr error
	billed    map[string]*CostBreakdown
	records   int
	noAccount bool
}

func newVideoSettlementHarness(t *testing.T) *videoSettlementHarness {
	t.Helper()
	h := &videoSettlementHarness{
		repo:    NewMemoryVideoTaskRepository(),
		billing: &videoHoldBillingRepo{},
		now:     time.Now(),
		billed:  map[string]*CostBreakdown{},
	}
	h.repo.Now = func() time.Time { return h.now }
	gateway := &OpenAIGatewayService{usageBillingRepo: h.billing, videoTaskRepo: h.repo}
	cfg := DefaultVideoTaskSettlementConfig()
	cfg.MaxTracking = time.Hour
	cfg.CreatingTimeout = 2 * time.Minute
	h.svc = NewVideoTaskSettlementService(gateway, h.repo, nil, cfg)
	h.svc.now = func() time.Time { return h.now }
	h.svc.loadAccount = func(_ context.Context, id int64) (*Account, error) {
		if h.noAccount {
			return nil, errors.New("not found")
		}
		return &Account{ID: id}, nil
	}
	h.svc.queryStatus = func(_ context.Context, _ *Account, task *VideoTask) (*VideoTaskQueryResult, error) {
		return h.query(task)
	}
	h.svc.recordFn = func(_ context.Context, task *VideoTask, cost *CostBreakdown) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.records++
		if h.recordErr != nil {
			return h.recordErr
		}
		key := StableVideoBillingRequestID(task.TaskKey)
		if _, ok := h.billed[key]; !ok {
			h.billed[key] = cost
		}
		return nil
	}
	return h
}

// seed 创建一个已确认、冻结了余额的按秒任务：720p 0.1/秒、请求 5 秒，冻结 0.5。
func (h *videoSettlementHarness) seed(t *testing.T, mutate func(*VideoTask)) *VideoTask {
	t.Helper()
	snap := &VideoTaskPriceSnapshot{BillingMode: VideoTaskBillingModePerSecond,
		PerSecond: map[string]float64{"480p": 0.05, "720p": 0.1}, Multiplier: 1}
	task := &VideoTask{
		Provider: VideoTaskProviderSeedance, TaskKey: "seedance:t1", UpstreamTaskID: "t1", LocalID: "local-1",
		UserID: 1, APIKeyID: 2, GroupID: 3, AccountID: 4, Status: VideoTaskStatusPending,
		Model: "video-model", BillingModel: "video-model", BillingMode: VideoTaskBillingModePerSecond,
		RequestedResolution: "720p", RequestedDurationSeconds: 5, DurationMaxSeconds: SeedanceMaxBillingDurationSeconds,
		PriceSnapshot: snap.Map(), HoldAmount: 0.5, HoldState: VideoTaskHoldHeld,
		NextAttemptAt: h.now, CreatedAt: h.now,
	}
	if mutate != nil {
		mutate(task)
	}
	_, _ = h.billing.ReserveBatchImageBalance(context.Background(), VideoHoldCommand(task, VideoHoldRequestID(task.LocalID), task.HoldAmount, 0))
	return h.repo.Seed(task)
}

// run 推进时间到下次可领取并执行一轮。
func (h *videoSettlementHarness) run(advance time.Duration) {
	h.now = h.now.Add(advance)
	h.svc.runOnce(context.Background())
}

func succeeded(seconds int, resolution string, tokens int) func(*VideoTask) (*VideoTaskQueryResult, error) {
	return func(*VideoTask) (*VideoTaskQueryResult, error) {
		return &VideoTaskQueryResult{State: VideoObsStateSucceeded, UpstreamStatus: "succeeded",
			DurationSeconds: seconds, Resolution: resolution, CompletionTokens: tokens}, nil
	}
}

// 客户端从不查询 / 下载：worker 自动结算，恰好一笔，冻结释放。
func TestVideoSettlementSettlesWithoutClientPolling(t *testing.T) {
	h := newVideoSettlementHarness(t)
	task := h.seed(t, nil)
	h.query = succeeded(5, "720p", 0)

	h.run(0)
	for range 5 {
		h.run(time.Hour)
	}

	got := h.repo.Get(task.ID)
	require.Equal(t, VideoTaskStatusSettled, got.Status)
	require.Equal(t, VideoTaskHoldReleased, got.HoldState)
	require.Len(t, h.billed, 1)
	require.InDelta(t, 0.5, h.billed["video:seedance:t1"].ActualCost, 1e-12)
	require.Equal(t, 1, h.records, "settled tasks are never claimed again")
	require.InDelta(t, 0.5, h.billing.released, 1e-12)
}

// 实际时长长于请求：按实际秒数扣费（多于冻结），冻结全额释放；短于请求则少扣。
func TestVideoSettlementChargesActualUnitsAndReleasesHold(t *testing.T) {
	for _, tc := range []struct {
		name       string
		seconds    int
		resolution string
		want       float64
	}{
		{"longer than requested", 8, "720p", 0.8},
		{"shorter than requested", 3, "720p", 0.3},
		{"lower resolution", 5, "480p", 0.25},
		// 实际分辨率没有冻结价时按已冻结档位中的最高价计，避免少收。
		{"unpriced resolution", 5, "1080p", 0.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newVideoSettlementHarness(t)
			task := h.seed(t, nil)
			h.query = succeeded(tc.seconds, tc.resolution, 0)
			h.run(0)
			require.Equal(t, VideoTaskStatusSettled, h.repo.Get(task.ID).Status)
			require.InDelta(t, tc.want, h.billed["video:seedance:t1"].ActualCost, 1e-12)
			require.InDelta(t, 0.5, h.billing.released, 1e-12)
		})
	}
}

// 记账失败保持 settling 重试；费用首次计算后固化，期间改价不改变金额（指纹稳定）。
func TestVideoSettlementRetriesRecordWithFrozenCost(t *testing.T) {
	h := newVideoSettlementHarness(t)
	task := h.seed(t, nil)
	h.query = succeeded(5, "720p", 0)
	h.recordErr = errors.New("db timeout")

	h.run(0)
	got := h.repo.Get(task.ID)
	require.Equal(t, VideoTaskStatusSettling, got.Status, "confirmed success is never released while billing fails")
	require.Equal(t, VideoTaskHoldHeld, got.HoldState)
	require.InDelta(t, 0.5, CostFromSettledMap(got.SettledCost).ActualCost, 1e-12)

	// 管理员改价：冻结的快照与已固化的费用都不受影响。
	h.repo.mu.Lock()
	h.repo.Tasks[task.ID].PriceSnapshot = (&VideoTaskPriceSnapshot{BillingMode: VideoTaskBillingModePerSecond, PerSecond: map[string]float64{"720p": 9}, Multiplier: 1}).Map()
	h.repo.mu.Unlock()
	h.query = func(*VideoTask) (*VideoTaskQueryResult, error) {
		t.Fatal("settling tasks must not query the upstream again")
		return nil, nil
	}

	h.recordErr = nil
	h.run(time.Hour)
	got = h.repo.Get(task.ID)
	require.Equal(t, VideoTaskStatusSettled, got.Status)
	require.InDelta(t, 0.5, h.billed["video:seedance:t1"].ActualCost, 1e-12)
	require.InDelta(t, 0.5, h.billing.released, 1e-12)
}

// 记账成功、释放冻结失败（进程在两步之间崩溃的等价情形）：重放时记账幂等，冻结最终释放。
func TestVideoSettlementReplaysAfterReleaseFailure(t *testing.T) {
	h := newVideoSettlementHarness(t)
	task := h.seed(t, nil)
	h.query = succeeded(5, "720p", 0)
	h.billing.failRelease = 1

	h.run(0)
	require.Equal(t, VideoTaskStatusSettling, h.repo.Get(task.ID).Status)
	h.run(time.Hour)
	got := h.repo.Get(task.ID)
	require.Equal(t, VideoTaskStatusSettled, got.Status)
	require.Len(t, h.billed, 1, "replayed billing is deduplicated by video:<task>")
	require.InDelta(t, 0.5, h.billing.released, 1e-12)
}

// 上游明确失败 / 取消 / 过期：不扣费，释放冻结。
func TestVideoSettlementReleasesOnTerminalFailure(t *testing.T) {
	for state, status := range map[string]string{
		VideoObsStateFailed:    VideoTaskStatusFailed,
		VideoObsStateCancelled: VideoTaskStatusCancelled,
		VideoObsStateExpired:   VideoTaskStatusExpired,
	} {
		t.Run(state, func(t *testing.T) {
			h := newVideoSettlementHarness(t)
			task := h.seed(t, nil)
			h.query = func(*VideoTask) (*VideoTaskQueryResult, error) {
				return &VideoTaskQueryResult{State: state}, nil
			}
			h.run(0)
			got := h.repo.Get(task.ID)
			require.Equal(t, status, got.Status)
			require.Equal(t, VideoTaskHoldReleased, got.HoldState)
			require.Empty(t, h.billed)
			require.InDelta(t, 0.5, h.billing.released, 1e-12)
		})
	}
}

// 运行中 / 查不到 / 结果未知 / 账号不可用：时限内重试，不释放；到时限按未生成释放并记录原因。
func TestVideoSettlementReleasesUndeterminedTasksAtTrackingTimeout(t *testing.T) {
	for _, tc := range []struct {
		name      string
		query     *VideoTaskQueryResult
		noAccount bool
		reason    string
	}{
		{"still running", &VideoTaskQueryResult{State: VideoObsStateRunning}, false, VideoTaskReleaseTrackingTimeout},
		{"upstream 404", &VideoTaskQueryResult{State: VideoObsStateNotFound}, false, VideoTaskReleaseUpstreamNotFound},
		{"outcome unknown", &VideoTaskQueryResult{State: VideoObsStateUnknown, Error: "task outcome unknown"}, false, VideoTaskReleaseOutcomeUnknown},
		{"account removed", nil, true, VideoTaskReleaseAccountUnavailable},
		{"credential unavailable", &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: "credential unavailable"}, false, VideoTaskReleaseAccountUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newVideoSettlementHarness(t)
			task := h.seed(t, nil)
			h.noAccount = tc.noAccount
			h.query = func(*VideoTask) (*VideoTaskQueryResult, error) { return tc.query, nil }

			h.run(0)
			h.run(30 * time.Minute)
			got := h.repo.Get(task.ID)
			require.Equal(t, VideoTaskStatusPending, got.Status, "retried within the tracking window")
			require.Equal(t, VideoTaskHoldHeld, got.HoldState)

			h.run(31 * time.Minute)
			got = h.repo.Get(task.ID)
			require.Equal(t, VideoTaskStatusFailed, got.Status)
			require.Equal(t, tc.reason, got.ReleaseReason)
			require.Equal(t, VideoTaskHoldReleased, got.HoldState)
			require.Empty(t, h.billed)
		})
	}
}

// 按 token：成功但缺 usage 时重查，usage 出现后按 tokens 结算；一直缺失则到期释放。
func TestVideoSettlementTokenMode(t *testing.T) {
	tokenTask := func(task *VideoTask) {
		task.BillingMode = VideoTaskBillingModeToken
		task.PriceSnapshot = (&VideoTaskPriceSnapshot{BillingMode: VideoTaskBillingModeToken, OutputToken: 1e-6, Multiplier: 2}).Map()
	}
	t.Run("usage arrives later", func(t *testing.T) {
		h := newVideoSettlementHarness(t)
		task := h.seed(t, tokenTask)
		h.query = succeeded(5, "720p", 0)
		h.run(0)
		require.Equal(t, VideoTaskStatusPending, h.repo.Get(task.ID).Status, "success without usage is not billed at zero")
		h.query = succeeded(5, "720p", 100000)
		h.run(time.Minute)
		require.Equal(t, VideoTaskStatusSettled, h.repo.Get(task.ID).Status)
		cost := h.billed["video:seedance:t1"]
		require.InDelta(t, 0.1, cost.TotalCost, 1e-12)
		require.InDelta(t, 0.2, cost.ActualCost, 1e-12)
		require.Equal(t, string(BillingModeToken), cost.BillingMode)
	})
	t.Run("usage never arrives", func(t *testing.T) {
		h := newVideoSettlementHarness(t)
		task := h.seed(t, tokenTask)
		h.query = succeeded(5, "720p", 0)
		h.run(0)
		h.run(2 * time.Hour)
		got := h.repo.Get(task.ID)
		require.Equal(t, VideoTaskStatusFailed, got.Status)
		require.Equal(t, VideoTaskReleaseUsageMissing, got.ReleaseReason)
		require.Empty(t, h.billed)
	})
}

// 进程在拿到上游任务 ID 前崩溃：creating 行超时后释放冻结。
func TestVideoSettlementCreatingTimeout(t *testing.T) {
	h := newVideoSettlementHarness(t)
	task := h.seed(t, func(task *VideoTask) {
		task.Status, task.TaskKey, task.UpstreamTaskID, task.AccountID = VideoTaskStatusCreating, "", "", 0
	})
	h.query = func(*VideoTask) (*VideoTaskQueryResult, error) {
		t.Fatal("creating tasks have no upstream id to query")
		return nil, nil
	}
	h.run(0)
	require.Equal(t, VideoTaskStatusCreating, h.repo.Get(task.ID).Status)
	h.run(3 * time.Minute)
	got := h.repo.Get(task.ID)
	require.Equal(t, VideoTaskStatusCreateFailed, got.Status)
	require.Equal(t, VideoTaskReleaseCreatingTimeout, got.ReleaseReason)
	require.InDelta(t, 0.5, h.billing.released, 1e-12)
}

// 多副本并发：同一到期任务只被一个 worker 领取，只结算一次。
func TestVideoSettlementConcurrentWorkersSettleOnce(t *testing.T) {
	h := newVideoSettlementHarness(t)
	h.seed(t, nil)
	h.query = succeeded(5, "720p", 0)
	other := NewVideoTaskSettlementService(h.svc.gateway, h.repo, nil, h.svc.cfg)
	other.now, other.loadAccount, other.queryStatus, other.recordFn = h.svc.now, h.svc.loadAccount, h.svc.queryStatus, h.svc.recordFn

	var wg sync.WaitGroup
	for _, w := range []*VideoTaskSettlementService{h.svc, other, h.svc, other} {
		wg.Add(1)
		go func(w *VideoTaskSettlementService) {
			defer wg.Done()
			w.runOnce(context.Background())
		}(w)
	}
	wg.Wait()
	require.Equal(t, 1, h.records)
	require.Len(t, h.billed, 1)
	require.InDelta(t, 0.5, h.billing.released, 1e-12)
}

// 释放失败的失败类终态行每轮补释放。
func TestVideoSettlementRetriesStrandedReleases(t *testing.T) {
	h := newVideoSettlementHarness(t)
	task := h.seed(t, nil)
	h.query = func(*VideoTask) (*VideoTaskQueryResult, error) {
		return &VideoTaskQueryResult{State: VideoObsStateFailed}, nil
	}
	h.billing.failRelease = 2 // 终态释放与同轮补释放都失败
	h.run(0)
	got := h.repo.Get(task.ID)
	require.Equal(t, VideoTaskStatusFailed, got.Status)
	require.Equal(t, VideoTaskHoldHeld, got.HoldState)
	h.run(time.Minute)
	require.Equal(t, VideoTaskHoldReleased, h.repo.Get(task.ID).HoldState)
	require.InDelta(t, 0.5, h.billing.released, 1e-12)
}

// 告警只统计异常释放：正常失败不计；达到数量与比例阈值或连续多轮出现才告警，冷却期内不重复。
func TestVideoSettlementAlertThresholds(t *testing.T) {
	h := newVideoSettlementHarness(t)
	s := h.svc
	s.cfg.AlertMinCount, s.cfg.AlertMinRatio, s.cfg.AlertConsecutiveRounds = 10, 0.1, 3
	alerts := 0
	countAlerts := func(stats *videoSettlementRoundStats) {
		before := len(s.lastAlertAt)
		s.evaluateAlerts(stats)
		alerts += len(s.lastAlertAt) - before
	}
	round := func(processed int, byReason map[string]int) *videoSettlementRoundStats {
		return &videoSettlementRoundStats{processed: processed, releasedByKey: byReason, releasedAmt: map[string]float64{}}
	}
	countAlerts(round(200, map[string]int{"upstream_failed": 150}))
	require.Zero(t, alerts, "explicit upstream failures never alert")
	countAlerts(round(500, map[string]int{VideoTaskReleaseUpstreamNotFound: 12}))
	require.Zero(t, alerts, "count without ratio does not alert under high concurrency")
	countAlerts(round(50, map[string]int{VideoTaskReleaseTrackingTimeout: 12}))
	require.Equal(t, 1, alerts, "count and ratio both reached")
	countAlerts(round(50, map[string]int{VideoTaskReleaseTrackingTimeout: 12}))
	require.Equal(t, 1, alerts, "cooldown suppresses repeats")
	for i := range 3 {
		countAlerts(round(500, map[string]int{VideoTaskReleaseUpstreamNotFound: 1}))
		if i < 2 {
			require.Equal(t, 1, alerts, "isolated rounds below threshold do not alert")
		}
	}
	require.Equal(t, 2, alerts, "third consecutive round of the same reason alerts")
}
