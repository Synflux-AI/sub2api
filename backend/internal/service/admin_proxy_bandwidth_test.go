package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type stubBandwidthProxyRepo struct {
	ProxyRepository
	proxy *Proxy
	err   error
}

func (r *stubBandwidthProxyRepo) GetByID(_ context.Context, _ int64) (*Proxy, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.proxy, nil
}

type memoryProxyLatencyCache struct {
	data map[int64]*ProxyLatencyInfo
}

func newMemoryProxyLatencyCache() *memoryProxyLatencyCache {
	return &memoryProxyLatencyCache{data: make(map[int64]*ProxyLatencyInfo)}
}

func (c *memoryProxyLatencyCache) GetProxyLatencies(_ context.Context, proxyIDs []int64) (map[int64]*ProxyLatencyInfo, error) {
	out := make(map[int64]*ProxyLatencyInfo, len(proxyIDs))
	for _, id := range proxyIDs {
		if info, ok := c.data[id]; ok && info != nil {
			cp := *info
			out[id] = &cp
		}
	}
	return out, nil
}

func (c *memoryProxyLatencyCache) SetProxyLatency(_ context.Context, proxyID int64, info *ProxyLatencyInfo) error {
	if info == nil {
		return nil
	}
	cp := *info
	c.data[proxyID] = &cp
	return nil
}

func TestFinalizeProxyBandwidthResult_Grading(t *testing.T) {
	t.Run("healthy upload and download", func(t *testing.T) {
		res := &ProxyBandwidthTestResult{
			UploadSuccess:       true,
			UploadBytesPerSec:   25 * 1024 * 1024,
			DownloadSuccess:     true,
			DownloadBytesPerSec: 40 * 1024 * 1024,
		}
		finalizeProxyBandwidthResult(res)
		require.True(t, res.Success)
		require.Equal(t, "healthy", res.UploadStatus)
		require.Equal(t, "healthy", res.DownloadStatus)
		require.Equal(t, "healthy", res.Status)
		require.Contains(t, res.Summary, "25.0 MB/s")
		require.Contains(t, res.Summary, "40.0 MB/s")
	})

	t.Run("upload throttled while download is fast", func(t *testing.T) {
		res := &ProxyBandwidthTestResult{
			UploadSuccess:       true,
			UploadBytesPerSec:   180 * 1024, // 180 KB/s
			DownloadSuccess:     true,
			DownloadBytesPerSec: 32 * 1024 * 1024,
		}
		finalizeProxyBandwidthResult(res)
		require.True(t, res.Success)
		require.Equal(t, "critical", res.UploadStatus)
		require.Equal(t, "healthy", res.DownloadStatus)
		require.Equal(t, "critical", res.Status)
		require.Contains(t, res.Summary, "严重限速")
	})

	t.Run("degraded upload speed", func(t *testing.T) {
		res := &ProxyBandwidthTestResult{
			UploadSuccess:       true,
			UploadBytesPerSec:   1024 * 1024, // 1 MB/s
			DownloadSuccess:     true,
			DownloadBytesPerSec: 15 * 1024 * 1024,
		}
		finalizeProxyBandwidthResult(res)
		require.True(t, res.Success)
		require.Equal(t, "degraded", res.UploadStatus)
		require.Equal(t, "healthy", res.DownloadStatus)
		require.Equal(t, "degraded", res.Status)
		require.Contains(t, res.Summary, "偏慢")
	})

	t.Run("upload failed download succeeded", func(t *testing.T) {
		res := &ProxyBandwidthTestResult{
			UploadSuccess:       false,
			UploadError:         "timeout",
			DownloadSuccess:     true,
			DownloadBytesPerSec: 20 * 1024 * 1024,
		}
		finalizeProxyBandwidthResult(res)
		require.False(t, res.Success)
		require.Equal(t, "failed", res.UploadStatus)
		require.Equal(t, "healthy", res.DownloadStatus)
		require.Equal(t, "critical", res.Status)
	})

	t.Run("both failed", func(t *testing.T) {
		res := &ProxyBandwidthTestResult{
			UploadSuccess:   false,
			DownloadSuccess: false,
		}
		finalizeProxyBandwidthResult(res)
		require.False(t, res.Success)
		require.Equal(t, "failed", res.UploadStatus)
		require.Equal(t, "failed", res.DownloadStatus)
		require.Equal(t, "failed", res.Status)
	})
}

func TestRunProxyBandwidthTest_SuccessAndWarmup(t *testing.T) {
	var warmupCalls atomic.Int32
	var receivedUploadBytes atomic.Int64

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__up":
			require.Equal(t, http.MethodPost, r.Method)
			n, err := io.Copy(io.Discard, r.Body)
			require.NoError(t, err)
			receivedUploadBytes.Store(n)
			w.WriteHeader(http.StatusOK)
		case "/__down":
			require.Equal(t, http.MethodGet, r.Method)
			size, _ := strconv.ParseInt(r.URL.Query().Get("bytes"), 10, 64)
			if size == 0 {
				warmupCalls.Add(1)
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, newBandwidthPayloadReader(size))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	opts := proxyBandwidthTestOptions{
		UploadURL:     server.URL + "/__up",
		DownloadURL:   server.URL + "/__down?bytes=262144",
		WarmupURL:     server.URL + "/__down?bytes=0",
		UploadBytes:   131072,
		DownloadBytes: 262144,
		PhaseTimeout:  5 * time.Second,
	}

	result := runProxyBandwidthTest(context.Background(), server.Client(), 42, opts)
	require.Equal(t, int64(42), result.ProxyID)
	require.Equal(t, int32(1), warmupCalls.Load())
	require.Equal(t, int64(131072), receivedUploadBytes.Load())
	require.True(t, result.Success)
	require.True(t, result.UploadSuccess)
	require.True(t, result.DownloadSuccess)
	require.Equal(t, int64(131072), result.UploadBytes)
	require.Equal(t, int64(262144), result.DownloadBytes)
	require.Greater(t, result.UploadBytesPerSec, int64(0))
	require.Greater(t, result.DownloadBytesPerSec, int64(0))
	require.Equal(t, "healthy", result.Status)
}

func TestRunProxyBandwidthTest_ThrottledUploadDetected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__up":
			_, _ = io.Copy(io.Discard, r.Body)
			// Simulate upload throttling: 64 KiB taking ~350ms -> ~187 KB/s (< 512 KB/s critical)
			time.Sleep(350 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		case "/__down":
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, newBandwidthPayloadReader(256*1024))
		}
	}))
	defer server.Close()

	opts := proxyBandwidthTestOptions{
		UploadURL:     server.URL + "/__up",
		DownloadURL:   server.URL + "/__down",
		UploadBytes:   64 * 1024,
		DownloadBytes: 256 * 1024,
		PhaseTimeout:  5 * time.Second,
	}

	result := runProxyBandwidthTest(context.Background(), server.Client(), 7, opts)
	require.True(t, result.Success)
	require.Equal(t, "critical", result.UploadStatus)
	require.Equal(t, "healthy", result.DownloadStatus)
	require.Equal(t, "critical", result.Status)
	require.Less(t, result.UploadBytesPerSec, proxyBandwidthCriticalThresholdBps)
}

func TestRunProxyBandwidthTest_UploadFailureStillRunsDownload(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__up":
			w.WriteHeader(http.StatusBadGateway)
		case "/__down":
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, newBandwidthPayloadReader(128*1024))
		}
	}))
	defer server.Close()

	opts := proxyBandwidthTestOptions{
		UploadURL:     server.URL + "/__up",
		DownloadURL:   server.URL + "/__down",
		UploadBytes:   64 * 1024,
		DownloadBytes: 128 * 1024,
		PhaseTimeout:  3 * time.Second,
	}

	result := runProxyBandwidthTest(context.Background(), server.Client(), 9, opts)
	require.False(t, result.Success)
	require.False(t, result.UploadSuccess)
	require.Contains(t, result.UploadError, "502")
	require.True(t, result.DownloadSuccess)
	require.Equal(t, "failed", result.UploadStatus)
	require.Equal(t, "critical", result.Status)
}

func TestRunProxyBandwidthTest_DownloadPartialOnTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__up":
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		case "/__down":
			w.Header().Set("Content-Length", strconv.Itoa(2*1024*1024))
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, newBandwidthPayloadReader(96*1024))
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		}
	}))
	defer server.Close()

	opts := proxyBandwidthTestOptions{
		UploadURL:     server.URL + "/__up",
		DownloadURL:   server.URL + "/__down",
		UploadBytes:   64 * 1024,
		DownloadBytes: 2 * 1024 * 1024,
		PhaseTimeout:  250 * time.Millisecond,
	}

	result := runProxyBandwidthTest(context.Background(), server.Client(), 11, opts)
	require.True(t, result.DownloadSuccess)
	require.True(t, result.DownloadPartial)
	require.GreaterOrEqual(t, result.DownloadBytes, proxyBandwidthMinPartialBytes)
	require.Greater(t, result.DownloadBytesPerSec, int64(0))
}

func TestRunProxyBandwidthTest_RejectsRedirect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/internal", http.StatusFound)
	}))
	defer server.Close()

	client := *server.Client()
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return errors.New("redirects are not allowed during bandwidth test")
	}

	opts := proxyBandwidthTestOptions{
		UploadURL:     server.URL + "/__up",
		DownloadURL:   server.URL + "/__down",
		UploadBytes:   64 * 1024,
		DownloadBytes: 64 * 1024,
		PhaseTimeout:  3 * time.Second,
	}

	result := runProxyBandwidthTest(context.Background(), &client, 15, opts)
	require.False(t, result.Success)
	require.False(t, result.UploadSuccess)
	require.False(t, result.DownloadSuccess)
	require.Contains(t, result.UploadError, "redirects are not allowed")
	require.Contains(t, result.DownloadError, "redirects are not allowed")
	require.Equal(t, "failed", result.Status)
}

func TestTestProxyBandwidth_BlocksPrivateTargetSSRF(t *testing.T) {
	cache := newMemoryProxyLatencyCache()
	svc := &adminServiceImpl{
		cfg: &config.Config{
			Security: config.SecurityConfig{
				URLAllowlist: config.URLAllowlistConfig{
					Enabled:           true,
					AllowPrivateHosts: false,
					AllowInsecureHTTP: true,
				},
				ProxyProbe: config.ProxyProbeConfig{
					Bandwidth: config.ProxyBandwidthProbeConfig{
						UploadURL:   "http://127.0.0.1:18080/__up",
						DownloadURL: "http://127.0.0.1:18080/__down",
					},
				},
			},
		},
		proxyRepo: &stubBandwidthProxyRepo{
			proxy: &Proxy{ID: 5, Protocol: "http", Host: "proxy.example.com", Port: 8080},
		},
		proxyLatencyCache: cache,
	}

	result, err := svc.TestProxyBandwidth(context.Background(), 5)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Equal(t, "failed", result.Status)
	require.Contains(t, result.UploadError, "host is not allowed")
}

func TestSaveProxyBandwidthSnapshot_PreservesExistingCacheFields(t *testing.T) {
	cache := newMemoryProxyLatencyCache()
	svc := &adminServiceImpl{proxyLatencyCache: cache}

	latency := int64(88)
	score := 95
	qualityAt := int64(1700000000)
	require.NoError(t, cache.SetProxyLatency(context.Background(), 10, &ProxyLatencyInfo{
		Success:          true,
		LatencyMs:        &latency,
		Message:          "Proxy is accessible",
		IPAddress:        "1.2.3.4",
		Country:          "Japan",
		QualityStatus:    "healthy",
		QualityScore:     &score,
		QualityGrade:     "A",
		QualityCheckedAt: &qualityAt,
		UpdatedAt:        time.Now(),
	}))

	bwCheckedAt := int64(1700000100)
	svc.saveProxyBandwidthSnapshot(context.Background(), 10, &ProxyBandwidthTestResult{
		ProxyID:             10,
		Success:             true,
		Status:              "critical",
		Summary:             "上行 200.0 KB/s（严重限速） / 下行 25.0 MB/s",
		UploadSuccess:       true,
		UploadBytesPerSec:   200 * 1024,
		UploadDurationMs:    5120,
		UploadStatus:        "critical",
		DownloadSuccess:     true,
		DownloadBytesPerSec: 25 * 1024 * 1024,
		DownloadDurationMs:  80,
		DownloadStatus:      "healthy",
		CheckedAt:           bwCheckedAt,
	})

	// Subsequent latency update must preserve the bandwidth snapshot.
	newLatency := int64(75)
	svc.saveProxyLatency(context.Background(), 10, &ProxyLatencyInfo{
		Success:   true,
		LatencyMs: &newLatency,
		IPAddress: "1.2.3.4",
		UpdatedAt: time.Now(),
	})

	proxies := []ProxyWithAccountCount{{Proxy: Proxy{ID: 10}}}
	svc.attachProxyLatency(context.Background(), proxies)

	require.Equal(t, "success", proxies[0].LatencyStatus)
	require.NotNil(t, proxies[0].LatencyMs)
	require.Equal(t, int64(75), *proxies[0].LatencyMs)
	require.Equal(t, "healthy", proxies[0].QualityStatus)
	require.Equal(t, "A", proxies[0].QualityGrade)
	require.Equal(t, "critical", proxies[0].BandwidthStatus)
	require.Equal(t, "critical", proxies[0].BandwidthUploadStatus)
	require.Equal(t, "healthy", proxies[0].BandwidthDownloadStatus)
	require.NotNil(t, proxies[0].BandwidthUploadBps)
	require.Equal(t, int64(200*1024), *proxies[0].BandwidthUploadBps)
	require.NotNil(t, proxies[0].BandwidthDownloadBps)
	require.Equal(t, int64(25*1024*1024), *proxies[0].BandwidthDownloadBps)
	require.NotNil(t, proxies[0].BandwidthCheckedAt)
	require.Equal(t, bwCheckedAt, *proxies[0].BandwidthCheckedAt)
}

func TestBandwidthPayloadReader_ExactLengthAndEntropy(t *testing.T) {
	const total = 100003
	r := newBandwidthPayloadReader(total)
	buf := make([]byte, 137)
	var read int64
	seen := make(map[byte]bool, 256)
	for {
		n, err := r.Read(buf)
		for i := 0; i < n; i++ {
			seen[buf[i]] = true
		}
		read += int64(n)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
	}
	require.Equal(t, int64(total), read)
	require.Greater(t, len(seen), 200)
}
