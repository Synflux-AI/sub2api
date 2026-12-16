package admin

import (
	"context"
	"math"
	"sort"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// isAccountHealthSort 识别账号列表按健康分排序。
// 表格列 key 是 health，接口字段是 health_score，两种都接受。
func isAccountHealthSort(sortBy string) bool {
	switch strings.ToLower(strings.TrimSpace(sortBy)) {
	case "health", "health_score":
		return true
	default:
		return false
	}
}

// listAccountsSortedByHealth 按健康分对过滤后的全部账号排序，再切出当前页。
// 分数只存在 Redis，不能放进 SQL ORDER BY；先取 ID，打分排序后再加载这一页。
// 返回的分数 map 覆盖本次参与排序的全部 ID，调用方应直接用来渲染，
// 以免分页后重读 Redis 时衰减进位，排好的顺序和格子里的数字对不上。
func (h *AccountHandler) listAccountsSortedByHealth(
	ctx context.Context,
	page, pageSize int,
	platform, accountType, status, search string,
	groupID int64,
	privacyMode, sortOrder string,
	proxyID *int64,
) ([]service.Account, int64, map[int64]float64, error) {
	ids, err := h.adminService.ListAccountIDs(ctx, platform, accountType, status, search, groupID, privacyMode, proxyID)
	if err != nil {
		return nil, 0, nil, err
	}

	var scores map[int64]float64
	if h.rateLimitService != nil {
		if healthSvc := h.rateLimitService.HealthService(); healthSvc != nil && healthSvc.Enabled() {
			scores = healthSvc.GetScoresBatch(ctx, ids)
		}
	}

	sortedIDs := sortAccountIDsByHealthScore(ids, scores, sortOrder)
	total := int64(len(sortedIDs))
	pageIDs := paginateAccountIDs(sortedIDs, page, pageSize)
	if len(pageIDs) == 0 {
		return []service.Account{}, total, scores, nil
	}

	loaded, err := h.adminService.ListAccountsByIDs(ctx, pageIDs)
	if err != nil {
		return nil, 0, nil, err
	}
	byID := make(map[int64]service.Account, len(loaded))
	for _, account := range loaded {
		byID[account.ID] = account
	}
	ordered := make([]service.Account, 0, len(pageIDs))
	for _, id := range pageIDs {
		account, ok := byID[id]
		if !ok {
			continue
		}
		ordered = append(ordered, account)
	}
	return ordered, total, scores, nil
}

// sortAccountIDsByHealthScore 按展示用的整数健康分排序。
// 没有记录的账号视为 100，和列表里「无记录 = 满分」一致。
// 分数相同则按 ID 同向断开，保证翻页顺序稳定。
func sortAccountIDsByHealthScore(ids []int64, scores map[int64]float64, sortOrder string) []int64 {
	sorted := append([]int64(nil), ids...)
	desc := strings.EqualFold(strings.TrimSpace(sortOrder), "desc")
	sort.SliceStable(sorted, func(i, j int) bool {
		left := roundedHealthScore(scores, sorted[i])
		right := roundedHealthScore(scores, sorted[j])
		if left != right {
			if desc {
				return left > right
			}
			return left < right
		}
		if desc {
			return sorted[i] > sorted[j]
		}
		return sorted[i] < sorted[j]
	})
	return sorted
}

func roundedHealthScore(scores map[int64]float64, id int64) float64 {
	score := 100.0
	if value, ok := scores[id]; ok {
		score = value
	}
	return math.Round(score)
}

func paginateAccountIDs(ids []int64, page, pageSize int) []int64 {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	start := (page - 1) * pageSize
	if start < 0 || start >= len(ids) {
		return []int64{}
	}
	end := start + pageSize
	if end > len(ids) {
		end = len(ids)
	}
	return ids[start:end]
}
