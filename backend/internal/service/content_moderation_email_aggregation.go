package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	gocache "github.com/patrickmn/go-cache"
)

const (
	defaultContentModerationEmailCooldownMinutes = 30
	maxContentModerationEmailCooldownMinutes     = 1440
	defaultContentModerationEmailDailyLimit      = 3
	maxContentModerationEmailDailyLimit          = 100
	defaultModerationEmailDigestScanInterval     = 30 * time.Second
	moderationEmailDigestBatchSize               = 16
	moderationEmailMaxKeyLabels                  = 5
)

var (
	moderationBeijingTZ = time.FixedZone("UTC+8", 8*3600)
	// ErrModerationEmailStoreUnavailable indicates Redis is not configured so callers must fall back to local state.
	ErrModerationEmailStoreUnavailable = errors.New("moderation email store unavailable")
)

type ModerationEmailAcquireDecision int

const (
	ModerationEmailDecisionUnavailable ModerationEmailAcquireDecision = iota
	ModerationEmailDecisionSendNow
	ModerationEmailDecisionAggregated
	ModerationEmailDecisionDailyLimited
)

type ModerationEmailAcquireInput struct {
	BucketID, UserEmail, Event, CategoryKey, DayKey, KeyLabel string
	UserID, LatestAPIKeyID                                    int64
	Now                                                       time.Time
	WindowMinutes, DailyLimit, ViolationCount                 int
	LatestCategory, LatestModel, LatestGroupName              string
	LatestAction, LatestMode, LatestError, LatestAPIKeyName   string
	LatestScore                                               float64
}

type ModerationEmailDigestBucket struct {
	BucketID, UserEmail, Event, CategoryKey                 string
	UserID, DueAtUnix, LatestAPIKeyID, LatestAtUnix         int64
	WindowMinutes, SuppressedCount, ViolationCount          int
	KeyLabels                                               []string
	LatestCategory, LatestModel, LatestGroupName            string
	LatestAction, LatestMode, LatestError, LatestAPIKeyName string
	LatestScore                                             float64
}

type ContentModerationEmailStore interface {
	AcquireOrAccumulateModerationEmail(ctx context.Context, req ModerationEmailAcquireInput) (ModerationEmailAcquireDecision, error)
	PopDueModerationEmailDigests(ctx context.Context, now time.Time, limit int) ([]ModerationEmailDigestBucket, error)
	ConsumeModerationEmailDailyQuota(ctx context.Context, userID int64, dayKey string, dailyLimit int) (bool, error)
}

func isModerationAggregatedEvent(event string) bool {
	return event == NotificationEmailEventContentModerationViolation || event == NotificationEmailEventCyberPolicyNotice
}

func moderationEmailCategoryKey(l *ContentModerationLog) string {
	if l == nil {
		return "general"
	}
	raw := strings.ToLower(strings.TrimSpace(l.HighestCategory))
	if raw == "" || raw == "-" {
		raw = strings.ToLower(strings.TrimSpace(l.Action))
	}
	if head, _, ok := strings.Cut(raw, "/"); ok && strings.TrimSpace(head) != "" {
		raw = strings.TrimSpace(head)
	}
	return cmp.Or(raw, "general")
}
func moderationEmailDayKey(now time.Time) string {
	return now.In(moderationBeijingTZ).Format("20060102")
}
func moderationEmailKeyLabel(l *ContentModerationLog) string {
	if l == nil {
		return ""
	}
	if name := strings.TrimSpace(l.APIKeyName); name != "" {
		return name
	}
	if l.APIKeyID != nil && *l.APIKeyID > 0 {
		return "key#" + strconv.FormatInt(*l.APIKeyID, 10)
	}
	return ""
}

type moderationEmailFallbackStore struct {
	mu      sync.Mutex
	buckets map[string]*ModerationEmailDigestBucket
	daily   *gocache.Cache
}

func newModerationEmailFallbackStore() *moderationEmailFallbackStore {
	return &moderationEmailFallbackStore{buckets: make(map[string]*ModerationEmailDigestBucket), daily: gocache.New(25*time.Hour, time.Hour)}
}

func (f *moderationEmailFallbackStore) AcquireOrAccumulateModerationEmail(_ context.Context, req ModerationEmailAcquireInput) (ModerationEmailAcquireDecision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	nowU := req.Now.Unix()
	if req.WindowMinutes > 0 {
		if b, ok := f.buckets[req.BucketID]; ok && (b.DueAtUnix > nowU || b.SuppressedCount > 0) {
			b.SuppressedCount++
			b.UserEmail, b.LatestCategory, b.LatestScore = req.UserEmail, req.LatestCategory, req.LatestScore
			b.LatestModel, b.LatestGroupName, b.LatestAction, b.LatestMode, b.LatestError = req.LatestModel, req.LatestGroupName, req.LatestAction, req.LatestMode, req.LatestError
			b.LatestAPIKeyID, b.LatestAPIKeyName, b.LatestAtUnix, b.ViolationCount = req.LatestAPIKeyID, req.LatestAPIKeyName, nowU, req.ViolationCount
			if req.KeyLabel != "" && !slices.Contains(b.KeyLabels, req.KeyLabel) && len(b.KeyLabels) < moderationEmailMaxKeyLabels {
				b.KeyLabels = append(b.KeyLabels, req.KeyLabel)
			}
			return ModerationEmailDecisionAggregated, nil
		}
	}
	if req.DailyLimit > 0 && !f.consumeDailyLocked(req.UserID, req.DayKey, req.DailyLimit) {
		return ModerationEmailDecisionDailyLimited, nil
	}
	if req.WindowMinutes > 0 {
		f.buckets[req.BucketID] = &ModerationEmailDigestBucket{
			BucketID: req.BucketID, UserID: req.UserID, UserEmail: req.UserEmail, Event: req.Event, CategoryKey: req.CategoryKey,
			WindowMinutes: req.WindowMinutes, DueAtUnix: nowU + int64(req.WindowMinutes)*60,
			LatestCategory: req.LatestCategory, LatestScore: req.LatestScore, LatestModel: req.LatestModel,
			LatestGroupName: req.LatestGroupName, LatestAction: req.LatestAction, LatestMode: req.LatestMode,
			LatestError: req.LatestError, LatestAPIKeyID: req.LatestAPIKeyID, LatestAPIKeyName: req.LatestAPIKeyName,
			LatestAtUnix: nowU, ViolationCount: req.ViolationCount,
		}
	}
	return ModerationEmailDecisionSendNow, nil
}

func (f *moderationEmailFallbackStore) PopDueModerationEmailDigests(_ context.Context, now time.Time, limit int) ([]ModerationEmailDigestBucket, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if limit <= 0 {
		limit = moderationEmailDigestBatchSize
	}
	nowU := now.Unix()
	var out []ModerationEmailDigestBucket
	for id, b := range f.buckets {
		if b.DueAtUnix > nowU {
			continue
		}
		delete(f.buckets, id)
		copied := *b
		copied.KeyLabels = append([]string(nil), b.KeyLabels...)
		out = append(out, copied)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (f *moderationEmailFallbackStore) ConsumeModerationEmailDailyQuota(_ context.Context, userID int64, dayKey string, dailyLimit int) (bool, error) {
	if dailyLimit <= 0 {
		return true, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.consumeDailyLocked(userID, dayKey, dailyLimit), nil
}

func (f *moderationEmailFallbackStore) consumeDailyLocked(userID int64, dayKey string, dailyLimit int) bool {
	key := strconv.FormatInt(userID, 10) + ":" + dayKey
	cur, _ := f.daily.Get(key)
	if n, _ := cur.(int); n >= dailyLimit {
		return false
	} else {
		f.daily.Set(key, n+1, gocache.DefaultExpiration)
		return true
	}
}
func (s *ContentModerationService) emailStore() ContentModerationEmailStore {
	if s == nil || s.hashCache == nil {
		return nil
	}
	store, _ := s.hashCache.(ContentModerationEmailStore)
	return store
}
func (s *ContentModerationService) emailFallbackStore() *moderationEmailFallbackStore {
	s.emailFallbackOnce.Do(func() { s.emailFallback = newModerationEmailFallbackStore() })
	return s.emailFallback
}

func (s *ContentModerationService) acquireModerationEmailSlot(ctx context.Context, cfg *ContentModerationConfig, event string, l *ContentModerationLog) ModerationEmailAcquireDecision {
	if cfg.EmailCooldownMinutes <= 0 && cfg.EmailDailyLimit <= 0 {
		return ModerationEmailDecisionSendNow
	}
	uid, cat, now := contentModerationEmailUserID(l), moderationEmailCategoryKey(l), s.now()
	var kid int64
	if l.APIKeyID != nil {
		kid = *l.APIKeyID
	}
	req := ModerationEmailAcquireInput{
		BucketID: fmt.Sprintf("%d:%s:%s", uid, event, cat), UserID: uid, UserEmail: strings.TrimSpace(l.UserEmail),
		Event: event, CategoryKey: cat, DayKey: moderationEmailDayKey(now), Now: now,
		WindowMinutes: cfg.EmailCooldownMinutes, DailyLimit: cfg.EmailDailyLimit, KeyLabel: moderationEmailKeyLabel(l),
		LatestCategory: strings.TrimSpace(l.HighestCategory), LatestScore: l.HighestScore, LatestModel: strings.TrimSpace(l.Model),
		LatestGroupName: strings.TrimSpace(l.GroupName), LatestAction: strings.TrimSpace(l.Action), LatestMode: strings.TrimSpace(l.Mode),
		LatestError: strings.TrimSpace(l.Error), LatestAPIKeyID: kid, LatestAPIKeyName: strings.TrimSpace(l.APIKeyName),
		ViolationCount: l.ViolationCount,
	}
	if store := s.emailStore(); store != nil {
		if d, err := store.AcquireOrAccumulateModerationEmail(ctx, req); err == nil && d != ModerationEmailDecisionUnavailable {
			return d
		} else if err != nil {
			slog.Warn("content_moderation.email_store_fallback", "event", event, "user_id", uid, "error", err)
		}
	}
	d, _ := s.emailFallbackStore().AcquireOrAccumulateModerationEmail(ctx, req)
	return d
}

func (s *ContentModerationService) emailDigestWorker() {
	interval := defaultModerationEmailDigestScanInterval
	if s != nil && s.emailDigestScanInterval > 0 {
		interval = s.emailDigestScanInterval
	}
	for !s.stopped() {
		s.sleepUnlessStopped(interval)
		if s.stopped() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		s.flushDueEmailDigests(ctx)
		cancel()
	}
}

func (s *ContentModerationService) flushDueEmailDigests(ctx context.Context) {
	if s == nil || s.emailService == nil {
		return
	}
	now := s.now()
	var due []ModerationEmailDigestBucket
	if store := s.emailStore(); store != nil {
		if items, err := store.PopDueModerationEmailDigests(ctx, now, moderationEmailDigestBatchSize); err != nil {
			slog.Warn("content_moderation.email_digest_pop_failed", "error", err)
		} else {
			due = append(due, items...)
		}
	}
	if fb, err := s.emailFallbackStore().PopDueModerationEmailDigests(ctx, now, moderationEmailDigestBatchSize); err == nil {
		due = append(due, fb...)
	}
	if len(due) == 0 {
		return
	}
	var cfg *ContentModerationConfig
	if snap, err := s.loadRuntimeSnapshot(ctx); err == nil && snap != nil {
		if !snap.riskControlEnabled {
			return
		}
		cfg = snap.config
	} else if s.settingRepo != nil {
		cfg, _ = s.loadConfig(ctx)
	}
	if cfg == nil {
		cfg = defaultContentModerationConfig()
	}
	if !cfg.EmailOnHit {
		return
	}
	dayKey := moderationEmailDayKey(now)
	for _, b := range due {
		if b.SuppressedCount <= 0 || strings.TrimSpace(b.UserEmail) == "" {
			continue
		}
		if !s.consumeDigestDailyQuota(ctx, b.UserID, dayKey, cfg.EmailDailyLimit) {
			slog.Info("content_moderation.email_digest_daily_limited", "user_id", b.UserID, "event", b.Event, "category", b.CategoryKey, "suppressed_count", b.SuppressedCount)
			continue
		}
		if err := s.sendModerationDigestEmail(ctx, cfg, b); err != nil {
			slog.Warn("content_moderation.email_digest_failed", "user_id", b.UserID, "event", b.Event, "category", b.CategoryKey, "error", err)
		}
	}
}
func (s *ContentModerationService) consumeDigestDailyQuota(ctx context.Context, userID int64, dayKey string, dailyLimit int) bool {
	if dailyLimit <= 0 {
		return true
	}
	if store := s.emailStore(); store != nil {
		if ok, err := store.ConsumeModerationEmailDailyQuota(ctx, userID, dayKey, dailyLimit); err == nil {
			return ok
		} else if !errors.Is(err, ErrModerationEmailStoreUnavailable) {
			slog.Warn("content_moderation.email_daily_quota_fallback", "user_id", userID, "error", err)
		}
	}
	ok, _ := s.emailFallbackStore().ConsumeModerationEmailDailyQuota(ctx, userID, dayKey, dailyLimit)
	return ok
}
func (s *ContentModerationService) sendModerationDigestEmail(ctx context.Context, cfg *ContentModerationConfig, b ModerationEmailDigestBucket) error {
	var uidPtr, kidPtr *int64
	if b.UserID > 0 {
		uid := b.UserID
		uidPtr = &uid
	}
	if b.LatestAPIKeyID > 0 {
		kid := b.LatestAPIKeyID
		kidPtr = &kid
	}
	latestAt := s.now()
	if b.LatestAtUnix > 0 {
		latestAt = time.Unix(b.LatestAtUnix, 0)
	}
	log := &ContentModerationLog{
		UserID: uidPtr, UserEmail: b.UserEmail, APIKeyID: kidPtr, APIKeyName: b.LatestAPIKeyName,
		GroupName: b.LatestGroupName, Model: b.LatestModel,
		Mode: cmp.Or(b.LatestMode, ContentModerationModePreBlock), Action: cmp.Or(b.LatestAction, ContentModerationActionBlock),
		Flagged: true, HighestCategory: cmp.Or(b.LatestCategory, b.CategoryKey), HighestScore: b.LatestScore,
		ViolationCount: max(b.ViolationCount, b.SuppressedCount), Error: b.LatestError, CreatedAt: latestAt,
	}
	return s.sendModerationEmailWithOverrides(ctx, b.Event, cfg, log, func(locale string, v map[string]string) {
		applyModerationDigestVariables(locale, v, b)
	})
}

func applyModerationDigestVariables(locale string, v map[string]string, b ModerationEmailDigestBucket) {
	lang, window, count := moderationLocale(locale), max(b.WindowMinutes, 1), b.SuppressedCount
	keySuffixZH, keySuffixEN := "", ""
	if len(b.KeyLabels) > 0 {
		keys := strings.Join(b.KeyLabels, ", ")
		v["api_key_display"] = keys
		keySuffixZH, keySuffixEN = fmt.Sprintf("（涉及 Key：%s）", keys), fmt.Sprintf(" (keys: %s)", keys)
	}
	summaryZH := fmt.Sprintf("近 %d 分钟累计同类拦截 %d 次%s", window, count, keySuffixZH)
	summaryEN := fmt.Sprintf("%d similar hits in the last %d min%s", count, window, keySuffixEN)
	summary := lang.text(summaryZH, summaryEN)
	v["notice_badge"] = lang.text("同类汇总", "Summary")
	v["notice_headline"] = lang.text(fmt.Sprintf("近 %d 分钟累计触发 %d 次内容安全风控", window, count), fmt.Sprintf("%d content moderation hits in the last %d min", count, window))
	v["notice_lead"] = lang.text(fmt.Sprintf("为减少重复告警，已汇总%s。", summaryZH), fmt.Sprintf("To reduce alert noise, %s were summarized.", summaryEN))
	v["trigger_reason"] = summary
	if base := strings.TrimSpace(v["category_label"]); base != "" && base != "-" {
		v["category_label"] = lang.text(fmt.Sprintf("%s（%s）", base, summary), fmt.Sprintf("%s (%s)", base, summary))
	} else {
		v["category_label"] = summary
	}
	if b.Event == NotificationEmailEventCyberPolicyNotice {
		if orig := strings.TrimSpace(v["upstream_message"]); orig != "" && orig != "-" {
			v["upstream_message"] = summary + " · " + orig
		} else {
			v["upstream_message"] = summary
		}
	}
}
