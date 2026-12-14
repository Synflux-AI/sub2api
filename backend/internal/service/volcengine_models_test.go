//go:build unit

package service

// volcengine 默认 Seedream 生图模型清单的数据源钉测。
//
// 前端同源静态表：frontend/src/composables/useModelWhitelist.ts 的
// getModelsByPlatform 'volcengine' case 必须与 DefaultVolcengineModelIDs()
// 保持同一集合，两侧各有测试钉住（对侧：useModelWhitelist.spec.ts），
// 改动任一侧须同步另一侧。

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDefaultVolcengineModelIDs(t *testing.T) {
	ids := DefaultVolcengineModelIDs()

	require.Len(t, ids, 12)

	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		require.NotEmpty(t, id)
		require.NotContains(t, seen, id, "duplicate model id %q", id)
		seen[id] = struct{}{}
		require.NotContains(t, strings.ToLower(id), "claude", "claude 模型不得串入 volcengine 目录: %q", id)
		require.Contains(t, id, "seedream", "当前目录只包含 Seedream 生图模型: %q", id)
	}

	require.Equal(t, []string{
		"doubao-seedream-5-5-261028",
		"doubao-seedream-5-0-pro-260628",
		"doubao-seedream-5-0-flash-260915",
		"doubao-seedream-5-0-260128",
		"doubao-seedream-4-5-251128",
		"doubao-seedream-4-0-250828",
		"dola-seedream-5-5-261028",
		"dola-seedream-5-0-pro-260628",
		"dola-seedream-5-0-flash-260915",
		"seedream-5-0-260128",
		"seedream-4-5-251128",
		"seedream-4-0-250828",
	}, ids)
}

func TestDefaultModelsListCandidateIDs_Volcengine(t *testing.T) {
	volcengine := defaultModelsListCandidateIDs(PlatformVolcengine)
	require.Equal(t, DefaultVolcengineModelIDs(), volcengine)

	composite := defaultModelsListCandidateIDs(PlatformComposite)
	for _, id := range DefaultVolcengineModelIDs() {
		require.Contains(t, composite, id)
	}
}
