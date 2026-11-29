package handler

import (
	"bufio"
	"bytes"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/payloadspool"
	"github.com/gin-gonic/gin"
)

const (
	// payloadCaptureReserveChunk 是 tee 缓冲向共享内存预算预留的粒度。
	payloadCaptureReserveChunk = 64 << 10
	// payloadCapturePinnedCap 是被挤出 tail 的终止/错误帧的保留上限。
	payloadCapturePinnedCap = 64 << 10
	// payloadCapturePoolMaxCap 以上的缓冲不回池，避免池里长期滞留大块内存
	// （池中缓冲不计入内存预算）。
	payloadCapturePoolMaxCap = 1 << 20
	// payloadCapturePoolMaxEvents 以上的事件队列不回池。
	payloadCapturePoolMaxEvents = 1 << 16
)

var errPayloadCaptureWriterReleased = errors.New("payload capture: response writer released")

var payloadCaptureStatePool = sync.Pool{New: func() any { return &payloadCaptureState{} }}

// payloadCaptureEvent 是 SSE tail 队列中的一个整事件。
type payloadCaptureEvent struct {
	n       int
	partial bool // 事件不完整（开头进了 head 或超长被截），不参与终止帧判定
}

// payloadCaptureSSEScan 按 SSE 规范识别事件边界（空行；行终止符为 LF、CRLF 或 CR）。
type payloadCaptureSSEScan struct {
	lineNonEmpty bool
	lastCR       bool
	pendingLF    bool // 以 CR 结束的空行落在 chunk 末尾：下一字节若是 LF 也属于本事件
}

// next 返回 b 中结束当前事件的字节下标；无则返回 -1。
func (s *payloadCaptureSSEScan) next(b []byte) int {
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '\n':
			if s.lastCR {
				s.lastCR = false
				continue
			}
			if !s.lineNonEmpty {
				return i
			}
			s.lineNonEmpty = false
		case '\r':
			s.lastCR = true
			if !s.lineNonEmpty {
				if i+1 < len(b) {
					if b[i+1] == '\n' {
						s.lastCR = false
						return i + 1
					}
					return i
				}
				s.pendingLF = true
				return i
			}
			s.lineNonEmpty = false
		default:
			s.lastCR = false
			s.lineNonEmpty = true
			j := bytes.IndexAny(b[i+1:], "\r\n")
			if j < 0 {
				return -1
			}
			i += j
		}
	}
	return -1
}

// payloadCaptureState 是单个请求的响应 tee 状态（池化复用）。
// 仅在 payloadCaptureWriter.mu 下或 detach 之后由唯一持有者访问。
type payloadCaptureState struct {
	budget  *payloadspool.Budget
	limit   func() int64
	maxBody int

	started        bool
	stream         bool
	hijacked       bool
	budgetExceeded bool
	total          int64
	reserved       int64

	head    []byte
	headCap int

	// 非流式：tail 环形缓冲。
	ring    []byte
	ringCap int
	ringPos int

	// SSE：tail 为整事件队列。
	tailCap     int
	cur         []byte
	curCut      bool // 在途事件丢过开头字节（超长）：入队时裁掉开头残缺的 rune
	curHeadPart bool // 在途事件开头落在 head 里（与 head 连续，未丢字节）
	tail        []byte
	tailStart   int
	tailLive    int
	events      []payloadCaptureEvent
	eventsStart int
	pinned      []byte
	pinnedLens  []int // pinned 中各帧长度（按时间顺序）
	scan        payloadCaptureSSEScan
}

func acquirePayloadCaptureState(budget *payloadspool.Budget, limit func() int64, maxBody int) *payloadCaptureState {
	st, _ := payloadCaptureStatePool.Get().(*payloadCaptureState)
	if st == nil {
		st = &payloadCaptureState{}
	}
	st.reset()
	st.budget = budget
	st.limit = limit
	st.maxBody = maxBody
	return st
}

func (st *payloadCaptureState) reset() {
	*st = payloadCaptureState{
		head:       st.head[:0],
		ring:       st.ring[:0],
		cur:        st.cur[:0],
		tail:       st.tail[:0],
		events:     st.events[:0],
		pinned:     st.pinned[:0],
		pinnedLens: st.pinnedLens[:0],
	}
}

// releasePayloadCaptureState 归还未转移的预算并把 state 放回池（超大缓冲直接丢弃）。
func releasePayloadCaptureState(st *payloadCaptureState) {
	if st == nil {
		return
	}
	st.releaseReserved()
	poolable := cap(st.head) <= payloadCapturePoolMaxCap && cap(st.ring) <= payloadCapturePoolMaxCap &&
		cap(st.cur) <= payloadCapturePoolMaxCap && cap(st.tail) <= payloadCapturePoolMaxCap &&
		cap(st.pinned) <= payloadCapturePoolMaxCap && cap(st.events) <= payloadCapturePoolMaxEvents
	st.reset()
	if poolable {
		payloadCaptureStatePool.Put(st)
	}
}

func (st *payloadCaptureState) releaseReserved() {
	if st.reserved > 0 && st.budget != nil {
		st.budget.Release(st.reserved)
	}
	st.reserved = 0
}

// usageBound 是 tee 缓冲的存活字节上界。
func (st *payloadCaptureState) usageBound() int64 {
	if st.stream {
		// head + tail 队列 + 在途事件（<=2*tailCap）+ pinned
		return int64(st.headCap + 3*st.tailCap + payloadCapturePinnedCap)
	}
	return int64(st.headCap + st.ringCap)
}

// projectedUsage 返回再写入 n 字节后 tee 缓冲的存活字节数（上界）。
func (st *payloadCaptureState) projectedUsage(n int) int64 {
	if !st.stream {
		t := st.total + int64(n)
		h := min(int64(st.headCap), t)
		return h + min(int64(st.ringCap), t-h)
	}
	live := int64(len(st.head)+len(st.cur)+st.tailLive+len(st.pinned)) + int64(n)
	return min(live, st.usageBound())
}

// ensure 按块预留到至少 usage 字节；预算上限实时读取。
func (st *payloadCaptureState) ensure(usage int64) bool {
	if usage <= st.reserved {
		return true
	}
	need := usage - st.reserved
	need = (need + payloadCaptureReserveChunk - 1) / payloadCaptureReserveChunk * payloadCaptureReserveChunk
	var limit int64
	if st.limit != nil {
		limit = st.limit()
	}
	if st.budget == nil || !st.budget.TryReserve(need, limit) {
		return false
	}
	st.reserved += need
	return true
}

func (st *payloadCaptureState) exceedBudget() {
	st.budgetExceeded = true
	st.releaseReserved()
	st.head, st.ring, st.cur, st.tail, st.events, st.pinned, st.pinnedLens = nil, nil, nil, nil, nil, nil, nil
}

// tee 在写下游前复制一份响应字节。
func (st *payloadCaptureState) tee(b []byte, header http.Header) {
	if st.budgetExceeded || st.hijacked || len(b) == 0 {
		return
	}
	if !st.started {
		st.started = true
		ct := strings.ToLower(strings.TrimSpace(header.Get("Content-Type")))
		st.stream = strings.HasPrefix(ct, "text/event-stream")
		if st.stream {
			st.headCap = st.maxBody / 2
			st.tailCap = st.maxBody - st.headCap
		} else {
			st.headCap = st.maxBody * 3 / 4
			st.ringCap = st.maxBody - st.headCap
		}
	}
	if !st.ensure(st.projectedUsage(len(b))) {
		st.exceedBudget()
		return
	}
	st.total += int64(len(b))
	if st.stream {
		st.teeSSE(b)
	} else {
		st.teeRaw(b)
	}
}

func (st *payloadCaptureState) teeRaw(b []byte) {
	if room := st.headCap - len(st.head); room > 0 {
		k := min(room, len(b))
		st.head = append(st.head, b[:k]...)
		b = b[k:]
	}
	if len(b) == 0 || st.ringCap == 0 {
		return
	}
	if len(st.ring) < st.ringCap {
		k := min(st.ringCap-len(st.ring), len(b))
		st.ring = append(st.ring, b[:k]...)
		b = b[k:]
		if len(b) == 0 {
			return
		}
	}
	if len(b) >= st.ringCap {
		copy(st.ring, b[len(b)-st.ringCap:])
		st.ringPos = 0
		return
	}
	k := copy(st.ring[st.ringPos:], b)
	copy(st.ring, b[k:])
	st.ringPos = (st.ringPos + len(b)) % st.ringCap
}

// ringOrdered 返回环形缓冲按写入顺序排列的内容（未回绕时零拷贝）。
func (st *payloadCaptureState) ringOrdered() []byte {
	if len(st.ring) < st.ringCap || st.ringPos == 0 {
		return st.ring
	}
	out := make([]byte, 0, len(st.ring))
	out = append(out, st.ring[st.ringPos:]...)
	return append(out, st.ring[:st.ringPos]...)
}

func (st *payloadCaptureState) teeSSE(b []byte) {
	if st.scan.pendingLF {
		st.scan.pendingLF = false
		if b[0] == '\n' {
			st.scan.lastCR = false
			st.deliverSSE(b[:1])
			b = b[1:]
		}
		st.emitSSE()
	}
	for len(b) > 0 {
		i := st.scan.next(b)
		if i < 0 {
			st.deliverSSE(b)
			return
		}
		st.deliverSSE(b[:i+1])
		b = b[i+1:]
		if st.scan.pendingLF {
			return
		}
		st.emitSSE()
	}
}

// deliverSSE 把当前事件的一段字节先填 head，余下进在途事件 cur。
func (st *payloadCaptureState) deliverSSE(seg []byte) {
	if room := st.headCap - len(st.head); room > 0 {
		k := min(room, len(seg))
		st.head = append(st.head, seg[:k]...)
		seg = seg[k:]
		st.curHeadPart = true
	}
	if len(seg) == 0 {
		return
	}
	if len(seg) >= st.tailCap {
		st.cur = append(st.cur[:0], seg[len(seg)-st.tailCap:]...)
		st.curCut = true
		return
	}
	st.cur = append(st.cur, seg...)
	if len(st.cur) > 2*st.tailCap {
		n := copy(st.cur, st.cur[len(st.cur)-st.tailCap:])
		st.cur = st.cur[:n]
		st.curCut = true
	}
}

// emitSSE 把在途事件推入 tail 队列，必要时挤出最旧整事件。
func (st *payloadCaptureState) emitSSE() {
	ev, cut := st.cur, st.curCut
	partial := cut || st.curHeadPart
	st.curCut, st.curHeadPart = false, false
	if len(ev) > st.tailCap {
		ev = ev[len(ev)-st.tailCap:]
		cut, partial = true, true
	}
	if cut {
		// 丢掉开头后可能切在 rune 中间。
		ev = payloadCaptureTrimLeadingCont(ev)
	}
	if len(ev) == 0 {
		st.cur = st.cur[:0]
		return
	}
	for st.tailLive+len(ev) > st.tailCap && st.eventsStart < len(st.events) {
		st.popTail()
	}
	st.compactTail()
	st.tail = append(st.tail, ev...)
	st.events = append(st.events, payloadCaptureEvent{n: len(ev), partial: partial})
	st.tailLive += len(ev)
	st.cur = st.cur[:0]
}

func (st *payloadCaptureState) popTail() {
	e := st.events[st.eventsStart]
	st.eventsStart++
	ev := st.tail[st.tailStart : st.tailStart+e.n]
	st.tailStart += e.n
	st.tailLive -= e.n
	if !e.partial && isOpsTerminalSSEFrame(ev) {
		st.pin(ev)
	}
}

// pin 保留一个被挤出 tail 的终止/错误帧；总量超过 payloadCapturePinnedCap 时丢最旧的帧。
func (st *payloadCaptureState) pin(frame []byte) {
	if len(frame) > payloadCapturePinnedCap {
		frame = payloadCaptureTrimLeadingCont(frame[len(frame)-payloadCapturePinnedCap:])
	}
	drop, dropped := 0, 0
	for len(st.pinned)-dropped+len(frame) > payloadCapturePinnedCap && drop < len(st.pinnedLens) {
		dropped += st.pinnedLens[drop]
		drop++
	}
	if drop > 0 {
		n := copy(st.pinned, st.pinned[dropped:])
		st.pinned = st.pinned[:n]
		m := copy(st.pinnedLens, st.pinnedLens[drop:])
		st.pinnedLens = st.pinnedLens[:m]
	}
	st.pinned = append(st.pinned, frame...)
	st.pinnedLens = append(st.pinnedLens, len(frame))
}

func (st *payloadCaptureState) compactTail() {
	if st.tailStart > 0 && st.tailStart >= st.tailLive {
		n := copy(st.tail, st.tail[st.tailStart:])
		st.tail = st.tail[:n]
		st.tailStart = 0
	}
	if live := len(st.events) - st.eventsStart; st.eventsStart > 0 && st.eventsStart >= live {
		n := copy(st.events, st.events[st.eventsStart:])
		st.events = st.events[:n]
		st.eventsStart = 0
	}
}

// payloadCaptureResponse 是组装完成的响应体（新分配，不引用 state 缓冲）。
type payloadCaptureResponse struct {
	body      []byte
	truncated bool
}

// result 组装最终响应体：EscapedLen(body) <= maxBody 恒成立。
func (st *payloadCaptureState) result(contentType string) payloadCaptureResponse {
	if st.total == 0 {
		return payloadCaptureResponse{}
	}
	if st.stream {
		if st.scan.pendingLF {
			st.scan.pendingLF = false
		}
		st.emitSSE()
		return st.resultSSE(contentType)
	}
	return st.resultRaw(contentType)
}

func (st *payloadCaptureState) resultRaw(contentType string) payloadCaptureResponse {
	ring := st.ringOrdered()
	total := int(st.total)
	omit := payloadCaptureResponse{body: []byte(payloadspool.OmitBinary(total, contentType)), truncated: true}
	if payloadspool.IsBinary(contentType, nil) {
		return omit
	}
	var headSrc, tailSrc, all []byte
	if total == len(st.head)+len(ring) {
		all = make([]byte, 0, total)
		all = append(append(all, st.head...), ring...)
		if !utf8.Valid(all) {
			return omit
		}
		if payloadspool.EscapedLen(all) <= st.maxBody {
			return payloadCaptureResponse{body: payloadspool.RedactBase64(all)}
		}
		headSrc = all
	} else {
		// head 末端与 ring 开头都是按字节切的，可能切在 rune 中间。
		headSrc = payloadCaptureTrimTrailingPartial(st.head)
		tailSrc = payloadCaptureTrimLeadingCont(ring)
		if !utf8.Valid(headSrc) || !utf8.Valid(tailSrc) {
			return omit
		}
	}
	budget := st.maxBody - payloadspool.EscapedLen([]byte(payloadCaptureTruncMarker(total)))
	if budget < 0 {
		return payloadCaptureResponse{body: payloadCaptureMarkerOnly(total, st.maxBody), truncated: true}
	}
	hn := payloadCaptureFitPrefix(headSrc, min(st.maxBody*3/4, budget))
	if all != nil {
		tailSrc = all[hn:]
	}
	tn := payloadCaptureFitSuffix(tailSrc, budget-payloadspool.EscapedLen(headSrc[:hn]))
	var tail []byte
	if all != nil {
		// 有连续原文：依据原文判断尾段开头是否落在字符串内部。
		tail = payloadspool.RedactBase64From(all, len(all)-tn)
	} else {
		// 环形缓冲已回绕：尾段开头的字符串状态未知。
		tail = payloadspool.RedactBase64NoContext(tailSrc[len(tailSrc)-tn:])
	}
	return payloadCaptureResponse{
		body:      payloadCaptureJoin(total-hn-tn, payloadspool.RedactBase64(headSrc[:hn]), nil, tail),
		truncated: true,
	}
}

func (st *payloadCaptureState) resultSSE(contentType string) payloadCaptureResponse {
	tail := st.tail[st.tailStart:]
	total := int(st.total)
	omit := payloadCaptureResponse{body: []byte(payloadspool.OmitBinary(total, contentType)), truncated: true}
	if payloadspool.IsBinary(contentType, nil) {
		return omit
	}
	if total == len(st.head)+len(st.pinned)+len(tail) {
		// 未丢任何字节：head + pinned + tail 即原始顺序。
		all := make([]byte, 0, total)
		all = append(append(append(all, st.head...), st.pinned...), tail...)
		if !utf8.Valid(all) {
			return omit
		}
		if payloadspool.EscapedLen(all) <= st.maxBody {
			return payloadCaptureResponse{body: payloadspool.RedactBase64(all)}
		}
	}
	// 截断：head 末端与 tail 开头不再相邻，裁掉切口处残缺的 rune。
	head := payloadCaptureTrimTrailingPartial(st.head)
	tail = payloadCaptureTrimLeadingCont(tail)
	if !utf8.Valid(head) || !utf8.Valid(tail) || !utf8.Valid(st.pinned) {
		return omit
	}
	budget := st.maxBody - payloadspool.EscapedLen([]byte(payloadCaptureTruncMarker(total)))
	if budget < 0 {
		return payloadCaptureResponse{body: payloadCaptureMarkerOnly(total, st.maxBody), truncated: true}
	}
	// 预算顺序：pinned（最新的帧优先）→ tail（最新字节）→ head。
	pinned, pinnedEsc := st.selectPinned(budget)
	budget -= pinnedEsc
	tn := payloadCaptureFitSuffix(tail, budget)
	budget -= payloadspool.EscapedLen(tail[len(tail)-tn:])
	hn := payloadCaptureFitPrefix(head, budget)
	return payloadCaptureResponse{
		// pinned 帧与 tail 可能从事件中间开始（超长被裁），按无上下文片段省略 base64。
		body: payloadCaptureJoin(total-hn-len(pinned)-tn, payloadspool.RedactBase64(head[:hn]),
			payloadspool.RedactBase64NoContext(pinned), payloadspool.RedactBase64NoContext(tail[len(tail)-tn:])),
		truncated: true,
	}
}

// selectPinned 从最新的 pinned 帧往前挑：每帧完整保留（转义后 <= max/4），
// 否则只留其最后 max/4 转义字节；合计不超过 min(budget, max/2)，
// 给 tail（流末尾的终止事件）至少留出一半预算。返回按时间顺序拼好的字节与其转义长度。
func (st *payloadCaptureState) selectPinned(budget int) ([]byte, int) {
	if len(st.pinnedLens) == 0 {
		return nil, 0
	}
	room := min(budget, st.maxBody/2)
	frameCap := st.maxBody / 4
	pieces := make([][]byte, 0, len(st.pinnedLens))
	used, size := 0, 0
	end := len(st.pinned)
	for i := len(st.pinnedLens) - 1; i >= 0; i-- {
		frame := st.pinned[end-st.pinnedLens[i] : end]
		end -= st.pinnedLens[i]
		esc := payloadspool.EscapedLen(frame)
		if esc > frameCap {
			frame = frame[len(frame)-payloadCaptureFitSuffix(frame, frameCap):]
			esc = payloadspool.EscapedLen(frame)
		}
		if used+esc > room {
			break
		}
		used += esc
		size += len(frame)
		pieces = append(pieces, frame)
	}
	out := make([]byte, 0, size)
	for i := len(pieces) - 1; i >= 0; i-- {
		out = append(out, pieces[i]...)
	}
	return out, used
}

// payloadCaptureJoin 组装 head + marker + mid + tail；各段须已由调用方做过 base64 省略（只会变短）。
func payloadCaptureJoin(omitted int, head, mid, tail []byte) []byte {
	marker := payloadCaptureTruncMarker(max(omitted, 0))
	out := make([]byte, 0, len(head)+len(marker)+len(mid)+len(tail))
	out = append(out, head...)
	out = append(out, marker...)
	out = append(out, mid...)
	return append(out, tail...)
}

func payloadCaptureTruncMarker(n int) string {
	return "…<truncated " + strconv.Itoa(n) + " bytes>…"
}

func payloadCaptureMarkerOnly(total, limit int) []byte {
	m := []byte(payloadCaptureTruncMarker(total))
	return m[:payloadCaptureFitPrefix(m, limit)]
}

// payloadCaptureFitPrefix 返回 b 中转义长度不超过 budget 的最长 rune 对齐前缀字节数。
func payloadCaptureFitPrefix(b []byte, budget int) int {
	used, i := 0, 0
	for i < len(b) {
		_, size := utf8.DecodeRune(b[i:])
		c := payloadspool.EscapedLen(b[i : i+size])
		if used+c > budget {
			break
		}
		used += c
		i += size
	}
	return i
}

// payloadCaptureFitSuffix 返回 b 中转义长度不超过 budget 的最长 rune 对齐后缀字节数。
func payloadCaptureFitSuffix(b []byte, budget int) int {
	used, i := 0, len(b)
	for i > 0 {
		_, size := utf8.DecodeLastRune(b[:i])
		c := payloadspool.EscapedLen(b[i-size : i])
		if used+c > budget {
			break
		}
		used += c
		i -= size
	}
	return len(b) - i
}

// payloadCaptureTrimLeadingCont 去掉开头残缺 rune 的续字节（最多 3 个）。
func payloadCaptureTrimLeadingCont(b []byte) []byte {
	for i := 0; i < utf8.UTFMax-1 && len(b) > 0 && !utf8.RuneStart(b[0]); i++ {
		b = b[1:]
	}
	return b
}

// payloadCaptureTrimTrailingPartial 去掉末尾不完整的 rune。
func payloadCaptureTrimTrailingPartial(b []byte) []byte {
	for i := 1; i < utf8.UTFMax && i <= len(b); i++ {
		if utf8.RuneStart(b[len(b)-i]) {
			if !utf8.FullRune(b[len(b)-i:]) {
				b = b[:len(b)-i]
			}
			break
		}
	}
	return b
}

// payloadCaptureWriter 包装 gin.ResponseWriter：写下游前 tee 一份响应。
// 请求结束后 detach：不再持有 gin 的 writer（gin.Context 会被复用），迟到的写入直接报错。
type payloadCaptureWriter struct {
	mu sync.Mutex
	rw gin.ResponseWriter
	st *payloadCaptureState
}

var _ gin.ResponseWriter = (*payloadCaptureWriter)(nil)

func (w *payloadCaptureWriter) active() gin.ResponseWriter {
	w.mu.Lock()
	rw := w.rw
	w.mu.Unlock()
	return rw
}

// detach 解除与下游 writer 和 state 的关联，返回 state 供调用方独占处理；重复调用返回 nil。
func (w *payloadCaptureWriter) detach() *payloadCaptureState {
	w.mu.Lock()
	st := w.st
	w.st = nil
	w.rw = nil
	w.mu.Unlock()
	return st
}

func (w *payloadCaptureWriter) Header() http.Header {
	if rw := w.active(); rw != nil {
		return rw.Header()
	}
	return http.Header{}
}

func (w *payloadCaptureWriter) WriteHeader(code int) {
	if rw := w.active(); rw != nil {
		rw.WriteHeader(code)
	}
}

func (w *payloadCaptureWriter) WriteHeaderNow() {
	if rw := w.active(); rw != nil {
		rw.WriteHeaderNow()
	}
}

func (w *payloadCaptureWriter) Status() int {
	if rw := w.active(); rw != nil {
		return rw.Status()
	}
	return 0
}

func (w *payloadCaptureWriter) Size() int {
	if rw := w.active(); rw != nil {
		return rw.Size()
	}
	return -1
}

func (w *payloadCaptureWriter) Written() bool {
	if rw := w.active(); rw != nil {
		return rw.Written()
	}
	return false
}

func (w *payloadCaptureWriter) Flush() {
	if rw := w.active(); rw != nil {
		rw.Flush()
	}
}

func (w *payloadCaptureWriter) CloseNotify() <-chan bool {
	if rw := w.active(); rw != nil {
		return rw.CloseNotify()
	}
	ch := make(chan bool)
	close(ch)
	return ch
}

func (w *payloadCaptureWriter) Pusher() http.Pusher {
	if rw := w.active(); rw != nil {
		return rw.Pusher()
	}
	return nil
}

func (w *payloadCaptureWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	rw := w.active()
	if rw == nil {
		return nil, nil, errPayloadCaptureWriterReleased
	}
	conn, buf, err := rw.Hijack()
	if err == nil {
		w.mu.Lock()
		if w.st != nil {
			w.st.hijacked = true
		}
		w.mu.Unlock()
	}
	return conn, buf, err
}

func (w *payloadCaptureWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	rw := w.rw
	if rw == nil {
		w.mu.Unlock()
		return 0, errPayloadCaptureWriterReleased
	}
	if w.st != nil {
		w.st.tee(b, rw.Header())
	}
	w.mu.Unlock()
	return rw.Write(b)
}

func (w *payloadCaptureWriter) WriteString(s string) (int, error) {
	w.mu.Lock()
	rw := w.rw
	if rw == nil {
		w.mu.Unlock()
		return 0, errPayloadCaptureWriterReleased
	}
	if w.st != nil && !w.st.budgetExceeded && !w.st.hijacked {
		w.st.tee([]byte(s), rw.Header())
	}
	w.mu.Unlock()
	return rw.WriteString(s)
}
