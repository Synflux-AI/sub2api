package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/util/logredact"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// 账号测试存档：所有账号测试都从 TestAccountConnection 进、事件都从 sendEvent 出，
// 在这两处收集，入口返回时写一行 account_test_logs。不进 usage_logs / ops_error_logs，
// 不计入错误率与告警。这张表只写不读：后台列表读的是 Analytics 同步到 ClickHouse 的副本，
// 同步按 created_at（写入时刻）追增量，所以每行只 INSERT 一次、写完不再 UPDATE。

const (
	AccountTestLogSourceManual    = "manual"
	AccountTestLogSourceScheduled = "scheduled"
	AccountTestLogStatusSuccess   = "success"
	AccountTestLogStatusFailed    = "failed"

	accountTestLogRecorderKey     = "account_test_log_recorder"
	accountTestLogResponseMax     = 1500 // 约 500 个汉字
	accountTestLogErrorMax        = 2048
	accountTestLogPromptMax       = 1000
	accountTestLogWriteTimeout    = 5 * time.Second
	accountTestLogCancelledReason = "测试中途取消"
	accountTestLogTimeoutReason   = "测试超时"
)

var errAccountTestAborted = errors.New("测试异常中断")

// AccountTestLog 是一次账号测试的存档。created_at 由数据库在写入时取 NOW()，是同步游标；
// StartedAt 是测试开始时刻，页面按它显示。视频测试能跑几分钟，用开始时间当游标会把晚写入的行漏掉。
type AccountTestLog struct {
	ID                 int64     `json:"id"`
	StartedAt          time.Time `json:"started_at"`
	Source             string    `json:"source"`
	AccountID          int64     `json:"account_id"`
	AccountName        string    `json:"account_name"`
	Platform           string    `json:"platform"`
	Model              string    `json:"model"`
	Mode               string    `json:"mode"`
	OperatorID         *int64    `json:"operator_id"`
	OperatorEmail      string    `json:"operator_email"`
	Status             string    `json:"status"`
	LatencyMs          int64     `json:"latency_ms"`
	ResponseText       string    `json:"response_text"`
	ErrorMessage       string    `json:"error_message"`
	Prompt             string    `json:"prompt"`
	Recovered          bool      `json:"recovered"`
	PelicanVerdict     string    `json:"verdict,omitempty"`
	PelicanFailedRules []string  `json:"failed_rules,omitempty"`
	SVGBytes           *int      `json:"svg_bytes,omitempty"`
	CurveCommands      *int      `json:"curve_commands,omitempty"`
	PrimitiveCount     *int      `json:"primitive_count,omitempty"`
	GroupCount         *int      `json:"group_count,omitempty"`
}

type AccountTestLogRepository interface {
	Create(ctx context.Context, entry *AccountTestLog) error
}

func (s *AccountTestService) SetTestLogRepository(repo AccountTestLogRepository) {
	if s != nil {
		s.testLogRepo = repo
	}
}

type accountTestLogRecorder struct {
	startedAt   time.Time
	entry       AccountTestLog
	texts       strings.Builder
	fullText    strings.Builder
	media       map[string]int
	errMsg      string
	completed   bool
	completedOK bool
	skip        bool
}

func (s *AccountTestService) beginAccountTestLog(c *gin.Context, accountID int64, modelID, prompt, mode string, opts AccountTestOptions) {
	if s == nil || (s.testLogRepo == nil && mode != AccountTestModePelican) {
		return
	}
	source := AccountTestLogSourceManual
	if c.GetBool(accountTestBackgroundKey) {
		source = AccountTestLogSourceScheduled
	}
	rec := &accountTestLogRecorder{
		startedAt: time.Now(),
		media:     map[string]int{},
		entry: AccountTestLog{
			Source:        source,
			AccountID:     accountID,
			Model:         truncateString(strings.TrimSpace(modelID), 200),
			Mode:          accountTestLogMode(mode),
			OperatorEmail: truncateString(opts.OperatorEmail, 255),
			Prompt:        accountTestLogPrompt(prompt, opts),
		},
	}
	if opts.OperatorID > 0 {
		id := opts.OperatorID
		rec.entry.OperatorID = &id
	}
	c.Set(accountTestLogRecorderKey, rec)
}

func accountTestLogRecorderFrom(c *gin.Context) *accountTestLogRecorder {
	if c == nil {
		return nil
	}
	v, ok := c.Get(accountTestLogRecorderKey)
	if !ok {
		return nil
	}
	rec, _ := v.(*accountTestLogRecorder)
	return rec
}

func (r *accountTestLogRecorder) bindAccount(account *Account) {
	if r == nil || account == nil {
		return
	}
	r.entry.AccountName = truncateString(account.Name, 255)
	r.entry.Platform = truncateString(account.Platform, 50)
	r.skip = account.IsSyntheticUITest()
}

func (r *accountTestLogRecorder) observe(event TestEvent) {
	if r == nil {
		return
	}
	switch event.Type {
	case "test_start":
		if event.Model != "" {
			r.entry.Model = truncateString(event.Model, 200)
		}
	case "content":
		if r.texts.Len() < accountTestLogResponseMax*2 {
			_, _ = r.texts.WriteString(event.Text)
		}
		if r.entry.Mode == AccountTestModePelican {
			_, _ = r.fullText.WriteString(event.Text)
		}
	case "image", "audio", "video":
		r.media[event.Type]++
	case "error":
		r.errMsg = event.Error
	case "test_complete":
		r.completed = true
		r.completedOK = event.Success
		if !event.Success && event.Error != "" {
			r.errMsg = event.Error
		}
	}
}

// finishAccountTestLog 写一行存档。recovered 由调用方先算好（恢复调度在写入之前完成），
// 一行只写一次。写库失败只打日志，不影响测试本身。
func (s *AccountTestService) finishAccountTestLog(c *gin.Context, testErr error, recovered bool) {
	rec := accountTestLogRecorderFrom(c)
	if rec == nil || rec.skip || s.testLogRepo == nil {
		return
	}
	reqCtx := c.Request.Context()
	entry := rec.entry
	entry.StartedAt = rec.startedAt
	entry.Recovered = recovered
	entry.LatencyMs = time.Since(rec.startedAt).Milliseconds()
	entry.ResponseText = accountTestLogResponse(rec.texts.String(), rec.media)
	errMsg := rec.errMsg
	if rec.completed && rec.completedOK && errMsg == "" && testErr == nil {
		entry.Status = AccountTestLogStatusSuccess
	} else {
		entry.Status = AccountTestLogStatusFailed
		if errMsg == "" && testErr != nil {
			errMsg = testErr.Error()
		}
		// 已有真实的上游错误就保留；只有错误本身就是请求取消／超时（或没有错误）时才改写。
		if ctxErr := reqCtx.Err(); ctxErr != nil && (errMsg == "" || strings.Contains(errMsg, ctxErr.Error())) {
			errMsg = accountTestLogCancelledReason
			if errors.Is(ctxErr, context.DeadlineExceeded) {
				errMsg = accountTestLogTimeoutReason
			}
		}
		if errMsg == "" {
			errMsg = "测试未返回结果"
		}
	}
	if rec.entry.Mode == AccountTestModePelican && entry.Status == AccountTestLogStatusSuccess {
		applyPelicanVerdictToAccountTestLog(&entry, CalculatePelicanSvgVerdict(rec.fullText.String()))
	}
	entry.ErrorMessage = truncateString(redactAccountTestLogText(errMsg), accountTestLogErrorMax)

	ctx, cancel := context.WithTimeout(context.WithoutCancel(reqCtx), accountTestLogWriteTimeout)
	defer cancel()
	if err := s.testLogRepo.Create(ctx, &entry); err != nil {
		logger.FromContext(reqCtx).Warn("account_test.log_write_failed", zap.Error(err))
	}
}

func applyPelicanVerdictToAccountTestLog(entry *AccountTestLog, verdict PelicanSvgVerdict) {
	if entry == nil {
		return
	}
	entry.PelicanVerdict = verdict.Verdict
	entry.PelicanFailedRules = append([]string{}, verdict.FailedRules...)
	if verdict.Verdict == "invalid" {
		entry.SVGBytes = nil
		entry.CurveCommands = nil
		entry.PrimitiveCount = nil
		entry.GroupCount = nil
		return
	}
	entry.SVGBytes = intPointer(verdict.Metrics.SVGBytes)
	entry.CurveCommands = intPointer(verdict.Metrics.CurveCommands)
	entry.PrimitiveCount = intPointer(verdict.Metrics.PrimitiveCount)
	entry.GroupCount = intPointer(verdict.Metrics.GroupCount)
}

// RecoveryChangedScheduling 判断恢复动作是否真的改了账号状态。
func RecoveryChangedScheduling(r *SuccessfulTestRecoveryResult) bool {
	return r != nil && (r.ClearedError || r.ClearedRateLimit)
}

// recoverAfterSuccessfulTest 跑调用方给的恢复动作（手动测试总是恢复，定时测试看计划的 auto_recover），
// 返回是否真的改了账号状态。恢复失败只打日志，与原先 handler 里的处理一致。
func recoverAfterSuccessfulTest(c *gin.Context, recoverFn func(context.Context) (*SuccessfulTestRecoveryResult, error)) bool {
	if recoverFn == nil {
		return false
	}
	result, err := recoverFn(c.Request.Context())
	if err != nil {
		_ = c.Error(err)
		return false
	}
	return RecoveryChangedScheduling(result)
}

var dataURLPattern = regexp.MustCompile(`data:[a-zA-Z0-9.+/-]+(?:;[^;,\s]+)*;base64,[A-Za-z0-9+/=]+`)

var (
	accountTestLogBearerPattern = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+`)
	accountTestLogSKPattern     = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`)
)

// 存档永久保留、页面可见，脱敏比服务端日志多兜几种形态：Bearer 令牌、sk- 开头的 key、
// x-api-key / x-goog-api-key 头。Bearer 要在 RedactText 之前换掉，否则
// 「Authorization: Bearer <token>」只会把 Bearer 换成 ***，令牌原样留下。
func redactAccountTestLogText(s string) string {
	s = accountTestLogBearerPattern.ReplaceAllString(s, "Bearer ***")
	s = accountTestLogSKPattern.ReplaceAllString(s, "sk-***")
	s = logredact.RedactText(s, "api_key", "authorization", "x-api-key", "x-goog-api-key")
	return stripDataURLs(s)
}

// 原样记管理员选的模式（Grok 的 text/image/tts 等也要分得清），空值记 default。
func accountTestLogMode(mode string) string {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		return AccountTestModeDefault
	}
	return truncateString(mode, 50)
}

func stripDataURLs(s string) string {
	return dataURLPattern.ReplaceAllString(s, "[data URL]")
}

var accountTestMediaLabels = []struct{ kind, label, unit string }{
	{"image", "图片", "张"},
	{"audio", "音频", "段"},
	{"video", "视频", "段"},
}

// 正文截断；图片、音频、视频只记摘要，不存 data URL。
func accountTestLogResponse(text string, media map[string]int) string {
	text = truncateString(stripDataURLs(strings.TrimSpace(text)), accountTestLogResponseMax)
	var parts []string
	for _, m := range accountTestMediaLabels {
		if n := media[m.kind]; n > 0 {
			parts = append(parts, fmt.Sprintf("返回%s %d %s", m.label, n, m.unit))
		}
	}
	if len(parts) == 0 {
		return text
	}
	summary := "[" + strings.Join(parts, "，") + "]"
	if text == "" {
		return summary
	}
	return text + "\n" + summary
}

// 管理员自填的提示词截断保存；上传的图片、音频不存，只记有没有带。
func accountTestLogPrompt(prompt string, opts AccountTestOptions) string {
	prompt = truncateString(stripDataURLs(strings.TrimSpace(prompt)), accountTestLogPromptMax)
	var attached []string
	if opts.ImageDataURL != "" {
		attached = append(attached, "图片")
	}
	if opts.AudioDataURL != "" {
		attached = append(attached, "音频")
	}
	if len(attached) == 0 {
		return prompt
	}
	note := "[附带" + strings.Join(attached, "、") + "，未存档]"
	if prompt == "" {
		return note
	}
	return prompt + "\n" + note
}
