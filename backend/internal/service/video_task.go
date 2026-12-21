package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

// 异步视频任务服务端结算（#435）。
//
// 三类视频任务（Grok / Muse / Seedance）在创建时写入 video_tasks：归属、绑定账号、
// 冻结的单价快照与请求快照，并按计划单位冻结余额；后台结算 worker 独立查询上游状态，
// 确认成功后按冻结单价计算费用并记账，失败 / 取消 / 到期无法判定时释放冻结。
// 客户端查询与下载只做代理，不参与结算。

const (
	VideoTaskProviderGrok      = "grok"
	VideoTaskProviderMuseVideo = "muse_video"
	VideoTaskProviderSeedance  = "seedance"

	VideoTaskStatusCreating     = "creating"
	VideoTaskStatusPending      = "pending"
	VideoTaskStatusSettling     = "settling"
	VideoTaskStatusSettled      = "settled"
	VideoTaskStatusFailed       = "failed"
	VideoTaskStatusCancelled    = "cancelled"
	VideoTaskStatusExpired      = "expired"
	VideoTaskStatusCreateFailed = "create_failed"

	VideoTaskHoldNone     = "none"
	VideoTaskHoldHeld     = "held"
	VideoTaskHoldCaptured = "captured"
	VideoTaskHoldReleased = "released"

	VideoTaskBillingModePerSecond = "per_second"
	VideoTaskBillingModeToken     = "token"

	VideoTaskReleaseUpstreamNotFound   = "upstream_not_found"
	VideoTaskReleaseUsageMissing       = "usage_missing"
	VideoTaskReleaseTrackingTimeout    = "tracking_timeout"
	VideoTaskReleaseAccountUnavailable = "account_unavailable"
	VideoTaskReleaseCreatingTimeout    = "creating_timeout"
	VideoTaskReleaseOutcomeUnknown     = "outcome_unknown"
)

// VideoTask 是 video_tasks 表的一行。
type VideoTask struct {
	ID                       int64
	Provider                 string
	TaskKey                  string
	UpstreamTaskID           string
	LocalID                  string
	UserID                   int64
	APIKeyID                 int64
	GroupID                  int64
	AccountID                int64
	SubscriptionID           int64
	Status                   string
	UpstreamStatus           string
	Model                    string
	BillingModel             string
	UpstreamModel            string
	OriginalModel            string
	BillingMode              string
	RequestedResolution      string
	RequestedDurationSeconds int
	DurationMaxSeconds       int
	PriceSnapshot            map[string]any
	RequestSnapshot          map[string]any
	HoldAmount               float64
	HoldState                string
	ObservedUnits            map[string]any
	SettledCost              map[string]any
	Attempts                 int
	NextAttemptAt            time.Time
	LastError                string
	ReleaseReason            string
	CreatedAt                time.Time
	UpstreamCreatedAt        *time.Time
	TerminalAt               *time.Time
	SettledAt                *time.Time
}

// IsTerminal 报告任务是否已到终态。
func (t *VideoTask) IsTerminal() bool {
	if t == nil {
		return true
	}
	switch t.Status {
	case VideoTaskStatusSettled, VideoTaskStatusFailed, VideoTaskStatusCancelled,
		VideoTaskStatusExpired, VideoTaskStatusCreateFailed:
		return true
	}
	return false
}

// VideoTaskObservation 是一次上游状态观测对任务行的推进。
type VideoTaskObservation struct {
	Status         string
	UpstreamStatus string
	ObservedUnits  map[string]any
	ReleaseReason  string
	LastError      string
	Attempts       int
	NextAttemptAt  time.Time
}

// VideoTaskRepository 是 video_tasks 的持久化接口，由 repository 实现。
type VideoTaskRepository interface {
	Create(ctx context.Context, task *VideoTask) error
	GetByProviderTaskKey(ctx context.Context, provider, taskKey string) (*VideoTask, error)
	GetByID(ctx context.Context, id int64) (*VideoTask, error)
	GetByLocalID(ctx context.Context, localID string) (*VideoTask, error)
	ClaimDueTasks(ctx context.Context, limit int, lease time.Duration) ([]*VideoTask, error)
	UpdateAfterCreate(ctx context.Context, id int64, taskKey, upstreamTaskID string, nextAttempt time.Time) error
	MarkCreatingFailed(ctx context.Context, id int64, status, reason, lastError string) error
	RecordObservation(ctx context.Context, id int64, obs *VideoTaskObservation) error
	SaveSettledCost(ctx context.Context, id int64, cost map[string]any) error
	MarkSettled(ctx context.Context, id int64) error
	UpdateHoldState(ctx context.Context, id int64, state string) error
	Reschedule(ctx context.Context, id int64, attempts int, nextAttempt time.Time, lastError string) error
	MarkStatus(ctx context.Context, id int64, status string) error
	TouchNextAttempt(ctx context.Context, id int64) error
	SetCreatedAccount(ctx context.Context, id, accountID int64, upstreamModel string) error
	ListPendingHoldReleases(ctx context.Context, limit int) ([]*VideoTask, error)
}

// VideoTaskPriceSnapshot 是创建时冻结的计价参数（存入 price_snapshot）。
// 按秒 / 按次逐分辨率档位记录：PerSecond 档位按「秒数 × 单价」，PerRequest 档位按「1 次 × 单价」
// （渠道 per_request / image 定价保持按请求次数口径，与 calculateOpenAIVideoCost 一致）。
type VideoTaskPriceSnapshot struct {
	BillingMode string             `json:"billing_mode"`
	PerSecond   map[string]float64 `json:"per_second,omitempty"`
	PerRequest  map[string]float64 `json:"per_request,omitempty"`
	OutputToken float64            `json:"output_token,omitempty"`
	Multiplier  float64            `json:"multiplier"`
	PriceSource string             `json:"price_source,omitempty"`
}

var (
	ErrVideoTaskPricingMissing   = errors.New("video pricing is not configured for this model")
	ErrVideoTaskInsufficientHold = errors.New("insufficient balance for video task hold")
)

// videoBillingResolutions 为按秒计费的三个分辨率档位。
var videoBillingResolutions = []string{
	VideoBillingResolution480P,
	VideoBillingResolution720P,
	VideoBillingResolution1080P,
}

// HasTier 报告快照是否为该分辨率档位冻结了价格。
func (p *VideoTaskPriceSnapshot) HasTier(resolution string) bool {
	if p == nil {
		return false
	}
	if p.BillingMode == VideoTaskBillingModeToken {
		return p.OutputToken > 0
	}
	_, a := p.PerSecond[resolution]
	_, b := p.PerRequest[resolution]
	return a || b
}

// ResolveVideoPriceSnapshot 解析并冻结该模型在分组下的视频计价参数，逐档位沿用
// calculateOpenAIVideoCost 的优先级：分组 video 模式定价 → 分组 video_model_prices / 通用视频价 →
// 渠道 video / per_request / image 定价 → Grok 内置默认价。其余模型不使用兜底价：
// 没有任何档位可计价时返回 ErrVideoTaskPricingMissing，由调用方在创建前拒绝。
func (s *OpenAIGatewayService) ResolveVideoPriceSnapshot(ctx context.Context, apiKey *APIKey, userID int64, model, billingMode string) (*VideoTaskPriceSnapshot, error) {
	if apiKey == nil || apiKey.Group == nil {
		return nil, ErrVideoTaskPricingMissing
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return nil, ErrVideoTaskPricingMissing
	}
	rawBase := 1.0
	if s.cfg != nil {
		rawBase = s.cfg.Default.RateMultiplier
	}
	if apiKey.GroupID != nil {
		rawBase = s.ResolveUserGroupRateMultiplier(ctx, userID, *apiKey.GroupID, apiKey.Group.RateMultiplier)
	}
	_, textMultiplier, _, videoMultiplier := resolveOpenAIUsageMultipliers(apiKey, rawBase, model, time.Now())

	resolved := s.resolveOpenAIChannelPricing(ctx, model, apiKey)

	if billingMode == VideoTaskBillingModeToken {
		var pricing *ModelPricing
		if resolved != nil && resolved.Mode == BillingModeToken {
			if s.resolver != nil {
				pricing = s.resolver.GetIntervalPricing(resolved, 1)
			} else {
				pricing = resolved.BasePricing
			}
		}
		if pricing == nil || pricing.OutputPricePerToken <= 0 {
			return nil, ErrVideoTaskPricingMissing
		}
		return &VideoTaskPriceSnapshot{
			BillingMode: VideoTaskBillingModeToken,
			OutputToken: pricing.OutputPricePerToken,
			Multiplier:  textMultiplier,
			PriceSource: resolved.Source,
		}, nil
	}

	snap := &VideoTaskPriceSnapshot{
		BillingMode: VideoTaskBillingModePerSecond,
		PerSecond:   map[string]float64{},
		PerRequest:  map[string]float64{},
		Multiplier:  videoMultiplier,
	}
	tierPrice := func(r *ResolvedPricing, tier string) float64 {
		price := 0.0
		if s.resolver != nil {
			price = s.resolver.GetRequestTierPrice(r, tier)
			if price == 0 {
				price = s.resolver.GetRequestTierPriceByContext(r, 0)
			}
		}
		if price == 0 {
			price = r.DefaultPerRequestPrice
		}
		return price
	}
	refreshed := s.apiKeyWithFreshGroupMediaPricing(ctx, apiKey)
	if refreshed == nil || refreshed.Group == nil {
		refreshed = apiKey
	}
	for _, tier := range videoBillingResolutions {
		switch {
		case resolved != nil && resolved.Source == PricingSourceGroup && resolved.Mode == BillingModeVideo:
			if price := tierPrice(resolved, tier); price > 0 {
				snap.PerSecond[tier] = price
				snap.PriceSource = "group_pricing"
			}
		case apiKeyHasConfiguredVideoPrice(apiKey, model, tier) || apiKeyHasConfiguredVideoPrice(refreshed, model, tier):
			// 与 getVideoUnitPrice 同序：逐模型价优先，其次分组通用视频价。
			price := refreshed.Group.GetVideoPriceForModel(model, tier)
			if price == nil {
				price = apiKey.Group.GetVideoPriceForModel(model, tier)
			}
			if price != nil && *price > 0 {
				snap.PerSecond[tier] = *price
				snap.PriceSource = "group_video_price"
			}
		case resolved != nil && resolved.Source == PricingSourceChannel &&
			(resolved.Mode == BillingModeVideo || resolved.Mode == BillingModePerRequest || resolved.Mode == BillingModeImage):
			if price := tierPrice(resolved, tier); price > 0 {
				if resolved.Mode == BillingModeVideo {
					snap.PerSecond[tier] = price
				} else {
					snap.PerRequest[tier] = price
				}
				snap.PriceSource = "channel"
			}
		default:
			if price, ok := getDefaultGrokImagineVideoPrice(model, tier); ok && price > 0 {
				snap.PerSecond[tier] = price
				snap.PriceSource = "default"
			}
		}
	}
	if len(snap.PerSecond) == 0 && len(snap.PerRequest) == 0 {
		return nil, ErrVideoTaskPricingMissing
	}
	return snap, nil
}

// PriceSnapshotFromMap 从任务行还原冻结的单价快照。
func PriceSnapshotFromMap(m map[string]any) *VideoTaskPriceSnapshot {
	if len(m) == 0 {
		return nil
	}
	snap := &VideoTaskPriceSnapshot{BillingMode: VideoTaskBillingModePerSecond}
	if v, ok := m["billing_mode"].(string); ok {
		snap.BillingMode = v
	}
	if v, ok := numberFromAny(m["multiplier"]); ok {
		snap.Multiplier = v
	}
	if v, ok := numberFromAny(m["output_token"]); ok {
		snap.OutputToken = v
	}
	if v, ok := m["price_source"].(string); ok {
		snap.PriceSource = v
	}
	snap.PerSecond = tierMapFromAny(m["per_second"])
	snap.PerRequest = tierMapFromAny(m["per_request"])
	return snap
}

func tierMapFromAny(v any) map[string]float64 {
	raw, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := map[string]float64{}
	for k, vv := range raw {
		if f, ok := numberFromAny(vv); ok {
			out[k] = f
		}
	}
	return out
}

// Map 序列化为可写入 JSONB 的 map。
func (p *VideoTaskPriceSnapshot) Map() map[string]any {
	if p == nil {
		return nil
	}
	out := map[string]any{
		"billing_mode": p.BillingMode,
		"multiplier":   p.Multiplier,
	}
	toAny := func(m map[string]float64) map[string]any {
		r := map[string]any{}
		for k, v := range m {
			r[k] = v
		}
		return r
	}
	if len(p.PerSecond) > 0 {
		out["per_second"] = toAny(p.PerSecond)
	}
	if len(p.PerRequest) > 0 {
		out["per_request"] = toAny(p.PerRequest)
	}
	if p.OutputToken > 0 {
		out["output_token"] = p.OutputToken
	}
	if p.PriceSource != "" {
		out["price_source"] = p.PriceSource
	}
	return out
}

func numberFromAny(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	}
	return 0, false
}

// EstimateVideoHoldAmount 计算创建时需要冻结的金额（与结算同一套冻结单价）。
// 按秒：计划时长 × 请求分辨率单价 × 倍率；按次：档位单价 × 倍率；
// 按 token：Ark 公式估算 tokens 上界 × 输出 token 单价 × 倍率。
func EstimateVideoHoldAmount(snap *VideoTaskPriceSnapshot, resolution string, durationSeconds int, tokenEstimate int) float64 {
	if snap == nil {
		return 0
	}
	cost := ComputeVideoTaskCost(snap, snap.BillingMode, resolution, durationSeconds, tokenEstimate)
	if cost == nil {
		return 0
	}
	return roundMoney(cost.ActualCost)
}

func roundMoney(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return math.Round(v*1e10) / 1e10
}

// EstimateSeedanceTokenUpperBound 按 Ark 公式估算 tokens 上界：宽 × 高 × 帧率 × 秒数 / 1024。
func EstimateSeedanceTokenUpperBound(resolution string, durationSeconds int) int {
	w, h := 1280, 720
	switch NormalizeVideoBillingResolutionOrDefault(resolution) {
	case VideoBillingResolution480P:
		w, h = 854, 480
	case VideoBillingResolution720P:
		w, h = 1280, 720
	case VideoBillingResolution1080P:
		w, h = 1920, 1080
	}
	if durationSeconds <= 0 {
		durationSeconds = SeedanceDefaultDurationSeconds
	}
	fps := 24
	tokens := w * h * fps * durationSeconds / 1024
	// 兜底系数 1.5，向上取整到百位。
	return (tokens * 3 / 2 / 100) * 100
}

// VideoHoldCommand 构造视频任务的余额冻结命令（复用批量生图的 frozen_balance 机制）。
func VideoHoldCommand(task *VideoTask, requestID string, holdAmount, actualAmount float64) *BatchImageBalanceHoldCommand {
	return &BatchImageBalanceHoldCommand{
		RequestID:          requestID,
		APIKeyID:           task.APIKeyID,
		UserID:             task.UserID,
		BatchID:            "video:" + task.LocalID,
		HoldAmount:         holdAmount,
		ActualAmount:       actualAmount,
		RequestPayloadHash: strings.TrimSpace(task.LocalID),
		HoldRequestID:      VideoHoldRequestID(task.LocalID),
	}
}

func VideoHoldRequestID(localID string) string {
	return "video_hold:" + strings.TrimSpace(localID)
}

func VideoReleaseRequestID(localID string) string {
	return "video_release:" + strings.TrimSpace(localID)
}

// CostFromSettledMap 从任务行还原已固化的费用。
func CostFromSettledMap(m map[string]any) *CostBreakdown {
	if len(m) == 0 {
		return nil
	}
	out := &CostBreakdown{}
	if v, ok := numberFromAny(m["total_cost"]); ok {
		out.TotalCost = v
	}
	if v, ok := numberFromAny(m["actual_cost"]); ok {
		out.ActualCost = v
	}
	if v, ok := m["billing_mode"].(string); ok {
		out.BillingMode = v
	}
	return out
}

func costToSettledMap(c *CostBreakdown) map[string]any {
	if c == nil {
		return nil
	}
	return map[string]any{
		"total_cost":   c.TotalCost,
		"actual_cost":  c.ActualCost,
		"billing_mode": c.BillingMode,
		"input_cost":   c.InputCost,
		"output_cost":  c.OutputCost,
	}
}

// ComputeVideoTaskCost 按冻结单价与计费单位计算费用（纯函数）。
// 实际分辨率档位没有冻结价时取已冻结档位中的最高价，避免按更低档少收。
func ComputeVideoTaskCost(snap *VideoTaskPriceSnapshot, billingMode string, resolution string, durationSeconds int, tokens int) *CostBreakdown {
	if snap == nil {
		return nil
	}
	if billingMode == VideoTaskBillingModeToken || snap.BillingMode == VideoTaskBillingModeToken {
		if tokens < 0 {
			tokens = 0
		}
		total := float64(tokens) * snap.OutputToken
		actual := total * snap.Multiplier
		return &CostBreakdown{OutputCost: total, TotalCost: total, ActualCost: actual, BillingMode: string(BillingModeToken)}
	}
	tier := NormalizeVideoBillingResolutionOrDefault(resolution)
	if price, ok := snap.PerRequest[tier]; ok {
		return &CostBreakdown{TotalCost: price, ActualCost: price * snap.Multiplier, BillingMode: string(BillingModeVideo)}
	}
	price, ok := snap.PerSecond[tier]
	if !ok {
		for _, t := range videoBillingResolutions {
			if p, ok2 := snap.PerSecond[t]; ok2 && p > price {
				price = p
			}
			if p, ok2 := snap.PerRequest[t]; ok2 && len(snap.PerSecond) == 0 {
				return &CostBreakdown{TotalCost: p, ActualCost: p * snap.Multiplier, BillingMode: string(BillingModeVideo)}
			}
		}
	}
	if durationSeconds <= 0 {
		durationSeconds = 1
	}
	total := price * float64(durationSeconds)
	return &CostBreakdown{TotalCost: total, ActualCost: total * snap.Multiplier, BillingMode: string(BillingModeVideo)}
}

// releaseVideoHold 释放冻结（幂等，失败只记日志，由 worker 后续重放）。
func releaseVideoHold(ctx context.Context, repo UsageBillingRepository, task *VideoTask) error {
	if repo == nil || task == nil || task.HoldAmount <= 0 || task.HoldState != VideoTaskHoldHeld {
		return nil
	}
	cmd := VideoHoldCommand(task, VideoReleaseRequestID(task.LocalID), task.HoldAmount, 0)
	if _, err := repo.ReleaseBatchImageBalance(ctx, cmd); err != nil {
		if errors.Is(err, ErrUsageBillingRequestConflict) {
			return nil
		}
		logger.L().Warn("video_task.release_hold_failed",
			zap.Int64("task_id", task.ID),
			zap.String("task_key", task.TaskKey),
			zap.Error(err))
		return err
	}
	return nil
}

// reserveVideoHold 创建前冻结余额（仅余额计费用户）；余额不足返回 ErrVideoTaskInsufficientHold。
func reserveVideoHold(ctx context.Context, repo UsageBillingRepository, task *VideoTask, amount float64) error {
	if repo == nil || task == nil || amount <= 0 {
		return nil
	}
	cmd := VideoHoldCommand(task, VideoHoldRequestID(task.LocalID), amount, 0)
	if _, err := repo.ReserveBatchImageBalance(ctx, cmd); err != nil {
		if errors.Is(err, ErrBatchImageInsufficientBalance) {
			return ErrVideoTaskInsufficientHold
		}
		return fmt.Errorf("reserve video hold: %w", err)
	}
	return nil
}

// 结算 worker 默认参数（可由 config.VideoSettlement 覆盖）。
const (
	DefaultVideoTaskMaxTracking        = 24 * time.Hour
	DefaultVideoTaskCreatingTimeout    = 2 * time.Minute
	DefaultVideoTaskSettlementInterval = 15 * time.Second
	DefaultVideoTaskSettlementBatch    = 50
	DefaultVideoTaskSettlementLease    = 2 * time.Minute
	DefaultVideoTaskBackoffMin         = 10 * time.Second
	DefaultVideoTaskBackoffMax         = 2 * time.Minute
	DefaultVideoTaskInitialDelay       = 5 * time.Second
	DefaultVideoTaskAlertMinCount      = 10
	DefaultVideoTaskAlertMinRatio      = 0.1
	DefaultVideoTaskAlertConsecutive   = 3
	DefaultVideoTaskAlertCooldown      = 30 * time.Minute
)
