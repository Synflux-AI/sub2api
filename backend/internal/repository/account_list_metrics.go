package repository

import (
	"cmp"
	"context"
	"slices"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	dbaccount "github.com/Wei-Shaw/sub2api/ent/account"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type accountMetric struct {
	id    int64
	value float64
	known bool
}

func sortedAccountMetricIDs(rows []accountMetric, params pagination.PaginationParams) []int64 {
	desc := params.NormalizedSortOrder(pagination.SortOrderAsc) == pagination.SortOrderDesc
	slices.SortFunc(rows, func(a, b accountMetric) int {
		if a.known != b.known {
			if a.known {
				return -1
			}
			return 1
		}
		if a.known && a.value != b.value {
			if desc {
				return cmp.Compare(b.value, a.value)
			}
			return cmp.Compare(a.value, b.value)
		}
		return cmp.Compare(a.id, b.id)
	})
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = row.id
	}
	return ids
}

func accountMetricPage(ids []int64, params pagination.PaginationParams) []int64 {
	start := min(params.Offset(), len(ids))
	return ids[start:min(start+params.Limit(), len(ids))]
}

// 仅保留匹配账号的 ID 和排序值。按主键分批读取快照，完整账号及关联数据只加载当前页。
func (r *accountRepository) listByMetric(ctx context.Context, q *dbent.AccountQuery, params pagination.PaginationParams) ([]service.Account, *pagination.PaginationResult, error) {
	metrics := service.AccountListMetricsFromContext(ctx)
	if metrics.SortedIDs == nil {
		ids, err := collectAccountMetricIDs(ctx, q, params, metrics)
		if err != nil {
			return nil, nil, err
		}
		metrics.SortedIDs = ids
	}
	result := paginationResultFromTotal(int64(len(metrics.SortedIDs)), params)
	ids := accountMetricPage(metrics.SortedIDs, params)
	if len(ids) == 0 {
		return []service.Account{}, result, nil
	}
	accounts, err := q.Where(dbaccount.IDIn(ids...)).All(ctx)
	if err != nil {
		return nil, nil, err
	}
	rank := make(map[int64]int, len(ids))
	for i, id := range ids {
		rank[id] = i
	}
	slices.SortFunc(accounts, func(a, b *dbent.Account) int { return cmp.Compare(rank[a.ID], rank[b.ID]) })
	out, err := r.accountsToService(ctx, accounts)
	if err != nil {
		return nil, nil, err
	}
	return out, result, nil
}

func collectAccountMetricIDs(ctx context.Context, q *dbent.AccountQuery, params pagination.PaginationParams, metrics *service.AccountListMetrics) ([]int64, error) {
	const batchSize = 500
	now := time.Now()
	var rows []accountMetric
	var cursor int64
	for {
		batch := q.Clone().Where(dbaccount.IDGT(cursor)).Order(dbaccount.ByID()).Limit(batchSize)
		before := len(rows)
		if params.SortBy == "capacity" {
			ids, err := batch.IDs(ctx)
			if err != nil {
				return nil, err
			}
			metrics.LoadCounts(ctx, ids)
			for _, id := range ids {
				count, ok := metrics.Counts[id]
				rows = append(rows, accountMetric{id, float64(count), ok})
			}
		} else {
			accounts, err := accountUsageBatch(ctx, batch, params.SortBy == "reset_count", metrics)
			if err != nil {
				return nil, err
			}
			for _, account := range accounts {
				metric := accountMetric{id: account.ID}
				if params.SortBy == "reset_count" {
					metric.value, metric.known = account.AccountListResetCount(now)
				} else {
					metric.value, metric.known = account.AccountListUsagePercent(params.SortBy == "seven_day", now)
				}
				rows = append(rows, metric)
			}
		}
		if len(rows)-before < batchSize {
			break
		}
		cursor = rows[len(rows)-1].id
	}
	return sortedAccountMetricIDs(rows, params), nil
}

func accountUsageBatch(ctx context.Context, batch *dbent.AccountQuery, resets bool, metrics *service.AccountListMetrics) ([]*service.Account, error) {
	var projections []struct {
		ID          int64
		Platform    string
		Type        string
		Extra       map[string]any
		Credentials map[string]any
	}
	err := batch.Select(dbaccount.FieldID, dbaccount.FieldPlatform, dbaccount.FieldType).Aggregate(func(s *entsql.Selector) string {
		extra := s.C(dbaccount.FieldExtra)
		if resets {
			return "jsonb_build_object('codex_reset_credit_snapshot', " + extra + "->'codex_reset_credit_snapshot') AS extra"
		}
		// 共享用量的归属仅需 API Key 账号的三个字段。
		credentials := s.C(dbaccount.FieldCredentials)
		return extra + ", CASE WHEN " + s.C(dbaccount.FieldType) + " = 'apikey' THEN jsonb_build_object('api_key', " + credentials + "->'api_key', 'base_url', " + credentials + "->'base_url', 'account_mode', " + credentials + "->'account_mode') END AS credentials"
	}).Scan(ctx, &projections)
	if err != nil {
		return nil, err
	}
	accounts := make([]*service.Account, len(projections))
	for i, row := range projections {
		accounts[i] = &service.Account{ID: row.ID, Platform: row.Platform, Type: row.Type, Extra: row.Extra, Credentials: row.Credentials}
	}
	if !resets {
		if err := metrics.ResolveUsage(ctx, accounts); err != nil {
			return nil, err
		}
	}
	return accounts, nil
}
