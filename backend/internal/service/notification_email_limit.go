package service

import (
	"context"
	"errors"
	"strconv"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	SettingKeyNotificationEmailLimit = "notification_email_limit"
	DefaultNotificationEmailLimit    = 2
	MaxNotificationEmailLimit        = 10
)

func ParseNotificationEmailLimit(value string) (int, error) {
	limit, err := strconv.Atoi(value)
	if err != nil || limit < 0 || limit > MaxNotificationEmailLimit {
		return 0, ErrServiceUnavailable
	}
	return limit, nil
}

func (s *SettingService) GetNotificationEmailLimit(ctx context.Context) (int, error) {
	value, err := s.settingRepo.GetValue(ctx, SettingKeyNotificationEmailLimit)
	if errors.Is(err, ErrSettingNotFound) {
		return DefaultNotificationEmailLimit, nil
	}
	if err != nil {
		return 0, err
	}
	return ParseNotificationEmailLimit(value)
}

func (s *SettingService) SetNotificationEmailLimit(ctx context.Context, limit int) error {
	if limit < 0 || limit > MaxNotificationEmailLimit {
		return infraerrors.BadRequest("INVALID_NOTIFICATION_EMAIL_LIMIT", "limit must be an integer between 0 and 10")
	}
	return s.settingRepo.Set(ctx, SettingKeyNotificationEmailLimit, strconv.Itoa(limit))
}

type NotificationEmailItem struct {
	NotifyEmailEntry
	Saved     bool       `json:"saved"`
	Pending   bool       `json:"pending"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

type NotificationEmailList struct {
	PrimaryEmail string                  `json:"primary_email"`
	Limit        int                     `json:"limit"`
	Used         int                     `json:"used"`
	Remaining    int                     `json:"remaining"`
	WriteEnabled bool                    `json:"write_enabled"`
	Items        []NotificationEmailItem `json:"items"`
}

func (s *UserService) NotificationEmails(ctx context.Context, userID int64) (*NotificationEmailList, error) {
	reader, ok := s.userRepo.(interface {
		NotificationEmails(context.Context, int64) (*NotificationEmailList, error)
	})
	if !ok {
		return nil, ErrServiceUnavailable
	}
	return reader.NotificationEmails(ctx, userID)
}
