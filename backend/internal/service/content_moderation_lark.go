package service

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// 封禁写入成功后只快照通知字段，避免异步读取仍在回填的审计日志。
func (s *ContentModerationService) notifyModerationBan(log *ContentModerationLog, reason string) {
	if s.larkService == nil || s.settingRepo == nil {
		return
	}
	message := moderationBanMessage(log, reason, time.Now())
	go func() {
		defer func() {
			if recover() != nil {
				// 不记录 panic 值，避免下游错误携带 Webhook 或用户数据。
				slog.Warn("content_moderation.lark_notification_panicked")
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), larkHTTPTimeout)
		defer cancel()
		s.sendModerationBan(ctx, message)
	}()
}

func (s *ContentModerationService) sendModerationBan(ctx context.Context, message string) {
	cfg, err := readOpsLarkNotificationConfig(ctx, s.settingRepo)
	if err != nil {
		slog.Warn("content_moderation.lark_config_failed")
		return
	}
	if !cfg.Enabled || !cfg.Alert.Enabled {
		return
	}
	switch cfg.Mode {
	case "app":
		if cfg.AppID == "" || cfg.AppSecret == "" || cfg.ReceiveID == "" {
			return
		}
	case "webhook":
		if cfg.WebhookURL == "" {
			return
		}
	default:
		return
	}
	text := fmt.Sprintf("【风控自动封禁】%s\n%s", moderationAlertField(s.siteName(ctx)), message)
	if err := s.larkService.sendText(ctx, cfg, text); err != nil {
		// 飞书错误可能包含 Webhook 地址或响应正文。
		slog.Warn("content_moderation.lark_send_failed", "mode", cfg.Mode, "context_error", ctx.Err())
	}
}

func moderationAlertField(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	if value == "" {
		return "—"
	}
	return trimRunes(value, 256)
}

func moderationBanMessage(log *ContentModerationLog, reason string, now time.Time) string {
	scope := "用户"
	if log.AutoBannedScope == "api_key" {
		scope = "API Key"
	}
	key := "—"
	if log.APIKeyID != nil && *log.APIKeyID > 0 {
		key = fmt.Sprintf("%s（ID %d）", moderationAlertField(log.APIKeyName), *log.APIKeyID)
	}
	beijing := now.In(time.FixedZone("UTC+8", 8*60*60))
	return fmt.Sprintf("封禁范围：%s\n封禁原因：%s\n用户：%s（ID %d）\nAPI Key：%s\n模型：%s\naction：%s\ntrace_id：%s\n窗口内违规次数：%d\n触发时间：%s（北京时间 UTC+8）",
		scope, reason, moderationAlertField(log.UserEmail), *log.UserID, key, moderationAlertField(log.Model), moderationAlertField(log.Action), moderationAlertField(log.TraceID), log.ViolationCount, beijing.Format(time.DateTime))
}
