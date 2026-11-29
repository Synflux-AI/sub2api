package httputil

import (
	"context"
	"sync/atomic"
)

type firstBodyRecorderKey struct{}

// firstBodyRecorder 记录请求上第一次回填的请求体（客户端视角，未被后续中间件改写）。
type firstBodyRecorder struct {
	body atomic.Pointer[[]byte]
}

// WithFirstBodyRecorder 在 ctx 上挂一个首次回填请求体记录器，供请求体留存使用。
func WithFirstBodyRecorder(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, firstBodyRecorderKey{}, &firstBodyRecorder{})
}

func firstBodyRecorderFrom(ctx context.Context) *firstBodyRecorder {
	if ctx == nil {
		return nil
	}
	rec, _ := ctx.Value(firstBodyRecorderKey{}).(*firstBodyRecorder)
	return rec
}

// RecordFirstBody 记录 body（仅第一次调用生效，保存切片引用不拷贝）。
// ctx 上没有记录器时为空操作。
func RecordFirstBody(ctx context.Context, body []byte) {
	rec := firstBodyRecorderFrom(ctx)
	if rec == nil || rec.body.Load() != nil {
		return
	}
	rec.body.CompareAndSwap(nil, &body)
}

// FirstRecordedBody 返回第一次记录的请求体；未挂记录器或尚未记录时 ok=false。
func FirstRecordedBody(ctx context.Context) ([]byte, bool) {
	rec := firstBodyRecorderFrom(ctx)
	if rec == nil {
		return nil, false
	}
	p := rec.body.Load()
	if p == nil {
		return nil, false
	}
	return *p, true
}
