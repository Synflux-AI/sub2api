package admin

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type ContentModerationHandler struct {
	service *service.ContentModerationService
}

func NewContentModerationHandler(svc *service.ContentModerationService) *ContentModerationHandler {
	return &ContentModerationHandler{service: svc}
}

type contentModerationConfigRequest struct {
	Engine        *string                                               `json:"engine"`
	EngineConfigs map[string]service.UpdateContentModerationEngineInput `json:"engine_configs"`
	Enabled       *bool                                                 `json:"enabled"`
	Mode          *string                                               `json:"mode"`
	BaseURL       *string                                               `json:"base_url"`
	Model         *string                                               `json:"model"`

	SessionCooldownEnabled      *bool   `json:"session_cooldown_enabled"`
	SessionCooldownTTLSeconds   *int    `json:"session_cooldown_ttl_seconds"`
	MultiKeyEscalationThreshold *int    `json:"multi_key_escalation_threshold"`
	SevereBanThreshold          *int    `json:"severe_ban_threshold"`
	BurstBanThreshold           *int    `json:"burst_ban_threshold"`
	BurstWindowMinutes          *int    `json:"burst_window_minutes"`
	BanScope                    *string `json:"ban_scope"`

	// 审计请求使用的代理服务器：null 不修改；0 清除（直连）；>0 指定代理。
	ProxyID              *int64                                `json:"proxy_id"`
	APIKey               *string                               `json:"api_key"`
	APIKeys              *[]string                             `json:"api_keys"`
	APIKeysMode          string                                `json:"api_keys_mode"`
	DeleteAPIKeyHashes   *[]string                             `json:"delete_api_key_hashes"`
	ClearAPIKey          bool                                  `json:"clear_api_key"`
	TimeoutMS            *int                                  `json:"timeout_ms"`
	SampleRate           *int                                  `json:"sample_rate"`
	AllGroups            *bool                                 `json:"all_groups"`
	GroupIDs             *[]int64                              `json:"group_ids"`
	ScopeRules           *[]service.ContentModerationScopeRule `json:"scope_rules"`
	ExcludedUserIDs      *[]int64                              `json:"excluded_user_ids"`
	ExcludedAccountIDs   *[]int64                              `json:"excluded_account_ids"`
	RecordNonHits        *bool                                 `json:"record_non_hits"`
	Thresholds           *map[string]float64                   `json:"thresholds"`
	WorkerCount          *int                                  `json:"worker_count"`
	QueueSize            *int                                  `json:"queue_size"`
	BlockStatus          *int                                  `json:"block_status"`
	BlockMessage         *string                               `json:"block_message"`
	EmailOnHit           *bool                                 `json:"email_on_hit"`
	EmailOnAutoBan       *bool                                 `json:"email_on_auto_ban"`
	EmailCooldownMinutes *int                                  `json:"email_cooldown_minutes"`
	EmailDailyLimit      *int                                  `json:"email_daily_limit"`
	AutoBanEnabled       *bool                                 `json:"auto_ban_enabled"`
	BanThreshold         *int                                  `json:"ban_threshold"`
	ViolationWindowHours *int                                  `json:"violation_window_hours"`
	// cyber_policy 命中是否排除出自动封号计数；前端 RiskControlView 已发送该字段，
	// service.UpdateContentModerationConfigInput 已支持，此前 handler 层缺透传导致开关静默失效。
	CyberPolicyExcludeFromBanCount *bool                                 `json:"cyber_policy_exclude_from_ban_count"`
	RetryCount                     *int                                  `json:"retry_count"`
	HitRetentionDays               *int                                  `json:"hit_retention_days"`
	NonHitRetentionDays            *int                                  `json:"non_hit_retention_days"`
	PreHashCheckEnabled            *bool                                 `json:"pre_hash_check_enabled"`
	BlockedKeywords                *[]string                             `json:"blocked_keywords"`
	KeywordBlockingMode            *string                               `json:"keyword_blocking_mode"`
	UserFilter                     *service.ContentModerationUserFilter  `json:"user_filter"`
	ModelFilter                    *service.ContentModerationModelFilter `json:"model_filter"`
}

type contentModerationAPIKeyTestRequest struct {
	Engine            string                                 `json:"engine"`
	Thresholds        *map[string]float64                    `json:"thresholds"`
	APIKeys           []string                               `json:"api_keys"`
	BaseURL           string                                 `json:"base_url"`
	Model             string                                 `json:"model"`
	TimeoutMS         int                                    `json:"timeout_ms"`
	ProxyID           *int64                                 `json:"proxy_id"`
	Prompt            string                                 `json:"prompt"`
	Images            []string                               `json:"images"`
	RuleOverride      *service.ContentModerationRuleOverride `json:"rule_override"`
	CompareWithActive bool                                   `json:"compare_with_active"`
}

type createContentModerationRuleVersionRequest struct {
	Engine             string            `json:"engine"`
	VersionCode        string            `json:"version_code"`
	CommonPrefix       string            `json:"common_prefix"`
	Rules              map[string]string `json:"rules"`
	EnabledCategories  []string          `json:"enabled_categories"`
	Note               string            `json:"note"`
	Activate           *bool             `json:"activate"`
	ClearFlaggedHashes bool              `json:"clear_flagged_hashes"`
}

type activateContentModerationRuleVersionRequest struct {
	Engine             string `json:"engine"`
	ClearFlaggedHashes bool   `json:"clear_flagged_hashes"`
}

type contentModerationHashRequest struct {
	InputHash string `json:"input_hash"`
}

func (h *ContentModerationHandler) GetConfig(c *gin.Context) {
	cfg, err := h.service.GetConfig(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, cfg)
}

func (h *ContentModerationHandler) UpdateConfig(c *gin.Context) {
	var req contentModerationConfigRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	cfg, err := h.service.UpdateConfig(c.Request.Context(), service.UpdateContentModerationConfigInput{
		Engine: req.Engine, EngineConfigs: req.EngineConfigs,
		Enabled:                        req.Enabled,
		Mode:                           req.Mode,
		BaseURL:                        req.BaseURL,
		Model:                          req.Model,
		ProxyID:                        req.ProxyID,
		APIKey:                         req.APIKey,
		APIKeys:                        req.APIKeys,
		APIKeysMode:                    req.APIKeysMode,
		DeleteAPIKeyHashes:             req.DeleteAPIKeyHashes,
		ClearAPIKey:                    req.ClearAPIKey,
		TimeoutMS:                      req.TimeoutMS,
		SampleRate:                     req.SampleRate,
		AllGroups:                      req.AllGroups,
		GroupIDs:                       req.GroupIDs,
		ScopeRules:                     req.ScopeRules,
		ExcludedUserIDs:                req.ExcludedUserIDs,
		ExcludedAccountIDs:             req.ExcludedAccountIDs,
		RecordNonHits:                  req.RecordNonHits,
		Thresholds:                     req.Thresholds,
		WorkerCount:                    req.WorkerCount,
		QueueSize:                      req.QueueSize,
		BlockStatus:                    req.BlockStatus,
		BlockMessage:                   req.BlockMessage,
		EmailOnHit:                     req.EmailOnHit,
		EmailOnAutoBan:                 req.EmailOnAutoBan,
		EmailCooldownMinutes:           req.EmailCooldownMinutes,
		EmailDailyLimit:                req.EmailDailyLimit,
		BanScope:                       req.BanScope,
		BurstWindowMinutes:             req.BurstWindowMinutes,
		BurstBanThreshold:              req.BurstBanThreshold,
		SevereBanThreshold:             req.SevereBanThreshold,
		SessionCooldownEnabled:         req.SessionCooldownEnabled,
		SessionCooldownTTLSeconds:      req.SessionCooldownTTLSeconds,
		MultiKeyEscalationThreshold:    req.MultiKeyEscalationThreshold,
		AutoBanEnabled:                 req.AutoBanEnabled,
		BanThreshold:                   req.BanThreshold,
		ViolationWindowHours:           req.ViolationWindowHours,
		CyberPolicyExcludeFromBanCount: req.CyberPolicyExcludeFromBanCount,
		RetryCount:                     req.RetryCount,
		HitRetentionDays:               req.HitRetentionDays,
		NonHitRetentionDays:            req.NonHitRetentionDays,
		PreHashCheckEnabled:            req.PreHashCheckEnabled,
		BlockedKeywords:                req.BlockedKeywords,
		KeywordBlockingMode:            req.KeywordBlockingMode,
		UserFilter:                     req.UserFilter,
		ModelFilter:                    req.ModelFilter,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, cfg)
}

func (h *ContentModerationHandler) TestAPIKeys(c *gin.Context) {
	var req contentModerationAPIKeyTestRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	result, err := h.service.TestAPIKeys(c.Request.Context(), service.TestContentModerationAPIKeysInput{
		Engine:            req.Engine,
		Thresholds:        req.Thresholds,
		APIKeys:           req.APIKeys,
		BaseURL:           req.BaseURL,
		Model:             req.Model,
		TimeoutMS:         req.TimeoutMS,
		ProxyID:           req.ProxyID,
		Prompt:            req.Prompt,
		Images:            req.Images,
		RuleOverride:      req.RuleOverride,
		CompareWithActive: req.CompareWithActive,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *ContentModerationHandler) GetStatus(c *gin.Context) {
	rawFrom := strings.TrimSpace(c.Query("from"))
	rawTo := strings.TrimSpace(c.Query("to"))

	var fromPtr, toPtr *time.Time
	if rawFrom != "" || rawTo != "" {
		if rawFrom == "" || rawTo == "" {
			response.BadRequest(c, "Both from and to are required")
			return
		}
		fromTime, err := time.Parse(time.RFC3339Nano, rawFrom)
		if err != nil {
			response.BadRequest(c, "Invalid from")
			return
		}
		toTime, err := time.Parse(time.RFC3339Nano, rawTo)
		if err != nil {
			response.BadRequest(c, "Invalid to")
			return
		}
		if !fromTime.Before(toTime) {
			response.BadRequest(c, "from must be before to")
			return
		}
		if toTime.Sub(fromTime) > 366*24*time.Hour {
			response.BadRequest(c, "Time range cannot exceed 366 days")
			return
		}
		fromPtr = &fromTime
		toPtr = &toTime
	}

	status, err := h.service.GetStatusWithRange(c.Request.Context(), fromPtr, toPtr)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, status)
}

func (h *ContentModerationHandler) ListLogs(c *gin.Context) {
	page, pageSize := response.ParsePagination(c)
	filter := service.ContentModerationLogFilter{
		Pagination: pagination.PaginationParams{
			Page:      page,
			PageSize:  pageSize,
			SortOrder: pagination.SortOrderDesc,
		},
		TraceID:    strings.TrimSpace(c.Query("trace_id")),
		SessionKey: strings.TrimSpace(c.Query("session_key")),
		Result:     c.Query("result"),
		Endpoint:   c.Query("endpoint"),
		Search:     c.Query("search"),
	}
	if raw := strings.TrimSpace(c.Query("group_id")); raw != "" {
		groupID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || groupID <= 0 {
			response.BadRequest(c, "Invalid group_id")
			return
		}
		filter.GroupID = &groupID
	}
	if raw := strings.TrimSpace(c.Query("from")); raw != "" {
		t, _, err := parseContentModerationDate(raw)
		if err != nil {
			response.BadRequest(c, "Invalid from")
			return
		}
		filter.From = &t
	}
	if raw := strings.TrimSpace(c.Query("to")); raw != "" {
		t, dateOnly, err := parseContentModerationDate(raw)
		if err != nil {
			response.BadRequest(c, "Invalid to")
			return
		}
		if dateOnly {
			t = t.Add(24*time.Hour - time.Nanosecond)
		}
		filter.To = &t
	}
	items, pageResult, err := h.service.ListLogs(c.Request.Context(), filter)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Paginated(c, items, pageResult.Total, pageResult.Page, pageResult.PageSize)
}

func (h *ContentModerationHandler) UnbanKey(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("api_key_id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid api_key_id")
		return
	}
	if err := h.service.UnbanKey(c.Request.Context(), id); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"api_key_id": id, "status": "active"})
}

func (h *ContentModerationHandler) MySummary(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	result, err := h.service.UserModerationSummary(c.Request.Context(), subject.UserID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *ContentModerationHandler) MyLogs(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	page, size := response.ParsePagination(c)
	filter := service.ContentModerationLogFilter{
		TraceID:    strings.TrimSpace(c.Query("trace_id")),
		UserID:     &subject.UserID,
		Result:     "blocked",
		Pagination: pagination.PaginationParams{Page: page, PageSize: size},
	}
	if raw := c.Query("api_key_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			response.BadRequest(c, "Invalid api_key_id")
			return
		}
		filter.APIKeyID = &id
	}
	logs, result, err := h.service.ListLogs(c.Request.Context(), filter)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	items := make([]gin.H, 0, len(logs))
	for _, l := range logs {
		items = append(items, gin.H{"trace_id": l.TraceID, "created_at": l.CreatedAt, "api_key_id": l.APIKeyID, "api_key_name": l.APIKeyName,
			"model": l.Model, "group_name": l.GroupName, "highest_category": l.HighestCategory, "action": l.Action,
			"auto_banned": l.AutoBanned, "auto_banned_scope": l.AutoBannedScope})
	}
	response.Paginated(c, items, result.Total, result.Page, result.PageSize)
}

func (h *ContentModerationHandler) UnbanUser(c *gin.Context) {
	userID, err := strconv.ParseInt(strings.TrimSpace(c.Param("user_id")), 10, 64)
	if err != nil || userID <= 0 {
		response.BadRequest(c, "Invalid user_id")
		return
	}
	result, err := h.service.UnbanUser(c.Request.Context(), userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *ContentModerationHandler) DeleteFlaggedHash(c *gin.Context) {
	var req contentModerationHashRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	result, err := h.service.DeleteFlaggedInputHash(c.Request.Context(), req.InputHash)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *ContentModerationHandler) ClearFlaggedHashes(c *gin.Context) {
	result, err := h.service.ClearFlaggedInputHashes(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *ContentModerationHandler) SearchAccounts(c *gin.Context) {
	allGroups := strings.EqualFold(strings.TrimSpace(c.Query("all_groups")), "true") || strings.TrimSpace(c.Query("all_groups")) == "1"
	var groupIDs []int64
	for _, rawVal := range c.QueryArray("group_ids") {
		for _, part := range strings.Split(rawVal, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			id, err := strconv.ParseInt(part, 10, 64)
			if err != nil || id <= 0 {
				response.BadRequest(c, "Invalid group_ids")
				return
			}
			groupIDs = append(groupIDs, id)
		}
	}
	limit := 20
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		parsedLimit, err := strconv.Atoi(rawLimit)
		if err != nil || parsedLimit <= 0 {
			response.BadRequest(c, "Invalid limit")
			return
		}
		limit = parsedLimit
	}
	items, err := h.service.SearchAccounts(c.Request.Context(), service.ContentModerationAccountSearchFilter{
		Search:    strings.TrimSpace(c.Query("search")),
		AllGroups: allGroups,
		GroupIDs:  groupIDs,
		Limit:     limit,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, items)
}

func (h *ContentModerationHandler) ListRuleVersions(c *gin.Context) {
	result, err := h.service.ListRuleVersions(c.Request.Context(), c.Query("engine"))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *ContentModerationHandler) CreateRuleVersion(c *gin.Context) {
	var req createContentModerationRuleVersionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	result, err := h.service.CreateRuleVersion(c.Request.Context(), service.CreateContentModerationRuleVersionInput{
		Engine:             req.Engine,
		VersionCode:        req.VersionCode,
		CommonPrefix:       req.CommonPrefix,
		Rules:              req.Rules,
		EnabledCategories:  req.EnabledCategories,
		Note:               req.Note,
		CreatedBy:          extractContentModerationActor(c),
		Activate:           req.Activate,
		ClearFlaggedHashes: req.ClearFlaggedHashes,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *ContentModerationHandler) ActivateRuleVersion(c *gin.Context) {
	var req activateContentModerationRuleVersionRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	engine := strings.TrimSpace(req.Engine)
	if engine == "" {
		engine = strings.TrimSpace(c.Query("engine"))
	}
	result, err := h.service.ActivateRuleVersion(c.Request.Context(), service.ActivateContentModerationRuleVersionInput{
		Engine:             engine,
		VersionCode:        c.Param("version_code"),
		ClearFlaggedHashes: req.ClearFlaggedHashes,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func extractContentModerationActor(c *gin.Context) string {
	if c == nil {
		return ""
	}
	if email := strings.TrimSpace(c.GetString(middleware.ContextKeyAuthEmail)); email != "" {
		return email
	}
	if subject, ok := middleware.GetAuthSubjectFromContext(c); ok && subject.UserID > 0 {
		return fmt.Sprintf("user:%d", subject.UserID)
	}
	return ""
}

func parseContentModerationDate(raw string) (time.Time, bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, false, nil
	}
	t, err := time.Parse("2006-01-02", raw)
	return t, err == nil, err
}

// GetResponseModelCheckConfig 读取后置校验（响应模型一致性）配置。
func (h *ContentModerationHandler) GetResponseModelCheckConfig(c *gin.Context) {
	cfg, err := h.service.GetResponseModelCheckConfig(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, h.service.ResponseModelCheckConfigView(c.Request.Context(), cfg))
}

// UpdateResponseModelCheckConfig 整体替换后置校验配置。
func (h *ContentModerationHandler) UpdateResponseModelCheckConfig(c *gin.Context) {
	// 在默认值上绑定：请求里缺省的字段取默认值，而不是 Go 零值。否则旧客户端漏传
	// ignore_version_variants / ignore_mapping 会把默认开启的口径静默关掉。
	req := *service.DefaultResponseModelCheckConfig()
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	cfg, err := h.service.UpdateResponseModelCheckConfig(c.Request.Context(), &req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, h.service.ResponseModelCheckConfigView(c.Request.Context(), cfg))
}
