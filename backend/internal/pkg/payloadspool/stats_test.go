package payloadspool

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

type captureHandler struct {
	mu    sync.Mutex
	lines []string
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *captureHandler) Handle(_ context.Context, r slog.Record) error {
	var sb strings.Builder
	_, _ = sb.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		_, _ = sb.WriteString(" " + a.Key + "=" + a.Value.String())
		return true
	})
	h.mu.Lock()
	h.lines = append(h.lines, sb.String())
	h.mu.Unlock()
	return nil
}
func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureHandler) WithGroup(string) slog.Handler      { return h }

func TestStatsLogIfChangedOnlyOnChange(t *testing.T) {
	h := &captureHandler{}
	old := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(old) })

	var s Stats
	prev := s.Snapshot()
	prev = s.LogIfChanged(prev, 0)
	if len(h.lines) != 0 {
		t.Fatalf("expected 0 lines, got %v", h.lines)
	}
	s.IncDrop(DropQueueFull)
	prev = s.LogIfChanged(prev, 0)
	if len(h.lines) != 1 || !strings.Contains(h.lines[0], "payload_capture_stats") || !strings.Contains(h.lines[0], "queue_full=1") {
		t.Fatalf("unexpected lines: %v", h.lines)
	}
	prev = s.LogIfChanged(prev, 0)
	if len(h.lines) != 1 {
		t.Fatalf("no change should not log: %v", h.lines)
	}
	s.LogIfChanged(prev, 42)
	if len(h.lines) != 2 {
		t.Fatalf("memory change should log: %v", h.lines)
	}
}

func TestStatsSnapshotCounts(t *testing.T) {
	var s Stats
	snap := s.Snapshot()
	for _, r := range []DropReason{DropQueueFull, DropMemoryBudget, DropWriteError, DropShutdownTimeout, DropSpoolEvicted} {
		if v, ok := snap.Dropped[string(r)]; !ok || v != 0 {
			t.Fatalf("missing zero key %s", r)
		}
	}
	s.IncCaptured(true, false)
	s.IncCaptured(false, true)
	s.IncDrop(DropWriteError)
	s.IncEvictedFile()
	s.IncExpiredFile()
	s.SetSpoolBytes(9)
	s.SetSpoolDirOK(true)
	snap = s.Snapshot()
	if snap.Captured != 2 || snap.RequestTruncated != 1 || snap.ResponseTruncated != 1 ||
		snap.Dropped["write_error"] != 1 || snap.SpoolEvictedFiles != 1 || snap.SpoolExpiredFiles != 1 ||
		snap.SpoolBytes != 9 || !snap.SpoolDirOK || snap.MemoryUsedBytes != 0 {
		t.Fatalf("bad snapshot %+v", snap)
	}
}
