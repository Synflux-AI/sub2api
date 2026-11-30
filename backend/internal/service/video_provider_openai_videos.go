package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// 账号 extra 中可选的时长配置。只影响本地时长校验与计费，不改变发往上游的请求；
// 未配置时按 Muse 视频的 1～60 秒、默认 6 秒。
const (
	VideoMaxDurationExtraKey            = "video_max_duration_seconds"
	VideoDefaultDurationExtraKey        = "video_default_duration_seconds"
	openAIVideosDefaultMaxDuration      = 60
	openAIVideosDefaultDefaultDuration  = 6
	openAIVideosAbsoluteMaxDurationSecs = 600
)

// openAIVideosAdapter 覆盖 POST /v1/videos、GET /v1/videos/{id}、
// GET /v1/videos/{id}/content 这一族上游。请求体原样转发（只改写 model），
// 素材格式与字段名由客户端决定，上游不接受时其错误原样透传给客户端。
type openAIVideosAdapter struct {
	baseURL         string
	maxDuration     int
	defaultDuration int
}

var _ VideoProviderAdapter = (*openAIVideosAdapter)(nil)

func newOpenAIVideosAdapter(account *Account, validatedBaseURL string) *openAIVideosAdapter {
	a := &openAIVideosAdapter{
		baseURL:         strings.TrimRight(validatedBaseURL, "/"),
		maxDuration:     openAIVideosDefaultMaxDuration,
		defaultDuration: openAIVideosDefaultDefaultDuration,
	}
	if account != nil && account.Extra != nil {
		if v := parseExtraInt(account.Extra[VideoMaxDurationExtraKey]); v > 0 {
			a.maxDuration = min(v, openAIVideosAbsoluteMaxDurationSecs)
		}
		if v := parseExtraInt(account.Extra[VideoDefaultDurationExtraKey]); v > 0 {
			a.defaultDuration = v
		}
	}
	a.defaultDuration = min(a.defaultDuration, a.maxDuration)
	return a
}

func (a *openAIVideosAdapter) DurationLimits() (int, int) {
	return a.maxDuration, a.defaultDuration
}

func (a *openAIVideosAdapter) videosURL(taskID string, content bool) (string, error) {
	base := a.baseURL
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	base += "/videos"
	if taskID == "" {
		return base, nil
	}
	if err := validateUpstreamPathSegment("video task ID", taskID); err != nil {
		return "", err
	}
	base += "/" + url.PathEscape(taskID)
	if content {
		base += "/content"
	}
	return base, nil
}

func (a *openAIVideosAdapter) BuildCreate(ctx context.Context, account *Account, req *MuseVideoRequest) (*http.Request, error) {
	target, err := a.videosURL("", false)
	if err != nil {
		return nil, err
	}
	body, err := sjson.SetBytes(req.RawBody, "model", req.UpstreamModel)
	if err != nil {
		return nil, err
	}
	httpReq, err := a.newRequest(ctx, account, http.MethodPost, target, body)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if req.IdempotencyKey != "" {
		httpReq.Header.Set("Idempotency-Key", req.IdempotencyKey)
	}
	return httpReq, nil
}

func (a *openAIVideosAdapter) ParseCreate(resp *http.Response, body []byte) (string, error) {
	if resp == nil || (resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusAccepted) {
		return "", fmt.Errorf("unexpected video create status")
	}
	id := strings.TrimSpace(gjson.GetBytes(body, "id").String())
	if id == "" {
		id = strings.TrimSpace(gjson.GetBytes(body, "task_id").String())
	}
	if id == "" {
		return "", fmt.Errorf("video create response missing task ID")
	}
	if err := validateUpstreamPathSegment("video task ID", id); err != nil {
		return "", err
	}
	return id, nil
}

func (a *openAIVideosAdapter) BuildStatus(ctx context.Context, account *Account, upstreamTaskID string) (*http.Request, error) {
	target, err := a.videosURL(upstreamTaskID, false)
	if err != nil {
		return nil, err
	}
	return a.newRequest(ctx, account, http.MethodGet, target, nil)
}

func (a *openAIVideosAdapter) BuildContent(ctx context.Context, account *Account, upstreamTaskID string) (*http.Request, error) {
	target, err := a.videosURL(upstreamTaskID, true)
	if err != nil {
		return nil, err
	}
	req, err := a.newRequest(ctx, account, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "*/*")
	return req, nil
}

func (a *openAIVideosAdapter) newRequest(ctx context.Context, account *Account, method, target string, body []byte) (*http.Request, error) {
	token := strings.TrimSpace(account.GetCredential("api_key"))
	if token == "" {
		return nil, fmt.Errorf("video account missing api_key")
	}
	var reader io.Reader = http.NoBody
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	return req, nil
}

func (a *openAIVideosAdapter) ParseStatus(_ *http.Response, body []byte) (*MuseVideoStatus, error) {
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return nil, fmt.Errorf("video status response is not a JSON object")
	}
	root := gjson.ParseBytes(body)
	out := &MuseVideoStatus{Status: normalizeOpenAIVideosStatus(firstNonEmpty(root.Get("status").String(), root.Get("state").String())), Progress: -1}
	if p := root.Get("progress"); p.Exists() && (p.Type == gjson.Number || p.Type == gjson.String) {
		if v, err := strconv.ParseFloat(strings.TrimSpace(p.String()), 64); err == nil {
			out.Progress = int(math.Max(0, math.Min(100, v)))
		}
	}
	for _, path := range []string{"seconds", "video.duration", "duration"} {
		if v := parseVideoSeconds(root.Get(path)); v > 0 {
			out.ActualSeconds = v
			break
		}
	}
	code := firstNonEmpty(root.Get("error.code").String(), root.Get("code").String(), root.Get("failure_code").String())
	reason := root.Get("failure_reason").String()
	message := firstNonEmpty(root.Get("error.message").String(), reason, root.Get("text").String())
	out.FailureCode = sanitizeUpstreamErrorMessage(strings.TrimSpace(code))
	switch {
	case hasVideoFailureCode("task_outcome_unknown", code, reason):
		out.FailureClass = MuseVideoFailureOutcomeUnknown
		out.Status = MuseVideoStatusFailed
	case hasVideoFailureCode("video_not_generated", code, reason):
		out.FailureClass = MuseVideoFailureNotGenerated
		out.Status = MuseVideoStatusFailed
	case out.Status == MuseVideoStatusFailed:
		out.FailureClass = MuseVideoFailureOther
	}
	if out.Status == MuseVideoStatusFailed {
		out.FailureMessage = sanitizeUpstreamErrorMessage(strings.TrimSpace(message))
	}
	if out.Status == "" {
		return nil, fmt.Errorf("video status response missing status")
	}
	return out, nil
}

func hasVideoFailureCode(want string, values ...string) bool {
	for _, v := range values {
		if strings.EqualFold(strings.TrimSpace(v), want) {
			return true
		}
	}
	return false
}

func parseVideoSeconds(v gjson.Result) float64 {
	if !v.Exists() {
		return 0
	}
	switch v.Type {
	case gjson.Number:
		return v.Float()
	case gjson.String:
		f, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(v.String()), "s"), 64)
		if err == nil && f > 0 && !math.IsInf(f, 0) {
			return f
		}
	}
	return 0
}

func normalizeOpenAIVideosStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "queued", "pending", "submitted", "created", "waiting":
		return MuseVideoStatusQueued
	case "in_progress", "processing", "running", "generating", "started":
		return MuseVideoStatusInProgress
	case "completed", "succeeded", "success", "done", "finished":
		return MuseVideoStatusCompleted
	case "failed", "failure", "error", "cancelled", "canceled", "expired", "rejected":
		return MuseVideoStatusFailed
	default:
		return ""
	}
}

func (a *openAIVideosAdapter) ClassifyError(status int, body []byte) VideoErrorClass {
	code := firstNonEmpty(gjson.GetBytes(body, "error.code").String(), gjson.GetBytes(body, "code").String())
	if strings.EqualFold(strings.TrimSpace(code), "task_outcome_unknown") {
		return VideoErrorOutcomeUnknown
	}
	switch status {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden,
		http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return VideoErrorRetryableOnOtherAccount
	}
	if status >= 400 && status < 500 && status != http.StatusRequestTimeout {
		return VideoErrorClientError
	}
	return VideoErrorOutcomeUnknown
}
