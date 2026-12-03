package proxymetrics

import (
	"context"
	"net/http/httptrace"
	"sync"
	"time"
)

// WithUploadTrace 使用默认采集器为请求附加上传耗时 trace。
func WithUploadTrace(ctx context.Context, proxyID int64) context.Context {
	return WithUploadTraceForCollector(ctx, proxyID, DefaultCollector())
}

// WithUploadTraceForCollector 在 context 上附加 GotConn → WroteRequest 的耗时统计。
// httptrace.WithClientTrace 会与 context 上已有的 ClientTrace 组合而非覆盖。
func WithUploadTraceForCollector(ctx context.Context, proxyID int64, collector *Collector) context.Context {
	if ctx == nil || proxyID <= 0 || collector == nil {
		return ctx
	}
	ctx = WithProxyID(ctx, proxyID)

	var mu sync.Mutex
	var gotConnAt time.Time
	trace := &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) {
			mu.Lock()
			gotConnAt = collector.now()
			mu.Unlock()
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			mu.Lock()
			start := gotConnAt
			gotConnAt = time.Time{}
			mu.Unlock()
			if info.Err != nil || start.IsZero() {
				return
			}
			collector.RecordUploadLatency(proxyID, collector.now().Sub(start))
		},
	}
	return httptrace.WithClientTrace(ctx, trace)
}
