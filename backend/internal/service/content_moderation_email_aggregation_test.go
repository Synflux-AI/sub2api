package service

import (
	"context"
	"encoding/json"
	"errors"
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

	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	svc := NewContentModerationService(settings, &moderationMailRepo{}, &failingModerationEmailCache{}, nil, nil, nil, nil, emailSvc)
	svc.nowFn = func() time.Time { return now }
	t.Cleanup(svc.Stop)

	uid, kid1, kid2 := int64(101), int64(11), int64(12)
	makeLog := func(cat string, kid int64, keyName string) *ContentModerationLog {
		return &ContentModerationLog{
			UserID: &uid, UserEmail: "customer@example.com", APIKeyID: &kid, APIKeyName: keyName,
			Model: "gpt-5", GroupName: "prod", Mode: ContentModerationModePreBlock, Action: ContentModerationActionBlock,
			Flagged: true, HighestCategory: cat, HighestScore: 0.92, CreatedAt: now,
		}
	}

	l1 := makeLog("sexual/minors", kid1, "key-alpha")
	svc.sendFlaggedNotificationSideEffects(ctx, cfg, l1)
	require.True(t, l1.EmailSent)
	require.Equal(t, int64(1), smtp.messageCount())

	now = now.Add(5 * time.Minute)
	l2 := makeLog("sexual", kid2, "key-beta")
	svc.sendFlaggedNotificationSideEffects(ctx, cfg, l2)
	require.False(t, l2.EmailSent)
	require.Equal(t, int64(1), smtp.messageCount())

	l3 := makeLog("violence/graphic", kid1, "key-alpha")
	svc.sendFlaggedNotificationSideEffects(ctx, cfg, l3)
	require.True(t, l3.EmailSent)
	require.Equal(t, int64(2), smtp.messageCount())

	now = now.Add(31 * time.Minute)
	svc.flushDueEmailDigests(ctx)
	require.Equal(t, int64(3), smtp.messageCount())
	body := smtp.lastMessageBody(t)
	require.Contains(t, body, "key-beta")
	require.Contains(t, body, "1 similar hits in the last 30 min")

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
