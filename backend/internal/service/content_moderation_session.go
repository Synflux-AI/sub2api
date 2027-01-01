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

const (
	defaultSessionCooldownTTL = 3600

	sessionCooldownMatchByHeader             = "header"
	sessionCooldownMatchByBodySession        = "body_session"
	sessionCooldownMatchByMetadataUserID     = "metadata_user_id"
	sessionCooldownMatchByPromptCacheUserTxt = "prompt_cache_user_text"
	sessionCooldownMatchByFirstUserText      = "first_user_text"

	sessionCooldownHighConfidenceScore  = 0.97
	sessionCooldownSevereMinScore       = 0.95
	sessionCooldownSevereThresholdDelta = 0.05
)

var sessionCooldownSevereCategories = map[string]struct{}{
	"sexual/minors":          {},
	"illicit/violent":        {},
	"self-harm/instructions": {},
	"violence/graphic":       {},
}

func shouldStartPreBlockSessionCooldown(cfg *ContentModerationConfig, decision *ContentModerationDecision) bool {
	if decision == nil || !decision.Blocked {
		return false
	}
	switch decision.Action {
	case ContentModerationActionKeywordBlock, ContentModerationActionHashBlock:
		return true
	case ContentModerationActionBlock:
		if len(decision.CategoryScores) == 0 {
			return decision.HighestScore >= sessionCooldownHighConfidenceScore
		}
		var thresholds map[string]float64
		if cfg != nil {
			thresholds = cfg.Thresholds
		}
		for _, category := range contentModerationCategoryOrder {
			score, ok := decision.CategoryScores[category]
			if !ok {
				continue
			}
			threshold := thresholds[category]
			if score < threshold {
				continue
			}
			if score >= sessionCooldownHighConfidenceScore {
				return true
			}
			if _, severe := sessionCooldownSevereCategories[category]; severe {
				minScore := threshold + sessionCooldownSevereThresholdDelta - 1e-9
				if minScore < sessionCooldownSevereMinScore {
					minScore = sessionCooldownSevereMinScore
				}
				if score >= minScore {
					return true
				}
			}
		}
		return false
	default:
		return false
	}
}

type SessionCooldownMetadata struct {
	SessionKey      string `json:"session_key,omitempty"`
	MatchBy         string `json:"match_by,omitempty"`
	SourceTraceID   string `json:"source_trace_id,omitempty"`
	SourceRequestID string `json:"source_request_id,omitempty"`
	SourceAction    string `json:"source_action,omitempty"`
	SourceCategory  string `json:"source_category,omitempty"`
	SourceAt        string `json:"source_at,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
}

type moderationSessionMatch struct {
	Key               string
	MatchBy           string
	ExplicitSessionID string
}

func (cfg *ContentModerationConfig) validSessionCooldownTTL() bool {
	return cfg.SessionCooldownTTLSeconds >= 1 && cfg.SessionCooldownTTLSeconds <= 86400
}

func resolveModerationSession(apiKeyID int64, header string, body []byte) moderationSessionMatch {
	if apiKeyID <= 0 {
		return moderationSessionMatch{}
	}
	key := func(raw string) string {
		digest := sha256.Sum256([]byte(raw))
		return strconv.FormatInt(apiKeyID, 10) + ":" + hex.EncodeToString(digest[:])
	}
	if header = strings.TrimSpace(header); header != "" {
		return moderationSessionMatch{
			Key:               key("id:" + header),
			MatchBy:           sessionCooldownMatchByHeader,
			ExplicitSessionID: sanitizeSessionID(header),
		}
	}
	payload := openAIRequestPayloadView(body)
	for _, field := range []string{"session_id", "conversation_id", "conversation.id", "conversation", "previous_response_id"} {
		value := payload.Get(field)
		if value.Type == gjson.String && strings.TrimSpace(value.Str) != "" {
			trimmed := strings.TrimSpace(value.Str)
			return moderationSessionMatch{
				Key:               key("id:" + trimmed),
				MatchBy:           sessionCooldownMatchByBodySession,
				ExplicitSessionID: sanitizeSessionID(trimmed),
			}
		}
	}
	if parsed := ParseMetadataUserID(payload.Get("metadata.user_id").Str); parsed != nil {
		if session := strings.TrimSpace(parsed.SessionID); session != "" {
			return moderationSessionMatch{
				Key:               key("id:" + session),
				MatchBy:           sessionCooldownMatchByMetadataUserID,
				ExplicitSessionID: sanitizeSessionID(session),
			}
		}
	}
	// 缓存键可能由整个应用共享，只用于区分首条文本相同的对话。
	if text := firstModerationUserText(payload); text != "" {
		if cache := strings.TrimSpace(payload.Get("prompt_cache_key").Str); cache != "" {
			return moderationSessionMatch{
				Key:     key("cache:" + strconv.Itoa(len(cache)) + ":" + cache + text),
				MatchBy: sessionCooldownMatchByPromptCacheUserTxt,
			}
		}
		return moderationSessionMatch{
			Key:     key("user:" + text),
			MatchBy: sessionCooldownMatchByFirstUserText,
		}
	}
	return moderationSessionMatch{}
}

func moderationSessionKey(apiKeyID int64, header string, body []byte) string {
	return resolveModerationSession(apiKeyID, header, body).Key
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

func (s *ContentModerationService) checkSessionCooldown(ctx context.Context, input ContentModerationCheckInput, cfg *ContentModerationConfig, match moderationSessionMatch) *ContentModerationDecision {
	hit, srcMeta, err := s.hashCache.SessionCoolingDown(ctx, match.Key)
	if err != nil {
		slog.Warn("content_moderation.session_read_failed", "error", err)
		return nil
	}
	if !hit {
		return nil
	}
	s.recordPreBlockSyncMetric(0, ContentModerationActionSessionBlock)
	input.TraceID = ModerationTraceID(ctx, input.TraceID, input.RequestID)
	input.sessionKey = match.Key
	cooldownMeta := &SessionCooldownMetadata{
		SessionKey: match.Key,
		MatchBy:    match.MatchBy,
		SessionID:  match.ExplicitSessionID,
	}
	if srcMeta != nil {
		cooldownMeta.SourceTraceID = srcMeta.SourceTraceID
		cooldownMeta.SourceRequestID = srcMeta.SourceRequestID
		cooldownMeta.SourceAction = srcMeta.SourceAction
		cooldownMeta.SourceCategory = srcMeta.SourceCategory
		cooldownMeta.SourceAt = srcMeta.SourceAt
		if cooldownMeta.SessionID == "" &&
			srcMeta.MatchBy != sessionCooldownMatchByPromptCacheUserTxt &&
			srcMeta.MatchBy != sessionCooldownMatchByFirstUserText {
			cooldownMeta.SessionID = sanitizeSessionID(srcMeta.SessionID)
		}
	}
	log := s.buildLog(input, cfg, ContentModerationActionSessionBlock, true, "session", 1, map[string]float64{"session": 1}, "", nil, nil, "")
	log.EngineMeta = &ContentModerationEngineMeta{SessionCooldown: cooldownMeta}
	s.enqueueRecord(input, cfg, log, "", false, false)
	return &ContentModerationDecision{Blocked: true, Flagged: true, Message: cfg.BlockMessage, StatusCode: cfg.BlockStatus, Action: ContentModerationActionSessionBlock}
}

func (s *ContentModerationService) startSessionCooldown(ctx context.Context, cfg *ContentModerationConfig, key string, meta *SessionCooldownMetadata) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 500*time.Millisecond)
	defer cancel()
	if err := s.hashCache.StartSessionCooldown(writeCtx, key, time.Duration(cfg.SessionCooldownTTLSeconds)*time.Second, meta); err != nil {
		slog.Warn("content_moderation.session_write_failed", "error", err)
	}
}

// 上游拒绝独立于本地审核采样，在异步留证前同步生效。
func (s *ContentModerationService) CooldownUpstreamSession(ctx context.Context, input ContentModerationCheckInput) string {
	if s == nil || s.hashCache == nil {
		return ""
	}
	snapshot, err := s.loadRuntimeSnapshot(ctx)
	if err != nil || !snapshot.riskControlEnabled || !snapshot.config.SessionCooldownEnabled || snapshot.isAccountExcluded(input.AccountID) || snapshot.upstreamLogOnly(input.UserID, input.GroupID, input.Model) {
		return ""
	}
	match := resolveModerationSession(input.APIKeyID, input.ClientSessionID, input.Body)
	if match.Key == "" {
		return ""
	}
	meta := &SessionCooldownMetadata{
		SessionKey:      match.Key,
		MatchBy:         match.MatchBy,
		SourceTraceID:   ModerationTraceID(ctx, input.TraceID, input.RequestID),
		SourceRequestID: input.RequestID,
		SourceAction:    "upstream_block",
		SourceCategory:  "content_policy",
		SourceAt:        s.now().UTC().Format(time.RFC3339Nano),
		SessionID:       match.ExplicitSessionID,
	}
	s.startSessionCooldown(ctx, snapshot.config, match.Key, meta)
	return match.Key
}
