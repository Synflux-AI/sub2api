package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ingresssource"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

const (
	SeedanceEndpointCreate           GrokMediaEndpoint        = "seedance_create"
	SeedanceEndpointStatus           GrokMediaEndpoint        = "seedance_status"
	SeedanceEndpointDelete           GrokMediaEndpoint        = "seedance_delete"
	SeedanceEndpointContent          GrokMediaEndpoint        = "seedance_content"
	OpenAIEndpointCapabilitySeedance OpenAIEndpointCapability = "seedance"
)

// Seedance 按秒计费的默认参数。上游未声明默认值时按 5 秒、720p 预估；
// 成片计费以上游查询响应回传的 duration / resolution 为准。
const (
	SeedanceBillingModePerSecond          = "per_second"
	SeedanceDefaultDurationSeconds        = 5
	SeedanceMaxBillingDurationSeconds     = 3600
	seedanceDraftResolution               = VideoBillingResolution480P
	seedanceDraftTaskResolution           = VideoBillingResolution1080P
	seedanceDefaultResolution             = VideoBillingResolution720P
	seedanceTaskStatusSucceeded           = "succeeded"
	seedanceContentNotReadyErrorCode      = "video_not_ready"
	seedanceContentUnavailableErrorCode   = "video_content_unavailable"
	seedanceContentUnavailableErrorReason = "Video content is temporarily unavailable; query the task again and retry"
)

func (e GrokMediaEndpoint) IsSeedance() bool {
	return e == SeedanceEndpointCreate || e == SeedanceEndpointStatus || e == SeedanceEndpointDelete || e == SeedanceEndpointContent
}

// SeedanceTaskKey isolates ownership and billing keys from other video providers.
func SeedanceTaskKey(id string) string { return "seedance:" + strings.TrimSpace(id) }

func ParseSeedanceRequest(body []byte) (GrokMediaRequestInfo, error) {
	var info GrokMediaRequestInfo
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return info, fmt.Errorf("request body must be a JSON object")
	}
	model := gjson.GetBytes(body, "model")
	if model.Type != gjson.String || strings.TrimSpace(model.String()) == "" {
		return info, fmt.Errorf("model is required")
	}
	content := gjson.GetBytes(body, "content")
	if !content.IsArray() || len(content.Array()) == 0 {
		return info, fmt.Errorf("content must be a non-empty array")
	}
	info.Model = strings.TrimSpace(model.String())
	var texts []string
	for _, item := range content.Array() {
		switch item.Get("type").String() {
		case "text":
			texts = append(texts, item.Get("text").String())
		case "image_url":
			info.InputImageURLs = append(info.InputImageURLs, item.Get("image_url.url").String())
		}
	}
	info.Prompt = strings.Join(texts, "\n")
	return info, nil
}

// SeedanceBillingPlan 是创建任务时冻结的计费口径，写入 pending billing 快照，
// 任务完成时按它结算；中途修改价格配置不会改变已提交任务的计费方式。
type SeedanceBillingPlan struct {
	PerSecond       bool
	Resolution      string
	DurationSeconds int
}

// SeedanceBillingPlanError 表示创建请求在当前计费口径下不可受理。
type SeedanceBillingPlanError struct {
	StatusCode int
	ErrType    string
	Message    string
}

func (e *SeedanceBillingPlanError) Error() string { return e.Message }

func seedancePlanBadRequest(format string, args ...any) *SeedanceBillingPlanError {
	return &SeedanceBillingPlanError{StatusCode: http.StatusBadRequest, ErrType: "invalid_request_error", Message: fmt.Sprintf(format, args...)}
}

// seedanceUsesPerSecondPricing 报告该模型是否按秒计费：渠道定价为 video 模式，
// 或分组 video_model_prices 为该模型显式配置了任一分辨率单价。只配置了分组通用
// 视频价（video_price_720p 等）不切换口径，避免改变既有 Seedance 分组的 token 计费。
func (s *OpenAIGatewayService) seedanceUsesPerSecondPricing(ctx context.Context, apiKey *APIKey, model string) bool {
	if apiKey == nil || apiKey.Group == nil {
		return false
	}
	if resolved := s.resolveOpenAIChannelPricing(ctx, model, apiKey); resolved != nil {
		if resolved.Mode == BillingModeVideo {
			return true
		}
		if resolved.Mode == BillingModeToken {
			return false
		}
	}
	if groupHasVideoModelPrice(apiKey.Group, model) {
		return true
	}
	refreshed := s.apiKeyWithFreshGroupMediaPricing(ctx, apiKey)
	return refreshed != apiKey && refreshed != nil && groupHasVideoModelPrice(refreshed.Group, model)
}

func groupHasVideoModelPrice(group *Group, model string) bool {
	if group == nil {
		return false
	}
	for _, tier := range []string{VideoBillingResolution480P, VideoBillingResolution720P, VideoBillingResolution1080P} {
		if LookupVideoModelPrice(group.VideoModelPrices, model, tier) != nil {
			return true
		}
	}
	return false
}

// PlanSeedanceBilling 决定创建请求的计费口径。按 token 计费时不做额外校验（保持原生
// 协议透传）；按秒计费时校验时长与分辨率可计费，并要求对应分辨率已配置价格。
func (s *OpenAIGatewayService) PlanSeedanceBilling(ctx context.Context, apiKey *APIKey, userID int64, model string, body []byte) (SeedanceBillingPlan, error) {
	if !s.seedanceUsesPerSecondPricing(ctx, apiKey, model) {
		return SeedanceBillingPlan{}, nil
	}
	plan := SeedanceBillingPlan{PerSecond: true, Resolution: seedanceDefaultResolution}

	draftTaskID := ""
	for _, item := range gjson.GetBytes(body, "content").Array() {
		if item.Get("type").String() == "draft_task" {
			draftTaskID = strings.TrimSpace(item.Get("draft_task.id").String())
			if draftTaskID == "" {
				return plan, seedancePlanBadRequest("draft_task.id is required")
			}
		}
	}
	switch {
	case draftTaskID != "":
		plan.Resolution = seedanceDraftTaskResolution
	case gjson.GetBytes(body, "draft").Bool():
		plan.Resolution = seedanceDraftResolution
	}

	if raw := gjson.GetBytes(body, "resolution"); raw.Exists() {
		if raw.Type != gjson.String {
			return plan, seedancePlanBadRequest("resolution must be a string")
		}
		resolution, ok := LookupVideoBillingResolution(raw.String())
		if !ok {
			return plan, seedancePlanBadRequest("resolution %q is not supported for per-second billing; use 480p, 720p or 1080p", raw.String())
		}
		plan.Resolution = resolution
	}

	if raw := gjson.GetBytes(body, "duration"); raw.Exists() {
		if raw.Type != gjson.Number || raw.Float() != float64(raw.Int()) {
			return plan, seedancePlanBadRequest("duration must be an integer number of seconds")
		}
		switch seconds := raw.Int(); {
		case seconds == -1:
			return plan, seedancePlanBadRequest("duration -1 (auto) is not supported for per-second billing; specify the duration in seconds")
		case seconds < 1 || seconds > SeedanceMaxBillingDurationSeconds:
			return plan, seedancePlanBadRequest("duration must be between 1 and %d seconds", SeedanceMaxBillingDurationSeconds)
		default:
			plan.DurationSeconds = int(seconds)
		}
	}
	if plan.DurationSeconds == 0 && draftTaskID != "" {
		// 成片继承样片时长：取同一 API Key 下样片任务的计费快照。
		var draft *VideoTask
		if apiKey != nil {
			draft, _ = s.LookupOwnedVideoTask(ctx, VideoTaskProviderSeedance, SeedanceTaskKey(draftTaskID), userID, apiKey.ID)
		}
		draftSeconds := 0
		if draft != nil {
			draftSeconds = draft.RequestedDurationSeconds
			if v, ok := numberFromAny(draft.ObservedUnits["duration_seconds"]); ok && v > 0 {
				draftSeconds = int(v)
			}
		}
		if draftSeconds <= 0 {
			return plan, seedancePlanBadRequest("draft task %q was not found or has expired; generate the draft again", draftTaskID)
		}
		plan.DurationSeconds = draftSeconds
	}
	if plan.DurationSeconds == 0 {
		plan.DurationSeconds = SeedanceDefaultDurationSeconds
	}

	if !s.HasVideoPricing(ctx, apiKey, model, plan.Resolution) {
		return plan, &SeedanceBillingPlanError{
			StatusCode: http.StatusForbidden,
			ErrType:    "permission_error",
			Message:    fmt.Sprintf("Video pricing for resolution %s is not configured for this model in the current group", plan.Resolution),
		}
	}
	return plan, nil
}

func buildSeedanceURL(base string, endpoint GrokMediaEndpoint, taskID string) (string, error) {
	// Accept an origin, a proxy prefix, or the full Ark API base.
	base = volcengineArkAPIBase(base) + "/contents/generations/tasks"
	if endpoint != SeedanceEndpointCreate {
		if err := validateUpstreamPathSegment("Seedance task ID", taskID); err != nil || strings.TrimSpace(taskID) == "" {
			return "", fmt.Errorf("invalid Seedance task ID")
		}
		base += "/" + taskID
	}
	return base, nil
}

// seedanceContentProxyURL 构造本站成片下载地址，沿用客户端请求的路径前缀
// （/api/v3、/v3、/v1 或无前缀），并补全为绝对地址，客户端可直接 curl -L。
// 域名优先取入口网关注入的客户实际访问域名（X-Linky-Ingress-Host，经 ingresssource
// 清洗后透传到请求 context），避免在边缘网关/CDN 回源时把源站 Host 返回给客户；
// 缺失或不是合法主机名时回退到请求 Host。
func seedanceContentProxyURL(c *gin.Context, upstreamTaskID string) string {
	if c == nil || c.Request == nil || c.Request.URL == nil || strings.TrimSpace(upstreamTaskID) == "" {
		return ""
	}
	path := c.Request.URL.Path
	prefix := ""
	if idx := strings.Index(path, "/contents/generations/tasks"); idx > 0 {
		prefix = path[:idx]
	}
	rel := prefix + "/contents/generations/tasks/" + url.PathEscape(upstreamTaskID) + "/content"
	host := seedanceIngressHost(c.Request.Context())
	if host == "" {
		host = strings.TrimSpace(c.Request.Host)
	}
	if host == "" {
		return rel
	}
	scheme := "http"
	if c.Request.TLS != nil || strings.EqualFold(strings.TrimSpace(c.GetHeader("X-Forwarded-Proto")), "https") {
		scheme = "https"
	}
	return scheme + "://" + host + rel
}

// seedanceIngressHost 返回可用于拼接绝对地址的入口域名：仅接受 host 或 host:port
// （含 [IPv6]:port），带路径、userinfo、查询串、片段等任何额外成分一律不采信。
func seedanceIngressHost(ctx context.Context) string {
	host := ingresssource.HostFromContext(ctx)
	if host == "" {
		return ""
	}
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '-', r == ':', r == '[', r == ']':
		default:
			return ""
		}
	}
	u, err := url.Parse("http://" + host)
	if err != nil || u.Host != host || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return host
}

// rewriteSeedanceStatusBody 隐藏上游信息：content.video_url 改写为本站下载地址，
// content 中其他上游链接（如尾帧图）一律移除；model 回写为客户端请求的模型名。
func rewriteSeedanceStatusBody(body []byte, proxyURL, clientModel string) []byte {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return body
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var root map[string]any
	if err := decoder.Decode(&root); err != nil || root == nil {
		return body
	}
	if content, ok := root["content"].(map[string]any); ok {
		for key, value := range content {
			if key == "video_url" {
				if proxyURL != "" {
					content[key] = proxyURL
				} else {
					delete(content, key)
				}
				continue
			}
			if str, isStr := value.(string); isStr && looksLikeURL(str) {
				delete(content, key)
			}
		}
	}
	if clientModel = strings.TrimSpace(clientModel); clientModel != "" {
		if _, ok := root["model"]; ok {
			root["model"] = clientModel
		}
	}
	out, err := json.Marshal(root)
	if err != nil {
		return body
	}
	return out
}

func looksLikeURL(value string) bool {
	lower := strings.ToLower(strings.TrimSpace(value))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// seedanceCompletionResult 把上游成功态换算为计费单位：按秒口径给出 VideoCount / 时长 /
// 分辨率（优先上游回传值，可防止通过文本指令改写时长造成少收）；token 口径取
// usage.completion_tokens。
func seedanceCompletionResult(result *OpenAIForwardResult, statusBody []byte, pending *GrokVideoPendingBilling) {
	if gjson.GetBytes(statusBody, "status").String() != seedanceTaskStatusSucceeded {
		return
	}
	result.VideoTaskSucceeded = true
	if pending == nil || pending.VideoBillingMode != SeedanceBillingModePerSecond {
		result.Usage.OutputTokens = max(0, int(gjson.GetBytes(statusBody, "usage.completion_tokens").Int()))
		return
	}
	resolution := pending.VideoResolution
	if reported, ok := LookupVideoBillingResolution(gjson.GetBytes(statusBody, "resolution").String()); ok {
		resolution = reported
	}
	seconds := pending.VideoDurationSeconds
	if reported := gjson.GetBytes(statusBody, "duration"); reported.Type == gjson.Number && reported.Int() > 0 {
		seconds = int(reported.Int())
	}
	maxSeconds := pending.VideoDurationMaxSeconds
	if maxSeconds <= 0 {
		maxSeconds = SeedanceMaxBillingDurationSeconds
	}
	result.VideoCount = 1
	result.VideoResolution = NormalizeVideoBillingResolutionOrDefault(firstNonEmpty(resolution, seedanceDefaultResolution))
	result.VideoDurationMaxSeconds = maxSeconds
	result.VideoDurationSeconds = NormalizeVideoBillingDurationSecondsWithMax(seconds, maxSeconds)
}

func (s *OpenAIGatewayService) seedanceDo(ctx context.Context, c *gin.Context, account *Account, method, target string, body []byte, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c != nil && c.Request != nil && (method == http.MethodPost || method == http.MethodDelete) {
		// 上游以 Idempotency-Key 识别同一次提交 / 取消操作的重试。
		if key := strings.TrimSpace(c.GetHeader("Idempotency-Key")); key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
	}
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	return s.museVideoDo(c, account, req)
}

// ForwardSeedance preserves the Ark protocol, including multimodal content and
// future fields. Only model is rewritten using the account's configured mapping;
// status responses hide upstream links and models behind the gateway.
func (s *OpenAIGatewayService) ForwardSeedance(ctx context.Context, c *gin.Context, account *Account, endpoint GrokMediaEndpoint, owner VideoTaskOwner, taskID string, body []byte) (*OpenAIForwardResult, error) {
	if !account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedance) || !endpoint.IsSeedance() {
		return nil, fmt.Errorf("seedance requires an OpenAI API key account with a custom base URL")
	}
	base, err := s.validateUpstreamBaseURL(account.GetCredential("base_url"))
	if err != nil {
		return nil, err
	}
	upstreamTaskID := strings.TrimPrefix(taskID, "seedance:")
	target, err := buildSeedanceURL(base, endpoint, upstreamTaskID)
	if err != nil {
		return nil, err
	}
	model, upstreamModel := "", ""
	method := http.MethodGet
	switch endpoint {
	case SeedanceEndpointCreate:
		info, parseErr := ParseSeedanceRequest(body)
		if parseErr != nil {
			return nil, parseErr
		}
		model = info.Model
		upstreamModel = account.GetMappedModel(model)
		body, err = sjson.SetBytes(body, "model", upstreamModel)
		if err != nil {
			return nil, err
		}
		method = http.MethodPost
	case SeedanceEndpointDelete:
		method = http.MethodDelete
		body = nil
		// 删除前先确认任务状态：已成功的任务先进入结算再删除，避免删除后再也查不到而漏收。
		s.beforeSeedanceDelete(ctx, account)
	default:
		body = nil
	}
	token := strings.TrimSpace(account.GetCredential("api_key"))
	if token == "" {
		return nil, fmt.Errorf("seedance account missing api_key")
	}
	started := time.Now()
	resp, err := s.seedanceDo(ctx, c, account, method, target, body, token)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	responseBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, err
	}
	// Do not retry ambiguous asynchronous creates: the upstream may already have
	// accepted a billable job. Preserve native error codes and response bodies.
	if resp.StatusCode >= 300 {
		writeGrokMediaResponse(c, resp, responseBody, s.responseHeaderFilter)
		return nil, fmt.Errorf("seedance upstream status %d", resp.StatusCode)
	}
	result := &OpenAIForwardResult{Model: model, BillingModel: model, UpstreamModel: upstreamModel, Duration: time.Since(started), ResponseHeaders: resp.Header.Clone()}
	switch endpoint {
	case SeedanceEndpointCreate:
		id := strings.TrimSpace(gjson.GetBytes(responseBody, "id").String())
		if id == "" {
			return nil, fmt.Errorf("seedance create response missing task ID")
		}
		result.ResponseID = SeedanceTaskKey(id)
		result.VideoUpstreamTaskID = id
		if err := runVideoTaskCreatedHook(ctx, id, SeedanceTaskKey(id), upstreamModel, account.ID); err != nil {
			logger.L().Error("seedance.task_tracking_failed",
				zap.Int64("account_id", account.ID),
				zap.String("upstream_task_id", id),
				zap.Error(err))
			MarkResponseCommitted(c)
			writeGrokMediaErrorResponse(c, http.StatusBadGateway, "upstream_error",
				"Video task was submitted but could not be tracked; contact support with this request ID before retrying", "video_task_tracking_failed")
			return nil, fmt.Errorf("seedance task tracking failed: %w", err)
		}
	case SeedanceEndpointDelete:
		result.ResponseID = taskID
		s.afterSeedanceDelete(ctx, account)
	case SeedanceEndpointStatus, SeedanceEndpointContent:
		pending := videoTaskPending(VideoTaskFromContext(ctx))
		result.ResponseID = taskID
		result.UpstreamModel = gjson.GetBytes(responseBody, "model").String()
		seedanceCompletionResult(result, responseBody, pending)
		if endpoint == SeedanceEndpointContent {
			return s.streamSeedanceContent(ctx, c, account, upstreamTaskID, responseBody, result)
		}
		clientModel := owner.OriginalModel
		if pending != nil {
			clientModel = firstNonEmpty(pending.OriginalModel, pending.Model, clientModel)
		}
		responseBody = rewriteSeedanceStatusBody(responseBody, seedanceContentProxyURL(c, upstreamTaskID), clientModel)
		resp.Header.Del("Content-Length")
	}
	writeGrokMediaResponse(c, resp, responseBody, s.responseHeaderFilter)
	return result, nil
}

// streamSeedanceContent 在确认任务成功（同时完成计费判定）后，用上游签名地址拉取成片
// 并流式转发。签名地址自带鉴权，不携带账号凭据；上游错误不透传原始内容，避免泄露上游域名。
func (s *OpenAIGatewayService) streamSeedanceContent(ctx context.Context, c *gin.Context, account *Account, upstreamTaskID string, statusBody []byte, result *OpenAIForwardResult) (*OpenAIForwardResult, error) {
	if !result.VideoTaskSucceeded {
		MarkResponseCommitted(c)
		writeGrokMediaErrorResponse(c, http.StatusConflict, "invalid_request_error", "Video is not ready; poll the task until status is succeeded", seedanceContentNotReadyErrorCode)
		return &OpenAIForwardResult{ResponseID: result.ResponseID}, nil
	}
	videoURL := strings.TrimSpace(gjson.GetBytes(statusBody, "content.video_url").String())
	target := ""
	if looksLikeURL(videoURL) {
		target, _ = s.validateOutboundURL(videoURL)
	}
	if target == "" {
		logger.L().Error("seedance.content_url_rejected",
			zap.Int64("account_id", account.ID),
			zap.String("upstream_task_id", upstreamTaskID))
		setOpsUpstreamError(c, 0, "seedance video_url missing or rejected by outbound URL policy", "")
		MarkResponseCommitted(c)
		writeGrokMediaErrorResponse(c, http.StatusBadGateway, "upstream_error", seedanceContentUnavailableErrorReason, seedanceContentUnavailableErrorCode)
		return result, nil
	}
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "*/*")
	if rangeHeader := strings.TrimSpace(c.GetHeader("Range")); rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	contentResp, err := s.museVideoDo(c, account, req)
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportErrorWithURL(ctx, c, account, err, false, "", false)
	}
	defer func() { _ = contentResp.Body.Close() }()
	if contentResp.StatusCode >= 300 && contentResp.StatusCode < 400 {
		contentResp, err = s.followMuseVideoContentRedirect(ctx, c, account, contentResp)
		if err != nil {
			return nil, err
		}
		defer func() { _ = contentResp.Body.Close() }()
	}
	if contentResp.StatusCode >= 400 && contentResp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		logger.L().Warn("seedance.content_download_failed",
			zap.Int64("account_id", account.ID),
			zap.String("upstream_task_id", upstreamTaskID),
			zap.Int("upstream_status", contentResp.StatusCode))
		setOpsUpstreamError(c, contentResp.StatusCode, "seedance video content download failed", "")
		MarkResponseCommitted(c)
		writeGrokMediaErrorResponse(c, http.StatusBadGateway, "upstream_error", seedanceContentUnavailableErrorReason, seedanceContentUnavailableErrorCode)
		return result, nil
	}
	if err := writeGrokMediaContentResponse(c, contentResp); err != nil {
		return nil, err
	}
	return result, nil
}

// beforeSeedanceDelete 删除 / 取消前查询一次上游状态：已成功则先固化计费单位进入 settling。
func (s *OpenAIGatewayService) beforeSeedanceDelete(ctx context.Context, account *Account) {
	task := VideoTaskFromContext(ctx)
	if task == nil || task.IsTerminal() || task.Status == VideoTaskStatusSettling || s.videoTaskRepo == nil {
		return
	}
	q, err := s.QueryVideoTaskStatus(context.WithoutCancel(ctx), account, task)
	if err != nil || q == nil || q.State != VideoObsStateSucceeded {
		return
	}
	obs := s.videoTaskObservationFromQuery(task, q, task.Attempts+1, time.Now(), DefaultVideoTaskMaxTracking, time.Now())
	if obs == nil || obs.Status != VideoTaskStatusSettling {
		return
	}
	if err := s.videoTaskRepo.RecordObservation(context.WithoutCancel(ctx), task.ID, obs); err != nil {
		logger.L().Warn("seedance.pre_delete_observation_failed", zap.Int64("task_id", task.ID), zap.Error(err))
		return
	}
	task.Status = VideoTaskStatusSettling
}

// afterSeedanceDelete 上游确认删除 / 取消后：未成功的任务标记取消并释放冻结；
// 已进入 settling 的任务保持，由结算 worker 完成记账。
func (s *OpenAIGatewayService) afterSeedanceDelete(ctx context.Context, account *Account) {
	_ = account
	task := VideoTaskFromContext(ctx)
	if task == nil || task.IsTerminal() || task.Status == VideoTaskStatusSettling || s.videoTaskRepo == nil {
		return
	}
	dctx := context.WithoutCancel(ctx)
	obs := &VideoTaskObservation{
		Status:         VideoTaskStatusCancelled,
		UpstreamStatus: "deleted",
		ReleaseReason:  "cancelled",
		Attempts:       task.Attempts,
		NextAttemptAt:  time.Now(),
	}
	if err := s.videoTaskRepo.RecordObservation(dctx, task.ID, obs); err != nil {
		logger.L().Warn("seedance.delete_mark_cancelled_failed", zap.Int64("task_id", task.ID), zap.Error(err))
		return
	}
	task.Status = VideoTaskStatusCancelled
	if task.HoldState == VideoTaskHoldHeld {
		if err := releaseVideoHold(dctx, s.usageBillingRepo, task); err == nil {
			_ = s.videoTaskRepo.UpdateHoldState(dctx, task.ID, VideoTaskHoldReleased)
		}
	}
}
