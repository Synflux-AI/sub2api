package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/sjson"
)

// 原生 /v1/responses 缺 prompt_cache_key 时按会话补 key（#387）。
//
// Codex OAuth 上游只在请求带会话 key（据此出站 session_id / conversation_id）时
// 才命中会话内缓存；同号、同前缀不够。key 取自调度用的会话粘性 hash，保证同一
// 会话路由到同一账号、且带同一个 key。

const (
	OpenAIAutoPromptCacheKeyScopeCodexOAuth = "codex_oauth"
	OpenAIAutoPromptCacheKeyScopeAPIKey     = "apikey"

	openAIAutoPromptCacheKeyPrefix = "sub2api_auto_"

	// openAIStickySessionHashContextKey 在 gin context 中携带 GenerateSessionHash
	// 的结果，供 Forward 派生补注入的 prompt_cache_key，避免重复扫描大请求体。
	openAIStickySessionHashContextKey = "openai_sticky_session_hash"
)

// OpenAIAutoPromptCacheKeyScopes 补 key 生效的账号范围；零值表示关闭。
type OpenAIAutoPromptCacheKeyScopes struct {
	CodexOAuth bool
	APIKey     bool
}

func defaultOpenAIAutoPromptCacheKeyScopes() OpenAIAutoPromptCacheKeyScopes {
	return OpenAIAutoPromptCacheKeyScopes{CodexOAuth: true}
}

// appliesTo 判断该账号是否在补 key 范围内。API Key 只限 openai 平台：
// deepseek / ollama cloud 等兼容上游不一定接受该字段。
func (s OpenAIAutoPromptCacheKeyScopes) appliesTo(account *Account) bool {
	if account == nil {
		return false
	}
	if account.UsesOpenAICodexProtocol() {
		return s.CodexOAuth
	}
	return s.APIKey && account.IsOpenAIApiKey()
}

// List 返回规范顺序的范围列表，用于落库与接口回显。
func (s OpenAIAutoPromptCacheKeyScopes) List() []string {
	out := make([]string, 0, 2)
	if s.CodexOAuth {
		out = append(out, OpenAIAutoPromptCacheKeyScopeCodexOAuth)
	}
	if s.APIKey {
		out = append(out, OpenAIAutoPromptCacheKeyScopeAPIKey)
	}
	return out
}

func openAIAutoPromptCacheKeyScopesFromList(values []string) (OpenAIAutoPromptCacheKeyScopes, []string) {
	var scopes OpenAIAutoPromptCacheKeyScopes
	var unknown []string
	for _, v := range values {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case OpenAIAutoPromptCacheKeyScopeCodexOAuth:
			scopes.CodexOAuth = true
		case OpenAIAutoPromptCacheKeyScopeAPIKey:
			scopes.APIKey = true
		default:
			unknown = append(unknown, v)
		}
	}
	return scopes, unknown
}

// NormalizeOpenAIAutoPromptCacheKeyScopes 校验并规范化写入值；未知范围返回 400。
func NormalizeOpenAIAutoPromptCacheKeyScopes(values []string) ([]string, error) {
	scopes, unknown := openAIAutoPromptCacheKeyScopesFromList(values)
	if len(unknown) > 0 {
		return nil, infraerrors.Newf(http.StatusBadRequest, "INVALID_OPENAI_AUTO_PROMPT_CACHE_KEY_SCOPES",
			"unknown scope %q; allowed: %s, %s", unknown[0], OpenAIAutoPromptCacheKeyScopeCodexOAuth, OpenAIAutoPromptCacheKeyScopeAPIKey)
	}
	return scopes.List(), nil
}

// parseOpenAIAutoPromptCacheKeyScopesSetting 解析落库值。未设置或非法 JSON 回退默认
// （仅 Codex OAuth）；空数组表示关闭；未知条目跳过。
func parseOpenAIAutoPromptCacheKeyScopesSetting(raw string) OpenAIAutoPromptCacheKeyScopes {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultOpenAIAutoPromptCacheKeyScopes()
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return defaultOpenAIAutoPromptCacheKeyScopes()
	}
	scopes, _ := openAIAutoPromptCacheKeyScopesFromList(values)
	return scopes
}

// deriveOpenAIAutoPromptCacheKey 由 API Key ID 与会话粘性 hash 派生 key。混入 API Key ID：
// API Key 账号的上游常是另一个网关，所有下游租户共用同一把上游 key，只按内容派生
// 会让不同租户的同内容会话在上游碰撞。OAuth 出站另有 isolateOpenAIUpstreamSessionID。
func deriveOpenAIAutoPromptCacheKey(apiKeyID int64, sessionHash string) string {
	sessionHash = strings.TrimSpace(sessionHash)
	if sessionHash == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("v1|" + strconv.FormatInt(apiKeyID, 10) + "|" + sessionHash))
	return openAIAutoPromptCacheKeyPrefix + hex.EncodeToString(sum[:16])
}

func setOpenAIStickySessionHash(c *gin.Context, sessionHash string) {
	if c == nil {
		return
	}
	c.Set(openAIStickySessionHashContextKey, sessionHash)
}

func (s *OpenAIGatewayService) openAIAutoPromptCacheKeyScopes(c *gin.Context) OpenAIAutoPromptCacheKeyScopes {
	if s != nil && s.settingService != nil && c != nil && c.Request != nil {
		return s.settingService.GetOpenAIAutoPromptCacheKeyScopes(c.Request.Context())
	}
	cached, ok := gatewayForwardingCache.Load().(*cachedGatewayForwardingSettings)
	if !ok || cached == nil {
		return OpenAIAutoPromptCacheKeyScopes{}
	}
	return cached.openAIAutoPromptCacheKeyScopes
}

// injectOpenAIAutoPromptCacheKey 在请求未带 prompt_cache_key、账号在已开启范围内时，
// 把由会话粘性 hash 派生的 key 写入 body。之后的出站逻辑与客户端自带 key 完全一致
// （OAuth 账号作用域改写、session_id / conversation_id 头）。
func (s *OpenAIGatewayService) injectOpenAIAutoPromptCacheKey(c *gin.Context, account *Account, body []byte, view openAIRequestView) ([]byte, bool, error) {
	if c == nil || view.PromptCacheKey != "" || isOpenAIResponsesCompactPath(c) {
		return body, false, nil
	}
	if !s.openAIAutoPromptCacheKeyScopes(c).appliesTo(account) {
		return body, false, nil
	}
	key := deriveOpenAIAutoPromptCacheKey(getAPIKeyIDFromContext(c), strings.TrimSpace(c.GetString(openAIStickySessionHashContextKey)))
	if key == "" {
		return body, false, nil
	}
	next, err := sjson.SetBytes(body, "prompt_cache_key", key)
	if err != nil {
		return body, false, err
	}
	return next, true, nil
}
