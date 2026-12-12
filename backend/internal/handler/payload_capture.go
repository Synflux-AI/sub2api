package handler

import (
	"context"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/payloadspool"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// payloadCaptureSample 判定本请求是否命中采样；测试可替换。
var payloadCaptureSample = func(percent int) bool {
	return percent >= 100 || rand.IntN(100) < percent
}

// PayloadCaptureMiddleware 异步留存网关请求体/响应体（Issue #352）。
//
// 配置在请求开始时取一次快照（body 上限、留存天数在途不变）；内存预算上限在每次预留时实时读取。
// 关闭、未命中采样、WebSocket 升级请求不包装 writer。采集失败只计数丢弃，绝不影响请求本身；
// 请求主路径只做内存操作，落盘由 spool writer 异步完成。
func PayloadCaptureMiddleware(svc *service.PayloadCaptureService) gin.HandlerFunc {
	return func(c *gin.Context) {
		if svc == nil || c.Request == nil {
			c.Next()
			return
		}
		ctx := c.Request.Context()
		snap := svc.Snapshot(ctx)
		spool := svc.Writer()
		if !snap.Enabled || spool == nil || isPayloadCaptureWebSocket(c.Request) || !payloadCaptureSample(snap.SamplePercent) {
			c.Next()
			return
		}

		createdAt := time.Now()
		recCtx := httputil.WithFirstBodyRecorder(ctx)
		c.Request = c.Request.WithContext(recCtx)

		// 头采集（#384）：请求头在进入 handler 前取，拿到的是客户端原始入站头；
		// 上游响应头由转发层的上游收口写进 collector（只有这里设置了 collector 才会采）。
		var hc *payloadCaptureHeaders
		if snap.HeadersEnabled {
			redactor := payloadspool.NewHeaderRedactor(payloadspool.ParseHeaderNameList(snap.RedactHeaders))
			hc = &payloadCaptureHeaders{
				redactor: redactor,
				request:  redactor.EncodeHeaders(c.Request.Header, payloadspool.MaxHeaderGroupBytes),
				upstream: payloadspool.NewUpstreamHeaderCollector(redactor),
			}
			c.Set(payloadspool.UpstreamHeaderCollectorKey, hc.upstream)
		}

		orig := c.Writer
		limit := func() int64 { return svc.Snapshot(recCtx).MemoryMaxBytes }
		cw := &payloadCaptureWriter{
			rw: orig,
			st: acquirePayloadCaptureState(spool.Budget(), limit, int(snap.MaxResponseBodyBytes)),
		}
		c.Writer = cw
		defer func() {
			c.Writer = orig
			// panic 或提前返回时 state 仍挂在 writer 上：归还预算与缓冲。
			releasePayloadCaptureState(cw.detach())
		}()

		c.Next()

		st := cw.detach()
		if st == nil {
			return
		}
		defer releasePayloadCaptureState(st)
		finishPayloadCapture(recCtx, c, spool, snap, st, orig, createdAt, hc)
	}
}

// payloadCaptureHeaders 是一次采集的头部数据，均已脱敏。
type payloadCaptureHeaders struct {
	redactor *payloadspool.HeaderRedactor
	request  []byte
	upstream *payloadspool.UpstreamHeaderCollector
}

func isPayloadCaptureWebSocket(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Upgrade")), "websocket")
}

// finishPayloadCapture 组装并投递一条记录；st 的预算转移给记录或由调用方 defer 归还。
func finishPayloadCapture(
	recCtx context.Context,
	c *gin.Context,
	spool *payloadspool.Writer,
	snap service.PayloadCaptureSettings,
	st *payloadCaptureState,
	orig gin.ResponseWriter,
	createdAt time.Time,
	hc *payloadCaptureHeaders,
) {
	if st.hijacked {
		return
	}
	if st.budgetExceeded {
		spool.Stats().IncDrop(payloadspool.DropMemoryBudget)
		return
	}

	reqOut, reqBytes, reqTruncated := payloadCaptureRequestBody(recCtx, c.Request, int(snap.MaxRequestBodyBytes), snap.PreserveInlineBase64)
	resp := st.result(orig.Header().Get("Content-Type"))

	var reqHeaders, respHeaders, upstreamHeaders []byte
	if hc != nil {
		reqHeaders = hc.request
		respHeaders = hc.redactor.EncodeHeaders(orig.Header(), payloadspool.MaxHeaderGroupBytes)
		upstreamHeaders = hc.upstream.Encode()
	}

	need := int64(len(reqOut) + len(resp.body) + len(reqHeaders) + len(respHeaders) + len(upstreamHeaders))
	if !st.transfer(need) {
		spool.Stats().IncDrop(payloadspool.DropMemoryBudget)
		return
	}
	// 拷贝请求体：记录不得引用回填切片（handler 可能复用或改写它）。
	reqBody := make([]byte, len(reqOut))
	copy(reqBody, reqOut)

	requestID, _ := recCtx.Value(ctxkey.RequestID).(string)
	traceID, _ := recCtx.Value(ctxkey.TraceID).(string)
	if strings.TrimSpace(traceID) == "" {
		traceID = requestID
	}
	path := c.FullPath()
	if path == "" && c.Request.URL != nil {
		path = c.Request.URL.Path
	}
	spool.Enqueue(&payloadspool.Record{
		TraceID:           traceID,
		RequestID:         requestID,
		CreatedAt:         createdAt.UTC(),
		Method:            c.Request.Method,
		Path:              path,
		Status:            orig.Status(),
		Stream:            st.stream,
		RequestBody:       reqBody,
		RequestBodyBytes:  reqBytes,
		RequestTruncated:  reqTruncated,
		ResponseBody:      resp.body,
		ResponseBodyBytes: int(st.total),
		ResponseTruncated: resp.truncated,
		RetentionDays:     snap.RetentionDays,

		RequestHeaders:          reqHeaders,
		ResponseHeaders:         respHeaders,
		UpstreamResponseHeaders: upstreamHeaders,

		Reserved: need,
	})
}

// transfer 把 need 字节预算转给记录：tee 预留多出的部分归还，不足的部分补预留。
// 失败时 st.reserved 原样保留，由 releasePayloadCaptureState 归还。
func (st *payloadCaptureState) transfer(need int64) bool {
	if need <= st.reserved {
		st.budget.Release(st.reserved - need)
		st.reserved = 0
		return true
	}
	var limit int64
	if st.limit != nil {
		limit = st.limit()
	}
	if !st.budget.TryReserve(need-st.reserved, limit) {
		return false
	}
	st.reserved = 0
	return true
}

// payloadCaptureRequestBody 取客户端视角的请求体（首次回填，已解压），返回截断/省略后的内容、
// 原始字节数与是否截断。返回切片可能引用原请求体，调用方须拷贝。
//
// preserveInline（#405）为 true 时以整个请求体是否超限为准：未超限原样保存（含内嵌 base64 图片），
// 超限时先省略 base64 再截断，且一律标记截断（图片已不完整）。为 false 时先截断再省略 base64。
func payloadCaptureRequestBody(recCtx context.Context, req *http.Request, limit int, preserveInline bool) ([]byte, int, bool) {
	body, ok := httputil.FirstRecordedBody(recCtx)
	if !ok {
		if pb, isPreread := req.Body.(*httputil.PrereadBody); isPreread {
			body = pb.Bytes()
		}
	}
	n := len(body)
	if n == 0 {
		return nil, 0, false
	}
	ct := req.Header.Get("Content-Type")
	if payloadspool.IsBinary(ct, body) {
		return []byte(payloadspool.OmitBinary(n, ct)), n, true
	}
	if preserveInline {
		if payloadspool.EscapedLen(body) <= limit {
			return body, n, false
		}
		out, _ := payloadspool.RedactThenTruncate(body, limit, 3, 4)
		return out, n, true
	}
	// 先截断再省略 base64：分配量受上限约束，与原始 body 大小无关。
	out, truncated := payloadspool.TruncateHeadTailRedacted(body, limit, 3, 4)
	return out, n, truncated
}
