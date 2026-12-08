package payloadspool

import (
	"strconv"
	"time"
	"unicode/utf8"
)

const (
	// LineVersion 是 NDJSON 行格式版本（公开契约，Vector/ClickHouse 依赖）。
	LineVersion = 1
	// MaxRequestBodyBytesCap 是请求 body 转义后字节数的配置上限。
	MaxRequestBodyBytesCap = 16 << 20
	// MaxResponseBodyBytesCap 是响应 body 转义后字节数的配置上限。
	MaxResponseBodyBytesCap = 8 << 20
	// MaxLineBytes 是单行字节上界：请求上限 + 响应上限 + 固定字段余量 + 三组头（#384）。
	// 公开契约：下游 Vector 的 max_line_bytes 必须 >= 本值，否则长行会被丢弃。
	// 前提：请求 body 转义后长度 <= MaxRequestBodyBytesCap，响应 body 转义后
	// 长度 <= MaxResponseBodyBytesCap（由配置层夹紧上限、采集层用
	// TruncateHeadTail 截断保证，AppendNDJSON 不再重复截断 body）。
	MaxLineBytes = MaxRequestBodyBytesCap + MaxResponseBodyBytesCap + 16<<10 + MaxHeaderFieldsBytes
)

// Record 是一条待写入 spool 的留存记录。
type Record struct {
	TraceID, RequestID string
	CreatedAt          time.Time
	Method, Path       string
	Status             int
	Stream             bool

	RequestBody      []byte
	RequestBodyBytes int
	RequestTruncated bool

	ResponseBody      []byte
	ResponseBodyBytes int
	ResponseTruncated bool

	RetentionDays int

	// 三组头是已脱敏的 JSON 文本（见 headers.go），作为字符串字段写入；为空时整个字段省略。
	// 调用方须保证各自不超过 MaxHeaderGroupBytes / MaxHeaderGroupBytes / MaxUpstreamHeadersBytes。
	RequestHeaders          []byte
	ResponseHeaders         []byte
	UpstreamResponseHeaders []byte

	// Reserved 是该条占用的内存预算字节，writer 写完后归还；不序列化。
	Reserved int64
}

// 标识字段的原始字节上限，保证固定字段部分有界。
const (
	maxTraceIDBytes   = 256
	maxRequestIDBytes = 256
	maxPathBytes      = 512
	maxMethodBytes    = 16
)

// capString 将 s 截到不超过 n 字节，并在 rune 边界处切断。
func capString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

const hexDigits = "0123456789abcdef"

// appendJSONString 追加 b 的 JSON 字符串形式（含引号），转义规则等同
// json.Encoder(SetEscapeHTML(false))。
func appendJSONString(dst, b []byte) []byte {
	dst = append(dst, '"')
	for i := 0; i < len(b); {
		c := b[i]
		if c < utf8.RuneSelf {
			switch {
			case c == '"' || c == '\\':
				dst = append(dst, '\\', c)
			case c == '\n':
				dst = append(dst, '\\', 'n')
			case c == '\r':
				dst = append(dst, '\\', 'r')
			case c == '\t':
				dst = append(dst, '\\', 't')
			case c == '\b':
				dst = append(dst, '\\', 'b')
			case c == '\f':
				dst = append(dst, '\\', 'f')
			case c < 0x20:
				dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
			default:
				dst = append(dst, c)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(b[i:])
		switch {
		case r == utf8.RuneError && size <= 1:
			dst = append(dst, "\\ufffd"...)
		case r == '\u2028':
			dst = append(dst, "\\u2028"...)
		case r == '\u2029':
			dst = append(dst, "\\u2029"...)
		default:
			dst = append(dst, b[i:i+size]...)
		}
		i += size
	}
	return append(dst, '"')
}

func appendJSONStr(dst []byte, s string) []byte { return appendJSONString(dst, []byte(s)) }

func appendBool(dst []byte, v bool) []byte { return strconv.AppendBool(dst, v) }

// AppendNDJSON 将记录以 v1 格式追加为一行（含行尾换行）。
// trace_id/request_id/path/method 在此按固定上限截断；body 不在此截断，
// 调用方须保证请求/响应 body 转义后长度分别 <= MaxRequestBodyBytesCap/MaxResponseBodyBytesCap，否则 MaxLineBytes 不成立。
func (r *Record) AppendNDJSON(dst []byte) []byte {
	dst = append(dst, `{"v":`...)
	dst = strconv.AppendInt(dst, LineVersion, 10)
	dst = append(dst, `,"trace_id":`...)
	dst = appendJSONStr(dst, capString(r.TraceID, maxTraceIDBytes))
	dst = append(dst, `,"request_id":`...)
	dst = appendJSONStr(dst, capString(r.RequestID, maxRequestIDBytes))
	dst = append(dst, `,"created_at":"`...)
	dst = r.CreatedAt.UTC().AppendFormat(dst, "2006-01-02T15:04:05.000Z")
	dst = append(dst, `","method":`...)
	dst = appendJSONStr(dst, capString(r.Method, maxMethodBytes))
	dst = append(dst, `,"path":`...)
	dst = appendJSONStr(dst, capString(r.Path, maxPathBytes))
	dst = append(dst, `,"status":`...)
	dst = strconv.AppendInt(dst, int64(r.Status), 10)
	dst = append(dst, `,"stream":`...)
	dst = appendBool(dst, r.Stream)
	dst = append(dst, `,"request_body":`...)
	dst = appendJSONString(dst, r.RequestBody)
	dst = append(dst, `,"request_body_bytes":`...)
	dst = strconv.AppendInt(dst, int64(r.RequestBodyBytes), 10)
	dst = append(dst, `,"request_truncated":`...)
	dst = appendBool(dst, r.RequestTruncated)
	dst = append(dst, `,"response_body":`...)
	dst = appendJSONString(dst, r.ResponseBody)
	dst = append(dst, `,"response_body_bytes":`...)
	dst = strconv.AppendInt(dst, int64(r.ResponseBodyBytes), 10)
	dst = append(dst, `,"response_truncated":`...)
	dst = appendBool(dst, r.ResponseTruncated)
	dst = append(dst, `,"retention_days":`...)
	dst = strconv.AppendInt(dst, int64(r.RetentionDays), 10)
	dst = appendOptionalJSONText(dst, `,"request_headers":`, r.RequestHeaders, MaxHeaderGroupBytes)
	dst = appendOptionalJSONText(dst, `,"response_headers":`, r.ResponseHeaders, MaxHeaderGroupBytes)
	dst = appendOptionalJSONText(dst, `,"upstream_response_headers":`, r.UpstreamResponseHeaders, MaxUpstreamHeadersBytes)
	return append(dst, '}', '\n')
}

// appendOptionalJSONText 把 JSON 文本作为字符串字段追加；为空省略，超过 limit 也整段省略
// （截断会产出非法 JSON，且会破坏 MaxLineBytes 的前提）。
func appendOptionalJSONText(dst []byte, key string, text []byte, limit int) []byte {
	if len(text) == 0 || len(text) > limit {
		return dst
	}
	dst = append(dst, key...)
	return appendJSONString(dst, text)
}
