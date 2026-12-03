package proxymetrics

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// RenderPrometheus 使用默认采集器和当前时间渲染 Prometheus 文本格式。
func RenderPrometheus() string {
	return DefaultCollector().RenderPrometheus()
}

// RenderPrometheus 使用当前时间渲染 Prometheus 文本格式。
func (c *Collector) RenderPrometheus() string {
	return c.RenderPrometheusAt(c.now())
}

// RenderPrometheusAt 渲染指定时间点的 Prometheus 文本格式。
// 所有样本只带 proxy_id 标签，不输出代理 URL、主机名或凭据。
func (c *Collector) RenderPrometheusAt(now time.Time) string {
	snapshots := c.SnapshotAllAt(now)

	c.mu.RLock()
	entries := make(map[int64]*proxyEntry, len(snapshots))
	for _, snap := range snapshots {
		entries[snap.ProxyID] = c.entries[snap.ProxyID]
	}
	c.mu.RUnlock()

	var b strings.Builder

	writeGauge := func(name, help string, value func(ProxyMetricsSnapshot) int64) {
		_, _ = fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", name, help, name)
		for _, snap := range snapshots {
			_, _ = fmt.Fprintf(&b, "%s{proxy_id=%q} %d\n", name, strconv.FormatInt(snap.ProxyID, 10), value(snap))
		}
	}

	writeCounter := func(name, help string, value func(ProxyMetricsSnapshot) int64) {
		_, _ = fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s counter\n", name, help, name)
		for _, snap := range snapshots {
			_, _ = fmt.Fprintf(&b, "%s{proxy_id=%q} %d\n", name, strconv.FormatInt(snap.ProxyID, 10), value(snap))
		}
	}

	writeGauge("sub2api_proxy_active_connections", "Active outbound proxy connections.", func(s ProxyMetricsSnapshot) int64 { return s.ActiveConns })
	writeCounter("sub2api_proxy_tx_bytes_total", "Total bytes uploaded through the proxy.", func(s ProxyMetricsSnapshot) int64 { return s.TxBytes })
	writeCounter("sub2api_proxy_rx_bytes_total", "Total bytes downloaded through the proxy.", func(s ProxyMetricsSnapshot) int64 { return s.RxBytes })
	writeGauge("sub2api_proxy_tx_bps", "Current upload rate in bytes per second.", func(s ProxyMetricsSnapshot) int64 { return s.TxBps })
	writeGauge("sub2api_proxy_rx_bps", "Current download rate in bytes per second.", func(s ProxyMetricsSnapshot) int64 { return s.RxBps })
	writeGauge("sub2api_proxy_peak_1m_tx_bps", "Peak upload rate over the last minute in bytes per second.", func(s ProxyMetricsSnapshot) int64 { return s.Peak1mTxBps })
	writeGauge("sub2api_proxy_peak_1m_rx_bps", "Peak download rate over the last minute in bytes per second.", func(s ProxyMetricsSnapshot) int64 { return s.Peak1mRxBps })
	writeGauge("sub2api_proxy_peak_5m_tx_bps", "Peak upload rate over the last 5 minutes in bytes per second.", func(s ProxyMetricsSnapshot) int64 { return s.Peak5mTxBps })
	writeGauge("sub2api_proxy_peak_5m_rx_bps", "Peak download rate over the last 5 minutes in bytes per second.", func(s ProxyMetricsSnapshot) int64 { return s.Peak5mRxBps })

	_, _ = b.WriteString("# HELP sub2api_proxy_upload_duration_ms Upstream request upload duration in milliseconds (GotConn to WroteRequest).\n")
	_, _ = b.WriteString("# TYPE sub2api_proxy_upload_duration_ms histogram\n")
	for _, snap := range snapshots {
		id := strconv.FormatInt(snap.ProxyID, 10)
		e := entries[snap.ProxyID]
		if e == nil {
			continue
		}
		e.mu.Lock()
		buckets := e.uploadHistBuckets
		count := e.uploadHistCount
		sum := e.uploadHistSumMs
		e.mu.Unlock()
		for i, bound := range UploadHistogramBounds {
			_, _ = fmt.Fprintf(&b, "sub2api_proxy_upload_duration_ms_bucket{proxy_id=%q,le=\"%d\"} %d\n", id, bound, buckets[i])
		}
		_, _ = fmt.Fprintf(&b, "sub2api_proxy_upload_duration_ms_bucket{proxy_id=%q,le=\"+Inf\"} %d\n", id, count)
		_, _ = fmt.Fprintf(&b, "sub2api_proxy_upload_duration_ms_sum{proxy_id=%q} %d\n", id, sum)
		_, _ = fmt.Fprintf(&b, "sub2api_proxy_upload_duration_ms_count{proxy_id=%q} %d\n", id, count)
	}

	_, _ = b.WriteString("# HELP sub2api_proxy_upload_p50_ms Median upstream upload duration over the last 5 minutes in milliseconds.\n")
	_, _ = b.WriteString("# TYPE sub2api_proxy_upload_p50_ms gauge\n")
	for _, snap := range snapshots {
		if snap.UploadP50Ms == nil {
			continue
		}
		_, _ = fmt.Fprintf(&b, "sub2api_proxy_upload_p50_ms{proxy_id=%q} %d\n", strconv.FormatInt(snap.ProxyID, 10), *snap.UploadP50Ms)
	}

	_, _ = b.WriteString("# HELP sub2api_proxy_upload_p95_ms 95th percentile upstream upload duration over the last 5 minutes in milliseconds.\n")
	_, _ = b.WriteString("# TYPE sub2api_proxy_upload_p95_ms gauge\n")
	for _, snap := range snapshots {
		if snap.UploadP95Ms == nil {
			continue
		}
		_, _ = fmt.Fprintf(&b, "sub2api_proxy_upload_p95_ms{proxy_id=%q} %d\n", strconv.FormatInt(snap.ProxyID, 10), *snap.UploadP95Ms)
	}

	return b.String()
}
