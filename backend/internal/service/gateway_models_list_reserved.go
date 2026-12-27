package service

import (
	"context"
	"strconv"
	"strings"
)

// 模型列表缓存按「分组 + 平台」算。分组里有保留账号时，不同用户看到的模型可能不同，
// 这时基础键只放一个标记，真正的结果按用户另存一份；没有保留账号的分组缓存行为不变。

type reservedScopedModelsMarker struct{}

func reservedScopedModelsCacheKey(baseKey string, userID int64) string {
	return baseKey + "|reserved_user:" + strconv.FormatInt(userID, 10)
}

// lookupModelsListCache 返回命中的模型列表；基础键是保留标记但用户键未命中时，返回应写入的用户键。
func (s *GatewayService) lookupModelsListCache(ctx context.Context, baseKey string, shared bool) ([]string, bool, string) {
	cached, found := s.modelsListCache.Get(baseKey)
	if !found {
		return nil, false, ""
	}
	if entry, ok := cached.(modelsListCacheEntry); ok && entry.shared == shared {
		return cloneStringSlice(entry.models), true, ""
	}
	if _, scoped := cached.(reservedScopedModelsMarker); !scoped {
		return nil, false, ""
	}
	userKey := reservedScopedModelsCacheKey(baseKey, reservedRequestUserID(ctx))
	if cached, found := s.modelsListCache.Get(userKey); found {
		if entry, ok := cached.(modelsListCacheEntry); ok && entry.shared == shared {
			return cloneStringSlice(entry.models), true, ""
		}
	}
	return nil, false, userKey
}

// scopeModelsListToReservedUser 在候选里有保留账号时按当前用户过滤，并把缓存切到用户键。
func (s *GatewayService) scopeModelsListToReservedUser(ctx context.Context, accounts []Account, baseKey, cacheKey string) ([]Account, string) {
	if !hasReservedAccount(accounts) {
		return accounts, cacheKey
	}
	if s.modelsListCache != nil {
		s.modelsListCache.Set(baseKey, reservedScopedModelsMarker{}, s.modelsListCacheTTL)
	}
	return FilterReservedAccountsCopy(ctx, accounts), reservedScopedModelsCacheKey(baseKey, reservedRequestUserID(ctx))
}

func (s *GatewayService) deleteReservedScopedModelsCache(baseKey string) {
	prefix := baseKey + "|reserved_user:"
	for key := range s.modelsListCache.Items() {
		if strings.HasPrefix(key, prefix) {
			s.modelsListCache.Delete(key)
		}
	}
}
