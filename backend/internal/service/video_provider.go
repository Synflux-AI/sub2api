package service

import (
	"context"
	"net/http"
)

// VideoProviderAdapter 收敛一个视频上游协议（或其方言）的差异。网关对客户端只暴露
// 一套 OpenAI Videos 风格协议，编排层（muse_video.go）只依赖这个接口。
type VideoProviderAdapter interface {
	// DurationLimits 返回该账号对应模型的时长上限与默认值（秒），用于本地校验与计费。
	DurationLimits() (maxSeconds, defaultSeconds int)
	BuildCreate(ctx context.Context, account *Account, req *MuseVideoRequest) (*http.Request, error)
	ParseCreate(resp *http.Response, body []byte) (upstreamTaskID string, err error)
	BuildStatus(ctx context.Context, account *Account, upstreamTaskID string) (*http.Request, error)
	ParseStatus(resp *http.Response, body []byte) (*MuseVideoStatus, error)
	BuildContent(ctx context.Context, account *Account, upstreamTaskID string) (*http.Request, error)
	ClassifyError(status int, body []byte) VideoErrorClass
	// UpstreamError 从上游错误响应中提取错误码与错误信息（按响应字段映射读取）。
	UpstreamError(body []byte) (code, message string)
}

// MuseVideoRequest 是解析后的视频创建请求。RawBody 为别名归一后的标准请求体，
// 发往上游时只改写 model 并按账号请求字段映射改名；其余字段只用于内容审核、
// 余额预留与计费。
type MuseVideoRequest struct {
	RawBody         []byte
	Model           string
	Prompt          string
	DurationSeconds int // 0 表示未指定，由账号方言的默认值补齐
	Resolution      string
	ReferenceImages []string
	ReferenceVideos []string
	ReferenceAudios []string
	InputReference  string
	LastFrame       string
	// IdempotencyKey 是发往上游的幂等键（已按用户 / API Key 命名空间隔离）。
	IdempotencyKey string
	// UpstreamModel 由编排层按账号模型映射填写。
	UpstreamModel string
}

// HasMedia 报告请求是否携带任何参考素材或首尾帧。
func (r *MuseVideoRequest) HasMedia() bool {
	return r != nil && (len(r.ReferenceImages) > 0 || len(r.ReferenceVideos) > 0 || len(r.ReferenceAudios) > 0 ||
		r.InputReference != "" || r.LastFrame != "")
}

// MediaURLs 返回请求携带的全部素材引用，供格式校验与内容审核使用。
func (r *MuseVideoRequest) MediaURLs() []string {
	if r == nil {
		return nil
	}
	out := make([]string, 0, len(r.ReferenceImages)+len(r.ReferenceVideos)+len(r.ReferenceAudios)+2)
	out = append(out, r.ReferenceImages...)
	out = append(out, r.ReferenceVideos...)
	out = append(out, r.ReferenceAudios...)
	if r.InputReference != "" {
		out = append(out, r.InputReference)
	}
	if r.LastFrame != "" {
		out = append(out, r.LastFrame)
	}
	return out
}

// 归一后的任务状态。
const (
	MuseVideoStatusQueued     = "queued"
	MuseVideoStatusInProgress = "in_progress"
	MuseVideoStatusCompleted  = "completed"
	MuseVideoStatusFailed     = "failed"
)

// 失败类别。
const (
	MuseVideoFailureNotGenerated   = "not_generated"
	MuseVideoFailureOutcomeUnknown = "outcome_unknown"
	MuseVideoFailureOther          = "other"
)

// MuseVideoStatus 是上游状态响应归一后的结果。
type MuseVideoStatus struct {
	Status string
	// Progress 为 0-100；上游未提供时为 -1。
	Progress int
	// ActualSeconds 为上游报告的成片秒数（可带小数）；未提供时为 0。
	ActualSeconds  float64
	FailureClass   string
	FailureCode    string
	FailureMessage string
}

// VideoErrorClass 决定上游错误响应的处置方式。
type VideoErrorClass int

const (
	// VideoErrorClientError：请求本身有问题（400/404 等），原样返回客户端。
	VideoErrorClientError VideoErrorClass = iota
	// VideoErrorRetryableOnOtherAccount：上游明确未受理（401/403/429/503 等），可换号。
	VideoErrorRetryableOnOtherAccount
	// VideoErrorOutcomeUnknown：上游可能已受理（超时、5xx、断连），不可换号重提。
	VideoErrorOutcomeUnknown
)
