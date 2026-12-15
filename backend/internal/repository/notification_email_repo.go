package repository

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
)

var (
	errNotificationAddress  = infraerrors.BadRequest("INVALID_NOTIFY_EMAIL", "invalid notification email")
	errNotificationLimit    = infraerrors.BadRequest("TOO_MANY_NOTIFY_EMAILS", "additional notification email limit reached")
	errNotificationToken    = infraerrors.BadRequest("INVALID_NOTIFY_TOKEN", "invalid or expired confirmation")
	errNotificationMissing  = infraerrors.BadRequest("EMAIL_NOT_FOUND", "notification email not found")
	errNotificationVerified = infraerrors.BadRequest("EMAIL_ALREADY_VERIFIED", "notification email already verified")
	errNotificationRate     = infraerrors.TooManyRequests("NOTIFY_EMAIL_RATE_LIMIT", "try again later")
)

type NotificationEmailRepository struct {
	db *sql.DB
}

func NewNotificationEmailRepository(db *sql.DB) *NotificationEmailRepository {
	return &NotificationEmailRepository{db: db}
}

type notificationOwner struct {
	id      int64
	primary string
	entries []service.NotifyEmailEntry
}

func (repo *NotificationEmailRepository) withOwner(ctx context.Context, userID int64, change func(*sql.Tx, *notificationOwner) error) error {
	if repo.db == nil {
		return service.ErrServiceUnavailable
	}
	tx, err := repo.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	owner := notificationOwner{id: userID}
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT notification_primary_email(signup_source,email), balance_notify_extra_emails FROM users
		WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, userID).Scan(&owner.primary, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrUserNotFound
	}
	if err != nil {
		return err
	}
	var enabled bool
	if err = tx.QueryRowContext(ctx, `SELECT enabled FROM notification_email_cutover WHERE singleton FOR SHARE`).Scan(&enabled); err != nil {
		return err
	}
	if !enabled {
		return service.ErrServiceUnavailable
	}
	owner.entries = service.ParseNotifyEmails(raw)
	if len(owner.entries) == 0 && strings.TrimSpace(raw) != "[]" && strings.TrimSpace(raw) != "" {
		return errors.New("cannot safely update legacy notification emails")
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM notification_email_requests
		WHERE user_id=$1 AND expires_at <= clock_timestamp()`, userID); err != nil {
		return err
	}
	if err = change(tx, &owner); err != nil {
		return err
	}
	return tx.Commit()
}

func notificationKey(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func lockNotificationLimit(ctx context.Context, tx *sql.Tx) (int, error) {
	key := service.SettingKeyNotificationEmailLimit
	const query = `SELECT value FROM settings WHERE key=$1 FOR SHARE`
	var raw string
	err := tx.QueryRowContext(ctx, query, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES ($1,$2) ON CONFLICT (key) DO NOTHING`, key, strconv.Itoa(service.DefaultNotificationEmailLimit)); err != nil {
			return 0, err
		}
		err = tx.QueryRowContext(ctx, query, key).Scan(&raw)
	}
	if err != nil {
		return 0, err
	}
	return service.ParseNotificationEmailLimit(raw)
}

func (repo *NotificationEmailRepository) NotificationEmails(ctx context.Context, userID int64) (*service.NotificationEmailList, error) {
	if repo.db == nil {
		return nil, service.ErrServiceUnavailable
	}
	rows, err := repo.db.QueryContext(ctx, `WITH addresses AS (
		SELECT email,verified,disabled,NULL::timestamptz AS expires_at FROM user_notification_emails WHERE user_id=$1
		UNION ALL SELECT email,false,false,expires_at FROM notification_email_requests WHERE user_id=$1 AND expires_at>statement_timestamp()
	), items AS (
		SELECT email,bool_or(verified) AS verified,bool_or(disabled) AS disabled,
			bool_or(expires_at IS NULL) AS saved,max(expires_at) AS expires_at FROM addresses GROUP BY email
	)
	SELECT notification_primary_email(owner.signup_source,owner.email),cutover.enabled,coalesce(config.value,$3),
		coalesce(items.email,''),coalesce(items.verified,false),coalesce(items.disabled,false),coalesce(items.saved,false),items.expires_at
	FROM users owner CROSS JOIN notification_email_cutover cutover
	LEFT JOIN settings config ON config.key=$2 LEFT JOIN items ON true
	WHERE owner.id=$1 AND owner.deleted_at IS NULL ORDER BY items.email`, userID, service.SettingKeyNotificationEmailLimit, strconv.Itoa(service.DefaultNotificationEmailLimit))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := &service.NotificationEmailList{Items: []service.NotificationEmailItem{}}
	var raw string
	found := false
	for rows.Next() {
		found = true
		var item service.NotificationEmailItem
		if err := rows.Scan(&result.PrimaryEmail, &result.WriteEnabled, &raw, &item.Email, &item.Verified, &item.Disabled, &item.Saved, &item.ExpiresAt); err != nil {
			return nil, err
		}
		if item.Email != "" {
			item.Pending = item.ExpiresAt != nil
			result.Items = append(result.Items, item)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !found {
		return nil, service.ErrUserNotFound
	}
	result.Limit, err = service.ParseNotificationEmailLimit(raw)
	if err != nil {
		return nil, err
	}
	result.Used = len(result.Items)
	result.Remaining = max(0, result.Limit-result.Used)
	return result, nil
}

func (owner *notificationOwner) checkSlot(ctx context.Context, tx *sql.Tx, email string) error {
	parsed, err := mail.ParseAddress(email)
	if err != nil || parsed.Address != email || len(email) > 254 || notificationKey(owner.primary) == email {
		return errNotificationAddress
	}
	limit, err := lockNotificationLimit(ctx, tx)
	if err != nil {
		return err
	}
	var count, saved int
	var existing, stored, verified bool
	err = tx.QueryRowContext(ctx, `WITH occupied AS (
		SELECT email, verified,true AS stored FROM user_notification_emails WHERE user_id=$1
		UNION ALL SELECT email, false,false FROM notification_email_requests WHERE user_id=$1 AND expires_at>statement_timestamp()
	)
	SELECT count(DISTINCT email),count(*) FILTER (WHERE stored),count(*) FILTER (WHERE email=$2)>0,
		count(*) FILTER (WHERE email=$2 AND stored)>0,count(*) FILTER (WHERE email=$2 AND verified)>0 FROM occupied`, owner.id, email).Scan(&count, &saved, &existing, &stored, &verified)
	if err != nil {
		return err
	}
	if verified {
		return errNotificationVerified
	}
	if !stored && (saved >= limit || (!existing && count >= limit)) {
		return errNotificationLimit
	}
	return nil
}

func chargeNotificationSend(ctx context.Context, tx *sql.Tx, email string) error {
	digest := sha256.Sum256([]byte(email))
	result, err := tx.ExecContext(ctx, `INSERT INTO notification_email_send_limits AS limits
		(address_digest,last_sent_at,sent_count) VALUES ($1,clock_timestamp(),1)
		ON CONFLICT (address_digest) DO UPDATE SET last_sent_at=excluded.last_sent_at,
		sent_count=CASE WHEN limits.last_sent_at AT TIME ZONE 'UTC' < date_trunc('day',excluded.last_sent_at AT TIME ZONE 'UTC')
			THEN 1 ELSE limits.sent_count+1 END
		WHERE limits.last_sent_at <= excluded.last_sent_at - interval '60 seconds'
		AND (limits.sent_count < 5 OR limits.last_sent_at AT TIME ZONE 'UTC' < date_trunc('day',excluded.last_sent_at AT TIME ZONE 'UTC'))`, digest[:])
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return errNotificationRate
	}
	return err
}

func confirmationDigest(userID int64, email string, requestID uuid.UUID, secret string) [32]byte {
	return sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s\x00%s", userID, email, requestID, secret)))
}

func (repo *NotificationEmailRepository) Request(ctx context.Context, userID int64, address string) (uuid.UUID, string, error) {
	email := notificationKey(address)
	requestID := uuid.New()
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return uuid.Nil, "", err
	}
	secret := base64.RawURLEncoding.EncodeToString(random[:])
	if err := repo.reserve(ctx, userID, email, requestID, secret, service.NotificationInvitationTTL, false); err != nil {
		return uuid.Nil, "", err
	}
	return requestID, secret, nil
}

func (repo *NotificationEmailRepository) reserve(ctx context.Context, userID int64, email string, requestID uuid.UUID, secret string, ttl time.Duration, isCode bool) error {
	digest := confirmationDigest(userID, email, requestID, secret)
	return repo.withOwner(ctx, userID, func(tx *sql.Tx, owner *notificationOwner) error {
		if err := owner.checkSlot(ctx, tx, email); err != nil {
			return err
		}
		if err := chargeNotificationSend(ctx, tx, email); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO notification_email_requests
			(user_id,email,request_id,token_digest,expires_at,is_code) VALUES ($1,$2,$3,$4,clock_timestamp()+$5*interval '1 second',$6)
			ON CONFLICT (user_id,email) DO UPDATE SET request_id=excluded.request_id,
			is_code=excluded.is_code,attempts=0,token_digest=excluded.token_digest,expires_at=excluded.expires_at`, userID, email, requestID, digest[:], ttl.Seconds(), isCode)
		return err
	})
}

func (repo *NotificationEmailRepository) Confirm(ctx context.Context, requestID uuid.UUID, secret string) (int64, error) {
	if len(secret) != base64.RawURLEncoding.EncodedLen(32) {
		return 0, errNotificationToken
	}
	var userID int64
	err := repo.db.QueryRowContext(ctx, `SELECT user_id FROM notification_email_requests WHERE request_id=$1`, requestID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errNotificationToken
	}
	if err != nil {
		return 0, err
	}
	err = repo.withOwner(ctx, userID, func(tx *sql.Tx, owner *notificationOwner) error {
		var email string
		var stored []byte
		err := tx.QueryRowContext(ctx, `SELECT email,token_digest FROM notification_email_requests
			WHERE user_id=$1 AND request_id=$2 AND NOT is_code AND expires_at>clock_timestamp() FOR UPDATE`, userID, requestID).Scan(&email, &stored)
		if errors.Is(err, sql.ErrNoRows) {
			return errNotificationToken
		}
		if err != nil {
			return err
		}
		digest := confirmationDigest(userID, email, requestID, secret)
		if subtle.ConstantTimeCompare(digest[:], stored) != 1 {
			return errNotificationToken
		}
		return owner.verify(ctx, tx, email)
	})
	if err != nil {
		return 0, err
	}
	return userID, nil
}

func (owner *notificationOwner) save(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `SET LOCAL sub2api.notification_writer = 'v2'`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE users SET balance_notify_extra_emails=$2, updated_at=clock_timestamp() WHERE id=$1`,
		owner.id, service.MarshalNotifyEmails(owner.entries))
	return err
}

func (owner *notificationOwner) verify(ctx context.Context, tx *sql.Tx, email string) error {
	if err := owner.checkSlot(ctx, tx, email); err != nil {
		return err
	}
	for index, entry := range owner.entries {
		if notificationKey(entry.Email) == email {
			owner.entries[index].Verified = true
			return owner.save(ctx, tx)
		}
	}
	owner.entries = append(owner.entries, service.NotifyEmailEntry{Email: email, Verified: true})
	return owner.save(ctx, tx)
}

func (repo *NotificationEmailRepository) ReserveNotificationCode(ctx context.Context, userID int64, address, code string, ttl time.Duration) (string, error) {
	requestID := uuid.New()
	err := repo.reserve(ctx, userID, notificationKey(address), requestID, "code:"+code, ttl, true)
	return requestID.String(), err
}

func (repo *NotificationEmailRepository) CancelNotificationCode(ctx context.Context, userID int64, requestID string) error {
	_, err := repo.db.ExecContext(ctx, `DELETE FROM notification_email_requests WHERE user_id=$1 AND request_id=$2`, userID, requestID)
	return err
}

func (repo *NotificationEmailRepository) VerifyNotificationCode(ctx context.Context, userID int64, address, code string, maxAttempts int) error {
	var rejected error
	err := repo.withOwner(ctx, userID, func(tx *sql.Tx, owner *notificationOwner) error {
		email := notificationKey(address)
		var requestID uuid.UUID
		var stored []byte
		var attempts int
		err := tx.QueryRowContext(ctx, `UPDATE notification_email_requests SET attempts=least(attempts+1,$3+1)
			WHERE user_id=$1 AND email=$2 AND is_code AND expires_at>clock_timestamp()
			RETURNING request_id,token_digest,attempts`, userID, email, maxAttempts).Scan(&requestID, &stored, &attempts)
		if errors.Is(err, sql.ErrNoRows) {
			return service.ErrInvalidVerifyCode
		}
		if err != nil {
			return err
		}
		if attempts > maxAttempts {
			return service.ErrVerifyCodeMaxAttempts
		}
		digest := confirmationDigest(userID, email, requestID, "code:"+code)
		if subtle.ConstantTimeCompare(digest[:], stored) != 1 {
			rejected = service.ErrInvalidVerifyCode
			if attempts == maxAttempts {
				rejected = service.ErrVerifyCodeMaxAttempts
			}
			return nil
		}
		return owner.verify(ctx, tx, email)
	})
	if err != nil {
		return err
	}
	return rejected
}

func (repo *NotificationEmailRepository) Toggle(ctx context.Context, userID int64, address string, disabled bool) error {
	email := notificationKey(address)
	return repo.withOwner(ctx, userID, func(tx *sql.Tx, owner *notificationOwner) error {
		found := false
		for index, entry := range owner.entries {
			if notificationKey(entry.Email) == email {
				owner.entries[index].Disabled = disabled
				found = true
			}
		}
		if !found {
			return errNotificationMissing
		}
		return owner.save(ctx, tx)
	})
}

func (repo *NotificationEmailRepository) Remove(ctx context.Context, userID int64, address string) error {
	email := notificationKey(address)
	return repo.withOwner(ctx, userID, func(tx *sql.Tx, owner *notificationOwner) error {
		result, err := tx.ExecContext(ctx, `DELETE FROM notification_email_requests WHERE user_id=$1 AND email=$2`, userID, email)
		if err != nil {
			return err
		}
		kept := owner.entries[:0]
		for _, entry := range owner.entries {
			if notificationKey(entry.Email) != email {
				kept = append(kept, entry)
			}
		}
		if len(kept) == len(owner.entries) {
			removed, err := result.RowsAffected()
			if err == nil && removed == 0 {
				return errNotificationMissing
			}
			return err
		}
		owner.entries = kept
		return owner.save(ctx, tx)
	})
}
