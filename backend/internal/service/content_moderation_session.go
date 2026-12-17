package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

const defaultSessionCooldownTTL = 3600

func (cfg *ContentModerationConfig) validSessionCooldownTTL() bool {
	return cfg.SessionCooldownTTLSeconds >= 1 && cfg.SessionCooldownTTLSeconds <= 86400
}

func moderationSessionKey(apiKeyID int64, header string, body []byte) string {
	if apiKeyID <= 0 {
		return ""
	}
	key := func(raw string) string {
		digest := sha256.Sum256([]byte(raw))
		return strconv.FormatInt(apiKeyID, 10) + ":" + hex.EncodeToString(digest[:])
	}
	if header = strings.TrimSpace(header); header != "" {
		return key("id:" + header)
	}
	payload := openAIRequestPayloadView(body)
	for _, field := range []string{"session_id", "conversation_id", "conversation.id", "conversation", "previous_response_id"} {
		value := payload.Get(field)
		if value.Type == gjson.String && strings.TrimSpace(value.Str) != "" {
			return key("id:" + strings.TrimSpace(value.Str))
		}
	}
	if parsed := ParseMetadataUserID(payload.Get("metadata.user_id").Str); parsed != nil {
		if session := strings.TrimSpace(parsed.SessionID); session != "" {
			return key("id:" + session)
		}
	}
	// 缓存键可能由整个应用共享，只用于区分首条文本相同的对话。
	if text := firstModerationUserText(payload); text != "" {
		if cache := strings.TrimSpace(payload.Get("prompt_cache_key").Str); cache != "" {
			return key("cache:" + strconv.Itoa(len(cache)) + ":" + cache + text)
		}
		return key("user:" + text)
	}
	return ""
}

// 只采用首轮用户文本，排除公共系统提示、工具返回值和客户端注入的提醒。
func firstModerationUserText(payload gjson.Result) string {
	items := payload.Get("messages")
	if !items.Exists() {
		items = payload.Get("input")
	}
	if !items.Exists() {
		items = payload.Get("contents")
	}
	if items.Type == gjson.String {
		return moderationUserText(items)
	}
	var text string
	items.ForEach(func(_, item gjson.Result) bool {
		if item.Get("role").Str != "user" {
			return true
		}
		content := item.Get("content")
		if !content.Exists() {
			content = item.Get("parts")
		}
		text = moderationUserText(content)
		return text == ""
	})
	return text
}

func moderationUserText(content gjson.Result) string {
	if !content.IsArray() && content.Type != gjson.String {
		return ""
	}
	var parts []string
	content.ForEach(func(_, part gjson.Result) bool {
		if part.IsObject() {
			switch part.Get("type").Str {
			case "", "input_text", "text":
				part = part.Get("text")
			default:
				return true
			}
		}
		if text := strings.TrimSpace(part.Str); text != "" && !isAnthropicSystemReminderText(text) {
			parts = append(parts, text)
		}
		return true
	})
	return strings.Join(parts, "\n")
}

func (s *ContentModerationService) checkSessionCooldown(ctx context.Context, input ContentModerationCheckInput, cfg *ContentModerationConfig, key string) *ContentModerationDecision {
	hit, err := s.hashCache.SessionCoolingDown(ctx, key)
	if err != nil {
		slog.Warn("content_moderation.session_read_failed", "error", err)
		return nil
	}
	if !hit {
		return nil
	}
	s.recordPreBlockSyncMetric(0, ContentModerationActionSessionBlock)
	input.TraceID = ModerationTraceID(ctx, input.TraceID, input.RequestID)
	log := s.buildLog(input, cfg, ContentModerationActionSessionBlock, true, "session", 1, map[string]float64{"session": 1}, "", nil, nil, "")
	s.enqueueRecord(input, cfg, log, "", false, false)
	return &ContentModerationDecision{Blocked: true, Flagged: true, Message: cfg.BlockMessage, StatusCode: cfg.BlockStatus, Action: ContentModerationActionSessionBlock}
}

func (s *ContentModerationService) startSessionCooldown(ctx context.Context, cfg *ContentModerationConfig, key string) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 500*time.Millisecond)
	defer cancel()
	if err := s.hashCache.StartSessionCooldown(writeCtx, key, time.Duration(cfg.SessionCooldownTTLSeconds)*time.Second); err != nil {
		slog.Warn("content_moderation.session_write_failed", "error", err)
	}
}

// 上游拒绝独立于本地审核采样，在异步留证前同步生效。
func (s *ContentModerationService) CooldownUpstreamSession(ctx context.Context, input ContentModerationCheckInput) {
	if s == nil || s.hashCache == nil {
		return
	}
	snapshot, err := s.loadRuntimeSnapshot(ctx)
	if err != nil || !snapshot.riskControlEnabled || !snapshot.config.SessionCooldownEnabled || snapshot.isAccountExcluded(input.AccountID) || snapshot.upstreamLogOnly(input.UserID, input.GroupID, input.Model) {
		return
	}
	if key := moderationSessionKey(input.APIKeyID, input.ClientSessionID, input.Body); key != "" {
		s.startSessionCooldown(ctx, snapshot.config, key)
	}
}
