package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestParseOpenAIAutoPromptCacheKeyScopesSetting(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want OpenAIAutoPromptCacheKeyScopes
	}{
		{name: "unset defaults to codex oauth", raw: "", want: OpenAIAutoPromptCacheKeyScopes{CodexOAuth: true}},
		{name: "malformed defaults to codex oauth", raw: "{", want: OpenAIAutoPromptCacheKeyScopes{CodexOAuth: true}},
		{name: "empty list disables", raw: "[]", want: OpenAIAutoPromptCacheKeyScopes{}},
		{name: "apikey only", raw: `["apikey"]`, want: OpenAIAutoPromptCacheKeyScopes{APIKey: true}},
		{name: "both, unknown skipped", raw: `["apikey","bogus","codex_oauth"]`, want: OpenAIAutoPromptCacheKeyScopes{CodexOAuth: true, APIKey: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, parseOpenAIAutoPromptCacheKeyScopesSetting(tc.raw))
		})
	}
}

func TestNormalizeOpenAIAutoPromptCacheKeyScopes(t *testing.T) {
	got, err := NormalizeOpenAIAutoPromptCacheKeyScopes([]string{" APIKey ", "codex_oauth", "apikey"})
	require.NoError(t, err)
	require.Equal(t, []string{"codex_oauth", "apikey"}, got)

	got, err = NormalizeOpenAIAutoPromptCacheKeyScopes(nil)
	require.NoError(t, err)
	require.Equal(t, []string{}, got)

	_, err = NormalizeOpenAIAutoPromptCacheKeyScopes([]string{"gemini"})
	require.Error(t, err)
}

func TestOpenAIAutoPromptCacheKeyScopesAppliesTo(t *testing.T) {
	oauth := newTestOAuthAccount(1, nil)
	apiKey := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	deepseek := &Account{ID: 3, Platform: PlatformDeepseek, Type: AccountTypeAPIKey}

	all := OpenAIAutoPromptCacheKeyScopes{CodexOAuth: true, APIKey: true}
	require.True(t, all.appliesTo(oauth))
	require.True(t, all.appliesTo(apiKey))
	require.False(t, all.appliesTo(deepseek), "non-openai API key platforms may reject unknown fields")
	require.False(t, all.appliesTo(nil))

	require.False(t, OpenAIAutoPromptCacheKeyScopes{CodexOAuth: true}.appliesTo(apiKey))
	require.False(t, OpenAIAutoPromptCacheKeyScopes{APIKey: true}.appliesTo(oauth))
	require.False(t, OpenAIAutoPromptCacheKeyScopes{}.appliesTo(oauth))
}

func TestDeriveOpenAIAutoPromptCacheKeyIsTenantScoped(t *testing.T) {
	a := deriveOpenAIAutoPromptCacheKey(7, "0123456789abcdef")
	require.NotEmpty(t, a)
	require.Equal(t, a, deriveOpenAIAutoPromptCacheKey(7, "0123456789abcdef"))
	require.NotEqual(t, a, deriveOpenAIAutoPromptCacheKey(8, "0123456789abcdef"))
	require.NotEqual(t, a, deriveOpenAIAutoPromptCacheKey(7, "fedcba9876543210"))
	require.Empty(t, deriveOpenAIAutoPromptCacheKey(7, ""))
	require.False(t, isOpenAICompatMessagesBridgePromptCacheKey(a))
}

func setOpenAIAutoPromptCacheKeyScopesForTest(t *testing.T, scopes OpenAIAutoPromptCacheKeyScopes) {
	t.Helper()
	gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{openAIAutoPromptCacheKeyScopes: scopes})
	t.Cleanup(func() { gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{}) })
}

type autoPCKForwardResult struct {
	header http.Header
	body   []byte
}

func forwardForAutoPromptCacheKey(t *testing.T, account *Account, apiKeyID int64, body []byte) autoPCKForwardResult {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(nil))
	c.Request.Header.Set("User-Agent", "Go-http-client/2.0")
	c.Set("api_key", &APIKey{ID: apiKeyID})

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid"}},
		Body:       io.NopCloser(strings.NewReader("data: [DONE]\n\n")),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
	// Mirror the handler: the sticky session hash is computed before Forward.
	require.NotEmpty(t, svc.GenerateSessionHash(c, body))

	_, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, upstream.lastReq)
	return autoPCKForwardResult{header: upstream.lastReq.Header, body: upstream.lastBody}
}

func autoPCKOAuthAccount(passthrough bool) *Account {
	account := newTestOAuthAccount(4601, map[string]any{"openai_oauth_passthrough": passthrough})
	account.Status = StatusActive
	account.Schedulable = true
	account.Concurrency = 1
	account.Credentials = map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-acc"}
	return account
}

func autoPCKAPIKeyAccount(passthrough bool) *Account {
	return &Account{
		ID: 4602, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://upstream.example.com"},
		Extra:       map[string]any{"openai_passthrough": passthrough, "openai_responses_supported": true},
	}
}

const (
	autoPCKTurn1      = `{"model":"gpt-5.6-sol","stream":true,"store":false,"input":[{"type":"message","role":"developer","content":"be terse"},{"type":"message","role":"user","content":"task one"}]}`
	autoPCKTurn2      = `{"model":"gpt-5.6-sol","stream":true,"store":false,"input":[{"type":"message","role":"developer","content":"be terse"},{"type":"message","role":"user","content":"task one"},{"type":"message","role":"assistant","content":"ok"},{"type":"message","role":"user","content":"continue"}]}`
	autoPCKOtherFirst = `{"model":"gpt-5.6-sol","stream":true,"store":false,"input":[{"type":"message","role":"developer","content":"be terse"},{"type":"message","role":"user","content":"task two"}]}`
)

func TestForwardInjectsSessionPromptCacheKeyForCodexOAuth(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run(map[bool]string{false: "transformed", true: "passthrough"}[passthrough], func(t *testing.T) {
			setOpenAIAutoPromptCacheKeyScopesForTest(t, OpenAIAutoPromptCacheKeyScopes{CodexOAuth: true})
			account := autoPCKOAuthAccount(passthrough)

			turn1 := forwardForAutoPromptCacheKey(t, account, 11, []byte(autoPCKTurn1))
			turn2 := forwardForAutoPromptCacheKey(t, account, 11, []byte(autoPCKTurn2))
			other := forwardForAutoPromptCacheKey(t, account, 11, []byte(autoPCKOtherFirst))

			key1 := gjson.GetBytes(turn1.body, "prompt_cache_key").String()
			require.NotEmpty(t, key1)
			require.NotEmpty(t, turn1.header.Get("session_id"))
			require.NotEmpty(t, turn1.header.Get("conversation_id"))
			require.Equal(t, key1, gjson.GetBytes(turn2.body, "prompt_cache_key").String(), "a later turn of the same session keeps its key")
			require.Equal(t, turn1.header.Get("session_id"), turn2.header.Get("session_id"))
			require.NotEqual(t, key1, gjson.GetBytes(other.body, "prompt_cache_key").String(), "a different session gets its own key")
			require.NotEqual(t, turn1.header.Get("session_id"), other.header.Get("session_id"))
		})
	}
}

func TestForwardSkipsSessionPromptCacheKeyWhenScopeDisabled(t *testing.T) {
	for _, scopes := range []OpenAIAutoPromptCacheKeyScopes{{}, {APIKey: true}} {
		for _, passthrough := range []bool{false, true} {
			setOpenAIAutoPromptCacheKeyScopesForTest(t, scopes)
			got := forwardForAutoPromptCacheKey(t, autoPCKOAuthAccount(passthrough), 11, []byte(autoPCKTurn1))
			require.False(t, gjson.GetBytes(got.body, "prompt_cache_key").Exists(), "scopes=%+v passthrough=%v", scopes, passthrough)
			require.Empty(t, got.header.Get("session_id"))
		}
	}
}

func TestForwardKeepsClientPromptCacheKey(t *testing.T) {
	setOpenAIAutoPromptCacheKeyScopesForTest(t, OpenAIAutoPromptCacheKeyScopes{CodexOAuth: true, APIKey: true})
	withKey := strings.Replace(autoPCKTurn1, `"store":false,`, `"store":false,"prompt_cache_key":"client-key",`, 1)

	oauth := forwardForAutoPromptCacheKey(t, autoPCKOAuthAccount(false), 11, []byte(withKey))
	require.Equal(t,
		isolateOpenAIUpstreamSessionID(11, autoPCKOAuthAccount(false), "client-key"),
		oauth.header.Get("session_id"),
		"the client key still drives the session header",
	)

	for _, passthrough := range []bool{false, true} {
		apiKey := forwardForAutoPromptCacheKey(t, autoPCKAPIKeyAccount(passthrough), 11, []byte(withKey))
		require.Equal(t, "client-key", gjson.GetBytes(apiKey.body, "prompt_cache_key").String(), "passthrough=%v", passthrough)
	}
}

func TestForwardInjectsTenantScopedPromptCacheKeyForOpenAIAPIKey(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run(map[bool]string{false: "transformed", true: "passthrough"}[passthrough], func(t *testing.T) {
			testForwardInjectsTenantScopedPromptCacheKeyForOpenAIAPIKey(t, autoPCKAPIKeyAccount(passthrough))
		})
	}
}

func testForwardInjectsTenantScopedPromptCacheKeyForOpenAIAPIKey(t *testing.T, account *Account) {
	setOpenAIAutoPromptCacheKeyScopesForTest(t, OpenAIAutoPromptCacheKeyScopes{APIKey: true})

	tenantA := forwardForAutoPromptCacheKey(t, account, 21, []byte(autoPCKTurn1))
	tenantA2 := forwardForAutoPromptCacheKey(t, account, 21, []byte(autoPCKTurn2))
	tenantB := forwardForAutoPromptCacheKey(t, account, 22, []byte(autoPCKTurn1))

	keyA := gjson.GetBytes(tenantA.body, "prompt_cache_key").String()
	require.NotEmpty(t, keyA)
	require.Equal(t, keyA, gjson.GetBytes(tenantA2.body, "prompt_cache_key").String())
	require.NotEqual(t, keyA, gjson.GetBytes(tenantB.body, "prompt_cache_key").String(), "identical content from another API key must not share a key")
	require.Empty(t, tenantA.header.Get("session_id"), "API key upstreams get the body field only")
	require.Empty(t, tenantA.header.Get("conversation_id"))
}

func TestForwardSkipsPromptCacheKeyForAPIKeyWhenOnlyOAuthScope(t *testing.T) {
	setOpenAIAutoPromptCacheKeyScopesForTest(t, OpenAIAutoPromptCacheKeyScopes{CodexOAuth: true})
	for _, passthrough := range []bool{false, true} {
		got := forwardForAutoPromptCacheKey(t, autoPCKAPIKeyAccount(passthrough), 21, []byte(autoPCKTurn1))
		require.False(t, gjson.GetBytes(got.body, "prompt_cache_key").Exists(), "passthrough=%v", passthrough)
	}
}
