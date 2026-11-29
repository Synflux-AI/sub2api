package payloadspool

import (
	"log/slog"
	"reflect"
	"sync/atomic"
)

// DropReason 是留存被丢弃的原因。
type DropReason string

const (
	DropQueueFull       DropReason = "queue_full"
	DropMemoryBudget    DropReason = "memory_budget"
	DropWriteError      DropReason = "write_error"
	DropShutdownTimeout DropReason = "shutdown_timeout"
	DropSpoolEvicted    DropReason = "spool_evicted"
)

var allDropReasons = []DropReason{
	DropQueueFull, DropMemoryBudget, DropWriteError, DropShutdownTimeout, DropSpoolEvicted,
}

// Stats 是进程内原子计数器。
type Stats struct {
	captured          atomic.Int64
	requestTruncated  atomic.Int64
	responseTruncated atomic.Int64
	dropped           [5]atomic.Int64
	evictedFiles      atomic.Int64
	expiredFiles      atomic.Int64
	spoolBytes        atomic.Int64
	spoolDirOK        atomic.Bool
}

// StatsSnapshot 是计数器的一次快照。MemoryUsedBytes 由调用方从 Budget 填入。
type StatsSnapshot struct {
	Captured          int64            `json:"captured"`
	RequestTruncated  int64            `json:"request_truncated"`
	ResponseTruncated int64            `json:"response_truncated"`
	Dropped           map[string]int64 `json:"dropped"`
	SpoolEvictedFiles int64            `json:"spool_evicted_files"`
	SpoolExpiredFiles int64            `json:"spool_expired_files"`
	MemoryUsedBytes   int64            `json:"memory_used_bytes"`
	SpoolBytes        int64            `json:"spool_bytes"`
	SpoolDirOK        bool             `json:"spool_dir_ok"`
}

func (s *Stats) IncCaptured(reqTrunc, respTrunc bool) {
	s.captured.Add(1)
	if reqTrunc {
		s.requestTruncated.Add(1)
	}
	if respTrunc {
		s.responseTruncated.Add(1)
	}
}

func (s *Stats) IncDrop(r DropReason) {
	for i, k := range allDropReasons {
		if k == r {
			s.dropped[i].Add(1)
			return
		}
	}
}

func (s *Stats) IncEvictedFile()       { s.evictedFiles.Add(1) }
func (s *Stats) IncExpiredFile()       { s.expiredFiles.Add(1) }
func (s *Stats) SetSpoolBytes(n int64) { s.spoolBytes.Store(n) }
func (s *Stats) SetSpoolDirOK(ok bool) { s.spoolDirOK.Store(ok) }

// Snapshot 返回当前计数；Dropped 恒含全部五个原因键。MemoryUsedBytes 留 0。
func (s *Stats) Snapshot() StatsSnapshot {
	dropped := make(map[string]int64, len(allDropReasons))
	for i, k := range allDropReasons {
		dropped[string(k)] = s.dropped[i].Load()
	}
	return StatsSnapshot{
		Captured:          s.captured.Load(),
		RequestTruncated:  s.requestTruncated.Load(),
		ResponseTruncated: s.responseTruncated.Load(),
		Dropped:           dropped,
		SpoolEvictedFiles: s.evictedFiles.Load(),
		SpoolExpiredFiles: s.expiredFiles.Load(),
		SpoolBytes:        s.spoolBytes.Load(),
		SpoolDirOK:        s.spoolDirOK.Load(),
	}
}

// LogIfChanged 取新快照（填入 memoryUsed），与 prev 不同才输出一行
// payload_capture_stats 日志（不含任何 body），并返回新快照。
func (s *Stats) LogIfChanged(prev StatsSnapshot, memoryUsed int64) StatsSnapshot {
	cur := s.Snapshot()
	cur.MemoryUsedBytes = memoryUsed
	if reflect.DeepEqual(prev, cur) {
		return cur
	}
	attrs := []any{
		"captured", cur.Captured,
		"request_truncated", cur.RequestTruncated,
		"response_truncated", cur.ResponseTruncated,
	}
	for _, k := range allDropReasons {
		attrs = append(attrs, string(k), cur.Dropped[string(k)])
	}
	attrs = append(attrs,
		"spool_evicted_files", cur.SpoolEvictedFiles,
		"spool_expired_files", cur.SpoolExpiredFiles,
		"memory_used_bytes", cur.MemoryUsedBytes,
		"spool_bytes", cur.SpoolBytes,
		"spool_dir_ok", cur.SpoolDirOK,
	)
	slog.Info("payload_capture_stats", attrs...)
	return cur
}
