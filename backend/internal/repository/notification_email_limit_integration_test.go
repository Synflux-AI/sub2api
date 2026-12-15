//go:build integration

package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func notificationLimitSettings(t *testing.T) *service.SettingService {
	t.Helper()
	repo := NewSettingRepository(integrationEntClient)
	key := service.SettingKeyNotificationEmailLimit
	original, err := repo.GetValue(t.Context(), key)
	if err != nil {
		require.ErrorIs(t, err, service.ErrSettingNotFound)
	}
	require.NoError(t, repo.Delete(t.Context(), key))
	t.Cleanup(func() {
		if err == nil {
			require.NoError(t, repo.Set(context.Background(), key, original))
		} else {
			require.NoError(t, repo.Delete(context.Background(), key))
		}
	})
	return service.NewSettingService(repo, nil)
}

func TestNotificationEmailDynamicLimit(t *testing.T) {
	ctx := t.Context()
	settings := notificationLimitSettings(t)
	repo := NewNotificationEmailRepository(integrationDB)
	userID, primary := notificationTestUser(t, "[]")
	list := func(limit, used int) *service.NotificationEmailList {
		t.Helper()
		result, err := repo.NotificationEmails(ctx, userID)
		require.NoError(t, err)
		require.Equal(t, limit, result.Limit)
		require.Equal(t, used, result.Used)
		require.Equal(t, max(0, limit-used), result.Remaining)
		require.Len(t, result.Items, used)
		require.Equal(t, primary, result.PrimaryEmail)
		return result
	}
	require.False(t, list(2, 0).WriteEnabled)
	enableNotificationWrites(t)
	require.True(t, list(2, 0).WriteEnabled)
	_, _, err := repo.Request(ctx, userID, primary)
	require.ErrorIs(t, err, errNotificationAddress)
	first, second := uuid.NewString()+"@example.com", uuid.NewString()+"@example.com"
	request, secret, err := repo.Request(ctx, userID, first)
	require.NoError(t, err)
	pending := list(2, 1).Items[0]
	require.True(t, pending.Pending)
	require.False(t, pending.Saved)
	require.NotNil(t, pending.ExpiresAt)
	require.False(t, pending.Verified)
	_, err = repo.ReserveNotificationCode(ctx, userID, second, "123456", time.Minute)
	require.NoError(t, err)
	list(2, 2)
	require.NoError(t, settings.SetNotificationEmailLimit(ctx, 0))
	list(0, 2)
	_, err = repo.Confirm(ctx, request, secret)
	require.ErrorIs(t, err, errNotificationLimit)
	require.ErrorIs(t, repo.VerifyNotificationCode(ctx, userID, second, "123456", 5), errNotificationLimit)
	_, _, err = repo.Request(ctx, userID, uuid.NewString()+"@example.com")
	require.ErrorIs(t, err, errNotificationLimit)
	_, err = repo.ReserveNotificationCode(ctx, userID, uuid.NewString()+"@example.com", "123456", time.Minute)
	require.ErrorIs(t, err, errNotificationLimit)
	require.NoError(t, settings.SetNotificationEmailLimit(ctx, 1))
	_, err = repo.Confirm(ctx, request, secret)
	require.NoError(t, err)
	require.ErrorIs(t, repo.VerifyNotificationCode(ctx, userID, second, "123456", 5), errNotificationLimit)
	require.NoError(t, settings.SetNotificationEmailLimit(ctx, 2))
	require.NoError(t, repo.VerifyNotificationCode(ctx, userID, second, "123456", 5))
	require.NoError(t, settings.SetNotificationEmailLimit(ctx, 0))
	for _, entry := range list(0, 2).Items {
		require.True(t, entry.Saved)
		require.True(t, entry.Verified)
		require.False(t, entry.Disabled || entry.Pending)
	}
	require.NoError(t, repo.Toggle(ctx, userID, first, true))
	require.NoError(t, repo.Toggle(ctx, userID, first, false))
	require.NoError(t, repo.Remove(ctx, userID, second))
	list(0, 1)
	require.NoError(t, settings.SetNotificationEmailLimit(ctx, 10))
	list(10, 1)
	for _, limit := range []int{-1, 11} {
		require.Error(t, settings.SetNotificationEmailLimit(ctx, limit))
		list(10, 1)
	}
}

func TestNotificationEmailTenConcurrentSlots(t *testing.T) {
	ctx := t.Context()
	settings := notificationLimitSettings(t)
	require.NoError(t, settings.SetNotificationEmailLimit(ctx, 10))
	enableNotificationWrites(t)
	userID, _ := notificationTestUser(t, "[]")
	repo := NewNotificationEmailRepository(integrationDB)
	var workers sync.WaitGroup
	results := make([]error, 24)
	for index := range results {
		workers.Go(func() {
			address := uuid.NewString() + "@example.com"
			if index%2 == 0 {
				_, _, results[index] = repo.Request(ctx, userID, address)
			} else {
				_, results[index] = repo.ReserveNotificationCode(ctx, userID, address, "123456", time.Minute)
			}
		})
	}
	workers.Wait()
	successes := 0
	for _, err := range results {
		if err == nil {
			successes++
		} else {
			require.ErrorIs(t, err, errNotificationLimit)
		}
	}
	require.Equal(t, 10, successes)
	_, err := integrationDB.ExecContext(ctx, `UPDATE notification_email_requests SET expires_at=clock_timestamp() WHERE user_id=$1 AND email=(SELECT min(email) FROM notification_email_requests WHERE user_id=$1)`, userID)
	require.NoError(t, err)
	list, err := repo.NotificationEmails(ctx, userID)
	require.NoError(t, err)
	require.Equal(t, 9, list.Used)
	require.Equal(t, 1, list.Remaining)
	_, _, err = repo.Request(ctx, userID, uuid.NewString()+"@example.com")
	require.NoError(t, err)
}

func TestNotificationEmailConfigSerialization(t *testing.T) {
	ctx := t.Context()
	settings := notificationLimitSettings(t)
	require.NoError(t, settings.SetNotificationEmailLimit(ctx, 2))
	tx := testTx(t)
	limit, err := lockNotificationLimit(ctx, tx)
	require.NoError(t, err)
	require.Equal(t, 2, limit)
	probe := testTx(t)
	_, err = probe.ExecContext(ctx, `SELECT value FROM settings WHERE key=$1 FOR UPDATE NOWAIT`, service.SettingKeyNotificationEmailLimit)
	require.ErrorContains(t, err, "could not obtain lock")
	require.NoError(t, tx.Commit())
	require.NoError(t, settings.SetNotificationEmailLimit(ctx, 0))
	fresh := testTx(t)
	limit, err = lockNotificationLimit(ctx, fresh)
	require.NoError(t, err)
	require.Zero(t, limit)
}

func TestNotificationEmailListNonEmailSignup(t *testing.T) {
	ctx := t.Context()
	settings := notificationLimitSettings(t)
	require.NoError(t, settings.SetNotificationEmailLimit(ctx, 1))
	enableNotificationWrites(t)
	userID, login := notificationTestUser(t, "[]")
	_, err := integrationDB.ExecContext(ctx, `UPDATE users SET signup_source='oidc' WHERE id=$1`, userID)
	require.NoError(t, err)
	repo := NewNotificationEmailRepository(integrationDB)
	request, secret, err := repo.Request(ctx, userID, login)
	require.NoError(t, err)
	list, err := repo.NotificationEmails(ctx, userID)
	require.NoError(t, err)
	require.Empty(t, list.PrimaryEmail)
	require.Equal(t, 1, list.Used)
	require.False(t, list.Items[0].Verified)
	_, err = repo.Confirm(ctx, request, secret)
	require.NoError(t, err)
	list, err = repo.NotificationEmails(ctx, userID)
	require.NoError(t, err)
	require.True(t, list.Items[0].Verified)
	require.Equal(t, login, list.Items[0].Email)
}
