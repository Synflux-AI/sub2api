// Package ingresssource 定义入站边缘/网关注入的来源请求头常量、清洗规范与 context 透传辅助函数。
package ingresssource

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

const (
	// HostHeader 是上游反代/边缘网关注入的业务入口域名请求头。
	HostHeader = "X-Linky-Ingress-Host"

	// NodeHeader 是上游反代/边缘网关注入的实际承接节点/网关标识请求头。
	NodeHeader = "X-Linky-Ingress-Node"

	// MaxBytes 是 ingress_host / ingress_node 的最大持久化字节长度（对齐 VARCHAR(128)）。
	MaxBytes = 128
)

// Normalize 清洗入站来源头取值：
// 1. 剔除非法 UTF-8 字节；
// 2. 转小写；
// 3. 去除首尾及内部所有空白与控制字符（含换行、制表、NUL、DEL 等）；
// 4. 按 UTF-8 字符边界截断至 MaxBytes（128 字节）；
// 缺失或清洗后无有效内容时返回空字符串 ""。
func Normalize(raw string) string {
	if raw == "" {
		return ""
	}
	cleaned := strings.ToValidUTF8(raw, "")
	lower := strings.ToLower(cleaned)
	var b strings.Builder
	b.Grow(min(len(lower), MaxBytes))
	for _, r := range lower {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			continue
		}
		rLen := utf8.RuneLen(r)
		if rLen < 0 || b.Len()+rLen > MaxBytes {
			break
		}
		_, _ = b.WriteRune(r)
	}
	return b.String()
}

// WithContext 将清洗后的入口来源域名与节点标识写入 context（空值不写入）。
func WithContext(ctx context.Context, host, node string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if normalizedHost := Normalize(host); normalizedHost != "" {
		ctx = context.WithValue(ctx, ctxkey.IngressHost, normalizedHost)
	}
	if normalizedNode := Normalize(node); normalizedNode != "" {
		ctx = context.WithValue(ctx, ctxkey.IngressNode, normalizedNode)
	}
	return ctx
}

// HostFromContext 从 context 提取清洗后的入口域名，缺失时返回 ""。
func HostFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	raw, _ := ctx.Value(ctxkey.IngressHost).(string)
	return Normalize(raw)
}

// NodeFromContext 从 context 提取清洗后的入口节点标识，缺失时返回 ""。
func NodeFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	raw, _ := ctx.Value(ctxkey.IngressNode).(string)
	return Normalize(raw)
}
