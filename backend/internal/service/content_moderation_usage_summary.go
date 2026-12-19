package service

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// ModerationUsageStatusPassed 表示经审核 API 实审通过（flagged=false）。
	ModerationUsageStatusPassed = "passed"
	// ModerationUsageStatusCacheHit 表示命中干净内容本地快速缓存放行。
	ModerationUsageStatusCacheHit = "cache_hit"
	// ModerationUsageStatusErrorBypass 表示审核 API 报错/超时后 fail-open 降级放行。
	ModerationUsageStatusErrorBypass = "error_bypass"
	// ModerationUsageStatusLogOnlyFlagged 表示仅记录白名单用户命中风控规则但放行。
	ModerationUsageStatusLogOnlyFlagged = "log_only_flagged"
	// ModerationUsageStatusFilterNone 仅用于管理员查询筛选 moderation_status IS NULL 的记录。
	ModerationUsageStatusFilterNone = "none"

	maxModerationUsageErrorRunes = 256
)

var (
	moderationBearerTokenPattern = regexp.MustCompile(`(?i)\bBearer\s+\S+`)
	moderationURLAuthPattern     = regexp.MustCompile(`://[^/\s@]+@`)
	moderationSecretKeyPattern   = regexp.MustCompile(`\b(?:sk|ts)-[A-Za-z0-9_-]{8,}\b`)
)

// sanitizeModerationErrorMessage 清洗并安全截断风控审核失败摘要，确保单行、脱敏且不超过 VARCHAR(256)。
func sanitizeModerationErrorMessage(raw string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if cleaned == "" {
		return ""
	}
	cleaned = moderationBearerTokenPattern.ReplaceAllString(cleaned, "Bearer [REDACTED]")
	cleaned = moderationURLAuthPattern.ReplaceAllString(cleaned, "://[REDACTED]@")
	cleaned = moderationSecretKeyPattern.ReplaceAllString(cleaned, "[REDACTED]")
	if utf8.RuneCountInString(cleaned) <= maxModerationUsageErrorRunes {
		return cleaned
	}
	const ellipsis = "..."
	limit := maxModerationUsageErrorRunes - len(ellipsis)
	runes := []rune(cleaned)
	return strings.TrimRight(string(runes[:limit]), " ") + ellipsis
}

func optionalModerationErrorPtr(raw string) *string {
	cleaned := sanitizeModerationErrorMessage(raw)
	if cleaned == "" {
		return nil
	}
	return &cleaned
}

// UsageModerationSummary 是写入 usage_logs 的轻量内容风控摘要（不含输入原文）。
type UsageModerationSummary struct {
	Status          string
	HighestScore    *float64
	HighestCategory *string
	InputTokens     *int
	Error           *string
}

// Clone 返回摘要的深拷贝，避免并发读写共享指针。
func (s *UsageModerationSummary) Clone() *UsageModerationSummary {
	if s == nil {
		return nil
	}
	status := strings.TrimSpace(s.Status)
	if status == "" {
		return nil
	}
	out := &UsageModerationSummary{
		Status: status,
	}
	if s.HighestScore != nil && !math.IsNaN(*s.HighestScore) && !math.IsInf(*s.HighestScore, 0) {
		score := *s.HighestScore
		out.HighestScore = &score
	}
	if s.HighestCategory != nil {
		out.HighestCategory = optionalTrimmedStringPtr(*s.HighestCategory)
	}
	if s.InputTokens != nil && *s.InputTokens > 0 {
		tokens := *s.InputTokens
		out.InputTokens = &tokens
	}
	if status == ModerationUsageStatusErrorBypass && s.Error != nil {
		out.Error = optionalModerationErrorPtr(*s.Error)
	}
	return out
}

// ParseModerationUsageStatusFilter 解析并校验管理员侧 moderation_status 查询过滤值。
func ParseModerationUsageStatusFilter(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", nil
	case ModerationUsageStatusPassed:
		return ModerationUsageStatusPassed, nil
	case ModerationUsageStatusCacheHit:
		return ModerationUsageStatusCacheHit, nil
	case ModerationUsageStatusErrorBypass:
		return ModerationUsageStatusErrorBypass, nil
	case ModerationUsageStatusLogOnlyFlagged:
		return ModerationUsageStatusLogOnlyFlagged, nil
	case ModerationUsageStatusFilterNone:
		return ModerationUsageStatusFilterNone, nil
	default:
		return "", fmt.Errorf("invalid moderation_status, allowed values: passed, cache_hit, error_bypass, log_only_flagged, none")
	}
}

// UsageSummary 将放行决策转换为可落库 usage_logs 的轻量摘要。
// 未纳入风控、跳过审核或被拦截的请求返回 nil（DB 存 NULL）。
func (d *ContentModerationDecision) UsageSummary() *UsageModerationSummary {
	if d == nil || !d.Allowed || d.Blocked || !d.Audited {
		return nil
	}
	if d.CacheHit {
		return &UsageModerationSummary{
			Status: ModerationUsageStatusCacheHit,
		}
	}
	if d.APIError {
		return &UsageModerationSummary{
			Status: ModerationUsageStatusErrorBypass,
			Error:  optionalModerationErrorPtr(d.Error),
		}
	}
	status := ModerationUsageStatusPassed
	if d.Flagged {
		status = ModerationUsageStatusLogOnlyFlagged
	}
	summary := &UsageModerationSummary{
		Status:          status,
		HighestCategory: optionalTrimmedStringPtr(d.HighestCategory),
	}
	if !math.IsNaN(d.HighestScore) && !math.IsInf(d.HighestScore, 0) {
		score := d.HighestScore
		summary.HighestScore = &score
	}
	if d.InputTokens > 0 {
		tokens := d.InputTokens
		summary.InputTokens = &tokens
	}
	return summary
}

type usageModerationSummaryContextKey struct{}

// WithUsageModerationSummary 将内容风控摘要写入 context。
// 传入 nil 时会显式覆盖为 nil，确保复用请求上下文（如 WS 多轮次）不会残留上一轮摘要。
func WithUsageModerationSummary(ctx context.Context, summary *UsageModerationSummary) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, usageModerationSummaryContextKey{}, summary.Clone())
}

// UsageModerationSummaryFromContext 从 context 读取内容风控摘要拷贝。
func UsageModerationSummaryFromContext(ctx context.Context) *UsageModerationSummary {
	if ctx == nil {
		return nil
	}
	summary, _ := ctx.Value(usageModerationSummaryContextKey{}).(*UsageModerationSummary)
	return summary.Clone()
}

func applyUsageModerationSummaryFromContext(ctx context.Context, log *UsageLog) {
	if log == nil || log.ModerationStatus != nil {
		return
	}
	summary := UsageModerationSummaryFromContext(ctx)
	if summary == nil || summary.Status == "" {
		return
	}
	status := summary.Status
	log.ModerationStatus = &status
	log.ModerationHighestScore = summary.HighestScore
	log.ModerationHighestCategory = summary.HighestCategory
	log.ModerationInputTokens = summary.InputTokens
	if status == ModerationUsageStatusErrorBypass {
		log.ModerationError = summary.Error
	} else {
		log.ModerationError = nil
	}
}
