package service

// DefaultVolcengineModelIDs 是火山引擎（国内火山方舟 + 国外 BytePlus ModelArk）
// 默认的 Seedream 原生生图模型清单。供 volcengine 账号默认可用模型、分组模型列表
// 候选及 composite 候选使用，避免未配置 model_mapping 时回落到 Claude 默认列表。
//
// 前端同源静态表：frontend/src/composables/useModelWhitelist.ts 的
// getModelsByPlatform 'volcengine' case 必须与这里保持同一集合，
// 两侧各有测试钉住（volcengine_models_test.go / useModelWhitelist.spec.ts），
// 改动任一侧须同步另一侧。
func DefaultVolcengineModelIDs() []string {
	return []string{
		// 国内（火山方舟 Volcengine Ark）
		"doubao-seedream-5-5-261028",
		"doubao-seedream-5-0-pro-260628",
		"doubao-seedream-5-0-flash-260915",
		"doubao-seedream-5-0-260128",
		"doubao-seedream-4-5-251128",
		"doubao-seedream-4-0-250828",
		// 国外（BytePlus ModelArk）
		"dola-seedream-5-5-261028",
		"dola-seedream-5-0-pro-260628",
		"dola-seedream-5-0-flash-260915",
		"seedream-5-0-260128",
		"seedream-4-5-251128",
		"seedream-4-0-250828",
	}
}
