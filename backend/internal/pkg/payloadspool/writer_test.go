package payloadspool

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testIdentity = "node-a_1"

func baseLimits() Limits {
	return Limits{
		Enabled:            true,
		MemoryMaxBytes:     128 << 20,
		SpoolMaxTotalBytes: 5 << 30,
		RotateBytes:        256 << 20,
		SpoolMaxAge:        24 * time.Hour,
	}
}

func newTestWriter(t *testing.T, dir string, lim func() Limits, now func() time.Time) *Writer {
	t.Helper()
	return NewWriter(WriterOptions{
		Dir:           dir,
		Limits:        lim,
		Now:           now,
		Identity:      testIdentity,
		CheckInterval: time.Hour,
	})
}

// reservedRecord 构造一条已从 w 的预算中预留 n 字节的记录。
func reservedRecord(t *testing.T, w *Writer, body string, n int64) *Record {
	t.Helper()
	if !w.Budget().TryReserve(n, 1<<40) {
		t.Fatalf("reserve %d failed", n)
	}
	return &Record{
		TraceID:      "trace-1",
		RequestID:    "req-1",
		CreatedAt:    time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC),
		Method:       "POST",
		Path:         "/v1/messages",
		Status:       200,
		RequestBody:  []byte(body),
		ResponseBody: []byte(`{"ok":true}`),
		Reserved:     n,
	}
}

// processQueued 在测试 goroutine 中同步处理队列里的全部条目（未 Start 时使用）。
func processQueued(w *Writer) {
	for {
		select {
		case r := <-w.ch:
			w.process(r)
		default:
			return
		}
	}
}

func spoolFiles(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "payloads-*.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(matches)
	return matches
}

func TestWriterWritesNDJSONWith0600(t *testing.T) {
	dir := t.TempDir()
	w := newTestWriter(t, dir, baseLimits, nil)
	w.Start()
	for i := 0; i < 2; i++ {
		if !w.Enqueue(reservedRecord(t, w, `{"model":"m","user":"alice@example.com"}`, 100)) {
			t.Fatal("enqueue failed")
		}
	}
	w.Stop()

	files := spoolFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("files=%v", files)
	}
	base := filepath.Base(files[0])
	if !strings.HasPrefix(base, "payloads-"+testIdentity+"-") {
		t.Fatalf("bad name %q", base)
	}
	st, err := os.Stat(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("perm=%v", st.Mode().Perm())
	}
	f, err := os.Open(files[0])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	lines := 0
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line %d: %v", lines, err)
		}
		if m["request_body"] != `{"model":"m","user":"alice@example.com"}` {
			t.Fatalf("request_body=%v", m["request_body"])
		}
		lines++
	}
	if lines != 2 {
		t.Fatalf("lines=%d", lines)
	}
	snap := w.Stats().Snapshot()
	if snap.Captured != 2 {
		t.Fatalf("captured=%d", snap.Captured)
	}
	if u := w.Budget().Used(); u != 0 {
		t.Fatalf("budget used=%d", u)
	}
	if w.file != nil {
		t.Fatal("file still open after Stop")
	}
}

func TestWriterRotatesBySizeAndHour(t *testing.T) {
	dir := t.TempDir()
	lim := baseLimits()
	lim.RotateBytes = 1 << 10
	var nowNanos atomic.Int64
	start := time.Date(2026, 11, 29, 10, 30, 0, 0, time.UTC)
	nowNanos.Store(start.UnixNano())
	now := func() time.Time { return time.Unix(0, nowNanos.Load()) }
	w := newTestWriter(t, dir, func() Limits { return lim }, now)

	body := strings.Repeat("x", 300)
	for i := 0; i < 5; i++ {
		if !w.Enqueue(reservedRecord(t, w, body, 10)) {
			t.Fatal("enqueue failed")
		}
	}
	processQueued(w)
	files := spoolFiles(t, dir)
	if len(files) < 3 {
		t.Fatalf("expected >=3 files, got %v", files)
	}
	for _, f := range files {
		if !strings.Contains(filepath.Base(f), "-20261129T10-") {
			t.Fatalf("unexpected hour in %q", f)
		}
		st, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		if st.Size() > lim.RotateBytes {
			t.Fatalf("%s size %d > rotate", f, st.Size())
		}
	}

	nowNanos.Store(start.Add(time.Hour).UnixNano())
	if !w.Enqueue(reservedRecord(t, w, "small", 10)) {
		t.Fatal("enqueue failed")
	}
	processQueued(w)
	after := spoolFiles(t, dir)
	if len(after) != len(files)+1 {
		t.Fatalf("expected new file after hour change: %v", after)
	}
	found := false
	for _, f := range after {
		if strings.Contains(filepath.Base(f), "-20261129T11-") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no T11 file in %v", after)
	}
	w.Stop()
	if w.Stats().Snapshot().Captured != 6 {
		t.Fatalf("captured=%d", w.Stats().Snapshot().Captured)
	}
	if u := w.Budget().Used(); u != 0 {
		t.Fatalf("budget used=%d", u)
	}
}

func writeAged(t *testing.T, dir, name string, size int, mtime time.Time) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(strings.Repeat("a", size)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return p
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func TestWriterAgeCleanupCountsExpired(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-25 * time.Hour)
	mine1 := writeAged(t, dir, "payloads-"+testIdentity+"-20261128T09-0000.ndjson", 10, old)
	mine2 := writeAged(t, dir, "payloads-"+testIdentity+"-20261128T09-0001.ndjson", 10, old)
	// 历史容器（hostname 每次部署都变）遗留的文件同样按年龄删除。
	prevIdentity := writeAged(t, dir, "payloads-oldhost-1-20261128T09-0000.ndjson", 10, old)
	freshForeign := writeAged(t, dir, "payloads-otherhost-1-20261129T09-0000.ndjson", 10, time.Now().Add(-time.Hour))
	// 不匹配 spool 格式的文件一律不碰。
	unrelated := []string{
		writeAged(t, dir, "notes.txt", 10, old),
		writeAged(t, dir, "payloads-x-20261128T09-01.ndjson", 10, old),
		writeAged(t, dir, "payloads-20261128T09-0000.ndjson", 10, old),
		writeAged(t, dir, "payloads-x-2026112xT09-0000.ndjson", 10, old),
		writeAged(t, dir, "payloads-x-20261128T09-0000.ndjson.tmp", 10, old),
	}

	w := newTestWriter(t, dir, baseLimits, time.Now)
	w.checkOnce()

	for _, p := range []string{mine1, mine2, prevIdentity} {
		if exists(p) {
			t.Fatalf("expired file %s not deleted", p)
		}
	}
	for _, p := range append(unrelated, freshForeign) {
		if !exists(p) {
			t.Fatalf("%s wrongly deleted", p)
		}
	}
	snap := w.Stats().Snapshot()
	if snap.SpoolExpiredFiles != 3 {
		t.Fatalf("expired=%d", snap.SpoolExpiredFiles)
	}
	if snap.Dropped[string(DropSpoolEvicted)] != 0 || snap.SpoolEvictedFiles != 0 {
		t.Fatalf("evicted counted: %+v", snap)
	}
	if snap.SpoolBytes != 10 {
		t.Fatalf("spool bytes=%d", snap.SpoolBytes)
	}
	if !snap.SpoolDirOK {
		t.Fatal("spool dir should be ok")
	}
}

func TestWriterTotalCleanupEvictsByMtimeAcrossIdentities(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-3 * time.Hour)
	ownOlder := writeAged(t, dir, "payloads-"+testIdentity+"-20261129T07-0000.ndjson", 400, base)
	prev := writeAged(t, dir, "payloads-oldhost-1-20261129T07-0000.ndjson", 400, base.Add(time.Minute))
	ownNewer := writeAged(t, dir, "payloads-"+testIdentity+"-20261129T08-0001.ndjson", 400, base.Add(time.Hour))
	unrelated := writeAged(t, dir, "notes.txt", 5000, base.Add(-time.Hour))

	lim := baseLimits()
	lim.SpoolMaxTotalBytes = 500
	w := newTestWriter(t, dir, func() Limits { return lim }, time.Now)
	w.checkOnce()

	// 纯 mtime 顺序：本 identity 更旧的先删，然后是历史 identity 的。
	if exists(ownOlder) || exists(prev) {
		t.Fatal("oldest files not evicted in mtime order")
	}
	if !exists(ownNewer) || !exists(unrelated) {
		t.Fatal("wrong file evicted")
	}
	snap := w.Stats().Snapshot()
	if snap.SpoolEvictedFiles != 2 || snap.Dropped[string(DropSpoolEvicted)] != 2 {
		t.Fatalf("snap=%+v", snap)
	}
	if snap.SpoolBytes != 400 {
		t.Fatalf("spool bytes=%d", snap.SpoolBytes)
	}
}

func TestWriterTotalCleanupSkipsRecentForeignFile(t *testing.T) {
	dir := t.TempDir()
	recentForeign := writeAged(t, dir, "payloads-otherhost-1-20261129T10-0000.ndjson", 400, time.Now().Add(-30*time.Second))
	oldForeign := writeAged(t, dir, "payloads-otherhost-1-20261129T08-0000.ndjson", 400, time.Now().Add(-2*time.Hour))

	lim := baseLimits()
	lim.SpoolMaxTotalBytes = 100
	w := newTestWriter(t, dir, func() Limits { return lim }, time.Now)
	w.checkOnce()

	if exists(oldForeign) {
		t.Fatal("old foreign file not evicted")
	}
	if !exists(recentForeign) {
		t.Fatal("recent foreign file (possibly live replica's active file) evicted")
	}
	snap := w.Stats().Snapshot()
	if snap.SpoolEvictedFiles != 1 || snap.SpoolBytes != 400 {
		t.Fatalf("snap=%+v", snap)
	}
}

func TestWriterOpenSkipsExistingNonEmptyFile(t *testing.T) {
	dir := t.TempDir()
	now := func() time.Time { return time.Date(2026, 11, 29, 10, 30, 0, 0, time.UTC) }
	// 同 identity 崩溃重启：旧文件以半行结尾。
	stale := filepath.Join(dir, "payloads-"+testIdentity+"-20261129T10-0000.ndjson")
	if err := os.WriteFile(stale, []byte(`{"v":1,"trace_id":"tr`), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "payloads-"+testIdentity+"-20261129T10-0001.ndjson")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w := newTestWriter(t, dir, baseLimits, now)
	if !w.Enqueue(reservedRecord(t, w, "x", 10)) {
		t.Fatal("enqueue failed")
	}
	processQueued(w)
	w.Stop()
	b, err := os.ReadFile(stale)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"v":1,"trace_id":"tr` {
		t.Fatalf("stale file appended: %q", b)
	}
	b, err = os.ReadFile(empty)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("new line not in empty seq file: %q %v", b, err)
	}
}

func TestWriterTotalCleanupEvictsOldest(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-3 * time.Hour)
	f0 := writeAged(t, dir, "payloads-"+testIdentity+"-20261129T07-0000.ndjson", 400, base)
	f1 := writeAged(t, dir, "payloads-"+testIdentity+"-20261129T08-0001.ndjson", 400, base.Add(time.Hour))
	f2 := writeAged(t, dir, "payloads-"+testIdentity+"-20261129T09-0002.ndjson", 400, base.Add(2*time.Hour))

	lim := baseLimits()
	lim.SpoolMaxTotalBytes = 900
	w := newTestWriter(t, dir, func() Limits { return lim }, time.Now)
	w.checkOnce()

	if exists(f0) {
		t.Fatal("oldest file not evicted")
	}
	if !exists(f1) || !exists(f2) {
		t.Fatal("newer files wrongly evicted")
	}
	snap := w.Stats().Snapshot()
	if snap.SpoolEvictedFiles != 1 || snap.Dropped[string(DropSpoolEvicted)] != 1 {
		t.Fatalf("snap=%+v", snap)
	}
	if snap.SpoolBytes != 800 {
		t.Fatalf("spool bytes=%d", snap.SpoolBytes)
	}
}

func TestWriterCleanupKeepsActiveFile(t *testing.T) {
	dir := t.TempDir()
	lim := baseLimits()
	lim.SpoolMaxTotalBytes = 1
	lim.SpoolMaxAge = time.Nanosecond
	w := newTestWriter(t, dir, func() Limits { return lim }, time.Now)
	if !w.Enqueue(reservedRecord(t, w, "hello", 10)) {
		t.Fatal("enqueue failed")
	}
	processQueued(w)
	files := spoolFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("files=%v", files)
	}
	w.checkOnce()
	if !exists(files[0]) {
		t.Fatal("active file deleted")
	}
	snap := w.Stats().Snapshot()
	if snap.SpoolEvictedFiles != 0 || snap.SpoolExpiredFiles != 0 {
		t.Fatalf("snap=%+v", snap)
	}
	if snap.SpoolBytes <= 0 {
		t.Fatalf("active file not counted: %d", snap.SpoolBytes)
	}
	w.Stop()
}

func TestWriterMissingDirCountsWriteError(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "absent")
	w := newTestWriter(t, dir, baseLimits, nil)
	w.Start()
	for i := 0; i < 3; i++ {
		if !w.Enqueue(reservedRecord(t, w, "x", 10)) {
			t.Fatal("enqueue failed")
		}
	}
	w.Stop()
	w.checkOnce()
	snap := w.Stats().Snapshot()
	if snap.Dropped[string(DropWriteError)] != 3 {
		t.Fatalf("write_error=%d", snap.Dropped[string(DropWriteError)])
	}
	if snap.Captured != 0 {
		t.Fatalf("captured=%d", snap.Captured)
	}
	if exists(dir) {
		t.Fatal("dir must not be created")
	}
	if snap.SpoolDirOK {
		t.Fatal("SpoolDirOK should be false")
	}
	if u := w.Budget().Used(); u != 0 {
		t.Fatalf("budget used=%d", u)
	}
}

func TestWriterQueueFullDropsWithoutBlocking(t *testing.T) {
	w := newTestWriter(t, t.TempDir(), baseLimits, nil)
	for i := 0; i < QueueSlots; i++ {
		if !w.Enqueue(reservedRecord(t, w, "x", 10)) {
			t.Fatalf("enqueue %d failed", i)
		}
	}
	extra := reservedRecord(t, w, "x", 10)
	begin := time.Now()
	ok := w.Enqueue(extra)
	elapsed := time.Since(begin)
	if ok {
		t.Fatal("enqueue into full queue succeeded")
	}
	if elapsed >= 10*time.Millisecond {
		t.Fatalf("enqueue blocked for %v", elapsed)
	}
	snap := w.Stats().Snapshot()
	if snap.Dropped[string(DropQueueFull)] != 1 {
		t.Fatalf("queue_full=%d", snap.Dropped[string(DropQueueFull)])
	}
	if u := w.Budget().Used(); u != int64(QueueSlots)*10 {
		t.Fatalf("budget used=%d", u)
	}
	// 未 Start 的 Stop 也要归还队列中全部预算。
	w.Stop()
	if u := w.Budget().Used(); u != 0 {
		t.Fatalf("budget used after stop=%d", u)
	}
	if got := w.Stats().Snapshot().Dropped[string(DropShutdownTimeout)]; got != int64(QueueSlots) {
		t.Fatalf("shutdown_timeout=%d", got)
	}
}

func TestWriterEnqueueAfterStopDrops(t *testing.T) {
	w := newTestWriter(t, t.TempDir(), baseLimits, nil)
	w.Start()
	w.Stop()
	w.Stop() // 幂等
	if w.Enqueue(reservedRecord(t, w, "x", 10)) {
		t.Fatal("enqueue after stop succeeded")
	}
	if got := w.Stats().Snapshot().Dropped[string(DropShutdownTimeout)]; got != 1 {
		t.Fatalf("shutdown_timeout=%d", got)
	}
	if u := w.Budget().Used(); u != 0 {
		t.Fatalf("budget used=%d", u)
	}
}

func TestWriterConcurrentEnqueueAndStop(t *testing.T) {
	w := newTestWriter(t, t.TempDir(), baseLimits, nil)
	w.Start()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				w.Budget().TryReserve(10, 1<<40)
				w.Enqueue(&Record{RequestBody: []byte("x"), Reserved: 10})
			}
		}()
	}
	w.Stop()
	wg.Wait()
	if u := w.Budget().Used(); u != 0 {
		t.Fatalf("budget used=%d", u)
	}
	snap := w.Stats().Snapshot()
	total := snap.Captured
	for _, v := range snap.Dropped {
		total += v
	}
	if total != 8*200 {
		t.Fatalf("accounted %d of %d", total, 8*200)
	}
}

type blockingFile struct {
	*os.File
	entered chan struct{}
	once    *sync.Once
	release chan struct{}
}

func (b blockingFile) Write(p []byte) (int, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return b.File.Write(p)
}

func TestWriterStopFlushTimeoutIndependent(t *testing.T) {
	dir := t.TempDir()
	w := newTestWriter(t, dir, baseLimits, nil)
	w.flushTimeout = 100 * time.Millisecond
	entered := make(chan struct{})
	release := make(chan struct{})
	once := &sync.Once{}
	w.openFile = func(name string, flag int, perm os.FileMode) (spoolFile, error) {
		f, err := os.OpenFile(name, flag, perm)
		if err != nil {
			return nil, err
		}
		return blockingFile{File: f, entered: entered, once: once, release: release}, nil
	}
	w.Start()
	if !w.Enqueue(reservedRecord(t, w, "first", 10)) {
		t.Fatal("enqueue failed")
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("write never started")
	}
	for i := 0; i < 4; i++ {
		if !w.Enqueue(reservedRecord(t, w, "rest", 10)) {
			t.Fatal("enqueue failed")
		}
	}

	begin := time.Now()
	w.Stop()
	elapsed := time.Since(begin)
	if elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("Stop took %v", elapsed)
	}
	if got := w.Stats().Snapshot().Dropped[string(DropShutdownTimeout)]; got != 4 {
		t.Fatalf("shutdown_timeout after stop=%d", got)
	}

	close(release)
	select {
	case <-w.done:
	case <-time.After(5 * time.Second):
		t.Fatal("writer goroutine did not exit")
	}
	snap := w.Stats().Snapshot()
	if snap.Dropped[string(DropShutdownTimeout)] != 5 {
		t.Fatalf("shutdown_timeout=%d", snap.Dropped[string(DropShutdownTimeout)])
	}
	if snap.Captured != 0 {
		t.Fatalf("captured=%d", snap.Captured)
	}
	if u := w.Budget().Used(); u != 0 {
		t.Fatalf("budget used=%d", u)
	}
}

func TestWriterClosesFileWhenDisabled(t *testing.T) {
	dir := t.TempDir()
	var enabled atomic.Bool
	enabled.Store(true)
	lim := func() Limits {
		l := baseLimits()
		l.Enabled = enabled.Load()
		return l
	}
	w := newTestWriter(t, dir, lim, nil)
	if !w.Enqueue(reservedRecord(t, w, "x", 10)) {
		t.Fatal("enqueue failed")
	}
	processQueued(w)
	if w.file == nil {
		t.Fatal("file should be open after write")
	}
	w.checkOnce()
	if w.file == nil {
		t.Fatal("file closed while enabled")
	}
	enabled.Store(false)
	w.checkOnce()
	if w.file != nil {
		t.Fatal("file handle kept while disabled")
	}
	w.Stop()
}

func TestSanitizeIdentity(t *testing.T) {
	if got := sanitizeIdentity("host/a b:1-2.x"); got != "host_a_b_1-2.x" {
		t.Fatalf("got %q", got)
	}
	if got := sanitizeIdentity(""); got != "unknown" {
		t.Fatalf("got %q", got)
	}
}

func TestWriterQuietInstanceClosesActiveFileAcrossHour(t *testing.T) {
	dir := t.TempDir()
	var nowNanos atomic.Int64
	start := time.Date(2026, 11, 29, 10, 30, 0, 0, time.UTC)
	nowNanos.Store(start.UnixNano())
	now := func() time.Time { return time.Unix(0, nowNanos.Load()).UTC() }
	lim := baseLimits()
	lim.SpoolMaxAge = 2 * time.Hour
	w := newTestWriter(t, dir, func() Limits { return lim }, now)
	if !w.Enqueue(reservedRecord(t, w, `{"a":1}`, 10)) {
		t.Fatal("enqueue failed")
	}
	processQueued(w)
	files := spoolFiles(t, dir)
	if len(files) != 1 || w.file == nil {
		t.Fatalf("files=%v open=%v", files, w.file != nil)
	}
	// mtime 与注入时钟对齐，便于判断年龄。
	if err := os.Chtimes(files[0], start, start); err != nil {
		t.Fatal(err)
	}

	// 同一小时内检查：活动文件保持打开。
	nowNanos.Store(start.Add(20 * time.Minute).UnixNano())
	w.checkOnce()
	if w.file == nil {
		t.Fatal("active file closed within the same hour")
	}

	// 跨小时且没有新写入：文件被关闭、序号顺延。
	nowNanos.Store(start.Add(40 * time.Minute).UnixNano())
	w.checkOnce()
	if w.file != nil || w.seq != 1 {
		t.Fatalf("file still open=%v seq=%d", w.file != nil, w.seq)
	}
	if !exists(files[0]) {
		t.Fatal("rotated file removed before max age")
	}

	// 超过 SpoolMaxAge：已关闭的文件按年龄删除。
	nowNanos.Store(start.Add(2*time.Hour + time.Minute).UnixNano())
	w.checkOnce()
	if exists(files[0]) {
		t.Fatal("idle file never aged out")
	}
	if got := w.Stats().Snapshot().SpoolExpiredFiles; got != 1 {
		t.Fatalf("expired=%d", got)
	}
	w.Stop()
}
