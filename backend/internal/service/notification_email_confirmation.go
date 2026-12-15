package service

import (
	"context"
	"html"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

type notificationLinkStore interface {
	Request(context.Context, int64, string) (uuid.UUID, string, error)
	Confirm(context.Context, uuid.UUID, string) (int64, error)
	CancelNotificationCode(context.Context, int64, string) error
}

type notificationLinkSender interface {
	SendEmail(context.Context, string, string, string) error
}

func reserveNotificationSend(ctx context.Context, userID int64, email string, cache EmailCache) error {
	cooldownKey := NotifyVerifyCodeCooldownKey(email)
	acquired, err := cache.AcquireVerifyCodeCooldownLock(ctx, cooldownKey, verifyCodeCooldown)
	if err != nil {
		slog.Error("failed to acquire notification cooldown", "user_id", userID)
		return ErrServiceUnavailable
	}
	if !acquired {
		return ErrVerifyCodeTooFrequent
	}
	count, err := cache.IncrNotifyCodeUserRate(ctx, userID, notifyCodeUserRateWindow)
	if err != nil || count > notifyCodeUserRateLimit {
		_ = cache.ReleaseVerifyCodeCooldownLock(ctx, cooldownKey)
		if err != nil {
			return ErrServiceUnavailable
		}
		return ErrNotifyCodeUserRateLimit
	}
	return nil
}

func (s *UserService) RequestNotificationEmail(ctx context.Context, userID int64, address, base string, sender notificationLinkSender, cache EmailCache) error {
	store, ok := s.userRepo.(notificationLinkStore)
	if !ok || sender == nil || cache == nil {
		return ErrServiceUnavailable
	}
	target, err := url.Parse(strings.TrimSpace(base))
	if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.User != nil || target.RawQuery != "" || target.Fragment != "" {
		return ErrServiceUnavailable
	}
	email := strings.ToLower(strings.TrimSpace(address))
	if err := reserveNotificationSend(ctx, userID, email, cache); err != nil {
		return err
	}
	requestID, token, err := store.Request(ctx, userID, email)
	if err != nil {
		_ = cache.ReleaseVerifyCodeCooldownLock(ctx, NotifyVerifyCodeCooldownKey(email))
		return err
	}
	target = target.JoinPath("api/v1/notification-emails/confirm")
	target.Fragment = url.Values{"request_id": {requestID.String()}, "token": {token}}.Encode()
	body := "<p>有人申请将此邮箱添加为通知收件人。请在 24 小时内打开确认页，核对申请后点击确认。</p><p><a href=\"" + html.EscapeString(target.String()) + "\">查看通知邮箱申请</a></p><p>若你不希望接收通知，请忽略本邮件。</p>"
	if err := sender.SendEmail(ctx, email, "确认通知邮箱", body); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = store.CancelNotificationCode(cleanup, userID, requestID.String())
		return ErrServiceUnavailable
	}
	return nil
}

func (s *UserService) ConfirmNotificationEmail(ctx context.Context, requestID uuid.UUID, token string) error {
	store, ok := s.userRepo.(notificationLinkStore)
	if !ok {
		return ErrServiceUnavailable
	}
	userID, err := store.Confirm(ctx, requestID, token)
	if err != nil {
		return err
	}
	if s.authCacheInvalidator != nil {
		s.authCacheInvalidator.InvalidateAuthCacheByUserID(ctx, userID)
	}
	return nil
}
