//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newSessionHeaderContext(t *testing.T, headers map[string]string) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	c.Request = req
	return c
}

func TestSanitizeSessionID(t *testing.T) {
	longRunes := strings.Repeat("a", maxPersistedSessionIDLength+50)
	multibyte := strings.Repeat("好", maxPersistedSessionIDLength+10)

	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"whitespace only", "   \t  ", ""},
		{"trims surrounding whitespace", "  sess-123  ", "sess-123"},
		{"plain value", "conv_abc-123.XYZ", "conv_abc-123.XYZ"},
		{"uuid", "550e8400-e29b-41d4-a716-446655440000", "550e8400-e29b-41d4-a716-446655440000"},
		{"reject CR", "sess\r123", ""},
		{"reject LF", "sess\n123", ""},
		{"reject CRLF injection", "sess-1\r\nSet-Cookie: x=y", ""},
		{"reject tab inside", "sess\t123", ""},
		{"reject NUL", "sess\x00123", ""},
		{"reject DEL", "sess\x7f123", ""},
		{"reject invalid UTF-8", string([]byte{'s', 'e', 's', 's', '-', 0xff}), ""},
		{"accepts value at column bound", strings.Repeat("b", maxPersistedSessionIDLength), strings.Repeat("b", maxPersistedSessionIDLength)},
		{"rejects overlong value", longRunes, ""},
		{"rejects overlong multibyte value", multibyte, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeSessionID(tc.in)
			require.Equal(t, tc.want, got, "sanitizeSessionID(%q)", tc.in)
			// Sanitized output must never exceed the DB column bound (rune-counted).
			require.LessOrEqual(t, len([]rune(got)), maxPersistedSessionIDLength)
		})
	}
}

func TestExtractClientSessionID_NilContext(t *testing.T) {
	require.Equal(t, "", ExtractClientSessionID(nil))
}

func TestExtractClientSessionID_NilRequest(t *testing.T) {
	require.Equal(t, "", ExtractClientSessionID(&gin.Context{}))
}

func TestExtractClientSessionID_AbsentReturnsEmpty(t *testing.T) {
	c := newSessionHeaderContext(t, nil)
	require.Equal(t, "", ExtractClientSessionID(c))
}

func TestExtractClientSessionID_SupportedHeaders(t *testing.T) {
	tests := []struct {
		name   string
		header string
		value  string
	}{
		{"session_id", "session_id", "sess-A"},
		{"conversation_id", "conversation_id", "conv-B"},
		{"X-Session-Affinity", openCodeSessionAffinityHeader, "aff-C"},
		{"X-Session-Id", openCodeSessionIDHeader, "sid-D"},
		{"X-OpenCode-Session", openCodeNativeSessionHeader, "oc-E"},
		{"X-Conversation-ID", codeBuddyConversationHeader, "cb-F"},
		{"X-Claude-Code-Session-Id", claudeCodeSessionHeader, "cc-G"},
		{"X-OpenAI-Session-Id", openAISessionIDHeader, "oai-H"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := newSessionHeaderContext(t, map[string]string{tc.header: tc.value})
			require.Equal(t, tc.value, ExtractClientSessionID(c))
		})
	}
}

func TestExplicitOpenAIHeaderSessionNamesUnchanged(t *testing.T) {
	for _, header := range explicitOpenAIHeaderSessionNames {
		require.NotEqual(t, strings.ToLower(openAISessionIDHeader), strings.ToLower(header),
			"X-OpenAI-Session-Id must not be added to explicitOpenAIHeaderSessionNames")
		require.NotEqual(t, strings.ToLower(claudeCodeSessionHeader), strings.ToLower(header))
	}
}

func TestExtractClientSessionID_HeaderPrecedence(t *testing.T) {
	// session_id ranks ahead of conversation_id and the X-* variants.
	c := newSessionHeaderContext(t, map[string]string{
		"session_id":                "primary",
		"conversation_id":           "secondary",
		openCodeSessionIDHeader:     "tertiary",
		codeBuddyConversationHeader: "quaternary",
	})
	require.Equal(t, "primary", ExtractClientSessionID(c))
}

func TestExtractClientSessionID_Sanitizes(t *testing.T) {
	c := newSessionHeaderContext(t, map[string]string{openCodeSessionIDHeader: "  clean-123  "})
	require.Equal(t, "clean-123", ExtractClientSessionID(c))
}

func TestExtractClientSessionID_IgnoresNonSessionHeaders(t *testing.T) {
	// prompt_cache_key, request/message ids, and a Grok conversation header on a
	// non-Grok request are NOT persisted as session_id.
	c := newSessionHeaderContext(t, map[string]string{
		"prompt_cache_key": "cache-key-should-not-persist",
		"X-Request-Id":     "req-should-not-persist",
		"x-grok-conv-id":   "grok-conv-should-not-persist",
	})
	require.Equal(t, "", ExtractClientSessionID(c))
}

func TestExtractClientSessionID_GrokConversationHeader(t *testing.T) {
	c := newSessionHeaderContext(t, map[string]string{
		grokConversationIDHeader: "grok-native-session",
	})
	c.Set("api_key", &APIKey{
		ID:    42,
		Group: &Group{Platform: PlatformGrok},
	})

	require.Equal(t, "grok-native-session", ExtractClientSessionID(c))
}

func TestExtractClientSessionID_GrokConversationHeaderForCompositeRoute(t *testing.T) {
	c := newSessionHeaderContext(t, map[string]string{
		grokConversationIDHeader: "grok-composite-session",
	})
	c.Set("api_key", &APIKey{
		ID:    43,
		Group: &Group{Platform: PlatformComposite},
	})
	c.Request = c.Request.WithContext(WithResolvedTargetPlatform(context.Background(), PlatformGrok))

	require.Equal(t, "grok-composite-session", ExtractClientSessionID(c))
}

func TestExtractClientSessionID_InjectionHeaderDropped(t *testing.T) {
	// A supported header carrying a CRLF payload is rejected, not persisted mangled.
	c := newSessionHeaderContext(t, map[string]string{"session_id": "abc"})
	c.Request.Header.Set("session_id", "abc\r\nX-Injected: 1")
	require.Equal(t, "", ExtractClientSessionID(c))
}

func TestExtractClientSessionID_BodyFallbackOpenAIAndWS(t *testing.T) {
	t.Run("HTTP prompt_cache_key", func(t *testing.T) {
		c := newSessionHeaderContext(t, nil)
		SetOpenAIClientSessionIDFallback(c, []byte(`{"model":"gpt-5.4","prompt_cache_key":"  pck-http-1  "}`))
		require.Equal(t, "pck-http-1", ExtractClientSessionID(c))
	})

	t.Run("WebSocket wrapped envelope", func(t *testing.T) {
		c := newSessionHeaderContext(t, nil)
		SetOpenAIClientSessionIDFallback(c, []byte(`{"type":"response.create","response":{"model":"gpt-5.4","prompt_cache_key":"pck-ws-wrap"}}`))
		require.Equal(t, "pck-ws-wrap", ExtractClientSessionID(c))
	})

	t.Run("WebSocket flat envelope", func(t *testing.T) {
		c := newSessionHeaderContext(t, nil)
		SetOpenAIClientSessionIDFallback(c, []byte(`{"type":"response.create","model":"gpt-5.4","prompt_cache_key":"pck-ws-flat"}`))
		require.Equal(t, "pck-ws-flat", ExtractClientSessionID(c))
	})

	t.Run("non-string prompt_cache_key ignored", func(t *testing.T) {
		c := newSessionHeaderContext(t, nil)
		SetOpenAIClientSessionIDFallback(c, []byte(`{"model":"gpt-5.4","prompt_cache_key":12345}`))
		require.Equal(t, "", ExtractClientSessionID(c))
	})

	t.Run("invalid control char or overlong rejected", func(t *testing.T) {
		c := newSessionHeaderContext(t, nil)
		SetOpenAIClientSessionIDFallback(c, []byte(`{"prompt_cache_key":"bad\nvalue"}`))
		require.Equal(t, "", ExtractClientSessionID(c))

		longKey := strings.Repeat("k", maxPersistedSessionIDLength+1)
		SetOpenAIClientSessionIDFallback(c, []byte(`{"prompt_cache_key":"`+longKey+`"}`))
		require.Equal(t, "", ExtractClientSessionID(c))
	})

	t.Run("header overrides body fallback", func(t *testing.T) {
		c := newSessionHeaderContext(t, map[string]string{openAISessionIDHeader: "hdr-wins"})
		SetOpenAIClientSessionIDFallback(c, []byte(`{"prompt_cache_key":"body-loses"}`))
		require.Equal(t, "hdr-wins", ExtractClientSessionID(c))
		require.Equal(t, "", ClientSessionIDFallbackFromContext(c.Request.Context()))

		// Even if fallback was set before a header arrived, header still wins.
		c2 := newSessionHeaderContext(t, nil)
		SetClientSessionIDFallback(c2, "body-fallback")
		c2.Request.Header.Set("X-Session-Id", "header-override")
		require.Equal(t, "header-override", ExtractClientSessionID(c2))
	})
}

func TestExtractClientSessionID_BodyFallbackAnthropicMetadata(t *testing.T) {
	const deviceHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const sessUUID = "550e8400-e29b-41d4-a716-446655440000"

	t.Run("legacy metadata.user_id", func(t *testing.T) {
		raw := "user_" + deviceHex + "_account__session_" + sessUUID
		c := newSessionHeaderContext(t, nil)
		SetAnthropicClientSessionIDFallback(c, []byte(`{"model":"claude-sonnet-4","metadata":{"user_id":"`+raw+`"}}`))
		require.Equal(t, sessUUID, ExtractClientSessionID(c))
	})

	t.Run("JSON metadata.user_id", func(t *testing.T) {
		raw := `{"device_id":"dev-1","account_uuid":"","session_id":"` + sessUUID + `"}`
		c := newSessionHeaderContext(t, nil)
		SetAnthropicMetadataSessionIDFallback(c, raw)
		require.Equal(t, sessUUID, ExtractClientSessionID(c))
	})

	t.Run("malformed raw metadata.user_id never persisted", func(t *testing.T) {
		c := newSessionHeaderContext(t, nil)
		SetAnthropicClientSessionIDFallback(c, []byte(`{"model":"claude-sonnet-4","metadata":{"user_id":"raw-user-id-must-not-leak"}}`))
		require.Equal(t, "", ExtractClientSessionID(c))
	})

	t.Run("JSON metadata.user_id with invalid session_id rejected", func(t *testing.T) {
		raw := `{"device_id":"dev-1","session_id":"bad\r\nid"}`
		c := newSessionHeaderContext(t, nil)
		SetAnthropicMetadataSessionIDFallback(c, raw)
		require.Equal(t, "", ExtractClientSessionID(c))
	})

	t.Run("header overrides Anthropic metadata fallback", func(t *testing.T) {
		raw := "user_" + deviceHex + "_account__session_" + sessUUID
		c := newSessionHeaderContext(t, map[string]string{claudeCodeSessionHeader: "cc-header-wins"})
		SetAnthropicMetadataSessionIDFallback(c, raw)
		require.Equal(t, "cc-header-wins", ExtractClientSessionID(c))
	})
}

func TestExtractClientAgentIDFromHeader(t *testing.T) {
	t.Run("nil header", func(t *testing.T) {
		require.Equal(t, "", ExtractClientAgentIDFromHeader(nil))
	})

	t.Run("claude code agent id takes priority", func(t *testing.T) {
		h := http.Header{}
		h.Set(claudeCodeAgentIDHeader, "  cc-agent-1  ")
		h.Set(openAISubagentHeader, "worker")
		h.Set(codexTurnMetadataHeader, `{"thread_id":"codex-thread-1"}`)
		h.Set(codexThreadIDHeader, "fallback-thread-1")
		require.Equal(t, "cc-agent-1", ExtractClientAgentIDFromHeader(h))
	})

	t.Run("empty or ignored codex subagent types return empty", func(t *testing.T) {
		for _, subagent := range []string{"", "review", "compact", "memory_consolidation", "guardian"} {
			h := http.Header{}
			if subagent != "" {
				h.Set(openAISubagentHeader, subagent)
			}
			h.Set(codexTurnMetadataHeader, `{"thread_id":"codex-thread-1"}`)
			h.Set(codexThreadIDHeader, "fallback-thread-1")
			require.Equal(t, "", ExtractClientAgentIDFromHeader(h), "subagent=%q", subagent)
		}
	})

	t.Run("valid codex subagent extracts turn metadata thread_id", func(t *testing.T) {
		h := http.Header{}
		h.Set(openAISubagentHeader, "collab_spawn")
		h.Set(codexTurnMetadataHeader, `{"thread_id":"  codex-thread-42  "}`)
		h.Set(codexThreadIDHeader, "fallback-thread")
		require.Equal(t, "codex-thread-42", ExtractClientAgentIDFromHeader(h))
	})

	t.Run("codex turn metadata size boundary 16 KiB", func(t *testing.T) {
		prefix := `{"thread_id":"exact-16k","pad":"`
		suffix := `"}`
		exact := prefix + strings.Repeat("x", maxCodexTurnMetadataBytes-len(prefix)-len(suffix)) + suffix
		require.Len(t, exact, maxCodexTurnMetadataBytes)

		hExact := http.Header{}
		hExact.Set(openAISubagentHeader, "worker")
		hExact.Set(codexTurnMetadataHeader, exact)
		require.Equal(t, "exact-16k", ExtractClientAgentIDFromHeader(hExact))

		over := prefix + strings.Repeat("x", maxCodexTurnMetadataBytes-len(prefix)-len(suffix)+1) + suffix
		require.Len(t, over, maxCodexTurnMetadataBytes+1)

		hOver := http.Header{}
		hOver.Set(openAISubagentHeader, "worker")
		hOver.Set(codexTurnMetadataHeader, over)
		require.Equal(t, "", ExtractClientAgentIDFromHeader(hOver))

		hOverFallback := http.Header{}
		hOverFallback.Set(openAISubagentHeader, "worker")
		hOverFallback.Set(codexTurnMetadataHeader, over)
		hOverFallback.Set(codexThreadIDHeader, "thread-fallback-ok")
		require.Equal(t, "thread-fallback-ok", ExtractClientAgentIDFromHeader(hOverFallback))
	})

	t.Run("invalid metadata json falls back to Thread-Id", func(t *testing.T) {
		h := http.Header{}
		h.Set(openAISubagentHeader, "worker")
		h.Set(codexTurnMetadataHeader, `{not-json`)
		h.Set(codexThreadIDHeader, "thread-after-bad-json")
		require.Equal(t, "thread-after-bad-json", ExtractClientAgentIDFromHeader(h))
	})

	t.Run("sanitization rejects control chars, invalid UTF-8, and >255 runes", func(t *testing.T) {
		for _, bad := range []string{
			"agent\r\n1",
			"agent\x001",
			"agent\x7f1",
			string([]byte{'a', 'g', 0xff}),
			strings.Repeat("z", maxPersistedSessionIDLength+1),
		} {
			h := http.Header{}
			h.Set(claudeCodeAgentIDHeader, bad)
			require.Equal(t, "", ExtractClientAgentIDFromHeader(h), "bad=%q", bad)
		}
	})

	t.Run("ExtractClientAgentID prefers context then falls back to header", func(t *testing.T) {
		c := newSessionHeaderContext(t, map[string]string{claudeCodeAgentIDHeader: "hdr-agent"})
		require.Equal(t, "hdr-agent", ExtractClientAgentID(c))

		c.Request = c.Request.WithContext(WithClientAgentID(c.Request.Context(), "ctx-agent"))
		require.Equal(t, "ctx-agent", ExtractClientAgentID(c))
	})
}

func TestClientSessionIDFallbackSlot_ConcurrentWSReadWriteNoRace(t *testing.T) {
	c := newSessionHeaderContext(t, nil)
	EnsureClientSessionIDFallbackSlot(c)
	origReq := c.Request

	payloads := [][]byte{
		[]byte(`{"type":"response.create","model":"gpt-5.4","prompt_cache_key":"pck-turn-1"}`),
		[]byte(`{"type":"response.create","model":"gpt-5.4","prompt_cache_key":"pck-turn-2"}`),
		[]byte(`{"type":"response.create","model":"gpt-5.4"}`),
		nil,
	}
	allowed := map[string]bool{
		"":           true,
		"pck-turn-1": true,
		"pck-turn-2": true,
	}

	const iterations = 200
	var wg sync.WaitGroup
	errCh := make(chan string, 16)

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range iterations {
			SetOpenAIClientSessionIDFallback(c, payloads[i%len(payloads)])
		}
	}()

	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iterations {
				if v := ExtractClientSessionID(c); !allowed[v] {
					select {
					case errCh <- "ExtractClientSessionID=" + v:
					default:
					}
				}
				if v := ClientSessionIDFallbackFromContext(c.Request.Context()); !allowed[v] {
					select {
					case errCh <- "ClientSessionIDFallbackFromContext=" + v:
					default:
					}
				}
				var streamErr OpsStreamError
				snapshotOpsStreamErrorContext(c, &streamErr)
				if !allowed[streamErr.SessionID] {
					select {
					case errCh <- "snapshotOpsStreamErrorContext=" + streamErr.SessionID:
					default:
					}
				}
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatalf("unexpected fallback value: %s", msg)
	}
	require.Same(t, origReq, c.Request, "atomic fallback slot must never reassign c.Request")
}

func TestWithoutClientSessionIDFallback_ShadowsSlotWithoutMutatingParent(t *testing.T) {
	parentSlotCtx := WithClientSessionIDFallbackSlot(context.Background())
	c := newSessionHeaderContext(t, nil)
	c.Request = c.Request.WithContext(parentSlotCtx)
	SetClientSessionIDFallback(c, "pck-slot")
	require.Equal(t, "pck-slot", ClientSessionIDFallbackFromContext(parentSlotCtx))

	shadowedSlot := WithoutClientSessionIDFallback(parentSlotCtx)
	require.Equal(t, "", ClientSessionIDFallbackFromContext(shadowedSlot))
	require.Equal(t, "pck-slot", ClientSessionIDFallbackFromContext(parentSlotCtx))

	parentStrCtx := WithClientSessionIDFallback(context.Background(), "pck-str")
	shadowedStr := WithoutClientSessionIDFallback(parentStrCtx)
	require.Equal(t, "", ClientSessionIDFallbackFromContext(shadowedStr))
	require.Equal(t, "pck-str", ClientSessionIDFallbackFromContext(parentStrCtx))
}
