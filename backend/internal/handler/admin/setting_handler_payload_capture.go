package admin

import (
	"log/slog"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/payloadspool"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

func (h *SettingHandler) payloadCaptureResponse(settings service.PayloadCaptureSettings) dto.PayloadCaptureSettingsResponse {
	// payloadCaptureService 为 nil 时 Stats() 返回零快照（五个丢弃原因键齐全）。
	return dto.PayloadCaptureSettingsResponse{
		Settings:     settings,
		Bounds:       service.PayloadCaptureSettingBounds(),
		Stats:        h.payloadCaptureService.Stats(),
		SpoolDir:     payloadspool.DefaultDir,
		MaxLineBytes: payloadspool.MaxLineBytes,
	}
}

// GetPayloadCaptureSettings 获取请求体留存配置、取值范围与当前副本计数
// GET /api/v1/admin/settings/payload-capture
func (h *SettingHandler) GetPayloadCaptureSettings(c *gin.Context) {
	settings, err := h.settingService.GetPayloadCaptureSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, h.payloadCaptureResponse(settings))
}

// UpdatePayloadCaptureSettings 更新请求体留存配置；越界返回 400 且不写库。
// 请求里缺省的字段保持当前值（老版本前端不带 #384 新增的头采集字段时，不会把它们清成零值）。
// PUT /api/v1/admin/settings/payload-capture
func (h *SettingHandler) UpdatePayloadCaptureSettings(c *gin.Context) {
	ctx := c.Request.Context()
	before, err := h.settingService.GetPayloadCaptureSettings(ctx)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	req := before
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if err := h.settingService.SetPayloadCaptureSettings(ctx, req); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	after, err := h.settingService.GetPayloadCaptureSettings(ctx)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	if changed := diffPayloadCaptureSettings(before, after); len(changed) > 0 {
		subject, _ := middleware.GetAuthSubjectFromContext(c)
		role, _ := middleware.GetUserRoleFromContext(c)
		slog.Info("settings updated",
			"audit", true,
			"user_id", subject.UserID,
			"role", role,
			"changed", changed,
		)
	}
	response.Success(c, h.payloadCaptureResponse(after))
}

// diffPayloadCaptureSettings 按配置表顺序返回发生变化的完整 settings key。
func diffPayloadCaptureSettings(before, after service.PayloadCaptureSettings) []string {
	changed := make([]string, 0, 12)
	add := func(differs bool, key string) {
		if differs {
			changed = append(changed, key)
		}
	}
	add(before.Enabled != after.Enabled, service.SettingKeyPayloadCaptureEnabled)
	add(before.SamplePercent != after.SamplePercent, service.SettingKeyPayloadCaptureSamplePercent)
	add(before.MaxRequestBodyBytes != after.MaxRequestBodyBytes, service.SettingKeyPayloadCaptureMaxRequestBodyBytes)
	add(before.MaxResponseBodyBytes != after.MaxResponseBodyBytes, service.SettingKeyPayloadCaptureMaxResponseBodyBytes)
	add(before.MemoryMaxBytes != after.MemoryMaxBytes, service.SettingKeyPayloadCaptureMemoryMaxBytes)
	add(before.SpoolMaxTotalBytes != after.SpoolMaxTotalBytes, service.SettingKeyPayloadCaptureSpoolMaxTotalBytes)
	add(before.SpoolMaxAgeHours != after.SpoolMaxAgeHours, service.SettingKeyPayloadCaptureSpoolMaxAgeHours)
	add(before.SpoolRotateBytes != after.SpoolRotateBytes, service.SettingKeyPayloadCaptureSpoolRotateBytes)
	add(before.RetentionDays != after.RetentionDays, service.SettingKeyPayloadCaptureRetentionDays)
	add(before.HeadersEnabled != after.HeadersEnabled, service.SettingKeyPayloadCaptureHeadersEnabled)
	add(before.RedactHeaders != after.RedactHeaders, service.SettingKeyPayloadCaptureRedactHeaders)
	add(before.PreserveInlineBase64 != after.PreserveInlineBase64, service.SettingKeyPayloadCapturePreserveInlineBase64)
	return changed
}
