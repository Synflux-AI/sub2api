//go:build integration

package repository

import (
	"context"
	"testing"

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
		_, err := repo.RecordKeyViolation(ctx, cfg, &l, false)
		require.NoError(t, err)
		require.False(t, l.AutoBanned)
		if reason == "cumulative" {
			_, err = integrationDB.ExecContext(ctx, "UPDATE content_moderation_logs SET created_at=NOW()-INTERVAL '2 hours' WHERE id=$1", l.ID)
			require.NoError(t, err)
			_, err = repo.RecordKeyViolation(ctx, cfg, &l, false)
			require.NoError(t, err)
			require.False(t, l.AutoBanned)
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
