package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/tidwall/gjson"
)

// 视频任务状态观测值：后台结算 worker 与客户端查询路径共用的归一化结果。
const (
	VideoObsStateRunning   = "running"
	VideoObsStateSucceeded = "succeeded"
	VideoObsStateFailed    = "failed"
	VideoObsStateCancelled = "cancelled"
	VideoObsStateExpired   = "expired"
	VideoObsStateUnknown   = "unknown"
	VideoObsStateNotFound  = "not_found"
)

// VideoTaskQueryResult 是对上游一次状态查询的归一化结果（不依赖 gin.Context）。
type VideoTaskQueryResult struct {
	State            string
	UpstreamStatus   string
	Resolution       string
	DurationSeconds  int
	CompletionTokens int
	Error            string
	// Retryable 表示本次查询本身失败（网络 / 上游 5xx 等），任务状态未知但可重试。
	Retryable bool
}

// QueryVideoTaskStatus 用绑定账号查询任务上游状态。c 可为 nil（后台 worker）。
func (s *OpenAIGatewayService) QueryVideoTaskStatus(ctx context.Context, account *Account, task *VideoTask) (*VideoTaskQueryResult, error) {
	if s == nil || account == nil || task == nil {
		return nil, fmt.Errorf("video task query: missing account or task")
	}
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	switch task.Provider {
	case VideoTaskProviderGrok:
		return s.queryGrokVideoTaskStatus(queryCtx, account, task)
	case VideoTaskProviderMuseVideo:
		return s.queryMuseVideoTaskStatus(queryCtx, account, task)
	case VideoTaskProviderSeedance:
		return s.querySeedanceVideoTaskStatus(queryCtx, account, task)
	default:
		return nil, fmt.Errorf("video task query: unsupported provider %q", task.Provider)
	}
}

func (s *OpenAIGatewayService) videoTaskDo(ctx context.Context, c *gin.Context, account *Account, req *http.Request) (*http.Response, error) {
	proxy := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxy = account.Proxy.URL()
	}
	return s.httpUpstream.Do(req, proxy, account.ID, account.Concurrency)
}

func (s *OpenAIGatewayService) queryGrokVideoTaskStatus(ctx context.Context, account *Account, task *VideoTask) (*VideoTaskQueryResult, error) {
	if account.Platform != PlatformGrok {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: "account platform mismatch"}, nil
	}
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: "credential unavailable: " + sanitizeUpstreamErrorMessage(err.Error())}, nil
	}
	target, err := buildGrokMediaURL(account, s.cfg, GrokMediaEndpointVideoStatus, task.UpstreamTaskID)
	if err != nil {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: sanitizeUpstreamErrorMessage(err.Error())}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if account.IsGrokOAuth() && isGrokCLIProxyTarget(target) {
		applyGrokCLIHeaders(req.Header)
	}
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	resp, err := s.videoTaskDo(ctx, nil, account, req)
	if err != nil {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: "upstream transport: " + sanitizeUpstreamErrorMessage(err.Error())}, nil
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, nil, nil)
	if err != nil {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: "read upstream response"}, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return &VideoTaskQueryResult{State: VideoObsStateNotFound, UpstreamStatus: "not_found"}, nil
	}
	if resp.StatusCode >= 300 {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, UpstreamStatus: fmt.Sprintf("http_%d", resp.StatusCode), Error: fmt.Sprintf("upstream status %d", resp.StatusCode)}, nil
	}
	status := strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, "status").String()))
	res := &VideoTaskQueryResult{UpstreamStatus: status}
	switch status {
	case "done":
		if !IsGrokVideoStatusBillable(body) {
			// done 但没有 video.url：可能尚未就绪，按运行中重试。
			res.State = VideoObsStateRunning
			return res, nil
		}
		res.State = VideoObsStateSucceeded
		res.Resolution = task.RequestedResolution
		if v := gjson.GetBytes(body, "video.duration"); v.Exists() && v.Type == gjson.Number {
			res.DurationSeconds = int(v.Int())
			if res.DurationSeconds == 0 && v.Float() > 0 {
				res.DurationSeconds = int(v.Float())
			}
		}
		if res.DurationSeconds <= 0 {
			res.DurationSeconds = task.RequestedDurationSeconds
		}
	case "failed":
		res.State = VideoObsStateFailed
	case "expired":
		res.State = VideoObsStateExpired
	case "pending":
		res.State = VideoObsStateRunning
	default:
		res.State = VideoObsStateUnknown
	}
	return res, nil
}

func (s *OpenAIGatewayService) queryMuseVideoTaskStatus(ctx context.Context, account *Account, task *VideoTask) (*VideoTaskQueryResult, error) {
	base, err := s.validateUpstreamBaseURL(account.GetCredential("base_url"))
	if err != nil {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: "invalid account base_url"}, nil
	}
	adapter := newOpenAIVideosAdapter(account, base)
	req, err := adapter.BuildStatus(ctx, account, task.UpstreamTaskID)
	if err != nil {
		return nil, err
	}
	resp, err := s.videoTaskDo(ctx, nil, account, req)
	if err != nil {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: "upstream transport: " + sanitizeUpstreamErrorMessage(err.Error())}, nil
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, nil, nil)
	if err != nil {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: "read upstream response"}, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return &VideoTaskQueryResult{State: VideoObsStateNotFound, UpstreamStatus: "not_found"}, nil
	}
	if resp.StatusCode >= 300 {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, UpstreamStatus: fmt.Sprintf("http_%d", resp.StatusCode), Error: fmt.Sprintf("upstream status %d", resp.StatusCode)}, nil
	}
	st, err := adapter.ParseStatus(resp, body)
	if err != nil {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: sanitizeUpstreamErrorMessage(err.Error())}, nil
	}
	res := &VideoTaskQueryResult{UpstreamStatus: st.Status}
	switch st.Status {
	case MuseVideoStatusCompleted:
		res.State = VideoObsStateSucceeded
		res.Resolution = task.RequestedResolution
		res.DurationSeconds = MuseVideoBillingSeconds(st.ActualSeconds, task.RequestedDurationSeconds, task.DurationMaxSeconds)
		if res.DurationSeconds <= 0 {
			res.DurationSeconds = task.RequestedDurationSeconds
		}
	case MuseVideoStatusFailed:
		switch st.FailureClass {
		case MuseVideoFailureOutcomeUnknown:
			// 上游无法确认是否已生成：按未知继续重查，到跟踪时限按未生成释放。
			res.State = VideoObsStateUnknown
			res.Error = firstNonEmpty(st.FailureMessage, "task outcome unknown")
		default:
			res.State = VideoObsStateFailed
			res.Error = firstNonEmpty(st.FailureMessage, st.FailureCode)
		}
	default:
		res.State = VideoObsStateRunning
	}
	return res, nil
}

func (s *OpenAIGatewayService) querySeedanceVideoTaskStatus(ctx context.Context, account *Account, task *VideoTask) (*VideoTaskQueryResult, error) {
	base, err := s.validateUpstreamBaseURL(account.GetCredential("base_url"))
	if err != nil {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: "invalid account base_url"}, nil
	}
	target, err := buildSeedanceURL(base, SeedanceEndpointStatus, task.UpstreamTaskID)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(account.GetCredential("api_key"))
	if token == "" {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: "seedance account missing api_key"}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	resp, err := s.videoTaskDo(ctx, nil, account, req)
	if err != nil {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: "upstream transport: " + sanitizeUpstreamErrorMessage(err.Error())}, nil
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, nil, nil)
	if err != nil {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, Error: "read upstream response"}, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return &VideoTaskQueryResult{State: VideoObsStateNotFound, UpstreamStatus: "not_found"}, nil
	}
	if resp.StatusCode >= 300 {
		return &VideoTaskQueryResult{State: VideoObsStateUnknown, Retryable: true, UpstreamStatus: fmt.Sprintf("http_%d", resp.StatusCode), Error: fmt.Sprintf("upstream status %d", resp.StatusCode)}, nil
	}
	status := strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, "status").String()))
	res := &VideoTaskQueryResult{UpstreamStatus: status}
	switch status {
	case "succeeded":
		res.State = VideoObsStateSucceeded
		res.Resolution = task.RequestedResolution
		if reported, ok := LookupVideoBillingResolution(gjson.GetBytes(body, "resolution").String()); ok {
			res.Resolution = reported
		}
		if v := gjson.GetBytes(body, "duration"); v.Type == gjson.Number && v.Int() > 0 {
			res.DurationSeconds = int(v.Int())
		}
		if res.DurationSeconds <= 0 {
			res.DurationSeconds = task.RequestedDurationSeconds
		}
		res.CompletionTokens = max(0, int(gjson.GetBytes(body, "usage.completion_tokens").Int()))
	case "failed":
		res.State = VideoObsStateFailed
		res.Error = sanitizeUpstreamErrorMessage(gjson.GetBytes(body, "error.message").String())
	case "cancelled", "canceled":
		res.State = VideoObsStateCancelled
	case "expired":
		res.State = VideoObsStateExpired
	case "queued", "running", "pending":
		res.State = VideoObsStateRunning
	default:
		res.State = VideoObsStateUnknown
	}
	return res, nil
}

// videoTaskObservationFromQuery 把上游观测结果映射为任务行推进参数。
// 返回 nil 表示无需更新（等待下次重试）。
func (s *OpenAIGatewayService) videoTaskObservationFromQuery(task *VideoTask, q *VideoTaskQueryResult, attempts int, nextAttempt time.Time, maxTracking time.Duration, now time.Time) *VideoTaskObservation {
	obs := &VideoTaskObservation{
		Status:         task.Status,
		UpstreamStatus: q.UpstreamStatus,
		Attempts:       attempts,
		NextAttemptAt:  nextAttempt,
		LastError:      truncateVideoTaskError(q.Error),
	}
	if q.State == VideoObsStateSucceeded {
		units := map[string]any{
			"resolution":        q.Resolution,
			"duration_seconds":  q.DurationSeconds,
			"completion_tokens": q.CompletionTokens,
		}
		if task.BillingMode == VideoTaskBillingModeToken {
			if q.CompletionTokens <= 0 {
				// 成功但缺计费单位：继续重查，到跟踪时限释放。
				if videoTaskExceededTracking(task, maxTracking, now) {
					obs.Status = VideoTaskStatusFailed
					obs.ReleaseReason = VideoTaskReleaseUsageMissing
					return obs
				}
				obs.LastError = "succeeded without usage tokens"
				return obs
			}
			obs.Status = VideoTaskStatusSettling
			obs.ObservedUnits = units
			return obs
		}
		if q.DurationSeconds <= 0 || strings.TrimSpace(q.Resolution) == "" {
			if videoTaskExceededTracking(task, maxTracking, now) {
				obs.Status = VideoTaskStatusFailed
				obs.ReleaseReason = VideoTaskReleaseUsageMissing
				return obs
			}
			obs.LastError = "succeeded without billable units"
			return obs
		}
		obs.Status = VideoTaskStatusSettling
		obs.ObservedUnits = units
		return obs
	}
	if q.State == VideoObsStateFailed || q.State == VideoObsStateCancelled || q.State == VideoObsStateExpired {
		switch q.State {
		case VideoObsStateCancelled:
			obs.Status = VideoTaskStatusCancelled
			obs.ReleaseReason = "cancelled"
		case VideoObsStateExpired:
			obs.Status = VideoTaskStatusExpired
			obs.ReleaseReason = "expired"
		default:
			obs.Status = VideoTaskStatusFailed
			obs.ReleaseReason = "upstream_failed"
		}
		return obs
	}
	// 运行中 / 未知 / 不存在 / 查询失败：到跟踪时限统一按未生成释放。
	if videoTaskExceededTracking(task, maxTracking, now) {
		reason := VideoTaskReleaseTrackingTimeout
		switch q.State {
		case VideoObsStateNotFound:
			reason = VideoTaskReleaseUpstreamNotFound
		case VideoObsStateUnknown:
			if strings.Contains(strings.ToLower(q.Error), "credential") || strings.Contains(strings.ToLower(q.Error), "base_url") || strings.Contains(strings.ToLower(q.Error), "api_key") || strings.Contains(strings.ToLower(q.Error), "platform") {
				reason = VideoTaskReleaseAccountUnavailable
			}
			if strings.Contains(strings.ToLower(q.Error), "outcome unknown") {
				reason = VideoTaskReleaseOutcomeUnknown
			}
		}
		obs.Status = VideoTaskStatusFailed
		obs.ReleaseReason = reason
		return obs
	}
	if q.State == VideoObsStateNotFound {
		obs.LastError = "upstream task not found; will retry until tracking timeout"
	}
	return obs
}

func videoTaskExceededTracking(task *VideoTask, maxTracking time.Duration, now time.Time) bool {
	if task == nil {
		return true
	}
	if maxTracking <= 0 {
		maxTracking = DefaultVideoTaskMaxTracking
	}
	if now.IsZero() {
		now = time.Now()
	}
	return now.Sub(task.CreatedAt) >= maxTracking
}

func truncateVideoTaskError(msg string) string {
	msg = strings.TrimSpace(msg)
	if len(msg) > 512 {
		return msg[:512]
	}
	return msg
}
