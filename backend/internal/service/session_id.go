package service

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	// maxPersistedSessionIDLength bounds the persisted client session and agent
	// identifiers to the DB column width (VARCHAR(255)). Longer values are
	// rejected so distinct identifiers can never alias through truncation.
	maxPersistedSessionIDLength = 255

	openAISessionIDHeader   = "X-OpenAI-Session-Id"
	claudeCodeAgentIDHeader = "X-Claude-Code-Agent-Id"
	codexThreadIDHeader     = "Thread-Id"

	// maxCodexTurnMetadataBytes caps JSON parsing on X-Codex-Turn-Metadata (16 KiB),
	// aligned with LinkyGateway reqcontent.AgentID.
	maxCodexTurnMetadataBytes = 16 << 10
)

// clientSessionIDHeaders extends the OpenAI-compatible sticky-session signals with
// native protocol identifiers that are safe to persist but must not alter OpenAI
// scheduling behavior.
var clientSessionIDHeaders = append(
	append([]string(nil), explicitOpenAIHeaderSessionNames...),
	claudeCodeSessionHeader,
	openAISessionIDHeader,
)

// ClaudeCodeSessionIDFromHeader returns the stable Claude Code conversation
// identifier carried by X-Claude-Code-Session-Id. It is intentionally exposed
// separately from ExtractClientSessionID: callers that use it for routing must
// make that scope explicit rather than accidentally changing every protocol's
// session semantics.
func ClaudeCodeSessionIDFromHeader(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	return sanitizeSessionID(c.GetHeader(claudeCodeSessionHeader))
}

// ExtractClientSessionIDFromHeader resolves the explicit client-provided session
// identifier from request headers only (no body fallback).
func ExtractClientSessionIDFromHeader(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	for _, header := range clientSessionIDHeaders {
		if sessionID := sanitizeSessionID(c.GetHeader(header)); sessionID != "" {
			return sessionID
		}
	}
	if isGrokRequestContext(c) {
		if sessionID := sanitizeSessionID(c.GetHeader(grokConversationIDHeader)); sessionID != "" {
			return sessionID
		}
	}
	return ""
}

// ExtractClientSessionID resolves the explicit client-provided session identifier from
// request headers first, then falls back to the sanitized body-derived fallback stored
// on c.Request.Context() (prompt_cache_key for OpenAI/WS, metadata.user_id session_id
// for Anthropic). Returns "" when no valid identifier is present.
//
// This value feeds only persistence (usage_logs / ops_error_logs / batch_image_jobs).
// It does NOT affect sticky routing, account selection, request_id semantics, or
// upstream prompt caching.
func ExtractClientSessionID(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	if sessionID := ExtractClientSessionIDFromHeader(c); sessionID != "" {
		return sessionID
	}
	return ClientSessionIDFallbackFromContext(c.Request.Context())
}

// WithClientSessionIDFallbackSlot attaches a concurrency-safe atomic fallback slot
// onto ctx so subsequent WebSocket turns can update or clear session_id without
// reassigning *gin.Context.Request across goroutines. Idempotent when a slot is
// already present.
func WithClientSessionIDFallbackSlot(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if slot, ok := ctx.Value(ctxkey.SessionIDFallback).(*atomic.Pointer[string]); ok && slot != nil {
		return ctx
	}
	slot := &atomic.Pointer[string]{}
	if existing := ClientSessionIDFallbackFromContext(ctx); existing != "" {
		slot.Store(&existing)
	}
	return context.WithValue(ctx, ctxkey.SessionIDFallback, slot)
}

// EnsureClientSessionIDFallbackSlot mounts an atomic fallback slot on
// c.Request.Context() if one is not already installed. Call from single-goroutine
// request setup before starting concurrent WebSocket relay goroutines.
func EnsureClientSessionIDFallbackSlot(c *gin.Context) {
	if c == nil || c.Request == nil {
		return
	}
	if slot, ok := c.Request.Context().Value(ctxkey.SessionIDFallback).(*atomic.Pointer[string]); ok && slot != nil {
		return
	}
	c.Request = c.Request.WithContext(WithClientSessionIDFallbackSlot(c.Request.Context()))
}

// WithoutClientSessionIDFallback returns a child context that shadows any parent
// session_id fallback value or atomic slot without mutating the parent.
func WithoutClientSessionIDFallback(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return context.WithValue(ctx, ctxkey.SessionIDFallback, "")
}

// WithClientSessionIDFallback attaches a sanitized body-derived session_id fallback
// onto ctx. Empty or invalid values leave ctx unchanged.
func WithClientSessionIDFallback(ctx context.Context, raw string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if sanitized := sanitizeSessionID(raw); sanitized != "" {
		return context.WithValue(ctx, ctxkey.SessionIDFallback, sanitized)
	}
	return ctx
}

// ClientSessionIDFallbackFromContext returns the sanitized body-derived session_id
// fallback stored on ctx, or "" when absent/invalid.
func ClientSessionIDFallbackFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	switch v := ctx.Value(ctxkey.SessionIDFallback).(type) {
	case *atomic.Pointer[string]:
		if v == nil {
			return ""
		}
		if p := v.Load(); p != nil {
			return sanitizeSessionID(*p)
		}
		return ""
	case string:
		return sanitizeSessionID(v)
	default:
		return ""
	}
}

// SetClientSessionIDFallback writes a sanitized body-derived session_id fallback onto
// c.Request.Context(). When a concurrency-safe atomic slot is mounted (via
// RequestLogger or EnsureClientSessionIDFallbackSlot), it atomically stores the
// value (or nil to clear on empty/invalid input) without reassigning c.Request.
func SetClientSessionIDFallback(c *gin.Context, raw string) {
	if c == nil || c.Request == nil {
		return
	}
	sanitized := sanitizeSessionID(raw)
	if slot, ok := c.Request.Context().Value(ctxkey.SessionIDFallback).(*atomic.Pointer[string]); ok && slot != nil {
		if sanitized == "" {
			slot.Store(nil)
			return
		}
		slot.Store(&sanitized)
		return
	}
	if sanitized == "" {
		return
	}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.SessionIDFallback, sanitized))
}

// ExtractOpenAIBodySessionIDFallback extracts top-level prompt_cache_key from an
// OpenAI HTTP or Responses WebSocket event envelope payload.
func ExtractOpenAIBodySessionIDFallback(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	root := openAIRequestPayloadView(body)
	if !root.IsObject() {
		return ""
	}
	v := root.Get("prompt_cache_key")
	if v.Type != gjson.String {
		return ""
	}
	return sanitizeSessionID(v.Str)
}

// ExtractAnthropicMetadataSessionIDFallback parses metadata.user_id via
// ParseMetadataUserID and returns only the parsed session_id. Raw metadata.user_id
// is never returned as a session_id.
func ExtractAnthropicMetadataSessionIDFallback(rawUserID string) string {
	parsed := ParseMetadataUserID(rawUserID)
	if parsed == nil {
		return ""
	}
	return sanitizeSessionID(parsed.SessionID)
}

// ExtractAnthropicBodySessionIDFallback extracts metadata.user_id from an Anthropic
// JSON request body and returns only its parsed session_id.
func ExtractAnthropicBodySessionIDFallback(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	root := parseRawJSONView(body)
	if !root.IsObject() {
		return ""
	}
	v := root.Get("metadata.user_id")
	if v.Type != gjson.String {
		return ""
	}
	return ExtractAnthropicMetadataSessionIDFallback(v.Str)
}

// SetOpenAIClientSessionIDFallback populates the body-derived session_id fallback from
// prompt_cache_key when no valid explicit session header is present. When an atomic
// fallback slot is mounted, an empty/missing prompt_cache_key clears the prior value.
func SetOpenAIClientSessionIDFallback(c *gin.Context, body []byte) {
	if c == nil || c.Request == nil || ExtractClientSessionIDFromHeader(c) != "" {
		return
	}
	SetClientSessionIDFallback(c, ExtractOpenAIBodySessionIDFallback(body))
}

// SetAnthropicClientSessionIDFallback populates the body-derived session_id fallback
// from parsed metadata.user_id when no valid explicit session header is present.
func SetAnthropicClientSessionIDFallback(c *gin.Context, body []byte) {
	if c == nil || c.Request == nil || ExtractClientSessionIDFromHeader(c) != "" {
		return
	}
	SetClientSessionIDFallback(c, ExtractAnthropicBodySessionIDFallback(body))
}

// SetAnthropicMetadataSessionIDFallback populates the body-derived session_id fallback
// from a pre-parsed metadata.user_id string when no valid explicit session header is present.
func SetAnthropicMetadataSessionIDFallback(c *gin.Context, rawUserID string) {
	if c == nil || c.Request == nil || ExtractClientSessionIDFromHeader(c) != "" {
		return
	}
	SetClientSessionIDFallback(c, ExtractAnthropicMetadataSessionIDFallback(rawUserID))
}

// ExtractClientAgentIDFromHeader extracts the sub-agent identifier strictly aligned
// with LinkyGateway reqcontent.AgentID:
//  1. X-Claude-Code-Agent-Id
//  2. If X-OpenAI-Subagent is empty or one of review/compact/memory_consolidation/guardian, return ""
//  3. Parse X-Codex-Turn-Metadata JSON (only when len <= 16 KiB) for thread_id
//  4. Fallback to Thread-Id header
func ExtractClientAgentIDFromHeader(header http.Header) string {
	if header == nil {
		return ""
	}
	if raw := strings.TrimSpace(header.Get(claudeCodeAgentIDHeader)); raw != "" {
		return sanitizeSessionID(raw)
	}
	switch strings.TrimSpace(header.Get(openAISubagentHeader)) {
	case "", "review", "compact", "memory_consolidation", "guardian":
		return ""
	}
	if rawMeta := header.Get(codexTurnMetadataHeader); rawMeta != "" && len(rawMeta) <= maxCodexTurnMetadataBytes {
		var turn struct {
			ThreadID string `json:"thread_id"`
		}
		_ = json.Unmarshal([]byte(rawMeta), &turn)
		if tid := strings.TrimSpace(turn.ThreadID); tid != "" {
			return sanitizeSessionID(tid)
		}
	}
	return sanitizeSessionID(header.Get(codexThreadIDHeader))
}

// WithClientAgentID attaches a sanitized client agent_id onto ctx. Empty or invalid
// values leave ctx unchanged.
func WithClientAgentID(ctx context.Context, raw string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if sanitized := sanitizeSessionID(raw); sanitized != "" {
		return context.WithValue(ctx, ctxkey.AgentID, sanitized)
	}
	return ctx
}

// ClientAgentIDFromContext returns the sanitized client agent_id stored on ctx, or ""
// when absent/invalid.
func ClientAgentIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	raw, _ := ctx.Value(ctxkey.AgentID).(string)
	return sanitizeSessionID(raw)
}

// ExtractClientAgentID reads the client agent_id from request context first, falling
// back to parsing request headers when RequestLogger did not populate context.
func ExtractClientAgentID(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	if id := ClientAgentIDFromContext(c.Request.Context()); id != "" {
		return id
	}
	return ExtractClientAgentIDFromHeader(c.Request.Header)
}

// SanitizeSessionID exposes sanitizeSessionID for handler/middleware persistence paths.
func SanitizeSessionID(raw string) string {
	return sanitizeSessionID(raw)
}

// sanitizeSessionID normalizes a raw client-supplied session identifier for safe
// persistence: it trims surrounding whitespace, rejects the value outright if it
// contains any control character (CR/LF/tab/NUL/…) so a log- or header-injection style
// payload cannot slip into stored correlation data, and rejects values longer than
// the DB column bound. Absent or invalid input yields "".
func sanitizeSessionID(raw string) string {
	if !utf8.ValidString(raw) {
		return ""
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	count := 0
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			// An explicit correlation id never legitimately contains control
			// characters; drop the whole value rather than persist a mangled or
			// partially-injected identifier.
			return ""
		}
		count++
		if count > maxPersistedSessionIDLength {
			return ""
		}
	}
	return strings.Clone(trimmed)
}
