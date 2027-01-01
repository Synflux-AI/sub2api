package service

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Prompt cache key source enum values persisted to usage_logs.prompt_cache_key_source.
const (
	PromptCacheKeySourceClient         = "client"
	PromptCacheKeySourceAutoSticky     = "auto_sticky"
	PromptCacheKeySourceHeaderFallback = "header_fallback"
	PromptCacheKeySourceCompatDerived  = "compat_derived"
)

// PromptCacheMeta captures the normalized effective outgoing prompt cache
// diagnostics actually sent upstream.
type PromptCacheMeta struct {
	KeySource string
	KeyHash   string
	Retention string
}

// NormalizePromptCacheKeySource canonicalizes a prompt_cache_key_source value.
// Unknown values return "".
func NormalizePromptCacheKeySource(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case PromptCacheKeySourceClient:
		return PromptCacheKeySourceClient
	case PromptCacheKeySourceAutoSticky:
		return PromptCacheKeySourceAutoSticky
	case PromptCacheKeySourceHeaderFallback:
		return PromptCacheKeySourceHeaderFallback
	case PromptCacheKeySourceCompatDerived:
		return PromptCacheKeySourceCompatDerived
	default:
		return ""
	}
}

// HashPromptCacheKey returns the lowercase 16-char hex prefix of SHA-256 over
// the trimmed effective upstream prompt_cache_key, or "" when empty.
func HashPromptCacheKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:8])
}

// NormalizePromptCacheKeyHash accepts a 16-character lowercase hex SHA-256
// prefix (upper/mixed case and surrounding whitespace are normalized).
func NormalizePromptCacheKeyHash(raw string) string {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	if len(normalized) != 16 {
		return ""
	}
	for i := 0; i < len(normalized); i++ {
		c := normalized[i]
		isDigit := c >= '0' && c <= '9'
		isHexLower := c >= 'a' && c <= 'f'
		if !isDigit && !isHexLower {
			return ""
		}
	}
	return normalized
}

// NormalizePromptCacheRetention canonicalizes an effective outgoing
// prompt_cache_retention value ("in-memory" -> "in_memory", matching
// ^[a-z0-9_-]{1,16}$). Invalid values return "".
func NormalizePromptCacheRetention(raw string) string {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	if normalized == "in-memory" {
		normalized = "in_memory"
	}
	if len(normalized) == 0 || len(normalized) > 16 {
		return ""
	}
	for i := 0; i < len(normalized); i++ {
		c := normalized[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isDigit && c != '_' && c != '-' {
			return ""
		}
	}
	return normalized
}

// BuildPromptCacheMeta builds normalized cache metadata from the actual
// effective outgoing upstream key, its pre-rewrite source, and the actual
// effective outgoing retention value.
//
// Invariant: if effectiveKey is empty/stripped, both KeySource and KeyHash are "".
func BuildPromptCacheMeta(effectiveKey, source, effectiveRetention string) PromptCacheMeta {
	keyHash := HashPromptCacheKey(effectiveKey)
	keySource := ""
	if keyHash != "" {
		keySource = NormalizePromptCacheKeySource(source)
	}
	return PromptCacheMeta{
		KeySource: keySource,
		KeyHash:   keyHash,
		Retention: NormalizePromptCacheRetention(effectiveRetention),
	}
}

func classifyInboundOpenAIPromptCacheKeySource(rawKey string) string {
	trimmed := strings.TrimSpace(rawKey)
	if trimmed == "" {
		return ""
	}
	if isOpenAICompatMessagesBridgePromptCacheKey(trimmed) {
		return PromptCacheKeySourceCompatDerived
	}
	return PromptCacheKeySourceClient
}

func extractPromptCacheStringField(body []byte, path string) string {
	if len(body) == 0 {
		return ""
	}
	res := gjson.GetBytes(body, path)
	if !res.Exists() || res.Type != gjson.String {
		return ""
	}
	return strings.TrimSpace(res.String())
}

func extractPromptCacheMetaFromBody(body []byte, source string) PromptCacheMeta {
	return BuildPromptCacheMeta(
		extractPromptCacheStringField(body, "prompt_cache_key"),
		source,
		extractPromptCacheStringField(body, "prompt_cache_retention"),
	)
}

func extractPromptCacheMetaFromMap(payload map[string]any, source string) PromptCacheMeta {
	if payload == nil {
		return PromptCacheMeta{}
	}
	effectiveKey, _ := payload["prompt_cache_key"].(string)
	effectiveRetention, _ := payload["prompt_cache_retention"].(string)
	return BuildPromptCacheMeta(effectiveKey, source, effectiveRetention)
}

func applyPromptCacheMetaToForwardResult(result *OpenAIForwardResult, meta PromptCacheMeta) {
	if result == nil {
		return
	}
	result.PromptCacheKeySource = meta.KeySource
	result.PromptCacheKeyHash = meta.KeyHash
	result.PromptCacheRetention = meta.Retention
}

func classifyGrokResponsesPromptCacheKeySource(c *gin.Context, inboundBody []byte, explicitKey string, fallbackSource string) string {
	if extractClaudeCodeSessionID(c, inboundBody) != "" || explicitOpenAIHeaderSessionID(c) != "" {
		if fallbackSource == PromptCacheKeySourceCompatDerived {
			return PromptCacheKeySourceCompatDerived
		}
		return PromptCacheKeySourceHeaderFallback
	}
	if inboundKey := extractPromptCacheStringField(inboundBody, "prompt_cache_key"); inboundKey != "" {
		return classifyInboundOpenAIPromptCacheKeySource(inboundKey)
	}
	if c != nil && strings.TrimSpace(c.GetHeader(grokConversationIDHeader)) != "" {
		return PromptCacheKeySourceHeaderFallback
	}
	if strings.TrimSpace(explicitKey) != "" {
		if isOpenAICompatMessagesBridgePromptCacheKey(explicitKey) || strings.HasPrefix(strings.TrimSpace(explicitKey), compatPromptCacheKeyPrefix) {
			return PromptCacheKeySourceCompatDerived
		}
		return PromptCacheKeySourceHeaderFallback
	}
	return fallbackSource
}
