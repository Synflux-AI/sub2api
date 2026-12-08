package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// Muse 视频接入：Muse 视频的多个上游渠道统一以 OpenAI Videos 协议对外提供。
// 模型名不在代码中写死，具体上游由带 muse_video 能力的账号承接。
const (
	MuseVideoEndpointCreate           GrokMediaEndpoint        = "muse_video_create"
	MuseVideoEndpointStatus           GrokMediaEndpoint        = "muse_video_status"
	MuseVideoEndpointContent          GrokMediaEndpoint        = "muse_video_content"
	OpenAIEndpointCapabilityMuseVideo OpenAIEndpointCapability = "muse_video"

	// MuseVideoTaskIDPrefix 是对外任务 ID 前缀，查询 / 下载按它分流。
	MuseVideoTaskIDPrefix = "vid_"
	museVideoProvider     = "muse_video"
	museVideoMaxIdemKey   = 255
)

func (e GrokMediaEndpoint) IsMuseVideo() bool {
	return e == MuseVideoEndpointCreate || e == MuseVideoEndpointStatus || e == MuseVideoEndpointContent
}

// IsMuseVideoTaskID 报告 id 是否为本网关签发的 Muse 视频任务 ID。
func IsMuseVideoTaskID(id string) bool {
	id = strings.TrimSpace(id)
	return strings.HasPrefix(id, MuseVideoTaskIDPrefix) && len(id) > len(MuseVideoTaskIDPrefix) && isSafeUpstreamPathSegment(id)
}

// NewMuseVideoTaskID 生成随机任务 ID。
func NewMuseVideoTaskID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// crypto/rand 不可用时退化为时间戳，仍保证同进程内唯一性足够。
		return MuseVideoTaskIDPrefix + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return MuseVideoTaskIDPrefix + hex.EncodeToString(buf[:])
}

// MuseVideoTaskIDForIdempotencyKey 把客户端 Idempotency-Key 映射为确定性的任务 ID：
// 同一用户 / API Key 用同一个键重复提交，得到同一个任务 ID，从而只建一次任务、只计费一次。
func MuseVideoTaskIDForIdempotencyKey(userID, apiKeyID int64, key string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("muse-video:%d:%d:%s", userID, apiKeyID, strings.TrimSpace(key))))
	return MuseVideoTaskIDPrefix + hex.EncodeToString(sum[:16])
}

// ValidateMuseVideoIdempotencyKey 校验客户端 Idempotency-Key。
func ValidateMuseVideoIdempotencyKey(key string) error {
	if len(key) > museVideoMaxIdemKey {
		return fmt.Errorf("Idempotency-Key must be at most %d characters", museVideoMaxIdemKey)
	}
	return nil
}

// museVideoUpstreamIdempotencyKey 生成发往上游的幂等键。客户端键按用户 / API Key
// 命名空间哈希后再发出，避免不同用户在同一上游账号上用相同的键撞到彼此的任务。
func museVideoUpstreamIdempotencyKey(owner VideoTaskOwner, clientKey, taskID string) string {
	clientKey = strings.TrimSpace(clientKey)
	if clientKey == "" {
		return taskID
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("muse-video-upstream:%d:%d:%s", owner.UserID, owner.APIKeyID, clientKey)))
	return hex.EncodeToString(sum[:])
}

// VideoTaskOwner 标识任务归属；任务映射与计费快照都按归属隔离。
type VideoTaskOwner struct {
	GroupID       *int64
	UserID        int64
	APIKeyID      int64
	OriginalModel string
}

// ParseMuseVideoRequest 解析客户端请求：先把兼容别名统一改为标准字段，再提取内容
// 审核与计费所需字段。只拒绝无法计费的请求（时长非法、n>1、分辨率无法识别）；
// 素材格式不做限制，上游不接受时其错误原样透传给客户端。RawBody 为归一后的请求体，
// 发往上游前再按账号的请求字段映射改名。
func ParseMuseVideoRequest(body []byte) (*MuseVideoRequest, error) {
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return nil, fmt.Errorf("request body must be a JSON object")
	}
	body, err := normalizeMuseVideoRequestBody(body)
	if err != nil {
		return nil, fmt.Errorf("request body must be a JSON object")
	}
	root := gjson.ParseBytes(body)
	model := root.Get("model")
	if model.Type != gjson.String || strings.TrimSpace(model.String()) == "" {
		return nil, fmt.Errorf("model is required")
	}
	req := &MuseVideoRequest{Model: strings.TrimSpace(model.String()), RawBody: body}
	if n := root.Get("n"); n.Exists() {
		if n.Type != gjson.Number || n.Float() != 1 {
			return nil, fmt.Errorf("n must be 1")
		}
	}
	if p := root.Get("prompt"); p.Exists() {
		if p.Type != gjson.String {
			return nil, fmt.Errorf("prompt must be a string")
		}
		req.Prompt = strings.TrimSpace(p.String())
	}
	duration, err := parseMuseVideoDuration(root.Get("duration"))
	if err != nil {
		return nil, err
	}
	req.DurationSeconds = duration
	// 标准 duration 为整数秒：别名 seconds 等可能是字符串，统一改写；0 表示用上游默认。
	if root.Get("duration").Exists() {
		if duration > 0 {
			body, err = sjson.SetBytes(body, "duration", duration)
		} else {
			body, err = sjson.DeleteBytes(body, "duration")
		}
		if err != nil {
			return nil, err
		}
		req.RawBody = body
	}
	if res := root.Get("resolution"); res.Exists() && res.Type != gjson.Null {
		if res.Type != gjson.String {
			return nil, fmt.Errorf("resolution must be a string")
		}
		tier, ok := LookupVideoBillingResolution(res.String())
		if !ok {
			return nil, fmt.Errorf("unsupported resolution %q", sanitizeUpstreamErrorMessage(res.String()))
		}
		req.Resolution = tier
	} else if size := root.Get("size"); size.Exists() && size.Type == gjson.String && strings.TrimSpace(size.String()) != "" {
		tier, ok := videoResolutionFromSize(size.String())
		if !ok {
			return nil, fmt.Errorf("size must look like 1280x720")
		}
		req.Resolution = tier
	}
	if req.ReferenceImages, err = parseMuseVideoMediaList(root.Get("reference_images"), "reference_images"); err != nil {
		return nil, err
	}
	if req.ReferenceVideos, err = parseMuseVideoMediaList(root.Get("reference_videos"), "reference_videos"); err != nil {
		return nil, err
	}
	if req.ReferenceAudios, err = parseMuseVideoMediaList(root.Get("reference_audios"), "reference_audios"); err != nil {
		return nil, err
	}
	if req.InputReference, err = parseMuseVideoMediaSingle(root.Get("input_reference"), "input_reference"); err != nil {
		return nil, err
	}
	if req.LastFrame, err = parseMuseVideoMediaSingle(root.Get("last_frame"), "last_frame"); err != nil {
		return nil, err
	}
	if req.Prompt == "" && !req.HasMedia() {
		return nil, fmt.Errorf("prompt is required")
	}
	return req, nil
}

// RequestInfo 把请求转换为媒体通用信息，供内容审核与在途额度预留使用。
func (r *MuseVideoRequest) RequestInfo() GrokMediaRequestInfo {
	info := GrokMediaRequestInfo{Model: r.Model, Prompt: r.Prompt, N: 1}
	info.InputImageURLs = append(info.InputImageURLs, r.ReferenceImages...)
	if r.InputReference != "" {
		info.InputImageURLs = append(info.InputImageURLs, r.InputReference)
	}
	if r.LastFrame != "" {
		info.InputImageURLs = append(info.InputImageURLs, r.LastFrame)
	}
	info.Resolution = r.Resolution
	if info.Resolution == "" {
		info.Resolution = VideoBillingResolution720P
	}
	info.DurationSeconds = r.DurationSeconds
	if info.DurationSeconds <= 0 {
		info.DurationSeconds = openAIVideosDefaultDefaultDuration
	}
	return info
}

func parseMuseVideoDuration(v gjson.Result) (int, error) {
	if !v.Exists() || v.Type == gjson.Null {
		return 0, nil
	}
	var f float64
	switch v.Type {
	case gjson.Number:
		f = v.Float()
	case gjson.String:
		s := strings.TrimSpace(v.String())
		if strings.EqualFold(s, "auto") {
			return 0, fmt.Errorf("duration \"auto\" is not supported; specify an integer number of seconds")
		}
		if s == "" {
			return 0, nil
		}
		parsed, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, fmt.Errorf("duration must be an integer number of seconds")
		}
		f = parsed
	default:
		return 0, fmt.Errorf("duration must be an integer number of seconds")
	}
	if f == 0 {
		return 0, nil
	}
	if f < 1 || f != math.Trunc(f) || f > openAIVideosAbsoluteMaxDurationSecs {
		return 0, fmt.Errorf("duration must be a positive integer number of seconds")
	}
	return int(f), nil
}

func videoResolutionFromSize(size string) (string, bool) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(size)), "x")
	if len(parts) != 2 {
		return "", false
	}
	w, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		return "", false
	}
	switch short := min(w, h); {
	case short >= 1080:
		return VideoBillingResolution1080P, true
	case short >= 720:
		return VideoBillingResolution720P, true
	default:
		return VideoBillingResolution480P, true
	}
}

func extractMuseVideoMediaRef(v gjson.Result) string {
	switch {
	case v.Type == gjson.String:
		return strings.TrimSpace(v.String())
	case v.IsObject():
		for _, path := range []string{"url", "image_url.url", "image_url", "video_url.url", "video_url", "audio_url.url", "audio_url", "file_url"} {
			if s := v.Get(path); s.Type == gjson.String && strings.TrimSpace(s.String()) != "" {
				return strings.TrimSpace(s.String())
			}
		}
	}
	return ""
}

func parseMuseVideoMediaSingle(v gjson.Result, field string) (string, error) {
	if !v.Exists() || v.Type == gjson.Null {
		return "", nil
	}
	if v.IsArray() {
		items := v.Array()
		if len(items) == 0 {
			return "", nil
		}
		if len(items) > 1 {
			return "", fmt.Errorf("%s accepts a single media reference", field)
		}
		v = items[0]
	}
	ref := extractMuseVideoMediaRef(v)
	if ref == "" {
		return "", fmt.Errorf("%s must be a URL string or an object with url", field)
	}
	return ref, nil
}

func parseMuseVideoMediaList(v gjson.Result, field string) ([]string, error) {
	if !v.Exists() || v.Type == gjson.Null {
		return nil, nil
	}
	items := []gjson.Result{v}
	if v.IsArray() {
		items = v.Array()
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		ref := extractMuseVideoMediaRef(item)
		if ref == "" {
			return nil, fmt.Errorf("%s items must be URL strings or objects with url", field)
		}
		out = append(out, ref)
	}
	return out, nil
}

// MuseVideoBillingSeconds 计算计费秒数：优先实际成片秒数（向上取整），并以请求时长
// 与模型上限封顶；拿不到实际秒数时按请求时长。
func MuseVideoBillingSeconds(actualSeconds float64, requestedSeconds, maxSeconds int) int {
	seconds := requestedSeconds
	if actualSeconds > 0 && !math.IsInf(actualSeconds, 0) && !math.IsNaN(actualSeconds) {
		seconds = int(math.Ceil(actualSeconds - 1e-9))
		if requestedSeconds > 0 && seconds > requestedSeconds {
			seconds = requestedSeconds
		}
	}
	return NormalizeVideoBillingDurationSecondsWithMax(seconds, maxSeconds)
}

// HasVideoPricing 报告分组是否为该视频模型配置了可用价格。未配置时拒绝创建，
// 避免按 0 元或其他模型的默认价计费。
func (s *OpenAIGatewayService) HasVideoPricing(ctx context.Context, apiKey *APIKey, model, resolution string) bool {
	if apiKey == nil || apiKey.Group == nil {
		return false
	}
	if resolved := s.resolveOpenAIChannelPricing(ctx, model, apiKey); resolved != nil {
		switch resolved.Mode {
		case BillingModeVideo, BillingModePerRequest, BillingModeImage:
			return true
		}
	}
	if apiKeyHasConfiguredVideoPrice(apiKey, model, resolution) {
		return true
	}
	refreshed := s.apiKeyWithFreshGroupMediaPricing(ctx, apiKey)
	return refreshed != apiKey && apiKeyHasConfiguredVideoPrice(refreshed, model, resolution)
}

// ForwardMuseVideo 编排 Muse 视频接入的创建 / 查询 / 下载。
func (s *OpenAIGatewayService) ForwardMuseVideo(ctx context.Context, c *gin.Context, account *Account, endpoint GrokMediaEndpoint, owner VideoTaskOwner, taskID string, body []byte) (*OpenAIForwardResult, error) {
	if !endpoint.IsMuseVideo() || !account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityMuseVideo) {
		return nil, fmt.Errorf("video generation requires an OpenAI API key account with a custom base URL and the muse_video capability")
	}
	if !IsMuseVideoTaskID(taskID) {
		return nil, &GrokMediaInputValidationError{Reason: "invalid video task ID"}
	}
	base, err := s.validateUpstreamBaseURL(account.GetCredential("base_url"))
	if err != nil {
		return nil, err
	}
	adapter := newOpenAIVideosAdapter(account, base)
	switch endpoint {
	case MuseVideoEndpointCreate:
		return s.createMuseVideo(ctx, c, account, adapter, owner, taskID, body)
	case MuseVideoEndpointStatus:
		return s.lookupMuseVideo(ctx, c, account, adapter, owner, taskID, false)
	default:
		return s.lookupMuseVideo(ctx, c, account, adapter, owner, taskID, true)
	}
}

func (s *OpenAIGatewayService) museVideoDo(c *gin.Context, account *Account, req *http.Request) (*http.Response, error) {
	proxy := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxy = account.Proxy.URL()
	}
	started := time.Now()
	resp, err := s.httpUpstream.Do(req, proxy, account.ID, account.Concurrency)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(started).Milliseconds())
	recordPayloadCaptureUpstreamHeaders(c, account.ID, resp)
	return resp, err
}

func (s *OpenAIGatewayService) createMuseVideo(ctx context.Context, c *gin.Context, account *Account, adapter VideoProviderAdapter, owner VideoTaskOwner, taskID string, body []byte) (*OpenAIForwardResult, error) {
	started := time.Now()
	req, err := ParseMuseVideoRequest(body)
	if err != nil {
		return nil, &GrokMediaInputValidationError{Reason: err.Error()}
	}
	maxSeconds, defaultSeconds := adapter.DurationLimits()
	if req.DurationSeconds <= 0 {
		req.DurationSeconds = defaultSeconds
	}
	if req.DurationSeconds > maxSeconds {
		return nil, &GrokMediaInputValidationError{Reason: fmt.Sprintf("duration must be between 1 and %d seconds", maxSeconds)}
	}
	req.UpstreamModel = account.GetMappedModel(req.Model)
	clientKey := ""
	if c != nil {
		clientKey = c.GetHeader("Idempotency-Key")
	}
	req.IdempotencyKey = museVideoUpstreamIdempotencyKey(owner, clientKey, taskID)

	// 客户端中途断开时仍等上游返回并落库任务映射：客户端带同一 Idempotency-Key
	// 重试即可取回这个任务，而不是在上游再建一个。
	upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
	defer releaseUpstreamCtx()
	httpReq, err := adapter.BuildCreate(upstreamCtx, account, req)
	if err != nil {
		return nil, err
	}
	resp, err := s.museVideoDo(c, account, httpReq)
	if err != nil {
		if isMuseVideoPreSendTransportError(err) {
			// 连接未建立，上游不可能已受理：可以换号。
			return nil, s.handleOpenAIUpstreamTransportErrorWithURL(ctx, c, account, err, false, "", false)
		}
		// 请求可能已被上游受理：不换号，避免在另一上游重复建任务、重复计费。
		return nil, s.museVideoOutcomeUnknown(c, account, taskID, "transport_error", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, s.museVideoOutcomeUnknown(c, account, taskID, "read_error", err)
	}
	if resp.StatusCode >= 300 {
		return s.handleMuseVideoUpstreamError(ctx, c, account, adapter, MuseVideoEndpointCreate, resp, respBody, req.Model)
	}
	upstreamTaskID, err := adapter.ParseCreate(resp, respBody)
	if err != nil {
		return nil, s.museVideoOutcomeUnknown(c, account, taskID, "invalid_create_response", err)
	}

	publicModel := firstNonEmpty(owner.OriginalModel, req.Model)
	pending := GrokVideoPendingBilling{
		Provider:                museVideoProvider,
		Model:                   req.Model,
		BillingModel:            req.Model,
		UpstreamModel:           req.UpstreamModel,
		OriginalModel:           publicModel,
		VideoResolution:         museVideoBillingResolution(req),
		VideoDurationSeconds:    req.DurationSeconds,
		VideoDurationMaxSeconds: maxSeconds,
		UpstreamTaskID:          upstreamTaskID,
		AccountID:               account.ID,
		CreatedAt:               started.UTC().Format(time.RFC3339Nano),
	}
	if err := s.storeMuseVideoTask(upstreamCtx, owner, taskID, account.ID, pending); err != nil {
		// 上游已建任务但网关无法跟踪：如实报错，记录上游任务 ID 供人工核查。
		logger.L().Error("muse_video.task_tracking_failed",
			zap.Int64("account_id", account.ID),
			zap.String("task_id", taskID),
			zap.String("upstream_task_id", upstreamTaskID),
			zap.Error(err))
		MarkResponseCommitted(c)
		writeGrokMediaErrorResponse(c, http.StatusBadGateway, "upstream_error",
			"Video task was submitted but could not be tracked; contact support with this request ID before retrying", "video_task_tracking_failed")
		return nil, fmt.Errorf("muse video task tracking failed: %w", err)
	}

	status := &MuseVideoStatus{Status: MuseVideoStatusQueued, Progress: -1}
	if parsed, perr := adapter.ParseStatus(resp, respBody); perr == nil && parsed.Status != MuseVideoStatusCompleted {
		// 创建响应里的完成态不可信（尚无成片秒数），只采纳排队 / 进行中 / 失败。
		status = parsed
	}
	writeMuseVideoObject(c, taskID, &pending, status)
	return &OpenAIForwardResult{
		Model:           req.Model,
		BillingModel:    req.Model,
		UpstreamModel:   req.UpstreamModel,
		ResponseID:      taskID,
		Duration:        time.Since(started),
		ResponseHeaders: resp.Header.Clone(),
	}, nil
}

// museVideoBillingResolution 返回计费分辨率档位：客户端指定了分辨率按所指定档位，
// 未指定按 720p。
func museVideoBillingResolution(req *MuseVideoRequest) string {
	if tier, ok := LookupVideoBillingResolution(req.Resolution); ok {
		return tier
	}
	return VideoBillingResolution720P
}

// isMuseVideoPreSendTransportError 只认明确发生在连接建立前的错误（拒绝连接、
// 网络不可达、域名不存在）。连接重置、超时等可能发生在上游受理之后，不算。
func isMuseVideoPreSendTransportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) {
		return true
	}
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

func (s *OpenAIGatewayService) storeMuseVideoTask(ctx context.Context, owner VideoTaskOwner, taskID string, accountID int64, pending GrokVideoPendingBilling) error {
	var storeErr error
	for attempt := 0; attempt < 2; attempt++ {
		if storeErr = s.StoreGrokVideoPendingBilling(ctx, taskID, owner.UserID, owner.APIKeyID, pending); storeErr == nil {
			break
		}
	}
	if storeErr != nil {
		return storeErr
	}
	var bindErr error
	for attempt := 0; attempt < 2; attempt++ {
		if bindErr = s.BindGrokMediaVideoRequestAccount(ctx, owner.GroupID, taskID, owner.UserID, owner.APIKeyID, accountID); bindErr == nil {
			break
		}
	}
	return bindErr
}

func (s *OpenAIGatewayService) museVideoOutcomeUnknown(c *gin.Context, account *Account, taskID, reason string, cause error) error {
	logger.L().Error("muse_video.create_outcome_unknown",
		zap.Int64("account_id", account.ID),
		zap.String("task_id", taskID),
		zap.String("reason", reason),
		zap.Error(cause))
	setOpsUpstreamError(c, 0, "video create outcome unknown: "+reason, "")
	MarkResponseCommitted(c)
	writeGrokMediaErrorResponse(c, http.StatusBadGateway, "upstream_error",
		"Upstream did not confirm whether the video task was created; check before resubmitting to avoid duplicate charges", "video_task_outcome_unknown")
	return fmt.Errorf("muse video create outcome unknown (%s): %w", reason, cause)
}

// loadMuseVideoTask 读取任务映射，并确认它属于当前绑定账号。
func (s *OpenAIGatewayService) loadMuseVideoTask(ctx context.Context, account *Account, owner VideoTaskOwner, taskID string) *GrokVideoPendingBilling {
	pending, err := s.LoadGrokVideoPendingBilling(ctx, taskID, owner.UserID, owner.APIKeyID)
	if err != nil || pending == nil || pending.Provider != museVideoProvider || strings.TrimSpace(pending.UpstreamTaskID) == "" {
		return nil
	}
	if pending.AccountID > 0 && account != nil && pending.AccountID != account.ID {
		return nil
	}
	return pending
}

func (s *OpenAIGatewayService) lookupMuseVideo(ctx context.Context, c *gin.Context, account *Account, adapter VideoProviderAdapter, owner VideoTaskOwner, taskID string, content bool) (*OpenAIForwardResult, error) {
	started := time.Now()
	pending := s.loadMuseVideoTask(ctx, account, owner, taskID)
	if pending == nil {
		MarkResponseCommitted(c)
		writeGrokMediaErrorResponse(c, http.StatusNotFound, "not_found_error", "Video request not found", "")
		return &OpenAIForwardResult{}, nil
	}
	endpoint := MuseVideoEndpointStatus
	if content {
		endpoint = MuseVideoEndpointContent
	}

	status, statusResp, err := s.fetchMuseVideoStatus(ctx, c, account, adapter, pending)
	if err != nil {
		return nil, err
	}
	if statusResp != nil {
		// 上游状态查询返回了错误响应：查询与下载都直接回写错误。下载必须先确认完成态，
		// 否则成片会在没有抢占计费权的情况下流给客户端（漏扣）。
		return s.handleMuseVideoUpstreamError(ctx, c, account, adapter, endpoint, statusResp.resp, statusResp.body, pending.Model)
	}
	result := museVideoResultFromStatus(pending, status, taskID, started)
	if status != nil && status.FailureClass == MuseVideoFailureOutcomeUnknown {
		// 上游无法确认是否已生成：不扣费，记录 error 并标记 ops，人工核查。
		logger.L().Error("muse_video.task_outcome_unknown",
			zap.Int64("account_id", account.ID),
			zap.String("task_id", taskID),
			zap.String("upstream_task_id", pending.UpstreamTaskID))
		setOpsUpstreamError(c, 0, "video task outcome unknown; manual review required", "")
	}
	if !content {
		writeMuseVideoObject(c, taskID, pending, status)
		return result, nil
	}
	if status == nil || status.Status != MuseVideoStatusCompleted {
		// 只有确认完成（随即计费）才放行下载。
		MarkResponseCommitted(c)
		writeGrokMediaErrorResponse(c, http.StatusConflict, "invalid_request_error", "Video is not ready; poll the task until status is completed", "video_not_ready")
		return &OpenAIForwardResult{}, nil
	}

	contentReq, err := adapter.BuildContent(WithHTTPUpstreamRedirectsDisabled(ctx), account, pending.UpstreamTaskID)
	if err != nil {
		return nil, err
	}
	if rangeHeader := strings.TrimSpace(c.GetHeader("Range")); rangeHeader != "" {
		contentReq.Header.Set("Range", rangeHeader)
	}
	contentResp, err := s.museVideoDo(c, account, contentReq)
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
		errBody := s.readUpstreamErrorBody(contentResp)
		return s.handleMuseVideoUpstreamError(ctx, c, account, adapter, endpoint, contentResp, errBody, pending.Model)
	}
	if err := writeGrokMediaContentResponse(c, contentResp); err != nil {
		return nil, err
	}
	return result, nil
}

type museVideoErrorResponse struct {
	resp *http.Response
	body []byte
}

// fetchMuseVideoStatus 查询上游状态。返回 (status, nil, nil) 表示成功；
// (nil, errResp, nil) 表示上游返回错误响应；(nil, nil, err) 表示传输失败。
func (s *OpenAIGatewayService) fetchMuseVideoStatus(ctx context.Context, c *gin.Context, account *Account, adapter VideoProviderAdapter, pending *GrokVideoPendingBilling) (*MuseVideoStatus, *museVideoErrorResponse, error) {
	statusReq, err := adapter.BuildStatus(ctx, account, pending.UpstreamTaskID)
	if err != nil {
		return nil, nil, err
	}
	resp, err := s.museVideoDo(c, account, statusReq)
	if err != nil {
		return nil, nil, s.handleOpenAIUpstreamTransportErrorWithURL(ctx, c, account, err, false, "", false)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, &museVideoErrorResponse{resp: resp, body: body}, nil
	}
	status, err := adapter.ParseStatus(resp, body)
	if err != nil {
		return nil, nil, err
	}
	return status, nil, nil
}

func (s *OpenAIGatewayService) followMuseVideoContentRedirect(ctx context.Context, c *gin.Context, account *Account, resp *http.Response) (*http.Response, error) {
	location := strings.TrimSpace(resp.Header.Get("Location"))
	_ = resp.Body.Close()
	if !strings.HasPrefix(strings.ToLower(location), "https://") {
		return nil, fmt.Errorf("video content redirect target is not an https URL")
	}
	target, err := s.validateOutboundURL(location)
	if err != nil {
		return nil, fmt.Errorf("video content redirect target rejected: %w", err)
	}
	// 签名下载地址不带账号凭据，且不再跟随第二次跳转。
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "*/*")
	if rangeHeader := strings.TrimSpace(c.GetHeader("Range")); rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	next, err := s.museVideoDo(c, account, req)
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportErrorWithURL(ctx, c, account, err, false, "", false)
	}
	if next.StatusCode >= 300 && next.StatusCode < 400 {
		_ = next.Body.Close()
		return nil, fmt.Errorf("video content redirected more than once")
	}
	return next, nil
}

// museVideoResultFromStatus 构造查询结果；完成态附带计费单位（VideoCount=1）。
func museVideoResultFromStatus(pending *GrokVideoPendingBilling, status *MuseVideoStatus, taskID string, started time.Time) *OpenAIForwardResult {
	result := &OpenAIForwardResult{
		Model:         pending.Model,
		BillingModel:  firstNonEmpty(pending.BillingModel, pending.Model),
		UpstreamModel: pending.UpstreamModel,
		ResponseID:    taskID,
		Duration:      time.Since(started),
	}
	if status == nil || status.Status != MuseVideoStatusCompleted {
		return result
	}
	result.VideoCount = 1
	result.VideoResolution = NormalizeVideoBillingResolutionOrDefault(firstNonEmpty(pending.VideoResolution, VideoBillingResolution720P))
	result.VideoDurationMaxSeconds = pending.VideoDurationMaxSeconds
	result.VideoDurationSeconds = MuseVideoBillingSeconds(status.ActualSeconds, pending.VideoDurationSeconds, pending.VideoDurationMaxSeconds)
	if e2e := GrokVideoE2EDuration(pending.CreatedAt, time.Now()); e2e > 0 {
		result.Duration = e2e
	}
	return result
}

// handleMuseVideoUpstreamError 处置上游错误响应。只有创建请求在上游明确未受理时才
// 返回 *UpstreamFailoverError 让调用方换号；结果不确定时绝不换号。
func (s *OpenAIGatewayService) handleMuseVideoUpstreamError(ctx context.Context, c *gin.Context, account *Account, adapter VideoProviderAdapter, endpoint GrokMediaEndpoint, resp *http.Response, body []byte, model string) (*OpenAIForwardResult, error) {
	statusCode := resp.StatusCode
	upstreamCode, rawMsg := adapter.UpstreamError(body)
	upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(rawMsg))
	if upstreamMsg == "" {
		upstreamMsg = fmt.Sprintf("video upstream returned status %d", statusCode)
	}
	upstreamDetail := ""
	if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
		maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		upstreamDetail = truncateString(string(body), maxBytes)
	}
	setOpsUpstreamError(c, statusCode, upstreamMsg, upstreamDetail)
	class := adapter.ClassifyError(statusCode, body)
	if class == VideoErrorRetryableOnOtherAccount && s.rateLimitService != nil {
		s.rateLimitService.HandleUpstreamError(ctx, account, statusCode, resp.Header, body, model)
	}
	kind := "http_error"
	if endpoint == MuseVideoEndpointCreate && class == VideoErrorRetryableOnOtherAccount {
		kind = "failover"
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: statusCode,
		UpstreamRequestID:  firstNonEmpty(resp.Header.Get("x-request-id"), resp.Header.Get("request-id")),
		Kind:               kind,
		Message:            upstreamMsg,
		Detail:             upstreamDetail,
	})
	if endpoint == MuseVideoEndpointCreate {
		switch class {
		case VideoErrorRetryableOnOtherAccount:
			return nil, &UpstreamFailoverError{StatusCode: statusCode, ResponseBody: body, ResponseHeaders: resp.Header.Clone()}
		case VideoErrorOutcomeUnknown:
			return nil, s.museVideoOutcomeUnknown(c, account, "", fmt.Sprintf("upstream_status_%d", statusCode), errors.New(upstreamMsg))
		}
	}
	MarkResponseCommitted(c)
	if class == VideoErrorClientError {
		writeGrokMediaErrorResponse(c, statusCode, grokMediaErrorType(statusCode), upstreamMsg, upstreamCode)
		// 客户端错误不是账号故障：返回空结果，不计入账号健康失败。
		return &OpenAIForwardResult{}, nil
	}
	switch statusCode {
	case http.StatusTooManyRequests:
		writeGrokMediaErrorResponse(c, http.StatusTooManyRequests, "rate_limit_error", "Upstream rate limit exceeded, please retry later", "")
	default:
		writeGrokMediaErrorResponse(c, http.StatusBadGateway, "upstream_error", "Upstream request failed", "")
	}
	return nil, fmt.Errorf("muse video upstream status %d", statusCode)
}

// writeMuseVideoObject 输出统一的 OpenAI Videos 风格任务对象。只输出本网关构造的
// 字段，不透传上游原始响应，避免泄露上游地址或私有字段。
func writeMuseVideoObject(c *gin.Context, taskID string, pending *GrokVideoPendingBilling, status *MuseVideoStatus) {
	if c == nil {
		return
	}
	if status == nil {
		status = &MuseVideoStatus{Status: MuseVideoStatusInProgress, Progress: -1}
	}
	obj := gin.H{
		"id":      taskID,
		"object":  "video",
		"model":   firstNonEmpty(pending.OriginalModel, pending.Model),
		"status":  status.Status,
		"seconds": strconv.Itoa(pending.VideoDurationSeconds),
	}
	if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(pending.CreatedAt)); err == nil {
		obj["created_at"] = t.Unix()
	}
	switch {
	case status.Status == MuseVideoStatusCompleted:
		obj["progress"] = 100
	case status.Progress >= 0:
		obj["progress"] = status.Progress
	}
	if status.Status == MuseVideoStatusCompleted {
		contentURL := grokMediaContentProxyURL(c, taskID)
		duration := MuseVideoBillingSeconds(status.ActualSeconds, pending.VideoDurationSeconds, pending.VideoDurationMaxSeconds)
		obj["url"] = contentURL
		obj["video"] = gin.H{"url": contentURL, "duration": duration}
	}
	if status.Status == MuseVideoStatusFailed {
		code := status.FailureCode
		message := status.FailureMessage
		switch status.FailureClass {
		case MuseVideoFailureNotGenerated:
			code = firstNonEmpty(code, "video_not_generated")
		case MuseVideoFailureOutcomeUnknown:
			code = "task_outcome_unknown"
			message = "Video task outcome is unknown and is under review; do not resubmit automatically"
		default:
			code = firstNonEmpty(code, "video_generation_failed")
		}
		obj["error"] = gin.H{"code": code, "message": firstNonEmpty(message, "Video generation failed")}
	}
	MarkResponseCommitted(c)
	c.JSON(http.StatusOK, obj)
}
