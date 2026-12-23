package service

import (
	"context"
	"errors"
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

// buildVolcengineOpenAICompatModelsURL 返回 OpenAI 兼容模型列表地址：去掉 base_url 末尾的
// /api/v3 或 /v3 后拼 /v1/models。New API 等第三方中转只透传方舟媒体接口，模型列表走这里。
func buildVolcengineOpenAICompatModelsURL(base string) string {
	base = strings.TrimRight(base, "/")
	for _, suffix := range []string{"/api/v3", "/v3"} {
		if strings.HasSuffix(base, suffix) {
			base = strings.TrimSuffix(base, suffix)
			break
		}
	}
	return buildV1ModelsURL(base)
}

// buildVolcengineUpstreamModelsRequest 用账号 API Key 构造方舟模型列表请求。
func (s *AccountTestService) buildVolcengineUpstreamModelsRequest(ctx context.Context, account *Account) (*http.Request, error) {
	return s.buildVolcengineModelsRequest(ctx, account, buildVolcengineModelsURL)
}

// buildVolcengineModelsRequest 按 buildURL 构造模型列表请求。
// volcengine 账号只有配置了 base_url 才可调度，这里同样要求 base_url，不猜测区域默认值。
func (s *AccountTestService) buildVolcengineModelsRequest(ctx context.Context, account *Account, buildURL func(string) string) (*http.Request, error) {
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

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildURL(normalizedBaseURL), nil)
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid Volcengine model list URL", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	account.ApplyHeaderOverrides(withoutHeaderOverrideRequestScope(req.Context()), req.Header)
	return req, nil
}

// fetchVolcengineUpstreamModels 拉取 key 可用的全部模型，不按用途过滤。
// 先请求方舟 /api/v3/models；该路径不存在（404/405）或返回的不是 JSON（第三方中转对
// 未知路径回落到网页）时，改请求 OpenAI 兼容的 /v1/models。鉴权、限流与 5xx 等错误直接
// 返回，避免第二次请求掩盖真实原因。
func (s *AccountTestService) fetchVolcengineUpstreamModels(ctx context.Context, account *Account) ([]string, []byte, *http.Request, error) {
	req, err := s.buildVolcengineUpstreamModelsRequest(ctx, account)
	if err != nil {
		return nil, nil, nil, err
	}
	models, body, err := s.readVolcengineModelList(req, account)
	if err == nil || !volcengineModelListShouldTryOpenAICompat(err) {
		return models, body, req, err
	}

	compatReq, buildErr := s.buildVolcengineModelsRequest(ctx, account, buildVolcengineOpenAICompatModelsURL)
	if buildErr != nil {
		return nil, nil, req, buildErr
	}
	models, body, compatErr := s.readVolcengineModelList(compatReq, account)
	if compatErr == nil {
		return models, body, compatReq, nil
	}
	return nil, nil, compatReq, &UpstreamModelSyncError{
		Kind: UpstreamModelSyncErrorUpstream,
		Message: fmt.Sprintf(
			"The base URL does not provide a model list at /api/v3/models (%s) or /v1/models (%s)",
			volcengineModelListFailureSummary(err), volcengineModelListFailureSummary(compatErr),
		),
		StatusCode: upstreamModelSyncStatusCode(compatErr),
		Err:        errors.Join(err, compatErr),
	}
}

// errVolcengineModelListNotJSON 标记 2xx 但响应体不是模型列表 JSON 的情况。
var errVolcengineModelListNotJSON = errors.New("volcengine model list response was not valid JSON")

func (s *AccountTestService) readVolcengineModelList(req *http.Request, account *Account) ([]string, []byte, error) {
	body, err := s.readUpstreamModelsResponse(req, account)
	if err != nil {
		return nil, nil, err
	}
	models, err := extractUpstreamModelIDs(body)
	if err != nil {
		return nil, nil, newUpstreamModelSyncUpstreamError(
			"Upstream model list response was not valid JSON", errors.Join(errVolcengineModelListNotJSON, err),
		)
	}
	if len(models) == 0 {
		return nil, nil, newUpstreamModelSyncUpstreamError("Upstream returned no supported models", nil)
	}
	return models, body, nil
}

func volcengineModelListShouldTryOpenAICompat(err error) bool {
	return upstreamModelListEndpointUnsupported(err) || errors.Is(err, errVolcengineModelListNotJSON)
}

func volcengineModelListFailureSummary(err error) string {
	if statusCode := upstreamModelSyncStatusCode(err); statusCode > 0 {
		return fmt.Sprintf("HTTP %d", statusCode)
	}
	if errors.Is(err, errVolcengineModelListNotJSON) {
		return "non-JSON response"
	}
	var syncErr *UpstreamModelSyncError
	if errors.As(err, &syncErr) {
		return syncErr.SafeMessage()
	}
	return "request failed"
}
