package service

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type failingModerationEmailCache struct{ contentModerationTestHashCache }

func (*failingModerationEmailCache) AcquireOrAccumulateModerationEmail(context.Context, ModerationEmailAcquireInput) (ModerationEmailAcquireDecision, error) {
	return ModerationEmailDecisionUnavailable, errors.New("redis down")
}
func (*failingModerationEmailCache) PopDueModerationEmailDigests(context.Context, time.Time, int) ([]ModerationEmailDigestBucket, error) {
	return nil, errors.New("redis down")
}
func (*failingModerationEmailCache) ConsumeModerationEmailDailyQuota(context.Context, int64, string, int) (bool, error) {
	return false, errors.New("redis down")
}

func TestContentModerationConfigEmailAggregationDefaultsAndZero(t *testing.T) {
	legacy, err := parseContentModerationConfig(`{"enabled":true,"email_on_hit":true}`)
	require.NoError(t, err)
	require.Equal(t, 30, legacy.EmailCooldownMinutes)
	require.Equal(t, 3, legacy.EmailDailyLimit)

	zeroCfg, err := parseContentModerationConfig(`{"enabled":true,"email_cooldown_minutes":0,"email_daily_limit":0}`)
	require.NoError(t, err)
	require.Equal(t, 0, zeroCfg.EmailCooldownMinutes)
	require.Equal(t, 0, zeroCfg.EmailDailyLimit)

	settings := newNotificationEmailMemorySettingRepo()
	svc := NewContentModerationService(settings, &contentModerationTestRepo{}, nil, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)

	zero, tooLarge, tooMany := 0, 1441, 101
	view, err := svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{EmailCooldownMinutes: &zero, EmailDailyLimit: &zero})
	require.NoError(t, err)
	require.Equal(t, 0, view.EmailCooldownMinutes)
	require.Equal(t, 0, view.EmailDailyLimit)

	reloaded, err := svc.GetConfig(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, reloaded.EmailCooldownMinutes)
	require.Equal(t, 0, reloaded.EmailDailyLimit)

	_, err = svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{EmailCooldownMinutes: &tooLarge})
	require.Error(t, err)
	_, err = svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{EmailDailyLimit: &tooMany})
	require.Error(t, err)
}

func TestModerationEmailAggregation_LeadingDigestEmptyCategoriesAndDailyLimit(t *testing.T) {
	ctx := context.Background()
	settings := newNotificationEmailMemorySettingRepo()
	smtp := startNotificationEmailTestSMTPServer(t)
	require.NoError(t, settings.SetMultiple(ctx, smtp.settings()))
	emailSvc := NewEmailService(settings, nil)
	NewNotificationEmailService(settings, emailSvc)

	cfg := defaultContentModerationConfig()
	cfg.EmailOnHit, cfg.EmailCooldownMinutes, cfg.EmailDailyLimit, cfg.AutoBanEnabled = true, 30, 3, false
	rawCfg, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, settings.SetMultiple(ctx, map[string]string{
		SettingKeyRiskControlEnabled: "true", SettingKeyContentModerationConfig: string(rawCfg),
	}))

	var nowUnix atomic.Int64
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	nowUnix.Store(base.Unix())
	svc := NewContentModerationService(settings, &moderationMailRepo{}, &failingModerationEmailCache{}, nil, nil, nil, nil, emailSvc)
	svc.nowFn = func() time.Time { return time.Unix(nowUnix.Load(), 0).UTC() }
	t.Cleanup(svc.Stop)

	uid, kid1, kid2 := int64(101), int64(11), int64(12)
	makeLog := func(cat string, kid int64, keyName string) *ContentModerationLog {
		return &ContentModerationLog{
			UserID: &uid, UserEmail: "customer@example.com", APIKeyID: &kid, APIKeyName: keyName,
			Model: "gpt-5", GroupName: "prod", Mode: ContentModerationModePreBlock, Action: ContentModerationActionBlock,
			Flagged: true, HighestCategory: cat, HighestScore: 0.92, CreatedAt: time.Unix(nowUnix.Load(), 0).UTC(),
		}
	}

	l1 := makeLog("sexual/minors", kid1, "key-alpha")
	svc.sendFlaggedNotificationSideEffects(ctx, cfg, l1)
	require.True(t, l1.EmailSent)
	require.Equal(t, int64(1), smtp.messageCount())

	nowUnix.Store(base.Add(5 * time.Minute).Unix())
	l2 := makeLog("sexual", kid2, "key-beta")
	svc.sendFlaggedNotificationSideEffects(ctx, cfg, l2)
	require.False(t, l2.EmailSent)
	require.Equal(t, int64(1), smtp.messageCount())

	l3 := makeLog("violence/graphic", kid1, "key-alpha")
	svc.sendFlaggedNotificationSideEffects(ctx, cfg, l3)
	require.True(t, l3.EmailSent)
	require.Equal(t, int64(2), smtp.messageCount())

	// Hit arriving after due_at but before flush must accumulate rather than drop pending digest.
	nowUnix.Store(base.Add(31 * time.Minute).Unix())
	l2Gap := makeLog("sexual", kid2, "key-beta")
	svc.sendFlaggedNotificationSideEffects(ctx, cfg, l2Gap)
	require.False(t, l2Gap.EmailSent)
	require.Equal(t, int64(2), smtp.messageCount())

	svc.flushDueEmailDigests(ctx)
	require.Equal(t, int64(3), smtp.messageCount())
	body := smtp.lastMessageBody(t)
	require.Contains(t, body, "key-beta")
	require.Contains(t, body, "2 similar hits in the last 30 min")

	l4 := makeLog("hate", kid1, "key-alpha")
	svc.sendFlaggedNotificationSideEffects(ctx, cfg, l4)
	require.False(t, l4.EmailSent)
	require.Equal(t, int64(3), smtp.messageCount())

	for i, scope := range []string{"api_key", "user"} {
		banLog := makeLog("hate", kid1, "key-alpha")
		banLog.AutoBanned, banLog.AutoBannedScope = true, scope
		svc.sendFlaggedNotificationSideEffects(ctx, cfg, banLog)
		require.True(t, banLog.EmailSent)
		require.Equal(t, int64(4+i), smtp.messageCount())
	}
}

func TestModerationEmailAggregation_CyberPolicyRespectsEmailOnHit(t *testing.T) {
	ctx := context.Background()
	settings := newNotificationEmailMemorySettingRepo()
	smtp := startNotificationEmailTestSMTPServer(t)
	require.NoError(t, settings.SetMultiple(ctx, smtp.settings()))
	emailSvc := NewEmailService(settings, nil)
	NewNotificationEmailService(settings, emailSvc)

	cfg := defaultContentModerationConfig()
	cfg.EmailOnHit, cfg.AutoBanEnabled = false, false
	rawCfg, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, settings.SetMultiple(ctx, map[string]string{
		SettingKeyRiskControlEnabled: "true", SettingKeyContentModerationConfig: string(rawCfg),
	}))

	svc := NewContentModerationService(settings, &moderationMailRepo{}, nil, nil, nil, nil, nil, emailSvc)
	t.Cleanup(svc.Stop)
	svc.RecordCyberPolicyEvent(ctx, CyberPolicyRecordInput{UserID: 88, UserEmail: "cyber@example.com", Model: "gpt-5"})
	require.Zero(t, smtp.messageCount())
}

func TestContentModerationConfigEmailOnAutoBanDefaultsAndRoundTrip(t *testing.T) {
	// Legacy JSON without email_on_auto_ban must keep auto-ban emails enabled.
	for _, raw := range []string{
		`{"enabled":true,"email_on_hit":false}`,
		`{"enabled":true,"email_on_auto_ban":null}`,
	} {
		cfg, err := parseContentModerationConfig(raw)
		require.NoError(t, err)
		require.True(t, cfg.emailOnAutoBanEnabled())
		require.NotNil(t, cfg.EmailOnAutoBan)
		require.True(t, *cfg.EmailOnAutoBan)
	}

	// Zero-value struct literal defaults to enabled.
	require.True(t, (&ContentModerationConfig{}).emailOnAutoBanEnabled())

	// Explicit false survives JSON marshal/unmarshal and UpdateConfig patch omissions.
	disabledCfg, err := parseContentModerationConfig(`{"enabled":true,"email_on_auto_ban":false}`)
	require.NoError(t, err)
	require.False(t, disabledCfg.emailOnAutoBanEnabled())
	rawDisabled, err := json.Marshal(disabledCfg)
	require.NoError(t, err)
	require.Contains(t, string(rawDisabled), `"email_on_auto_ban":false`)
	roundTripped, err := parseContentModerationConfig(string(rawDisabled))
	require.NoError(t, err)
	require.False(t, roundTripped.emailOnAutoBanEnabled())

	settings := newNotificationEmailMemorySettingRepo()
	svc := NewContentModerationService(settings, &contentModerationTestRepo{}, nil, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)

	view, err := svc.GetConfig(context.Background())
	require.NoError(t, err)
	require.True(t, view.EmailOnAutoBan)

	off, on := false, true
	view, err = svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{EmailOnAutoBan: &off})
	require.NoError(t, err)
	require.False(t, view.EmailOnAutoBan)

	// Updating an unrelated field preserves email_on_auto_ban=false.
	view, err = svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{EmailOnHit: &off})
	require.NoError(t, err)
	require.False(t, view.EmailOnAutoBan)
	require.False(t, view.EmailOnHit)

	reloaded, err := svc.GetConfig(context.Background())
	require.NoError(t, err)
	require.False(t, reloaded.EmailOnAutoBan)

	// Re-enable works cleanly.
	view, err = svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{EmailOnAutoBan: &on})
	require.NoError(t, err)
	require.True(t, view.EmailOnAutoBan)
}

func TestModerationEmailOnAutoBan_DisabledSkipsBanEmailsPreservingSideEffectsAndHitEmails(t *testing.T) {
	ctx := context.Background()

	t.Run("default config sends api_key_disabled and account_disabled", func(t *testing.T) {
		settings := newNotificationEmailMemorySettingRepo()
		smtp := startNotificationEmailTestSMTPServer(t)
		require.NoError(t, settings.SetMultiple(ctx, smtp.settings()))
		emailSvc := NewEmailService(settings, nil)
		NewNotificationEmailService(settings, emailSvc)

		cfg, err := parseContentModerationConfig(`{"enabled":true,"auto_ban_enabled":true,"ban_threshold":1,"email_on_hit":false}`)
		require.NoError(t, err)
		require.True(t, cfg.emailOnAutoBanEnabled())
		rawCfg, err := json.Marshal(cfg)
		require.NoError(t, err)
		require.NoError(t, settings.SetMultiple(ctx, map[string]string{
			SettingKeyRiskControlEnabled: "true", SettingKeyContentModerationConfig: string(rawCfg),
		}))

		svc := NewContentModerationService(settings, &moderationMailRepo{}, nil, nil, nil, nil, nil, emailSvc)
		t.Cleanup(svc.Stop)
		uid, kid := int64(201), int64(21)
		for i, scope := range []string{"api_key", "user"} {
			l := &ContentModerationLog{
				UserID: &uid, UserEmail: "user@example.com", APIKeyID: &kid,
				Mode: ContentModerationModePreBlock, Action: ContentModerationActionBlock,
				Flagged: true, AutoBanned: true, AutoBannedScope: scope, HighestCategory: "hate",
			}
			svc.sendFlaggedNotificationSideEffects(ctx, cfg, l)
			require.True(t, l.EmailSent)
			require.Equal(t, int64(i+1), smtp.messageCount())
		}
	})

	t.Run("disabled skips api_key_disabled while preserving ban and log", func(t *testing.T) {
		settings := newNotificationEmailMemorySettingRepo()
		smtp := startNotificationEmailTestSMTPServer(t)
		require.NoError(t, settings.SetMultiple(ctx, smtp.settings()))
		emailSvc := NewEmailService(settings, nil)
		NewNotificationEmailService(settings, emailSvc)

		cfg := defaultContentModerationConfig()
		cfg.AutoBanEnabled, cfg.BanScope, cfg.BanThreshold, cfg.EmailOnHit = true, "user", 1, true
		cfg.EmailOnAutoBan = boolPtr(false)
		rawCfg, err := json.Marshal(cfg)
		require.NoError(t, err)
		require.NoError(t, settings.SetMultiple(ctx, map[string]string{
			SettingKeyRiskControlEnabled: "true", SettingKeyContentModerationConfig: string(rawCfg),
		}))

		repo := &moderationMailRepo{}
		cache := &contentModerationTestAuthCacheInvalidator{}
		users := &contentModerationTestUserRepo{user: &User{ID: 301, Role: RoleAdmin, Status: StatusActive}}
		svc := NewContentModerationService(settings, repo, nil, nil, users, nil, cache, emailSvc)
		t.Cleanup(svc.Stop)

		kid := int64(31)
		log := newContentModerationFlaggedLog(301)
		log.APIKeyID, log.UserEmail = &kid, "admin@example.com"
		svc.persistContentModerationLog(ctx, cfg, log, "", false, true)

		require.True(t, log.AutoBanned)
		require.Equal(t, "api_key", log.AutoBannedScope)
		require.False(t, log.EmailSent)
		require.Equal(t, []string{"key-value"}, cache.keys)
		require.Len(t, repo.logs, 1)
		require.Equal(t, "api_key", repo.logs[0].AutoBannedScope)
		require.Zero(t, smtp.messageCount())
	})

	t.Run("disabled skips account_disabled while preserving ban log and hit emails", func(t *testing.T) {
		settings := newNotificationEmailMemorySettingRepo()
		smtp := startNotificationEmailTestSMTPServer(t)
		require.NoError(t, settings.SetMultiple(ctx, smtp.settings()))
		emailSvc := NewEmailService(settings, nil)
		NewNotificationEmailService(settings, emailSvc)

		cfg := defaultContentModerationConfig()
		cfg.AutoBanEnabled, cfg.BanScope, cfg.BanThreshold, cfg.EmailOnHit = true, "user", 1, true
		cfg.EmailOnAutoBan = boolPtr(false)
		cfg.EmailCooldownMinutes, cfg.EmailDailyLimit = 0, 0
		rawCfg, err := json.Marshal(cfg)
		require.NoError(t, err)
		require.NoError(t, settings.SetMultiple(ctx, map[string]string{
			SettingKeyRiskControlEnabled: "true", SettingKeyContentModerationConfig: string(rawCfg),
		}))

		repo := &moderationMailRepo{}
		cache := &contentModerationTestAuthCacheInvalidator{}
		users := &contentModerationTestUserRepo{user: &User{ID: 401, Role: RoleUser, Status: StatusActive}}
		svc := NewContentModerationService(settings, repo, nil, nil, users, nil, cache, emailSvc)
		t.Cleanup(svc.Stop)

		banLog := newContentModerationFlaggedLog(401)
		banLog.UserEmail = "user@example.com"
		svc.persistContentModerationLog(ctx, cfg, banLog, "", false, true)
		require.True(t, banLog.AutoBanned)
		require.Equal(t, "user", banLog.AutoBannedScope)
		require.False(t, banLog.EmailSent)
		require.Len(t, users.updated, 1)
		require.Equal(t, StatusDisabled, users.updated[0].Status)
		require.Equal(t, []int64{401}, cache.userIDs)
		require.Len(t, repo.logs, 1)
		require.Zero(t, smtp.messageCount())

		// Cyber policy triggering auto-ban must not fall through to cyber_policy_notice.
		users.user.Status = StatusActive
		svc.RecordCyberPolicyEvent(ctx, CyberPolicyRecordInput{UserID: 401, UserEmail: "user@example.com", Model: "gpt-5"})
		require.Len(t, repo.logs, 2)
		require.Equal(t, "user", repo.logs[1].AutoBannedScope)
		require.False(t, repo.logs[1].EmailSent)
		require.Zero(t, smtp.messageCount())

		// Non-ban violation and cyber_policy notices still follow EmailOnHit=true.
		hitLog := newContentModerationFlaggedLog(401)
		hitLog.UserEmail = "user@example.com"
		svc.sendFlaggedNotificationSideEffects(ctx, cfg, hitLog)
		require.True(t, hitLog.EmailSent)
		require.Equal(t, int64(1), smtp.messageCount())

		cyberLog := newContentModerationFlaggedLog(401)
		cyberLog.UserEmail, cyberLog.Action = "user@example.com", ContentModerationActionCyberPolicy
		svc.sendFlaggedNotificationSideEffects(ctx, cfg, cyberLog)
		require.True(t, cyberLog.EmailSent)
		require.Equal(t, int64(2), smtp.messageCount())
	})

	t.Run("disabled suppresses multi-key escalation ban email under api_key scope", func(t *testing.T) {
		settings := newNotificationEmailMemorySettingRepo()
		smtp := startNotificationEmailTestSMTPServer(t)
		require.NoError(t, settings.SetMultiple(ctx, smtp.settings()))
		emailSvc := NewEmailService(settings, nil)
		NewNotificationEmailService(settings, emailSvc)

		cfg := defaultContentModerationConfig()
		cfg.AutoBanEnabled, cfg.BanScope, cfg.BanThreshold, cfg.EmailOnHit = true, "api_key", 1, true
		cfg.EmailOnAutoBan = boolPtr(false)
		cfg.EmailCooldownMinutes, cfg.EmailDailyLimit = 0, 0
		rawCfg, err := json.Marshal(cfg)
		require.NoError(t, err)
		require.NoError(t, settings.SetMultiple(ctx, map[string]string{
			SettingKeyRiskControlEnabled: "true", SettingKeyContentModerationConfig: string(rawCfg),
		}))

		repo := &moderationMailRepo{}
		cache := &contentModerationTestAuthCacheInvalidator{}
		users := &contentModerationTestUserRepo{user: &User{ID: 501, Role: RoleUser, Status: StatusActive}}
		svc := NewContentModerationService(settings, repo, nil, nil, users, nil, cache, emailSvc)
		t.Cleanup(svc.Stop)

		kid := int64(51)
		log := newContentModerationFlaggedLog(501)
		log.APIKeyID, log.UserEmail = &kid, "user@example.com"
		log.PenaltyID = t.Name()
		t.Cleanup(func() { moderationMailClaims.Delete(log.PenaltyID) })
		svc.persistContentModerationLog(ctx, cfg, log, "", false, true)

		require.True(t, log.AutoBanned)
		require.Equal(t, "user", log.AutoBannedScope)
		require.False(t, log.EmailSent)
		require.Equal(t, []string{"key-value"}, cache.keys)
		require.Len(t, repo.logs, 1)
		require.Equal(t, "user", repo.logs[0].AutoBannedScope)
		require.Zero(t, smtp.messageCount())
	})

	for _, tc := range []struct {
		name               string
		scope              string
		role               string
		cyberFirst         bool
		excludeCyberBanCnt bool
	}{
		{name: "shared penaltyID persist user ban then cyber sends no email", scope: "user", role: RoleUser, cyberFirst: false},
		{name: "shared penaltyID cyber user ban then persist sends no email", scope: "user", role: RoleUser, cyberFirst: true},
		{name: "shared penaltyID persist api_key ban then cyber sends no email", scope: "user", role: RoleAdmin, cyberFirst: false, excludeCyberBanCnt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := newNotificationEmailMemorySettingRepo()
			smtp := startNotificationEmailTestSMTPServer(t)
			require.NoError(t, settings.SetMultiple(ctx, smtp.settings()))
			emailSvc := NewEmailService(settings, nil)
			NewNotificationEmailService(settings, emailSvc)

			cfg := defaultContentModerationConfig()
			cfg.AutoBanEnabled, cfg.BanScope, cfg.BanThreshold, cfg.EmailOnHit = true, tc.scope, 1, true
			cfg.CyberPolicyExcludeFromBanCount = tc.excludeCyberBanCnt
			cfg.EmailOnAutoBan = boolPtr(false)
			cfg.EmailCooldownMinutes, cfg.EmailDailyLimit = 0, 0
			rawCfg, err := json.Marshal(cfg)
			require.NoError(t, err)
			require.NoError(t, settings.SetMultiple(ctx, map[string]string{
				SettingKeyRiskControlEnabled: "true", SettingKeyContentModerationConfig: string(rawCfg),
			}))

			repo := &moderationMailRepo{}
			users := &contentModerationTestUserRepo{user: &User{ID: 601, Role: tc.role, Status: StatusActive}}
			svc := NewContentModerationService(settings, repo, nil, nil, users, nil, nil, emailSvc)
			t.Cleanup(svc.Stop)

			kid := int64(61)
			penaltyID := t.Name()
			t.Cleanup(func() { moderationMailClaims.Delete(penaltyID) })
			log := newContentModerationFlaggedLog(601)
			log.APIKeyID, log.UserEmail, log.PenaltyID = &kid, "shared@example.com", penaltyID
			upstream := CyberPolicyRecordInput{UserID: 601, APIKeyID: kid, UserEmail: "shared@example.com", Model: "gpt-5", PenaltyID: penaltyID}

			if tc.cyberFirst {
				svc.RecordCyberPolicyEvent(ctx, upstream)
				svc.persistContentModerationLog(ctx, cfg, log, "", false, true)
			} else {
				svc.persistContentModerationLog(ctx, cfg, log, "", false, true)
				svc.RecordCyberPolicyEvent(ctx, upstream)
			}

			require.False(t, log.EmailSent)
			require.False(t, claimModerationMail(penaltyID, NotificationEmailEventContentModerationViolation))
			require.False(t, claimModerationMail(penaltyID, NotificationEmailEventCyberPolicyNotice))
			require.Len(t, repo.logs, 2)
			for _, persisted := range repo.logs {
				require.False(t, persisted.EmailSent)
			}
			require.Zero(t, smtp.messageCount())
		})
	}
}
