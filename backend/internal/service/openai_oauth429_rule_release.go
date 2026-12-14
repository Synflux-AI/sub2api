package service

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// openAIOAuth429SeenCountKey 是 gin.Context 上「本请求内每个账号已见过几次瞬时
// OAuth 429」的计数键，值类型 map[int64]int（账号 ID → 次数）。
const openAIOAuth429SeenCountKey = "openai_oauth429_seen_count"

// observeOpenAIOAuth429ForRules 记录一次 OAuth 瞬时 429，并返回是否应放行给错误
// 处理规则。
//
// 内置状态机对同号 OAuth 429 先原地重试一次；同一请求里同一账号第 2 次及以后的
// 瞬时 429 说明重试没救回来，此时返回 true，让规则（而不是内置独占）决定后续动作。
// 配额类 429（5h/7d 窗口耗尽、带 reset 时间）、非 OAuth 账号、非 429、c == nil
// 一律返回 false 且不计数，行为与此前完全一致。
func observeOpenAIOAuth429ForRules(c *gin.Context, account *Account, statusCode int, header http.Header, body []byte) bool {
	if c == nil || account == nil || !account.IsOpenAIOAuthLike() || statusCode != http.StatusTooManyRequests {
		return false
	}
	if disposition, _ := classifyOpenAIOAuth429(header, body); disposition != openAIOAuth429Transient {
		return false
	}
	counts, _ := c.Get(openAIOAuth429SeenCountKey)
	seen, _ := counts.(map[int64]int)
	if seen == nil {
		seen = make(map[int64]int)
	}
	n := seen[account.ID]
	seen[account.ID] = n + 1
	c.Set(openAIOAuth429SeenCountKey, seen)
	return n >= 1
}

// resetOpenAIOAuth429SeenCount 清空本 gin.Context 上的 OAuth 429 计数。
// WS 桥接的 gin.Context 是连接级、跨轮复用的，每轮开始时必须重置，否则后续轮的
// 第 1 次 429 会被误判为第 2 次而跳过内置的同号重试。
func resetOpenAIOAuth429SeenCount(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(openAIOAuth429SeenCountKey, nil)
}
