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

func TestResolveProxyBandwidthOptions_DefaultsAndOverrides(t *testing.T) {
	svc := &adminServiceImpl{}

	t.Run("upgraded defaults with nil input", func(t *testing.T) {
		opts, _, _, _, err := svc.resolveProxyBandwidthOptions(nil)
		require.NoError(t, err)
		require.Equal(t, int64(4*1024*1024), opts.UploadBytes)
		require.Equal(t, int64(8*1024*1024), opts.DownloadBytes)
		require.Equal(t, defaultProxyBandwidthPhaseTimeout, opts.PhaseTimeout)
		require.Equal(t, 6, opts.Concurrency)
		require.Equal(t, int64(2*1024*1024), opts.ConcurrentUploadBytes)
		require.Equal(t, defaultProxyBandwidthTotalTimeout, opts.TotalTimeout)
		require.Contains(t, opts.DownloadURL, "bytes=8388608")
		require.Contains(t, opts.WarmupURL, "bytes=0")
	})

	t.Run("custom input overrides defaults and updates download url bytes", func(t *testing.T) {
		up := int64(2 * 1024 * 1024)
		down := int64(4 * 1024 * 1024)
		conc := 10
		concBytes := int64(1 * 1024 * 1024)
		timeoutSec := 45

		opts, _, _, _, err := svc.resolveProxyBandwidthOptions(&ProxyBandwidthTestInput{
			UploadBytes:           &up,
			DownloadBytes:         &down,
			Concurrency:           &conc,
			ConcurrentUploadBytes: &concBytes,
			TimeoutSec:            &timeoutSec,
		})
		require.NoError(t, err)
		require.Equal(t, up, opts.UploadBytes)
		require.Equal(t, down, opts.DownloadBytes)
		require.Equal(t, conc, opts.Concurrency)
		require.Equal(t, concBytes, opts.ConcurrentUploadBytes)
		require.Equal(t, 45*time.Second, opts.TotalTimeout)
		require.Contains(t, opts.DownloadURL, "bytes=4194304")
	})

	t.Run("rejects out-of-bounds overrides and excessive total concurrent payload", func(t *testing.T) {
		intPtr := func(v int) *int { return &v }
		int64Ptr := func(v int64) *int64 { return &v }

		cases := []struct {
			name    string
			input   *ProxyBandwidthTestInput
			wantErr string
		}{
			{name: "concurrency zero", input: &ProxyBandwidthTestInput{Concurrency: intPtr(0)}, wantErr: "concurrency must be between"},
			{name: "concurrency > 16", input: &ProxyBandwidthTestInput{Concurrency: intPtr(17)}, wantErr: "concurrency must be between"},
			{name: "upload_bytes too small", input: &ProxyBandwidthTestInput{UploadBytes: int64Ptr(1024)}, wantErr: "upload_bytes must be between"},
			{name: "upload_bytes too large", input: &ProxyBandwidthTestInput{UploadBytes: int64Ptr(16 * 1024 * 1024)}, wantErr: "upload_bytes must be between"},
			{name: "download_bytes too large", input: &ProxyBandwidthTestInput{DownloadBytes: int64Ptr(32 * 1024 * 1024)}, wantErr: "download_bytes must be between"},
			{name: "concurrent_upload_bytes too small", input: &ProxyBandwidthTestInput{ConcurrentUploadBytes: int64Ptr(1024)}, wantErr: "concurrent_upload_bytes must be between"},
			{name: "concurrent_upload_bytes too large", input: &ProxyBandwidthTestInput{ConcurrentUploadBytes: int64Ptr(8 * 1024 * 1024)}, wantErr: "concurrent_upload_bytes must be between"},
			{name: "total concurrent payload > 32MiB", input: &ProxyBandwidthTestInput{Concurrency: intPtr(12), ConcurrentUploadBytes: int64Ptr(4 * 1024 * 1024)}, wantErr: "must not exceed"},
			{name: "timeout_sec too small", input: &ProxyBandwidthTestInput{TimeoutSec: intPtr(5)}, wantErr: "timeout_sec must be between"},
			{name: "timeout_sec too large", input: &ProxyBandwidthTestInput{TimeoutSec: intPtr(65)}, wantErr: "timeout_sec must be between"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, _, _, _, err := svc.resolveProxyBandwidthOptions(tc.input)
				require.ErrorContains(t, err, tc.wantErr)
			})
		}
	})
}

func TestBandwidthQuantile(t *testing.T) {
	require.Equal(t, int64(0), bandwidthQuantile(nil, 0.50))
	require.Equal(t, int64(120), bandwidthQuantile([]int64{120}, 0.50))
	require.Equal(t, int64(120), bandwidthQuantile([]int64{120}, 0.95))

	samples := []int64{100, 200, 300, 400, 500, 600}
	require.Equal(t, int64(300), bandwidthQuantile(samples, 0.50))
	require.Equal(t, int64(600), bandwidthQuantile(samples, 0.95))

	ten := []int64{10, 20, 30, 40, 50, 60, 70, 80, 90, 100}
	require.Equal(t, int64(50), bandwidthQuantile(ten, 0.50))
	require.Equal(t, int64(100), bandwidthQuantile(ten, 0.95))
}

func TestFinalizeProxyBandwidthResult_Grading(t *testing.T) {
	t.Run("healthy upload and download without concurrent", func(t *testing.T) {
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

	t.Run("single healthy but concurrent poor elevates overall status to critical", func(t *testing.T) {
		res := &ProxyBandwidthTestResult{
			UploadSuccess:       true,
			UploadBytesPerSec:   3 * 1024 * 1024,
			DownloadSuccess:     true,
			DownloadBytesPerSec: 30 * 1024 * 1024,
			ConcurrentUpload: &ProxyBandwidthConcurrentUploadResult{
				Concurrency:          6,
				StreamBytes:          2 * 1024 * 1024,
				SuccessStreams:       6,
				SuccessRate:          1.0,
				AggregateBytesPerSec: 980 * 1024, // < 1.5 MB/s -> poor
				AvgStreamBytesPerSec: 163 * 1024,
				P50DurationMs:        9500,
				P95DurationMs:        12800,
				MaxDurationMs:        12800,
			},
		}
		finalizeProxyBandwidthResult(res)
		require.True(t, res.Success)
		require.Equal(t, "healthy", res.UploadStatus)
		require.Equal(t, "healthy", res.DownloadStatus)
		require.Equal(t, "poor", res.ConcurrentUpload.Status)
		require.Equal(t, "critical", res.Status)
		require.Contains(t, res.Summary, "单流上行 3.0 MB/s")
		require.Contains(t, res.Summary, "并发上行(6x) 980.0 KB/s（并发瓶颈）")
		require.Contains(t, res.Summary, "P95 12800ms, 6/6")
	})

	t.Run("concurrent tail latency spike alone triggers poor", func(t *testing.T) {
		res := &ProxyBandwidthTestResult{
			UploadSuccess:       true,
			UploadBytesPerSec:   10 * 1024 * 1024,
			DownloadSuccess:     true,
			DownloadBytesPerSec: 25 * 1024 * 1024,
			ConcurrentUpload: &ProxyBandwidthConcurrentUploadResult{
				Concurrency:          6,
				SuccessStreams:       6,
				SuccessRate:          1.0,
				AggregateBytesPerSec: 6 * 1024 * 1024,
				P95DurationMs:        8500, // >= 8000ms -> poor
			},
		}
		finalizeProxyBandwidthResult(res)
		require.Equal(t, "poor", res.ConcurrentUpload.Status)
		require.Equal(t, "critical", res.Status)
	})

	t.Run("concurrent partial failure 5/6 degrades status, 4/6 marks poor", func(t *testing.T) {
		degradedRes := &ProxyBandwidthTestResult{
			UploadSuccess:       true,
			UploadBytesPerSec:   10 * 1024 * 1024,
			DownloadSuccess:     true,
			DownloadBytesPerSec: 25 * 1024 * 1024,
			ConcurrentUpload: &ProxyBandwidthConcurrentUploadResult{
				Concurrency:          6,
				SuccessStreams:       5,
				FailedStreams:        1,
				SuccessRate:          0.8333,
				AggregateBytesPerSec: 8 * 1024 * 1024,
				P95DurationMs:        1500,
			},
		}
		finalizeProxyBandwidthResult(degradedRes)
		require.True(t, degradedRes.Success)
		require.Equal(t, "degraded", degradedRes.ConcurrentUpload.Status)
		require.Equal(t, "degraded", degradedRes.Status)

		poorRes := &ProxyBandwidthTestResult{
			UploadSuccess:       true,
			UploadBytesPerSec:   10 * 1024 * 1024,
			DownloadSuccess:     true,
			DownloadBytesPerSec: 25 * 1024 * 1024,
			ConcurrentUpload: &ProxyBandwidthConcurrentUploadResult{
				Concurrency:          6,
				SuccessStreams:       4,
				FailedStreams:        2,
				SuccessRate:          0.6667, // < 0.75 -> poor
				AggregateBytesPerSec: 8 * 1024 * 1024,
				P95DurationMs:        1500,
			},
		}
		finalizeProxyBandwidthResult(poorRes)
		require.Equal(t, "poor", poorRes.ConcurrentUpload.Status)
		require.Equal(t, "critical", poorRes.Status)
	})

	t.Run("concurrency=1 uses single-stream throughput thresholds", func(t *testing.T) {
		cu := &ProxyBandwidthConcurrentUploadResult{
			Concurrency:          1,
			SuccessStreams:       1,
			SuccessRate:          1.0,
			AggregateBytesPerSec: 2500 * 1024, // 2.5 MB/s >= 2 MB/s -> healthy for 1 stream
			P95DurationMs:        1200,
		}
		require.Equal(t, "healthy", classifyConcurrentUploadStatus(cu))

		cu.AggregateBytesPerSec = 400 * 1024 // < 512 KB/s -> poor
		require.Equal(t, "poor", classifyConcurrentUploadStatus(cu))
	})
}

func TestRunProxyBandwidthTest_SuccessAndWarmup(t *testing.T) {
	var warmupCalls atomic.Int32
	var uploadCalls atomic.Int32
	var totalReceivedUploadBytes atomic.Int64

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__up":
			require.Equal(t, http.MethodPost, r.Method)
			n, err := io.Copy(io.Discard, r.Body)
			require.NoError(t, err)
			uploadCalls.Add(1)
			totalReceivedUploadBytes.Add(n)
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
		UploadURL:             server.URL + "/__up",
		DownloadURL:           server.URL + "/__down?bytes=262144",
		WarmupURL:             server.URL + "/__down?bytes=0",
		UploadBytes:           131072,
		DownloadBytes:         262144,
		PhaseTimeout:          5 * time.Second,
		Concurrency:           4,
		ConcurrentUploadBytes: 65536,
		ConcurrentTimeout:     5 * time.Second,
		TotalTimeout:          15 * time.Second,
	}

	result := runProxyBandwidthTest(context.Background(), server.Client(), 42, opts)
	require.Equal(t, int64(42), result.ProxyID)
	require.Equal(t, int32(1), warmupCalls.Load())
	require.Equal(t, int32(5), uploadCalls.Load()) // 1 single + 4 concurrent
	require.Equal(t, int64(131072+4*65536), totalReceivedUploadBytes.Load())
	require.True(t, result.Success)
	require.True(t, result.UploadSuccess)
	require.True(t, result.DownloadSuccess)
	require.Equal(t, int64(131072), result.UploadBytes)
	require.Equal(t, int64(262144), result.DownloadBytes)
	require.Greater(t, result.UploadBytesPerSec, int64(0))
	require.Greater(t, result.DownloadBytesPerSec, int64(0))

	require.NotNil(t, result.ConcurrentUpload)
	require.Equal(t, 4, result.ConcurrentUpload.Concurrency)
	require.Equal(t, 4, result.ConcurrentUpload.SuccessStreams)
	require.Equal(t, 0, result.ConcurrentUpload.FailedStreams)
	require.Equal(t, 1.0, result.ConcurrentUpload.SuccessRate)
	require.Equal(t, int64(4*65536), result.ConcurrentUpload.TotalBytes)
	require.Greater(t, result.ConcurrentUpload.AggregateBytesPerSec, int64(0))
	require.Greater(t, result.ConcurrentUpload.AvgStreamBytesPerSec, int64(0))
	require.GreaterOrEqual(t, result.ConcurrentUpload.P95DurationMs, result.ConcurrentUpload.P50DurationMs)
	require.GreaterOrEqual(t, result.ConcurrentUpload.MaxDurationMs, result.ConcurrentUpload.P95DurationMs)
	require.Equal(t, "healthy", result.ConcurrentUpload.Status)
	require.Equal(t, "healthy", result.Status)
}

func TestRunProxyBandwidthTest_ConcurrentPartialFailureAndErrors(t *testing.T) {
	var uploadSeq atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__up":
			seq := uploadSeq.Add(1)
			_, _ = io.Copy(io.Discard, r.Body)
			// Call #1 is single-stream upload (succeeds).
			// Calls #2..#7 are 6 concurrent uploads: make 2 of them fail with 502, 4 succeed.
			if seq == 3 || seq == 5 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			time.Sleep(15 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		case "/__down":
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, newBandwidthPayloadReader(128*1024))
		}
	}))
	defer server.Close()

	opts := proxyBandwidthTestOptions{
		UploadURL:             server.URL + "/__up",
		DownloadURL:           server.URL + "/__down",
		UploadBytes:           64 * 1024,
		DownloadBytes:         128 * 1024,
		PhaseTimeout:          5 * time.Second,
		Concurrency:           6,
		ConcurrentUploadBytes: 64 * 1024,
		ConcurrentTimeout:     5 * time.Second,
		TotalTimeout:          15 * time.Second,
	}

	result := runProxyBandwidthTest(context.Background(), server.Client(), 21, opts)
	require.True(t, result.UploadSuccess)
	require.True(t, result.DownloadSuccess)
	require.NotNil(t, result.ConcurrentUpload)
	require.Equal(t, 6, result.ConcurrentUpload.Concurrency)
	require.Equal(t, 4, result.ConcurrentUpload.SuccessStreams)
	require.Equal(t, 2, result.ConcurrentUpload.FailedStreams)
	require.InDelta(t, 0.6667, result.ConcurrentUpload.SuccessRate, 0.0001)
	require.Equal(t, int64(4*64*1024), result.ConcurrentUpload.TotalBytes)
	require.Greater(t, result.ConcurrentUpload.AggregateBytesPerSec, int64(0))
	require.Greater(t, result.ConcurrentUpload.AvgStreamBytesPerSec, int64(0))
	require.Greater(t, result.ConcurrentUpload.P50DurationMs, int64(0))
	require.GreaterOrEqual(t, result.ConcurrentUpload.P95DurationMs, result.ConcurrentUpload.P50DurationMs)
	require.Len(t, result.ConcurrentUpload.Errors, 1)
	require.Contains(t, result.ConcurrentUpload.Errors[0], "HTTP 502")
	require.Contains(t, result.ConcurrentUpload.Errors[0], "×2")
	require.Equal(t, "poor", result.ConcurrentUpload.Status)
	require.Equal(t, "critical", result.Status)
}

func TestRunProxyBandwidthTest_ConcurrentPartialTimeoutPreservesMetrics(t *testing.T) {
	var uploadSeq atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__up":
			seq := uploadSeq.Add(1)
			_, _ = io.Copy(io.Discard, r.Body)
			// Call #1 is single-stream; among 4 concurrent streams, #3 hangs past phase timeout.
			if seq == 3 {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(2 * time.Second):
				}
			}
			w.WriteHeader(http.StatusOK)
		case "/__down":
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, newBandwidthPayloadReader(128*1024))
		}
	}))
	defer server.Close()

	opts := proxyBandwidthTestOptions{
		UploadURL:             server.URL + "/__up",
		DownloadURL:           server.URL + "/__down",
		UploadBytes:           64 * 1024,
		DownloadBytes:         128 * 1024,
		PhaseTimeout:          3 * time.Second,
		Concurrency:           4,
		ConcurrentUploadBytes: 64 * 1024,
		ConcurrentTimeout:     250 * time.Millisecond,
		TotalTimeout:          10 * time.Second,
	}

	result := runProxyBandwidthTest(context.Background(), server.Client(), 22, opts)
	require.NotNil(t, result.ConcurrentUpload)
	require.Equal(t, 4, result.ConcurrentUpload.Concurrency)
	require.Equal(t, 3, result.ConcurrentUpload.SuccessStreams)
	require.Equal(t, 1, result.ConcurrentUpload.FailedStreams)
	require.Equal(t, 0.75, result.ConcurrentUpload.SuccessRate)
	require.Equal(t, int64(3*64*1024), result.ConcurrentUpload.TotalBytes)
	require.Greater(t, result.ConcurrentUpload.AggregateBytesPerSec, int64(0))
	require.Greater(t, result.ConcurrentUpload.P95DurationMs, int64(0))
	require.NotEmpty(t, result.ConcurrentUpload.Errors)
}

func TestRunProxyBandwidthTest_OverallTimeoutPreservesCompletedPhases(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__up":
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		case "/__down":
			// Delay download long enough to consume the entire overall timeout budget.
			select {
			case <-r.Context().Done():
				return
			case <-time.After(2 * time.Second):
			}
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	opts := proxyBandwidthTestOptions{
		UploadURL:             server.URL + "/__up",
		DownloadURL:           server.URL + "/__down",
		UploadBytes:           64 * 1024,
		DownloadBytes:         128 * 1024,
		PhaseTimeout:          300 * time.Millisecond,
		Concurrency:           4,
		ConcurrentUploadBytes: 64 * 1024,
		ConcurrentTimeout:     300 * time.Millisecond,
		TotalTimeout:          180 * time.Millisecond,
	}

	result := runProxyBandwidthTest(context.Background(), server.Client(), 23, opts)
	require.True(t, result.UploadSuccess)
	require.Greater(t, result.UploadBytesPerSec, int64(0))
	require.False(t, result.DownloadSuccess)
	require.NotNil(t, result.ConcurrentUpload)
	require.Equal(t, 4, result.ConcurrentUpload.Concurrency)
	require.Equal(t, 0, result.ConcurrentUpload.SuccessStreams)
	require.Equal(t, 4, result.ConcurrentUpload.FailedStreams)
	require.Equal(t, "poor", result.ConcurrentUpload.Status)
	require.NotEmpty(t, result.ConcurrentUpload.Errors)
	require.Equal(t, "critical", result.Status)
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
		UploadURL:             server.URL + "/__up",
		DownloadURL:           server.URL + "/__down",
		UploadBytes:           64 * 1024,
		DownloadBytes:         256 * 1024,
		PhaseTimeout:          5 * time.Second,
		Concurrency:           2,
		ConcurrentUploadBytes: 64 * 1024,
		ConcurrentTimeout:     5 * time.Second,
		TotalTimeout:          15 * time.Second,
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
		UploadURL:             server.URL + "/__up",
		DownloadURL:           server.URL + "/__down",
		UploadBytes:           64 * 1024,
		DownloadBytes:         128 * 1024,
		PhaseTimeout:          3 * time.Second,
		Concurrency:           2,
		ConcurrentUploadBytes: 64 * 1024,
		ConcurrentTimeout:     3 * time.Second,
		TotalTimeout:          10 * time.Second,
	}

	result := runProxyBandwidthTest(context.Background(), server.Client(), 9, opts)
	require.False(t, result.Success)
	require.False(t, result.UploadSuccess)
	require.Contains(t, result.UploadError, "502")
	require.True(t, result.DownloadSuccess)
	require.Equal(t, "failed", result.UploadStatus)
	require.Equal(t, "critical", result.Status)
	require.NotNil(t, result.ConcurrentUpload)
	require.Equal(t, 0, result.ConcurrentUpload.SuccessStreams)
	require.Equal(t, "poor", result.ConcurrentUpload.Status)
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
		UploadURL:             server.URL + "/__up",
		DownloadURL:           server.URL + "/__down",
		UploadBytes:           64 * 1024,
		DownloadBytes:         2 * 1024 * 1024,
		PhaseTimeout:          250 * time.Millisecond,
		Concurrency:           2,
		ConcurrentUploadBytes: 64 * 1024,
		ConcurrentTimeout:     2 * time.Second,
		TotalTimeout:          10 * time.Second,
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
		UploadURL:             server.URL + "/__up",
		DownloadURL:           server.URL + "/__down",
		UploadBytes:           64 * 1024,
		DownloadBytes:         64 * 1024,
		PhaseTimeout:          3 * time.Second,
		Concurrency:           2,
		ConcurrentUploadBytes: 64 * 1024,
		ConcurrentTimeout:     3 * time.Second,
		TotalTimeout:          10 * time.Second,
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

	result, err := svc.TestProxyBandwidth(context.Background(), 5, nil)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Equal(t, "failed", result.Status)
	require.Contains(t, result.UploadError, "host is not allowed")
}

func TestTestProxyBandwidth_RejectsInvalidInput(t *testing.T) {
	svc := &adminServiceImpl{
		proxyRepo: &stubBandwidthProxyRepo{
			proxy: &Proxy{ID: 5, Protocol: "http", Host: "proxy.example.com", Port: 8080},
		},
	}
	badConcurrency := 20
	_, err := svc.TestProxyBandwidth(context.Background(), 5, &ProxyBandwidthTestInput{
		Concurrency: &badConcurrency,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "concurrency must be between")
}

func TestSaveProxyBandwidthSnapshot_PreservesExistingAndConcurrentFields(t *testing.T) {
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
		Summary:             "单流上行 200.0 KB/s（严重限速） / 下行 25.0 MB/s | 并发上行(6x) 950.0 KB/s（并发瓶颈） (P95 12400ms, 5/6)",
		UploadSuccess:       true,
		UploadBytesPerSec:   200 * 1024,
		UploadDurationMs:    5120,
		UploadStatus:        "critical",
		DownloadSuccess:     true,
		DownloadBytesPerSec: 25 * 1024 * 1024,
		DownloadDurationMs:  80,
		DownloadStatus:      "healthy",
		ConcurrentUpload: &ProxyBandwidthConcurrentUploadResult{
			Concurrency:          6,
			StreamBytes:          2 * 1024 * 1024,
			SuccessStreams:       5,
			FailedStreams:        1,
			SuccessRate:          0.8333,
			AggregateBytesPerSec: 950 * 1024,
			P95DurationMs:        12400,
			Status:               "poor",
		},
		CheckedAt: bwCheckedAt,
	})

	// Subsequent latency update must preserve the bandwidth snapshot including concurrent fields.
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
	require.Equal(t, "poor", proxies[0].BandwidthConcurrentUploadStatus)
	require.NotNil(t, proxies[0].BandwidthConcurrentUploadBps)
	require.Equal(t, int64(950*1024), *proxies[0].BandwidthConcurrentUploadBps)
	require.NotNil(t, proxies[0].BandwidthConcurrentUploadP95Ms)
	require.Equal(t, int64(12400), *proxies[0].BandwidthConcurrentUploadP95Ms)
	require.NotNil(t, proxies[0].BandwidthConcurrentUploadSuccess)
	require.Equal(t, 5, *proxies[0].BandwidthConcurrentUploadSuccess)
	require.NotNil(t, proxies[0].BandwidthConcurrentUploadTotal)
	require.Equal(t, 6, *proxies[0].BandwidthConcurrentUploadTotal)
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
