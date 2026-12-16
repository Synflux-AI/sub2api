//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestModerationKeyWindowsAndEscalation(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash"})
	repo := NewContentModerationRepository(integrationDB)
	cfg := &service.ContentModerationConfig{AutoBanEnabled: true, BanThreshold: 3, ViolationWindowHours: 48, BurstWindowMinutes: 10, BurstBanThreshold: 2, SevereBanThreshold: 2, MultiKeyEscalationThreshold: 3}
	for i, reason := range []string{"burst", "cumulative", "severe"} {
		k := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: uuid.NewString()})
		l := service.ContentModerationLog{UserID: &user.ID, APIKeyID: &k.ID, Flagged: true, Action: "block", HighestCategory: "sexual/minors", HighestScore: 0.89}
		if reason == "severe" {
			l.HighestScore = 0.95
		}
		priorHits := 1
		if reason == "cumulative" {
			priorHits = 2
		}
		for n := 0; n < priorHits; n++ {
			_, err := repo.RecordKeyViolation(ctx, cfg, &l, false)
			require.NoError(t, err)
			require.False(t, l.AutoBanned)
			if reason != "burst" {
				_, err = integrationDB.ExecContext(ctx, "UPDATE content_moderation_logs SET created_at=NOW()-INTERVAL '2 hours' WHERE id=$1", l.ID)
				require.NoError(t, err)
			}
		}
		key, err := repo.RecordKeyViolation(ctx, cfg, &l, false)
		require.NoError(t, err)
		require.Equal(t, k.Key, key)
		stats, err := repo.ModerationKeyStats(ctx, user.ID, cfg)
		require.NoError(t, err)
		require.Equal(t, reason, stats[i].BanReason)
		require.NotNil(t, stats[i].BannedAt)
		if i < 2 {
			require.Equal(t, "api_key", l.AutoBannedScope)
		} else {
			require.Equal(t, "user", l.AutoBannedScope)
		}
		keys := NewAPIKeyRepository(client, integrationDB)
		require.Error(t, keys.Update(ctx, k, service.APIKeyUpdateFields{Status: true}))
		restored, err := repo.UnbanModeratedKey(ctx, k.ID)
		require.NoError(t, err)
		require.Equal(t, k.Key, restored)
		_, err = repo.UnbanModeratedKey(ctx, k.ID)
		require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	}
	updated, err := client.User.Get(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, service.StatusDisabled, updated.Status)
}

func TestModerationKeyDeduplicatesObserveAndUpstream(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash"})
	k := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: uuid.NewString()})
	repo := NewContentModerationRepository(integrationDB)
	cfg := &service.ContentModerationConfig{AutoBanEnabled: true, BanThreshold: 3, ViolationWindowHours: 48, BurstWindowMinutes: 10, BurstBanThreshold: 3, SevereBanThreshold: 2, MultiKeyEscalationThreshold: 3}
	for i, actions := range [][]string{{"upstream_block", "observe"}, {"observe", "upstream_block"}} {
		id := uuid.NewString()
		for _, action := range actions {
			l := &service.ContentModerationLog{PenaltyID: id, RequestID: "same-client-id", UserID: &user.ID, APIKeyID: &k.ID, Flagged: true, Action: action}
			if action == "observe" {
				l.HighestCategory = "sexual/minors"
				l.HighestScore = 0.97
			}
			_, err := repo.RecordKeyViolation(ctx, cfg, l, false)
			require.NoError(t, err)
			if i == 0 {
				require.False(t, l.AutoBanned)
				require.Equal(t, 1, l.ViolationCount)
			}
		}
		stats, err := repo.ModerationKeyStats(ctx, user.ID, cfg)
		require.NoError(t, err)
		require.Len(t, stats, 1)
		if i == 0 {
			require.Equal(t, 1, stats[0].BurstCount)
			require.Equal(t, 1, stats[0].SevereCount)
		} else {
			require.Equal(t, "severe", stats[0].BanReason)
			require.Zero(t, stats[0].ViolationCount)
		}
		n, _, err := repo.CountFlaggedByUserSince(ctx, user.ID, time.Now().Add(-time.Hour), false, "")
		require.NoError(t, err)
		require.Equal(t, i+1, n)
	}
}

func TestContentModerationUserPenaltyAcrossBan(t *testing.T) {
	ctx := context.Background()
	user := mustCreateUser(t, testEntClient(t), &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash"})
	repo := NewContentModerationRepository(integrationDB)
	since := time.Now().Add(-time.Hour)
	id := uuid.NewString()
	ban := &service.ContentModerationLog{UserID: &user.ID, PenaltyID: id, Flagged: true, Action: "upstream_block", AutoBanned: true, AutoBannedScope: "user"}
	require.NoError(t, repo.CreateLog(ctx, ban))
	count, seen, err := repo.CountFlaggedByUserSince(ctx, user.ID, since, false, id)
	require.NoError(t, err)
	require.True(t, seen)
	require.Zero(t, count)
	require.NoError(t, repo.CreateLog(ctx, &service.ContentModerationLog{UserID: &user.ID, PenaltyID: id, Flagged: true, Action: "observe"}))
	count, seen, err = repo.CountFlaggedByUserSince(ctx, user.ID, since, false, uuid.NewString())
	require.NoError(t, err)
	require.False(t, seen)
	require.Zero(t, count)
	for i := 0; i < 2; i++ {
		require.NoError(t, repo.CreateLog(ctx, &service.ContentModerationLog{UserID: &user.ID, Flagged: true, Action: "block"}))
	}
	count, seen, err = repo.CountFlaggedByUserSince(ctx, user.ID, since, false, "")
	require.NoError(t, err)
	require.False(t, seen)
	require.Equal(t, 2, count)
}
