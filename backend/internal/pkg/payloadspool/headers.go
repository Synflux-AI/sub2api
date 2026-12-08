package payloadspool

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// 请求头 / 响应头留存（Issue #384）。三组头都以「已脱敏的 JSON 文本」写进行内的字符串字段，
// 形状是公开契约（下游 Vector / ClickHouse / 管理台依赖）：
//
//	request_headers / response_headers: {"name":["v1","v2"],...}，名字小写、按字母序
//	upstream_response_headers: [{"attempt":1,"account_id":12,"status":429,"headers":{...}},...]
//
// 超出上限时对象里追加 "_dropped_headers":["N"]；单个值超长时截断并以 truncatedValueSuffix 结尾。
const (
	// RedactedValue 是敏感头脱敏后的值。不保留任何前缀/后缀（Bearer、sk- 等）。
	RedactedValue = "[REDACTED]"
	// MaxHeaderValueBytes 是单个头值的原始字节上限。
	MaxHeaderValueBytes = 1 << 10
	// MaxHeaderGroupBytes 是 request_headers / response_headers 各自 JSON 文本的上限。
	MaxHeaderGroupBytes = 16 << 10
	// MaxUpstreamAttemptHeaderBytes 是单次上游尝试的 headers 对象 JSON 文本上限。
	MaxUpstreamAttemptHeaderBytes = 8 << 10
	// MaxUpstreamHeadersBytes 是 upstream_response_headers 整个数组 JSON 文本的上限。
	MaxUpstreamHeadersBytes = 32 << 10
	// MaxUpstreamAttempts 是保留的上游尝试数，超出时丢最早的。
	MaxUpstreamAttempts = 8
	// MaxHeaderFieldsBytes 是三组头写进一行后的字节上界：JSON 文本作为字符串再转义一次，
	// 文本里只剩 ASCII 可见字符与合法 UTF-8（控制字符已在第一次编码时变成 \uXXXX），
	// 引号与反斜杠翻倍，所以最多 2 倍；另留 1 KiB 给三个字段名。
	MaxHeaderFieldsBytes = 2*(2*MaxHeaderGroupBytes+MaxUpstreamHeadersBytes) + 1<<10

	droppedHeadersKey    = "_dropped_headers"
	truncatedValueSuffix = "...[truncated]"
	// droppedMarkerReserve 是为 "_dropped_headers" 标记预留的字节。
	droppedMarkerReserve = 48
)

// sensitiveHeaderNames 是精确匹配即脱敏的头（小写）。
var sensitiveHeaderNames = map[string]struct{}{
	"authorization":       {},
	"proxy-authorization": {},
	"cookie":              {},
	"set-cookie":          {},
	"x-api-key":           {},
	"api-key":             {},
	"x-goog-api-key":      {},
	"anthropic-api-key":   {},
	"openai-api-key":      {},
}

// sensitiveHeaderSegments 是按 '-' / '_' 切分后，任一段等于即脱敏的词。
// 只按整段匹配：x-ratelimit-remaining-tokens 的 "tokens" 不命中，限流头得以保留。
var sensitiveHeaderSegments = map[string]struct{}{
	"key":           {},
	"apikey":        {},
	"token":         {},
	"secret":        {},
	"password":      {},
	"passwd":        {},
	"credential":    {},
	"credentials":   {},
	"session":       {},
	"auth":          {},
	"authorization": {},
	"cookie":        {},
}

// HeaderRedactor 判定头名是否敏感；extra 是管理员补充的精确头名。nil 接收者只用内置规则。
type HeaderRedactor struct {
	extra map[string]struct{}
}

// NewHeaderRedactor 以内置规则加 extra（精确头名，不区分大小写）创建脱敏器。
func NewHeaderRedactor(extra []string) *HeaderRedactor {
	r := &HeaderRedactor{}
	for _, name := range extra {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		if r.extra == nil {
			r.extra = make(map[string]struct{}, len(extra))
		}
		r.extra[name] = struct{}{}
	}
	return r
}

// ParseHeaderNameList 把逗号 / 空白 / 换行分隔的头名列表拆开（小写、去重、保序）。
func ParseHeaderNameList(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(fields))
	seen := make(map[string]struct{}, len(fields))
	for _, f := range fields {
		f = strings.ToLower(f)
		if _, ok := seen[f]; ok {
			continue
		}
		seen[f] = struct{}{}
		out = append(out, f)
	}
	return out
}

// ValidHeaderName 报告 name 是否只含 RFC 9110 token 字符。
func ValidHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// Sensitive 报告 name 是否需要脱敏。
func (r *HeaderRedactor) Sensitive(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if _, ok := sensitiveHeaderNames[name]; ok {
		return true
	}
	if r != nil {
		if _, ok := r.extra[name]; ok {
			return true
		}
	}
	for _, seg := range strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' }) {
		if _, ok := sensitiveHeaderSegments[seg]; ok {
			return true
		}
		// apikey / accesstoken / xsrftoken 这类连写
		if len(seg) > 3 && (strings.HasSuffix(seg, "key") || strings.HasSuffix(seg, "token")) {
			return true
		}
	}
	return false
}

// EncodeHeaders 返回 h 脱敏后的 JSON 对象文本，长度不超过 limit；h 为空返回 nil。
// 同名头（大小写不同）合并；超出 limit 时按字母序保留前面的头并追加丢弃计数。
func (r *HeaderRedactor) EncodeHeaders(h http.Header, limit int) []byte {
	if len(h) == 0 || limit < droppedMarkerReserve+2 {
		return nil
	}
	merged := make(map[string][]string, len(h))
	for name, values := range h {
		lower := strings.ToLower(name)
		merged[lower] = append(merged[lower], values...)
	}
	names := make([]string, 0, len(merged))
	for name := range merged {
		names = append(names, name)
	}
	sort.Strings(names)

	budget := limit - droppedMarkerReserve - 1 // 结尾 '}'
	out := make([]byte, 0, 256)
	out = append(out, '{')
	dropped := 0
	var entry []byte
	for _, name := range names {
		entry = entry[:0]
		if len(out) > 1 {
			entry = append(entry, ',')
		}
		entry = appendJSONStr(entry, name)
		entry = append(entry, ':', '[')
		sensitive := r.Sensitive(name)
		for i, v := range merged[name] {
			if i > 0 {
				entry = append(entry, ',')
			}
			if sensitive {
				entry = appendJSONStr(entry, RedactedValue)
			} else {
				entry = appendJSONStr(entry, capHeaderValue(v))
			}
		}
		entry = append(entry, ']')
		if dropped > 0 || len(out)+len(entry) > budget {
			dropped++
			continue
		}
		out = append(out, entry...)
	}
	if dropped > 0 {
		if len(out) > 1 {
			out = append(out, ',')
		}
		out = appendJSONStr(out, droppedHeadersKey)
		out = append(out, `:["`...)
		out = strconv.AppendInt(out, int64(dropped), 10)
		out = append(out, `"]`...)
	}
	return append(out, '}')
}

func capHeaderValue(v string) string {
	if len(v) <= MaxHeaderValueBytes {
		return v
	}
	n := MaxHeaderValueBytes - len(truncatedValueSuffix)
	for n > 0 && !utf8.RuneStart(v[n]) {
		n--
	}
	return v[:n] + truncatedValueSuffix
}

// UpstreamHeaderCollectorKey 是 gin.Context 里存放 *UpstreamHeaderCollector 的 key。
// 只有命中留存采样且开启了头采集的请求才会设置。
const UpstreamHeaderCollectorKey = "payload_capture_upstream_headers"

type upstreamHeaderAttempt struct {
	attempt   int
	accountID int64
	status    int
	headers   []byte
}

// UpstreamHeaderCollector 按尝试收集上游响应头（入库前已脱敏）。并发安全，nil 接收者安全。
type UpstreamHeaderCollector struct {
	redactor *HeaderRedactor

	mu       sync.Mutex
	next     int
	attempts []upstreamHeaderAttempt
}

// NewUpstreamHeaderCollector 创建收集器。
func NewUpstreamHeaderCollector(redactor *HeaderRedactor) *UpstreamHeaderCollector {
	return &UpstreamHeaderCollector{redactor: redactor}
}

// Add 记录一次上游尝试的响应头；只保留最近 MaxUpstreamAttempts 次。
func (c *UpstreamHeaderCollector) Add(accountID int64, status int, h http.Header) {
	if c == nil {
		return
	}
	encoded := c.redactor.EncodeHeaders(h, MaxUpstreamAttemptHeaderBytes)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next++
	c.attempts = append(c.attempts, upstreamHeaderAttempt{
		attempt:   c.next,
		accountID: accountID,
		status:    status,
		headers:   encoded,
	})
	if len(c.attempts) > MaxUpstreamAttempts {
		c.attempts = append(c.attempts[:0], c.attempts[len(c.attempts)-MaxUpstreamAttempts:]...)
	}
}

// Encode 返回 JSON 数组文本（不超过 MaxUpstreamHeadersBytes，超出时丢最早的尝试）；无尝试返回 nil。
func (c *UpstreamHeaderCollector) Encode() []byte {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.attempts) == 0 {
		return nil
	}
	items := make([][]byte, len(c.attempts))
	total := 2 // []
	for i, a := range c.attempts {
		b := make([]byte, 0, len(a.headers)+80)
		b = append(b, `{"attempt":`...)
		b = strconv.AppendInt(b, int64(a.attempt), 10)
		b = append(b, `,"account_id":`...)
		b = strconv.AppendInt(b, a.accountID, 10)
		b = append(b, `,"status":`...)
		b = strconv.AppendInt(b, int64(a.status), 10)
		b = append(b, `,"headers":`...)
		if a.headers == nil {
			b = append(b, '{', '}')
		} else {
			b = append(b, a.headers...)
		}
		b = append(b, '}')
		items[i] = b
		total += len(b) + 1
	}
	start := 0
	for start < len(items) && total > MaxUpstreamHeadersBytes {
		total -= len(items[start]) + 1
		start++
	}
	if start == len(items) {
		return nil
	}
	out := make([]byte, 0, total)
	out = append(out, '[')
	for i, b := range items[start:] {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, b...)
	}
	return append(out, ']')
}
