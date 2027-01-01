//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func newPromptCacheMetaSSEHTTPUpstream(sse string) *httpUpstreamRecorder {
	return &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "x-request-id": []string{"rid-cache"}},
		Body:       io.NopCloser(strings.NewReader(sse)),
	}}
}

func newPromptCacheMetaJSONHTTPUpstream(body string) *httpUpstreamRecorder {
	return &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"rid-cache-json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}}
}

const promptCacheMetaCompletedSSE = "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_pc_1\",\"model\":\"gpt-5.4\",\"status\":\"completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":2}}}\n\n"

func TestForwardPromptCacheMeta_HTTPResponses(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("codex_cli_apikey_preserves_client_key_and_retention", func(t *testing.T) {
		setOpenAIAutoPromptCacheKeyScopesForTest(t, OpenAIAutoPromptCacheKeyScopes{})
		upstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
		account := autoPCKAPIKeyAccount(false)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set("User-Agent", codexCLIUserAgent)
		c.Request.Header.Set("originator", "codex_cli_rs")
		c.Set("api_key", &APIKey{ID: 71})

		body := []byte(`{"model":"gpt-5.4","stream":true,"prompt_cache_key":"client-key-1","prompt_cache_retention":"24h","input":"hi"}`)
		result, err := svc.Forward(context.Background(), c, account, body)
		require.NoError(t, err)
		require.Equal(t, PromptCacheKeySourceClient, result.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey("client-key-1"), result.PromptCacheKeyHash)
		require.Equal(t, "24h", result.PromptCacheRetention)
	})

	t.Run("non_codex_apikey_strips_retention", func(t *testing.T) {
		setOpenAIAutoPromptCacheKeyScopesForTest(t, OpenAIAutoPromptCacheKeyScopes{})
		upstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
		account := autoPCKAPIKeyAccount(false)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set("User-Agent", "unit-test-client/1.0")
		c.Set("api_key", &APIKey{ID: 72})

		body := []byte(`{"model":"gpt-5.4","stream":true,"prompt_cache_key":"client-key-2","prompt_cache_retention":"24h","input":"hi"}`)
		result, err := svc.Forward(context.Background(), c, account, body)
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(upstream.lastBody, "prompt_cache_retention").Exists())
		require.Equal(t, PromptCacheKeySourceClient, result.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey("client-key-2"), result.PromptCacheKeyHash)
		require.Equal(t, "", result.PromptCacheRetention)
	})

	t.Run("oauth_account_scoping_hashes_effective_outgoing_key_and_strips_retention", func(t *testing.T) {
		setOpenAIAutoPromptCacheKeyScopesForTest(t, OpenAIAutoPromptCacheKeyScopes{})
		upstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
		account := autoPCKOAuthAccount(false)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set("User-Agent", codexCLIUserAgent)
		c.Request.Header.Set("originator", "codex_cli_rs")
		c.Set("api_key", &APIKey{ID: 73})

		body := []byte(`{"model":"gpt-5.4","stream":true,"store":false,"prompt_cache_key":"raw-client-key","prompt_cache_retention":"24h","input":[{"type":"message","role":"user","content":"hi"}]}`)
		result, err := svc.Forward(context.Background(), c, account, body)
		require.NoError(t, err)
		outgoingKey := gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String()
		require.NotEmpty(t, outgoingKey)
		require.NotEqual(t, "raw-client-key", outgoingKey, "OAuth account scoping must rewrite prompt_cache_key")
		require.False(t, gjson.GetBytes(upstream.lastBody, "prompt_cache_retention").Exists())
		require.Equal(t, PromptCacheKeySourceClient, result.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey(outgoingKey), result.PromptCacheKeyHash)
		require.NotEqual(t, HashPromptCacheKey("raw-client-key"), result.PromptCacheKeyHash)
		require.Equal(t, "", result.PromptCacheRetention)
	})

	t.Run("auto_sticky_apikey_and_oauth", func(t *testing.T) {
		setOpenAIAutoPromptCacheKeyScopesForTest(t, OpenAIAutoPromptCacheKeyScopes{CodexOAuth: true, APIKey: true})
		for _, tc := range []struct {
			name    string
			account *Account
		}{
			{name: "apikey", account: autoPCKAPIKeyAccount(false)},
			{name: "oauth", account: autoPCKOAuthAccount(false)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				upstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				c.Request.Header.Set("User-Agent", "unit-test-client/1.0")
				c.Set("api_key", &APIKey{ID: 74})
				body := []byte(autoPCKTurn1)
				require.NotEmpty(t, svc.GenerateSessionHash(c, body))

				result, err := svc.Forward(context.Background(), c, tc.account, body)
				require.NoError(t, err)
				outgoingKey := gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String()
				require.NotEmpty(t, outgoingKey)
				require.Equal(t, PromptCacheKeySourceAutoSticky, result.PromptCacheKeySource)
				require.Equal(t, HashPromptCacheKey(outgoingKey), result.PromptCacheKeyHash)
				if tc.name == "apikey" {
					require.True(t, strings.HasPrefix(outgoingKey, openAIAutoPromptCacheKeyPrefix))
				}
			})
		}
	})

	t.Run("oauth_header_fallback", func(t *testing.T) {
		setOpenAIAutoPromptCacheKeyScopesForTest(t, OpenAIAutoPromptCacheKeyScopes{})
		upstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
		account := autoPCKOAuthAccount(false)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set("User-Agent", "unit-test-client/1.0")
		c.Request.Header.Set("X-Session-Id", "explicit-header-session")
		SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
		c.Set("api_key", &APIKey{ID: 75})

		body := []byte(`{"model":"gpt-5.4","stream":true,"store":false,"input":[{"type":"message","role":"user","content":"hi"}]}`)
		result, err := svc.Forward(context.Background(), c, account, body)
		require.NoError(t, err)
		outgoingKey := gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String()
		require.NotEmpty(t, outgoingKey)
		require.Equal(t, PromptCacheKeySourceHeaderFallback, result.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey(outgoingKey), result.PromptCacheKeyHash)
	})

	t.Run("messages_bridge_prefix_key_apikey_vs_oauth_strip", func(t *testing.T) {
		setOpenAIAutoPromptCacheKeyScopesForTest(t, OpenAIAutoPromptCacheKeyScopes{})
		body := []byte(`{"model":"gpt-5.4","stream":true,"store":false,"prompt_cache_key":"anthropic-cache-0123456789abcdef","input":[{"type":"message","role":"user","content":"hi"}]}`)

		apiUpstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
		apiSvc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: apiUpstream, toolCorrector: NewCodexToolCorrector()}
		cAPI, _ := gin.CreateTestContext(httptest.NewRecorder())
		cAPI.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		cAPI.Request.Header.Set("User-Agent", "unit-test-client/1.0")
		cAPI.Set("api_key", &APIKey{ID: 76})
		apiRes, err := apiSvc.Forward(context.Background(), cAPI, autoPCKAPIKeyAccount(false), body)
		require.NoError(t, err)
		require.Equal(t, PromptCacheKeySourceCompatDerived, apiRes.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey("anthropic-cache-0123456789abcdef"), apiRes.PromptCacheKeyHash)

		oauthUpstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
		oauthSvc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: oauthUpstream, toolCorrector: NewCodexToolCorrector()}
		cOAuth, _ := gin.CreateTestContext(httptest.NewRecorder())
		cOAuth.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		cOAuth.Request.Header.Set("User-Agent", "unit-test-client/1.0")
		cOAuth.Set("api_key", &APIKey{ID: 77})
		oauthRes, err := oauthSvc.Forward(context.Background(), cOAuth, autoPCKOAuthAccount(false), body)
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(oauthUpstream.lastBody, "prompt_cache_key").Exists())
		require.Equal(t, "", oauthRes.PromptCacheKeySource)
		require.Equal(t, "", oauthRes.PromptCacheKeyHash)
	})

	t.Run("passthrough_apikey_normalizes_retention_and_oauth_strips_it", func(t *testing.T) {
		setOpenAIAutoPromptCacheKeyScopesForTest(t, OpenAIAutoPromptCacheKeyScopes{})
		body := []byte(`{"model":"gpt-5.4","stream":true,"store":false,"prompt_cache_key":"pt-key-1","prompt_cache_retention":"in-memory","input":[{"type":"message","role":"user","content":"hi"}]}`)

		apiUpstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
		apiSvc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: apiUpstream, toolCorrector: NewCodexToolCorrector()}
		cAPI, _ := gin.CreateTestContext(httptest.NewRecorder())
		cAPI.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		cAPI.Set("api_key", &APIKey{ID: 78})
		apiRes, err := apiSvc.Forward(context.Background(), cAPI, autoPCKAPIKeyAccount(true), body)
		require.NoError(t, err)
		require.Equal(t, PromptCacheKeySourceClient, apiRes.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey("pt-key-1"), apiRes.PromptCacheKeyHash)
		require.Equal(t, "in_memory", apiRes.PromptCacheRetention)

		oauthUpstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
		oauthSvc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: oauthUpstream, toolCorrector: NewCodexToolCorrector()}
		cOAuth, _ := gin.CreateTestContext(httptest.NewRecorder())
		cOAuth.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		cOAuth.Set("api_key", &APIKey{ID: 79})
		oauthRes, err := oauthSvc.Forward(context.Background(), cOAuth, autoPCKOAuthAccount(true), body)
		require.NoError(t, err)
		outgoingKey := gjson.GetBytes(oauthUpstream.lastBody, "prompt_cache_key").String()
		require.NotEmpty(t, outgoingKey)
		require.NotEqual(t, "pt-key-1", outgoingKey)
		require.Equal(t, PromptCacheKeySourceClient, oauthRes.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey(outgoingKey), oauthRes.PromptCacheKeyHash)
		require.Equal(t, "", oauthRes.PromptCacheRetention)
	})
}

func TestForwardAsChatCompletionsPromptCacheMeta(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("compat_derived_apikey_and_oauth", func(t *testing.T) {
		body := []byte(`{"model":"gpt-5.4","stream":false,"messages":[{"role":"user","content":"hello"}]}`)
		for _, tc := range []struct {
			name    string
			account *Account
		}{
			{name: "apikey", account: autoPCKAPIKeyAccount(false)},
			{name: "oauth", account: autoPCKOAuthAccount(false)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				upstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
				c.Set("api_key", &APIKey{ID: 81})

				result, err := svc.ForwardAsChatCompletions(context.Background(), c, tc.account, body, "", "")
				require.NoError(t, err)
				outgoingKey := gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String()
				require.NotEmpty(t, outgoingKey)
				require.Equal(t, PromptCacheKeySourceCompatDerived, result.PromptCacheKeySource)
				require.Equal(t, HashPromptCacheKey(outgoingKey), result.PromptCacheKeyHash)
				require.Equal(t, "", result.PromptCacheRetention)
			})
		}
	})

	t.Run("responses_shape_client_key_and_strips_retention", func(t *testing.T) {
		upstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Set("api_key", &APIKey{ID: 82})

		body := []byte(`{"model":"gpt-5.4","stream":false,"prompt_cache_key":"cursor-key-1","prompt_cache_retention":"24h","input":[{"role":"user","content":"hi"}]}`)
		result, err := svc.ForwardAsChatCompletions(context.Background(), c, autoPCKAPIKeyAccount(false), body, "header-sess", "")
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(upstream.lastBody, "prompt_cache_retention").Exists())
		require.Equal(t, PromptCacheKeySourceClient, result.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey("cursor-key-1"), result.PromptCacheKeyHash)
		require.Equal(t, "", result.PromptCacheRetention)
	})

	t.Run("responses_shape_header_fallback_when_body_key_absent", func(t *testing.T) {
		upstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Set("api_key", &APIKey{ID: 83})

		body := []byte(`{"model":"gpt-5.4","stream":false,"input":[{"role":"user","content":"hi"}]}`)
		result, err := svc.ForwardAsChatCompletions(context.Background(), c, autoPCKAPIKeyAccount(false), body, "header-sess-2", "")
		require.NoError(t, err)
		require.Equal(t, PromptCacheKeySourceHeaderFallback, result.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey("header-sess-2"), result.PromptCacheKeyHash)
	})

	t.Run("raw_chat_completions_preserves_openai_and_strips_grok", func(t *testing.T) {
		rawResp := `{"id":"chatcmpl_1","model":"gpt-4o","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`
		openAIUpstream := newPromptCacheMetaJSONHTTPUpstream(rawResp)
		openAISvc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: openAIUpstream, toolCorrector: NewCodexToolCorrector()}
		openAIAccount := &Account{
			ID: 84, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
			Status: StatusActive, Schedulable: true,
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://upstream.example.com"},
			Extra:       map[string]any{"openai_responses_supported": false},
		}
		cOAI, _ := gin.CreateTestContext(httptest.NewRecorder())
		cOAI.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		cOAI.Set("api_key", &APIKey{ID: 84})
		rawBody := []byte(`{"model":"gpt-4o","stream":false,"prompt_cache_key":"raw-cc-key","prompt_cache_retention":"24h","messages":[{"role":"user","content":"hi"}]}`)
		oaiRes, err := openAISvc.ForwardAsChatCompletions(context.Background(), cOAI, openAIAccount, rawBody, "", "")
		require.NoError(t, err)
		require.Equal(t, PromptCacheKeySourceClient, oaiRes.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey("raw-cc-key"), oaiRes.PromptCacheKeyHash)
		require.Equal(t, "24h", oaiRes.PromptCacheRetention)

		grokUpstream := newPromptCacheMetaJSONHTTPUpstream(rawResp)
		grokSvc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: grokUpstream, toolCorrector: NewCodexToolCorrector()}
		grokAccount := &Account{
			ID: 85, Platform: PlatformGrok, Type: AccountTypeAPIKey, Concurrency: 1,
			Status: StatusActive, Schedulable: true,
			Credentials: map[string]any{"api_key": "sk-grok", "base_url": "https://upstream.example.com"},
		}
		cGrok, _ := gin.CreateTestContext(httptest.NewRecorder())
		cGrok.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		cGrok.Set("api_key", &APIKey{ID: 85})
		grokBody := []byte(`{"model":"grok-4.5","stream":false,"prompt_cache_key":"grok-stripped-key","messages":[{"role":"user","content":"hi"}]}`)
		grokRes, err := grokSvc.ForwardAsChatCompletions(context.Background(), cGrok, grokAccount, grokBody, "", "")
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(grokUpstream.lastBody, "prompt_cache_key").Exists())
		require.Equal(t, "", grokRes.PromptCacheKeySource)
		require.Equal(t, "", grokRes.PromptCacheKeyHash)
	})
}

func TestForwardAlphaSearchPromptCacheMeta_AlwaysEmpty(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"id":"search-1","model":"gpt-5.4","commands":{"search_query":[{"q":"news"}]},"prompt_cache_key":"stripped-key","prompt_cache_retention":"24h"}`)
	upstream := newPromptCacheMetaJSONHTTPUpstream(`{"output":"ok"}`)
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/alpha/search", bytes.NewReader(body))
	account := &Account{
		ID: 86, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://upstream.example.com"},
	}

	result, err := svc.ForwardAlphaSearch(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, gjson.GetBytes(upstream.lastBody, "prompt_cache_key").Exists())
	require.False(t, gjson.GetBytes(upstream.lastBody, "prompt_cache_retention").Exists())
	require.Equal(t, "", result.PromptCacheKeySource)
	require.Equal(t, "", result.PromptCacheKeyHash)
	require.Equal(t, "", result.PromptCacheRetention)
}

func TestOpenAIWSV2PromptCacheMeta_CaptureAndTurnIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("forwardOpenAIWSV2_captures_effective_payload_meta", func(t *testing.T) {
		setOpenAIAutoPromptCacheKeyScopesForTest(t, OpenAIAutoPromptCacheKeyScopes{})
		cfg := &config.Config{}
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.APIKeyEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
		cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
		cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
		cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

		captureConn := &openAIWSCaptureConn{events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_wsv2_pc","model":"gpt-5.4","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}`),
		}}
		pool := newOpenAIWSConnPool(cfg)
		pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: captureConn})
		svc := &OpenAIGatewayService{
			cfg:              cfg,
			httpUpstream:     &httpUpstreamRecorder{},
			cache:            &stubGatewayCache{},
			openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
			toolCorrector:    NewCodexToolCorrector(),
			openaiWSPool:     pool,
		}
		account := &Account{
			ID: 5901, Name: "ws-v2-pc", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-test"},
			Extra:       map[string]any{"responses_websockets_v2_enabled": true},
		}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set("User-Agent", codexCLIUserAgent)
		c.Request.Header.Set("originator", "codex_cli_rs")
		body := []byte(`{"model":"gpt-5.4","stream":true,"prompt_cache_key":"ws-v2-key","prompt_cache_retention":"in-memory","input":[{"type":"input_text","text":"hi"}]}`)

		result, err := svc.Forward(context.Background(), c, account, body)
		require.NoError(t, err)
		require.True(t, result.OpenAIWSMode)
		require.Equal(t, PromptCacheKeySourceClient, result.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey("ws-v2-key"), result.PromptCacheKeyHash)
		require.Equal(t, "in_memory", result.PromptCacheRetention)
	})

	t.Run("ingress_native_ws_isolates_turns", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.OAuthEnabled = true
		cfg.Gateway.OpenAIWS.APIKeyEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
		cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
		cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
		cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

		captureConn := &openAIWSCaptureConn{events: [][]byte{
			[]byte(`{"type":"response.completed","response":{"id":"resp_turn_1","model":"gpt-5.4","usage":{"input_tokens":1,"output_tokens":1}}}`),
			[]byte(`{"type":"response.completed","response":{"id":"resp_turn_2","model":"gpt-5.4","usage":{"input_tokens":1,"output_tokens":1}}}`),
		}}
		pool := newOpenAIWSConnPool(cfg)
		pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: captureConn})
		svc := &OpenAIGatewayService{
			cfg:              cfg,
			httpUpstream:     &httpUpstreamRecorder{},
			cache:            &stubGatewayCache{},
			openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
			toolCorrector:    NewCodexToolCorrector(),
			openaiWSPool:     pool,
		}
		account := &Account{
			ID: 5902, Name: "ws-ingress-pc", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-test"},
			Extra:       map[string]any{"responses_websockets_v2_enabled": true},
		}

		resultsCh := make(chan *OpenAIForwardResult, 2)
		serverErrCh := make(chan error, 1)
		hooks := &OpenAIWSIngressHooks{
			AfterTurn: func(_ int, result *OpenAIForwardResult, turnErr error) {
				if turnErr == nil && result != nil {
					resultsCh <- result
				}
			},
		}
		wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
			if err != nil {
				serverErrCh <- err
				return
			}
			defer func() { _ = conn.CloseNow() }()
			ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ginCtx.Request = r.Clone(r.Context())
			ginCtx.Request.Header = r.Header.Clone()
			ginCtx.Request.Header.Set("User-Agent", "unit-test-agent/1.0")
			readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			msgType, firstMessage, readErr := conn.Read(readCtx)
			cancel()
			if readErr != nil {
				serverErrCh <- readErr
				return
			}
			if msgType != coderws.MessageText && msgType != coderws.MessageBinary {
				serverErrCh <- errors.New("unexpected ws message type")
				return
			}
			serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, hooks)
		}))
		defer wsServer.Close()

		dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
		cancelDial()
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		writeTurn := func(payload string) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			require.NoError(t, clientConn.Write(ctx, coderws.MessageText, []byte(payload)))
		}
		readTurn := func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _, readErr := clientConn.Read(ctx)
			require.NoError(t, readErr)
		}

		writeTurn(`{"type":"response.create","model":"gpt-5.4","prompt_cache_key":"turn-1-key","prompt_cache_retention":"24h","input":"hello"}`)
		readTurn()
		writeTurn(`{"type":"response.create","model":"gpt-5.4","input":"follow up"}`)
		readTurn()
		_ = clientConn.Close(coderws.StatusNormalClosure, "")
		require.NoError(t, <-serverErrCh)

		turn1 := <-resultsCh
		turn2 := <-resultsCh
		require.Equal(t, PromptCacheKeySourceClient, turn1.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey("turn-1-key"), turn1.PromptCacheKeyHash)
		require.Equal(t, "24h", turn1.PromptCacheRetention)
		require.Equal(t, "", turn2.PromptCacheKeySource)
		require.Equal(t, "", turn2.PromptCacheKeyHash)
		require.Equal(t, "", turn2.PromptCacheRetention)
	})

	t.Run("http_bridge_isolates_turns", func(t *testing.T) {
		account := &Account{ID: 5903, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)

		svc1 := &OpenAIGatewayService{
			cfg:          &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}},
			httpUpstream: newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE),
		}
		p1 := []byte(`{"type":"response.create","model":"gpt-5.4","prompt_cache_key":"bridge-k1","prompt_cache_retention":"in-memory","input":"hi"}`)
		r1, err := svc1.proxyOpenAIWSHTTPBridgeTurn(context.Background(), c, account, "sk-test", p1, len(p1), "gpt-5.4", "", "", "", "", PromptCacheKeySourceClient, 1, nil, func([]byte) error { return nil })
		require.NoError(t, err)
		require.Equal(t, PromptCacheKeySourceClient, r1.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey("bridge-k1"), r1.PromptCacheKeyHash)
		require.Equal(t, "in_memory", r1.PromptCacheRetention)

		svc2 := &OpenAIGatewayService{
			cfg:          &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}},
			httpUpstream: newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE),
		}
		p2 := []byte(`{"type":"response.create","model":"gpt-5.4","input":"next"}`)
		r2, err := svc2.proxyOpenAIWSHTTPBridgeTurn(context.Background(), c, account, "sk-test", p2, len(p2), "gpt-5.4", "", "", "", "", "", 2, nil, func([]byte) error { return nil })
		require.NoError(t, err)
		require.Equal(t, "", r2.PromptCacheKeySource)
		require.Equal(t, "", r2.PromptCacheKeyHash)
		require.Equal(t, "", r2.PromptCacheRetention)
	})

	t.Run("passthrough_ws_isolates_turns", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.APIKeyEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
		cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
		cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

		upstreamConn := newStagedPassthroughConn()
		svc := &OpenAIGatewayService{
			cfg:                       cfg,
			httpUpstream:              &httpUpstreamRecorder{},
			cache:                     &stubGatewayCache{},
			openaiWSResolver:          NewOpenAIWSProtocolResolver(cfg),
			toolCorrector:             NewCodexToolCorrector(),
			openaiWSPassthroughDialer: &stagedPassthroughDialer{conn: upstreamConn},
		}
		account := &Account{
			ID: 5904, Name: "ws-pt-pc", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Status: StatusActive, Schedulable: true, Concurrency: 1,
			Credentials: map[string]any{"api_key": "sk-test"},
			Extra:       map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModePassthrough},
		}

		resultsCh := make(chan *OpenAIForwardResult, 2)
		serverErrCh := make(chan error, 1)
		hooks := &OpenAIWSIngressHooks{
			AfterTurn: func(_ int, result *OpenAIForwardResult, turnErr error) {
				if turnErr == nil && result != nil {
					resultsCh <- result
				}
			},
		}
		wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
			if err != nil {
				serverErrCh <- err
				return
			}
			defer func() { _ = conn.CloseNow() }()
			ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ginCtx.Request = r.Clone(r.Context())
			ginCtx.Request.Header = r.Header.Clone()
			ginCtx.Request.Header.Set("User-Agent", "unit-test-agent/1.0")
			readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			_, firstMessage, readErr := conn.Read(readCtx)
			cancel()
			if readErr != nil {
				serverErrCh <- readErr
				return
			}
			serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, hooks)
		}))
		defer wsServer.Close()

		dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
		clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
		cancelDial()
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		writeTurn := func(payload string) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			require.NoError(t, clientConn.Write(ctx, coderws.MessageText, []byte(payload)))
		}
		readTurn := func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _, readErr := clientConn.Read(ctx)
			require.NoError(t, readErr)
		}

		waitUpstreamWrite := func() []byte {
			t.Helper()
			select {
			case frame := <-upstreamConn.writes:
				return frame
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for upstream passthrough write")
				return nil
			}
		}
		waitTurnResult := func() *OpenAIForwardResult {
			t.Helper()
			select {
			case res := <-resultsCh:
				return res
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for passthrough turn result")
				return nil
			}
		}

		writeTurn(`{"type":"response.create","model":"gpt-5.4","prompt_cache_key":"pt-turn-1","prompt_cache_retention":"24h","input":"hello"}`)
		require.Equal(t, "pt-turn-1", gjson.GetBytes(waitUpstreamWrite(), "prompt_cache_key").String())
		upstreamConn.Send(`{"type":"response.completed","response":{"id":"resp_pt_1","model":"gpt-5.4","usage":{"input_tokens":1,"output_tokens":1}}}`)
		readTurn()
		turn1 := waitTurnResult()

		writeTurn(`{"type":"response.create","model":"gpt-5.4","input":"follow up"}`)
		require.False(t, gjson.GetBytes(waitUpstreamWrite(), "prompt_cache_key").Exists())
		upstreamConn.Send(`{"type":"response.completed","response":{"id":"resp_pt_2","model":"gpt-5.4","usage":{"input_tokens":1,"output_tokens":1}}}`)
		readTurn()
		turn2 := waitTurnResult()

		_ = clientConn.Close(coderws.StatusNormalClosure, "")
		require.NoError(t, <-serverErrCh)

		require.Equal(t, PromptCacheKeySourceClient, turn1.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey("pt-turn-1"), turn1.PromptCacheKeyHash)
		require.Equal(t, "24h", turn1.PromptCacheRetention)
		require.Equal(t, "", turn2.PromptCacheKeySource)
		require.Equal(t, "", turn2.PromptCacheKeyHash)
		require.Equal(t, "", turn2.PromptCacheRetention)
	})
}

func TestForwardAsAnthropicPromptCacheMeta(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gpt-5.4","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`)

	t.Run("apikey_keeps_compat_derived_key", func(t *testing.T) {
		upstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		c.Set("api_key", &APIKey{ID: 87})

		result, err := svc.ForwardAsAnthropic(context.Background(), c, autoPCKAPIKeyAccount(false), body, "", "")
		require.NoError(t, err)
		outgoingKey := gjson.GetBytes(upstream.lastBody, "prompt_cache_key").String()
		require.NotEmpty(t, outgoingKey)
		require.Equal(t, PromptCacheKeySourceCompatDerived, result.PromptCacheKeySource)
		require.Equal(t, HashPromptCacheKey(outgoingKey), result.PromptCacheKeyHash)
		require.Equal(t, "", result.PromptCacheRetention)
	})

	t.Run("oauth_codex_strips_key", func(t *testing.T) {
		upstream := newPromptCacheMetaSSEHTTPUpstream(promptCacheMetaCompletedSSE)
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		c.Set("api_key", &APIKey{ID: 88})

		result, err := svc.ForwardAsAnthropic(context.Background(), c, autoPCKOAuthAccount(false), body, "", "")
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(upstream.lastBody, "prompt_cache_key").Exists())
		require.Equal(t, "", result.PromptCacheKeySource)
		require.Equal(t, "", result.PromptCacheKeyHash)
		require.Equal(t, "", result.PromptCacheRetention)
	})
}

func TestOpenAIRecordUsage_PersistsNormalizedPromptCacheMeta(t *testing.T) {
	t.Run("valid_values_from_forward_result", func(t *testing.T) {
		repo := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
		err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:            "req_pc_valid",
				Usage:                OpenAIUsage{InputTokens: 10, OutputTokens: 5},
				Model:                "gpt-5.4",
				Duration:             time.Second,
				PromptCacheKeySource: PromptCacheKeySourceAutoSticky,
				PromptCacheKeyHash:   "0123456789ABCDEF",
				PromptCacheRetention: "in-memory",
			},
			APIKey:  &APIKey{ID: 102},
			User:    &User{ID: 202},
			Account: &Account{ID: 302},
		})
		require.NoError(t, err)
		require.NotNil(t, repo.lastLog)
		require.NotNil(t, repo.lastLog.PromptCacheKeySource)
		require.Equal(t, PromptCacheKeySourceAutoSticky, *repo.lastLog.PromptCacheKeySource)
		require.NotNil(t, repo.lastLog.PromptCacheKeyHash)
		require.Equal(t, "0123456789abcdef", *repo.lastLog.PromptCacheKeyHash)
		require.NotNil(t, repo.lastLog.PromptCacheRetention)
		require.Equal(t, "in_memory", *repo.lastLog.PromptCacheRetention)
	})

	t.Run("invalid_or_empty_hash_clears_source_and_bad_retention", func(t *testing.T) {
		repo := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
		err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:            "req_pc_invalid",
				Usage:                OpenAIUsage{InputTokens: 10, OutputTokens: 5},
				Model:                "gpt-5.4",
				Duration:             time.Second,
				PromptCacheKeySource: PromptCacheKeySourceClient,
				PromptCacheKeyHash:   "not-hex",
				PromptCacheRetention: "bad value!",
			},
			APIKey:  &APIKey{ID: 102},
			User:    &User{ID: 202},
			Account: &Account{ID: 302},
		})
		require.NoError(t, err)
		require.NotNil(t, repo.lastLog)
		require.Nil(t, repo.lastLog.PromptCacheKeySource)
		require.Nil(t, repo.lastLog.PromptCacheKeyHash)
		require.Nil(t, repo.lastLog.PromptCacheRetention)
	})
}
