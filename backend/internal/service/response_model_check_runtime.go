package service

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
)

// ginContextKeyAPIKey 与 middleware.ContextKeyAPIKey 同值。service 不能反向依赖 middleware，
// 这里只读不写。
const ginContextKeyAPIKey = "api_key"

// ResponseModelViolation 描述一次尝试里上游声明了与请求不一致的模型。
type ResponseModelViolation struct {
	SentModel     string
	ClientModel   string
	ResponseModel string
	AccountID     int64
	Platform      string
	Block         bool
	Alert         bool
}

// responseModelCheckState 挂在每次尝试的 upstreamResponseModelObserver 上。
type responseModelCheckState struct {
	c         *gin.Context
	decision  responseModelCheckDecision
	violation *ResponseModelViolation
	taken     bool
	aborted   bool
}

// armResponseModelCheck 在一次尝试开始时解析是否需要校验。所需信息都来自请求上下文：
// API Key（用户、分组）、客户原请求模型（ctxkey.Model）、本次尝试账号（setOpsSelectedAccount
// 写入的 ctxkey.AccountID / ctxkey.Platform）。不需要校验时返回 nil，热路径零开销。
func armResponseModelCheck(c *gin.Context) *responseModelCheckState {
	provider := responseModelCheckProvider.Load()
	if provider == nil || c == nil || c.Request == nil {
		return nil
	}
	snap := provider.loadResponseModelCheckSnapshot()
	if snap == nil || snap.config == nil || snap.config.Mode == ResponseModelCheckModeOff || len(snap.rules) == 0 {
		return nil
	}
	apiKey := responseModelCheckAPIKey(c)
	if apiKey == nil {
		return nil
	}
	ctx := c.Request.Context()
	accountID, _ := ctx.Value(ctxkey.AccountID).(int64)
	platform, _ := ctx.Value(ctxkey.Platform).(string)
	matched, block, alert := snap.resolve(apiKey.UserID, apiKey.GroupID, responseModelCheckClientModel(c), accountID)
	if !matched {
		return nil
	}
	return &responseModelCheckState{c: c, decision: responseModelCheckDecision{
		snapshot:  snap,
		block:     block,
		alert:     alert,
		accountID: accountID,
		platform:  platform,
		userID:    apiKey.UserID,
		apiKeyID:  apiKey.ID,
		groupID:   cloneInt64Ptr(apiKey.GroupID),
	}}
}

func responseModelCheckAPIKey(c *gin.Context) *APIKey {
	value, ok := c.Get(ginContextKeyAPIKey)
	if !ok {
		return nil
	}
	apiKey, _ := value.(*APIKey)
	return apiKey
}

func responseModelCheckClientModel(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	ctx := c.Request.Context()
	if model, ok := RequestedPublicModelFromContext(ctx); ok {
		return model
	}
	model, _ := ctx.Value(ctxkey.Model).(string)
	return strings.TrimSpace(model)
}

// observe 在每次上游声明模型时调用。只记录第一次不一致：同一尝试里后续声明不再覆盖，
// 处置以第一次为准。
func (s *responseModelCheckState) observe(model string) {
	if s == nil || s.violation != nil {
		return
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	sent := strings.TrimSpace(s.c.GetString(OpsUpstreamModelKey))
	client := responseModelCheckClientModel(s.c)
	if s.decision.snapshot.matches(s.decision.platform, sent, client, model) {
		return
	}
	if sent == "" {
		sent = client
	}
	s.violation = &ResponseModelViolation{
		SentModel:     truncateResponseModel(sent),
		ClientModel:   truncateResponseModel(client),
		ResponseModel: truncateResponseModel(model),
		AccountID:     s.decision.accountID,
		Platform:      s.decision.platform,
		Block:         s.decision.block,
		Alert:         s.decision.alert,
	}
}

// TakeResponseModelViolation 取出本次尝试尚未处置的不一致，取出后不再返回。
func (o *upstreamResponseModelObserver) TakeResponseModelViolation() *ResponseModelViolation {
	if o == nil || o.check == nil || o.check.violation == nil || o.check.taken {
		return nil
	}
	o.check.taken = true
	return o.check.violation
}

func takeResponseModelViolation(c *gin.Context) *ResponseModelViolation {
	return upstreamResponseModelObserverFromContext(c).TakeResponseModelViolation()
}

// ResponseModelCheckAction 是各转发路径拿到不一致后要执行的动作。
type ResponseModelCheckAction int

const (
	// ResponseModelCheckContinue：仅记录（观察模式或规则未勾选拦截），照常转发。
	ResponseModelCheckContinue ResponseModelCheckAction = iota
	// ResponseModelCheckFailover：尚未向客户端输出，返回 FailoverError 换号。
	ResponseModelCheckFailover
	// ResponseModelCheckAbort：已向客户端输出，按协议写错误事件后结束，返回 ErrResponseModelCheckAborted。
	ResponseModelCheckAbort
)

// ErrResponseModelCheckAborted 是中途拦截时转发路径返回的错误。调用方已写过协议内错误事件，
// handler 不得再补写；用量（若有）照常落库但免收客户费用。
var ErrResponseModelCheckAborted = errors.New("upstream response failed: response model mismatch")

// IsResponseModelCheckAborted 供 handler 判断是否为后置校验中途拦截。
func IsResponseModelCheckAborted(err error) bool {
	return errors.Is(err, ErrResponseModelCheckAborted)
}

// ResolveResponseModelViolation 决定动作并写拦截日志。outputStarted 必须是「扣掉本机心跳后」
// 是否已向客户端交付过语义内容的口径。
func ResolveResponseModelViolation(c *gin.Context, v *ResponseModelViolation, outputStarted bool) (ResponseModelCheckAction, *UpstreamFailoverError) {
	if v == nil {
		return ResponseModelCheckContinue, nil
	}
	switch {
	case !v.Block:
		recordResponseModelCheckEvent(c, v, ResponseModelCheckStageObserve)
		return ResponseModelCheckContinue, nil
	case !outputStarted:
		recordResponseModelCheckEvent(c, v, ResponseModelCheckStagePreOutputFailover)
		return ResponseModelCheckFailover, newResponseModelCheckFailoverError(v)
	default:
		recordResponseModelCheckEvent(c, v, ResponseModelCheckStageMidStreamAbort)
		if observer := upstreamResponseModelObserverFromContext(c); observer != nil && observer.check != nil {
			observer.check.aborted = true
		}
		MarkResponseCommitted(c)
		return ResponseModelCheckAbort, nil
	}
}

// ResponseModelCheckBlockStatusAndMessage 返回配置的拦截状态码与提示。
func ResponseModelCheckBlockStatusAndMessage() (int, string) {
	status, message := defaultResponseModelCheckBlockStatus, defaultResponseModelCheckBlockMessage
	if provider := responseModelCheckProvider.Load(); provider != nil {
		if snap := provider.loadResponseModelCheckSnapshot(); snap != nil && snap.config != nil {
			status, message = snap.config.BlockStatus, snap.config.BlockMessage
		}
	}
	return status, message
}

// newResponseModelCheckFailoverError 构造不带任何账号侧副作用的换号错误：
//   - RetryableOnSameAccount=false：不同号重试，也就不会触发 TempUnscheduleRetryableError；
//   - ScheduleFailureReported=true：不向调度器上报失败、不扣健康分；
//   - StatusCode 固定 502：避免 503 触发 HandleSelectionExhausted 清空已试账号后重选。
//
// 本请求里已试过的账号由 handler 的 FailedAccountIDs 排除；不做跨请求冷却。
func newResponseModelCheckFailoverError(v *ResponseModelViolation) *UpstreamFailoverError {
	status, message := ResponseModelCheckBlockStatusAndMessage()
	return &UpstreamFailoverError{
		StatusCode:               http.StatusBadGateway,
		ScheduleFailureReported:  true,
		SafeToFailoverAfterWrite: true,
		Stage:                    GatewayFailureStageResponseModelCheck,
		Reason:                   GatewayFailureReason("response_model_mismatch"),
		ClientStatusCode:         status,
		ClientMessage:            message,
		SafeErrorType:            "api_error",
		SafeErrorMessage:         message,
	}
}

// IsResponseModelCheckFailure 报告该换号错误是否来自后置校验。
func (e *UpstreamFailoverError) IsResponseModelCheckFailure() bool {
	return e != nil && e.Stage == GatewayFailureStageResponseModelCheck
}

// responseModelCheckAborted 供结束原因快照标注免单。
func (o *upstreamResponseModelObserver) responseModelCheckAborted() bool {
	return o != nil && o.check != nil && o.check.aborted
}

// ── 记录 ──

func recordResponseModelCheckEvent(c *gin.Context, v *ResponseModelViolation, stage string) {
	provider := responseModelCheckProvider.Load()
	if provider == nil || provider.repo == nil || c == nil || v == nil {
		return
	}
	log := buildResponseModelCheckLog(c, v, stage)
	slog.Warn("response_model_check.mismatch",
		"stage", stage,
		"account_id", v.AccountID,
		"platform", v.Platform,
		"sent_model", v.SentModel,
		"response_model", v.ResponseModel,
		"client_model", v.ClientModel,
		"request_id", log.RequestID,
	)
	// 写库并发有上限：上游系统性返回别名时（observe 模式下每个请求都会命中），
	// 不能每条都起一个 goroutine 无背压地打数据库。槽位占满时丢弃本条落库，上面的 Warn 日志仍保留现场。
	select {
	case responseModelCheckRecordSlots <- struct{}{}:
	default:
		slog.Warn("response_model_check.create_log_dropped", "request_id", log.RequestID, "reason", "record_slots_full")
		return
	}
	go func() {
		defer func() { <-responseModelCheckRecordSlots }()
		ctx, cancel := context.WithTimeout(context.Background(), responseModelCheckRecordTimeout)
		defer cancel()
		if err := provider.repo.CreateLog(ctx, log); err != nil {
			slog.Warn("response_model_check.create_log_failed", "request_id", log.RequestID, "error", err)
		}
	}()
}

// responseModelCheckRecordSlots 限制同时进行的拦截日志写库数。
var responseModelCheckRecordSlots = make(chan struct{}, responseModelCheckMaxConcurrentRecords)

func buildResponseModelCheckLog(c *gin.Context, v *ResponseModelViolation, stage string) *ContentModerationLog {
	reqCtx := context.Background()
	endpoint := ""
	if c.Request != nil {
		reqCtx = c.Request.Context()
		if c.Request.URL != nil {
			endpoint = c.Request.URL.Path
		}
	}
	requestID, _ := reqCtx.Value(ctxkey.RequestID).(string)
	log := &ContentModerationLog{
		TraceID:         ModerationTraceID(reqCtx, "", requestID),
		RequestID:       requestID,
		Endpoint:        endpoint,
		Provider:        v.Platform,
		Model:           v.ClientModel,
		Mode:            ContentModerationModeRiskControlLogOnly,
		Action:          ContentModerationActionResponseModelMismatch,
		Flagged:         true,
		HighestCategory: ContentModerationActionResponseModelMismatch,
		HighestScore:    1.0,
		CategoryScores:  map[string]float64{},
		CreatedAt:       time.Now(),
		ResponseModelCheck: &ContentModerationResponseModelCheck{
			AccountID:     v.AccountID,
			SentModel:     v.SentModel,
			ResponseModel: v.ResponseModel,
			Stage:         stage,
			BytesWritten:  int64(max(c.Writer.Size(), 0)),
			Alert:         v.Alert,
		},
	}
	if apiKey := responseModelCheckAPIKey(c); apiKey != nil {
		log.UserID = int64PtrIfPositive(apiKey.UserID)
		log.APIKeyID = int64PtrIfPositive(apiKey.ID)
		log.APIKeyName = apiKey.Name
		log.GroupID = cloneInt64Ptr(apiKey.GroupID)
		if apiKey.User != nil {
			log.UserEmail = apiKey.User.Email
		}
		if apiKey.Group != nil {
			log.GroupName = apiKey.Group.Name
		}
	}
	return log
}

func int64PtrIfPositive(v int64) *int64 {
	if v <= 0 {
		return nil
	}
	return &v
}

// ResponseModelViolationError 由流式处理循环在发现需要拦截的不一致时返回；外层知道
// 「是否已向客户端交付语义内容」，据此调用 ResolveResponseModelViolation 决定换号或中断。
type ResponseModelViolationError struct {
	Violation *ResponseModelViolation
}

func (e *ResponseModelViolationError) Error() string { return "response model mismatch" }

// responseModelCheckStreamGate 在流式路径每次喂入观测器之后调用：
//   - 没有新的不一致：返回 nil；
//   - 仅记录（观察模式或规则未勾选拦截）：写日志后返回 nil，流照常继续；
//   - 需要拦截：返回 *ResponseModelViolationError，调用方停止转发并交给外层处置。
func responseModelCheckStreamGate(observer *upstreamResponseModelObserver) error {
	v := observer.TakeResponseModelViolation()
	if v == nil {
		return nil
	}
	if !v.Block {
		recordResponseModelCheckEvent(observer.check.c, v, ResponseModelCheckStageObserve)
		return nil
	}
	return &ResponseModelViolationError{Violation: v}
}

// responseModelCheckBeforeOutput 用于尚未向客户端写任何字节的路径（非流式、整包转换）：
// 需要拦截时返回换号错误，否则（含仅记录）返回 nil。
func responseModelCheckBeforeOutput(c *gin.Context) *UpstreamFailoverError {
	v := takeResponseModelViolation(c)
	if v == nil {
		return nil
	}
	_, failoverErr := ResolveResponseModelViolation(c, v, false)
	return failoverErr
}
