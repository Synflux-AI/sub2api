package proxymetrics

import (
	"bytes"
	"context"
	"net"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeConn struct {
	reads  bytes.Buffer
	writes bytes.Buffer
	closed bool
}

func (f *fakeConn) Read(p []byte) (int, error)  { return f.reads.Read(p) }
func (f *fakeConn) Write(p []byte) (int, error) { return f.writes.Write(p) }
func (f *fakeConn) Close() error                { f.closed = true; return nil }
func (f *fakeConn) LocalAddr() net.Addr         { return nil }
func (f *fakeConn) RemoteAddr() net.Addr        { return nil }
func (f *fakeConn) SetDeadline(time.Time) error { return nil }
func (f *fakeConn) SetReadDeadline(time.Time) error {
	return nil
}
func (f *fakeConn) SetWriteDeadline(time.Time) error { return nil }

func TestCountingConnRecordsBytesAndConns(t *testing.T) {
	c := NewCollector()
	raw := &fakeConn{}
	_, _ = raw.reads.WriteString("downstream")
	conn := WrapConnWithCollector(raw, 7, c)

	if _, err := conn.Write([]byte("up")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 10)
	if _, err := conn.Read(buf); err != nil {
		t.Fatal(err)
	}

	snap := c.Snapshot(7)
	if snap.ActiveConns != 1 {
		t.Fatalf("active conns = %d, want 1", snap.ActiveConns)
	}
	if snap.TxBytes != 2 || snap.RxBytes != 10 {
		t.Fatalf("tx/rx = %d/%d, want 2/10", snap.TxBytes, snap.RxBytes)
	}

	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if got := c.Snapshot(7).ActiveConns; got != 0 {
		t.Fatalf("active conns after double close = %d, want 0", got)
	}
}

func TestWrapConnRejectsZeroProxyIDAndDoubleWrap(t *testing.T) {
	c := NewCollector()
	raw := &fakeConn{}
	if got := WrapConnWithCollector(raw, 0, c); got != raw {
		t.Fatal("proxyID 0 should return original conn")
	}
	first := WrapConnWithCollector(raw, 3, c)
	if got := WrapConnWithCollector(first, 3, c); got != first {
		t.Fatal("double wrap should return existing counting conn")
	}
	if got := c.Snapshot(3).ActiveConns; got != 1 {
		t.Fatalf("active conns = %d, want 1", got)
	}
}

func TestReleaseConnNeverGoesNegative(t *testing.T) {
	c := NewCollector()
	c.AcquireConn(1)
	c.ReleaseConn(1)
	c.ReleaseConn(1)
	if got := c.Snapshot(1).ActiveConns; got != 0 {
		t.Fatalf("active conns = %d, want 0", got)
	}
}

func TestSnapshotRatesAndPeaks(t *testing.T) {
	c := NewCollector()
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }

	c.RecordTX(1, 1000)
	c.RecordRX(1, 2000)

	snap := c.SnapshotAt(1, now)
	if snap.TxBps != 1000 || snap.RxBps != 2000 {
		t.Fatalf("bps = %d/%d, want 1000/2000", snap.TxBps, snap.RxBps)
	}
	if snap.Peak1mTxBps != 1000 || snap.Peak5mRxBps != 2000 {
		t.Fatalf("peaks = %d/%d, want 1000/2000", snap.Peak1mTxBps, snap.Peak5mRxBps)
	}

	// 61 秒后 1 分钟峰值过期，5 分钟峰值仍在。
	later := now.Add(61 * time.Second)
	snap = c.SnapshotAt(1, later)
	if snap.TxBps != 0 || snap.Peak1mTxBps != 0 {
		t.Fatalf("after 61s tx = %d peak1m = %d, want 0/0", snap.TxBps, snap.Peak1mTxBps)
	}
	if snap.Peak5mTxBps != 1000 {
		t.Fatalf("after 61s peak5m = %d, want 1000", snap.Peak5mTxBps)
	}

	// 301 秒后全部桶过期。
	snap = c.SnapshotAt(1, now.Add(301*time.Second))
	if snap.Peak5mTxBps != 0 {
		t.Fatalf("after 301s peak5m = %d, want 0", snap.Peak5mTxBps)
	}
}

func TestBucketSlotRolloverResetsStaleBytes(t *testing.T) {
	c := NewCollector()
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }

	c.RecordTX(1, 500)
	// 300 秒后命中同一槽位，必须清零后重新计数。
	now = now.Add(300 * time.Second)
	c.RecordTX(1, 7)

	snap := c.SnapshotAt(1, now)
	if snap.TxBps != 7 {
		t.Fatalf("tx bps after rollover = %d, want 7", snap.TxBps)
	}
	if snap.TxBytes != 507 {
		t.Fatalf("cumulative tx = %d, want 507", snap.TxBytes)
	}
}

func TestEvictIdleEntries(t *testing.T) {
	c := NewCollector()
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }

	c.RecordTX(1, 10)
	c.AcquireConn(2)
	c.RecordTX(3, 10)
	c.ReleaseConn(3)

	c.EvictIdleAt(now.Add(DefaultIdleTTL + time.Second))
	if c.HasProxy(1) {
		t.Fatal("idle proxy 1 should be evicted")
	}
	if !c.HasProxy(2) {
		t.Fatal("proxy 2 has an active conn and must be kept")
	}
	if c.HasProxy(3) {
		t.Fatal("idle proxy 3 should be evicted")
	}
}

func TestMaxTrackedProxiesEvictsOldestIdle(t *testing.T) {
	c := NewCollector()
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	c.maxProxies = 2

	c.RecordTX(1, 1)
	now = now.Add(time.Second)
	c.RecordTX(2, 1)
	now = now.Add(time.Second)
	c.RecordTX(3, 1)

	if len(c.entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(c.entries))
	}
	if c.HasProxy(1) || !c.HasProxy(2) || !c.HasProxy(3) {
		t.Fatalf("expected oldest idle entry 1 evicted, got %v", c.HasProxy(1))
	}
}

func TestUploadTraceRecordsLatency(t *testing.T) {
	c := NewCollector()
	ctx := WithUploadTraceForCollector(context.Background(), 9, c)
	trace := httptrace.ContextClientTrace(ctx)
	if trace == nil || trace.GotConn == nil || trace.WroteRequest == nil {
		t.Fatal("upload trace hooks missing")
	}
	trace.GotConn(httptrace.GotConnInfo{})
	time.Sleep(2 * time.Millisecond)
	trace.WroteRequest(httptrace.WroteRequestInfo{})

	snap := c.Snapshot(9)
	if snap.UploadSampleCount != 1 {
		t.Fatalf("sample count = %d, want 1", snap.UploadSampleCount)
	}
	if snap.UploadP50Ms == nil || *snap.UploadP50Ms < 1 {
		t.Fatalf("p50 = %v, want >= 1ms", snap.UploadP50Ms)
	}
}

func TestUploadTraceIgnoresFailedWrites(t *testing.T) {
	c := NewCollector()
	ctx := WithUploadTraceForCollector(context.Background(), 9, c)
	trace := httptrace.ContextClientTrace(ctx)
	trace.GotConn(httptrace.GotConnInfo{})
	trace.WroteRequest(httptrace.WroteRequestInfo{Err: context.Canceled})
	if got := c.Snapshot(9).UploadSampleCount; got != 0 {
		t.Fatalf("sample count = %d, want 0", got)
	}
}

func TestUploadTraceComposesExistingTrace(t *testing.T) {
	c := NewCollector()
	var existingCalled bool
	base := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) { existingCalled = true },
	})
	ctx := WithUploadTraceForCollector(base, 4, c)
	trace := httptrace.ContextClientTrace(ctx)
	trace.GotConn(httptrace.GotConnInfo{})
	trace.WroteRequest(httptrace.WroteRequestInfo{})
	if !existingCalled {
		t.Fatal("existing ClientTrace must still be invoked")
	}
	if got := c.Snapshot(4).UploadSampleCount; got != 1 {
		t.Fatalf("sample count = %d, want 1", got)
	}
}

func TestUploadPercentilesAndWindow(t *testing.T) {
	c := NewCollector()
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }

	for i := int64(1); i <= 100; i++ {
		c.RecordUploadLatency(5, time.Duration(i)*time.Millisecond)
	}
	snap := c.SnapshotAt(5, now)
	if snap.UploadP50Ms == nil || *snap.UploadP50Ms != 50 {
		t.Fatalf("p50 = %v, want 50", snap.UploadP50Ms)
	}
	if snap.UploadP95Ms == nil || *snap.UploadP95Ms != 95 {
		t.Fatalf("p95 = %v, want 95", snap.UploadP95Ms)
	}
	if snap.UploadSampleCount != 100 {
		t.Fatalf("count = %d, want 100", snap.UploadSampleCount)
	}

	expired := c.SnapshotAt(5, now.Add(DefaultUploadWindow+time.Second))
	if expired.UploadSampleCount != 0 || expired.UploadP50Ms != nil || expired.UploadP95Ms != nil {
		t.Fatalf("expired window should be empty: %+v", expired)
	}
}

func TestUploadSampleRingIsBounded(t *testing.T) {
	c := NewCollector()
	c.maxSamples = 3
	for i := 0; i < 10; i++ {
		c.RecordUploadLatency(1, time.Millisecond)
	}
	c.mu.RLock()
	entry := c.entries[1]
	c.mu.RUnlock()
	entry.mu.Lock()
	n := len(entry.uploadSamples)
	entry.mu.Unlock()
	if n != 3 {
		t.Fatalf("ring length = %d, want 3", n)
	}
}

func TestRegisterAndResolveProxyURL(t *testing.T) {
	c := NewCollector()
	c.RegisterProxyURL(11, "SOCKS5://User:Pass@Proxy.Example.com:1080/path?q=1")

	if got := c.ResolveProxyID(context.Background(), "socks5h://User:Pass@proxy.example.com"); got != 11 {
		t.Fatalf("resolve by canonical URL = %d, want 11", got)
	}
	u, _ := url.Parse("socks5h://User:Pass@proxy.example.com:1080")
	if got := c.ResolveProxyIDFromURL(context.Background(), u); got != 11 {
		t.Fatalf("resolve by url.URL = %d, want 11", got)
	}

	// context 优先。
	ctx := WithProxyID(context.Background(), 22)
	if got := c.ResolveProxyID(ctx, "socks5h://User:Pass@proxy.example.com"); got != 22 {
		t.Fatalf("context proxy id = %d, want 22", got)
	}

	// 地址变更后旧键失效。
	c.RegisterProxyURL(11, "socks5h://User:Pass@other.example.com:1080")
	if got := c.ResolveProxyID(context.Background(), "socks5h://User:Pass@proxy.example.com"); got != 0 {
		t.Fatalf("old URL should be removed, got %d", got)
	}
	if got := c.ResolveProxyID(context.Background(), "socks5h://User:Pass@other.example.com"); got != 11 {
		t.Fatalf("new URL resolve = %d, want 11", got)
	}
}

func TestRemoveProxyClearsEntryAndMapping(t *testing.T) {
	c := NewCollector()
	c.RegisterProxyURL(11, "http://proxy.example.com:8080")
	c.RecordTX(11, 10)
	c.RemoveProxy(11)

	if c.HasProxy(11) {
		t.Fatal("entry should be removed")
	}
	if got := c.ResolveProxyID(context.Background(), "http://proxy.example.com:8080"); got != 0 {
		t.Fatalf("mapping should be removed, got %d", got)
	}
}

func TestCanonicalProxyURL(t *testing.T) {
	cases := map[string]string{
		"HTTP://Proxy.Example.com:80":              "http://proxy.example.com",
		"https://proxy.example.com:443/":           "https://proxy.example.com",
		"socks5://proxy.example.com:1080":          "socks5h://proxy.example.com",
		"socks5h://u:p@proxy.example.com:1081/x?y": "socks5h://u:p@proxy.example.com:1081",
	}
	for raw, want := range cases {
		got, ok := CanonicalProxyURL(raw)
		if !ok {
			t.Fatalf("canonical %q failed", raw)
		}
		if got != want {
			t.Fatalf("canonical %q = %q, want %q", raw, got, want)
		}
	}
	if _, ok := CanonicalProxyURL(""); ok {
		t.Fatal("empty URL should not canonicalize")
	}
}

func TestPrometheusOutputAndLabelSecurity(t *testing.T) {
	c := NewCollector()
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	c.RegisterProxyURL(42, "socks5h://user:secret@proxy.example.com:1080")
	c.RecordTX(42, 300)
	c.RecordRX(42, 400)
	c.RecordUploadLatency(42, 120*time.Millisecond)

	out := c.RenderPrometheusAt(now)
	for _, want := range []string{
		`sub2api_proxy_active_connections{proxy_id="42"}`,
		`sub2api_proxy_tx_bytes_total{proxy_id="42"} 300`,
		`sub2api_proxy_rx_bytes_total{proxy_id="42"} 400`,
		`sub2api_proxy_upload_duration_ms_bucket{proxy_id="42",le="250"} 1`,
		`sub2api_proxy_upload_duration_ms_sum{proxy_id="42"} 120`,
		`sub2api_proxy_upload_p95_ms{proxy_id="42"} 120`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("prometheus output missing %q:\n%s", want, out)
		}
	}
	for _, forbidden := range []string{"secret", "user:", "proxy.example.com"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("prometheus output leaks %q:\n%s", forbidden, out)
		}
	}

	c.RemoveProxy(42)
	if out := c.RenderPrometheusAt(now); strings.Contains(out, `proxy_id="42"`) {
		t.Fatalf("removed proxy still exported:\n%s", out)
	}
}

func TestConcurrentRecordAndSnapshot(t *testing.T) {
	c := NewCollector()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				c.RecordTX(id, 3)
				c.RecordRX(id, 5)
				c.RecordUploadLatency(id, time.Millisecond)
				c.Snapshot(id)
				c.RenderPrometheus()
			}
		}(int64(i + 1))
	}
	wg.Wait()
	if got := len(c.SnapshotAll()); got != 8 {
		t.Fatalf("snapshots = %d, want 8", got)
	}
}
