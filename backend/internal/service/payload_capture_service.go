package service

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/payloadspool"
)

// PayloadCaptureService 持有请求体留存的 spool writer，并向网关提供当前配置快照。
// 所有方法对 nil 接收者安全（视为关闭）。
type PayloadCaptureService struct {
	settings *SettingService
	writer   *payloadspool.Writer
}

// NewPayloadCaptureService 创建并启动写入 payloadspool.DefaultDir 的采集服务。
func NewPayloadCaptureService(settings *SettingService) *PayloadCaptureService {
	return NewPayloadCaptureServiceWithDir(settings, payloadspool.DefaultDir)
}

// NewPayloadCaptureServiceWithDir 与 NewPayloadCaptureService 相同但注入 spool 目录，
// 仅供测试与冒烟运行使用；生产路径固定为 payloadspool.DefaultDir。
func NewPayloadCaptureServiceWithDir(settings *SettingService, dir string) *PayloadCaptureService {
	s := &PayloadCaptureService{settings: settings}
	// 预热配置缓存：之后热路径只读缓存（过期后台刷新），首个请求不会同步读库。
	settings.GetPayloadCaptureSettingsCached(context.Background())
	s.writer = payloadspool.NewWriter(payloadspool.WriterOptions{
		Dir: dir,
		Limits: func() payloadspool.Limits {
			return payloadCaptureLimits(s.Snapshot(context.Background()))
		},
	})
	s.writer.Start()
	return s
}

// payloadCaptureLimits 把配置映射为 writer 的运行时限制。
func payloadCaptureLimits(p PayloadCaptureSettings) payloadspool.Limits {
	return payloadspool.Limits{
		Enabled:            p.Enabled,
		MemoryMaxBytes:     p.MemoryMaxBytes,
		SpoolMaxTotalBytes: p.SpoolMaxTotalBytes,
		RotateBytes:        p.SpoolRotateBytes,
		SpoolMaxAge:        time.Duration(p.SpoolMaxAgeHours) * time.Hour,
	}
}

// Snapshot 返回当前配置（进程内缓存，热路径调用）。nil 接收者返回关闭态默认值。
func (s *PayloadCaptureService) Snapshot(ctx context.Context) PayloadCaptureSettings {
	if s == nil {
		p := DefaultPayloadCaptureSettings()
		p.Enabled = false
		return p
	}
	return s.settings.GetPayloadCaptureSettingsCached(ctx)
}

// Writer 返回 spool writer；nil 接收者返回 nil。
func (s *PayloadCaptureService) Writer() *payloadspool.Writer {
	if s == nil {
		return nil
	}
	return s.writer
}

// Stats 返回计数快照，并填入当前内存预算占用。
func (s *PayloadCaptureService) Stats() payloadspool.StatsSnapshot {
	if s == nil || s.writer == nil {
		var empty payloadspool.Stats
		return empty.Snapshot()
	}
	snap := s.writer.Stats().Snapshot()
	snap.MemoryUsedBytes = s.writer.Budget().Used()
	return snap
}

// Stop 停止接收并在 writer 自身的刷盘超时内落盘；可重复调用。
func (s *PayloadCaptureService) Stop() {
	if s == nil || s.writer == nil {
		return
	}
	s.writer.Stop()
}
