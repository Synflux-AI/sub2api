//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func videoQueryTask(provider string) *VideoTask {
	return &VideoTask{Provider: provider, UpstreamTaskID: "up-1", RequestedResolution: "720p",
		RequestedDurationSeconds: 6, DurationMaxSeconds: 60, BillingMode: VideoTaskBillingModePerSecond}
}

// 后台查询不依赖 gin.Context，三家上游的终态都归一为同一组观测值。
func TestQueryVideoTaskStatusNormalizesProviders(t *testing.T) {
	for _, tc := range []struct {
		name, provider, body string
		status               int
		account              *Account
		want                 VideoTaskQueryResult
	}{
		{"seedance succeeded", VideoTaskProviderSeedance, `{"status":"succeeded","duration":8,"resolution":"1080p","usage":{"completion_tokens":120}}`, 200, seedanceTestAccount(),
			VideoTaskQueryResult{State: VideoObsStateSucceeded, UpstreamStatus: "succeeded", Resolution: "1080p", DurationSeconds: 8, CompletionTokens: 120}},
		{"seedance running", VideoTaskProviderSeedance, `{"status":"running"}`, 200, seedanceTestAccount(),
			VideoTaskQueryResult{State: VideoObsStateRunning, UpstreamStatus: "running"}},
		{"seedance cancelled", VideoTaskProviderSeedance, `{"status":"cancelled"}`, 200, seedanceTestAccount(),
			VideoTaskQueryResult{State: VideoObsStateCancelled, UpstreamStatus: "cancelled"}},
		{"seedance expired", VideoTaskProviderSeedance, `{"status":"expired"}`, 200, seedanceTestAccount(),
			VideoTaskQueryResult{State: VideoObsStateExpired, UpstreamStatus: "expired"}},
		{"seedance 404", VideoTaskProviderSeedance, `{}`, 404, seedanceTestAccount(),
			VideoTaskQueryResult{State: VideoObsStateNotFound, UpstreamStatus: "not_found"}},
		{"muse completed", VideoTaskProviderMuseVideo, `{"status":"completed","seconds":"4.2"}`, 200, museVideoTestAccount(),
			VideoTaskQueryResult{State: VideoObsStateSucceeded, UpstreamStatus: MuseVideoStatusCompleted, Resolution: "720p", DurationSeconds: 5}},
		{"muse outcome unknown", VideoTaskProviderMuseVideo, `{"status":"failed","failure_reason":"task_outcome_unknown"}`, 200, museVideoTestAccount(),
			VideoTaskQueryResult{State: VideoObsStateUnknown, UpstreamStatus: MuseVideoStatusFailed}},
		{"muse not generated", VideoTaskProviderMuseVideo, `{"status":"failed","error":{"code":"video_not_generated"}}`, 200, museVideoTestAccount(),
			VideoTaskQueryResult{State: VideoObsStateFailed, UpstreamStatus: MuseVideoStatusFailed}},
		{"muse 503", VideoTaskProviderMuseVideo, `{}`, 503, museVideoTestAccount(),
			VideoTaskQueryResult{State: VideoObsStateUnknown, UpstreamStatus: "http_503", Retryable: true}},
		{"grok done", VideoTaskProviderGrok, `{"status":"done","video":{"url":"https://cdn.example.com/v.mp4","duration":7}}`, 200, grokMediaContentTestAccount(),
			VideoTaskQueryResult{State: VideoObsStateSucceeded, UpstreamStatus: "done", Resolution: "720p", DurationSeconds: 7}},
		{"grok done without url", VideoTaskProviderGrok, `{"status":"done"}`, 200, grokMediaContentTestAccount(),
			VideoTaskQueryResult{State: VideoObsStateRunning, UpstreamStatus: "done"}},
		{"grok expired", VideoTaskProviderGrok, `{"status":"expired"}`, 200, grokMediaContentTestAccount(),
			VideoTaskQueryResult{State: VideoObsStateExpired, UpstreamStatus: "expired"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := grokMediaContentStatusResponse(tc.body)
			resp.StatusCode = tc.status
			upstream := &grokMediaContentUpstreamStub{response: resp}
			svc := &OpenAIGatewayService{httpUpstream: upstream}
			got, err := svc.QueryVideoTaskStatus(context.Background(), tc.account, videoQueryTask(tc.provider))
			require.NoError(t, err)
			got.Error = ""
			require.Equal(t, tc.want, *got)
			require.Equal(t, http.MethodGet, upstream.request.Method)
			require.Contains(t, upstream.request.URL.Path, "up-1", "queries use the upstream task id")
		})
	}
}

// 按秒口径：成功但缺计费单位不按 0 结算，重查到期才释放。
func TestVideoTaskObservationRequiresBillableUnits(t *testing.T) {
	svc := &OpenAIGatewayService{}
	now := time.Now()
	task := videoQueryTask(VideoTaskProviderSeedance)
	task.CreatedAt = now
	task.RequestedDurationSeconds = 0
	obs := svc.videoTaskObservationFromQuery(task, &VideoTaskQueryResult{State: VideoObsStateSucceeded}, 1, now, time.Hour, now)
	require.Equal(t, task.Status, obs.Status)
	require.Empty(t, obs.ReleaseReason)

	obs = svc.videoTaskObservationFromQuery(task, &VideoTaskQueryResult{State: VideoObsStateSucceeded}, 2, now, time.Hour, now.Add(2*time.Hour))
	require.Equal(t, VideoTaskStatusFailed, obs.Status)
	require.Equal(t, VideoTaskReleaseUsageMissing, obs.ReleaseReason)
}

func TestComputeVideoTaskCostAndHoldEstimate(t *testing.T) {
	snap := &VideoTaskPriceSnapshot{BillingMode: VideoTaskBillingModePerSecond,
		PerSecond: map[string]float64{"720p": 0.1}, PerRequest: map[string]float64{"1080p": 2}, Multiplier: 1.5}
	require.InDelta(t, 0.9, ComputeVideoTaskCost(snap, VideoTaskBillingModePerSecond, "720p", 6, 0).ActualCost, 1e-12)
	require.InDelta(t, 3, ComputeVideoTaskCost(snap, VideoTaskBillingModePerSecond, "1080p", 6, 0).ActualCost, 1e-12, "per-request tiers ignore duration")
	require.InDelta(t, 0.9, EstimateVideoHoldAmount(snap, "720p", 6, 0), 1e-12, "hold uses the same frozen price")

	token := &VideoTaskPriceSnapshot{BillingMode: VideoTaskBillingModeToken, OutputToken: 2e-6, Multiplier: 1}
	tokens := EstimateSeedanceTokenUpperBound("720p", 5)
	require.Equal(t, (1280*720*24*5/1024*3/2/100)*100, tokens)
	require.InDelta(t, float64(tokens)*2e-6, EstimateVideoHoldAmount(token, "720p", 5, tokens), 1e-9)

	restored := PriceSnapshotFromMap(snap.Map())
	require.Equal(t, snap.PerSecond, restored.PerSecond)
	require.Equal(t, snap.PerRequest, restored.PerRequest)
	require.InDelta(t, snap.Multiplier, restored.Multiplier, 1e-12)
}

// 未配置任何可用价格（非 Grok 模型不使用兜底价）时拒绝创建。
func TestResolveVideoPriceSnapshotRejectsUnpricedModels(t *testing.T) {
	svc := &OpenAIGatewayService{}
	key := &APIKey{ID: 1, Group: &Group{ID: 2, RateMultiplier: 1}}
	_, err := svc.ResolveVideoPriceSnapshot(context.Background(), key, 1, "some-video-model", VideoTaskBillingModePerSecond)
	require.ErrorIs(t, err, ErrVideoTaskPricingMissing)
	_, err = svc.ResolveVideoPriceSnapshot(context.Background(), key, 1, "some-video-model", VideoTaskBillingModeToken)
	require.ErrorIs(t, err, ErrVideoTaskPricingMissing)

	grok, err := svc.ResolveVideoPriceSnapshot(context.Background(), key, 1, "grok-imagine-video", VideoTaskBillingModePerSecond)
	require.NoError(t, err, "grok keeps its built-in default price")
	require.Positive(t, grok.PerSecond["480p"])

	key.Group.VideoModelPrices = map[string]map[string]float64{"some-video-model": {"720p": 0.3}}
	snap, err := svc.ResolveVideoPriceSnapshot(context.Background(), key, 1, "some-video-model", VideoTaskBillingModePerSecond)
	require.NoError(t, err)
	require.Equal(t, map[string]float64{"720p": 0.3}, snap.PerSecond)
	require.False(t, snap.HasTier("1080p"))
}

// 创建生命周期：冻结余额 → 确认回填 → 失败释放；订阅计费不冻结。
func TestVideoTaskCreateLifecycle(t *testing.T) {
	repo := NewMemoryVideoTaskRepository()
	billing := &videoHoldBillingRepo{}
	svc := &OpenAIGatewayService{videoTaskRepo: repo, usageBillingRepo: billing}
	groupID := int64(2)
	key := &APIKey{ID: 1, GroupID: &groupID, Group: &Group{ID: 2, RateMultiplier: 1,
		VideoModelPrices: map[string]map[string]float64{"m": {"720p": 0.1}}}}
	plan := VideoTaskCreatePlan{Provider: VideoTaskProviderMuseVideo, Model: "m", Resolution: "720p", DurationSeconds: 6}

	task, err := svc.PrepareVideoTaskCreate(context.Background(), key, nil, 7, plan)
	require.NoError(t, err)
	require.Equal(t, VideoTaskHoldHeld, task.HoldState)
	require.InDelta(t, 0.6, task.HoldAmount, 1e-12)
	require.InDelta(t, 0.6, billing.reserved, 1e-12)
	require.NoError(t, svc.ConfirmVideoTaskCreated(context.Background(), task, 21, "vid_1", "up-1", "upstream-m"))
	got, _ := repo.GetByProviderTaskKey(context.Background(), VideoTaskProviderMuseVideo, "vid_1")
	require.Equal(t, VideoTaskStatusPending, got.Status)
	require.Equal(t, int64(21), got.AccountID)
	require.Equal(t, "up-1", got.UpstreamTaskID)

	failed, err := svc.PrepareVideoTaskCreate(context.Background(), key, nil, 7, plan)
	require.NoError(t, err)
	svc.AbortVideoTaskCreate(context.Background(), failed, "upstream rejected", false)
	got = repo.Get(failed.ID)
	require.Equal(t, VideoTaskStatusCreateFailed, got.Status)
	require.Equal(t, VideoTaskHoldReleased, got.HoldState)
	require.Empty(t, got.TaskKey, "failed creates never occupy a task id")
	require.InDelta(t, 0.6, billing.released, 1e-12)

	_, err = svc.PrepareVideoTaskCreate(context.Background(), key, nil, 7, VideoTaskCreatePlan{Provider: VideoTaskProviderMuseVideo, Model: "m", Resolution: "1080p", DurationSeconds: 6})
	require.ErrorIs(t, err, ErrVideoTaskPricingMissing, "unpriced resolution is rejected before reaching the upstream")

	key.Group.SubscriptionType = SubscriptionTypeSubscription
	sub, err := svc.PrepareVideoTaskCreate(context.Background(), key, &UserSubscription{ID: 9}, 7, plan)
	require.NoError(t, err)
	require.Equal(t, VideoTaskHoldNone, sub.HoldState, "subscription billing does not freeze balance")
	require.Equal(t, int64(9), sub.SubscriptionID)
}

type insufficientHoldRepo struct{ videoHoldBillingRepo }

func (*insufficientHoldRepo) ReserveBatchImageBalance(context.Context, *BatchImageBalanceHoldCommand) (*BatchImageBalanceHoldResult, error) {
	return nil, ErrBatchImageInsufficientBalance
}

// 余额不足以冻结时拒绝创建，任务终止，不会提交到上游。
func TestVideoTaskCreateRejectsInsufficientBalance(t *testing.T) {
	repo := NewMemoryVideoTaskRepository()
	svc := &OpenAIGatewayService{videoTaskRepo: repo, usageBillingRepo: &insufficientHoldRepo{}}
	key := &APIKey{ID: 1, Group: &Group{ID: 2, RateMultiplier: 1, VideoModelPrices: map[string]map[string]float64{"m": {"720p": 0.1}}}}
	_, err := svc.PrepareVideoTaskCreate(context.Background(), key, nil, 7, VideoTaskCreatePlan{Provider: VideoTaskProviderGrok, Model: "m", Resolution: "720p", DurationSeconds: 6})
	require.ErrorIs(t, err, ErrVideoTaskInsufficientHold)
	all := repo.All()
	require.Len(t, all, 1)
	require.Equal(t, VideoTaskStatusCreateFailed, all[0].Status)
	require.Equal(t, VideoTaskHoldNone, all[0].HoldState)
}
