package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ingresssource"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

// VideoTaskSettlementConfig 是结算 worker 的运行参数。
type VideoTaskSettlementConfig struct {
	Enabled                bool
	Interval               time.Duration
	BatchSize              int
	Lease                  time.Duration
	InitialDelay           time.Duration
	BackoffMin             time.Duration
	BackoffMax             time.Duration
	MaxTracking            time.Duration
	CreatingTimeout        time.Duration
	AlertMinCount          int
	AlertMinRatio          float64
	AlertConsecutiveRounds int
	AlertCooldown          time.Duration
}

func DefaultVideoTaskSettlementConfig() VideoTaskSettlementConfig {
	return VideoTaskSettlementConfig{
		Enabled:                true,
		Interval:               DefaultVideoTaskSettlementInterval,
		BatchSize:              DefaultVideoTaskSettlementBatch,
		Lease:                  DefaultVideoTaskSettlementLease,
		InitialDelay:           DefaultVideoTaskInitialDelay,
		BackoffMin:             DefaultVideoTaskBackoffMin,
		BackoffMax:             DefaultVideoTaskBackoffMax,
		MaxTracking:            DefaultVideoTaskMaxTracking,
		CreatingTimeout:        DefaultVideoTaskCreatingTimeout,
		AlertMinCount:          DefaultVideoTaskAlertMinCount,
		AlertMinRatio:          DefaultVideoTaskAlertMinRatio,
		AlertConsecutiveRounds: DefaultVideoTaskAlertConsecutive,
		AlertCooldown:          DefaultVideoTaskAlertCooldown,
	}
}

// VideoTaskSettlementService 后台跟踪异步视频任务并结算（#435）。
// 多副本安全：领取走 FOR UPDATE SKIP LOCKED + 租约；结算幂等：
// 费用首次计算后固化到 video_tasks.settled_cost，RecordUsage 按 video:<task> 去重。
type VideoTaskSettlementService struct {
	gateway   *OpenAIGatewayService
	repo      VideoTaskRepository
	apiKeySvc *APIKeyService
	cfg       VideoTaskSettlementConfig
	now       func() time.Time

	larkService *LarkService
	opsService  *OpsService

	// 测试注入点：默认分别为按 ID 读账号、查询上游状态、记账（RecordUsage）。
	loadAccount func(ctx context.Context, id int64) (*Account, error)
	queryStatus func(ctx context.Context, account *Account, task *VideoTask) (*VideoTaskQueryResult, error)
	recordFn    func(ctx context.Context, task *VideoTask, cost *CostBreakdown) error

	alertMu          sync.Mutex
	consecutiveByKey map[string]int
	lastAlertAt      map[string]time.Time

	stopCh   chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

const videoTaskSettlementJobName = "video_task_settlement"

// SetAlertNotifier 注入现有飞书告警通道与任务心跳（复用 ops 配置，不新增通知渠道）。
func (s *VideoTaskSettlementService) SetAlertNotifier(lark *LarkService, ops *OpsService) {
	if s == nil {
		return
	}
	s.larkService = lark
	s.opsService = ops
}

func NewVideoTaskSettlementService(gateway *OpenAIGatewayService, repo VideoTaskRepository, apiKeySvc *APIKeyService, cfg VideoTaskSettlementConfig) *VideoTaskSettlementService {
	def := DefaultVideoTaskSettlementConfig()
	if cfg.Interval <= 0 {
		cfg.Interval = def.Interval
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = def.BatchSize
	}
	if cfg.Lease <= 0 {
		cfg.Lease = def.Lease
	}
	if cfg.InitialDelay < 0 {
		cfg.InitialDelay = def.InitialDelay
	}
	if cfg.BackoffMin <= 0 {
		cfg.BackoffMin = def.BackoffMin
	}
	if cfg.BackoffMax <= 0 {
		cfg.BackoffMax = def.BackoffMax
	}
	if cfg.MaxTracking <= 0 {
		cfg.MaxTracking = def.MaxTracking
	}
	if cfg.CreatingTimeout <= 0 {
		cfg.CreatingTimeout = def.CreatingTimeout
	}
	if cfg.AlertMinCount <= 0 {
		cfg.AlertMinCount = def.AlertMinCount
	}
	if cfg.AlertMinRatio <= 0 {
		cfg.AlertMinRatio = def.AlertMinRatio
	}
	if cfg.AlertConsecutiveRounds <= 0 {
		cfg.AlertConsecutiveRounds = def.AlertConsecutiveRounds
	}
	if cfg.AlertCooldown <= 0 {
		cfg.AlertCooldown = def.AlertCooldown
	}
	svc := &VideoTaskSettlementService{
		gateway:   gateway,
		repo:      repo,
		apiKeySvc: apiKeySvc,
		cfg:       cfg,
		now:       time.Now,
		stopCh:    make(chan struct{}),

		consecutiveByKey: map[string]int{},
		lastAlertAt:      map[string]time.Time{},
	}
	svc.loadAccount = func(ctx context.Context, id int64) (*Account, error) {
		if gateway == nil || gateway.accountRepo == nil {
			return nil, errors.New("account repository not configured")
		}
		return gateway.accountRepo.GetByID(ctx, id)
	}
	svc.queryStatus = func(ctx context.Context, account *Account, task *VideoTask) (*VideoTaskQueryResult, error) {
		return gateway.QueryVideoTaskStatus(ctx, account, task)
	}
	svc.recordFn = svc.recordUsage
	return svc
}

func (s *VideoTaskSettlementService) Start() {
	if s == nil || !s.cfg.Enabled {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(s.cfg.Interval)
		defer ticker.Stop()
		s.runOnce(context.Background())
		for {
			select {
			case <-s.stopCh:
				return
			case <-ticker.C:
				s.runOnce(context.Background())
			}
		}
	}()
}

func (s *VideoTaskSettlementService) Stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() { close(s.stopCh) })
	s.wg.Wait()
}

type videoSettlementRoundStats struct {
	processed     int
	releasedByKey map[string]int
	releasedAmt   map[string]float64
}

func (s *VideoTaskSettlementService) runOnce(ctx context.Context) {
	if s == nil || s.repo == nil || s.gateway == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			logger.L().Error("video_task_settlement.panic_recovered", zap.Any("panic", r))
		}
	}()
	runAt := s.now()
	roundCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	tasks, err := s.repo.ClaimDueTasks(roundCtx, s.cfg.BatchSize, s.cfg.Lease)
	if err != nil {
		logger.L().Warn("video_task_settlement.claim_failed", zap.Error(err))
		s.recordHeartbeat(runAt, nil, err)
		return
	}
	stats := &videoSettlementRoundStats{releasedByKey: map[string]int{}, releasedAmt: map[string]float64{}}
	for _, task := range tasks {
		s.processTask(roundCtx, task, stats)
	}
	stats.processed = len(tasks)
	s.retryReleases(roundCtx)
	s.evaluateAlerts(stats)
	s.recordHeartbeat(runAt, stats, nil)
}

// retryReleases 补释放：任务已进入失败类终态，但当时释放冻结失败（数据库抖动等）。
func (s *VideoTaskSettlementService) retryReleases(ctx context.Context) {
	tasks, err := s.repo.ListPendingHoldReleases(ctx, s.cfg.BatchSize)
	if err != nil {
		logger.L().Warn("video_task_settlement.list_pending_releases_failed", zap.Error(err))
		return
	}
	for _, task := range tasks {
		if err := releaseVideoHold(ctx, s.gateway.usageBillingRepo, task); err != nil {
			continue
		}
		_ = s.repo.UpdateHoldState(ctx, task.ID, VideoTaskHoldReleased)
	}
}

func (s *VideoTaskSettlementService) processTask(ctx context.Context, task *VideoTask, stats *videoSettlementRoundStats) {
	if task == nil {
		return
	}
	switch task.Status {
	case VideoTaskStatusCreating:
		s.processCreating(ctx, task, stats)
		return
	case VideoTaskStatusSettling:
		s.trySettle(ctx, task)
		return
	case VideoTaskStatusPending:
		s.processPending(ctx, task, stats)
	default:
		return
	}
}

// processCreating 创建阶段的超时判定：进程在拿到上游任务 ID 前崩溃 / 上游响应丢失。
func (s *VideoTaskSettlementService) processCreating(ctx context.Context, task *VideoTask, stats *videoSettlementRoundStats) {
	if s.now().Sub(task.CreatedAt) < s.cfg.CreatingTimeout {
		next := task.CreatedAt.Add(s.cfg.CreatingTimeout)
		_ = s.repo.Reschedule(ctx, task.ID, task.Attempts+1, next, "waiting for create confirmation")
		return
	}
	if err := s.repo.MarkCreatingFailed(ctx, task.ID, VideoTaskStatusCreateFailed, VideoTaskReleaseCreatingTimeout, "create did not confirm upstream task id in time"); err != nil {
		logger.L().Warn("video_task_settlement.mark_creating_failed_error", zap.Int64("task_id", task.ID), zap.Error(err))
		return
	}
	task.Status = VideoTaskStatusCreateFailed
	s.releaseHoldAndRecord(ctx, task, VideoTaskReleaseCreatingTimeout, stats)
}

func (s *VideoTaskSettlementService) processPending(ctx context.Context, task *VideoTask, stats *videoSettlementRoundStats) {
	account, err := s.loadAccount(ctx, task.AccountID)
	if err != nil || account == nil {
		s.handleQueryUnavailable(ctx, task, stats, VideoTaskReleaseAccountUnavailable, "bound account not found")
		return
	}
	queryCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	q, err := s.queryStatus(queryCtx, account, task)
	if err != nil || q == nil {
		lastErr := "query failed"
		if err != nil {
			lastErr = truncateVideoTaskError(err.Error())
		}
		s.handleQueryUnavailable(ctx, task, stats, VideoTaskReleaseAccountUnavailable, lastErr)
		return
	}
	attempts := task.Attempts + 1
	next := s.nextAttempt(task, attempts)
	obs := s.gateway.videoTaskObservationFromQuery(task, q, attempts, next, s.cfg.MaxTracking, s.now())
	if obs == nil {
		return
	}
	if err := s.repo.RecordObservation(ctx, task.ID, obs); err != nil {
		logger.L().Warn("video_task_settlement.record_observation_failed", zap.Int64("task_id", task.ID), zap.Error(err))
		return
	}
	task.Status = obs.Status
	task.ObservedUnits = obs.ObservedUnits
	task.ReleaseReason = obs.ReleaseReason
	task.Attempts = obs.Attempts
	switch obs.Status {
	case VideoTaskStatusSettling:
		s.trySettle(ctx, task)
	case VideoTaskStatusFailed, VideoTaskStatusCancelled, VideoTaskStatusExpired:
		s.releaseHoldAndRecord(ctx, task, firstNonEmpty(obs.ReleaseReason, "upstream_terminal"), stats)
	}
}

func (s *VideoTaskSettlementService) handleQueryUnavailable(ctx context.Context, task *VideoTask, stats *videoSettlementRoundStats, reason, lastErr string) {
	if videoTaskExceededTracking(task, s.cfg.MaxTracking, s.now()) {
		obs := &VideoTaskObservation{
			Status:        VideoTaskStatusFailed,
			ReleaseReason: reason,
			LastError:     truncateVideoTaskError(lastErr),
			Attempts:      task.Attempts + 1,
			NextAttemptAt: s.now(),
		}
		if err := s.repo.RecordObservation(ctx, task.ID, obs); err != nil {
			logger.L().Warn("video_task_settlement.record_observation_failed", zap.Int64("task_id", task.ID), zap.Error(err))
			return
		}
		task.Status = VideoTaskStatusFailed
		s.releaseHoldAndRecord(ctx, task, reason, stats)
		return
	}
	attempts := task.Attempts + 1
	_ = s.repo.Reschedule(ctx, task.ID, attempts, s.nextAttempt(task, attempts), truncateVideoTaskError(lastErr))
}

// trySettle 记账并释放冻结。费用首次计算后固化，重放复用同一结果，不会因改价产生指纹冲突。
func (s *VideoTaskSettlementService) trySettle(ctx context.Context, task *VideoTask) {
	cost := CostFromSettledMap(task.SettledCost)
	if cost == nil {
		cost = s.computeCost(task)
		if cost == nil {
			logger.L().Error("video_task_settlement.units_missing",
				zap.Int64("task_id", task.ID), zap.String("task_key", task.TaskKey))
			return
		}
		if err := s.repo.SaveSettledCost(ctx, task.ID, costToSettledMap(cost)); err != nil {
			logger.L().Warn("video_task_settlement.save_cost_failed", zap.Int64("task_id", task.ID), zap.Error(err))
			return
		}
		task.SettledCost = costToSettledMap(cost)
	}

	if err := s.recordFn(ctx, task, cost); err != nil {
		attempts := task.Attempts + 1
		next := s.nextAttempt(task, attempts)
		logger.L().Warn("video_task_settlement.record_usage_failed",
			zap.Int64("task_id", task.ID), zap.String("task_key", task.TaskKey), zap.Error(err))
		if attempts <= 3 || attempts%10 == 1 {
			logger.LegacyPrintf("service.video_task_settlement",
				"ALERT: video task settlement failing task_id=%d task_key=%s attempts=%d err=%v", task.ID, task.TaskKey, attempts, err)
		}
		_ = s.repo.Reschedule(ctx, task.ID, attempts, next, truncateVideoTaskError(err.Error()))
		return
	}

	if task.HoldState == VideoTaskHoldHeld {
		if err := releaseVideoHold(ctx, s.gateway.usageBillingRepo, task); err != nil {
			attempts := task.Attempts + 1
			_ = s.repo.Reschedule(ctx, task.ID, attempts, s.nextAttempt(task, attempts), truncateVideoTaskError(err.Error()))
			return
		}
	}
	if err := s.repo.MarkSettled(ctx, task.ID); err != nil {
		logger.L().Warn("video_task_settlement.mark_settled_failed", zap.Int64("task_id", task.ID), zap.Error(err))
	}
	task.Status = VideoTaskStatusSettled
}

func (s *VideoTaskSettlementService) computeCost(task *VideoTask) *CostBreakdown {
	snap := PriceSnapshotFromMap(task.PriceSnapshot)
	if snap == nil {
		return nil
	}
	resolution := task.RequestedResolution
	duration := task.RequestedDurationSeconds
	tokens := 0
	if task.ObservedUnits != nil {
		if v, ok := task.ObservedUnits["resolution"].(string); ok && strings.TrimSpace(v) != "" {
			resolution = v
		}
		if v, ok := numberFromAny(task.ObservedUnits["duration_seconds"]); ok && v > 0 {
			duration = int(v)
		}
		if v, ok := numberFromAny(task.ObservedUnits["completion_tokens"]); ok && v > 0 {
			tokens = int(v)
		}
	}
	return ComputeVideoTaskCost(snap, task.BillingMode, resolution, videoTaskBillableSeconds(task, duration), tokens)
}

func (s *VideoTaskSettlementService) recordUsage(ctx context.Context, task *VideoTask, cost *CostBreakdown) error {
	gw := s.gateway
	if s.apiKeySvc == nil {
		return errors.New("api key service not configured for video task settlement")
	}
	apiKey, err := s.apiKeySvc.GetByID(ctx, task.APIKeyID)
	if err != nil || apiKey == nil {
		return errors.New("api key not found for video task settlement")
	}
	if apiKey.Group == nil && task.GroupID > 0 && s.apiKeySvc.groupRepo != nil {
		if group, gErr := s.apiKeySvc.groupRepo.GetByID(ctx, task.GroupID); gErr == nil {
			apiKey.Group = group
		}
	}
	if apiKey.Group == nil {
		return errors.New("group not found for video task settlement")
	}
	user, err := gw.userRepo.GetByID(ctx, task.UserID)
	if err != nil || user == nil {
		return errors.New("user not found for video task settlement")
	}
	account, err := gw.accountRepo.GetByID(ctx, task.AccountID)
	if err != nil || account == nil {
		return errors.New("account not found for video task settlement")
	}
	apiKey.User = user
	if task.GroupID > 0 {
		apiKey.GroupID = &task.GroupID
		apiKey.Group.ID = task.GroupID
	}
	var subscription *UserSubscription
	if task.SubscriptionID > 0 {
		if sub, subErr := gw.userSubRepo.GetByID(ctx, task.SubscriptionID); subErr == nil {
			subscription = sub
		}
	}

	model := firstNonEmpty(task.BillingModel, task.Model)
	autoModel := firstNonEmpty(task.Model, model)
	resolution := task.RequestedResolution
	duration := task.RequestedDurationSeconds
	tokens := 0
	if task.ObservedUnits != nil {
		if v, ok := task.ObservedUnits["resolution"].(string); ok && strings.TrimSpace(v) != "" {
			resolution = v
		}
		if v, ok := numberFromAny(task.ObservedUnits["duration_seconds"]); ok && v > 0 {
			duration = int(v)
		}
		if v, ok := numberFromAny(task.ObservedUnits["completion_tokens"]); ok && v > 0 {
			tokens = int(v)
		}
	}
	result := &OpenAIForwardResult{
		RequestID:               StableVideoBillingRequestID(task.TaskKey),
		ResponseID:              task.TaskKey,
		Model:                   autoModel,
		BillingModel:            model,
		UpstreamModel:           firstNonEmpty(task.UpstreamModel, ""),
		Duration:                time.Since(task.CreatedAt),
		VideoResolution:         resolution,
		VideoDurationSeconds:    videoTaskBillableSeconds(task, duration),
		VideoDurationMaxSeconds: task.DurationMaxSeconds,
	}
	if task.BillingMode == VideoTaskBillingModeToken {
		result.Usage.OutputTokens = tokens
	} else {
		result.VideoCount = 1
	}
	resolutionSnapshot := map[string]string{"resolution": resolution}
	_ = resolutionSnapshot

	reqSnap := task.RequestSnapshot
	input := &OpenAIRecordUsageInput{
		Result:             result,
		APIKey:             apiKey,
		User:               user,
		Account:            account,
		Subscription:       subscription,
		FixedCost:          cost,
		FixedMultiplier:    snapshotMultiplier(task),
		PricingAt:          task.CreatedAt,
		RequestPayloadHash: snapshotString(reqSnap, "request_payload_hash"),
		InboundEndpoint:    snapshotString(reqSnap, "inbound_endpoint"),
		UpstreamEndpoint:   snapshotString(reqSnap, "upstream_endpoint"),
		UserAgent:          snapshotString(reqSnap, "user_agent"),
		IPAddress:          snapshotString(reqSnap, "ip"),
		SessionID:          snapshotString(reqSnap, "session_id"),
		QuotaPlatform:      snapshotString(reqSnap, "quota_platform"),
	}
	if s.apiKeySvc != nil {
		input.APIKeyService = s.apiKeySvc
	}
	// 结算在后台执行，ctx 里没有原请求的入口来源与 agent_id，从创建时的快照恢复；旧任务没有该字段时保持为空。
	ctx = ingresssource.WithContext(ctx, snapshotString(reqSnap, "ingress_host"), snapshotString(reqSnap, "ingress_node"))
	ctx = WithClientAgentID(ctx, snapshotString(reqSnap, "agent_id"))
	return gw.RecordUsage(ctx, input)
}

func snapshotMultiplier(task *VideoTask) float64 {
	if snap := PriceSnapshotFromMap(task.PriceSnapshot); snap != nil && snap.Multiplier > 0 {
		return snap.Multiplier
	}
	return 1
}

func snapshotString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func (s *VideoTaskSettlementService) releaseHoldAndRecord(ctx context.Context, task *VideoTask, reason string, stats *videoSettlementRoundStats) {
	if task.HoldState == VideoTaskHoldHeld {
		if err := releaseVideoHold(ctx, s.gateway.usageBillingRepo, task); err != nil {
			logger.L().Warn("video_task_settlement.release_failed", zap.Int64("task_id", task.ID), zap.String("reason", reason), zap.Error(err))
			return
		}
		_ = s.repo.UpdateHoldState(ctx, task.ID, VideoTaskHoldReleased)
		task.HoldState = VideoTaskHoldReleased
	}
	if stats != nil {
		stats.releasedByKey[reason]++
		stats.releasedAmt[reason] += task.HoldAmount
	}
	logger.L().Info("video_task_settlement.released",
		zap.Int64("task_id", task.ID),
		zap.String("provider", task.Provider),
		zap.String("task_key", task.TaskKey),
		zap.String("reason", reason),
		zap.Float64("hold_amount", task.HoldAmount))
}

func (s *VideoTaskSettlementService) nextAttempt(task *VideoTask, attempts int) time.Time {
	delay := s.cfg.BackoffMin
	for i := 1; i < attempts && delay < s.cfg.BackoffMax; i++ {
		delay *= 2
	}
	if delay > s.cfg.BackoffMax {
		delay = s.cfg.BackoffMax
	}
	if attempts <= 1 {
		delay = s.cfg.InitialDelay
		if delay < s.cfg.BackoffMin {
			delay = s.cfg.BackoffMin
		}
	}
	return s.now().Add(delay)
}

// abnormalVideoReleaseReasons 是计入告警的「异常释放」原因；上游明确返回的失败 / 取消 / 过期不计入。
var abnormalVideoReleaseReasons = map[string]bool{
	VideoTaskReleaseUpstreamNotFound:   true,
	VideoTaskReleaseOutcomeUnknown:     true,
	VideoTaskReleaseTrackingTimeout:    true,
	VideoTaskReleaseAccountUnavailable: true,
	VideoTaskReleaseCreatingTimeout:    true,
	VideoTaskReleaseUsageMissing:       true,
}

// evaluateAlerts 只在成规模异常时告警：某类异常释放单轮 ≥ AlertMinCount 且占比 ≥ AlertMinRatio，
// 或同一原因连续 AlertConsecutiveRounds 轮出现；同一原因 AlertCooldown 内只发一次。
func (s *VideoTaskSettlementService) evaluateAlerts(stats *videoSettlementRoundStats) {
	if stats == nil {
		return
	}
	s.alertMu.Lock()
	defer s.alertMu.Unlock()
	for reason := range abnormalVideoReleaseReasons {
		count := stats.releasedByKey[reason]
		if count == 0 {
			s.consecutiveByKey[reason] = 0
			continue
		}
		s.consecutiveByKey[reason]++
		ratio := 0.0
		if stats.processed > 0 {
			ratio = float64(count) / float64(stats.processed)
		}
		burst := count >= s.cfg.AlertMinCount && ratio >= s.cfg.AlertMinRatio
		persistent := s.consecutiveByKey[reason] >= s.cfg.AlertConsecutiveRounds
		if !burst && !persistent {
			continue
		}
		if last, ok := s.lastAlertAt[reason]; ok && s.now().Sub(last) < s.cfg.AlertCooldown {
			continue
		}
		s.lastAlertAt[reason] = s.now()
		desc := fmt.Sprintf("视频任务异常释放冻结：原因=%s 本轮=%d 处理=%d 占比=%.0f%% 连续轮次=%d 金额=%.4f",
			reason, count, stats.processed, ratio*100, s.consecutiveByKey[reason], stats.releasedAmt[reason])
		logger.LegacyPrintf("service.video_task_settlement", "ALERT: %s", desc)
		s.sendLarkAlert("视频任务结算异常", desc, float64(count))
	}
}

func (s *VideoTaskSettlementService) sendLarkAlert(title, desc string, value float64) {
	if s.larkService == nil || s.opsService == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg, err := s.opsService.GetLarkNotificationConfig(ctx)
	if err != nil || cfg == nil || !cfg.Enabled || !cfg.Alert.Enabled {
		return
	}
	rule := &OpsAlertRule{Name: title, Severity: "P2"}
	event := &OpsAlertEvent{Title: title, Description: desc, MetricValue: &value, Severity: "P2", FiredAt: s.now()}
	if err := s.larkService.SendAlertCard(ctx, cfg, rule, event); err != nil {
		logger.L().Warn("video_task_settlement.lark_alert_failed", zap.Error(err))
	}
}

func (s *VideoTaskSettlementService) recordHeartbeat(runAt time.Time, stats *videoSettlementRoundStats, runErr error) {
	if s.opsService == nil || s.opsService.opsRepo == nil {
		return
	}
	now := s.now()
	durMs := now.Sub(runAt).Milliseconds()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	in := &OpsUpsertJobHeartbeatInput{JobName: videoTaskSettlementJobName, LastRunAt: &runAt, LastDurationMs: &durMs}
	if runErr != nil {
		msg := truncateString(runErr.Error(), 2048)
		in.LastErrorAt = &now
		in.LastError = &msg
	} else {
		released := 0
		amount := 0.0
		for _, n := range stats.releasedByKey {
			released += n
		}
		for _, v := range stats.releasedAmt {
			amount += v
		}
		result := fmt.Sprintf("processed=%d released=%d released_amount=%.4f by_reason=%v", stats.processed, released, amount, stats.releasedByKey)
		result = truncateString(result, 2048)
		in.LastSuccessAt = &now
		in.LastResult = &result
	}
	_ = s.opsService.opsRepo.UpsertJobHeartbeat(ctx, in)
}

// videoTaskBillableSeconds 按任务的时长上限收敛计费秒数（Grok 15 秒、Seedance 3600 秒等）。
func videoTaskBillableSeconds(task *VideoTask, seconds int) int {
	if seconds <= 0 {
		seconds = task.RequestedDurationSeconds
	}
	if task.DurationMaxSeconds > 0 && seconds > task.DurationMaxSeconds {
		seconds = task.DurationMaxSeconds
	}
	if seconds <= 0 {
		seconds = 1
	}
	return seconds
}
