//go:build unit

package service

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizePromptCacheKeySource(t *testing.T) {
	require.Equal(t, PromptCacheKeySourceClient, NormalizePromptCacheKeySource("client"))
	require.Equal(t, PromptCacheKeySourceClient, NormalizePromptCacheKeySource("  CLIENT  "))
	require.Equal(t, PromptCacheKeySourceAutoSticky, NormalizePromptCacheKeySource("auto_sticky"))
	require.Equal(t, PromptCacheKeySourceHeaderFallback, NormalizePromptCacheKeySource("Header_Fallback"))
	require.Equal(t, PromptCacheKeySourceCompatDerived, NormalizePromptCacheKeySource("compat_derived"))
	require.Equal(t, "", NormalizePromptCacheKeySource(""))
	require.Equal(t, "", NormalizePromptCacheKeySource("   "))
	require.Equal(t, "", NormalizePromptCacheKeySource("unknown"))
}

func TestHashPromptCacheKey(t *testing.T) {
	require.Equal(t, "", HashPromptCacheKey(""))
	require.Equal(t, "", HashPromptCacheKey("   \t\n  "))

	sum := sha256.Sum256([]byte("session-alpha-123"))
	want := hex.EncodeToString(sum[:8])
	require.Len(t, want, 16)
	require.Equal(t, want, HashPromptCacheKey("session-alpha-123"))
	require.Equal(t, want, HashPromptCacheKey("  session-alpha-123  "))
}

func TestNormalizePromptCacheKeyHash(t *testing.T) {
	require.Equal(t, "0123456789abcdef", NormalizePromptCacheKeyHash("0123456789abcdef"))
	require.Equal(t, "0123456789abcdef", NormalizePromptCacheKeyHash("  0123456789ABCDEF  "))
	require.Equal(t, "", NormalizePromptCacheKeyHash(""))
	require.Equal(t, "", NormalizePromptCacheKeyHash("0123456789abcde"))
	require.Equal(t, "", NormalizePromptCacheKeyHash("0123456789abcdef0"))
	require.Equal(t, "", NormalizePromptCacheKeyHash("0123456789abcdeg"))
}

func TestNormalizePromptCacheRetention(t *testing.T) {
	require.Equal(t, "24h", NormalizePromptCacheRetention("24h"))
	require.Equal(t, "24h", NormalizePromptCacheRetention("  24H  "))
	require.Equal(t, "in_memory", NormalizePromptCacheRetention("in-memory"))
	require.Equal(t, "in_memory", NormalizePromptCacheRetention("  IN-MEMORY "))
	require.Equal(t, "in_memory", NormalizePromptCacheRetention("in_memory"))
	require.Equal(t, "custom_ttl-12345", NormalizePromptCacheRetention("custom_ttl-12345"))
	require.Equal(t, "", NormalizePromptCacheRetention(""))
	require.Equal(t, "", NormalizePromptCacheRetention("   "))
	require.Equal(t, "", NormalizePromptCacheRetention("12345678901234567"))
	require.Equal(t, "", NormalizePromptCacheRetention("24h;drop"))
	require.Equal(t, "", NormalizePromptCacheRetention("24 hours"))
}

func TestBuildPromptCacheMeta(t *testing.T) {
	// Empty effective key clears both KeySource and KeyHash while keeping valid Retention.
	emptyKey := BuildPromptCacheMeta("   ", PromptCacheKeySourceClient, "in-memory")
	require.Equal(t, PromptCacheMeta{KeySource: "", KeyHash: "", Retention: "in_memory"}, emptyKey)

	// Non-empty key with invalid source clears KeySource while keeping KeyHash.
	invalidSource := BuildPromptCacheMeta("k-1", "bogus", "24h")
	require.Equal(t, "", invalidSource.KeySource)
	require.Equal(t, HashPromptCacheKey("k-1"), invalidSource.KeyHash)
	require.Equal(t, "24h", invalidSource.Retention)

	// Valid key, source, and retention.
	valid := BuildPromptCacheMeta("k-1", PromptCacheKeySourceAutoSticky, "24h")
	require.Equal(t, PromptCacheMeta{
		KeySource: PromptCacheKeySourceAutoSticky,
		KeyHash:   HashPromptCacheKey("k-1"),
		Retention: "24h",
	}, valid)
}

func TestExtractPromptCacheMetaFromBodyAndMap_IgnoresNonStrings(t *testing.T) {
	body := []byte(`{"prompt_cache_key":123,"prompt_cache_retention":null}`)
	require.Equal(t, PromptCacheMeta{}, extractPromptCacheMetaFromBody(body, PromptCacheKeySourceClient))

	bodyObj := []byte(`{"prompt_cache_key":{"nested":true},"prompt_cache_retention":["24h"]}`)
	require.Equal(t, PromptCacheMeta{}, extractPromptCacheMetaFromBody(bodyObj, PromptCacheKeySourceClient))

	payload := map[string]any{
		"prompt_cache_key":       123,
		"prompt_cache_retention": true,
	}
	require.Equal(t, PromptCacheMeta{}, extractPromptCacheMetaFromMap(payload, PromptCacheKeySourceClient))
}

func TestClassifyInboundOpenAIPromptCacheKeySource(t *testing.T) {
	require.Equal(t, "", classifyInboundOpenAIPromptCacheKeySource(""))
	require.Equal(t, "", classifyInboundOpenAIPromptCacheKeySource("  "))
	require.Equal(t, PromptCacheKeySourceClient, classifyInboundOpenAIPromptCacheKeySource("session-1"))
	require.Equal(t, PromptCacheKeySourceCompatDerived, classifyInboundOpenAIPromptCacheKeySource("anthropic-cache-abc123"))
	require.Equal(t, PromptCacheKeySourceCompatDerived, classifyInboundOpenAIPromptCacheKeySource("anthropic-metadata-abc123"))
	require.Equal(t, PromptCacheKeySourceCompatDerived, classifyInboundOpenAIPromptCacheKeySource("anthropic-digest-abc123"))
}
