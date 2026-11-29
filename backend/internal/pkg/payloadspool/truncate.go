// Package payloadspool 提供网关请求/响应体异步留存的基础设施。
package payloadspool

import (
	"mime"
	"strconv"
	"strings"
	"unicode/utf8"
)

// runeEscapedLen 返回单个 rune 按 json.Encoder(SetEscapeHTML(false)) 转义后的字节数。
func runeEscapedLen(r rune, size int) int {
	switch {
	case r == utf8.RuneError && size <= 1:
		return 6 // 非法字节被编码为 �
	case r == '"' || r == '\\' || r == '\n' || r == '\r' || r == '\t':
		return 2
	case r < 0x20:
		return 6
	case r == '\u2028' || r == '\u2029':
		return 6
	}
	return size
}

// EscapedLen 返回 b 作为 JSON 字符串内容时的转义后字节数（不含两侧引号）。
func EscapedLen(b []byte) int {
	n := 0
	for i := 0; i < len(b); {
		c := b[i]
		if c < utf8.RuneSelf {
			n += runeEscapedLen(rune(c), 1)
			i++
			continue
		}
		r, size := utf8.DecodeRune(b[i:])
		n += runeEscapedLen(r, size)
		i += size
	}
	return n
}

// IsBinary 判断内容是否应按二进制省略。
func IsBinary(contentType string, b []byte) bool {
	mt := mediaType(contentType)
	switch {
	case strings.HasPrefix(mt, "multipart/"),
		strings.HasPrefix(mt, "audio/"),
		strings.HasPrefix(mt, "image/"),
		strings.HasPrefix(mt, "video/"),
		mt == "application/octet-stream":
		return true
	}
	return !utf8.Valid(b)
}

func mediaType(contentType string) string {
	if mt, _, err := mime.ParseMediaType(contentType); err == nil {
		return mt
	}
	mt, _, _ := strings.Cut(contentType, ";")
	return strings.ToLower(strings.TrimSpace(mt))
}

// OmitBinary 生成二进制省略占位文本。
func OmitBinary(n int, contentType string) string {
	return "…<omitted binary " + strconv.Itoa(n) + " bytes: " + mediaType(contentType) + ">…"
}

const base64MinLen = 1024

func isB64Byte(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
		c == '+' || c == '/' || c == '=' || c == '-' || c == '_'
}

// isBase64Content 判断 JSON 字符串内容（未解转义）是否为 data URL base64 或纯 base64。
func isBase64Content(s []byte) bool {
	if len(s) < base64MinLen {
		return false
	}
	if string(s[:5]) == "data:" {
		limit := min(len(s), 256)
		idx := strings.Index(string(s[:limit]), ";base64,")
		if idx < 0 {
			return false
		}
		s = s[idx+len(";base64,"):]
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isB64Byte(c) {
			continue
		}
		if c == '\\' && i+1 < len(s) && s[i+1] == 'n' {
			i++
			continue
		}
		return false
	}
	return true
}

// RedactBase64 把 JSON 中的大段 base64 字符串字面量替换为占位符；无命中时返回原切片。
func RedactBase64(b []byte) []byte {
	var out []byte
	last := 0
	for i := 0; i < len(b); {
		if b[i] != '"' {
			i++
			continue
		}
		start := i
		j := i + 1
		for j < len(b) && b[j] != '"' {
			if b[j] == '\\' {
				j++
			}
			j++
		}
		if j > len(b) {
			j = len(b)
		}
		end := j // 内容结束位置（不含闭合引号）
		next := j
		if j < len(b) {
			next = j + 1
		}
		content := b[start+1 : end]
		if isBase64Content(content) {
			if out == nil {
				out = make([]byte, 0, len(b))
			}
			out = append(out, b[last:start]...)
			out = append(out, `"…<omitted base64 `...)
			out = strconv.AppendInt(out, int64(len(content)), 10)
			out = append(out, ` bytes>…"`...)
			last = next
		}
		i = next
	}
	if out == nil {
		return b
	}
	return append(out, b[last:]...)
}

func truncMarker(n int) string {
	return "…<truncated " + strconv.Itoa(n) + " bytes>…"
}

// fitPrefix 返回 b 中转义长度不超过 budget 的最长 rune 对齐前缀的字节数。
func fitPrefix(b []byte, budget int) int {
	n, i := 0, 0
	for i < len(b) {
		r, size := utf8.DecodeRune(b[i:])
		c := runeEscapedLen(r, size)
		if n+c > budget {
			break
		}
		n += c
		i += size
	}
	return i
}

// fitSuffix 返回 b 中转义长度不超过 budget 的最长 rune 对齐后缀的字节数。
func fitSuffix(b []byte, budget int) int {
	n, i := 0, len(b)
	for i > 0 {
		r, size := utf8.DecodeLastRune(b[:i])
		c := runeEscapedLen(r, size)
		if n+c > budget {
			break
		}
		n += c
		i -= size
	}
	return len(b) - i
}

// truncateCuts 计算 TruncateHeadTail 的切点：保留 b[:headN] 与 b[len(b)-tailN:]。
// markerOnly 表示上限小于标记长度，只能输出截短的标记。
func truncateCuts(b []byte, maxEscaped, headRatioNum, headRatioDen int) (headN, tailN int, markerOnly bool) {
	// 标记长度上界：N 不超过 len(b)，位数只会更少。
	markerMax := EscapedLen([]byte(truncMarker(len(b))))
	budget := maxEscaped - markerMax
	if budget < 0 {
		return 0, 0, true
	}
	headBudget := 0
	if headRatioDen > 0 {
		headBudget = maxEscaped * headRatioNum / headRatioDen
	}
	headBudget = max(0, min(headBudget, budget))
	headN = fitPrefix(b, headBudget)
	headUsed := EscapedLen(b[:headN])
	tailN = fitSuffix(b[headN:], budget-headUsed)
	return headN, tailN, false
}

func markerOnly(n, maxEscaped int) []byte {
	m := []byte(truncMarker(n))
	return m[:fitPrefix(m, maxEscaped)]
}

// TruncateHeadTail 按转义字节上限保留头尾并插入截断标记；未超限返回原切片。
func TruncateHeadTail(b []byte, maxEscaped, headRatioNum, headRatioDen int) (out []byte, truncated bool) {
	if maxEscaped < 0 {
		maxEscaped = 0
	}
	if EscapedLen(b) <= maxEscaped {
		return b, false
	}
	headN, tailN, only := truncateCuts(b, maxEscaped, headRatioNum, headRatioDen)
	if only {
		return markerOnly(len(b), maxEscaped), true
	}
	marker := truncMarker(len(b) - headN - tailN)
	out = make([]byte, 0, headN+len(marker)+tailN)
	out = append(out, b[:headN]...)
	out = append(out, marker...)
	out = append(out, b[len(b)-tailN:]...)
	return out, true
}

// TruncateHeadTailRedacted 先截断再省略 base64：分配量只与输出（<= maxEscaped）相关，
// 与原始 body 大小无关；EscapedLen(out) <= maxEscaped 恒成立（省略只会变短）。
// 截断点落在字符串字面量内部时：head 段按「字符串未闭合到结尾」处理；tail 段
// 依据原文判断开头是否处于字符串内部，按原文整串判定是否为 base64，并保持引号配对正确。
// 未超限时等价于 RedactBase64(b)。
func TruncateHeadTailRedacted(b []byte, maxEscaped, headRatioNum, headRatioDen int) (out []byte, truncated bool) {
	if maxEscaped < 0 {
		maxEscaped = 0
	}
	if EscapedLen(b) <= maxEscaped {
		return RedactBase64(b), false
	}
	headN, tailN, only := truncateCuts(b, maxEscaped, headRatioNum, headRatioDen)
	if only {
		return markerOnly(len(b), maxEscaped), true
	}
	head := RedactBase64(b[:headN])
	tail := redactBase64From(b, len(b)-tailN)
	marker := truncMarker(len(b) - headN - tailN)
	out = make([]byte, 0, len(head)+len(marker)+len(tail))
	out = append(out, head...)
	out = append(out, marker...)
	return append(out, tail...), true
}

// redactBase64From 对 b[from:] 做 base64 省略，字符串状态依据 b[:from] 推断
// （与 RedactBase64 的扫描规则一致：引号外遇 '"' 开串，串内 '\\' 跳过下一字节）。
func redactBase64From(b []byte, from int) []byte {
	inStr, escPending, strStart := false, false, 0
	for i := 0; i < from; i++ {
		switch {
		case !inStr:
			if b[i] == '"' {
				inStr, strStart = true, i
			}
		case b[i] == '\\':
			if i+1 >= from {
				escPending = true
			}
			i++
		case b[i] == '"':
			inStr = false
		}
	}
	if !inStr {
		return RedactBase64(b[from:])
	}
	// 找本串闭合引号。
	c := from
	if escPending {
		c++
	}
	for c < len(b) && b[c] != '"' {
		if b[c] == '\\' {
			c++
		}
		c++
	}
	c = min(c, len(b))
	leading := b[from:c]
	var out []byte
	if len(leading) >= base64MinLen && isBase64Content(b[strStart+1:c]) {
		out = append(out, `…<omitted base64 `...)
		out = strconv.AppendInt(out, int64(len(leading)), 10)
		out = append(out, ` bytes>…`...)
	} else {
		out = append(out, leading...)
	}
	if c >= len(b) {
		return out
	}
	out = append(out, '"')
	return append(out, RedactBase64(b[c+1:])...)
}
