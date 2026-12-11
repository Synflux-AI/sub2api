package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httpclient"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
)

const (
	defaultProxyBandwidthUploadURL     = "https://speed.cloudflare.com/__up"
	defaultProxyBandwidthDownloadURL   = "https://speed.cloudflare.com/__down?bytes={bytes}"
	defaultProxyBandwidthUploadBytes   = int64(1 * 1024 * 1024) // 1 MiB
	defaultProxyBandwidthDownloadBytes = int64(2 * 1024 * 1024) // 2 MiB
	defaultProxyBandwidthPhaseTimeout  = 12 * time.Second

	proxyBandwidthWarmupTimeout        = 4 * time.Second
	proxyBandwidthMaxUploadRespBytes   = int64(64 * 1024)
	proxyBandwidthDownloadExtraMargin  = int64(64 * 1024)
	proxyBandwidthMaxDownloadCap       = int64(20*1024*1024) + proxyBandwidthDownloadExtraMargin
	proxyBandwidthMinPartialBytes      = int64(64 * 1024)
	proxyBandwidthCriticalThresholdBps = int64(512 * 1024)      // < 512 KB/s: severe throttling
	proxyBandwidthDegradedThresholdBps = int64(2 * 1024 * 1024) // < 2 MB/s: degraded / slow
)

type proxyBandwidthTestOptions struct {
	UploadURL     string
	DownloadURL   string
	WarmupURL     string
	UploadBytes   int64
	DownloadBytes int64
	PhaseTimeout  time.Duration
}

func (s *adminServiceImpl) resolveProxyBandwidthOptions() (proxyBandwidthTestOptions, bool, bool, bool) {
	opts := proxyBandwidthTestOptions{
		UploadURL:     defaultProxyBandwidthUploadURL,
		DownloadURL:   defaultProxyBandwidthDownloadURL,
		UploadBytes:   defaultProxyBandwidthUploadBytes,
		DownloadBytes: defaultProxyBandwidthDownloadBytes,
		PhaseTimeout:  defaultProxyBandwidthPhaseTimeout,
	}

	allowPrivate := false
	validateResolvedIP := true
	allowInsecureHTTP := false

	if s.cfg != nil {
		allowPrivate = s.cfg.Security.URLAllowlist.AllowPrivateHosts
		validateResolvedIP = s.cfg.Security.URLAllowlist.Enabled
		allowInsecureHTTP = s.cfg.Security.URLAllowlist.AllowInsecureHTTP

		bw := s.cfg.Security.ProxyProbe.Bandwidth
		if strings.TrimSpace(bw.UploadURL) != "" {
			opts.UploadURL = strings.TrimSpace(bw.UploadURL)
		}
		if strings.TrimSpace(bw.DownloadURL) != "" {
			opts.DownloadURL = strings.TrimSpace(bw.DownloadURL)
		}
		if bw.UploadBytes > 0 {
			opts.UploadBytes = bw.UploadBytes
		}
		if bw.DownloadBytes > 0 {
			opts.DownloadBytes = bw.DownloadBytes
		}
		if bw.TimeoutSec > 0 {
			opts.PhaseTimeout = time.Duration(bw.TimeoutSec) * time.Second
		}
	}

	if strings.Contains(opts.DownloadURL, "{bytes}") {
		opts.WarmupURL = strings.ReplaceAll(opts.DownloadURL, "{bytes}", "0")
		opts.DownloadURL = strings.ReplaceAll(opts.DownloadURL, "{bytes}", strconv.FormatInt(opts.DownloadBytes, 10))
	}

	return opts, allowPrivate, validateResolvedIP, allowInsecureHTTP
}

func (s *adminServiceImpl) TestProxyBandwidth(ctx context.Context, id int64) (*ProxyBandwidthTestResult, error) {
	proxy, err := s.proxyRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}

	opts, allowPrivate, validateResolvedIP, allowInsecureHTTP := s.resolveProxyBandwidthOptions()
	validationOpts := urlvalidator.ValidationOptions{
		AllowPrivate: allowPrivate,
	}

	validatedUploadURL, err := urlvalidator.ValidateHTTPURL(opts.UploadURL, allowInsecureHTTP, validationOpts)
	if err != nil {
		result := &ProxyBandwidthTestResult{
			ProxyID:       id,
			UploadError:   fmt.Sprintf("上行测速端点校验失败: %v", err),
			DownloadError: "未执行下载测速",
			CheckedAt:     time.Now().Unix(),
		}
		finalizeProxyBandwidthResult(result)
		s.saveProxyBandwidthSnapshot(ctx, id, result)
		return result, nil
	}
	opts.UploadURL = validatedUploadURL

	validatedDownloadURL, err := urlvalidator.ValidateHTTPURL(opts.DownloadURL, allowInsecureHTTP, validationOpts)
	if err != nil {
		result := &ProxyBandwidthTestResult{
			ProxyID:       id,
			UploadError:   "未执行上传测速",
			DownloadError: fmt.Sprintf("下行测速端点校验失败: %v", err),
			CheckedAt:     time.Now().Unix(),
		}
		finalizeProxyBandwidthResult(result)
		s.saveProxyBandwidthSnapshot(ctx, id, result)
		return result, nil
	}
	opts.DownloadURL = validatedDownloadURL

	if opts.WarmupURL != "" {
		if validatedWarmup, warmErr := urlvalidator.ValidateHTTPURL(opts.WarmupURL, allowInsecureHTTP, validationOpts); warmErr == nil {
			opts.WarmupURL = validatedWarmup
		} else {
			opts.WarmupURL = ""
		}
	}

	responseHeaderTimeout := opts.PhaseTimeout
	if responseHeaderTimeout > 10*time.Second {
		responseHeaderTimeout = 10 * time.Second
	}

	sharedClient, err := httpclient.GetClient(httpclient.Options{
		ProxyURL:              proxy.URL(),
		Timeout:               opts.PhaseTimeout,
		ResponseHeaderTimeout: responseHeaderTimeout,
		ValidateResolvedIP:    validateResolvedIP,
		AllowPrivateHosts:     allowPrivate,
	})
	if err != nil {
		result := &ProxyBandwidthTestResult{
			ProxyID:       id,
			Target:        extractBandwidthTargetHost(opts.UploadURL),
			UploadError:   fmt.Sprintf("创建测速客户端失败: %v", err),
			DownloadError: fmt.Sprintf("创建测速客户端失败: %v", err),
			CheckedAt:     time.Now().Unix(),
		}
		finalizeProxyBandwidthResult(result)
		s.saveProxyBandwidthSnapshot(ctx, id, result)
		return result, nil
	}

	// Shallow copy shared client so CheckRedirect never mutates the pooled instance.
	client := *sharedClient
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return errors.New("redirects are not allowed during bandwidth test")
	}

	result := runProxyBandwidthTest(ctx, &client, id, opts)
	s.saveProxyBandwidthSnapshot(ctx, id, result)
	return result, nil
}

func runProxyBandwidthTest(ctx context.Context, client *http.Client, proxyID int64, opts proxyBandwidthTestOptions) *ProxyBandwidthTestResult {
	totalStart := time.Now()
	result := &ProxyBandwidthTestResult{
		ProxyID:   proxyID,
		Target:    extractBandwidthTargetHost(opts.UploadURL),
		CheckedAt: time.Now().Unix(),
	}

	if opts.PhaseTimeout <= 0 {
		opts.PhaseTimeout = defaultProxyBandwidthPhaseTimeout
	}
	if opts.UploadBytes <= 0 {
		opts.UploadBytes = defaultProxyBandwidthUploadBytes
	}
	if opts.DownloadBytes <= 0 {
		opts.DownloadBytes = defaultProxyBandwidthDownloadBytes
	}

	// Best-effort warm-up to establish TCP/proxy/TLS keep-alive connection before timing upload.
	if opts.WarmupURL != "" && ctx.Err() == nil {
		warmupProxyBandwidthConnection(ctx, client, opts.WarmupURL, minDuration(opts.PhaseTimeout, proxyBandwidthWarmupTimeout))
	}

	if ctx.Err() == nil {
		upBytes, upMs, upBps, upErr := measureProxyUpload(ctx, client, opts.UploadURL, opts.UploadBytes, opts.PhaseTimeout)
		result.UploadBytes = upBytes
		result.UploadDurationMs = upMs
		if upErr != nil {
			result.UploadSuccess = false
			result.UploadError = upErr.Error()
		} else {
			result.UploadSuccess = true
			result.UploadBytesPerSec = upBps
		}
	} else {
		result.UploadError = ctx.Err().Error()
	}

	if ctx.Err() == nil {
		maxRead := opts.DownloadBytes + proxyBandwidthDownloadExtraMargin
		if maxRead > proxyBandwidthMaxDownloadCap {
			maxRead = proxyBandwidthMaxDownloadCap
		}
		downBytes, downMs, downBps, partial, downErr := measureProxyDownload(ctx, client, opts.DownloadURL, maxRead, opts.PhaseTimeout)
		result.DownloadBytes = downBytes
		result.DownloadDurationMs = downMs
		result.DownloadPartial = partial
		if downErr != nil {
			result.DownloadSuccess = false
			result.DownloadError = downErr.Error()
		} else {
			result.DownloadSuccess = true
			result.DownloadBytesPerSec = downBps
		}
	} else {
		result.DownloadError = ctx.Err().Error()
	}

	result.TotalDurationMs = time.Since(totalStart).Milliseconds()
	finalizeProxyBandwidthResult(result)
	return result
}

func warmupProxyBandwidthConnection(ctx context.Context, client *http.Client, warmupURL string, timeout time.Duration) {
	warmCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(warmCtx, http.MethodGet, warmupURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", proxyQualityClientUserAgent)
	req.Header.Set("Cache-Control", "no-store")

	//nolint:gosec // G704: 测速 URL 来自内置默认值或管理员配置，已通过 urlvalidator 校验且客户端启用解析 IP 防护并禁止重定向
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, proxyBandwidthMaxUploadRespBytes))
	_ = resp.Body.Close()
}

func measureProxyUpload(ctx context.Context, client *http.Client, targetURL string, payloadBytes int64, timeout time.Duration) (int64, int64, int64, error) {
	phaseCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(phaseCtx, http.MethodPost, targetURL, newBandwidthPayloadReader(payloadBytes))
	if err != nil {
		return 0, 0, 0, fmt.Errorf("构建上传请求失败: %w", err)
	}
	req.ContentLength = payloadBytes
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(newBandwidthPayloadReader(payloadBytes)), nil
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("User-Agent", proxyQualityClientUserAgent)
	req.Header.Set("Cache-Control", "no-store")

	start := time.Now()
	//nolint:gosec // G704: 测速 URL 来自内置默认值或管理员配置，已通过 urlvalidator 校验且客户端启用解析 IP 防护并禁止重定向
	resp, err := client.Do(req)
	elapsed := time.Since(start)
	durationMs := maxInt64(elapsed.Milliseconds(), 1)
	if err != nil {
		return 0, durationMs, 0, fmt.Errorf("上传测速失败: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, proxyBandwidthMaxUploadRespBytes))
	_ = resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return 0, durationMs, 0, fmt.Errorf("上传端点返回异常状态码: HTTP %d", resp.StatusCode)
	}

	bps := computeBytesPerSecond(payloadBytes, elapsed)
	return payloadBytes, durationMs, bps, nil
}

func measureProxyDownload(ctx context.Context, client *http.Client, targetURL string, maxReadBytes int64, timeout time.Duration) (int64, int64, int64, bool, error) {
	phaseCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(phaseCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, 0, 0, false, fmt.Errorf("构建下载请求失败: %w", err)
	}
	req.Header.Set("User-Agent", proxyQualityClientUserAgent)
	req.Header.Set("Cache-Control", "no-store")
	// Avoid transparent HTTP gzip compression inflating apparent throughput.
	req.Header.Set("Accept-Encoding", "identity")

	start := time.Now()
	//nolint:gosec // G704: 测速 URL 来自内置默认值或管理员配置，已通过 urlvalidator 校验且客户端启用解析 IP 防护并禁止重定向
	resp, err := client.Do(req)
	if err != nil {
		durationMs := maxInt64(time.Since(start).Milliseconds(), 1)
		return 0, durationMs, 0, false, fmt.Errorf("下载测速失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, proxyBandwidthMaxUploadRespBytes))
		durationMs := maxInt64(time.Since(start).Milliseconds(), 1)
		return 0, durationMs, 0, false, fmt.Errorf("下载端点返回异常状态码: HTTP %d", resp.StatusCode)
	}

	bytesRead, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, maxReadBytes))
	elapsed := time.Since(start)
	durationMs := maxInt64(elapsed.Milliseconds(), 1)

	if readErr != nil {
		// On phase timeout after receiving enough bytes, preserve the measured partial rate
		// so severely throttled proxies still surface their actual speed.
		if (errors.Is(readErr, context.DeadlineExceeded) || errors.Is(phaseCtx.Err(), context.DeadlineExceeded)) &&
			bytesRead >= proxyBandwidthMinPartialBytes {
			bps := computeBytesPerSecond(bytesRead, elapsed)
			return bytesRead, durationMs, bps, true, nil
		}
		return bytesRead, durationMs, 0, false, fmt.Errorf("读取下载响应失败: %w", readErr)
	}

	if bytesRead <= 0 {
		return 0, durationMs, 0, false, errors.New("下载端点返回空响应")
	}

	bps := computeBytesPerSecond(bytesRead, elapsed)
	return bytesRead, durationMs, bps, false, nil
}

func classifyBandwidthDirectionStatus(success bool, bps int64) string {
	if !success {
		return "failed"
	}
	if bps < proxyBandwidthCriticalThresholdBps {
		return "critical"
	}
	if bps < proxyBandwidthDegradedThresholdBps {
		return "degraded"
	}
	return "healthy"
}

func finalizeProxyBandwidthResult(result *ProxyBandwidthTestResult) {
	if result == nil {
		return
	}

	result.UploadStatus = classifyBandwidthDirectionStatus(result.UploadSuccess, result.UploadBytesPerSec)
	result.DownloadStatus = classifyBandwidthDirectionStatus(result.DownloadSuccess, result.DownloadBytesPerSec)
	result.Success = result.UploadSuccess && result.DownloadSuccess

	switch {
	case !result.UploadSuccess && !result.DownloadSuccess:
		result.Status = "failed"
	case !result.UploadSuccess || !result.DownloadSuccess || result.UploadStatus == "critical" || result.DownloadStatus == "critical":
		result.Status = "critical"
	case result.UploadStatus == "degraded" || result.DownloadStatus == "degraded":
		result.Status = "degraded"
	default:
		result.Status = "healthy"
	}

	upPart := "上行失败"
	if result.UploadSuccess {
		upPart = fmt.Sprintf("上行 %s", formatBandwidthRate(result.UploadBytesPerSec))
		if result.UploadStatus == "critical" {
			upPart += "（严重限速）"
		} else if result.UploadStatus == "degraded" {
			upPart += "（偏慢）"
		}
	}
	downPart := "下行失败"
	if result.DownloadSuccess {
		downPart = fmt.Sprintf("下行 %s", formatBandwidthRate(result.DownloadBytesPerSec))
		if result.DownloadStatus == "critical" {
			downPart += "（严重限速）"
		} else if result.DownloadStatus == "degraded" {
			downPart += "（偏慢）"
		}
	}
	result.Summary = fmt.Sprintf("%s / %s", upPart, downPart)
}

func (s *adminServiceImpl) saveProxyBandwidthSnapshot(ctx context.Context, proxyID int64, result *ProxyBandwidthTestResult) {
	if s.proxyLatencyCache == nil || result == nil {
		return
	}

	var merged ProxyLatencyInfo
	if latencies, err := s.proxyLatencyCache.GetProxyLatencies(ctx, []int64{proxyID}); err == nil {
		if existing := latencies[proxyID]; existing != nil {
			merged = *existing
		}
	}

	if merged.UpdatedAt.IsZero() {
		merged.Success = result.UploadSuccess || result.DownloadSuccess
		merged.Message = result.Summary
		merged.UpdatedAt = time.Now()
	}

	checkedAt := result.CheckedAt
	merged.BandwidthStatus = result.Status
	merged.BandwidthUploadStatus = result.UploadStatus
	merged.BandwidthDownloadStatus = result.DownloadStatus
	merged.BandwidthSummary = result.Summary
	merged.BandwidthCheckedAt = &checkedAt

	if result.UploadSuccess {
		upBps := result.UploadBytesPerSec
		upMs := result.UploadDurationMs
		merged.BandwidthUploadBps = &upBps
		merged.BandwidthUploadMs = &upMs
	} else {
		merged.BandwidthUploadBps = nil
		merged.BandwidthUploadMs = nil
	}

	if result.DownloadSuccess {
		downBps := result.DownloadBytesPerSec
		downMs := result.DownloadDurationMs
		merged.BandwidthDownloadBps = &downBps
		merged.BandwidthDownloadMs = &downMs
	} else {
		merged.BandwidthDownloadBps = nil
		merged.BandwidthDownloadMs = nil
	}

	if err := s.proxyLatencyCache.SetProxyLatency(ctx, proxyID, &merged); err != nil {
		logger.LegacyPrintf("service.admin", "Warning: store proxy bandwidth cache failed: %v", err)
	}
}

// bandwidthPayloadReader streams incompressible pseudo-random bytes with zero heap allocation
// so transparent proxy/tunnel compression cannot skew upload speed measurements.
type bandwidthPayloadReader struct {
	remaining int64
	state     uint64
}

func newBandwidthPayloadReader(size int64) *bandwidthPayloadReader {
	if size < 0 {
		size = 0
	}
	return &bandwidthPayloadReader{
		remaining: size,
		state:     0x9e3779b97f4a7c15,
	}
}

func (r *bandwidthPayloadReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	n := int64(len(p))
	if n > r.remaining {
		n = r.remaining
	}
	buf := p[:n]
	s := r.state
	i := 0
	for i+8 <= len(buf) {
		s ^= s >> 12
		s ^= s << 25
		s ^= s >> 27
		v := s * 2685821657736338717
		buf[i] = byte(v)
		buf[i+1] = byte(v >> 8)
		buf[i+2] = byte(v >> 16)
		buf[i+3] = byte(v >> 24)
		buf[i+4] = byte(v >> 32)
		buf[i+5] = byte(v >> 40)
		buf[i+6] = byte(v >> 48)
		buf[i+7] = byte(v >> 56)
		i += 8
	}
	if i < len(buf) {
		s ^= s >> 12
		s ^= s << 25
		s ^= s >> 27
		v := s * 2685821657736338717
		for ; i < len(buf); i++ {
			buf[i] = byte(v)
			v >>= 8
		}
	}
	r.state = s
	r.remaining -= n
	return int(n), nil
}

func computeBytesPerSecond(bytes int64, elapsed time.Duration) int64 {
	if bytes <= 0 {
		return 0
	}
	if elapsed <= 0 {
		elapsed = time.Millisecond
	}
	secs := elapsed.Seconds()
	if secs <= 0 {
		return bytes
	}
	return int64(float64(bytes) / secs)
}

func formatBandwidthRate(bps int64) string {
	if bps <= 0 {
		return "0 B/s"
	}
	const (
		kib = 1024.0
		mib = 1024.0 * 1024.0
		gib = 1024.0 * 1024.0 * 1024.0
	)
	val := float64(bps)
	switch {
	case val >= gib:
		return fmt.Sprintf("%.2f GB/s", val/gib)
	case val >= mib:
		return fmt.Sprintf("%.1f MB/s", val/mib)
	case val >= kib:
		return fmt.Sprintf("%.1f KB/s", val/kib)
	default:
		return fmt.Sprintf("%d B/s", bps)
	}
}

func extractBandwidthTargetHost(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	return parsed.Host
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func minDuration(a, b time.Duration) time.Duration {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	if a < b {
		return a
	}
	return b
}
