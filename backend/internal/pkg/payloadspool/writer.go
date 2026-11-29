package payloadspool

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultDir 是 spool 目录，固定为常量，不可在线修改；代码不创建该目录。
	DefaultDir = "/app/payload-spool"
	// QueueSlots 是内存队列的固定槽位数。
	QueueSlots = 4096
	// ShutdownFlushTimeout 是优雅关闭时刷盘的独立超时。
	ShutdownFlushTimeout = 10 * time.Second

	defaultCheckInterval = time.Minute
	filePrefix           = "payloads-"
	fileSuffix           = ".ndjson"
	hourLayout           = "20060102T15"
	// scratchKeepBytes 以内的行缓冲在写完后复用，更大的释放，避免长期占用。
	scratchKeepBytes = 4 << 20
	// maxOpenAttempts 限制启动时跳过已写满的同名旧文件的次数。
	maxOpenAttempts = 10000
	// evictMinAge 内修改过的文件不做总量淘汰：可能是其他存活副本正在写的活动文件。
	evictMinAge = 2 * time.Minute
)

// Limits 是 writer 每次使用时读取的当前配置，修改即时生效。
type Limits struct {
	Enabled            bool
	MemoryMaxBytes     int64
	SpoolMaxTotalBytes int64
	RotateBytes        int64
	SpoolMaxAge        time.Duration
}

// WriterOptions 配置 Writer。
type WriterOptions struct {
	// Dir 默认 DefaultDir。
	Dir string
	// Limits 返回当前配置；为 nil 时视为零值 Limits。
	Limits func() Limits
	// Now 默认 time.Now。
	Now func() time.Time
	// Identity 默认 <hostname>-<pid>；非法文件名字符替换为 '_'。
	Identity string
	// CheckInterval 默认 1 分钟。
	CheckInterval time.Duration
}

// spoolFile 是 writer 需要的文件能力，便于测试注入。
type spoolFile interface {
	io.Writer
	Sync() error
	Close() error
	Stat() (os.FileInfo, error)
}

// Writer 把记录异步追加到 spool 目录的 NDJSON 文件。
// 请求 goroutine 只调用非阻塞的 Enqueue；单个后台 goroutine 负责写盘、轮转与清理。
type Writer struct {
	dir           string
	limits        func() Limits
	now           func() time.Time
	identity      string
	checkInterval time.Duration

	// 测试可改写的未导出钩子。
	flushTimeout time.Duration
	openFile     func(name string, flag int, perm os.FileMode) (spoolFile, error)

	budget Budget
	stats  Stats
	ch     chan *Record

	stopping  atomic.Bool
	enqueuing atomic.Int64 // 正在 Enqueue 中的调用数，Stop 等其归零后不再有新的入队
	abandoned atomic.Bool  // 刷盘超时后置位：后台 goroutine 剩余条目一律计 shutdown_timeout
	started   atomic.Bool
	startOnce sync.Once
	stopOnce  sync.Once
	quit      chan struct{}
	done      chan struct{}

	// mu 保护下列文件状态；只有后台 goroutine（或未 Start 时的调用方）持有。
	mu       sync.Mutex
	file     spoolFile
	fileName string
	fileHour string
	fileSize int64
	seq      int
	scratch  []byte
	lastSnap StatsSnapshot
}

// NewWriter 创建 Writer，不打开任何文件。
func NewWriter(opts WriterOptions) *Writer {
	w := &Writer{
		dir:           opts.Dir,
		limits:        opts.Limits,
		now:           opts.Now,
		identity:      opts.Identity,
		checkInterval: opts.CheckInterval,
		flushTimeout:  ShutdownFlushTimeout,
		openFile: func(name string, flag int, perm os.FileMode) (spoolFile, error) {
			return os.OpenFile(name, flag, perm)
		},
		ch:   make(chan *Record, QueueSlots),
		quit: make(chan struct{}),
		done: make(chan struct{}),
	}
	if w.dir == "" {
		w.dir = DefaultDir
	}
	if w.limits == nil {
		w.limits = func() Limits { return Limits{} }
	}
	if w.now == nil {
		w.now = time.Now
	}
	if w.identity == "" {
		host, _ := os.Hostname()
		w.identity = fmt.Sprintf("%s-%d", host, os.Getpid())
	}
	w.identity = sanitizeIdentity(w.identity)
	if w.checkInterval <= 0 {
		w.checkInterval = defaultCheckInterval
	}
	return w
}

// sanitizeIdentity 把非 [A-Za-z0-9._-] 的字符替换为 '_'。
func sanitizeIdentity(s string) string {
	if s == "" {
		return "unknown"
	}
	b := []byte(s)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			b[i] = '_'
		}
	}
	return string(b)
}

// Budget 返回共享内存预算。
func (w *Writer) Budget() *Budget { return &w.budget }

// Stats 返回计数器。
func (w *Writer) Stats() *Stats { return &w.stats }

// Start 启动后台 goroutine。必须在 Stop 之前调用，且最多调用一次
// （重复调用无效果；Stop 之后再 Start 不受支持）。
func (w *Writer) Start() {
	w.startOnce.Do(func() {
		w.started.Store(true)
		go w.run()
	})
}

// Enqueue 非阻塞入队。失败（已停止或队列满）时计数、归还 r.Reserved 并返回 false。
func (w *Writer) Enqueue(r *Record) bool {
	if r == nil {
		return false
	}
	w.enqueuing.Add(1)
	defer w.enqueuing.Add(-1)
	if w.stopping.Load() {
		w.drop(r, DropShutdownTimeout)
		return false
	}
	select {
	case w.ch <- r:
		return true
	default:
		w.drop(r, DropQueueFull)
		return false
	}
}

func (w *Writer) drop(r *Record, reason DropReason) {
	w.stats.IncDrop(reason)
	w.budget.Release(r.Reserved)
}

// Stop 停止接收新条目，在 flushTimeout 内排空队列并 fsync+关闭文件。
// 超时后剩余条目计 shutdown_timeout 并归还预算，Stop 按时返回；
// 卡在写入中的那一条在写入返回后同样计 shutdown_timeout。可重复调用。
func (w *Writer) Stop() {
	w.stopOnce.Do(w.stop)
}

func (w *Writer) stop() {
	w.stopping.Store(true)
	// Enqueue 不阻塞，此处只需等待已越过 stopping 检查的调用完成入队；
	// 之后所有 Enqueue 都会看到 stopping，队列不会再有新条目。
	for w.enqueuing.Load() != 0 {
		runtime.Gosched()
	}
	if !w.started.Load() {
		w.drainAsDropped()
		w.mu.Lock()
		w.closeFile(true)
		w.mu.Unlock()
		return
	}
	close(w.quit)
	timer := time.NewTimer(w.flushTimeout)
	defer timer.Stop()
	select {
	case <-w.done:
	case <-timer.C:
		w.abandoned.Store(true)
		w.drainAsDropped()
		slog.Warn("payload_capture_shutdown_flush_timeout", "timeout", w.flushTimeout.String())
	}
}

// drainAsDropped 非阻塞取出队列剩余条目，计 shutdown_timeout 并归还预算。
func (w *Writer) drainAsDropped() {
	for {
		select {
		case r := <-w.ch:
			w.drop(r, DropShutdownTimeout)
		default:
			return
		}
	}
}

func (w *Writer) run() {
	defer close(w.done)
	ticker := time.NewTicker(w.checkInterval)
	defer ticker.Stop()
	w.checkOnce()
	for {
		select {
		case r := <-w.ch:
			w.process(r)
		case <-ticker.C:
			w.checkOnce()
		case <-w.quit:
		drain:
			for {
				select {
				case r := <-w.ch:
					w.process(r)
				default:
					break drain
				}
			}
			w.mu.Lock()
			w.closeFile(true)
			w.mu.Unlock()
			return
		}
	}
}

// process 写一条记录并归还其预算。
func (w *Writer) process(r *Record) {
	if w.abandoned.Load() {
		w.drop(r, DropShutdownTimeout)
		return
	}
	w.mu.Lock()
	w.scratch = r.AppendNDJSON(w.scratch[:0])
	err := w.writeLine(w.scratch)
	if cap(w.scratch) > scratchKeepBytes {
		w.scratch = nil
	}
	w.mu.Unlock()
	switch {
	case w.abandoned.Load():
		// 刷盘超时后才完成的写入即使已落盘也计 shutdown_timeout：
		// Stop 已向调用方宣告放弃，这里接受计数上的不精确。
		w.drop(r, DropShutdownTimeout)
	case err != nil:
		w.drop(r, DropWriteError)
	default:
		w.stats.IncCaptured(r.RequestTruncated, r.ResponseTruncated)
		w.budget.Release(r.Reserved)
	}
}

func (w *Writer) currentName(hour string) string {
	return fmt.Sprintf("%s%s-%s-%04d%s", filePrefix, w.identity, hour, w.seq, fileSuffix)
}

// writeLine 以一次 Write 追加一行，必要时先轮转。调用方持有 mu。
func (w *Writer) writeLine(line []byte) error {
	hour := w.now().UTC().Format(hourLayout)
	rotate := w.limits().RotateBytes
	n := int64(len(line))
	if w.file != nil {
		if hour != w.fileHour || (rotate > 0 && w.fileSize > 0 && w.fileSize+n > rotate) {
			w.closeFile(true)
			w.seq++
		}
	}
	if w.file == nil {
		if err := w.open(hour); err != nil {
			return err
		}
	}
	written, err := w.file.Write(line)
	w.fileSize += int64(written)
	if err != nil {
		// 可能写了半行：换下一个序号，避免后续行与残行拼接。
		w.closeFile(false)
		w.seq++
		return err
	}
	return nil
}

// open 打开当前小时/序号的文件；同名文件已存在且非空时（同 identity 重启，
// 可能残留半行）顺延序号，绝不续写旧文件。
func (w *Writer) open(hour string) error {
	w.fileHour = hour
	for attempt := 0; attempt < maxOpenAttempts; attempt++ {
		name := filepath.Join(w.dir, w.currentName(hour))
		f, err := w.openFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		var size int64
		if st, err := f.Stat(); err == nil {
			size = st.Size()
		}
		if size > 0 {
			_ = f.Close()
			w.seq++
			continue
		}
		w.file = f
		w.fileName = filepath.Base(name)
		w.fileSize = size
		return nil
	}
	return errors.New("payloadspool: no free spool file sequence")
}

// closeFile 关闭活动文件；sync 为 true 时先 fsync。调用方持有 mu。
func (w *Writer) closeFile(sync bool) {
	if w.file == nil {
		return
	}
	if sync {
		_ = w.file.Sync()
	}
	_ = w.file.Close()
	w.file = nil
	w.fileName = ""
	w.fileSize = 0
}

type spoolEntry struct {
	name  string
	size  int64
	mtime time.Time
}

// isSpoolFile 判断 name 是否为格式正确的 spool 文件（任意 identity）：
// payloads-<identity>-<yyyymmddTHH>-<seq>.ndjson，identity 非空，seq 至少 4 位数字。
// 不匹配的文件一律不碰。
func isSpoolFile(name string) bool {
	if !strings.HasPrefix(name, filePrefix) || !strings.HasSuffix(name, fileSuffix) {
		return false
	}
	rest := strings.TrimSuffix(strings.TrimPrefix(name, filePrefix), fileSuffix)
	// rest = <identity>-<yyyymmddTHH>-<seq>
	dash := strings.LastIndexByte(rest, '-')
	if dash < 0 {
		return false
	}
	seq := rest[dash+1:]
	if len(seq) < 4 {
		return false
	}
	for _, c := range seq {
		if c < '0' || c > '9' {
			return false
		}
	}
	head := rest[:dash] // <identity>-<yyyymmddTHH>
	if len(head) < len(hourLayout)+2 || head[len(head)-len(hourLayout)-1] != '-' {
		return false
	}
	if _, err := time.Parse(hourLayout, head[len(head)-len(hourLayout):]); err != nil {
		return false
	}
	return true
}

// checkOnce 执行一次周期检查：关闭期释放句柄、跨小时关闭空闲活动文件、目录健康、
// 按年龄/总量清理、刷新统计。
func (w *Writer) checkOnce() {
	w.mu.Lock()
	defer w.mu.Unlock()
	lim := w.limits()
	if !lim.Enabled && len(w.ch) == 0 {
		w.closeFile(true)
	}
	// 安静实例：跨小时后没有新写入就不会在 writeLine 里轮转，活动文件永远不受年龄清理。
	// 这里主动 fsync+关闭并顺延序号，让它变成普通的已轮转文件。
	if w.file != nil && w.fileHour != w.now().UTC().Format(hourLayout) {
		w.closeFile(true)
		w.seq++
	}
	st, err := os.Stat(w.dir)
	dirOK := err == nil && st.IsDir()
	w.stats.SetSpoolDirOK(dirOK)
	var total int64
	if dirOK {
		total = w.cleanup(lim)
	}
	w.stats.SetSpoolBytes(total)
	w.lastSnap = w.stats.LogIfChanged(w.lastSnap, w.budget.Used())
}

// cleanup 清理目录内全部格式正确的 spool 文件（任意 identity，含历史容器遗留的），
// 本 writer 的活动文件除外：先按年龄删除，再在总量超限时按 mtime 从旧到新淘汰，
// 但 mtime 在 evictMinAge 内的文件不淘汰（可能是其他存活副本的活动文件）。
// 返回清理后的目录总字节（含活动文件）。
func (w *Writer) cleanup(lim Limits) int64 {
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		slog.Warn("payload_capture_spool_readdir_failed", "error", err.Error())
		return 0
	}
	var total int64
	if w.file != nil {
		total = w.fileSize
	}
	var cutoff time.Time
	if lim.SpoolMaxAge > 0 {
		cutoff = w.now().Add(-lim.SpoolMaxAge)
	}
	files := make([]spoolEntry, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !isSpoolFile(name) {
			continue
		}
		if w.file != nil && name == w.fileName {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if !cutoff.IsZero() && info.ModTime().Before(cutoff) {
			if w.remove(name) {
				w.stats.IncExpiredFile()
				continue
			}
		}
		files = append(files, spoolEntry{name: name, size: info.Size(), mtime: info.ModTime()})
		total += info.Size()
	}
	if lim.SpoolMaxTotalBytes > 0 && total > lim.SpoolMaxTotalBytes {
		recent := w.now().Add(-evictMinAge)
		sort.Slice(files, func(i, j int) bool {
			if !files[i].mtime.Equal(files[j].mtime) {
				return files[i].mtime.Before(files[j].mtime)
			}
			return files[i].name < files[j].name
		})
		for _, f := range files {
			if total <= lim.SpoolMaxTotalBytes {
				break
			}
			if f.mtime.After(recent) {
				continue
			}
			if !w.remove(f.name) {
				continue
			}
			total -= f.size
			w.stats.IncEvictedFile()
			w.stats.IncDrop(DropSpoolEvicted)
			slog.Warn("payload_capture_spool_evicted",
				"file", f.name,
				"bytes", f.size,
				"spool_bytes", total,
				"spool_max_total_bytes", lim.SpoolMaxTotalBytes,
			)
		}
	}
	return total
}

// remove 删除 dir 下的 name；文件已不存在视为未删除。
func (w *Writer) remove(name string) bool {
	if err := os.Remove(filepath.Join(w.dir, name)); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("payload_capture_spool_remove_failed", "file", name, "error", err.Error())
		}
		return false
	}
	return true
}
