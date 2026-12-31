package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// GrokImages handles xAI image generation/editing through Grok groups.
func (h *OpenAIGatewayHandler) GrokImages(c *gin.Context) {
	endpoint := service.GrokMediaEndpointImagesGenerations
	if strings.Contains(c.Request.URL.Path, "/images/edits") {
		endpoint = service.GrokMediaEndpointImagesEdits
	}
	h.handleGrokMedia(c, endpoint, "")
}

// GrokVideoGeneration handles xAI video generation through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoGeneration(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideosGenerations, "")
}

// GrokVideoEdit handles asynchronous xAI video edits through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoEdit(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideosEdits, "")
}

// GrokVideoExtension handles asynchronous xAI video extensions through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoExtension(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideosExtensions, "")
}

// GrokVideoStatus handles xAI video status retrieval through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoStatus(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideoStatus, c.Param("request_id"))
}

// GrokVideoContent proxies downloadable video content through the task's upstream account.
func (h *OpenAIGatewayHandler) GrokVideoContent(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideoContent, c.Param("request_id"))
}

func (h *OpenAIGatewayHandler) handleGrokMedia(c *gin.Context, endpoint service.GrokMediaEndpoint, requestID string) {
	platform := service.PlatformGrok
	noAccountCode, noAccountMessage := "grok_media_no_eligible_account", "No eligible Grok media accounts"
	if endpoint.IsSeedance() {
		platform = service.PlatformVolcengine
		noAccountCode, noAccountMessage = "seedance_no_eligible_account", "No eligible Seedance accounts"
	}
	if endpoint.IsMuseVideo() {
		platform = service.PlatformOpenAI
		noAccountCode, noAccountMessage = "video_no_eligible_account", "No eligible video accounts"
	}
	if endpoint.IsSeedream() {
		platform = service.PlatformVolcengine
		noAccountCode, noAccountMessage = "seedream_no_eligible_account", "No eligible Seedream accounts"
	}
	streamStarted := false
	defer h.recoverResponsesPanic(c, &streamStarted)

	requestStart := time.Now()
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}

	reqLog := requestLogger(
		c,
		"handler.openai_gateway.grok_media",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
		zap.String("endpoint", string(endpoint)),
	)
	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}

	var body []byte
	var err error
	if endpoint.RequiresRequestBody() {
		body, err = pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		if err != nil {
			if handleRequestBodyReadError(c, reqLog, err) {
				return
			}
			status, message := requestBodyReadFailure(reqLog, c.Request, err)
			h.errorResponse(c, status, "invalid_request_error", message)
			return
		}
		if len(body) == 0 {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
			return
		}
	}

	contentType := c.GetHeader("Content-Type")
	requestInfo := service.ParseGrokMediaRequest(contentType, body)
	var seedancePlan service.SeedanceBillingPlan
	if endpoint == service.SeedanceEndpointCreate {
		requestInfo, err = service.ParseSeedanceRequest(body)
		if err != nil {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		// 计费口径在创建时冻结：按秒时校验时长 / 分辨率并要求已配价格，用于在途预留。
		seedancePlan, err = h.gatewayService.PlanSeedanceBilling(c.Request.Context(), apiKey, subject.UserID, requestInfo.Model, body)
		if err != nil {
			var planErr *service.SeedanceBillingPlanError
			if errors.As(err, &planErr) {
				markLocalGatewayError(c)
				h.errorResponse(c, planErr.StatusCode, planErr.ErrType, planErr.Message)
				return
			}
			h.errorResponse(c, http.StatusInternalServerError, "api_error", "Failed to resolve video pricing")
			return
		}
		if seedancePlan.PerSecond {
			requestInfo.Resolution = seedancePlan.Resolution
			requestInfo.DurationSeconds = seedancePlan.DurationSeconds
		}
	}
	if endpoint == service.MuseVideoEndpointCreate {
		museReq, parseErr := service.ParseMuseVideoRequest(body)
		if parseErr != nil {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", parseErr.Error())
			return
		}
		requestInfo = museReq.RequestInfo()
		// 未配置视频价格时拒绝创建，避免按 0 元或其他模型的默认价计费。
		if !h.gatewayService.HasVideoPricing(c.Request.Context(), apiKey, requestInfo.Model, requestInfo.Resolution) {
			markLocalGatewayError(c)
			h.errorResponse(c, http.StatusForbidden, "permission_error", "Video pricing is not configured for this model in the current group")
			return
		}
	}
	var seedreamInfo service.SeedreamRequestInfo
	if endpoint.IsSeedream() {
		seedreamInfo, err = service.ParseSeedreamRequest(body)
		if err != nil {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		requestInfo = seedreamInfo.GrokMediaInfo()
		// 未配置像素档位价时拒绝请求，避免按 0 元或按尺寸档旧口径计费。
		if !h.gatewayService.HasSeedreamImagePricing(c.Request.Context(), apiKey, requestInfo.Model) {
			markLocalGatewayError(c)
			h.errorResponse(c, http.StatusForbidden, "permission_error", "Seedream image pricing is not configured for this model in the current group")
			return
		}
	}
	if endpoint == service.GrokMediaEndpointImagesGenerations || endpoint == service.GrokMediaEndpointImagesEdits || endpoint.IsSeedream() {
		service.SetOpsImageRequest(c, requestInfo.SizeTier, requestInfo.Size, requestInfo.N)
	}
	requestModel := requestInfo.Model
	routingModel := service.NormalizeGrokMediaModelForEndpoint(endpoint, requestModel, requestInfo.HasInputImage())
	if endpoint.IsGenerationRequest() && strings.TrimSpace(requestModel) == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	if endpoint.IsVideoLookupRequest() && strings.TrimSpace(requestID) == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "request_id is required")
		return
	}

	reqLog = reqLog.With(zap.String("model", requestModel))
	setOpsRequestContext(c, requestModel, false)
	setOpsEndpointContext(c, "", int16(service.RequestTypeSync))

	if endpoint.IsGenerationRequest() {
		// 视频任务创建只看 allow_video_generation，生图端点只看 allow_image_generation（#368）。
		if endpoint.IsVideoGenerationRequest() {
			if !service.GroupAllowsVideoGeneration(apiKey.Group) {
				h.errorResponse(c, http.StatusForbidden, "permission_error", service.VideoGenerationPermissionMessage())
				return
			}
		} else if !service.GroupAllowsImageGeneration(apiKey.Group) {
			h.errorResponse(c, http.StatusForbidden, "permission_error", service.ImageGenerationPermissionMessage())
			return
		}
		if moderationBody := requestInfo.ModerationBody(); len(moderationBody) > 0 {
			decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIImages, requestModel, moderationBody)
			if decision != nil && !decision.AllowNextStage {
				h.openAISecurityAuditError(c, decision)
				return
			}
		}
		imageReleaseFunc, acquired := h.acquireImageGenerationSlot(c, streamStarted)
		if !acquired {
			return
		}
		if imageReleaseFunc != nil {
			defer imageReleaseFunc()
		}
	}

	if h.errorPassthroughService != nil {
		service.BindErrorPassthroughService(c, h.errorPassthroughService)
	}

	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	service.SetOpsLatencyMs(c, service.OpsAuthLatencyMsKey, time.Since(requestStart).Milliseconds())

	userReleaseFunc, acquired := h.acquireResponsesUserSlot(c, subject.UserID, subject.Concurrency, false, &streamStarted, reqLog)
	if !acquired {
		return
	}
	if userReleaseFunc != nil {
		defer userReleaseFunc()
	}

	quotaPlatform := service.QuotaPlatform(c.Request.Context(), apiKey)
	if quotaPlatform == "" {
		quotaPlatform = platform
	}
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, quotaPlatform); err != nil {
		reqLog.Info("grok_media.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		markLocalGatewayError(c)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}

	// 异步视频任务创建：创建前写入 video_tasks、冻结计价并按计划单位冻结余额（#435），
	// 由后台结算 worker 跟踪上游状态并结算；不再使用随请求释放的 Redis 在途预留。
	var videoTask *service.VideoTask
	videoTaskConfirmed := false
	if isVideoTaskCreateEndpoint(endpoint) {
		plan := buildVideoTaskCreatePlan(c, endpoint, requestModel, requestInfo, seedancePlan, body, quotaPlatform, platform)
		videoTask, err = h.gatewayService.PrepareVideoTaskCreate(c.Request.Context(), apiKey, subscription, subject.UserID, plan)
		if err != nil {
			switch {
			case errors.Is(err, service.ErrVideoTaskPricingMissing):
				markLocalGatewayError(c)
				h.errorResponse(c, http.StatusForbidden, "permission_error", "Video pricing is not configured for this model in the current group")
			case errors.Is(err, service.ErrVideoTaskInsufficientHold):
				status, code, message, _ := billingErrorDetails(service.ErrInsufficientBalance)
				markLocalGatewayError(c)
				h.errorResponse(c, status, code, message)
			default:
				reqLog.Error("grok_media.video_task_prepare_failed", zap.Error(err))
				h.errorResponse(c, http.StatusServiceUnavailable, "billing_service_error", "Billing service temporarily unavailable. Please retry later.")
			}
			return
		}
		defer func() {
			if !videoTaskConfirmed {
				h.gatewayService.AbortVideoTaskCreate(context.WithoutCancel(c.Request.Context()), videoTask, "create not confirmed", false)
			}
		}()
	} else {
		// 余额模式在途预留（与计费同口径估算；计费任务扣减余额缓存后才释放）。
		inflightDone, inflightErr := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription, grokMediaInflightEstimate(endpoint, routingModel, requestInfo, body, seedreamInfo))
		if inflightErr != nil {
			status, code, message, retryAfter := billingErrorDetails(inflightErr)
			markLocalGatewayError(c)
			if retryAfter > 0 {
				c.Header("Retry-After", strconv.Itoa(retryAfter))
			}
			h.errorResponse(c, status, code, message)
			return
		}
		defer inflightDone()
	}

	sessionSeed := body
	if len(sessionSeed) == 0 && strings.TrimSpace(requestID) != "" {
		sessionSeed = []byte(requestID)
	}
	sessionHash := h.gatewayService.GenerateExplicitSessionHash(c, sessionSeed)
	boundLookupAccountID := int64(0)
	var lookupTask *service.VideoTask
	if endpoint.IsVideoLookupRequest() {
		sessionHash = service.GrokMediaVideoRequestSessionHash(requestID, subject.UserID, apiKey.ID)
		lookupTask, err = h.gatewayService.LookupOwnedVideoTaskInGroup(
			c.Request.Context(), service.VideoTaskProviderForEndpoint(endpoint), requestID, subject.UserID, apiKey.ID, apiKey.GroupID,
		)
		if err != nil || lookupTask == nil || lookupTask.AccountID <= 0 || strings.TrimSpace(lookupTask.UpstreamTaskID) == "" {
			reqLog.Info("grok_media.video_lookup_task_missing", zap.Error(err))
			h.errorResponse(c, http.StatusNotFound, "not_found_error", "Video request not found")
			return
		}
		boundLookupAccountID = lookupTask.AccountID
	}
	// Grok 媒体（图片/视频生成与视频查询）按媒体倍率计费，不在 token 利润门
	// 范围内：显式豁免，防止 service 层防御性装门按文本 D 误过滤媒体请求，
	// 也防止已计费的在途视频任务因绑定账号被门排除而查询返回伪 404。
	requestCtx := service.WithOpenAIProfitControlSuppressed(c.Request.Context())
	if apiKey.Group != nil && apiKey.Group.Platform == service.PlatformComposite {
		requestCtx = service.WithResolvedTargetPlatform(service.WithoutCompositeRouteContext(requestCtx), platform)
	}
	requestCtx = service.WithVideoTask(requestCtx, lookupTask)
	if videoTask != nil {
		// 上游确认创建后、写响应前回填任务 ID 与绑定账号；写库失败时转发层回 502。
		requestCtx = service.WithVideoTaskCreatedHook(requestCtx, func(upstreamTaskID, taskKey, upstreamModel string, accountID int64) error {
			confirmCtx := context.WithoutCancel(c.Request.Context())
			var confirmErr error
			for attempt := 0; attempt < 2; attempt++ {
				if confirmErr = h.gatewayService.ConfirmVideoTaskCreated(confirmCtx, videoTask, accountID, taskKey, upstreamTaskID, upstreamModel); confirmErr == nil {
					videoTaskConfirmed = true
					return nil
				}
			}
			return confirmErr
		})
	}
	profitVetoCount := 0
	failedAccountIDs := make(map[int64]struct{})
	sameAccountRetryCount := make(map[int64]int)
	attemptBudget := newRequestAttemptBudget(h.maxUpstreamAttempts)
	var lastFailoverErr *service.UpstreamFailoverError
	var oauth429FailoverState service.OpenAIOAuth429FailoverState
	mediaEligibilityRejected := false
	switchCount := 0
	maxAccountSwitches := h.maxAccountSwitches
	if maxAccountSwitches <= 0 {
		maxAccountSwitches = 3
	}
	routingStart := time.Now()
	defer setOpsRoutingLatencyMsIfAbsent(c, routingStart)
	requiredCapability := grokMediaRequiredCapability(endpoint)
	var accountReleaseFunc func()
	releaseAccount := func() {
		if accountReleaseFunc != nil {
			accountReleaseFunc()
			accountReleaseFunc = nil
		}
	}
	defer releaseAccount()

	for {
		releaseAccount()
		if failoverClientGone(c) {
			return
		}
		var selection *service.AccountSelectionResult
		var scheduleDecision service.OpenAIAccountScheduleDecision
		if boundLookupAccountID > 0 {
			selection, scheduleDecision, err = h.gatewayService.SelectMediaVideoRequestAccount(
				requestCtx, apiKey.GroupID, sessionHash, boundLookupAccountID, routingModel, platform,
				grokMediaLookupCapability(endpoint),
			)
		} else {
			selection, scheduleDecision, err = h.gatewayService.SelectAccountWithSchedulerForCapability(
				requestCtx,
				apiKey.GroupID,
				"",
				sessionHash,
				routingModel,
				failedAccountIDs,
				service.OpenAIUpstreamTransportHTTPSSE,
				requiredCapability,
				false,
				false,
				false,
				platform,
			)
		}
		// Own an eagerly acquired slot before any rejection or eligibility probe.
		// Forwarding takes over the same once-only release after admission.
		if selection != nil && selection.Acquired {
			selection.ReleaseFunc = wrapReleaseOnDone(requestCtx, selection.ReleaseFunc)
			accountReleaseFunc = selection.ReleaseFunc
		}
		if err != nil {
			if failoverClientGone(c) {
				reqLog.Info("grok_media.account_select_aborted_client_disconnected", zap.Error(err))
				return
			}
			if boundLookupAccountID > 0 && errors.Is(err, service.ErrNoAvailableAccounts) {
				h.errorResponse(c, http.StatusNotFound, "not_found_error", "Video request not found")
				return
			}
			reqLog.Warn("grok_media.account_select_failed",
				zap.Error(err),
				zap.Int("excluded_account_count", len(failedAccountIDs)),
			)
			if endpoint.IsGenerationRequest() && errors.Is(err, service.ErrNoAvailableAccounts) &&
				((len(failedAccountIDs) == 0 && !errors.Is(err, service.ErrChannelModelRestricted)) || (mediaEligibilityRejected && lastFailoverErr == nil)) {
				markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				h.errorResponse(c, http.StatusServiceUnavailable, noAccountCode, noAccountMessage)
				return
			}
			if len(failedAccountIDs) == 0 {
				cls := classifyNoAccountSelectionErrorFromGin(c, h.gatewayService, apiKey, routingModel, requestModel, platform, err)
				if !cls.ModelNotFound {
					markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				}
				h.errorResponse(c, cls.Status, cls.ErrType, cls.Message)
				return
			}
			if lastFailoverErr != nil {
				h.handleFailoverExhausted(c, lastFailoverErr, false)
			} else {
				h.errorResponse(c, http.StatusBadGateway, "api_error", "Upstream request failed")
			}
			return
		}
		if selection == nil || selection.Account == nil {
			if endpoint.IsGenerationRequest() {
				markOpsRoutingCapacityLimited(c)
				h.errorResponse(c, http.StatusServiceUnavailable, noAccountCode, noAccountMessage)
				return
			}
			cls := classifyNoAccountErrorFromGin(c, h.gatewayService, apiKey, routingModel, requestModel, platform)
			if !cls.ModelNotFound {
				markOpsRoutingCapacityLimited(c)
			}
			h.errorResponse(c, cls.Status, cls.ErrType, cls.Message)
			return
		}
		if failoverClientGone(c) {
			return
		}
		if boundLookupAccountID > 0 && selection.Account.ID != boundLookupAccountID {
			reqLog.Warn("grok_media.video_lookup_bound_account_unavailable",
				zap.Int64("bound_account_id", boundLookupAccountID),
				zap.Int64("selected_account_id", selection.Account.ID),
			)
			h.errorResponse(c, http.StatusNotFound, "not_found_error", "Video request not found")
			return
		}

		reqLog.Debug("grok_media.account_schedule_decision",
			zap.String("layer", scheduleDecision.Layer),
			zap.Bool("sticky_session_hit", scheduleDecision.StickySessionHit),
			zap.Int("candidate_count", scheduleDecision.CandidateCount),
			zap.Int("top_k", scheduleDecision.TopK),
			zap.Int64("latency_ms", scheduleDecision.LatencyMs),
			zap.Float64("load_skew", scheduleDecision.LoadSkew),
		)

		account := selection.Account
		if endpoint.IsGenerationRequest() && !endpoint.IsSeedance() && !endpoint.IsMuseVideo() && !endpoint.IsSeedream() {
			eligible, eligibilityReason, eligibilityErr := h.ensureGrokMediaAccountEligibility(requestCtx, account)
			if !eligible {
				releaseAccount()
				mediaEligibilityRejected = true
				failedAccountIDs[account.ID] = struct{}{}
				reqLog.Warn("grok_media.account_eligibility_rejected",
					zap.Int64("account_id", account.ID),
					zap.String("reason", eligibilityReason),
					zap.Bool("probe_failed", eligibilityErr != nil),
				)
				if switchCount >= maxAccountSwitches {
					markOpsRoutingCapacityLimited(c)
					h.errorResponse(c, http.StatusServiceUnavailable, "grok_media_no_eligible_account", "No eligible Grok media accounts")
					return
				}
				switchCount++
				continue
			}
		}
		if failoverClientGone(c) {
			return
		}
		if rejectSelectedAccountIfModerated(c, account.ID, selectionReleaseFunc(selection), h.openAISecurityAuditError) {
			return
		}
		sessionHash = ensureOpenAIPoolModeSessionHash(sessionHash, account)
		setOpsSelectedAccount(c, account)

		admissionSessionHash := sessionHash
		if boundLookupAccountID > 0 {
			// Waiting must not replace the video ownership TTL with text sticky TTL.
			admissionSessionHash = ""
		}
		var slotResult openAISlotAcquireResult
		accountReleaseFunc, slotResult = h.acquireResponsesAccountSlot(c, apiKey.GroupID, admissionSessionHash, selection, false, &streamStarted, reqLog)
		if slotResult == openAISlotAcquireProfitVetoed {
			// 媒体路径已显式豁免利润门（suppress 标记），此分支仅防御性兜底，
			// 同样受否决上限约束。
			if !recordOpenAIProfitVeto(failedAccountIDs, account.ID, &profitVetoCount) {
				h.handleOpenAIProfitVetoExhausted(c, streamStarted, reqLog, profitVetoCount)
				return
			}
			continue
		}
		if slotResult != openAISlotAcquireOK {
			return
		}

		service.SetOpsLatencyMs(c, service.OpsRoutingLatencyMsKey, time.Since(routingStart).Milliseconds())
		forwardStart := time.Now()
		writerSizeBeforeForward := c.Writer.Size()
		result, err := func() (*service.OpenAIForwardResult, error) {
			defer releaseAccount()
			owner := service.VideoTaskOwner{
				GroupID:       apiKey.GroupID,
				UserID:        subject.UserID,
				APIKeyID:      apiKey.ID,
				OriginalModel: clientRequestedModel(c, requestModel),
			}
			if endpoint.IsSeedance() {
				return h.gatewayService.ForwardSeedance(requestCtx, c, account, endpoint, owner, requestID, body)
			}
			if endpoint.IsSeedream() {
				return h.gatewayService.ForwardSeedream(requestCtx, c, account, body, clientRequestedModel(c, requestModel))
			}
			if endpoint.IsMuseVideo() {
				return h.gatewayService.ForwardMuseVideo(requestCtx, c, account, endpoint, owner, requestID, body)
			}
			return h.gatewayService.ForwardGrokMedia(requestCtx, c, account, endpoint, requestID, body, contentType)
		}()

		setOpsResponseLatencyMs(c, forwardStart)

		if err != nil {
			var validationErr *service.GrokMediaInputValidationError
			if errors.As(err, &validationErr) {
				h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", validationErr.Error())
				return
			}
			var failoverErr *service.UpstreamFailoverError
			if errors.As(err, &failoverErr) {
				if failoverClientGone(c) {
					reqLog.Info("grok_media.failover_aborted_client_disconnected",
						zap.Int64("account_id", account.ID),
						zap.Int("upstream_status", failoverErr.StatusCode),
					)
					return
				}
				if failoverErr.ShouldReportAccountScheduleFailure() {
					h.gatewayService.ReportOpenAIAccountScheduleResult(account, grokMediaScheduleModel(account, routingModel, nil), false, nil)
				}
				if c.Writer.Size() != writerSizeBeforeForward {
					h.handleFailoverExhausted(c, failoverErr, true)
					return
				}
				if !failoverErr.ShouldRetryNextAccount() {
					h.handleFailoverExhausted(c, failoverErr, false)
					return
				}
				if endpoint.IsVideoLookupRequest() {
					h.handleFailoverExhausted(c, failoverErr, false)
					return
				}
				// 请求级总预算，口径同 Responses 路径（#248）。
				if !attemptBudget.Consume() {
					logAttemptBudgetExhausted(reqLog, "grok_media.upstream_attempt_budget_exhausted",
						account.ID, failoverErr.StatusCode, &attemptBudget)
					h.handleFailoverExhausted(c, failoverErr, false)
					return
				}
				if failoverErr.RetryableOnSameAccount {
					retryLimit := effectiveSameAccountRetryLimit(failoverErr, account)
					if sameAccountRetryAllowed(failoverErr, sameAccountRetryCount[account.ID], retryLimit) {
						sameAccountRetryCount[account.ID]++
						retryDelay := sameAccountRetryDelayFor(failoverErr, sameAccountRetryCount[account.ID])
						reqLog.Warn("grok_media.pool_mode_same_account_retry",
							zap.Int64("account_id", account.ID),
							zap.Int("upstream_status", failoverErr.StatusCode),
							zap.Int("retry_limit", sameAccountRetryLogLimit(failoverErr, retryLimit)),
							zap.Int("retry_count", sameAccountRetryCount[account.ID]),
							zap.Duration("retry_delay", retryDelay),
							zap.Duration("retry_budget_remaining", sameAccountRetryBudgetRemaining(failoverErr)),
						)
						select {
						case <-requestCtx.Done():
							return
						case <-time.After(retryDelay):
						}
						continue
					}
				}
				h.gatewayService.RecordOpenAIAccountSwitch()
				failedAccountIDs[account.ID] = struct{}{}
				lastFailoverErr = failoverErr
				if switchCount >= maxAccountSwitches {
					h.handleFailoverExhausted(c, failoverErr, false)
					return
				}
				switchCount++
				if h.gatewayService.ShouldStopOpenAIOAuth429Failover(account, failoverErr, switchCount, &oauth429FailoverState) {
					h.handleFailoverExhausted(c, failoverErr, false)
					return
				}
				reqLog.Warn("grok_media.upstream_failover_switching",
					zap.Int64("account_id", account.ID),
					zap.Int("upstream_status", failoverErr.StatusCode),
					zap.Int("switch_count", switchCount),
					zap.Int("max_switches", maxAccountSwitches),
				)
				continue
			}
			h.gatewayService.ReportOpenAIAccountScheduleResult(account, grokMediaScheduleModel(account, routingModel, nil), false, nil)
			if !service.IsResponseCommitted(c) && c.Writer.Size() == writerSizeBeforeForward {
				h.errorResponse(c, http.StatusBadGateway, "upstream_error", "Upstream request failed")
			}
			reqLog.Warn("grok_media.forward_failed",
				zap.Int64("account_id", account.ID),
				zap.Error(err),
			)
			return
		}

		h.gatewayService.ReportOpenAIAccountScheduleResult(account, grokMediaScheduleModel(account, routingModel, result), true, nil)
		// 异步视频生成费由后台结算 worker 结算（#435）；查询 / 下载观测到成功时只提示尽快处理。
		if lookupTask != nil && (result.VideoCount > 0 || result.VideoTaskSucceeded) {
			h.gatewayService.HintVideoTaskTerminal(requestCtx, lookupTask)
		}
		if shouldRecordGrokMediaUsage(endpoint, requestModel, result) {
			recordGrokMediaUsage(c, h, reqLog, apiKey, subject, subscription, account, result, requestModel, body, requestID)
		}
		reqLog.Debug("grok_media.request_completed",
			zap.Int64("account_id", account.ID),
			zap.Int("switch_count", switchCount),
		)
		return
	}
}

func (h *OpenAIGatewayHandler) ensureGrokMediaAccountEligibility(ctx context.Context, account *service.Account) (bool, string, error) {
	if account == nil {
		return false, "missing_account", errors.New("grok media account is required")
	}
	eligible, reason := account.GrokMediaGenerationEligibility()
	if eligible || reason != "billing_unobserved" {
		return eligible, reason, nil
	}
	if h == nil || h.grokMediaEligibilityProber == nil {
		return false, "billing_probe_unavailable", errors.New("grok media eligibility probe is not configured")
	}
	return h.grokMediaEligibilityProber.ProbeMediaEligibility(ctx, account.ID)
}

func grokMediaRequiredCapability(endpoint service.GrokMediaEndpoint) service.OpenAIEndpointCapability {
	if endpoint.IsSeedance() {
		return service.OpenAIEndpointCapabilitySeedance
	}
	if endpoint.IsSeedream() {
		return service.OpenAIEndpointCapabilitySeedreamImages
	}
	if endpoint == service.MuseVideoEndpointCreate {
		return service.OpenAIEndpointCapabilityMuseVideo
	}
	if endpoint.IsGenerationRequest() {
		return service.OpenAIEndpointCapabilityGrokMediaGeneration
	}
	return ""
}

// grokMediaLookupCapability 是绑定账号查询（状态、删除、下载）需校验的能力：Seedance
// 由 volcengine 账号承接，而 volcengine 账号不接受空能力；Grok / Muse 查询保持空值。
func grokMediaLookupCapability(endpoint service.GrokMediaEndpoint) service.OpenAIEndpointCapability {
	if endpoint.IsSeedance() {
		return service.OpenAIEndpointCapabilitySeedance
	}
	return ""
}

func grokMediaScheduleModel(account *service.Account, routingModel string, result *service.OpenAIForwardResult) string {
	if result != nil && strings.TrimSpace(result.UpstreamModel) != "" {
		return result.UpstreamModel
	}
	if account == nil {
		return strings.TrimSpace(routingModel)
	}
	return account.GetMappedModel(routingModel)
}

func isGrokVideoCreateEndpoint(endpoint service.GrokMediaEndpoint) bool {
	switch endpoint {
	case service.SeedanceEndpointCreate, service.GrokMediaEndpointVideosGenerations,
		service.GrokMediaEndpointVideosEdits,
		service.GrokMediaEndpointVideosExtensions:
		return true
	default:
		return false
	}
}

// shouldRecordGrokMediaUsage gates usage writes for immediate (image) generation.
// Async video create never bills here — status polling does on official
// status=done with video.url (docs.x.ai Video Generation).
// Status/content polls, empty model, and failed generations with zero billable
// image units never bill via this helper.
func shouldRecordGrokMediaUsage(endpoint service.GrokMediaEndpoint, requestModel string, result *service.OpenAIForwardResult) bool {
	if result == nil {
		return false
	}
	if isGrokVideoCreateEndpoint(endpoint) || endpoint.IsVideoLookupRequest() {
		return false
	}
	if !endpoint.IsGenerationRequest() || strings.TrimSpace(requestModel) == "" {
		return false
	}
	return result.ImageCount > 0
}

func recordGrokMediaUsage(
	c *gin.Context,
	h *OpenAIGatewayHandler,
	reqLog *zap.Logger,
	apiKey *service.APIKey,
	subject middleware2.AuthSubject,
	subscription *service.UserSubscription,
	account *service.Account,
	result *service.OpenAIForwardResult,
	requestModel string,
	body []byte,
	requestID string,
) {
	userAgent := c.GetHeader("User-Agent")
	clientIP := ip.GetClientIP(c)
	sessionID := service.ExtractClientSessionID(c)
	phaseLatency := phaseLatencyFromContext(c)
	payloadForHash := body
	if len(payloadForHash) == 0 && strings.TrimSpace(requestID) != "" {
		payloadForHash = []byte(requestID)
	}
	inboundEndpoint := GetInboundEndpoint(c)
	upstreamEndpoint := GetUpstreamEndpoint(c, account.Platform)
	quotaPlatform := service.QuotaPlatform(c.Request.Context(), apiKey)
	// OriginalModel 记录客户端请求的模型：composite 分组下 body 已被改写为具体模型，
	// 公开别名需从 context 取回，与其他端点的用量归因口径一致（计费不受影响：
	// BillingModelSource 为空不会触发来源覆盖）。
	channelUsageFields := service.ChannelUsageFields{
		OriginalModel:      clientRequestedModel(c, requestModel),
		ChannelMappedModel: requestModel,
	}
	requestPayloadHash := service.HashUsageRequestPayload(payloadForHash)
	// 本路径只提交生图用量（视频改由 video_tasks 服务端结算，请求路径不计费）；
	// 必提交模式保证队列满时也不丢失已产生的计费。
	h.submitMandatoryUsageRecordTask(c.Request.Context(), func(ctx context.Context) {
		if err := h.gatewayService.RecordUsage(ctx, &service.OpenAIRecordUsageInput{
			PhaseLatency:       phaseLatency,
			Result:             result,
			APIKey:             apiKey,
			User:               apiKey.User,
			Account:            account,
			Subscription:       subscription,
			InboundEndpoint:    inboundEndpoint,
			UpstreamEndpoint:   upstreamEndpoint,
			UserAgent:          userAgent,
			IPAddress:          clientIP,
			RequestPayloadHash: requestPayloadHash,
			APIKeyService:      h.apiKeyService,
			QuotaPlatform:      quotaPlatform,
			SessionID:          sessionID,
			ChannelUsageFields: channelUsageFields,
		}); err != nil {
			logger.L().With(
				zap.String("component", "handler.openai_gateway.grok_media"),
				zap.Int64("user_id", subject.UserID),
				zap.Int64("api_key_id", apiKey.ID),
				zap.Any("group_id", apiKey.GroupID),
				zap.String("model", requestModel),
				zap.Int64("account_id", account.ID),
			).Error("grok_media.record_usage_failed", zap.Error(err))
			reqLog.Debug("grok_media.record_usage_failed", zap.Error(err))
		}
	})
}

// isVideoTaskCreateEndpoint 报告端点是否创建异步视频任务（Grok / Muse / Seedance）。
func isVideoTaskCreateEndpoint(endpoint service.GrokMediaEndpoint) bool {
	return isGrokVideoCreateEndpoint(endpoint) || endpoint == service.MuseVideoEndpointCreate
}

// buildVideoTaskCreatePlan 汇总创建视频任务所需的计价参数与记账用请求快照。
func buildVideoTaskCreatePlan(
	c *gin.Context,
	endpoint service.GrokMediaEndpoint,
	requestModel string,
	info service.GrokMediaRequestInfo,
	seedancePlan service.SeedanceBillingPlan,
	body []byte,
	quotaPlatform, platform string,
) service.VideoTaskCreatePlan {
	plan := service.VideoTaskCreatePlan{
		Provider:      service.VideoTaskProviderForEndpoint(endpoint),
		Model:         requestModel,
		OriginalModel: clientRequestedModel(c, requestModel),
		BillingMode:   service.VideoTaskBillingModePerSecond,
	}
	switch plan.Provider {
	case service.VideoTaskProviderGrok:
		// xAI 官方默认 480p / 8 秒，时长 1-15 秒。
		plan.Resolution = service.NormalizeVideoBillingResolutionOrDefault(info.Resolution)
		plan.DurationSeconds = service.NormalizeVideoBillingDurationSecondsOrDefault(info.DurationSeconds)
		plan.DurationMaxSeconds = service.VideoBillingMaxDurationSeconds
	case service.VideoTaskProviderMuseVideo:
		plan.Resolution = info.Resolution
		plan.DurationSeconds = info.DurationSeconds
		plan.DurationMaxSeconds = service.MuseVideoAbsoluteMaxDurationSeconds()
	case service.VideoTaskProviderSeedance:
		plan.DurationMaxSeconds = service.SeedanceMaxBillingDurationSeconds
		if seedancePlan.PerSecond {
			plan.Resolution = seedancePlan.Resolution
			plan.DurationSeconds = seedancePlan.DurationSeconds
		} else {
			plan.BillingMode = service.VideoTaskBillingModeToken
			plan.Resolution, plan.DurationSeconds = service.SeedanceRequestedResolutionAndDuration(body)
			plan.HoldTokenEstimate = service.EstimateSeedanceTokenUpperBound(plan.Resolution, plan.DurationSeconds)
		}
	}
	payloadHash := service.HashUsageRequestPayload(body)
	ingressHost, ingressNode := ingressSourceFromGin(c)
	plan.RequestSnapshot = map[string]any{
		"user_agent":           c.GetHeader("User-Agent"),
		"ip":                   ip.GetClientIP(c),
		"session_id":           service.ExtractClientSessionID(c),
		"agent_id":             service.ExtractClientAgentID(c),
		"inbound_endpoint":     GetInboundEndpoint(c),
		"upstream_endpoint":    GetUpstreamEndpoint(c, platform),
		"quota_platform":       quotaPlatform,
		"request_payload_hash": payloadHash,
		"ingress_host":         ingressHost,
		"ingress_node":         ingressNode,
	}
	return plan
}
