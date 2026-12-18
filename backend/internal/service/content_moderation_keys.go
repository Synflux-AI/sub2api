package service

import (
	"context"
	"log/slog"
	"time"
)

type ModerationKeyRepository interface {
	RecordKeyViolation(context.Context, *ContentModerationConfig, *ContentModerationLog, bool) (string, error)
	UnbanModeratedKey(context.Context, int64) (string, error)
	ModerationKeyStats(context.Context, int64, *ContentModerationConfig) ([]ModerationKeyStat, error)
}

type ModerationTrigger struct {
	Rule             string
	Count, Threshold int
	Window           time.Duration
}

func (k ModerationKeyStat) TriggerFor(cfg *ContentModerationConfig) ModerationTrigger {
	if !cfg.AutoBanEnabled {
		return ModerationTrigger{}
	}
	rule := k.BanReasonFor(cfg)
	// 未达阈值时，展示当前有记录且最接近阈值的规则。
	severe := ModerationTrigger{"severe", k.SevereCount, cfg.SevereBanThreshold, 24 * time.Hour}
	burst := ModerationTrigger{"burst", k.BurstCount, cfg.BurstBanThreshold, time.Duration(cfg.BurstWindowMinutes) * time.Minute}
	total := ModerationTrigger{"cumulative", k.ViolationCount, cfg.BanThreshold, time.Duration(cfg.ViolationWindowHours) * time.Hour}
	for _, candidate := range []ModerationTrigger{severe, burst} {
		if rule == candidate.Rule {
			return candidate
		}
		if rule == "" && candidate.Count*total.Threshold > total.Count*candidate.Threshold {
			total = candidate
		}
	}
	return total
}

type ModerationKeyStat struct {
	APIKeyID       int64      `json:"api_key_id"`
	APIKeyName     string     `json:"api_key_name"`
	ViolationCount int        `json:"violation_count"`
	BurstCount     int        `json:"burst_count"`
	SevereCount    int        `json:"severe_count"`
	BanReason      string     `json:"ban_reason"`
	BannedAt       *time.Time `json:"banned_at"`
}

func (k ModerationKeyStat) BanReasonFor(cfg *ContentModerationConfig) string {
	if !cfg.AutoBanEnabled {
		return ""
	}
	switch {
	case k.SevereCount >= cfg.SevereBanThreshold:
		return "severe"
	case k.BurstCount >= cfg.BurstBanThreshold:
		return "burst"
	case k.ViolationCount >= cfg.BanThreshold:
		return "cumulative"
	}
	return ""
}

func (s *ContentModerationService) createPendingLog(ctx context.Context, log *ContentModerationLog) error {
	if log.ID != 0 {
		if log.EmailSent {
			return s.repo.UpdateLogEmailSent(ctx, log.ID, true)
		}
		return nil
	}
	return s.repo.CreateLog(ctx, log)
}

func (s *ContentModerationService) recordKeyViolation(ctx context.Context, cfg *ContentModerationConfig, log *ContentModerationLog, adminFallback bool) {
	if s.repo == nil || log.APIKeyID == nil || *log.APIKeyID <= 0 {
		return
	}
	key, err := s.repo.RecordKeyViolation(ctx, cfg, log, adminFallback)
	if err != nil {
		slog.Error("content_moderation.key_violation_failed", "api_key_id", *log.APIKeyID, "error", err)
		return
	}
	if key != "" && s.authCacheInvalidator != nil {
		s.authCacheInvalidator.InvalidateAuthCacheByKey(ctx, key)
		if log.AutoBannedScope == "user" {
			s.authCacheInvalidator.InvalidateAuthCacheByUserID(ctx, *log.UserID)
		}
	}

}

func (s *ContentModerationService) UnbanKey(ctx context.Context, id int64) error {
	key, err := s.repo.UnbanModeratedKey(ctx, id)
	if err == nil && s.authCacheInvalidator != nil {
		s.authCacheInvalidator.InvalidateAuthCacheByKey(ctx, key)
	}
	return err
}

type ModerationSummary struct {
	BanScope                    string              `json:"ban_scope"`
	AutoBanEnabled              bool                `json:"auto_ban_enabled"`
	ViolationCount              int                 `json:"violation_count"`
	BanThreshold                int                 `json:"ban_threshold"`
	ViolationWindowHours        int                 `json:"violation_window_hours"`
	BurstWindowMinutes          int                 `json:"burst_window_minutes"`
	BurstBanThreshold           int                 `json:"burst_ban_threshold"`
	SevereBanThreshold          int                 `json:"severe_ban_threshold"`
	MultiKeyEscalationThreshold int                 `json:"multi_key_escalation_threshold"`
	Keys                        []ModerationKeyStat `json:"keys"`
}

func (s *ContentModerationService) UserModerationSummary(ctx context.Context, userID int64) (*ModerationSummary, error) {
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return nil, err
	}
	keys, err := s.repo.ModerationKeyStats(ctx, userID, cfg)
	if err != nil {
		return nil, err
	}
	count, _, err := s.repo.CountFlaggedByUserSince(ctx, userID, time.Now().Add(-time.Duration(cfg.ViolationWindowHours)*time.Hour), cfg.CyberPolicyExcludeFromBanCount, "")
	if err != nil {
		return nil, err
	}
	return &ModerationSummary{
		BanScope: cfg.BanScope, AutoBanEnabled: cfg.AutoBanEnabled,
		ViolationCount: count, BanThreshold: cfg.BanThreshold,
		ViolationWindowHours: cfg.ViolationWindowHours,
		BurstWindowMinutes:   cfg.BurstWindowMinutes, BurstBanThreshold: cfg.BurstBanThreshold,
		SevereBanThreshold:          cfg.SevereBanThreshold,
		MultiKeyEscalationThreshold: cfg.MultiKeyEscalationThreshold,
		Keys:                        keys,
	}, nil
}
