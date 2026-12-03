package proxymetrics

import (
	"testing"
	"time"
)

// setClock 把采集器的时钟固定在 ts。
func setClock(c *Collector, ts time.Time) {
	c.now = func() time.Time { return ts }
}

func TestCollectMinuteAlignsToMinuteBoundary(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	c := NewCollector()

	// 59.999s 仍属于 [03:04:00, 03:05:00)。
	setClock(c, base.Add(59999*time.Millisecond))
	c.RecordTX(1, 100)

	// 60.000s 落在下一分钟。
	setClock(c, base.Add(60*time.Second))
	c.RecordTX(1, 200)

	cur := c.CollectMinute(base)
	if len(cur) != 1 {
		t.Fatalf("minute rows = %d, want 1", len(cur))
	}
	if cur[0].ProxyID != 1 || !cur[0].BucketTS.Equal(base) {
		t.Fatalf("row = %+v, want proxy 1 at %s", cur[0], base)
	}
	if cur[0].TxBytes != 100 {
		t.Fatalf("tx = %d, want 100", cur[0].TxBytes)
	}

	next := c.CollectMinute(base.Add(time.Minute))
	if len(next) != 1 || next[0].TxBytes != 200 {
		t.Fatalf("next minute rows = %+v, want one row with tx 200", next)
	}

	// 未对齐的 start 会被截断到分钟。
	shifted := c.CollectMinute(base.Add(30 * time.Second))
	if len(shifted) != 1 || !shifted[0].BucketTS.Equal(base) {
		t.Fatalf("shifted start rows = %+v, want truncation to %s", shifted, base)
	}
}

func TestCollectMinuteSumsAndPeaks(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	c := NewCollector()

	setClock(c, base)
	c.RecordTX(1, 100)
	c.RecordRX(1, 10)
	c.RecordTX(1, 50) // 同一秒内累加

	setClock(c, base.Add(2*time.Second))
	c.RecordTX(1, 300)
	c.RecordRX(1, 900)

	setClock(c, base.Add(59*time.Second))
	c.RecordTX(1, 20)

	rows := c.CollectMinute(base)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	got := rows[0]
	if got.TxBytes != 470 || got.RxBytes != 910 {
		t.Fatalf("tx/rx = %d/%d, want 470/910", got.TxBytes, got.RxBytes)
	}
	if got.PeakTxBps != 300 || got.PeakRxBps != 900 {
		t.Fatalf("peak tx/rx = %d/%d, want 300/900", got.PeakTxBps, got.PeakRxBps)
	}
}

func TestCollectMinuteSkipsIdleProxies(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	c := NewCollector()

	setClock(c, base)
	c.RecordTX(1, 1)
	c.AcquireConn(2) // 有连接但零流量、无上传样本

	rows := c.CollectMinute(base)
	if len(rows) != 1 || rows[0].ProxyID != 1 {
		t.Fatalf("rows = %+v, want only proxy 1", rows)
	}
	if rows[0].UploadP50Ms != nil || rows[0].UploadP95Ms != nil {
		t.Fatalf("p50/p95 = %v/%v, want nil without samples", rows[0].UploadP50Ms, rows[0].UploadP95Ms)
	}
	if rows[0].UploadSampleCount != 0 {
		t.Fatalf("sample count = %d, want 0", rows[0].UploadSampleCount)
	}
}

func TestCollectMinuteUploadSamplesAndConns(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	c := NewCollector()

	setClock(c, base.Add(time.Second))
	c.AcquireConn(1)
	c.AcquireConn(1)
	c.AcquireConn(1)
	c.RecordTX(1, 10)
	c.RecordUploadLatency(1, 10*time.Millisecond)
	c.RecordUploadLatency(1, 100*time.Millisecond)

	// 下一分钟的上传样本不应计入本分钟。
	setClock(c, base.Add(time.Minute))
	c.RecordUploadLatency(1, 5000*time.Millisecond)

	rows := c.CollectMinute(base)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	got := rows[0]
	if got.ActiveConnsMax != 3 {
		t.Fatalf("active conns max = %d, want 3", got.ActiveConnsMax)
	}
	if got.UploadSampleCount != 2 {
		t.Fatalf("sample count = %d, want 2", got.UploadSampleCount)
	}
	if got.UploadP50Ms == nil || *got.UploadP50Ms != 10 {
		t.Fatalf("p50 = %v, want 10", got.UploadP50Ms)
	}
	if got.UploadP95Ms == nil || *got.UploadP95Ms != 100 {
		t.Fatalf("p95 = %v, want 100", got.UploadP95Ms)
	}
}

func TestCollectMinuteTracksSteadyConnsOnTraffic(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	c := NewCollector()

	// 连接在上一分钟建立，本分钟只有流量、没有连接增减事件。
	setClock(c, base.Add(-time.Minute))
	c.AcquireConn(1)
	c.AcquireConn(1)

	setClock(c, base.Add(10*time.Second))
	c.RecordTX(1, 10)

	rows := c.CollectMinute(base)
	if len(rows) != 1 || rows[0].ActiveConnsMax != 2 {
		t.Fatalf("rows = %+v, want active_conns_max 2", rows)
	}
}
