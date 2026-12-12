package service

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/payloadspool"
)

// PayloadCaptureSettings 请求体/响应体异步留存配置（Issue #352）。
// 每项单独存一行 settings；JSON tag 为 settings key 去掉 "payload_capture_" 前缀。
type PayloadCaptureSettings struct {
	Enabled              bool  `json:"enabled"`
	SamplePercent        int   `json:"sample_percent"`
	MaxRequestBodyBytes  int64 `json:"max_request_body_bytes"`
	MaxResponseBodyBytes int64 `json:"max_response_body_bytes"`
	MemoryMaxBytes       int64 `json:"memory_max_bytes"`
	SpoolMaxTotalBytes   int64 `json:"spool_max_total_bytes"`
	SpoolMaxAgeHours     int   `json:"spool_max_age_hours"`
	SpoolRotateBytes     int64 `json:"spool_rotate_bytes"`
	RetentionDays        int   `json:"retention_days"`
	// HeadersEnabled 为 true 时，命中采样的请求同时留存请求头、响应头与每次上游尝试的响应头（#384）。
	HeadersEnabled bool `json:"headers_enabled"`
	// RedactHeaders 是在内置规则之外补充脱敏的头名，逗号分隔（如渠道自定义的认证头）。
	RedactHeaders string `json:"redact_headers"`
	// PreserveInlineBase64 为 true 时（#405），请求体未超过 MaxRequestBodyBytes 则原样完整保存
	// （含内嵌 base64 图片）；超限时先省略 base64 再截断。为 false 时不论大小都省略 base64。
	PreserveInlineBase64 bool `json:"preserve_inline_base64"`
}

// MaxPayloadCaptureRedactHeadersLen 是补充脱敏头名列表的字符上限。
const MaxPayloadCaptureRedactHeadersLen = 2048

// PayloadCaptureBound 是单个数值配置项的闭区间。
type PayloadCaptureBound struct {
	Min int64 `json:"min"`
	Max int64 `json:"max"`
}

// PayloadCaptureBounds 是全部数值配置项的取值范围，导出给前端做校验提示。
type PayloadCaptureBounds struct {
	SamplePercent        PayloadCaptureBound `json:"sample_percent"`
	MaxRequestBodyBytes  PayloadCaptureBound `json:"max_request_body_bytes"`
	MaxResponseBodyBytes PayloadCaptureBound `json:"max_response_body_bytes"`
	MemoryMaxBytes       PayloadCaptureBound `json:"memory_max_bytes"`
	SpoolMaxTotalBytes   PayloadCaptureBound `json:"spool_max_total_bytes"`
	SpoolMaxAgeHours     PayloadCaptureBound `json:"spool_max_age_hours"`
	SpoolRotateBytes     PayloadCaptureBound `json:"spool_rotate_bytes"`
	RetentionDays        PayloadCaptureBound `json:"retention_days"`
}

const (
	payloadCaptureCacheTTL  = 60 * time.Second
	payloadCaptureErrorTTL  = 5 * time.Second
	payloadCaptureDBTimeout = 5 * time.Second
)

// cachedPayloadCaptureSettings 进程内缓存条目。
type cachedPayloadCaptureSettings struct {
	settings  PayloadCaptureSettings
	expiresAt int64 // unix nano
}

// DefaultPayloadCaptureSettings 返回默认配置（默认关闭）。
func DefaultPayloadCaptureSettings() PayloadCaptureSettings {
	return PayloadCaptureSettings{
		Enabled:              false,
		SamplePercent:        100,
		MaxRequestBodyBytes:  10 << 20,
		MaxResponseBodyBytes: 512 << 10,
		MemoryMaxBytes:       128 << 20,
		SpoolMaxTotalBytes:   5 << 30,
		SpoolMaxAgeHours:     24,
		SpoolRotateBytes:     256 << 20,
		RetentionDays:        7,
		HeadersEnabled:       true,
	}
}

// PayloadCaptureSettingBounds 返回各数值配置项的取值范围。
// body 上限的上界取 payloadspool 的请求/响应上限，保证与单行上界不会漂移。
func PayloadCaptureSettingBounds() PayloadCaptureBounds {
	return PayloadCaptureBounds{
		SamplePercent:        PayloadCaptureBound{Min: 1, Max: 100},
		MaxRequestBodyBytes:  PayloadCaptureBound{Min: 1 << 10, Max: payloadspool.MaxRequestBodyBytesCap},
		MaxResponseBodyBytes: PayloadCaptureBound{Min: 1 << 10, Max: payloadspool.MaxResponseBodyBytesCap},
		MemoryMaxBytes:       PayloadCaptureBound{Min: 16 << 20, Max: 512 << 20},
		SpoolMaxTotalBytes:   PayloadCaptureBound{Min: 256 << 20, Max: 50 << 30},
		SpoolMaxAgeHours:     PayloadCaptureBound{Min: 1, Max: 72},
		SpoolRotateBytes:     PayloadCaptureBound{Min: 16 << 20, Max: 1 << 30},
		RetentionDays:        PayloadCaptureBound{Min: 1, Max: 90},
	}
}

// payloadCaptureIntField 描述一个数值配置项，供校验、截断、读写共用。
type payloadCaptureIntField struct {
	key   string
	bound PayloadCaptureBound
	get   func(p *PayloadCaptureSettings) int64
	set   func(p *PayloadCaptureSettings, v int64)
}

func payloadCaptureIntFields() []payloadCaptureIntField {
	b := PayloadCaptureSettingBounds()
	return []payloadCaptureIntField{
		{SettingKeyPayloadCaptureSamplePercent, b.SamplePercent,
			func(p *PayloadCaptureSettings) int64 { return int64(p.SamplePercent) },
			func(p *PayloadCaptureSettings, v int64) { p.SamplePercent = int(v) }},
		{SettingKeyPayloadCaptureMaxRequestBodyBytes, b.MaxRequestBodyBytes,
			func(p *PayloadCaptureSettings) int64 { return p.MaxRequestBodyBytes },
			func(p *PayloadCaptureSettings, v int64) { p.MaxRequestBodyBytes = v }},
		{SettingKeyPayloadCaptureMaxResponseBodyBytes, b.MaxResponseBodyBytes,
			func(p *PayloadCaptureSettings) int64 { return p.MaxResponseBodyBytes },
			func(p *PayloadCaptureSettings, v int64) { p.MaxResponseBodyBytes = v }},
		{SettingKeyPayloadCaptureMemoryMaxBytes, b.MemoryMaxBytes,
			func(p *PayloadCaptureSettings) int64 { return p.MemoryMaxBytes },
			func(p *PayloadCaptureSettings, v int64) { p.MemoryMaxBytes = v }},
		{SettingKeyPayloadCaptureSpoolMaxTotalBytes, b.SpoolMaxTotalBytes,
			func(p *PayloadCaptureSettings) int64 { return p.SpoolMaxTotalBytes },
			func(p *PayloadCaptureSettings, v int64) { p.SpoolMaxTotalBytes = v }},
		{SettingKeyPayloadCaptureSpoolMaxAgeHours, b.SpoolMaxAgeHours,
			func(p *PayloadCaptureSettings) int64 { return int64(p.SpoolMaxAgeHours) },
			func(p *PayloadCaptureSettings, v int64) { p.SpoolMaxAgeHours = int(v) }},
		{SettingKeyPayloadCaptureSpoolRotateBytes, b.SpoolRotateBytes,
			func(p *PayloadCaptureSettings) int64 { return p.SpoolRotateBytes },
			func(p *PayloadCaptureSettings, v int64) { p.SpoolRotateBytes = v }},
		{SettingKeyPayloadCaptureRetentionDays, b.RetentionDays,
			func(p *PayloadCaptureSettings) int64 { return int64(p.RetentionDays) },
			func(p *PayloadCaptureSettings, v int64) { p.RetentionDays = int(v) }},
	}
}

func payloadCaptureSettingKeys() []string {
	fields := payloadCaptureIntFields()
	keys := make([]string, 0, len(fields)+4)
	keys = append(keys, SettingKeyPayloadCaptureEnabled, SettingKeyPayloadCaptureHeadersEnabled,
		SettingKeyPayloadCaptureRedactHeaders, SettingKeyPayloadCapturePreserveInlineBase64)
	for _, f := range fields {
		keys = append(keys, f.key)
	}
	return keys
}

// Validate 校验全部数值项在范围内、补充脱敏头名合法；不合法返回 400 INVALID_PAYLOAD_CAPTURE_SETTINGS。
func (p PayloadCaptureSettings) Validate() error {
	for _, f := range payloadCaptureIntFields() {
		if v := f.get(&p); v < f.bound.Min || v > f.bound.Max {
			return infraerrors.BadRequest("INVALID_PAYLOAD_CAPTURE_SETTINGS",
				fmt.Sprintf("%s must be between %d and %d", f.key, f.bound.Min, f.bound.Max))
		}
	}
	if len(p.RedactHeaders) > MaxPayloadCaptureRedactHeadersLen {
		return infraerrors.BadRequest("INVALID_PAYLOAD_CAPTURE_SETTINGS",
			fmt.Sprintf("%s must be at most %d characters", SettingKeyPayloadCaptureRedactHeaders, MaxPayloadCaptureRedactHeadersLen))
	}
	for _, name := range payloadspool.ParseHeaderNameList(p.RedactHeaders) {
		if !payloadspool.ValidHeaderName(name) {
			return infraerrors.BadRequest("INVALID_PAYLOAD_CAPTURE_SETTINGS",
				fmt.Sprintf("%s contains an invalid header name: %q", SettingKeyPayloadCaptureRedactHeaders, name))
		}
	}
	return nil
}

// NormalizedRedactHeaders 返回规范化后的补充脱敏头名列表（小写、去重、逗号分隔）。
func (p PayloadCaptureSettings) NormalizedRedactHeaders() string {
	return strings.Join(payloadspool.ParseHeaderNameList(p.RedactHeaders), ",")
}

// Clamped 返回把每个数值项截断到范围内的副本。
func (p PayloadCaptureSettings) Clamped() PayloadCaptureSettings {
	out := p
	for _, f := range payloadCaptureIntFields() {
		v := f.get(&out)
		if v < f.bound.Min {
			f.set(&out, f.bound.Min)
		} else if v > f.bound.Max {
			f.set(&out, f.bound.Max)
		}
	}
	return out
}

// GetPayloadCaptureSettings 直读 DB（管理端读写路径使用）。
// 缺失或解析失败的项取默认值，结果截断到范围内。
func (s *SettingService) GetPayloadCaptureSettings(ctx context.Context) (PayloadCaptureSettings, error) {
	values, err := s.settingRepo.GetMultiple(ctx, payloadCaptureSettingKeys())
	if err != nil {
		return PayloadCaptureSettings{}, fmt.Errorf("get payload capture settings: %w", err)
	}
	out := DefaultPayloadCaptureSettings()
	for key, dst := range map[string]*bool{
		SettingKeyPayloadCaptureEnabled:              &out.Enabled,
		SettingKeyPayloadCaptureHeadersEnabled:       &out.HeadersEnabled,
		SettingKeyPayloadCapturePreserveInlineBase64: &out.PreserveInlineBase64,
	} {
		raw, ok := values[key]
		if !ok {
			continue
		}
		if v, perr := strconv.ParseBool(strings.TrimSpace(raw)); perr == nil {
			*dst = v
		} else {
			slog.Warn("invalid payload capture setting, using default", "key", key)
		}
	}
	if raw, ok := values[SettingKeyPayloadCaptureRedactHeaders]; ok {
		// 库里的值不合法时（例如手工改库）只保留合法的头名，不让一个坏值把整组补充规则清空。
		names := payloadspool.ParseHeaderNameList(raw)
		valid := names[:0]
		for _, name := range names {
			if payloadspool.ValidHeaderName(name) {
				valid = append(valid, name)
			}
		}
		out.RedactHeaders = strings.Join(valid, ",")
	}
	for _, f := range payloadCaptureIntFields() {
		raw, ok := values[f.key]
		if !ok {
			continue
		}
		v, perr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if perr != nil {
			slog.Warn("invalid payload capture setting, using default", "key", f.key)
			continue
		}
		f.set(&out, v)
	}
	return out.Clamped(), nil
}

// SetPayloadCaptureSettings 校验后写入 DB，立即刷新本副本缓存并广播给其他副本。
func (s *SettingService) SetPayloadCaptureSettings(ctx context.Context, p PayloadCaptureSettings) error {
	if err := p.Validate(); err != nil {
		return err
	}
	p.RedactHeaders = p.NormalizedRedactHeaders()
	values := map[string]string{
		SettingKeyPayloadCaptureEnabled:              strconv.FormatBool(p.Enabled),
		SettingKeyPayloadCaptureHeadersEnabled:       strconv.FormatBool(p.HeadersEnabled),
		SettingKeyPayloadCaptureRedactHeaders:        p.RedactHeaders,
		SettingKeyPayloadCapturePreserveInlineBase64: strconv.FormatBool(p.PreserveInlineBase64),
	}
	for _, f := range payloadCaptureIntFields() {
		values[f.key] = strconv.FormatInt(f.get(&p), 10)
	}
	if err := s.settingRepo.SetMultiple(ctx, values); err != nil {
		return fmt.Errorf("set payload capture settings: %w", err)
	}
	s.storePayloadCaptureCacheAuthoritative(p)
	s.publishSettingsUpdated(ctx)
	return nil
}

// GetPayloadCaptureSettingsCached 返回留存配置（进程内缓存，60s TTL），网关热路径调用。
// 过期后按 stale-while-revalidate：立即返回旧值并在后台经 singleflight 刷新，
// 热路径（含流式响应的每次写入）不会等 DB。只有进程内从未有过缓存的第一次调用
// 才同步读库（受 5s DB 超时约束）。DB 错误时沿用最近一次已知值（无则默认值），
// 并以 5s 短 TTL 重试。
func (s *SettingService) GetPayloadCaptureSettingsCached(ctx context.Context) PayloadCaptureSettings {
	if s == nil || s.settingRepo == nil {
		return DefaultPayloadCaptureSettings()
	}
	cached, _ := s.payloadCaptureCache.Load().(*cachedPayloadCaptureSettings)
	if cached != nil {
		if time.Now().UnixNano() >= cached.expiresAt {
			// 结果经 atomic 缓存可见，这里故意不等返回的 channel。
			s.payloadCaptureSF.DoChan(payloadCaptureRefreshKey, func() (any, error) {
				return s.refreshPayloadCaptureSettings(ctx), nil
			})
		}
		return cached.settings
	}

	result, _, _ := s.payloadCaptureSF.Do(payloadCaptureRefreshKey, func() (any, error) {
		// 二次检查，避免排队的 goroutine 重复查询
		if c, ok := s.payloadCaptureCache.Load().(*cachedPayloadCaptureSettings); ok && c != nil {
			return c.settings, nil
		}
		return s.refreshPayloadCaptureSettings(ctx), nil
	})
	if settings, ok := result.(PayloadCaptureSettings); ok {
		return settings
	}
	if c, ok := s.payloadCaptureCache.Load().(*cachedPayloadCaptureSettings); ok && c != nil {
		return c.settings
	}
	return DefaultPayloadCaptureSettings()
}

const payloadCaptureRefreshKey = "payload_capture_settings"

// refreshPayloadCaptureSettings 读库并写入缓存；失败时沿用最近一次已知值（无则默认值）并以短 TTL 重试。
func (s *SettingService) refreshPayloadCaptureSettings(ctx context.Context) PayloadCaptureSettings {
	if ctx == nil {
		ctx = context.Background()
	}
	// 独立 context：断开请求取消链，避免客户端断连污染缓存
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), payloadCaptureDBTimeout)
	defer cancel()
	gen := s.payloadCaptureGen.Load()

	settings, err := s.GetPayloadCaptureSettings(dbCtx)
	if err != nil {
		slog.Warn("failed to get payload capture settings", "error", err)
		fallback := DefaultPayloadCaptureSettings()
		if prior, ok := s.payloadCaptureCache.Load().(*cachedPayloadCaptureSettings); ok && prior != nil {
			fallback = prior.settings
		}
		return s.storePayloadCaptureCacheIfGen(gen, fallback, payloadCaptureErrorTTL)
	}
	return s.storePayloadCaptureCacheIfGen(gen, settings, payloadCaptureCacheTTL)
}

// reloadPayloadCaptureSettings 在收到其他副本的设置广播后重读 DB；
// 读取失败保留现有缓存，等 TTL 到期后由热路径重试。
func (s *SettingService) reloadPayloadCaptureSettings(ctx context.Context) {
	settings, err := s.GetPayloadCaptureSettings(ctx)
	if err != nil {
		slog.Warn("reload payload capture settings failed", "error", err)
		return
	}
	s.storePayloadCaptureCacheAuthoritative(settings)
}

// storePayloadCaptureCacheAuthoritative 写入保存/重载得到的权威值并推进代数，
// 使此前已读库、尚未写缓存的后台刷新作废。
func (s *SettingService) storePayloadCaptureCacheAuthoritative(settings PayloadCaptureSettings) {
	s.payloadCaptureMu.Lock()
	defer s.payloadCaptureMu.Unlock()
	s.payloadCaptureGen.Add(1)
	s.storePayloadCaptureCache(settings, payloadCaptureCacheTTL)
}

// storePayloadCaptureCacheIfGen 仅当代数仍为 gen 时写缓存；否则返回当前缓存值（无则 settings）。
func (s *SettingService) storePayloadCaptureCacheIfGen(gen uint64, settings PayloadCaptureSettings, ttl time.Duration) PayloadCaptureSettings {
	s.payloadCaptureMu.Lock()
	defer s.payloadCaptureMu.Unlock()
	if s.payloadCaptureGen.Load() != gen {
		if c, ok := s.payloadCaptureCache.Load().(*cachedPayloadCaptureSettings); ok && c != nil {
			return c.settings
		}
		return settings
	}
	s.storePayloadCaptureCache(settings, ttl)
	return settings
}

func (s *SettingService) storePayloadCaptureCache(settings PayloadCaptureSettings, ttl time.Duration) {
	s.payloadCaptureCache.Store(&cachedPayloadCaptureSettings{
		settings:  settings,
		expiresAt: time.Now().Add(ttl).UnixNano(),
	})
}
