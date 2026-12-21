package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

// ConfirmationTemplate stores one language atomically. No URLs, markup or actions.
type ConfirmationTemplate map[string]ConfirmationState

type ConfirmationState struct {
	Title  string `json:"title"`
	Body   string `json:"body"`
	Hint   string `json:"hint"`
	Button string `json:"button"`
	Layout string `json:"layout"`
	Style  string `json:"style"`
}

func defaultConfirmationTemplate(locale string) ConfirmationTemplate {
	if locale == "en" {
		return ConfirmationTemplate{
			"confirm": {"Confirm notification email", "You’ve been invited to receive account notifications at this address.", "If you don’t want to receive notifications, close this page.", "Confirm email", "left", "card"},
			"success": {"Email confirmed", "This address will receive account notifications.", "You can close this page.", "", "left", "card"},
			"expired": {"Invitation unavailable", "The link is incomplete, expired or already used.", "Ask the sender for a new invitation if needed.", "", "left", "card"},
			"retry":   {"Couldn’t confirm email", "Please try again in a moment.", "If the problem persists, reopen the link in the email.", "Try again", "left", "card"},
		}
	}
	return ConfirmationTemplate{
		"confirm": {"确认通知邮箱", "有人邀请您通过此邮箱接收账户通知。", "如不想接收通知，请关闭此页。", "确认接收", "left", "card"},
		"success": {"通知邮箱已确认", "此邮箱将接收账户通知。", "现在可以关闭此页。", "", "left", "card"},
		"expired": {"邀请已失效", "链接不完整、已过期或已使用。", "如仍需确认，请联系邀请人重新发送。", "", "left", "card"},
		"retry":   {"暂时无法确认", "请稍后重试。", "如仍未成功，请重新打开邮件中的链接。", "重试", "left", "card"},
	}
}

func (page ConfirmationTemplate) Valid() bool {
	if len(page) != 4 {
		return false
	}
	for _, state := range []string{"confirm", "success", "expired", "retry"} {
		item := page[state]
		if item.Layout != "left" && item.Layout != "center" || item.Style != "card" && item.Style != "plain" {
			return false
		}
		if strings.TrimSpace(item.Title) == "" || strings.TrimSpace(item.Body) == "" || utf8.RuneCountInString(item.Title) > 100 || utf8.RuneCountInString(item.Body) > 600 || utf8.RuneCountInString(item.Hint) > 300 || utf8.RuneCountInString(item.Button) > 48 {
			return false
		}
		if state == "confirm" || state == "retry" {
			if strings.TrimSpace(item.Button) == "" {
				return false
			}
		} else if item.Button != "" {
			return false
		}
	}
	return true
}

const confirmationKeyPrefix = "notification_confirmation_page:"

func (s *NotificationEmailService) ConfirmationTemplate(ctx context.Context, locale string) (ConfirmationTemplate, error) {
	fallback := defaultConfirmationTemplate(locale)
	if s == nil || s.settingRepo == nil {
		return fallback, ErrServiceUnavailable
	}
	key := confirmationKeyPrefix + locale
	values, err := s.settingRepo.GetMultiple(ctx, []string{key})
	if err != nil {
		return fallback, err
	}
	var page ConfirmationTemplate
	if json.Unmarshal([]byte(values[key]), &page) != nil || !page.Valid() {
		return fallback, nil
	}
	return page, nil
}

func (s *NotificationEmailService) SaveConfirmationTemplate(ctx context.Context, locale string, page ConfirmationTemplate) error {
	if !page.Valid() {
		return errors.New("invalid confirmation template")
	}
	payload, err := json.Marshal(page)
	if err != nil {
		return err
	}
	return s.settingRepo.Set(ctx, confirmationKeyPrefix+locale, string(payload))
}

func (s *NotificationEmailService) RestoreConfirmationTemplate(ctx context.Context, locale string) (ConfirmationTemplate, error) {
	err := s.settingRepo.Delete(ctx, confirmationKeyPrefix+locale)
	if errors.Is(err, ErrSettingNotFound) {
		err = nil
	}
	return defaultConfirmationTemplate(locale), err
}
