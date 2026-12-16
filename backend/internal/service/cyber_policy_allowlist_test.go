package service

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseCyberPolicyUserAllowlist(t *testing.T) {
	ids, err := ParseCyberPolicyUserAllowlist("12, 34\n12\t56")
	require.NoError(t, err)
	require.Len(t, ids, 3)
	for _, raw := range []string{"0", "-1", "12,invalid", "9223372036854775808", strings.Repeat("1", 16385)} {
		ids, err := ParseCyberPolicyUserAllowlist(raw)
		require.Error(t, err)
		require.Nil(t, ids)
	}
	ids, err = ParseCyberPolicyUserAllowlist("")
	require.NoError(t, err)
	require.Empty(t, ids)
}

func TestCyberPolicyAllowlistCoversAllUserKeysAndRefreshes(t *testing.T) {
	repo := &fakeSettingRepo{vals: map[string]string{SettingKeyCyberPolicyUserAllowlist: "12"}}
	settings := &SettingService{settingRepo: repo}
	svc := &OpenAIGatewayService{settingService: settings}
	ctx := context.Background()
	// The allowlist also applies when session blocking is disabled.
	require.True(t, svc.CyberPolicyLogOnly(ctx, &APIKey{ID: 1, UserID: 12}))
	require.True(t, svc.CyberPolicyLogOnly(ctx, &APIKey{ID: 2, UserID: 12}))
	require.False(t, svc.CyberPolicyLogOnly(ctx, &APIKey{ID: 3, UserID: 34}))
	require.False(t, svc.CyberPolicyLogOnly(ctx, nil))
	repo.vals[SettingKeyCyberPolicyUserAllowlist] = "34"
	settings.cyberSessionBlockRuntimeCache.Store(&cachedCyberSessionBlockRuntime{})
	require.False(t, svc.CyberPolicyLogOnly(ctx, &APIKey{ID: 1, UserID: 12}))
	require.True(t, svc.CyberPolicyLogOnly(ctx, &APIKey{ID: 3, UserID: 34}))
}

func TestRecordCyberPolicyEventLogOnlyPreservesEvidenceWithoutSideEffects(t *testing.T) {
	repo := &banCountArgsTestRepo{}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{SettingKeyRiskControlEnabled: "true"}},
		repo, nil, nil, nil, nil, nil, &EmailService{},
	)
	t.Cleanup(svc.Stop)
	// An unconfigured email service must never be invoked in log-only mode.
	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		LogOnly: true, UserID: 12, UserEmail: "test@example.com", Model: "gpt-5",
		UpstreamMessage: "blocked", UpstreamBody: `{"error":{"code":"cyber_policy"}}`,
	})
	logs := repo.snapshotLogs()
	require.Len(t, logs, 1)
	require.Equal(t, ContentModerationModeCyberLogOnly, logs[0].Mode)
	require.Equal(t, ContentModerationActionCyberPolicy, logs[0].Action)
	require.True(t, logs[0].Flagged)
	require.Contains(t, logs[0].Error, "cyber_policy")
	require.False(t, logs[0].AutoBanned)
	require.False(t, logs[0].EmailSent)
	require.Zero(t, logs[0].ViolationCount)
	require.Empty(t, repo.snapshotCountCalls())
}

func TestContentModerationUpstreamEvidenceForExemptUsers(t *testing.T) {
	for _, tc := range []struct {
		name, filter, allowlist string
	}{
		{"excluded", `{"mode":"exclude","user_ids":[12]}`, ""},
		{"not included", `{"mode":"include","user_ids":[13]}`, ""},
		{"excluded and allowlisted", `{"mode":"exclude","user_ids":[12]}`, "12"},
		{"included and allowlisted", `{"mode":"include","user_ids":[12,13]}`, "12"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			repo := &banCountArgsTestRepo{}
			settings := &contentModerationTestSettingRepo{values: map[string]string{
				SettingKeyRiskControlEnabled:       "true",
				SettingKeyCyberPolicyUserAllowlist: tc.allowlist,
				SettingKeyContentModerationConfig:  `{"all_groups":true,"ban_threshold":1,"user_filter":` + tc.filter + "}",
			}}
			svc := NewContentModerationService(settings, repo, nil, nil, nil, nil, nil, &EmailService{})
			t.Cleanup(svc.Stop)
			require.True(t, svc.UpstreamLogOnly(ctx, 12, nil, ""))
			require.False(t, svc.UpstreamLogOnly(ctx, 13, nil, ""))
			in := CyberPolicyRecordInput{UserID: 12, UserEmail: "alice@example.com", TraceID: "trace-cyber"}
			svc.RecordCyberPolicyEvent(ctx, in)
			in.ContentBlocked = true
			in.TraceID = "trace-content"
			svc.RecordCyberPolicyEvent(ctx, in)
			svc.RecordImageSafetyEvent(ctx, ImageSafetyRecordInput{UserID: 12, TraceID: "trace-image"})
			logs := repo.snapshotLogs()
			require.Len(t, logs, 3)
			require.Empty(t, repo.snapshotCountCalls())
			for i, want := range []struct{ action, mode, trace string }{
				{ContentModerationActionCyberPolicy, ContentModerationModeCyberLogOnly, "trace-cyber"},
				{"upstream_block", ContentModerationModeRiskControlLogOnly, "trace-content"},
				{ContentModerationActionImageSafety, ContentModerationModeRiskControlLogOnly, "trace-image"},
			} {
				log := logs[i]
				require.Equal(t, int64(12), *log.UserID)
				require.Equal(t, want.action, log.Action)
				require.Equal(t, want.mode, log.Mode)
				require.Equal(t, want.trace, log.TraceID)
				require.False(t, log.AutoBanned)
				require.False(t, log.EmailSent)
				require.Zero(t, log.ViolationCount)
			}
		})
	}
}
