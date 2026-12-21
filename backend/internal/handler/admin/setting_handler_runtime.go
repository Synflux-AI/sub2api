package admin

import (
	"errors"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"

	"github.com/gin-gonic/gin"
)

// GetAdminAPIKey 获取管理员 API Key 状态
// GET /api/v1/admin/settings/admin-api-key
func (h *SettingHandler) GetAdminAPIKey(c *gin.Context) {
	if !requireAdminKeyJWT(c) {
		return
	}
	maskedKey, exists, err := h.settingService.GetAdminAPIKeyStatus(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, gin.H{
		"exists":     exists,
		"masked_key": maskedKey,
	})
}

// RegenerateAdminAPIKey 轮换已存在的旧版管理员 API Key
// POST /api/v1/admin/settings/admin-api-key/regenerate
func (h *SettingHandler) RegenerateAdminAPIKey(c *gin.Context) {
	if !requireAdminKeyJWT(c) {
		return
	}
	_, exists, err := h.settingService.GetAdminAPIKeyStatus(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if !exists {
		response.Error(c, 403, "旧版密钥已停止新建，请创建权限管理密钥")
		return
	}
	key, err := h.settingService.GenerateAdminAPIKey(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, gin.H{
		"key": key, // 完整 key 只在生成时返回一次
	})
}

// DeleteAdminAPIKey 删除管理员 API Key
// DELETE /api/v1/admin/settings/admin-api-key
func (h *SettingHandler) DeleteAdminAPIKey(c *gin.Context) {
	if !requireAdminKeyJWT(c) {
		return
	}
	if err := h.settingService.DeleteAdminAPIKey(c.Request.Context()); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, gin.H{"message": "Admin API key deleted"})
}

// GetOverloadCooldownSettings 获取529过载冷却配置
// GET /api/v1/admin/settings/overload-cooldown
func (h *SettingHandler) GetOverloadCooldownSettings(c *gin.Context) {
	settings, err := h.settingService.GetOverloadCooldownSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, dto.OverloadCooldownSettings{
		Enabled:         settings.Enabled,
		CooldownMinutes: settings.CooldownMinutes,
	})
}

// UpdateOverloadCooldownSettingsRequest 更新529过载冷却配置请求
type UpdateOverloadCooldownSettingsRequest struct {
	Enabled         bool `json:"enabled"`
	CooldownMinutes int  `json:"cooldown_minutes"`
}

// UpdateOverloadCooldownSettings 更新529过载冷却配置
// PUT /api/v1/admin/settings/overload-cooldown
func (h *SettingHandler) UpdateOverloadCooldownSettings(c *gin.Context) {
	var req UpdateOverloadCooldownSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	settings := &service.OverloadCooldownSettings{
		Enabled:         req.Enabled,
		CooldownMinutes: req.CooldownMinutes,
	}

	if err := h.settingService.SetOverloadCooldownSettings(c.Request.Context(), settings); err != nil {
		response.BadRequest(c, err.Error())
		return
	}

	updatedSettings, err := h.settingService.GetOverloadCooldownSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, dto.OverloadCooldownSettings{
		Enabled:         updatedSettings.Enabled,
		CooldownMinutes: updatedSettings.CooldownMinutes,
	})
}

// GetRateLimit429CooldownSettings 获取429默认回避配置
// GET /api/v1/admin/settings/rate-limit-429-cooldown
func (h *SettingHandler) GetRateLimit429CooldownSettings(c *gin.Context) {
	settings, err := h.settingService.GetRateLimit429CooldownSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, dto.RateLimit429CooldownSettings{
		Enabled:         settings.Enabled,
		CooldownSeconds: settings.CooldownSeconds,
	})
}

// UpdateRateLimit429CooldownSettingsRequest 更新429默认回避配置请求
type UpdateRateLimit429CooldownSettingsRequest struct {
	Enabled         bool `json:"enabled"`
	CooldownSeconds int  `json:"cooldown_seconds"`
}

// UpdateRateLimit429CooldownSettings 更新429默认回避配置
// PUT /api/v1/admin/settings/rate-limit-429-cooldown
func (h *SettingHandler) UpdateRateLimit429CooldownSettings(c *gin.Context) {
	var req UpdateRateLimit429CooldownSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	settings := &service.RateLimit429CooldownSettings{
		Enabled:         req.Enabled,
		CooldownSeconds: req.CooldownSeconds,
	}

	if err := h.settingService.SetRateLimit429CooldownSettings(c.Request.Context(), settings); err != nil {
		response.BadRequest(c, err.Error())
		return
	}

	updatedSettings, err := h.settingService.GetRateLimit429CooldownSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, dto.RateLimit429CooldownSettings{
		Enabled:         updatedSettings.Enabled,
		CooldownSeconds: updatedSettings.CooldownSeconds,
	})
}

// GetDisableTempUnschedSettings 获取"禁止临时停止调度"开关
// GET /api/v1/admin/settings/disable-temp-unsched
func (h *SettingHandler) GetDisableTempUnschedSettings(c *gin.Context) {
	disabled, err := h.settingService.GetDisableTempUnschedulable(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, dto.DisableTempUnschedSettings{Enabled: disabled})
}

// UpdateDisableTempUnschedSettingsRequest 更新"禁止临时停止调度"开关请求
type UpdateDisableTempUnschedSettingsRequest struct {
	Enabled bool `json:"enabled"`
}

// UpdateDisableTempUnschedSettings 更新"禁止临时停止调度"开关
// PUT /api/v1/admin/settings/disable-temp-unsched
func (h *SettingHandler) UpdateDisableTempUnschedSettings(c *gin.Context) {
	var req UpdateDisableTempUnschedSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	if err := h.settingService.SetDisableTempUnschedulable(c.Request.Context(), req.Enabled); err != nil {
		response.BadRequest(c, err.Error())
		return
	}

	updated, err := h.settingService.GetDisableTempUnschedulable(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, dto.DisableTempUnschedSettings{Enabled: updated})
}

func (h *SettingHandler) GetOpenAIImagesOAuthUnavailableCooldownSettings(c *gin.Context) {
	settings, err := h.settingService.GetOpenAIImagesOAuthUnavailableCooldownSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, dto.OpenAIImagesOAuthUnavailableCooldownSettings{CooldownMinutes: settings.CooldownMinutes})
}

type UpdateOpenAIImagesOAuthUnavailableCooldownSettingsRequest struct {
	CooldownMinutes int `json:"cooldown_minutes"`
}

func (h *SettingHandler) UpdateOpenAIImagesOAuthUnavailableCooldownSettings(c *gin.Context) {
	var req UpdateOpenAIImagesOAuthUnavailableCooldownSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	settings := &service.OpenAIImagesOAuthUnavailableCooldownSettings{CooldownMinutes: req.CooldownMinutes}
	if err := h.settingService.SetOpenAIImagesOAuthUnavailableCooldownSettings(c.Request.Context(), settings); err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	response.Success(c, dto.OpenAIImagesOAuthUnavailableCooldownSettings{CooldownMinutes: settings.CooldownMinutes})
}

func toDTOOpenAIOAuthOverloadQuarantineSettings(settings *service.OpenAIOAuthOverloadQuarantineSettings) dto.OpenAIOAuthOverloadQuarantineSettings {
	if settings == nil {
		settings = service.DefaultOpenAIOAuthOverloadQuarantineSettings()
	}
	patterns := append([]string(nil), settings.ExcludeModelPatterns...)
	if patterns == nil {
		patterns = []string{}
	}
	return dto.OpenAIOAuthOverloadQuarantineSettings{
		OAuthSameAccountRetryMax:      settings.OAuthSameAccountRetryMax,
		FeedStickyEscape:              settings.FeedStickyEscape,
		IncludeRouteRateLimitExceeded: settings.IncludeRouteRateLimitExceeded,
		Enabled:                       settings.Enabled,
		WindowSeconds:                 settings.WindowSeconds,
		MinSamples:                    settings.MinSamples,
		OverloadRateThreshold:         settings.OverloadRateThreshold,
		ConsecutiveOverloadLimit:      settings.ConsecutiveOverloadLimit,
		ExcludeModelPatterns:          patterns,
		QuarantineHours:               settings.QuarantineHours,
		Action:                        settings.Action,
		NotifyLarkEnabled:             settings.NotifyLarkEnabled,
		NotifyLarkWebhookURL:          service.MaskLarkWebhookURL(settings.NotifyLarkWebhookURL),
		NotifyLarkWebhookConfigured:   strings.TrimSpace(settings.NotifyLarkWebhookURL) != "",
		AlertCooldownMinutes:          settings.AlertCooldownMinutes,
	}
}

// GetOpenAIOAuthOverloadQuarantineSettings 获取 OpenAI OAuth 过载重试与滑窗熔断配置
// GET /api/v1/admin/settings/openai-oauth-overload-quarantine
func (h *SettingHandler) GetOpenAIOAuthOverloadQuarantineSettings(c *gin.Context) {
	settings, err := h.settingService.GetOpenAIOAuthOverloadQuarantineSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, toDTOOpenAIOAuthOverloadQuarantineSettings(settings))
}

// UpdateOpenAIOAuthOverloadQuarantineSettingsRequest 更新 OpenAI OAuth 过载重试与滑窗熔断配置请求
type UpdateOpenAIOAuthOverloadQuarantineSettingsRequest struct {
	OAuthSameAccountRetryMax      *int      `json:"oauth_same_account_retry_max"`
	FeedStickyEscape              *bool     `json:"feed_sticky_escape"`
	IncludeRouteRateLimitExceeded *bool     `json:"include_route_rate_limit_exceeded"`
	Enabled                       *bool     `json:"enabled"`
	WindowSeconds                 *int      `json:"window_seconds"`
	MinSamples                    *int      `json:"min_samples"`
	OverloadRateThreshold         *float64  `json:"overload_rate_threshold"`
	ConsecutiveOverloadLimit      *int      `json:"consecutive_overload_limit"`
	ExcludeModelPatterns          *[]string `json:"exclude_model_patterns"`
	QuarantineHours               *int      `json:"quarantine_hours"`
	Action                        *string   `json:"action"`
	NotifyLarkEnabled             *bool     `json:"notify_lark_enabled"`
	NotifyLarkWebhookURL          *string   `json:"notify_lark_webhook_url"`
	AlertCooldownMinutes          *int      `json:"alert_cooldown_minutes"`
}

// UpdateOpenAIOAuthOverloadQuarantineSettings 更新 OpenAI OAuth 过载重试与滑窗熔断配置
// PUT /api/v1/admin/settings/openai-oauth-overload-quarantine
func (h *SettingHandler) UpdateOpenAIOAuthOverloadQuarantineSettings(c *gin.Context) {
	var req UpdateOpenAIOAuthOverloadQuarantineSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	current, err := h.settingService.GetOpenAIOAuthOverloadQuarantineSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	settings := *current
	settings.ExcludeModelPatterns = append([]string(nil), current.ExcludeModelPatterns...)

	if req.OAuthSameAccountRetryMax != nil {
		settings.OAuthSameAccountRetryMax = *req.OAuthSameAccountRetryMax
	}
	if req.FeedStickyEscape != nil {
		settings.FeedStickyEscape = *req.FeedStickyEscape
	}
	if req.IncludeRouteRateLimitExceeded != nil {
		settings.IncludeRouteRateLimitExceeded = *req.IncludeRouteRateLimitExceeded
	}
	if req.Enabled != nil {
		settings.Enabled = *req.Enabled
	}
	if req.WindowSeconds != nil {
		settings.WindowSeconds = *req.WindowSeconds
	}
	if req.MinSamples != nil {
		settings.MinSamples = *req.MinSamples
	}
	if req.OverloadRateThreshold != nil {
		settings.OverloadRateThreshold = *req.OverloadRateThreshold
	}
	if req.ConsecutiveOverloadLimit != nil {
		settings.ConsecutiveOverloadLimit = *req.ConsecutiveOverloadLimit
	}
	if req.ExcludeModelPatterns != nil {
		settings.ExcludeModelPatterns = append([]string(nil), (*req.ExcludeModelPatterns)...)
	}
	if req.QuarantineHours != nil {
		settings.QuarantineHours = *req.QuarantineHours
	}
	if req.Action != nil {
		settings.Action = *req.Action
	}
	if req.NotifyLarkEnabled != nil {
		settings.NotifyLarkEnabled = *req.NotifyLarkEnabled
	}
	if req.NotifyLarkWebhookURL != nil {
		settings.NotifyLarkWebhookURL = *req.NotifyLarkWebhookURL
	}
	if req.AlertCooldownMinutes != nil {
		settings.AlertCooldownMinutes = *req.AlertCooldownMinutes
	}

	if err := h.settingService.SetOpenAIOAuthOverloadQuarantineSettings(c.Request.Context(), &settings); err != nil {
		if errors.Is(err, service.ErrOpenAIOAuthOverloadQuarantineSettingsInvalid) {
			response.BadRequest(c, err.Error())
			return
		}
		response.ErrorFrom(c, err)
		return
	}

	updated, err := h.settingService.GetOpenAIOAuthOverloadQuarantineSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, toDTOOpenAIOAuthOverloadQuarantineSettings(updated))
}

// GetPanelRateLimitSettings 获取面板 API 限流配置
// GET /api/v1/admin/settings/panel-rate-limit
func (h *SettingHandler) GetPanelRateLimitSettings(c *gin.Context) {
	settings, err := h.settingService.GetPanelRateLimitSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, dto.PanelRateLimitSettings{
		Enabled:     settings.Enabled,
		UserRPM:     settings.UserRPM,
		HeavyRPM:    settings.HeavyRPM,
		ExemptAdmin: settings.ExemptAdmin,
		PublicIPRPM: settings.PublicIPRPM,
		OpenAPIRPM:  settings.OpenAPIRPM,
	})
}

// UpdatePanelRateLimitSettingsRequest 更新面板 API 限流配置请求
type UpdatePanelRateLimitSettingsRequest struct {
	Enabled     bool `json:"enabled"`
	UserRPM     int  `json:"user_rpm"`
	HeavyRPM    int  `json:"heavy_rpm"`
	ExemptAdmin bool `json:"exempt_admin"`
	PublicIPRPM int  `json:"public_ip_rpm"`
	// OpenAPIRPM 用指针（不同于以上字段）：这是整个 payload 全量替换语义下新增
	// 的字段，旧客户端仍会 PUT 只含前 5 个字段的 payload；若用非指针 int，
	// 缺省的零值会被当作显式的 0（=不限流）写入，静默关掉这一档限流。
	// nil 时保留当前已存储的值，非 nil 时才按新值走既有校验。
	OpenAPIRPM *int `json:"open_api_rpm"`
}

// UpdatePanelRateLimitSettings 更新面板 API 限流配置
// PUT /api/v1/admin/settings/panel-rate-limit
func (h *SettingHandler) UpdatePanelRateLimitSettings(c *gin.Context) {
	var req UpdatePanelRateLimitSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	// 先读当前值作为基线，再用请求覆盖：OpenAPIRPM 为 nil 时保留基线里的值，
	// 避免旧客户端的 5 字段 payload 把新字段静默清零。
	current, err := h.settingService.GetPanelRateLimitSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	openAPIRPM := current.OpenAPIRPM
	if req.OpenAPIRPM != nil {
		openAPIRPM = *req.OpenAPIRPM
	}

	settings := &service.PanelRateLimitSettings{
		Enabled:     req.Enabled,
		UserRPM:     req.UserRPM,
		HeavyRPM:    req.HeavyRPM,
		ExemptAdmin: req.ExemptAdmin,
		PublicIPRPM: req.PublicIPRPM,
		OpenAPIRPM:  openAPIRPM,
	}

	if err := h.settingService.SetPanelRateLimitSettings(c.Request.Context(), settings); err != nil {
		response.BadRequest(c, err.Error())
		return
	}

	updatedSettings, err := h.settingService.GetPanelRateLimitSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, dto.PanelRateLimitSettings{
		Enabled:     updatedSettings.Enabled,
		UserRPM:     updatedSettings.UserRPM,
		HeavyRPM:    updatedSettings.HeavyRPM,
		ExemptAdmin: updatedSettings.ExemptAdmin,
		PublicIPRPM: updatedSettings.PublicIPRPM,
		OpenAPIRPM:  updatedSettings.OpenAPIRPM,
	})
}

// GetStreamTimeoutSettings 获取流超时处理配置
// GET /api/v1/admin/settings/stream-timeout
func (h *SettingHandler) GetStreamTimeoutSettings(c *gin.Context) {
	settings, err := h.settingService.GetStreamTimeoutSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, dto.StreamTimeoutSettings{
		Enabled:                settings.Enabled,
		Action:                 settings.Action,
		TempUnschedMinutes:     settings.TempUnschedMinutes,
		ThresholdCount:         settings.ThresholdCount,
		ThresholdWindowMinutes: settings.ThresholdWindowMinutes,
	})
}

// GetRectifierSettings 获取请求整流器配置
// GET /api/v1/admin/settings/rectifier
func (h *SettingHandler) GetRectifierSettings(c *gin.Context) {
	settings, err := h.settingService.GetRectifierSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, dto.RectifierSettings{
		Enabled:                        settings.Enabled,
		ThinkingSignatureEnabled:       settings.ThinkingSignatureEnabled,
		ThinkingBudgetEnabled:          settings.ThinkingBudgetEnabled,
		APIKeySignatureEnabled:         settings.APIKeySignatureEnabled,
		APIKeySignatureFailoverEnabled: settings.APIKeySignatureFailoverEnabled,
	})
}

// UpdateRectifierSettingsRequest 更新整流器配置请求
type UpdateRectifierSettingsRequest struct {
	Enabled                  bool `json:"enabled"`
	ThinkingSignatureEnabled bool `json:"thinking_signature_enabled"`
	ThinkingBudgetEnabled    bool `json:"thinking_budget_enabled"`
	APIKeySignatureEnabled   bool `json:"apikey_signature_enabled"`

	APIKeySignatureFailoverEnabled bool `json:"apikey_signature_failover_enabled"`
}

// UpdateRectifierSettings 更新请求整流器配置
// PUT /api/v1/admin/settings/rectifier
func (h *SettingHandler) UpdateRectifierSettings(c *gin.Context) {
	var req UpdateRectifierSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	settings := &service.RectifierSettings{
		Enabled:                        req.Enabled,
		ThinkingSignatureEnabled:       req.ThinkingSignatureEnabled,
		ThinkingBudgetEnabled:          req.ThinkingBudgetEnabled,
		APIKeySignatureEnabled:         req.APIKeySignatureEnabled,
		APIKeySignatureFailoverEnabled: req.APIKeySignatureFailoverEnabled,
	}

	if err := h.settingService.SetRectifierSettings(c.Request.Context(), settings); err != nil {
		response.BadRequest(c, err.Error())
		return
	}

	// 重新获取设置返回
	updatedSettings, err := h.settingService.GetRectifierSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, dto.RectifierSettings{
		Enabled:                        updatedSettings.Enabled,
		ThinkingSignatureEnabled:       updatedSettings.ThinkingSignatureEnabled,
		ThinkingBudgetEnabled:          updatedSettings.ThinkingBudgetEnabled,
		APIKeySignatureEnabled:         updatedSettings.APIKeySignatureEnabled,
		APIKeySignatureFailoverEnabled: updatedSettings.APIKeySignatureFailoverEnabled,
	})
}

func toDTOErrorHandlingRules(rules []service.ErrorHandlingRule) []dto.ErrorHandlingRule {
	out := make([]dto.ErrorHandlingRule, len(rules))
	for i, rule := range rules {
		out[i] = dto.ErrorHandlingRule{
			ID: rule.ID, Name: rule.Name, Enabled: rule.Enabled, Priority: rule.Priority,
			StatusCodes: rule.StatusCodes, Keywords: rule.Keywords,
			Action: rule.Action, RetryCount: rule.RetryCount, ExhaustedAction: rule.ExhaustedAction,
			Platforms: rule.Platforms, MaxUpstreamLatencyMs: rule.MaxUpstreamLatencyMs,
		}
	}
	return out
}

// GetErrorHandlingRuleSettings returns the API Key error handling rules.
func (h *SettingHandler) GetErrorHandlingRuleSettings(c *gin.Context) {
	settings, err := h.settingService.GetErrorHandlingRuleSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, dto.ErrorHandlingRuleSettings{
		Enabled: settings.Enabled, DefaultRetryCount: settings.DefaultRetryCount,
		Rules: toDTOErrorHandlingRules(settings.Rules),
	})
}

type UpdateErrorHandlingRuleSettingsRequest struct {
	Enabled           bool                    `json:"enabled"`
	DefaultRetryCount int                     `json:"default_retry_count"`
	Rules             []dto.ErrorHandlingRule `json:"rules"`
}

// UpdateErrorHandlingRuleSettings validates and persists the API Key error handling rules.
func (h *SettingHandler) UpdateErrorHandlingRuleSettings(c *gin.Context) {
	var req UpdateErrorHandlingRuleSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	rules := make([]service.ErrorHandlingRule, len(req.Rules))
	for i, rule := range req.Rules {
		id := strings.TrimSpace(rule.ID)
		if id == "" {
			id = uuid.New().String()
		}
		keywords := make([]string, 0, len(rule.Keywords))
		for _, keyword := range rule.Keywords {
			if keyword = strings.TrimSpace(keyword); keyword != "" {
				keywords = append(keywords, keyword)
			}
		}
		rules[i] = service.ErrorHandlingRule{
			ID: id, Name: strings.TrimSpace(rule.Name), Enabled: rule.Enabled, Priority: rule.Priority,
			StatusCodes: rule.StatusCodes, Keywords: keywords,
			Action: rule.Action, RetryCount: rule.RetryCount, ExhaustedAction: rule.ExhaustedAction,
			Platforms: rule.Platforms, MaxUpstreamLatencyMs: rule.MaxUpstreamLatencyMs,
		}
	}

	settings := &service.ErrorHandlingRuleSettings{
		Enabled: req.Enabled, DefaultRetryCount: req.DefaultRetryCount, Rules: rules,
	}
	if err := h.settingService.SetErrorHandlingRuleSettings(c.Request.Context(), settings); err != nil {
		// 只有「管理员填错了」才是 400，且保留可读的规则定位信息；仓储写入失败等
		// 服务端故障走 ErrorFrom，返回 5xx 且不把内部错误文本回显给客户端。
		if errors.Is(err, service.ErrErrorHandlingRuleSettingsInvalid) {
			response.BadRequest(c, err.Error())
			return
		}
		response.ErrorFrom(c, err)
		return
	}
	updated, err := h.settingService.GetErrorHandlingRuleSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, dto.ErrorHandlingRuleSettings{
		Enabled: updated.Enabled, DefaultRetryCount: updated.DefaultRetryCount,
		Rules: toDTOErrorHandlingRules(updated.Rules),
	})
}

// GetBetaPolicySettings 获取 Beta 策略配置
// GET /api/v1/admin/settings/beta-policy
func (h *SettingHandler) GetBetaPolicySettings(c *gin.Context) {
	settings, err := h.settingService.GetBetaPolicySettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	rules := make([]dto.BetaPolicyRule, len(settings.Rules))
	for i, r := range settings.Rules {
		rules[i] = dto.BetaPolicyRule(r)
	}
	response.Success(c, dto.BetaPolicySettings{Rules: rules})
}

// UpdateBetaPolicySettingsRequest 更新 Beta 策略配置请求
type UpdateBetaPolicySettingsRequest struct {
	Rules []dto.BetaPolicyRule `json:"rules"`
}

// UpdateBetaPolicySettings 更新 Beta 策略配置
// PUT /api/v1/admin/settings/beta-policy
func (h *SettingHandler) UpdateBetaPolicySettings(c *gin.Context) {
	var req UpdateBetaPolicySettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	rules := make([]service.BetaPolicyRule, len(req.Rules))
	for i, r := range req.Rules {
		rules[i] = service.BetaPolicyRule(r)
	}

	settings := &service.BetaPolicySettings{Rules: rules}
	if err := h.settingService.SetBetaPolicySettings(c.Request.Context(), settings); err != nil {
		response.BadRequest(c, err.Error())
		return
	}

	// Re-fetch to return updated settings
	updated, err := h.settingService.GetBetaPolicySettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	outRules := make([]dto.BetaPolicyRule, len(updated.Rules))
	for i, r := range updated.Rules {
		outRules[i] = dto.BetaPolicyRule(r)
	}
	response.Success(c, dto.BetaPolicySettings{Rules: outRules})
}

// UpdateStreamTimeoutSettingsRequest 更新流超时配置请求
type UpdateStreamTimeoutSettingsRequest struct {
	Enabled                bool   `json:"enabled"`
	Action                 string `json:"action"`
	TempUnschedMinutes     int    `json:"temp_unsched_minutes"`
	ThresholdCount         int    `json:"threshold_count"`
	ThresholdWindowMinutes int    `json:"threshold_window_minutes"`
}

// UpdateStreamTimeoutSettings 更新流超时处理配置
// PUT /api/v1/admin/settings/stream-timeout
func (h *SettingHandler) UpdateStreamTimeoutSettings(c *gin.Context) {
	var req UpdateStreamTimeoutSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	settings := &service.StreamTimeoutSettings{
		Enabled:                req.Enabled,
		Action:                 req.Action,
		TempUnschedMinutes:     req.TempUnschedMinutes,
		ThresholdCount:         req.ThresholdCount,
		ThresholdWindowMinutes: req.ThresholdWindowMinutes,
	}

	if err := h.settingService.SetStreamTimeoutSettings(c.Request.Context(), settings); err != nil {
		response.BadRequest(c, err.Error())
		return
	}

	// 重新获取设置返回
	updatedSettings, err := h.settingService.GetStreamTimeoutSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, dto.StreamTimeoutSettings{
		Enabled:                updatedSettings.Enabled,
		Action:                 updatedSettings.Action,
		TempUnschedMinutes:     updatedSettings.TempUnschedMinutes,
		ThresholdCount:         updatedSettings.ThresholdCount,
		ThresholdWindowMinutes: updatedSettings.ThresholdWindowMinutes,
	})
}

// GetWebSearchEmulationConfig 获取 Web Search 模拟配置
// GET /api/v1/admin/settings/web-search-emulation
func (h *SettingHandler) GetWebSearchEmulationConfig(c *gin.Context) {
	cfg, err := h.settingService.GetWebSearchEmulationConfig(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, service.PopulateWebSearchUsage(c.Request.Context(), cfg))
}

// UpdateWebSearchEmulationConfig 更新 Web Search 模拟配置
// PUT /api/v1/admin/settings/web-search-emulation
func (h *SettingHandler) UpdateWebSearchEmulationConfig(c *gin.Context) {
	var cfg service.WebSearchEmulationConfig
	if err := c.ShouldBindJSON(&cfg); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	if err := h.settingService.SaveWebSearchEmulationConfig(c.Request.Context(), &cfg); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	// Re-read (with sanitized api keys) to return current state
	updated, err := h.settingService.GetWebSearchEmulationConfig(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, service.PopulateWebSearchUsage(c.Request.Context(), updated))
}

// ResetWebSearchUsage 重置指定 provider 的配额用量
// POST /api/v1/admin/settings/web-search-emulation/reset-usage
func (h *SettingHandler) ResetWebSearchUsage(c *gin.Context) {
	var req struct {
		ProviderType string `json:"provider_type"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if req.ProviderType == "" {
		response.BadRequest(c, "provider_type is required")
		return
	}
	if err := service.ResetWebSearchUsage(c.Request.Context(), req.ProviderType); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, nil)
}

// TestWebSearchEmulation 测试 Web Search 搜索
// POST /api/v1/admin/settings/web-search-emulation/test
func (h *SettingHandler) TestWebSearchEmulation(c *gin.Context) {
	var req struct {
		Query string `json:"query"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Query) == "" {
		req.Query = "搜索今年世界大事件"
	}

	result, err := service.TestWebSearch(c.Request.Context(), req.Query)
	if err != nil {
		// Like the SMTP test, return the cause so the admin can fix the provider config.
		response.BadRequest(c, "Web search test failed: "+err.Error())
		return
	}
	response.Success(c, result)
}
