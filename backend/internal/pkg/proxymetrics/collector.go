// Package proxymetrics 采集出站代理的实时带宽与上传耗时。
//
// 所有数据只保存在进程内存中，重启清零；对外暴露的 Prometheus 指标与 API
// 字段只携带 proxy_id，绝不包含代理 URL、主机名或凭据。
package proxymetrics

import (
	"context"
	"math"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultBucketWindowSeconds 是 1 秒桶环形窗口的槽位数（5 分钟）。
	DefaultBucketWindowSeconds = 300
	// DefaultUploadWindow 是上传耗时样本的滑动窗口。
	DefaultUploadWindow = 5 * time.Minute
	// DefaultMaxUploadSamples 是每个代理保留的上传耗时样本上限。
	DefaultMaxUploadSamples = 2048
	// DefaultIdleTTL 是空闲代理（无活跃连接、无流量）的淘汰阈值。
	DefaultIdleTTL = 15 * time.Minute
	// DefaultMaxTrackedProxies 是同时跟踪的代理数量硬上限。
	DefaultMaxTrackedProxies = 10000
)

const numBuckets = DefaultBucketWindowSeconds

// UploadHistogramBounds 是上传耗时直方图的毫秒分桶上界。
var UploadHistogramBounds = []int64{10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000}

const uploadHistBucketCount = 10

// ProxyMetricsSnapshot 是单个代理的运行时指标快照。
// 所有 *_bps 字段单位为字节/秒（Bytes/s）。
type ProxyMetricsSnapshot struct {
	ProxyID           int64  `json:"proxy_id"`
	ActiveConns       int64  `json:"active_conns"`
	TxBytes           int64  `json:"tx_bytes"`
	RxBytes           int64  `json:"rx_bytes"`
	TxBps             int64  `json:"tx_bps"`
	RxBps             int64  `json:"rx_bps"`
	Peak1mTxBps       int64  `json:"peak_1m_tx_bps"`
	Peak1mRxBps       int64  `json:"peak_1m_rx_bps"`
	Peak5mTxBps       int64  `json:"peak_5m_tx_bps"`
	Peak5mRxBps       int64  `json:"peak_5m_rx_bps"`
	UploadP50Ms       *int64 `json:"upload_p50_ms,omitempty"`
	UploadP95Ms       *int64 `json:"upload_p95_ms,omitempty"`
	UploadSampleCount int64  `json:"upload_sample_count"`
}

type secondBucket struct {
	sec     int64
	txBytes int64
	rxBytes int64
	// connsMax 是这一秒内的活跃连接高水位，用于分钟聚合的 active_conns_max。
	connsMax int64
}

type uploadSample struct {
	atUnixNano int64
	durationMs int64
}

type proxyEntry struct {
	activeConns        atomic.Int64
	txBytes            atomic.Int64
	rxBytes            atomic.Int64
	lastActiveUnixNano atomic.Int64

	mu            sync.Mutex
	buckets       [numBuckets]secondBucket
	uploadSamples []uploadSample
	uploadHead    int
	// 直方图分桶是累积计数（le 语义），与 Prometheus histogram 一致。
	uploadHistBuckets [uploadHistBucketCount]uint64
	uploadHistCount   uint64
	uploadHistSumMs   int64
}

// Collector 是按 proxy_id 聚合的代理指标采集器。
type Collector struct {
	mu         sync.RWMutex
	entries    map[int64]*proxyEntry
	urlToID    map[string]int64
	idToURL    map[int64]string
	now        func() time.Time
	idleTTL    time.Duration
	maxProxies int
	uploadWin  time.Duration
	maxSamples int
}

var defaultCollector = NewCollector()

// DefaultCollector 返回进程级默认采集器。
func DefaultCollector() *Collector { return defaultCollector }

// NewCollector 创建一个使用默认配置的采集器。
func NewCollector() *Collector {
	return &Collector{
		entries:    make(map[int64]*proxyEntry),
		urlToID:    make(map[string]int64),
		idToURL:    make(map[int64]string),
		now:        time.Now,
		idleTTL:    DefaultIdleTTL,
		maxProxies: DefaultMaxTrackedProxies,
		uploadWin:  DefaultUploadWindow,
		maxSamples: DefaultMaxUploadSamples,
	}
}

func bucketIndex(sec int64) int {
	return int(((sec % numBuckets) + numBuckets) % numBuckets)
}

func (c *Collector) entryFor(proxyID int64) *proxyEntry {
	c.mu.RLock()
	e := c.entries[proxyID]
	c.mu.RUnlock()
	if e != nil {
		return e
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if e = c.entries[proxyID]; e != nil {
		return e
	}
	now := c.now()
	c.evictIdleLocked(now)
	if c.maxProxies > 0 && len(c.entries) >= c.maxProxies {
		c.evictOldestIdleLocked()
	}
	e = &proxyEntry{}
	e.lastActiveUnixNano.Store(now.UnixNano())
	c.entries[proxyID] = e
	return e
}

func (c *Collector) evictIdleLocked(now time.Time) {
	for id, e := range c.entries {
		if e.activeConns.Load() != 0 {
			continue
		}
		if now.Sub(time.Unix(0, e.lastActiveUnixNano.Load())) > c.idleTTL {
			delete(c.entries, id)
		}
	}
}

func (c *Collector) evictOldestIdleLocked() {
	var oldestID int64
	var oldest int64
	found := false
	for id, e := range c.entries {
		if e.activeConns.Load() != 0 {
			continue
		}
		last := e.lastActiveUnixNano.Load()
		if !found || last < oldest {
			oldestID, oldest, found = id, last, true
		}
	}
	if found {
		delete(c.entries, oldestID)
	}
}

// EvictIdleAt 淘汰超过空闲 TTL 的代理条目。
func (c *Collector) EvictIdleAt(now time.Time) {
	c.mu.Lock()
	c.evictIdleLocked(now)
	c.mu.Unlock()
}

// AcquireConn 记录一个活跃连接并刷新活跃时间。
func (c *Collector) AcquireConn(proxyID int64) {
	if proxyID <= 0 {
		return
	}
	e := c.entryFor(proxyID)
	n := e.activeConns.Add(1)
	now := c.now()
	e.lastActiveUnixNano.Store(now.UnixNano())
	e.mu.Lock()
	touchConnBucketLocked(e, now.Unix(), n)
	e.mu.Unlock()
}

// touchConnBucketLocked 把当前活跃连接数记入这一秒的桶高水位。
func touchConnBucketLocked(e *proxyEntry, sec, conns int64) {
	b := &e.buckets[bucketIndex(sec)]
	if b.sec != sec {
		b.sec = sec
		b.txBytes = 0
		b.rxBytes = 0
		b.connsMax = 0
	}
	if conns > b.connsMax {
		b.connsMax = conns
	}
}

// ReleaseConn 释放一个活跃连接，计数不会降到 0 以下。
func (c *Collector) ReleaseConn(proxyID int64) {
	if proxyID <= 0 {
		return
	}
	c.mu.RLock()
	e := c.entries[proxyID]
	c.mu.RUnlock()
	if e == nil {
		return
	}
	for {
		cur := e.activeConns.Load()
		if cur <= 0 {
			return
		}
		if e.activeConns.CompareAndSwap(cur, cur-1) {
			now := c.now()
			e.lastActiveUnixNano.Store(now.UnixNano())
			e.mu.Lock()
			touchConnBucketLocked(e, now.Unix(), cur-1)
			e.mu.Unlock()
			return
		}
	}
}

// RecordTX 记录上行字节数。
func (c *Collector) RecordTX(proxyID, n int64) {
	c.record(proxyID, n, true)
}

// RecordRX 记录下行字节数。
func (c *Collector) RecordRX(proxyID, n int64) {
	c.record(proxyID, n, false)
}

func (c *Collector) record(proxyID, n int64, tx bool) {
	if proxyID <= 0 || n <= 0 {
		return
	}
	e := c.entryFor(proxyID)
	now := c.now()
	nowSec := now.Unix()
	e.lastActiveUnixNano.Store(now.UnixNano())
	if tx {
		e.txBytes.Add(n)
	} else {
		e.rxBytes.Add(n)
	}

	e.mu.Lock()
	b := &e.buckets[bucketIndex(nowSec)]
	if b.sec != nowSec {
		b.sec = nowSec
		b.txBytes = 0
		b.rxBytes = 0
		b.connsMax = 0
	}
	if tx {
		b.txBytes += n
	} else {
		b.rxBytes += n
	}
	// 有流量的秒同时刷新连接高水位，保证时长连接（无增减事件）也能被分钟聚合看到。
	if conns := e.activeConns.Load(); conns > b.connsMax {
		b.connsMax = conns
	}
	e.mu.Unlock()
}

// RecordUploadLatency 记录一次请求上传耗时（GotConn → WroteRequest）。
func (c *Collector) RecordUploadLatency(proxyID int64, d time.Duration) {
	if proxyID <= 0 {
		return
	}
	ms := d.Milliseconds()
	if ms < 0 {
		ms = 0
	}
	e := c.entryFor(proxyID)
	now := c.now()
	e.lastActiveUnixNano.Store(now.UnixNano())

	e.mu.Lock()
	defer e.mu.Unlock()
	sample := uploadSample{atUnixNano: now.UnixNano(), durationMs: ms}
	if c.maxSamples <= 0 {
		return
	}
	if len(e.uploadSamples) < c.maxSamples {
		e.uploadSamples = append(e.uploadSamples, sample)
	} else {
		e.uploadSamples[e.uploadHead] = sample
		e.uploadHead = (e.uploadHead + 1) % c.maxSamples
	}
	for i, bound := range UploadHistogramBounds {
		if ms <= bound {
			e.uploadHistBuckets[i]++
		}
	}
	e.uploadHistCount++
	e.uploadHistSumMs += ms
}

// HasProxy 报告采集器是否跟踪该代理。
func (c *Collector) HasProxy(proxyID int64) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.entries[proxyID]
	return ok
}

// Snapshot 返回单个代理的实时快照。
func (c *Collector) Snapshot(proxyID int64) ProxyMetricsSnapshot {
	return c.SnapshotAt(proxyID, c.now())
}

// SnapshotAt 返回指定时间点的单个代理快照。
func (c *Collector) SnapshotAt(proxyID int64, now time.Time) ProxyMetricsSnapshot {
	snap := ProxyMetricsSnapshot{ProxyID: proxyID}
	c.mu.RLock()
	e := c.entries[proxyID]
	c.mu.RUnlock()
	if e == nil {
		return snap
	}

	snap.ActiveConns = e.activeConns.Load()
	snap.TxBytes = e.txBytes.Load()
	snap.RxBytes = e.rxBytes.Load()

	nowSec := now.Unix()
	nowNano := now.UnixNano()
	windowStart := now.Add(-c.uploadWin).UnixNano()

	var samples []int64
	e.mu.Lock()
	cur := &e.buckets[bucketIndex(nowSec)]
	if cur.sec == nowSec {
		snap.TxBps = cur.txBytes
		snap.RxBps = cur.rxBytes
	}
	for i := range e.buckets {
		b := &e.buckets[i]
		if b.sec < nowSec-59 || b.sec > nowSec {
			continue
		}
		if b.txBytes > snap.Peak1mTxBps {
			snap.Peak1mTxBps = b.txBytes
		}
		if b.rxBytes > snap.Peak1mRxBps {
			snap.Peak1mRxBps = b.rxBytes
		}
	}
	for i := range e.buckets {
		b := &e.buckets[i]
		if b.sec < nowSec-299 || b.sec > nowSec {
			continue
		}
		if b.txBytes > snap.Peak5mTxBps {
			snap.Peak5mTxBps = b.txBytes
		}
		if b.rxBytes > snap.Peak5mRxBps {
			snap.Peak5mRxBps = b.rxBytes
		}
	}
	for _, s := range e.uploadSamples {
		if s.atUnixNano >= windowStart && s.atUnixNano <= nowNano {
			samples = append(samples, s.durationMs)
		}
	}
	e.mu.Unlock()

	if len(samples) > 0 {
		sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
		p50 := quantile(samples, 0.50)
		p95 := quantile(samples, 0.95)
		snap.UploadP50Ms = &p50
		snap.UploadP95Ms = &p95
		snap.UploadSampleCount = int64(len(samples))
	}
	return snap
}

// quantile 返回升序样本的最近秩分位数。
func quantile(sorted []int64, q float64) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	idx := int(math.Ceil(float64(n)*q)) - 1
	if idx < 0 {
		idx = 0
	}
	if idx > n-1 {
		idx = n - 1
	}
	return sorted[idx]
}

// SnapshotAll 返回所有被跟踪代理的快照，按 proxy_id 升序。
func (c *Collector) SnapshotAll() []ProxyMetricsSnapshot {
	return c.SnapshotAllAt(c.now())
}

// SnapshotAllAt 返回指定时间点所有被跟踪代理的快照，按 proxy_id 升序。
func (c *Collector) SnapshotAllAt(now time.Time) []ProxyMetricsSnapshot {
	c.EvictIdleAt(now)
	c.mu.RLock()
	ids := make([]int64, 0, len(c.entries))
	for id := range c.entries {
		ids = append(ids, id)
	}
	c.mu.RUnlock()
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	out := make([]ProxyMetricsSnapshot, 0, len(ids))
	for _, id := range ids {
		out = append(out, c.SnapshotAt(id, now))
	}
	return out
}

// MinuteSnapshot 是单个代理在一个已闭合自然分钟内的聚合值。
type MinuteSnapshot struct {
	ProxyID           int64
	BucketTS          time.Time // 分钟起点，UTC
	TxBytes           int64
	RxBytes           int64
	PeakTxBps         int64
	PeakRxBps         int64
	ActiveConnsMax    int64
	UploadP50Ms       *int64
	UploadP95Ms       *int64
	UploadSampleCount int64
}

// CollectMinute 返回 [start, start+1m) 内每个代理的聚合值，按 proxy_id 升序。
// 只返回该分钟内确有流量或上传样本的代理；完全空闲的代理不返回。
// 读取是纯快照：同一分钟重复读取得到相同结果（秒桶环形窗口 300s 覆盖回看范围），
// 调用方负责用「上次已落地的分钟」水位避免重复写库。
func (c *Collector) CollectMinute(start time.Time) []MinuteSnapshot {
	start = start.UTC().Truncate(time.Minute)
	startSec := start.Unix()
	endSec := startSec + 60
	startNano := start.UnixNano()
	endNano := start.Add(time.Minute).UnixNano()

	c.mu.RLock()
	ids := make([]int64, 0, len(c.entries))
	for id := range c.entries {
		ids = append(ids, id)
	}
	c.mu.RUnlock()
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	out := make([]MinuteSnapshot, 0, len(ids))
	for _, id := range ids {
		c.mu.RLock()
		e := c.entries[id]
		c.mu.RUnlock()
		if e == nil {
			continue
		}

		snap := MinuteSnapshot{ProxyID: id, BucketTS: start}
		var samples []int64
		e.mu.Lock()
		for i := range e.buckets {
			b := &e.buckets[i]
			if b.sec < startSec || b.sec >= endSec {
				continue
			}
			snap.TxBytes += b.txBytes
			snap.RxBytes += b.rxBytes
			if b.txBytes > snap.PeakTxBps {
				snap.PeakTxBps = b.txBytes
			}
			if b.rxBytes > snap.PeakRxBps {
				snap.PeakRxBps = b.rxBytes
			}
			if b.connsMax > snap.ActiveConnsMax {
				snap.ActiveConnsMax = b.connsMax
			}
		}
		for _, s := range e.uploadSamples {
			if s.atUnixNano >= startNano && s.atUnixNano < endNano {
				samples = append(samples, s.durationMs)
			}
		}
		e.mu.Unlock()

		if snap.TxBytes == 0 && snap.RxBytes == 0 && len(samples) == 0 {
			continue
		}
		if len(samples) > 0 {
			sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
			p50 := quantile(samples, 0.50)
			p95 := quantile(samples, 0.95)
			snap.UploadP50Ms = &p50
			snap.UploadP95Ms = &p95
			snap.UploadSampleCount = int64(len(samples))
		}
		out = append(out, snap)
	}
	return out
}

// RegisterProxyURL 建立代 URL 与 proxy_id 的双向映射。
// 映射只保留规范化后的 URL，且绝不会写入任何日志或指标输出。
func (c *Collector) RegisterProxyURL(proxyID int64, rawURL string) {
	if proxyID <= 0 {
		return
	}
	key, ok := CanonicalProxyURL(rawURL)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, exists := c.idToURL[proxyID]; exists && old != key {
		delete(c.urlToID, old)
	}
	c.idToURL[proxyID] = key
	c.urlToID[key] = proxyID
}

// RemoveProxy 删除代理的指标条目与 URL 映射。
func (c *Collector) RemoveProxy(proxyID int64) {
	if proxyID <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, proxyID)
	if key, ok := c.idToURL[proxyID]; ok {
		delete(c.urlToID, key)
		delete(c.idToURL, proxyID)
	}
}

// ResolveProxyID 优先取 context 中的 proxy_id，否则按规范化 URL 查询映射。
func (c *Collector) ResolveProxyID(ctx context.Context, rawURL string) int64 {
	if id := ProxyIDFromContext(ctx); id > 0 {
		return id
	}
	key, ok := CanonicalProxyURL(rawURL)
	if !ok {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.urlToID[key]
}

// ResolveProxyIDFromURL 是 ResolveProxyID 的 *url.URL 版本。
func (c *Collector) ResolveProxyIDFromURL(ctx context.Context, u *url.URL) int64 {
	if u == nil {
		return ProxyIDFromContext(ctx)
	}
	return c.ResolveProxyID(ctx, u.String())
}

var defaultPorts = map[string]string{
	"http":    "80",
	"https":   "443",
	"socks5":  "1080",
	"socks5h": "1080",
}

// ResolveProxyID 使用默认采集器解析 proxy_id。
func ResolveProxyID(ctx context.Context, rawURL string) int64 {
	return DefaultCollector().ResolveProxyID(ctx, rawURL)
}

// ResolveProxyIDFromURL 使用默认采集器解析 proxy_id。
func ResolveProxyIDFromURL(ctx context.Context, u *url.URL) int64 {
	return DefaultCollector().ResolveProxyIDFromURL(ctx, u)
}

// RegisterProxyURL 使用默认采集器注册代理 URL 映射。
func RegisterProxyURL(proxyID int64, rawURL string) {
	DefaultCollector().RegisterProxyURL(proxyID, rawURL)
}

// RemoveProxy 使用默认采集器删除代理指标。
func RemoveProxy(proxyID int64) {
	DefaultCollector().RemoveProxy(proxyID)
}

// CanonicalProxyURL 规范化代理 URL 作为映射键：socks5 升级为 socks5h，
// scheme/host 小写，去掉默认端口、path、query 与 fragment，保留 userinfo。
func CanonicalProxyURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "socks5" {
		scheme = "socks5h"
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" || (defaultPorts[scheme] != "" && port == defaultPorts[scheme]) {
		u.Host = host
	} else {
		u.Host = net.JoinHostPort(host, port)
	}
	u.Scheme = scheme
	u.Opaque = ""
	u.Path = ""
	u.RawPath = ""
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String(), true
}

type proxyIDContextKey struct{}

// WithProxyID 把 proxy_id 写入 context。
func WithProxyID(ctx context.Context, proxyID int64) context.Context {
	if ctx == nil || proxyID <= 0 {
		return ctx
	}
	return context.WithValue(ctx, proxyIDContextKey{}, proxyID)
}

// ProxyIDFromContext 从 context 读取 proxy_id，不存在时返回 0。
func ProxyIDFromContext(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	if id, ok := ctx.Value(proxyIDContextKey{}).(int64); ok {
		return id
	}
	if id, ok := ctx.Value(proxyIDContextKey{}).(string); ok {
		if parsed, err := strconv.ParseInt(id, 10, 64); err == nil {
			return parsed
		}
	}
	return 0
}
