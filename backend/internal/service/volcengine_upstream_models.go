package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// volcengineArkAPIBase 兼容源站、代理前缀与完整 /api/v3 三种 base_url 写法，返回方舟 API 根。
// Seedream、Seedance 与模型列表同步共用，保证三者对同一 base_url 的解释一致。
func volcengineArkAPIBase(base string) string {
	base = strings.TrimRight(base, "/")
	if !strings.HasSuffix(base, "/api/v3") && !strings.HasSuffix(base, "/v3") {
		base += "/api/v3"
	}
	return base
}

// buildVolcengineModelsURL 返回方舟模型列表地址（GET /api/v3/models，国内方舟与 BytePlus ModelArk 同构）。
func buildVolcengineModelsURL(base string) string {
	return volcengineArkAPIBase(base) + "/models"
}

// buildVolcengineUpstreamModelsRequest 用账号 API Key 构造方舟模型列表请求。
// volcengine 账号只有配置了 base_url 才可调度，这里同样要求 base_url，不猜测区域默认值。
func (s *AccountTestService) buildVolcengineUpstreamModelsRequest(ctx context.Context, account *Account) (*http.Request, error) {
	if account.Type != AccountTypeAPIKey {
		return nil, newUpstreamModelSyncUnsupportedError(
			fmt.Sprintf("Unsupported Volcengine account type for upstream model sync: %s", account.Type), nil,
		)
	}
	apiKey := strings.TrimSpace(account.GetCredential("api_key"))
	if apiKey == "" {
		return nil, newUpstreamModelSyncConfigError("No Volcengine API key is available", nil)
	}
	baseURL := strings.TrimSpace(account.GetCredential("base_url"))
	if baseURL == "" {
		return nil, newUpstreamModelSyncConfigError("No Volcengine base URL is configured for this account", nil)
	}
	normalizedBaseURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid Volcengine base URL", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildVolcengineModelsURL(normalizedBaseURL), nil)
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid Volcengine model list URL", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	account.ApplyHeaderOverrides(withoutHeaderOverrideRequestScope(req.Context()), req.Header)
	return req, nil
}

// volcengineServedModelDomains 是 volcengine 账号实际承接的方舟模型领域：
// 账号只服务 Seedream 生图与 Seedance 视频任务入口，文本/向量等模型无法经它调度。
var volcengineServedModelDomains = map[string]struct{}{
	"imagegeneration": {},
	"videogeneration": {},
}

// extractVolcengineUpstreamModelIDs 解析方舟模型列表，仅保留生图与视频模型。
// 未携带 domain 的条目无法判定用途，保守保留，交由管理员取舍。
func extractVolcengineUpstreamModelIDs(body []byte) ([]string, error) {
	var response struct {
		Data []struct {
			ID     string `json:"id"`
			Domain string `json:"domain"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("parse volcengine model list: %w", err)
	}
	models := make([]string, 0, len(response.Data))
	for _, entry := range response.Data {
		domain := strings.ToLower(strings.TrimSpace(entry.Domain))
		if domain != "" {
			if _, served := volcengineServedModelDomains[domain]; !served {
				continue
			}
		}
		models = append(models, entry.ID)
	}
	return dedupeAndSortModelIDs(models), nil
}
