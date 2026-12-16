package service

import (
	"context"
	"time"
)

// AccountListMetrics 在一次列表请求中复用排序和展示用的实时数据。
type AccountListMetrics struct {
	Concurrency *ConcurrencyService
	Ollama      *OllamaCloudUsageService
	OpenCode    *OpenCodeGoUsageService
	Counts      map[int64]int
	// 同一次导出请求逐页读取同一批排序结果。
	SortedIDs         []int64
	countsUnavailable bool
}

type accountListMetricsKey struct{}

func (m *AccountListMetrics) WithContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, accountListMetricsKey{}, m)
}

func AccountListMetricsFromContext(ctx context.Context) *AccountListMetrics {
	m, _ := ctx.Value(accountListMetricsKey{}).(*AccountListMetrics)
	if m == nil {
		return &AccountListMetrics{}
	}
	return m
}

func (m *AccountListMetrics) ResolveUsage(ctx context.Context, rows []*Account) error {
	if err := m.Ollama.ResolveAccounts(ctx, rows); err != nil {
		return err
	}
	return m.OpenCode.ResolveOpenCodeGoUsageAccounts(ctx, rows)
}

func (m *AccountListMetrics) LoadCounts(ctx context.Context, ids []int64) {
	if m.Counts == nil {
		m.Counts = make(map[int64]int)
	}
	if m.countsUnavailable || m.Concurrency == nil || m.Concurrency.cache == nil {
		return
	}
	counts, err := m.Concurrency.GetAccountConcurrencyBatch(ctx, ids)
	if err != nil {
		m.countsUnavailable = true
		return
	}
	for id, count := range counts {
		m.Counts[id] = count
	}
}

// AccountListUsagePercent 与紧凑视图的 mobileQuota 使用相同的窗口优先级。
func (a *Account) AccountListUsagePercent(weekly bool, now time.Time) (float64, bool) {
	if a.IsOpenAI() && a.Type == AccountTypeOAuth {
		window := "5h"
		if weekly {
			window = "7d"
		}
		used, ok := a.Extra["codex_"+window+"_used_percent"].(float64)
		if ok && openAIQuotaWindowReset(a.Extra, window, now) {
			return 0, true
		}
		return used, ok
	}
	if a.IsAnthropicOAuthOrSetupToken() {
		key := "session_window_utilization"
		if weekly {
			key = "passive_usage_7d_utilization"
		}
		value, ok := a.Extra[key].(float64)
		return value * 100, ok
	}
	if weekly && a.SupportsAccountQuota() && a.GetQuotaWeeklyLimit() > 0 {
		if a.IsWeeklyQuotaPeriodExpired() {
			return 0, true
		}
		return a.GetQuotaWeeklyUsed() * 100 / a.GetQuotaWeeklyLimit(), true
	}
	if snapshot := OllamaCloudUsageStateFromAccount(a).Snapshot; snapshot != nil && snapshot.Data != nil {
		window := snapshot.Data.FiveHour
		if weekly {
			window = snapshot.Data.SevenDay
		}
		if window != nil {
			return window.UsedPercent, true
		}
	}
	if snapshot := OpenCodeGoUsageStateFromAccount(a).Snapshot; snapshot != nil && snapshot.Data != nil {
		window := snapshot.Data.Rolling
		if weekly {
			window = snapshot.Data.Weekly
		}
		if window.Status != "" {
			return window.Percent, true
		}
	}
	return 0, false
}

func (a *Account) AccountListResetCount(now time.Time) (float64, bool) {
	if !a.IsOpenAI() || a.Type != AccountTypeOAuth {
		return 0, false
	}
	snapshot, _ := a.Extra[openaiQuotaResetCreditsKey].(map[string]any)
	count, ok := snapshot["available_count"].(float64)
	if !ok || count < 0 {
		return 0, false
	}
	if count == 0 {
		return 0, true
	}
	credits, _ := snapshot["credits"].([]any)
	var live float64
	for _, raw := range credits {
		credit, _ := raw.(map[string]any)
		expiry, _ := credit["expires_at"].(string)
		expires, err := time.Parse(time.RFC3339, expiry)
		if err != nil {
			expires, err = time.Parse(time.DateOnly, expiry)
		}
		if err == nil && expires.After(now) {
			live++
		}
	}
	return min(count, live), live > 0
}
