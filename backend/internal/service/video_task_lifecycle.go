package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// SetVideoTaskRepository 注入视频任务仓储（wire 装配）。
func (s *OpenAIGatewayService) SetVideoTaskRepository(repo VideoTaskRepository) {
	if s != nil {
		s.videoTaskRepo = repo
	}
}

// VideoTaskRepo 返回视频任务仓储（可能为 nil：未装配时退回旧行为由调用方处理）。
func (s *OpenAIGatewayService) VideoTaskRepo() VideoTaskRepository {
	if s == nil {
		return nil
	}
	return s.videoTaskRepo
}

// VideoTaskProviderForEndpoint 返回端点对应的视频任务 provider；非视频任务端点返回空。
func VideoTaskProviderForEndpoint(endpoint GrokMediaEndpoint) string {
	switch {
	case endpoint.IsSeedance():
		return VideoTaskProviderSeedance
	case endpoint.IsMuseVideo():
		return VideoTaskProviderMuseVideo
	case endpoint == GrokMediaEndpointVideosGenerations, endpoint == GrokMediaEndpointVideosEdits,
		endpoint == GrokMediaEndpointVideosExtensions, endpoint == GrokMediaEndpointVideoStatus,
		endpoint == GrokMediaEndpointVideoContent:
		return VideoTaskProviderGrok
	}
	return ""
}

// VideoTaskCreatePlan 是创建视频任务前确定的计价、冻结与请求快照。
type VideoTaskCreatePlan struct {
	Provider           string
	TaskKey            string // 网关签发的任务 ID（Muse）；Grok / Seedance 为空，创建成功后回填
	Model              string
	OriginalModel      string
	BillingMode        string
	Resolution         string
	DurationSeconds    int
	DurationMaxSeconds int
	HoldTokenEstimate  int
	RequestSnapshot    map[string]any
}

// PrepareVideoTaskCreate 冻结计价、写入 creating 行并冻结余额。返回的任务需在创建成功后
// 调用 ConfirmVideoTaskCreated，失败时调用 AbortVideoTaskCreate。
// 订阅计费用户不冻结余额（与批量生图一致）。
func (s *OpenAIGatewayService) PrepareVideoTaskCreate(ctx context.Context, apiKey *APIKey, subscription *UserSubscription, userID int64, plan VideoTaskCreatePlan) (*VideoTask, error) {
	if s == nil || s.videoTaskRepo == nil {
		return nil, errors.New("video task repository is not configured")
	}
	if apiKey == nil {
		return nil, ErrVideoTaskPricingMissing
	}
	billingMode := plan.BillingMode
	if billingMode == "" {
		billingMode = VideoTaskBillingModePerSecond
	}
	snap, err := s.ResolveVideoPriceSnapshot(ctx, apiKey, userID, plan.Model, billingMode)
	if err != nil {
		return nil, err
	}
	resolution := plan.Resolution
	if r, ok := LookupVideoBillingResolution(resolution); ok {
		resolution = r
	} else if resolution == "" {
		resolution = VideoBillingResolution720P
	}
	if !snap.HasTier(resolution) {
		return nil, ErrVideoTaskPricingMissing
	}
	now := time.Now()
	task := &VideoTask{
		Provider:                 plan.Provider,
		TaskKey:                  strings.TrimSpace(plan.TaskKey),
		LocalID:                  uuid.NewString(),
		UserID:                   userID,
		APIKeyID:                 apiKey.ID,
		Status:                   VideoTaskStatusCreating,
		Model:                    plan.Model,
		BillingModel:             plan.Model,
		OriginalModel:            firstNonEmpty(plan.OriginalModel, plan.Model),
		BillingMode:              billingMode,
		RequestedResolution:      resolution,
		RequestedDurationSeconds: plan.DurationSeconds,
		DurationMaxSeconds:       plan.DurationMaxSeconds,
		PriceSnapshot:            snap.Map(),
		RequestSnapshot:          plan.RequestSnapshot,
		HoldState:                VideoTaskHoldNone,
		NextAttemptAt:            now.Add(DefaultVideoTaskCreatingTimeout),
		CreatedAt:                now,
	}
	if apiKey.GroupID != nil {
		task.GroupID = *apiKey.GroupID
	}
	subscriptionBill := subscription != nil && apiKey.Group != nil && apiKey.Group.IsSubscriptionType()
	if subscriptionBill {
		task.SubscriptionID = subscription.ID
	}
	hold := 0.0
	if !subscriptionBill {
		hold = EstimateVideoHoldAmount(snap, resolution, plan.DurationSeconds, plan.HoldTokenEstimate)
	}
	task.HoldAmount = hold
	if err := s.videoTaskRepo.Create(ctx, task); err != nil {
		return nil, err
	}
	if hold > 0 {
		if err := reserveVideoHold(ctx, s.usageBillingRepo, task, hold); err != nil {
			_ = s.videoTaskRepo.MarkCreatingFailed(ctx, task.ID, VideoTaskStatusCreateFailed, "hold_rejected", truncateVideoTaskError(err.Error()))
			return nil, err
		}
		task.HoldState = VideoTaskHoldHeld
		if err := s.videoTaskRepo.UpdateHoldState(ctx, task.ID, VideoTaskHoldHeld); err != nil {
			logger.L().Warn("video_task.update_hold_state_failed", zap.Int64("task_id", task.ID), zap.Error(err))
		}
	}
	return task, nil
}

// ConfirmVideoTaskCreated 上游创建成功后回填任务 ID 与绑定账号，进入待结算。
func (s *OpenAIGatewayService) ConfirmVideoTaskCreated(ctx context.Context, task *VideoTask, accountID int64, taskKey, upstreamTaskID, upstreamModel string) error {
	if s == nil || s.videoTaskRepo == nil || task == nil {
		return errors.New("video task is not prepared")
	}
	task.AccountID = accountID
	task.UpstreamModel = upstreamModel
	if task.TaskKey == "" {
		task.TaskKey = taskKey
	}
	task.UpstreamTaskID = upstreamTaskID
	if err := s.videoTaskRepo.SetCreatedAccount(ctx, task.ID, accountID, upstreamModel); err != nil {
		return err
	}
	return s.videoTaskRepo.UpdateAfterCreate(ctx, task.ID, task.TaskKey, upstreamTaskID, time.Now().Add(DefaultVideoTaskInitialDelay))
}

// AbortVideoTaskCreate 上游明确未受理时终止任务并释放冻结。
// outcomeUnknown=true 表示上游可能已受理但未拿到任务 ID：保持 creating，交由 worker 超时处理。
func (s *OpenAIGatewayService) AbortVideoTaskCreate(ctx context.Context, task *VideoTask, reason string, outcomeUnknown bool) {
	if s == nil || s.videoTaskRepo == nil || task == nil {
		return
	}
	if outcomeUnknown {
		logger.L().Warn("video_task.create_outcome_unknown", zap.Int64("task_id", task.ID), zap.String("reason", reason))
		return
	}
	if err := s.videoTaskRepo.MarkCreatingFailed(ctx, task.ID, VideoTaskStatusCreateFailed, "create_rejected", truncateVideoTaskError(reason)); err != nil {
		logger.L().Warn("video_task.abort_mark_failed", zap.Int64("task_id", task.ID), zap.Error(err))
		return
	}
	if task.HoldState == VideoTaskHoldHeld {
		if err := releaseVideoHold(ctx, s.usageBillingRepo, task); err == nil {
			_ = s.videoTaskRepo.UpdateHoldState(ctx, task.ID, VideoTaskHoldReleased)
			task.HoldState = VideoTaskHoldReleased
		}
		// 释放失败时 worker 会在 create_failed 行上重试（见 VideoTaskSettlementService.retryReleases）。
	}
}

// LookupOwnedVideoTask 按 (provider, task_key) 查找任务并校验归属（用户、API Key）。
func (s *OpenAIGatewayService) LookupOwnedVideoTask(ctx context.Context, provider, taskKey string, userID, apiKeyID int64) (*VideoTask, error) {
	if s == nil || s.videoTaskRepo == nil {
		return nil, errors.New("video task repository is not configured")
	}
	task, err := s.videoTaskRepo.GetByProviderTaskKey(ctx, provider, strings.TrimSpace(taskKey))
	if err != nil || task == nil {
		return nil, err
	}
	if task.UserID != userID || task.APIKeyID != apiKeyID {
		return nil, nil
	}
	return task, nil
}

// LookupOwnedVideoTaskInGroup 在 LookupOwnedVideoTask 基础上要求同一分组：与原 Redis 绑定按分组隔离一致，
// API Key 被移到其他分组后不能再查询 / 下载原分组创建的任务（结算不受影响）。
func (s *OpenAIGatewayService) LookupOwnedVideoTaskInGroup(ctx context.Context, provider, taskKey string, userID, apiKeyID int64, groupID *int64) (*VideoTask, error) {
	task, err := s.LookupOwnedVideoTask(ctx, provider, taskKey, userID, apiKeyID)
	if err != nil || task == nil {
		return task, err
	}
	gid := int64(0)
	if groupID != nil {
		gid = *groupID
	}
	if task.GroupID != gid {
		return nil, nil
	}
	return task, nil
}

// HintVideoTaskTerminal 客户端路径观测到终态时提示 worker 尽快处理（不参与结算）。
func (s *OpenAIGatewayService) HintVideoTaskTerminal(ctx context.Context, task *VideoTask) {
	if s == nil || s.videoTaskRepo == nil || task == nil || task.IsTerminal() {
		return
	}
	hintCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := s.videoTaskRepo.TouchNextAttempt(hintCtx, task.ID); err != nil {
		logger.L().Debug("video_task.hint_failed", zap.Int64("task_id", task.ID), zap.Error(err))
	}
}

type videoTaskCreatedHookKey struct{}
type videoTaskCtxKey struct{}

// VideoTaskCreatedHook 在上游确认创建（拿到任务 ID）后、向客户端写响应前调用，
// 把任务 ID 与绑定账号写入 video_tasks；返回错误时转发层回 502，不把无法跟踪的任务交给客户端。
type VideoTaskCreatedHook func(upstreamTaskID, taskKey, upstreamModel string, accountID int64) error

func WithVideoTaskCreatedHook(ctx context.Context, hook VideoTaskCreatedHook) context.Context {
	if hook == nil {
		return ctx
	}
	return context.WithValue(ctx, videoTaskCreatedHookKey{}, hook)
}

func runVideoTaskCreatedHook(ctx context.Context, upstreamTaskID, taskKey, upstreamModel string, accountID int64) error {
	hook, _ := ctx.Value(videoTaskCreatedHookKey{}).(VideoTaskCreatedHook)
	if hook == nil {
		return nil
	}
	return hook(upstreamTaskID, taskKey, upstreamModel, accountID)
}

// WithVideoTask 把已校验归属的任务行放进上下文，供查询 / 下载 / 删除路径使用。
func WithVideoTask(ctx context.Context, task *VideoTask) context.Context {
	if task == nil {
		return ctx
	}
	return context.WithValue(ctx, videoTaskCtxKey{}, task)
}

func VideoTaskFromContext(ctx context.Context) *VideoTask {
	if ctx == nil {
		return nil
	}
	task, _ := ctx.Value(videoTaskCtxKey{}).(*VideoTask)
	return task
}

// videoTaskPending 把任务行转成旧的创建快照结构，供 Muse / Seedance 的响应构造复用。
func videoTaskPending(task *VideoTask) *GrokVideoPendingBilling {
	if task == nil {
		return nil
	}
	p := &GrokVideoPendingBilling{
		Model:                   task.Model,
		BillingModel:            task.BillingModel,
		UpstreamModel:           task.UpstreamModel,
		OriginalModel:           task.OriginalModel,
		VideoResolution:         task.RequestedResolution,
		VideoDurationSeconds:    task.RequestedDurationSeconds,
		VideoDurationMaxSeconds: task.DurationMaxSeconds,
		Provider:                task.Provider,
		UpstreamTaskID:          task.UpstreamTaskID,
		AccountID:               task.AccountID,
		CreatedAt:               task.CreatedAt.UTC().Format(time.RFC3339Nano),
	}
	if task.Provider == VideoTaskProviderMuseVideo {
		p.Provider = museVideoProvider
	}
	if task.BillingMode == VideoTaskBillingModePerSecond {
		p.VideoBillingMode = SeedanceBillingModePerSecond
	}
	return p
}

// MuseVideoAbsoluteMaxDurationSeconds 是 Muse 视频接入的时长绝对上限（计费封顶仍以请求时长为准）。
func MuseVideoAbsoluteMaxDurationSeconds() int { return openAIVideosAbsoluteMaxDurationSecs }

// SeedanceRequestedResolutionAndDuration 读取 Seedance 创建请求的分辨率与时长，用于 token 口径的冻结估算。
// 缺省按 720p、5 秒；自动时长（-1）按 Seedance 单段上限 12 秒估算。
func SeedanceRequestedResolutionAndDuration(body []byte) (string, int) {
	resolution := VideoBillingResolution720P
	if r, ok := LookupVideoBillingResolution(gjson.GetBytes(body, "resolution").String()); ok {
		resolution = r
	}
	duration := SeedanceDefaultDurationSeconds
	if v := gjson.GetBytes(body, "duration"); v.Type == gjson.Number {
		switch n := int(v.Int()); {
		case n == -1:
			duration = 12
		case n > 0:
			duration = n
		}
	}
	return resolution, duration
}
