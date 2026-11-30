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
// 不计入错误率与告警。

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

// AccountTestLog 是一次账号测试的存档。
type AccountTestLog struct {
	ID            int64     `json:"id"`
	CreatedAt     time.Time `json:"created_at"`
	Source        string    `json:"source"`
	AccountID     int64     `json:"account_id"`
	AccountName   string    `json:"account_name"`
	Platform      string    `json:"platform"`
	Model         string    `json:"model"`
	Mode          string    `json:"mode"`
	OperatorID    *int64    `json:"operator_id"`
	OperatorEmail string    `json:"operator_email"`
	Status        string    `json:"status"`
	LatencyMs     int64     `json:"latency_ms"`
	ResponseText  string    `json:"response_text"`
	ErrorMessage  string    `json:"error_message"`
	Prompt        string    `json:"prompt"`
	Recovered     bool      `json:"recovered"`
}

// AccountTestLogFilter 是后台列表的筛选条件；字符串条件按包含匹配，空值不过滤。
type AccountTestLogFilter struct {
	StartTime   *time.Time
	EndTime     *time.Time
	AccountID   int64
	AccountName string
	Model       string
	Status      string
	Source      string
	Operator    string
	Page        int
	PageSize    int
}

type AccountTestLogRepository interface {
	Create(ctx context.Context, entry *AccountTestLog) (int64, error)
	MarkRecovered(ctx context.Context, id int64) error
	List(ctx context.Context, filter AccountTestLogFilter) ([]AccountTestLog, int64, error)
}

func (s *AccountTestService) SetTestLogRepository(repo AccountTestLogRepository) {
	if s != nil {
		s.testLogRepo = repo
	}
}

func (s *AccountTestService) ListTestLogs(ctx context.Context, filter AccountTestLogFilter) ([]AccountTestLog, int64, error) {
	if s == nil || s.testLogRepo == nil {
		return []AccountTestLog{}, 0, nil
	}
	return s.testLogRepo.List(ctx, filter)
}

type accountTestLogRecorder struct {
	startedAt   time.Time
	entry       AccountTestLog
	texts       strings.Builder
	media       map[string]int
	errMsg      string
	completed   bool
	completedOK bool
	skip        bool
	logID       int64
}

func (s *AccountTestService) beginAccountTestLog(c *gin.Context, accountID int64, modelID, prompt, mode string, opts AccountTestOptions) {
	if s == nil || s.testLogRepo == nil {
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

// finishAccountTestLog 写一行存档。写库失败只打日志，不影响测试本身。
func (s *AccountTestService) finishAccountTestLog(c *gin.Context, testErr error) {
	rec := accountTestLogRecorderFrom(c)
	if rec == nil || rec.skip || s.testLogRepo == nil {
		return
	}
	reqCtx := c.Request.Context()
	entry := rec.entry
	entry.CreatedAt = rec.startedAt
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
	entry.ErrorMessage = truncateString(redactAccountTestLogText(errMsg), accountTestLogErrorMax)

	ctx, cancel := context.WithTimeout(context.WithoutCancel(reqCtx), accountTestLogWriteTimeout)
	defer cancel()
	id, err := s.testLogRepo.Create(ctx, &entry)
	if err != nil {
		logger.FromContext(reqCtx).Warn("account_test.log_write_failed", zap.Error(err))
		return
	}
	rec.logID = id
}

// MarkTestLogRecovered 回填「测试通过后顺带恢复了调度」。
func (s *AccountTestService) MarkTestLogRecovered(ctx context.Context, logID int64) {
	if s == nil || s.testLogRepo == nil || logID <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), accountTestLogWriteTimeout)
	defer cancel()
	if err := s.testLogRepo.MarkRecovered(ctx, logID); err != nil {
		logger.FromContext(ctx).Warn("account_test.log_mark_recovered_failed", zap.Int64("log_id", logID), zap.Error(err))
	}
}

// AccountTestLogID 返回本次测试写下的存档行 ID；没写（未启用、合成账号、写库失败）时为 0。
func AccountTestLogID(c *gin.Context) int64 {
	if rec := accountTestLogRecorderFrom(c); rec != nil {
		return rec.logID
	}
	return 0
}

// RecoveryChangedScheduling 判断恢复动作是否真的改了账号状态。
func RecoveryChangedScheduling(r *SuccessfulTestRecoveryResult) bool {
	return r != nil && (r.ClearedError || r.ClearedRateLimit)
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
