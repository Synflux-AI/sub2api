//go:build integration

package repository

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func enableNotificationWrites(t *testing.T) {
	t.Helper()
	var active bool
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `UPDATE notification_email_cutover SET enabled=true WHERE NOT enabled RETURNING enabled`).Scan(&active))
	require.True(t, active)
	t.Cleanup(func() {
		_, err := integrationDB.ExecContext(context.Background(), `UPDATE notification_email_cutover SET enabled=false`)
		require.NoError(t, err)
	})
}

func notificationTestUser(t *testing.T, raw string) (int64, string) {
	t.Helper()
	primary := uuid.NewString() + "@example.com"
	var userID int64
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `INSERT INTO users(email,password_hash,balance_notify_extra_emails)
		VALUES ($1,'test',$2) RETURNING id`, primary, raw).Scan(&userID))
	t.Cleanup(func() {
		_, err := integrationDB.ExecContext(context.Background(), `DELETE FROM users WHERE id=$1`, userID)
		require.NoError(t, err)
	})
	return userID, primary
}

func TestNotificationEmailBackfillAndLegacyWrites(t *testing.T) {
	userID, primary := notificationTestUser(t, `[]`)
	tx := testTx(t)
	ctx := t.Context()
	raw := fmt.Sprintf(`[{"email":"%s","verified":true},
		{"email":" ONE@example.com ","verified":true,"disabled":true},
		{"email":"one@example.com","verified":false,"disabled":false},
		{"email":"two@example.com","verified":true},
		{"email":"three@example.com","verified":false}]`, primary)
	_, err := tx.ExecContext(ctx, `UPDATE users SET balance_notify_extra_emails=$2 WHERE id=$1`, userID, raw)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `DELETE FROM user_notification_emails WHERE user_id=$1`, userID)
	require.NoError(t, err)
	migration, err := migrations.FS.ReadFile("261_backfill_notification_emails.sql")
	require.NoError(t, err)
	for range 2 {
		_, err = tx.ExecContext(ctx, string(migration))
		require.NoError(t, err)
	}
	var original string
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT balance_notify_extra_emails FROM users WHERE id=$1`, userID).Scan(&original))
	require.Equal(t, raw, original)
	check := func(expected ...service.NotifyEmailEntry) {
		t.Helper()
		rows, err := tx.QueryContext(ctx, `SELECT email, verified, disabled FROM user_notification_emails WHERE user_id=$1`, userID)
		require.NoError(t, err)
		defer rows.Close()
		var actual []service.NotifyEmailEntry
		for rows.Next() {
			var entry service.NotifyEmailEntry
			require.NoError(t, rows.Scan(&entry.Email, &entry.Verified, &entry.Disabled))
			actual = append(actual, entry)
		}
		require.NoError(t, rows.Err())
		require.ElementsMatch(t, expected, actual)
	}
	check(service.NotifyEmailEntry{Email: "one@example.com", Verified: true, Disabled: true},
		service.NotifyEmailEntry{Email: "two@example.com", Verified: true}, service.NotifyEmailEntry{Email: "three@example.com"})
	_, err = tx.ExecContext(ctx, `UPDATE users SET email='two@example.com' WHERE id=$1`, userID)
	require.NoError(t, err)
	check(service.NotifyEmailEntry{Email: "one@example.com", Verified: true, Disabled: true},
		service.NotifyEmailEntry{Email: primary, Verified: true}, service.NotifyEmailEntry{Email: "three@example.com"})
	_, err = tx.ExecContext(ctx, `UPDATE users SET balance_notify_extra_emails='["old@example.com"]' WHERE id=$1`, userID)
	require.NoError(t, err)
	check(service.NotifyEmailEntry{Email: "old@example.com"})
	for _, invalid := range []string{`[]`, `broken`, `null`, `{"email":"bad@example.com"}`, `[{"email":"one@example.com","verified":true},"bad"]`} {
		_, err = tx.ExecContext(ctx, `UPDATE users SET balance_notify_extra_emails=$2 WHERE id=$1`, userID, invalid)
		require.NoError(t, err)
		check()
	}
}

func TestNotificationEmailConfirmation(t *testing.T) {
	enableNotificationWrites(t)
	ctx := t.Context()
	repo := NewNotificationEmailRepository(integrationDB)
	userID, primary := notificationTestUser(t, `[]`)
	_, _, err := repo.Request(ctx, userID, " "+primary+" ")
	require.ErrorIs(t, err, errNotificationAddress)
	email := uuid.NewString() + "@example.com"
	request, secret, err := repo.Request(ctx, userID, " "+email+" ")
	require.NoError(t, err)
	var digest []byte
	var raw string
	var validTTL bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT token_digest,balance_notify_extra_emails,
		expires_at BETWEEN clock_timestamp()+interval '23 hours 59 minutes' AND clock_timestamp()+interval '24 hours'
		FROM notification_email_requests JOIN users ON users.id=user_id WHERE request_id=$1`, request).Scan(&digest, &raw, &validTTL))
	require.True(t, validTTL)
	require.Equal(t, "[]", raw)
	want := confirmationDigest(userID, email, request, secret)
	require.Equal(t, want[:], digest)
	_, err = repo.Confirm(ctx, request, "wrong")
	require.ErrorIs(t, err, errNotificationToken)
	_, _, err = repo.Request(ctx, userID, email)
	require.ErrorIs(t, err, errNotificationRate)
	advanceNotificationCooldown(t, email)
	replacement, nextSecret, err := repo.Request(ctx, userID, email)
	require.NoError(t, err)
	_, err = repo.Confirm(ctx, request, secret)
	require.ErrorIs(t, err, errNotificationToken)
	_, err = repo.Confirm(ctx, replacement, secret)
	require.ErrorIs(t, err, errNotificationToken)
	confirmed, err := repo.Confirm(ctx, replacement, nextSecret)
	require.NoError(t, err)
	require.Equal(t, userID, confirmed)
	_, err = repo.Confirm(ctx, replacement, nextSecret)
	require.ErrorIs(t, err, errNotificationToken)
	require.NoError(t, repo.Toggle(ctx, userID, email, true))
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance_notify_extra_emails FROM users WHERE id=$1`, userID).Scan(&raw))
	require.Equal(t, []service.NotifyEmailEntry{{Email: email, Verified: true, Disabled: true}}, service.ParseNotifyEmails(raw))
	require.NoError(t, repo.Remove(ctx, userID, email))
}

func advanceNotificationCooldown(t *testing.T, email string) {
	t.Helper()
	digest := sha256.Sum256([]byte(email))
	_, err := integrationDB.ExecContext(t.Context(), `UPDATE notification_email_send_limits SET last_sent_at=clock_timestamp()-interval '61 seconds' WHERE address_digest=$1`, digest[:])
	require.NoError(t, err)
}

func TestNotificationEmailAddressLimit(t *testing.T) {
	enableNotificationWrites(t)
	ctx := t.Context()
	repo := NewNotificationEmailRepository(integrationDB)
	first, _ := notificationTestUser(t, `[]`)
	second, _ := notificationTestUser(t, `[]`)
	email := uuid.NewString() + "@example.com"
	request, secret, err := repo.Request(ctx, first, email)
	require.NoError(t, err)
	require.NoError(t, repo.Remove(ctx, first, email))
	_, err = repo.Confirm(ctx, request, secret)
	require.ErrorIs(t, err, errNotificationToken)
	_, _, err = repo.Request(ctx, second, email)
	require.ErrorIs(t, err, errNotificationRate)
	digest := sha256.Sum256([]byte(email))
	_, err = integrationDB.ExecContext(ctx, `UPDATE notification_email_send_limits SET sent_count=5 WHERE address_digest=$1`, digest[:])
	require.NoError(t, err)
	advanceNotificationCooldown(t, email)
	var sameDay bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT (last_sent_at AT TIME ZONE 'UTC')::date=(clock_timestamp() AT TIME ZONE 'UTC')::date FROM notification_email_send_limits WHERE address_digest=$1`, digest[:]).Scan(&sameDay))
	if sameDay {
		_, _, err = repo.Request(ctx, second, email)
		require.ErrorIs(t, err, errNotificationRate)
	}
	_, err = integrationDB.ExecContext(ctx, `UPDATE notification_email_send_limits SET last_sent_at=clock_timestamp()-interval '25 hours' WHERE address_digest=$1`, digest[:])
	require.NoError(t, err)
	_, _, err = repo.Request(ctx, second, email)
	require.NoError(t, err)
}

func TestNotificationEmailConcurrentSlots(t *testing.T) {
	enableNotificationWrites(t)
	ctx := t.Context()
	repo := NewNotificationEmailRepository(integrationDB)
	userID, _ := notificationTestUser(t, `[]`)
	request, secret, err := repo.Request(ctx, userID, uuid.NewString()+"@example.com")
	require.NoError(t, err)
	var workers sync.WaitGroup
	results := make([]error, 12)
	for index := range results {
		workers.Go(func() {
			email := uuid.NewString() + "@example.com"
			if index%2 == 0 {
				_, results[index] = repo.ReserveNotificationCode(ctx, userID, email, "123456", time.Minute)
			} else {
				_, _, results[index] = repo.Request(ctx, userID, email)
			}
		})
	}
	workers.Wait()
	successes := 0
	for _, result := range results {
		if result == nil {
			successes++
		} else {
			require.ErrorIs(t, result, errNotificationLimit)
		}
	}
	require.Equal(t, 1, successes)
	_, err = integrationDB.ExecContext(ctx, `UPDATE notification_email_requests SET expires_at=clock_timestamp() WHERE request_id=$1`, request)
	require.NoError(t, err)
	_, err = repo.Confirm(ctx, request, secret)
	require.ErrorIs(t, err, errNotificationToken)
	_, _, err = repo.Request(ctx, userID, uuid.NewString()+"@example.com")
	require.NoError(t, err)
}

type notificationCacheSpy struct {
	service.APIKeyAuthCacheInvalidator
	ids []int64
}

func (spy *notificationCacheSpy) InvalidateAuthCacheByUserID(_ context.Context, id int64) {
	spy.ids = append(spy.ids, id)
}

func TestNotificationEmailCodeCompatibility(t *testing.T) {
	enableNotificationWrites(t)
	ctx := t.Context()
	userID, _ := notificationTestUser(t, `[]`)
	other, _ := notificationTestUser(t, `[]`)
	repo := NewNotificationEmailRepository(integrationDB)
	spy := &notificationCacheSpy{}
	users := service.NewUserService(NewUserRepository(integrationEntClient, integrationDB), nil, spy, nil)
	cache := NewEmailCache(testRedis(t))
	email := uuid.NewString() + "@example.com"
	const code = "123456"
	reserve := func() string {
		t.Helper()
		request, err := repo.ReserveNotificationCode(ctx, userID, email, code, time.Minute)
		require.NoError(t, err)
		return request
	}
	request := reserve()
	legacy, _ := cache.GetNotifyVerifyCode(ctx, email)
	require.Nil(t, legacy)
	_, err := repo.Confirm(ctx, uuid.MustParse(request), "code:"+code)
	require.ErrorIs(t, err, errNotificationToken)
	require.ErrorIs(t, users.VerifyAndAddNotifyEmail(ctx, other, email, code, cache), service.ErrInvalidVerifyCode)
	require.Empty(t, spy.ids)
	require.NoError(t, users.RemoveNotifyEmail(ctx, userID, email))
	require.NoError(t, cache.SetNotifyVerifyCode(ctx, email, &service.VerificationCodeData{Code: code}, time.Minute))
	require.ErrorIs(t, users.VerifyAndAddNotifyEmail(ctx, userID, email, code, cache), service.ErrInvalidVerifyCode)
	advanceNotificationCooldown(t, email)
	previous := reserve()
	advanceNotificationCooldown(t, email)
	_, err = repo.ReserveNotificationCode(ctx, userID, email, "654321", time.Minute)
	require.NoError(t, err)
	require.NoError(t, repo.CancelNotificationCode(ctx, userID, previous))
	require.ErrorIs(t, users.VerifyAndAddNotifyEmail(ctx, userID, email, code, cache), service.ErrInvalidVerifyCode)
	require.NoError(t, users.VerifyAndAddNotifyEmail(ctx, userID, email, "654321", cache))
	require.ErrorIs(t, users.VerifyAndAddNotifyEmail(ctx, userID, email, "654321", cache), service.ErrInvalidVerifyCode)
	require.NoError(t, users.ToggleNotifyEmail(ctx, userID, email, true))
	require.NoError(t, users.RemoveNotifyEmail(ctx, userID, email))
	require.Equal(t, []int64{userID, userID, userID, userID}, spy.ids)
	require.NoError(t, cache.SetNotifyVerifyCode(ctx, email, &service.VerificationCodeData{Code: code}, time.Minute))
	require.ErrorIs(t, users.VerifyAndAddNotifyEmail(ctx, userID, email, code, cache), service.ErrInvalidVerifyCode)
}

func TestNotificationEmailGrandfathered(t *testing.T) {
	enableNotificationWrites(t)
	ctx := t.Context()
	address := uuid.NewString() + "@example.com"
	userID, _ := notificationTestUser(t, fmt.Sprintf(`[{"email":"a@example.com","verified":true},{"email":"b@example.com","verified":true,"disabled":true},{"email":"%s","disabled":true}]`, address))
	repo := NewNotificationEmailRepository(integrationDB)
	_, _, err := repo.Request(ctx, userID, "new@example.com")
	require.ErrorIs(t, err, errNotificationLimit)
	_, err = repo.ReserveNotificationCode(ctx, userID, " "+address+" ", "123456", time.Minute)
	require.NoError(t, err)
	require.NoError(t, repo.VerifyNotificationCode(ctx, userID, address, "123456", 5))
	var count, disabled int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE disabled) FROM user_notification_emails WHERE user_id=$1 AND verified`, userID).Scan(&count, &disabled))
	require.Equal(t, 3, count)
	require.Equal(t, 2, disabled)
	require.NoError(t, repo.Remove(ctx, userID, address))
	_, _, err = repo.Request(ctx, userID, "new@example.com")
	require.ErrorIs(t, err, errNotificationLimit)
}

func TestNotificationEmailNonEmailSignup(t *testing.T) {
	ctx := t.Context()
	userID, login := notificationTestUser(t, `[]`)
	raw := fmt.Sprintf(`[{"email":"%s","verified":true,"disabled":true}]`, login)
	_, err := integrationDB.ExecContext(ctx, `UPDATE users SET signup_source='oidc',balance_notify_extra_emails=$2 WHERE id=$1`, userID, raw)
	require.NoError(t, err)
	check := func(verified, disabled bool) {
		t.Helper()
		var entry service.NotifyEmailEntry
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT email,verified,disabled FROM user_notification_emails WHERE user_id=$1`, userID).Scan(&entry.Email, &entry.Verified, &entry.Disabled))
		require.Equal(t, service.NotifyEmailEntry{Email: login, Verified: verified, Disabled: disabled}, entry)
	}
	check(true, true)
	_, err = integrationDB.ExecContext(ctx, `DELETE FROM user_notification_emails WHERE user_id=$1`, userID)
	require.NoError(t, err)
	backfill, err := migrations.FS.ReadFile("261_backfill_notification_emails.sql")
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, string(backfill))
	require.NoError(t, err)
	check(true, true)
	_, err = integrationDB.ExecContext(ctx, `UPDATE users SET signup_source='email' WHERE id=$1`, userID)
	require.NoError(t, err)
	var count int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT count(*) FROM user_notification_emails WHERE user_id=$1`, userID).Scan(&count))
	require.Zero(t, count)
	_, err = integrationDB.ExecContext(ctx, `UPDATE users SET signup_source='github',balance_notify_extra_emails=$2 WHERE id=$1`, userID, fmt.Sprintf(`[{"email":"%s"}]`, login))
	require.NoError(t, err)
	check(false, false)
	enableNotificationWrites(t)
	repo := NewNotificationEmailRepository(integrationDB)
	request, secret, err := repo.Request(ctx, userID, login)
	require.NoError(t, err)
	check(false, false)
	_, err = repo.Confirm(ctx, request, secret)
	require.NoError(t, err)
	check(true, false)
}

func TestNotificationEmailCutoverRejectsStaleWrites(t *testing.T) {
	ctx := t.Context()
	const before = `[{"email":"a@example.com","verified":true},{"email":"b@example.com","verified":true,"disabled":true}]`
	const stale = `[{"email":"a@example.com","verified":true},{"email":"b@example.com","verified":true,"disabled":false}]`
	userID, _ := notificationTestUser(t, `[{"email":"a@example.com","verified":true},{"email":"b@example.com","verified":true}]`)
	repo := NewNotificationEmailRepository(integrationDB)
	require.ErrorIs(t, repo.Remove(ctx, userID, "a@example.com"), service.ErrServiceUnavailable)
	_, err := repo.ReserveNotificationCode(ctx, userID, "extra@example.com", "123456", time.Minute)
	require.ErrorIs(t, err, service.ErrServiceUnavailable)
	_, _, err = repo.Request(ctx, userID, "extra@example.com")
	require.ErrorIs(t, err, service.ErrServiceUnavailable)
	legacy := testTx(t)
	_, err = legacy.ExecContext(ctx, `UPDATE users SET balance_notify_extra_emails=$2 WHERE id=$1`, userID, before)
	require.NoError(t, err)
	probe := testTx(t)
	_, err = probe.ExecContext(ctx, `SELECT * FROM notification_email_cutover FOR UPDATE NOWAIT`)
	require.ErrorContains(t, err, "could not obtain lock")
	require.NoError(t, legacy.Commit())
	enableNotificationWrites(t)
	assertRejected := func(raw string) {
		t.Helper()
		_, err := integrationDB.ExecContext(ctx, `UPDATE users SET balance_notify_extra_emails=$2 WHERE id=$1`, userID, raw)
		require.ErrorContains(t, err, "legacy notification email write rejected")
	}
	require.NoError(t, repo.Toggle(ctx, userID, "a@example.com", true))
	assertRejected(stale)
	require.NoError(t, repo.Remove(ctx, userID, "a@example.com"))
	assertRejected(stale)
	replacement := uuid.NewString() + "a@example.com"
	request, secret, err := repo.Request(ctx, userID, replacement)
	require.NoError(t, err)
	_, err = repo.Confirm(ctx, request, secret)
	require.NoError(t, err)
	assertRejected(stale)
	assertRejected(stale[:len(stale)-1] + `,{"email":"third@example.com","verified":true}]`)
	var raw string
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance_notify_extra_emails FROM users WHERE id=$1`, userID).Scan(&raw))
	require.Equal(t, []service.NotifyEmailEntry{
		{Email: "b@example.com", Disabled: true, Verified: true},
		{Email: replacement, Verified: true},
	}, service.ParseNotifyEmails(raw))
}

func TestNotificationEmailConcurrentRevokeAndAttempts(t *testing.T) {
	enableNotificationWrites(t)
	ctx := t.Context()
	userID, _ := notificationTestUser(t, `[]`)
	repo := NewNotificationEmailRepository(integrationDB)
	email := uuid.NewString() + "@example.com"
	_, err := repo.ReserveNotificationCode(ctx, userID, email, "123456", time.Minute)
	require.NoError(t, err)
	var workers sync.WaitGroup
	results := make([]error, 12)
	for index := range results {
		workers.Go(func() { results[index] = repo.VerifyNotificationCode(ctx, userID, email, "000000", 5) })
	}
	workers.Wait()
	invalid := 0
	for _, result := range results {
		if errors.Is(result, service.ErrInvalidVerifyCode) {
			invalid++
		} else {
			require.ErrorIs(t, result, service.ErrVerifyCodeMaxAttempts)
		}
	}
	require.Equal(t, 4, invalid)
	require.ErrorIs(t, repo.VerifyNotificationCode(ctx, userID, email, "123456", 5), service.ErrVerifyCodeMaxAttempts)
	advanceNotificationCooldown(t, email)
	_, err = repo.ReserveNotificationCode(ctx, userID, email, "654321", time.Minute)
	require.NoError(t, err)
	var removed, verified error
	workers.Go(func() { removed = repo.Remove(ctx, userID, email) })
	workers.Go(func() { verified = repo.VerifyNotificationCode(ctx, userID, email, "654321", 5) })
	workers.Wait()
	require.NoError(t, removed)
	if verified != nil {
		require.ErrorIs(t, verified, service.ErrInvalidVerifyCode)
	}
	require.ErrorIs(t, repo.VerifyNotificationCode(ctx, userID, email, "654321", 5), service.ErrInvalidVerifyCode)
	var raw string
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance_notify_extra_emails FROM users WHERE id=$1`, userID).Scan(&raw))
	require.Equal(t, "[]", raw)
}
