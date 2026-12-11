package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httpclient"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
)

const (
	defaultProxyBandwidthUploadURL             = "https://speed.cloudflare.com/__up"
	defaultProxyBandwidthDownloadURL           = "https://speed.cloudflare.com/__down?bytes={bytes}"
	defaultProxyBandwidthUploadBytes           = int64(4 * 1024 * 1024) // 4 MiB sustained single-stream upload
	defaultProxyBandwidthDownloadBytes         = int64(8 * 1024 * 1024) // 8 MiB sustained single-stream download
	defaultProxyBandwidthPhaseTimeout          = 15 * time.Second
	defaultProxyBandwidthConcurrency           = 6
	defaultProxyBandwidthConcurrentUploadBytes = int64(2 * 1024 * 1024) // 2 MiB per concurrent stream (6x2=12 MiB)
	defaultProxyBandwidthConcurrentTimeout     = 20 * time.Second
	defaultProxyBandwidthTotalTimeout          = 55 * time.Second

	minProxyBandwidthPayloadBytes          = int64(64 * 1024)        // 64 KiB
	maxProxyBandwidthUploadBytes           = int64(10 * 1024 * 1024) // 10 MiB
	maxProxyBandwidthDownloadBytes         = int64(20 * 1024 * 1024) // 20 MiB
	maxProxyBandwidthConcurrentUploadBytes = int64(4 * 1024 * 1024)  // 4 MiB per stream
	maxProxyBandwidthConcurrentTotalBytes  = int64(32 * 1024 * 1024) // 32 MiB total concurrent upload cap
	minProxyBandwidthConcurrency           = 1
	maxProxyBandwidthConcurrency           = 16
	minProxyBandwidthTotalTimeoutSec       = 10
	maxProxyBandwidthTotalTimeoutSec       = 60

	proxyBandwidthWarmupTimeout         = 4 * time.Second
	proxyBandwidthResponseHeaderTimeout = 10 * time.Second
	proxyBandwidthMaxUploadRespBytes    = int64(64 * 1024)
	proxyBandwidthDownloadExtraMargin   = int64(64 * 1024)
	proxyBandwidthMaxDownloadCap        = int64(20*1024*1024) + proxyBandwidthDownloadExtraMargin
	proxyBandwidthMinPartialBytes       = int64(64 * 1024)
	proxyBandwidthMaxErrorSummaries     = 5

	// Single-stream grading thresholds
	proxyBandwidthCriticalThresholdBps = int64(512 * 1024)      // < 512 KB/s: severe throttling
	proxyBandwidthDegradedThresholdBps = int64(2 * 1024 * 1024) // < 2 MB/s: degraded / slow

	// Concurrent upload grading thresholds (default 6x2 MiB; concurrency==1 falls back to single-stream throughput thresholds)
	proxyBandwidthConcurrentPoorAggregateBps     = int64(1536 * 1024)     // < 1.5 MB/s aggregate
	proxyBandwidthConcurrentDegradedAggregateBps = int64(4 * 1024 * 1024) // < 4 MB/s aggregate
	proxyBandwidthConcurrentPoorP95Ms            = int64(8000)            // >= 8s P95 latency
	proxyBandwidthConcurrentDegradedP95Ms        = int64(4000)            // >= 4s P95 latency
	proxyBandwidthConcurrentPoorSuccessRate      = 0.75                   // < 75% success rate
)

type proxyBandwidthTestOptions struct {
	UploadURL             string
	DownloadURL           string
	WarmupURL             string
	UploadBytes           int64
	DownloadBytes         int64
	PhaseTimeout          time.Duration
	Concurrency           int
	ConcurrentUploadBytes int64
	ConcurrentTimeout     time.Duration
	TotalTimeout          time.Duration
}

// ValidateProxyBandwidthTestInput 校验按需带宽测速请求的可选参数覆写。
func ValidateProxyBandwidthTestInput(input *ProxyBandwidthTestInput) error {
	if input == nil {
		return nil
	}
	if input.UploadBytes != nil && (*input.UploadBytes < minProxyBandwidthPayloadBytes || *input.UploadBytes > maxProxyBandwidthUploadBytes) {
		return fmt.Errorf("upload_bytes must be between %d and %d", minProxyBandwidthPayloadBytes, maxProxyBandwidthUploadBytes)
	}
	if input.DownloadBytes != nil && (*input.DownloadBytes < minProxyBandwidthPayloadBytes || *input.DownloadBytes > maxProxyBandwidthDownloadBytes) {
		return fmt.Errorf("download_bytes must be between %d and %d", minProxyBandwidthPayloadBytes, maxProxyBandwidthDownloadBytes)
	}
	if input.Concurrency != nil && (*input.Concurrency < minProxyBandwidthConcurrency || *input.Concurrency > maxProxyBandwidthConcurrency) {
		return fmt.Errorf("concurrency must be between %d and %d", minProxyBandwidthConcurrency, maxProxyBandwidthConcurrency)
	}
	if input.ConcurrentUploadBytes != nil && (*input.ConcurrentUploadBytes < minProxyBandwidthPayloadBytes || *input.ConcurrentUploadBytes > maxProxyBandwidthConcurrentUploadBytes) {
		return fmt.Errorf("concurrent_upload_bytes must be between %d and %d", minProxyBandwidthPayloadBytes, maxProxyBandwidthConcurrentUploadBytes)
	}
	if input.TimeoutSec != nil && (*input.TimeoutSec < minProxyBandwidthTotalTimeoutSec || *input.TimeoutSec > maxProxyBandwidthTotalTimeoutSec) {
		return fmt.Errorf("timeout_sec must be between %d and %d", minProxyBandwidthTotalTimeoutSec, maxProxyBandwidthTotalTimeoutSec)
	}
	if input.Concurrency != nil && input.ConcurrentUploadBytes != nil &&
		int64(*input.Concurrency)*(*input.ConcurrentUploadBytes) > maxProxyBandwidthConcurrentTotalBytes {
		return fmt.Errorf(
			"concurrency * concurrent_upload_bytes (%d) must not exceed %d",
			int64(*input.Concurrency)*(*input.ConcurrentUploadBytes),
			maxProxyBandwidthConcurrentTotalBytes,
		)
	}
	return nil
}

func (s *adminServiceImpl) resolveProxyBandwidthOptions(input *ProxyBandwidthTestInput) (proxyBandwidthTestOptions, bool, bool, bool, error) {
	if err := ValidateProxyBandwidthTestInput(input); err != nil {
		return proxyBandwidthTestOptions{}, false, false, false, err
	}

	opts := proxyBandwidthTestOptions{
		UploadURL:             defaultProxyBandwidthUploadURL,
		DownloadURL:           defaultProxyBandwidthDownloadURL,
		UploadBytes:           defaultProxyBandwidthUploadBytes,
		DownloadBytes:         defaultProxyBandwidthDownloadBytes,
		PhaseTimeout:          defaultProxyBandwidthPhaseTimeout,
		Concurrency:           defaultProxyBandwidthConcurrency,
		ConcurrentUploadBytes: defaultProxyBandwidthConcurrentUploadBytes,
		ConcurrentTimeout:     defaultProxyBandwidthConcurrentTimeout,
		TotalTimeout:          defaultProxyBandwidthTotalTimeout,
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
		if bw.Concurrency > 0 {
			opts.Concurrency = bw.Concurrency
		}
		if bw.ConcurrentUploadBytes > 0 {
			opts.ConcurrentUploadBytes = bw.ConcurrentUploadBytes
		}
		if bw.TotalTimeoutSec > 0 {
			opts.TotalTimeout = time.Duration(bw.TotalTimeoutSec) * time.Second
		}
	}

	if input != nil {
		if input.UploadBytes != nil {
			opts.UploadBytes = *input.UploadBytes
		}
		if input.DownloadBytes != nil {
			opts.DownloadBytes = *input.DownloadBytes
		}
		if input.Concurrency != nil {
			opts.Concurrency = *input.Concurrency
		}
		if input.ConcurrentUploadBytes != nil {
			opts.ConcurrentUploadBytes = *input.ConcurrentUploadBytes
		}
		if input.TimeoutSec != nil {
			opts.TotalTimeout = time.Duration(*input.TimeoutSec) * time.Second
		}
	}

	if int64(opts.Concurrency)*opts.ConcurrentUploadBytes > maxProxyBandwidthConcurrentTotalBytes {
		return proxyBandwidthTestOptions{}, false, false, false, fmt.Errorf(
			"concurrency * concurrent_upload_bytes (%d) must not exceed %d",
			int64(opts.Concurrency)*opts.ConcurrentUploadBytes,
			maxProxyBandwidthConcurrentTotalBytes,
		)
	}

	if opts.PhaseTimeout > opts.ConcurrentTimeout {
		opts.ConcurrentTimeout = opts.PhaseTimeout
	}

	if strings.Contains(opts.DownloadURL, "{bytes}") {
		opts.WarmupURL = strings.ReplaceAll(opts.DownloadURL, "{bytes}", "0")
		opts.DownloadURL = strings.ReplaceAll(opts.DownloadURL, "{bytes}", strconv.FormatInt(opts.DownloadBytes, 10))
	}

	return opts, allowPrivate, validateResolvedIP, allowInsecureHTTP, nil
}

func (s *adminServiceImpl) TestProxyBandwidth(ctx context.Context, id int64, input *ProxyBandwidthTestInput) (*ProxyBandwidthTestResult, error) {
	opts, allowPrivate, validateResolvedIP, allowInsecureHTTP, err := s.resolveProxyBandwidthOptions(input)
	if err != nil {
		return nil, infraerrors.BadRequest("INVALID_BANDWIDTH_TEST_PARAMS", err.Error())
	}

	proxy, err := s.proxyRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}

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

	sharedClient, err := httpclient.GetClient(httpclient.Options{
		ProxyURL:              proxy.URL(),
		Timeout:               time.Duration(maxProxyBandwidthTotalTimeoutSec) * time.Second,
		ResponseHeaderTimeout: proxyBandwidthResponseHeaderTimeout,
		ValidateResolvedIP:    validateResolvedIP,
		AllowPrivateHosts:     allowPrivate,
		MaxIdleConnsPerHost:   maxProxyBandwidthConcurrency,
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

	// Shallow copy shared client so CheckRedirect and Timeout never mutate the pooled instance.
	// Per-phase and overall timeouts are enforced via context deadlines.
	client := *sharedClient
	client.Timeout = 0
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
	if opts.Concurrency <= 0 {
		opts.Concurrency = defaultProxyBandwidthConcurrency
	}
	if opts.ConcurrentUploadBytes <= 0 {
		opts.ConcurrentUploadBytes = defaultProxyBandwidthConcurrentUploadBytes
	}
	if opts.ConcurrentTimeout <= 0 {
		opts.ConcurrentTimeout = defaultProxyBandwidthConcurrentTimeout
	}
	if opts.TotalTimeout <= 0 {
		opts.TotalTimeout = defaultProxyBandwidthTotalTimeout
	}

	totalCtx, cancelTotal := context.WithTimeout(ctx, opts.TotalTimeout)
	defer cancelTotal()

	// Ensure tight overall timeouts distribute budget across single upload, single download,
	// and concurrent upload so one slow phase cannot starve the remaining phases.
	singlePhaseCap := opts.PhaseTimeout
	if opts.TotalTimeout < opts.PhaseTimeout*3 {
		singlePhaseCap = minDuration(opts.PhaseTimeout, opts.TotalTimeout/3)
		if singlePhaseCap < time.Second {
			singlePhaseCap = minDuration(opts.PhaseTimeout, opts.TotalTimeout)
		}
	}
	warmupCap := minDuration(singlePhaseCap, proxyBandwidthWarmupTimeout)
	if opts.TotalTimeout < 20*time.Second {
		warmupCap = minDuration(warmupCap, opts.TotalTimeout/6)
	}

	// Best-effort warm-up to establish TCP/proxy/TLS keep-alive connection before timing upload.
	if opts.WarmupURL != "" && totalCtx.Err() == nil {
		if budget := remainingBudget(totalCtx, warmupCap); budget > 0 {
			warmupProxyBandwidthConnection(totalCtx, client, opts.WarmupURL, budget)
		}
	}

	// Phase 1: sustained single-stream upload
	if totalCtx.Err() == nil {
		budget := remainingBudget(totalCtx, singlePhaseCap)
		upBytes, upMs, upBps, upErr := measureProxyUpload(totalCtx, client, opts.UploadURL, opts.UploadBytes, budget)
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
		result.UploadError = totalCtx.Err().Error()
	}

	// Phase 2: sustained single-stream download
	if totalCtx.Err() == nil {
		budget := remainingBudget(totalCtx, singlePhaseCap)
		maxRead := opts.DownloadBytes + proxyBandwidthDownloadExtraMargin
		if maxRead > proxyBandwidthMaxDownloadCap {
			maxRead = proxyBandwidthMaxDownloadCap
		}
		downBytes, downMs, downBps, partial, downErr := measureProxyDownload(totalCtx, client, opts.DownloadURL, maxRead, budget)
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
		result.DownloadError = totalCtx.Err().Error()
	}

	// Phase 3: concurrent upload stress test
	concurrentBudget := remainingBudget(totalCtx, opts.ConcurrentTimeout)
	result.ConcurrentUpload = measureProxyConcurrentUpload(
		totalCtx,
		client,
		opts.UploadURL,
		opts.Concurrency,
		opts.ConcurrentUploadBytes,
		concurrentBudget,
	)

	result.TotalDurationMs = time.Since(totalStart).Milliseconds()
	finalizeProxyBandwidthResult(result)
	return result
}

func remainingBudget(ctx context.Context, desired time.Duration) time.Duration {
	deadline, ok := ctx.Deadline()
	if !ok {
		return desired
	}
	rem := time.Until(deadline)
	if rem <= 0 {
		return 0
	}
	if desired <= 0 || rem < desired {
		return rem
	}
	return desired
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
	return measureProxyUploadWithSeed(ctx, client, targetURL, payloadBytes, timeout, defaultBandwidthPayloadSeed)
}

func measureProxyUploadWithSeed(ctx context.Context, client *http.Client, targetURL string, payloadBytes int64, timeout time.Duration, seed uint64) (int64, int64, int64, error) {
	phaseCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(phaseCtx, http.MethodPost, targetURL, newBandwidthPayloadReaderWithSeed(payloadBytes, seed))
	if err != nil {
		return 0, 0, 0, fmt.Errorf("构建上传请求失败: %w", err)
	}
	req.ContentLength = payloadBytes
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(newBandwidthPayloadReaderWithSeed(payloadBytes, seed)), nil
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

type concurrentUploadStreamOutcome struct {
	success    bool
	bytes      int64
	durationMs int64
	bps        int64
	errMsg     string
}

func measureProxyConcurrentUpload(
	ctx context.Context,
	client *http.Client,
	targetURL string,
	concurrency int,
	streamBytes int64,
	phaseTimeout time.Duration,
) *ProxyBandwidthConcurrentUploadResult {
	if concurrency <= 0 {
		concurrency = defaultProxyBandwidthConcurrency
	}
	if streamBytes <= 0 {
		streamBytes = defaultProxyBandwidthConcurrentUploadBytes
	}

	res := &ProxyBandwidthConcurrentUploadResult{
		Concurrency: concurrency,
		StreamBytes: streamBytes,
	}

	if ctx.Err() != nil || phaseTimeout <= 0 {
		res.FailedStreams = concurrency
		res.SuccessRate = 0
		errMsg := "整体测速超时，未执行并发上行压测"
		if ctx.Err() != nil {
			errMsg = fmt.Sprintf("并发上行未执行: %v", ctx.Err())
		}
		res.Errors = []string{errMsg}
		res.Status = classifyConcurrentUploadStatus(res)
		return res
	}

	phaseCtx, cancel := context.WithTimeout(ctx, phaseTimeout)
	defer cancel()

	outcomes := make([]concurrentUploadStreamOutcome, concurrency)
	start := time.Now()

	var wg sync.WaitGroup
	wg.Add(concurrency)
	for i := 0; i < concurrency; i++ {
		go func(idx int) {
			defer wg.Done()
			seed := defaultBandwidthPayloadSeed ^ (uint64(idx+1) * 0xbf58476d1ce4e5b9)
			bytesSent, durMs, bps, err := measureProxyUploadWithSeed(phaseCtx, client, targetURL, streamBytes, phaseTimeout, seed)
			if err != nil {
				outcomes[idx] = concurrentUploadStreamOutcome{
					success:    false,
					durationMs: durMs,
					errMsg:     err.Error(),
				}
				return
			}
			outcomes[idx] = concurrentUploadStreamOutcome{
				success:    true,
				bytes:      bytesSent,
				durationMs: durMs,
				bps:        bps,
			}
		}(i)
	}
	wg.Wait()

	wallElapsed := time.Since(start)
	res.WallDurationMs = maxInt64(wallElapsed.Milliseconds(), 1)

	durations := make([]int64, 0, concurrency)
	errCounts := make(map[string]int)
	errOrder := make([]string, 0)
	var totalBytes int64
	var sumStreamBps int64

	for _, o := range outcomes {
		if o.success {
			res.SuccessStreams++
			totalBytes += o.bytes
			sumStreamBps += o.bps
			durations = append(durations, o.durationMs)
		} else {
			res.FailedStreams++
			msg := strings.TrimSpace(o.errMsg)
			if msg == "" {
				msg = "上传测速失败"
			}
			if _, exists := errCounts[msg]; !exists {
				errOrder = append(errOrder, msg)
			}
			errCounts[msg]++
		}
	}

	res.TotalBytes = totalBytes
	res.SuccessRate = math.Round((float64(res.SuccessStreams)/float64(concurrency))*10000) / 10000

	if res.SuccessStreams > 0 {
		res.AggregateBytesPerSec = computeBytesPerSecond(totalBytes, wallElapsed)
		res.AvgStreamBytesPerSec = sumStreamBps / int64(res.SuccessStreams)

		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		res.P50DurationMs = bandwidthQuantile(durations, 0.50)
		res.P95DurationMs = bandwidthQuantile(durations, 0.95)
		res.MaxDurationMs = durations[len(durations)-1]
	}

	if len(errOrder) > 0 {
		limit := len(errOrder)
		if limit > proxyBandwidthMaxErrorSummaries {
			limit = proxyBandwidthMaxErrorSummaries
		}
		summaries := make([]string, 0, limit)
		for i := 0; i < limit; i++ {
			msg := errOrder[i]
			if count := errCounts[msg]; count > 1 {
				summaries = append(summaries, fmt.Sprintf("%s (×%d)", msg, count))
			} else {
				summaries = append(summaries, msg)
			}
		}
		res.Errors = summaries
	}

	res.Status = classifyConcurrentUploadStatus(res)
	return res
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

func classifyConcurrentUploadStatus(cu *ProxyBandwidthConcurrentUploadResult) string {
	if cu == nil || cu.Concurrency <= 0 || cu.SuccessStreams <= 0 {
		return "poor"
	}
	if cu.SuccessRate < proxyBandwidthConcurrentPoorSuccessRate {
		return "poor"
	}

	poorBps := proxyBandwidthConcurrentPoorAggregateBps
	degradedBps := proxyBandwidthConcurrentDegradedAggregateBps
	if cu.Concurrency == 1 {
		poorBps = proxyBandwidthCriticalThresholdBps
		degradedBps = proxyBandwidthDegradedThresholdBps
	}

	if cu.AggregateBytesPerSec < poorBps || cu.P95DurationMs >= proxyBandwidthConcurrentPoorP95Ms {
		return "poor"
	}
	if cu.SuccessRate < 1.0 || cu.AggregateBytesPerSec < degradedBps || cu.P95DurationMs >= proxyBandwidthConcurrentDegradedP95Ms {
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

	concurrentStatus := ""
	concurrentHasSuccess := false
	if result.ConcurrentUpload != nil {
		if result.ConcurrentUpload.Concurrency > 0 && result.ConcurrentUpload.SuccessRate == 0 && result.ConcurrentUpload.SuccessStreams > 0 {
			result.ConcurrentUpload.SuccessRate = math.Round((float64(result.ConcurrentUpload.SuccessStreams)/float64(result.ConcurrentUpload.Concurrency))*10000) / 10000
		}
		concurrentStatus = classifyConcurrentUploadStatus(result.ConcurrentUpload)
		result.ConcurrentUpload.Status = concurrentStatus
		concurrentHasSuccess = result.ConcurrentUpload.SuccessStreams > 0
	}

	if result.ConcurrentUpload != nil {
		result.Success = result.UploadSuccess && result.DownloadSuccess && concurrentHasSuccess
	} else {
		result.Success = result.UploadSuccess && result.DownloadSuccess
	}

	switch {
	case !result.UploadSuccess && !result.DownloadSuccess && !concurrentHasSuccess:
		result.Status = "failed"
	case !result.UploadSuccess || !result.DownloadSuccess ||
		result.UploadStatus == "critical" || result.DownloadStatus == "critical" ||
		concurrentStatus == "poor":
		result.Status = "critical"
	case result.UploadStatus == "degraded" || result.DownloadStatus == "degraded" || concurrentStatus == "degraded":
		result.Status = "degraded"
	default:
		result.Status = "healthy"
	}

	upPrefix := "上行"
	if result.ConcurrentUpload != nil {
		upPrefix = "单流上行"
	}
	upPart := upPrefix + "失败"
	if result.UploadSuccess {
		upPart = fmt.Sprintf("%s %s", upPrefix, formatBandwidthRate(result.UploadBytesPerSec))
		switch result.UploadStatus {
		case "critical":
			upPart += "（严重限速）"
		case "degraded":
			upPart += "（偏慢）"
		}
	}
	downPart := "下行失败"
	if result.DownloadSuccess {
		downPart = fmt.Sprintf("下行 %s", formatBandwidthRate(result.DownloadBytesPerSec))
		switch result.DownloadStatus {
		case "critical":
			downPart += "（严重限速）"
		case "degraded":
			downPart += "（偏慢）"
		}
	}

	summary := fmt.Sprintf("%s / %s", upPart, downPart)
	if cu := result.ConcurrentUpload; cu != nil {
		var concPart string
		if cu.SuccessStreams <= 0 {
			concPart = fmt.Sprintf("并发上行(%dx) 失败 (0/%d)", cu.Concurrency, cu.Concurrency)
		} else {
			statusTag := ""
			switch cu.Status {
			case "poor":
				statusTag = "（并发瓶颈）"
			case "degraded":
				statusTag = "（偏慢）"
			}
			concPart = fmt.Sprintf(
				"并发上行(%dx) %s%s (P95 %dms, %d/%d)",
				cu.Concurrency,
				formatBandwidthRate(cu.AggregateBytesPerSec),
				statusTag,
				cu.P95DurationMs,
				cu.SuccessStreams,
				cu.Concurrency,
			)
		}
		summary = fmt.Sprintf("%s | %s", summary, concPart)
	}
	result.Summary = summary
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
		merged.Success = result.UploadSuccess || result.DownloadSuccess || (result.ConcurrentUpload != nil && result.ConcurrentUpload.SuccessStreams > 0)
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

	if cu := result.ConcurrentUpload; cu != nil {
		merged.BandwidthConcurrentUploadStatus = cu.Status
		successStreams := cu.SuccessStreams
		totalStreams := cu.Concurrency
		merged.BandwidthConcurrentUploadSuccess = &successStreams
		merged.BandwidthConcurrentUploadTotal = &totalStreams
		if cu.SuccessStreams > 0 {
			aggBps := cu.AggregateBytesPerSec
			p95Ms := cu.P95DurationMs
			merged.BandwidthConcurrentUploadBps = &aggBps
			merged.BandwidthConcurrentUploadP95Ms = &p95Ms
		} else {
			merged.BandwidthConcurrentUploadBps = nil
			merged.BandwidthConcurrentUploadP95Ms = nil
		}
	} else {
		merged.BandwidthConcurrentUploadStatus = ""
		merged.BandwidthConcurrentUploadBps = nil
		merged.BandwidthConcurrentUploadP95Ms = nil
		merged.BandwidthConcurrentUploadSuccess = nil
		merged.BandwidthConcurrentUploadTotal = nil
	}

	if err := s.proxyLatencyCache.SetProxyLatency(ctx, proxyID, &merged); err != nil {
		logger.LegacyPrintf("service.admin", "Warning: store proxy bandwidth cache failed: %v", err)
	}
}

const defaultBandwidthPayloadSeed uint64 = 0x9e3779b97f4a7c15

// bandwidthPayloadReader streams incompressible pseudo-random bytes with zero heap allocation
// so transparent proxy/tunnel compression cannot skew upload speed measurements.
type bandwidthPayloadReader struct {
	remaining int64
	state     uint64
}

func newBandwidthPayloadReader(size int64) *bandwidthPayloadReader {
	return newBandwidthPayloadReaderWithSeed(size, defaultBandwidthPayloadSeed)
}

func newBandwidthPayloadReaderWithSeed(size int64, seed uint64) *bandwidthPayloadReader {
	if size < 0 {
		size = 0
	}
	if seed == 0 {
		seed = defaultBandwidthPayloadSeed
	}
	return &bandwidthPayloadReader{
		remaining: size,
		state:     seed,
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

// bandwidthQuantile computes the nearest-rank quantile of a non-empty ascending slice.
func bandwidthQuantile(sorted []int64, q float64) int64 {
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
