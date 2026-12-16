package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/dgraph-io/ristretto"
)

// v17: 双方再次撞号——本仓库 v16(group web search per-call pricing)与上游 v16
// (group reasoning effort ceiling + mappings)字段集不同,合并后快照与任一方 v16
// 均不兼容,升 17 强制失效。
// v18 补齐余额通知收件人判定依赖的 signup_source,避免邮箱注册用户被还原为空来源。
// v19: 又一次撞号——本仓库 v18(signup_source)与上游 v17(group Live gate)字段集不同,
// 合并后快照同时含 signup_source 与 allow_live,与任一方旧版本均不兼容,升 19 强制失效。
// v20: 再次撞号——上游 v18(group profit control fields)与本仓库 v19 字段集不同,
// 合并后快照同时含 profit control 字段与本仓库扩展字段,与任一方旧版本均不兼容,升 20 强制失效。
// v21: 又一次撞号——上游 v19(group search/audio/video_model_prices 计费字段)与本仓库 v20
// 字段集不同,合并后快照同时含上游计费字段与本仓库 codex_cli_only 等扩展字段,
// 与任一方旧版本均不兼容,升 21 强制失效。
// v22: 再次撞号——上游 v20(group long-context and model pricing fields)与本仓库 v21
// 字段集不同,合并后快照同时含上游长上下文/模型定价字段与本仓库扩展字段,
// 与任一方旧版本均不兼容,升 22 强制失效。
// v23: 再次撞号——上游 v22(group free_openai_fast 免费 Fast 开关)与本仓库 v22 字段集不同,
// 合并后快照同时含上游 free_openai_fast 与本仓库扩展字段,与任一方旧版本均不兼容,升 23 强制失效。
// v24: 再次撞号——上游 v23(group codex_models_manifest_config)与本仓库 v23 字段集不同,
// 合并后快照同时含上游 manifest 配置与本仓库扩展字段,与任一方旧版本均不兼容,升 24 强制失效。
// v25: 再次撞号——上游 v24(group model_allowlist,由 models_list_config 改名并改为强制语义)与本仓库 v24
// 字段集不同,合并后快照同时含上游 model_allowlist 与本仓库扩展字段,与任一方旧版本均不兼容,升 25 强制失效。
// v26: 再次撞号——上游 v25(group image_count_billing 按张计费开关)与本仓库 v25 字段集不同,
// 合并后快照同时含上游 image_count_billing 与本仓库扩展字段,与任一方旧版本均不兼容,升 26 强制失效。
// 注:本仓库与上游各自独立演进该版本号,每次 sync 合并若双方都动过快照结构,需继续递增。
// v27: 上游 v27(group require_privacy_set，OpenAI 调度从 ctx 读取)。
// v28: 再次撞号——上游 v27(group require_privacy_set + user UserGroupRPMOverrideGroupID)与本仓库 v26
// 字段集不同,合并后快照同时含上游新字段与本仓库扩展字段,与任一方旧版本均不兼容,升 28 强制失效。
// v29: 再次撞号——上游 v28(group force_openai_ultrafast)与本仓库 v28 字段集不同,
// 合并后快照同时含上游 force_openai_ultrafast 与本仓库扩展字段,与任一方旧版本均不兼容,升 29 强制失效。
// v30: 新增 group.model_rate_rules 分组按模型倍率规则。
// v31: 新增 group.allow_video_generation，视频任务创建门禁与生图开关拆分。
// v32: 新增 api_key.model_allowlist（Key 级模型白名单）。
// v33: group image_price_1k/2k/4k 改为 image_quality_prices「尺寸档位 × 质量」单价矩阵。
const apiKeyAuthSnapshotVersion = 33

type apiKeyAuthCacheConfig struct {
	l1Size        int
	l1TTL         time.Duration
	l2TTL         time.Duration
	negativeTTL   time.Duration
	jitterPercent int
	singleflight  bool
}

func newAPIKeyAuthCacheConfig(cfg *config.Config) apiKeyAuthCacheConfig {
	if cfg == nil {
		return apiKeyAuthCacheConfig{}
	}
	auth := cfg.APIKeyAuth
	return apiKeyAuthCacheConfig{
		l1Size:        auth.L1Size,
		l1TTL:         time.Duration(auth.L1TTLSeconds) * time.Second,
		l2TTL:         time.Duration(auth.L2TTLSeconds) * time.Second,
		negativeTTL:   time.Duration(auth.NegativeTTLSeconds) * time.Second,
		jitterPercent: auth.JitterPercent,
		singleflight:  auth.Singleflight,
	}
}

func (c apiKeyAuthCacheConfig) l1Enabled() bool {
	return c.l1Size > 0 && c.l1TTL > 0
}

func (c apiKeyAuthCacheConfig) l2Enabled() bool {
	return c.l2TTL > 0
}

func (c apiKeyAuthCacheConfig) negativeEnabled() bool {
	return c.negativeTTL > 0
}

// jitterTTL 为缓存 TTL 添加抖动，避免多个请求在同一时刻同时过期触发集中回源。
// 这里直接使用 rand/v2 的顶层函数：并发安全，无需全局互斥锁。
func (c apiKeyAuthCacheConfig) jitterTTL(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		return ttl
	}
	if c.jitterPercent <= 0 {
		return ttl
	}
	percent := c.jitterPercent
	if percent > 100 {
		percent = 100
	}
	delta := float64(percent) / 100
	randVal := rand.Float64()
	factor := 1 - delta + randVal*(2*delta)
	if factor <= 0 {
		return ttl
	}
	return time.Duration(float64(ttl) * factor)
}

func (s *APIKeyService) initAuthCache(cfg *config.Config) {
	s.authCfg = newAPIKeyAuthCacheConfig(cfg)
	if s.authCfg.negativeEnabled() {
		negativeSize := defaultNegativeAuthCacheSize
		if s.authCfg.l1Size > 0 && s.authCfg.l1Size < negativeSize {
			negativeSize = s.authCfg.l1Size
		}
		cache, err := ristretto.NewCache(&ristretto.Config{
			NumCounters: int64(negativeSize) * 10,
			MaxCost:     int64(negativeSize),
			BufferItems: 64,
		})
		if err == nil {
			s.authNegativeCacheL1 = cache
		}
	}
	if s.authCfg.l1Enabled() {
		cache, err := ristretto.NewCache(&ristretto.Config{
			NumCounters: int64(s.authCfg.l1Size) * 10,
			MaxCost:     int64(s.authCfg.l1Size),
			BufferItems: 64,
		})
		if err == nil {
			s.authCacheL1 = cache
		}
	}
}

// StartAuthCacheInvalidationSubscriber starts the Pub/Sub subscriber for L1 cache invalidation.
// This should be called after the service is fully initialized.
func (s *APIKeyService) StartAuthCacheInvalidationSubscriber(ctx context.Context) {
	if s.cache == nil || (s.authCacheL1 == nil && s.authNegativeCacheL1 == nil) {
		return
	}
	s.authInvalidationStart.Do(func() {
		subscriberCtx, cancel := context.WithCancel(ctx)
		subscriberCtx = withAuthCacheSubscriptionReady(subscriberCtx, func() {
			s.authInvalidationConnected.Store(true)
		})
		s.authInvalidationCancel = cancel
		s.authInvalidationWG.Add(1)
		go func() {
			defer s.authInvalidationWG.Done()
			backoff := time.Second
			for {
				err := s.cache.SubscribeAuthCacheInvalidation(subscriberCtx, func(cacheKey string) {
					s.invalidateLocalAuthCache(cacheKey)
				})
				wasConnected := s.authInvalidationConnected.Swap(false)
				if subscriberCtx.Err() != nil {
					return
				}
				if wasConnected {
					backoff = time.Second
				}
				s.authInvalidationFailures.Add(1)
				if err == nil {
					err = errors.New("auth cache invalidation subscription closed")
				}
				slog.Warn("failed to start auth cache invalidation subscriber; retrying", "error", err, "retry_in", backoff)
				timer := time.NewTimer(backoff)
				select {
				case <-subscriberCtx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				if backoff < 30*time.Second {
					backoff *= 2
					if backoff > 30*time.Second {
						backoff = 30 * time.Second
					}
				}
			}
		}()
	})
}

// 用固定数量的分片跟踪回填，避免为每个无效凭据分配状态。失效与本机写入互斥。
type authFillGuard struct {
	mu         sync.Mutex
	generation atomic.Uint64
}

func (s *APIKeyService) authFill(cacheKey string) *authFillGuard {
	var bucket byte
	if len(cacheKey) >= 2 {
		bucket = cacheKey[0]*31 + cacheKey[1]
	}
	return &s.authFills[bucket]
}

// Redis 在同一个脚本中比较失效版本并写入，防止其他实例的旧查询回填。
type versionedAuthCache interface {
	AuthCacheGeneration(context.Context, string) (int64, error)
	SetAuthCacheIfCurrent(context.Context, string, *APIKeyAuthCacheEntry, time.Duration, int64) (bool, error)
}

func (s *APIKeyService) invalidateLocalAuthCache(cacheKey string) {
	if s == nil {
		return
	}
	guard := s.authFill(cacheKey)
	guard.mu.Lock()
	defer guard.mu.Unlock()
	guard.generation.Add(1)
	s.authGroup.Forget(cacheKey)
	if s.authCacheL1 != nil {
		s.authCacheL1.Del(cacheKey)
		// Ristretto 异步处理已入队的写入和删除，返回前等删除生效。
		s.authCacheL1.Wait()
	}
	if s.authNegativeCacheL1 != nil {
		s.authNegativeCacheL1.Del(cacheKey)
	}
}

type AuthCacheInvalidationSubscriberHealth struct {
	Connected bool   `json:"connected"`
	Failures  uint64 `json:"failures"`
}

func (s *APIKeyService) AuthCacheInvalidationSubscriberHealth() AuthCacheInvalidationSubscriberHealth {
	if s == nil {
		return AuthCacheInvalidationSubscriberHealth{}
	}
	return AuthCacheInvalidationSubscriberHealth{
		Connected: s.authInvalidationConnected.Load(),
		Failures:  s.authInvalidationFailures.Load(),
	}
}

func (s *APIKeyService) StopAuthCacheInvalidationSubscriber() {
	if s == nil {
		return
	}
	s.authInvalidationStop.Do(func() {
		if s.authInvalidationCancel != nil {
			s.authInvalidationCancel()
		}
		s.authInvalidationWG.Wait()
	})
}

func (s *APIKeyService) authCacheKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (s *APIKeyService) getAuthCacheEntry(ctx context.Context, cacheKey string) (*APIKeyAuthCacheEntry, bool) {
	if s.authCacheL1 != nil {
		if val, ok := s.authCacheL1.Get(cacheKey); ok {
			if entry, ok := val.(*APIKeyAuthCacheEntry); ok {
				return entry, true
			}
		}
	}
	if s.authNegativeCacheL1 != nil {
		if val, ok := s.authNegativeCacheL1.Get(cacheKey); ok {
			if entry, ok := val.(*APIKeyAuthCacheEntry); ok && entry.NotFound {
				return entry, true
			}
		}
	}
	if s.cache == nil || !s.authCfg.l2Enabled() {
		return nil, false
	}
	guard := s.authFill(cacheKey)
	generation := guard.generation.Load()
	entry, err := s.cache.GetAuthCache(ctx, cacheKey)
	if err != nil {
		return nil, false
	}
	guard.mu.Lock()
	defer guard.mu.Unlock()
	if generation != guard.generation.Load() {
		return nil, false
	}
	s.setAuthCacheL1(cacheKey, entry)
	return entry, true
}

func (s *APIKeyService) setAuthCacheL1(cacheKey string, entry *APIKeyAuthCacheEntry) {
	if entry == nil {
		return
	}
	if entry.NotFound {
		if s.authNegativeCacheL1 != nil && s.authCfg.negativeTTL > 0 {
			_ = s.authNegativeCacheL1.SetWithTTL(cacheKey, entry, 1, s.authCfg.jitterTTL(s.authCfg.negativeTTL))
		}
		return
	}
	if s.authCacheL1 == nil {
		return
	}
	ttl := s.authCfg.l1TTL
	ttl = s.authCfg.jitterTTL(ttl)
	_ = s.authCacheL1.SetWithTTL(cacheKey, entry, 1, ttl)
}

func (s *APIKeyService) deleteAuthCache(ctx context.Context, cacheKey string) {
	if s.cache != nil {
		if _, versioned := s.cache.(versionedAuthCache); !versioned {
			// 兼容仅实现基本接口的缓存，删除与回填使用同一把锁。
			guard := s.authFill(cacheKey)
			guard.mu.Lock()
			guard.generation.Add(1)
			_ = s.cache.DeleteAuthCache(ctx, cacheKey)
			guard.mu.Unlock()
		} else {
			_ = s.cache.DeleteAuthCache(ctx, cacheKey)
		}
	}
	s.invalidateLocalAuthCache(cacheKey)
	if s.cache != nil {
		_ = s.cache.PublishAuthCacheInvalidation(ctx, cacheKey)
	}
}

func (s *APIKeyService) loadAuthCacheEntry(ctx context.Context, key, cacheKey string) (*APIKeyAuthCacheEntry, error) {
	guard := s.authFill(cacheKey)
	generation := guard.generation.Load()
	shared, versioned := s.cache.(versionedAuthCache)
	useL2 := s.cache != nil && s.authCfg.l2Enabled()
	var revision int64
	var revisionErr error
	if useL2 && versioned {
		revision, revisionErr = shared.AuthCacheGeneration(ctx, cacheKey)
	}
	apiKey, err := s.lookupAPIKeyForAuth(ctx, key)
	if errors.Is(err, ErrAPIKeyNotFound) {
		entry := &APIKeyAuthCacheEntry{NotFound: true}
		guard.mu.Lock()
		defer guard.mu.Unlock()
		if generation != guard.generation.Load() {
			return nil, nil
		}
		// 无效凭据的负缓存只保存在本机。
		if s.authCfg.negativeEnabled() {
			s.setAuthCacheL1(cacheKey, entry)
		}
		return entry, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get api key: %w", err)
	}
	apiKey.Key = key
	snapshot := s.snapshotFromAPIKey(ctx, apiKey)
	if snapshot == nil {
		return nil, fmt.Errorf("get api key: %w", ErrAPIKeyNotFound)
	}
	entry := &APIKeyAuthCacheEntry{Snapshot: snapshot}
	ttl := s.authCfg.jitterTTL(s.authCfg.l2TTL)
	if useL2 && versioned && revisionErr == nil {
		var current bool
		current, revisionErr = shared.SetAuthCacheIfCurrent(ctx, cacheKey, entry, ttl, revision)
		if revisionErr == nil && !current {
			return nil, nil
		}
	}
	guard.mu.Lock()
	defer guard.mu.Unlock()
	// 返回空快照使 GetByKey 重新查库，包括共用 singleflight 的等待方。
	if generation != guard.generation.Load() {
		return nil, nil
	}
	if revisionErr != nil {
		return entry, nil
	}
	if useL2 && !versioned {
		_ = s.cache.SetAuthCache(ctx, cacheKey, entry, ttl)
	}
	s.setAuthCacheL1(cacheKey, entry)
	return entry, nil
}

func (s *APIKeyService) lookupAPIKeyForAuth(ctx context.Context, key string) (*APIKey, error) {
	if s == nil || s.apiKeyRepo == nil {
		return nil, ErrAPIKeyNotFound
	}
	if s.authLookupSlots == nil {
		return s.apiKeyRepo.GetByKeyForAuth(ctx, key)
	}
	s.authLookupTotal.Add(1)
	select {
	case s.authLookupSlots <- struct{}{}:
		s.authLookupInFlight.Add(1)
		defer func() {
			s.authLookupInFlight.Add(-1)
			<-s.authLookupSlots
		}()
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
		s.authLookupRejected.Add(1)
		return nil, ErrAPIKeyAuthOverloaded
	}
	return s.apiKeyRepo.GetByKeyForAuth(ctx, key)
}

func (s *APIKeyService) applyAuthCacheEntry(key string, entry *APIKeyAuthCacheEntry) (*APIKey, bool, error) {
	if entry == nil {
		return nil, false, nil
	}
	if entry.NotFound {
		return nil, true, ErrAPIKeyNotFound
	}
	if entry.Snapshot == nil {
		return nil, false, nil
	}
	if entry.Snapshot.Version != apiKeyAuthSnapshotVersion {
		return nil, false, nil
	}
	return s.snapshotToAPIKey(key, entry.Snapshot), true, nil
}

func (s *APIKeyService) snapshotFromAPIKey(ctx context.Context, apiKey *APIKey) *APIKeyAuthSnapshot {
	if apiKey == nil || apiKey.User == nil {
		return nil
	}
	snapshot := &APIKeyAuthSnapshot{
		Version:        apiKeyAuthSnapshotVersion,
		APIKeyID:       apiKey.ID,
		UserID:         apiKey.UserID,
		GroupID:        apiKey.GroupID,
		Name:           apiKey.Name,
		Status:         apiKey.Status,
		IPWhitelist:    apiKey.IPWhitelist,
		IPBlacklist:    apiKey.IPBlacklist,
		ModelAllowlist: apiKey.ModelAllowlist,
		Quota:          apiKey.Quota,
		QuotaUsed:      apiKey.QuotaUsed,
		ExpiresAt:      apiKey.ExpiresAt,
		RateLimit5h:    apiKey.RateLimit5h,
		RateLimit1d:    apiKey.RateLimit1d,
		RateLimit7d:    apiKey.RateLimit7d,
		Usage1d:        apiKey.Usage1d,
		Window1dStart:  apiKey.Window1dStart,
		Usage7d:        apiKey.Usage7d,
		Window7dStart:  apiKey.Window7dStart,
		User: APIKeyAuthUserSnapshot{
			ID:                         apiKey.User.ID,
			Status:                     apiKey.User.Status,
			Role:                       apiKey.User.Role,
			Balance:                    apiKey.User.Balance,
			Concurrency:                apiKey.User.Concurrency,
			AllowedGroups:              apiKey.User.AllowedGroups,
			Email:                      apiKey.User.Email,
			Username:                   apiKey.User.Username,
			SignupSource:               apiKey.User.SignupSource,
			BalanceNotifyEnabled:       apiKey.User.BalanceNotifyEnabled,
			RestrictPublicGroups:       apiKey.User.RestrictPublicGroups,
			BalanceNotifyThresholdType: apiKey.User.BalanceNotifyThresholdType,
			BalanceNotifyThreshold:     apiKey.User.BalanceNotifyThreshold,
			BalanceNotifyExtraEmails:   apiKey.User.BalanceNotifyExtraEmails,
			TotalRecharged:             apiKey.User.TotalRecharged,
			RPMLimit:                   apiKey.User.RPMLimit,
		},
	}

	// 填充 (user, group) RPM override —— snapshot 构建时查一次 DB，后续请求零 DB 往返。
	if apiKey.GroupID != nil && *apiKey.GroupID > 0 && s.userGroupRateRepo != nil {
		override, err := s.userGroupRateRepo.GetRPMOverrideByUserAndGroup(ctx, apiKey.UserID, *apiKey.GroupID)
		if err == nil {
			snapshot.User.UserGroupRPMOverride = override
			snapshot.User.UserGroupRPMOverrideGroupID = *apiKey.GroupID
		}
		// 查询失败时不记录分组，checkRPM 会回退到 DB 查询
	}
	if apiKey.Group != nil {
		snapshot.Group = &APIKeyAuthGroupSnapshot{
			ID:                              apiKey.Group.ID,
			Name:                            apiKey.Group.Name,
			Platform:                        apiKey.Group.Platform,
			IsExclusive:                     apiKey.Group.IsExclusive,
			Status:                          apiKey.Group.Status,
			SubscriptionType:                apiKey.Group.SubscriptionType,
			RateMultiplier:                  apiKey.Group.RateMultiplier,
			ModelRateRules:                  CloneGroupModelRateRules(apiKey.Group.ModelRateRules),
			DailyLimitUSD:                   apiKey.Group.DailyLimitUSD,
			WeeklyLimitUSD:                  apiKey.Group.WeeklyLimitUSD,
			MonthlyLimitUSD:                 apiKey.Group.MonthlyLimitUSD,
			AllowImageGeneration:            apiKey.Group.AllowImageGeneration,
			AllowBatchImageGeneration:       apiKey.Group.AllowBatchImageGeneration,
			AllowVideoGeneration:            apiKey.Group.AllowVideoGeneration,
			ImageCountBilling:               apiKey.Group.ImageCountBilling,
			ImageRateIndependent:            apiKey.Group.ImageRateIndependent,
			ImageRateMultiplier:             apiKey.Group.ImageRateMultiplier,
			ImageQualityPrices:              apiKey.Group.ImageQualityPrices.Clone(),
			VideoRateIndependent:            apiKey.Group.VideoRateIndependent,
			VideoRateMultiplier:             apiKey.Group.VideoRateMultiplier,
			VideoPrice480P:                  apiKey.Group.VideoPrice480P,
			VideoPrice720P:                  apiKey.Group.VideoPrice720P,
			VideoPrice1080P:                 apiKey.Group.VideoPrice1080P,
			VideoModelPrices:                NormalizeVideoModelPrices(apiKey.Group.VideoModelPrices),
			WebSearchPricePerCall:           apiKey.Group.WebSearchPricePerCall,
			SearchPricePer1k:                apiKey.Group.SearchPricePer1k,
			AudioRealtimePricePerMin:        apiKey.Group.AudioRealtimePricePerMin,
			AudioTTSPricePerMillionChars:    apiKey.Group.AudioTTSPricePerMillionChars,
			AudioSTTPricePerHour:            apiKey.Group.AudioSTTPricePerHour,
			LongContextPricingEnabled:       apiKey.Group.LongContextPricingEnabled,
			ModelPricing:                    apiKey.Group.ModelPricing,
			ClaudeCodeOnly:                  apiKey.Group.ClaudeCodeOnly,
			CodexCLIOnly:                    apiKey.Group.CodexCLIOnly,
			FallbackGroupID:                 apiKey.Group.FallbackGroupID,
			FallbackGroupIDOnInvalidRequest: apiKey.Group.FallbackGroupIDOnInvalidRequest,
			ModelRouting:                    apiKey.Group.ModelRouting,
			ModelRoutingEnabled:             apiKey.Group.ModelRoutingEnabled,
			MCPXMLInject:                    apiKey.Group.MCPXMLInject,
			SupportedModelScopes:            apiKey.Group.SupportedModelScopes,
			AllowMessagesDispatch:           apiKey.Group.AllowMessagesDispatch,
			AllowLive:                       apiKey.Group.AllowLive,
			ForceOpenAIFast:                 apiKey.Group.ForceOpenAIFast,
			ForceOpenAIUltrafast:            apiKey.Group.ForceOpenAIUltrafast,
			FreeOpenAIFast:                  apiKey.Group.FreeOpenAIFast,
			DefaultMappedModel:              apiKey.Group.DefaultMappedModel,
			MessagesDispatchModelConfig:     apiKey.Group.MessagesDispatchModelConfig,
			ModelAllowlist:                  apiKey.Group.ModelAllowlist,
			CodexModelsManifestConfig:       apiKey.Group.CodexModelsManifestConfig,
			RPMLimit:                        apiKey.Group.RPMLimit,
			MaxReasoningEffort:              apiKey.Group.MaxReasoningEffort,
			MaxReasoningEffortOverLimit:     apiKey.Group.MaxReasoningEffortOverLimit,
			ReasoningEffortMappings:         apiKey.Group.ReasoningEffortMappings,
			PeakRateEnabled:                 apiKey.Group.PeakRateEnabled,
			PeakStart:                       apiKey.Group.PeakStart,
			PeakEnd:                         apiKey.Group.PeakEnd,
			PeakRateMultiplier:              apiKey.Group.PeakRateMultiplier,
			ProfitControlEnabled:            apiKey.Group.ProfitControlEnabled,
			ProfitMinMargin:                 apiKey.Group.ProfitMinMargin,
			ProfitSafetyBuffer:              apiKey.Group.ProfitSafetyBuffer,
			RequirePrivacySet:               apiKey.Group.RequirePrivacySet,
		}
	}
	return snapshot
}

func (s *APIKeyService) snapshotToAPIKey(key string, snapshot *APIKeyAuthSnapshot) *APIKey {
	if snapshot == nil {
		return nil
	}
	apiKey := &APIKey{
		ID:             snapshot.APIKeyID,
		UserID:         snapshot.UserID,
		GroupID:        snapshot.GroupID,
		Key:            key,
		Name:           snapshot.Name,
		Status:         snapshot.Status,
		IPWhitelist:    snapshot.IPWhitelist,
		IPBlacklist:    snapshot.IPBlacklist,
		ModelAllowlist: snapshot.ModelAllowlist,
		Quota:          snapshot.Quota,
		QuotaUsed:      snapshot.QuotaUsed,
		ExpiresAt:      snapshot.ExpiresAt,
		RateLimit5h:    snapshot.RateLimit5h,
		RateLimit1d:    snapshot.RateLimit1d,
		RateLimit7d:    snapshot.RateLimit7d,
		Usage1d:        snapshot.Usage1d,
		Window1dStart:  snapshot.Window1dStart,
		Usage7d:        snapshot.Usage7d,
		Window7dStart:  snapshot.Window7dStart,
		User: &User{
			ID:                          snapshot.User.ID,
			Status:                      snapshot.User.Status,
			Role:                        snapshot.User.Role,
			Balance:                     snapshot.User.Balance,
			Concurrency:                 snapshot.User.Concurrency,
			AllowedGroups:               snapshot.User.AllowedGroups,
			Email:                       snapshot.User.Email,
			Username:                    snapshot.User.Username,
			SignupSource:                snapshot.User.SignupSource,
			BalanceNotifyEnabled:        snapshot.User.BalanceNotifyEnabled,
			RestrictPublicGroups:        snapshot.User.RestrictPublicGroups,
			BalanceNotifyThresholdType:  snapshot.User.BalanceNotifyThresholdType,
			BalanceNotifyThreshold:      snapshot.User.BalanceNotifyThreshold,
			BalanceNotifyExtraEmails:    snapshot.User.BalanceNotifyExtraEmails,
			TotalRecharged:              snapshot.User.TotalRecharged,
			RPMLimit:                    snapshot.User.RPMLimit,
			UserGroupRPMOverride:        snapshot.User.UserGroupRPMOverride,
			UserGroupRPMOverrideGroupID: snapshot.User.UserGroupRPMOverrideGroupID,
		},
	}
	if snapshot.Group != nil {
		apiKey.Group = &Group{
			ID:                              snapshot.Group.ID,
			Name:                            snapshot.Group.Name,
			Platform:                        snapshot.Group.Platform,
			IsExclusive:                     snapshot.Group.IsExclusive,
			Status:                          snapshot.Group.Status,
			Hydrated:                        true,
			SubscriptionType:                snapshot.Group.SubscriptionType,
			RateMultiplier:                  snapshot.Group.RateMultiplier,
			ModelRateRules:                  CloneGroupModelRateRules(snapshot.Group.ModelRateRules),
			DailyLimitUSD:                   snapshot.Group.DailyLimitUSD,
			WeeklyLimitUSD:                  snapshot.Group.WeeklyLimitUSD,
			MonthlyLimitUSD:                 snapshot.Group.MonthlyLimitUSD,
			AllowImageGeneration:            snapshot.Group.AllowImageGeneration,
			AllowBatchImageGeneration:       snapshot.Group.AllowBatchImageGeneration,
			AllowVideoGeneration:            snapshot.Group.AllowVideoGeneration,
			ImageCountBilling:               snapshot.Group.ImageCountBilling,
			ImageRateIndependent:            snapshot.Group.ImageRateIndependent,
			ImageRateMultiplier:             snapshot.Group.ImageRateMultiplier,
			ImageQualityPrices:              snapshot.Group.ImageQualityPrices.Clone(),
			VideoRateIndependent:            snapshot.Group.VideoRateIndependent,
			VideoRateMultiplier:             snapshot.Group.VideoRateMultiplier,
			VideoPrice480P:                  snapshot.Group.VideoPrice480P,
			VideoPrice720P:                  snapshot.Group.VideoPrice720P,
			VideoPrice1080P:                 snapshot.Group.VideoPrice1080P,
			VideoModelPrices:                NormalizeVideoModelPrices(snapshot.Group.VideoModelPrices),
			WebSearchPricePerCall:           snapshot.Group.WebSearchPricePerCall,
			SearchPricePer1k:                snapshot.Group.SearchPricePer1k,
			AudioRealtimePricePerMin:        snapshot.Group.AudioRealtimePricePerMin,
			AudioTTSPricePerMillionChars:    snapshot.Group.AudioTTSPricePerMillionChars,
			AudioSTTPricePerHour:            snapshot.Group.AudioSTTPricePerHour,
			LongContextPricingEnabled:       snapshot.Group.LongContextPricingEnabled,
			ModelPricing:                    snapshot.Group.ModelPricing,
			ClaudeCodeOnly:                  snapshot.Group.ClaudeCodeOnly,
			CodexCLIOnly:                    snapshot.Group.CodexCLIOnly,
			FallbackGroupID:                 snapshot.Group.FallbackGroupID,
			FallbackGroupIDOnInvalidRequest: snapshot.Group.FallbackGroupIDOnInvalidRequest,
			ModelRouting:                    snapshot.Group.ModelRouting,
			ModelRoutingEnabled:             snapshot.Group.ModelRoutingEnabled,
			MCPXMLInject:                    snapshot.Group.MCPXMLInject,
			SupportedModelScopes:            snapshot.Group.SupportedModelScopes,
			AllowMessagesDispatch:           snapshot.Group.AllowMessagesDispatch,
			AllowLive:                       snapshot.Group.AllowLive,
			ForceOpenAIFast:                 snapshot.Group.ForceOpenAIFast,
			ForceOpenAIUltrafast:            snapshot.Group.ForceOpenAIUltrafast,
			FreeOpenAIFast:                  snapshot.Group.FreeOpenAIFast,
			DefaultMappedModel:              snapshot.Group.DefaultMappedModel,
			MessagesDispatchModelConfig:     snapshot.Group.MessagesDispatchModelConfig,
			ModelAllowlist:                  snapshot.Group.ModelAllowlist,
			CodexModelsManifestConfig:       snapshot.Group.CodexModelsManifestConfig,
			RPMLimit:                        snapshot.Group.RPMLimit,
			MaxReasoningEffort:              snapshot.Group.MaxReasoningEffort,
			MaxReasoningEffortOverLimit:     snapshot.Group.MaxReasoningEffortOverLimit,
			ReasoningEffortMappings:         snapshot.Group.ReasoningEffortMappings,
			PeakRateEnabled:                 snapshot.Group.PeakRateEnabled,
			PeakStart:                       snapshot.Group.PeakStart,
			PeakEnd:                         snapshot.Group.PeakEnd,
			PeakRateMultiplier:              snapshot.Group.PeakRateMultiplier,
			ProfitControlEnabled:            snapshot.Group.ProfitControlEnabled,
			ProfitMinMargin:                 snapshot.Group.ProfitMinMargin,
			ProfitSafetyBuffer:              snapshot.Group.ProfitSafetyBuffer,
			RequirePrivacySet:               snapshot.Group.RequirePrivacySet,
		}
	}
	s.compileAPIKeyIPRules(apiKey)
	return apiKey
}
