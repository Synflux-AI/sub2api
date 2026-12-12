//go:build unit

package service

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/payloadspool"
	"github.com/stretchr/testify/require"
)

func TestPayloadCaptureSettingsDefaults(t *testing.T) {
	d := DefaultPayloadCaptureSettings()
	require.False(t, d.Enabled)
	require.Equal(t, 100, d.SamplePercent)
	require.Equal(t, int64(10<<20), d.MaxRequestBodyBytes)
	require.Equal(t, int64(512<<10), d.MaxResponseBodyBytes)
	require.Equal(t, int64(128<<20), d.MemoryMaxBytes)
	require.Equal(t, int64(5<<30), d.SpoolMaxTotalBytes)
	require.Equal(t, 24, d.SpoolMaxAgeHours)
	require.Equal(t, int64(256<<20), d.SpoolRotateBytes)
	require.Equal(t, 7, d.RetentionDays)
	require.True(t, d.HeadersEnabled, "头采集默认随留存一起开启")
	require.Empty(t, d.RedactHeaders)
	require.NoError(t, d.Validate())
}

func TestPayloadCaptureSettingsValidateRedactHeaders(t *testing.T) {
	p := DefaultPayloadCaptureSettings()
	p.RedactHeaders = "X-Vendor-Sig, x-other_auth\nx-third"
	require.NoError(t, p.Validate())
	require.Equal(t, "x-vendor-sig,x-other_auth,x-third", p.NormalizedRedactHeaders())

	p.RedactHeaders = "x-ok, bad:name"
	err := p.Validate()
	require.Error(t, err)
	require.Equal(t, "INVALID_PAYLOAD_CAPTURE_SETTINGS", infraerrors.Reason(err))

	p.RedactHeaders = strings.Repeat("a", MaxPayloadCaptureRedactHeadersLen+1)
	require.Error(t, p.Validate())
}

func TestPayloadCaptureSettingsHeadersRoundTrip(t *testing.T) {
	repo := newSharedSettingRepo()
	svc := NewSettingService(repo, &config.Config{})
	p := DefaultPayloadCaptureSettings()
	p.HeadersEnabled = false
	p.RedactHeaders = " X-Vendor-Sig ,x-vendor-sig, X-B "
	require.NoError(t, svc.SetPayloadCaptureSettings(context.Background(), p))

	values, err := repo.GetMultiple(context.Background(), []string{SettingKeyPayloadCaptureHeadersEnabled, SettingKeyPayloadCaptureRedactHeaders})
	require.NoError(t, err)
	require.Equal(t, "false", values[SettingKeyPayloadCaptureHeadersEnabled])
	require.Equal(t, "x-vendor-sig,x-b", values[SettingKeyPayloadCaptureRedactHeaders])

	got, err := svc.GetPayloadCaptureSettings(context.Background())
	require.NoError(t, err)
	require.False(t, got.HeadersEnabled)
	require.Equal(t, "x-vendor-sig,x-b", got.RedactHeaders)
	require.False(t, svc.GetPayloadCaptureSettingsCached(context.Background()).HeadersEnabled)
}

func TestPayloadCaptureSettingsReadDropsInvalidRedactNames(t *testing.T) {
	repo := newSharedSettingRepo()
	require.NoError(t, repo.SetMultiple(context.Background(), map[string]string{
		SettingKeyPayloadCaptureHeadersEnabled: "not-bool",
		SettingKeyPayloadCaptureRedactHeaders:  "x-good,bad:name,x-also-good",
	}))
	svc := NewSettingService(repo, &config.Config{})
	got, err := svc.GetPayloadCaptureSettings(context.Background())
	require.NoError(t, err)
	require.True(t, got.HeadersEnabled, "非法布尔值取默认")
	require.Equal(t, "x-good,x-also-good", got.RedactHeaders)
	require.NoError(t, got.Validate())
}

func TestPayloadCaptureSettingsValidate(t *testing.T) {
	b := PayloadCaptureSettingBounds()
	require.Equal(t, int64(payloadspool.MaxRequestBodyBytesCap), b.MaxRequestBodyBytes.Max)
	require.Equal(t, int64(payloadspool.MaxResponseBodyBytesCap), b.MaxResponseBodyBytes.Max)

	cases := []struct {
		key   string
		lo    int64
		hi    int64
		apply func(p *PayloadCaptureSettings, v int64)
	}{
		{SettingKeyPayloadCaptureSamplePercent, 1, 100, func(p *PayloadCaptureSettings, v int64) { p.SamplePercent = int(v) }},
		{SettingKeyPayloadCaptureMaxRequestBodyBytes, 1 << 10, 16 << 20, func(p *PayloadCaptureSettings, v int64) { p.MaxRequestBodyBytes = v }},
		{SettingKeyPayloadCaptureMaxResponseBodyBytes, 1 << 10, 8 << 20, func(p *PayloadCaptureSettings, v int64) { p.MaxResponseBodyBytes = v }},
		{SettingKeyPayloadCaptureMemoryMaxBytes, 16 << 20, 512 << 20, func(p *PayloadCaptureSettings, v int64) { p.MemoryMaxBytes = v }},
		{SettingKeyPayloadCaptureSpoolMaxTotalBytes, 256 << 20, 50 << 30, func(p *PayloadCaptureSettings, v int64) { p.SpoolMaxTotalBytes = v }},
		{SettingKeyPayloadCaptureSpoolMaxAgeHours, 1, 72, func(p *PayloadCaptureSettings, v int64) { p.SpoolMaxAgeHours = int(v) }},
		{SettingKeyPayloadCaptureSpoolRotateBytes, 16 << 20, 1 << 30, func(p *PayloadCaptureSettings, v int64) { p.SpoolRotateBytes = v }},
		{SettingKeyPayloadCaptureRetentionDays, 1, 90, func(p *PayloadCaptureSettings, v int64) { p.RetentionDays = int(v) }},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			for _, v := range []int64{tc.lo, tc.hi} {
				p := DefaultPayloadCaptureSettings()
				tc.apply(&p, v)
				require.NoError(t, p.Validate(), "boundary %d must pass", v)
			}
			for _, v := range []int64{tc.lo - 1, tc.hi + 1} {
				p := DefaultPayloadCaptureSettings()
				tc.apply(&p, v)
				err := p.Validate()
				require.Error(t, err, "value %d must fail", v)
				require.Equal(t, 400, infraerrors.Code(err))
				require.Equal(t, "INVALID_PAYLOAD_CAPTURE_SETTINGS", infraerrors.Reason(err))
				require.Contains(t, infraerrors.Message(err), tc.key+" must be between")
			}
		})
	}
}

func TestPayloadCaptureSettingsClampOnRead(t *testing.T) {
	repo := newSharedSettingRepo()
	require.NoError(t, repo.SetMultiple(context.Background(), map[string]string{
		SettingKeyPayloadCaptureEnabled:          "true",
		SettingKeyPayloadCaptureSamplePercent:    "500",
		SettingKeyPayloadCaptureRetentionDays:    "0",
		SettingKeyPayloadCaptureMemoryMaxBytes:   "abc",
		SettingKeyPayloadCaptureSpoolMaxAgeHours: "-3",
	}))
	svc := NewSettingService(repo, &config.Config{})

	got, err := svc.GetPayloadCaptureSettings(context.Background())
	require.NoError(t, err)
	require.True(t, got.Enabled)
	require.Equal(t, 100, got.SamplePercent)
	require.Equal(t, 1, got.RetentionDays)
	require.Equal(t, int64(128<<20), got.MemoryMaxBytes)
	require.Equal(t, 1, got.SpoolMaxAgeHours)
	require.Equal(t, DefaultPayloadCaptureSettings().SpoolMaxTotalBytes, got.SpoolMaxTotalBytes)
	require.NoError(t, got.Validate())
}

func TestPayloadCaptureSettingsCachedKeepsLastOnDBError(t *testing.T) {
	repo := newSharedSettingRepo()
	require.NoError(t, repo.Set(context.Background(), SettingKeyPayloadCaptureEnabled, "true"))
	svc := NewSettingService(repo, &config.Config{})

	require.True(t, svc.GetPayloadCaptureSettingsCached(context.Background()).Enabled)

	repo.mu.Lock()
	repo.failReads = true
	repo.mu.Unlock()
	// 让缓存过期，迫使下一次读走 DB。
	svc.storePayloadCaptureCache(svc.GetPayloadCaptureSettingsCached(context.Background()), -time.Second)

	require.True(t, svc.GetPayloadCaptureSettingsCached(context.Background()).Enabled,
		"a DB error must keep the last known settings")

	cached, ok := svc.payloadCaptureCache.Load().(*cachedPayloadCaptureSettings)
	require.True(t, ok)
	require.LessOrEqual(t, time.Until(time.Unix(0, cached.expiresAt)), payloadCaptureErrorTTL)
}

func TestPayloadCaptureSettingsCachedDefaultsWhenNoPriorValue(t *testing.T) {
	repo := newSharedSettingRepo()
	repo.failReads = true
	svc := NewSettingService(repo, &config.Config{})
	require.Equal(t, DefaultPayloadCaptureSettings(), svc.GetPayloadCaptureSettingsCached(context.Background()))

	var nilSvc *SettingService
	require.Equal(t, DefaultPayloadCaptureSettings(), nilSvc.GetPayloadCaptureSettingsCached(context.Background()))
}

func TestPayloadCaptureSetRefreshesLocalCacheImmediately(t *testing.T) {
	repo := newSharedSettingRepo()
	svc := NewSettingService(repo, &config.Config{})
	require.False(t, svc.GetPayloadCaptureSettingsCached(context.Background()).Enabled)

	p := DefaultPayloadCaptureSettings()
	p.Enabled = true
	p.SamplePercent = 25
	p.MaxRequestBodyBytes = 2 << 20
	require.NoError(t, svc.SetPayloadCaptureSettings(context.Background(), p))

	require.Equal(t, p, svc.GetPayloadCaptureSettingsCached(context.Background()))
	repo.mu.Lock()
	require.Equal(t, "true", repo.values[SettingKeyPayloadCaptureEnabled])
	require.Equal(t, "25", repo.values[SettingKeyPayloadCaptureSamplePercent])
	require.Equal(t, "2097152", repo.values[SettingKeyPayloadCaptureMaxRequestBodyBytes])
	repo.mu.Unlock()

	got, err := svc.GetPayloadCaptureSettings(context.Background())
	require.NoError(t, err)
	require.Equal(t, p, got, "values must round-trip through the store")
}

func TestPayloadCaptureSetRejectsInvalidWithoutWriting(t *testing.T) {
	repo := newSharedSettingRepo()
	svc := NewSettingService(repo, &config.Config{})
	p := DefaultPayloadCaptureSettings()
	p.RetentionDays = 91
	err := svc.SetPayloadCaptureSettings(context.Background(), p)
	require.Error(t, err)
	require.Equal(t, 400, infraerrors.Code(err))
	repo.mu.Lock()
	require.Empty(t, repo.values)
	repo.mu.Unlock()
}

func TestPayloadCaptureServiceNilSafe(t *testing.T) {
	var s *PayloadCaptureService
	snap := s.Snapshot(context.Background())
	require.False(t, snap.Enabled)
	require.Equal(t, DefaultPayloadCaptureSettings(), snap)
	require.Nil(t, s.Writer())
	stats := s.Stats()
	require.Len(t, stats.Dropped, 5)
	s.Stop()
}

func TestPayloadCaptureServiceWithDir(t *testing.T) {
	repo := newSharedSettingRepo()
	settings := NewSettingService(repo, &config.Config{})
	p := DefaultPayloadCaptureSettings()
	p.Enabled = true
	p.SpoolMaxAgeHours = 6
	require.NoError(t, settings.SetPayloadCaptureSettings(context.Background(), p))

	svc := NewPayloadCaptureServiceWithDir(settings, t.TempDir())
	require.NotNil(t, svc.Writer())
	require.True(t, svc.Snapshot(context.Background()).Enabled)

	require.True(t, svc.Writer().Budget().TryReserve(1234, p.MemoryMaxBytes))
	require.Equal(t, int64(1234), svc.Stats().MemoryUsedBytes)
	svc.Writer().Budget().Release(1234)

	svc.Stop()
	svc.Stop() // idempotent
}

func TestPayloadCaptureLimitsMapping(t *testing.T) {
	p := DefaultPayloadCaptureSettings()
	p.Enabled = true
	p.SpoolMaxAgeHours = 6
	lim := payloadCaptureLimits(p)
	require.Equal(t, payloadspool.Limits{
		Enabled:            true,
		MemoryMaxBytes:     p.MemoryMaxBytes,
		SpoolMaxTotalBytes: p.SpoolMaxTotalBytes,
		RotateBytes:        p.SpoolRotateBytes,
		SpoolMaxAge:        6 * time.Hour,
	}, lim)
}

// blockingPayloadCaptureRepo 在 gate 打开前阻塞 GetMultiple，模拟慢 DB。
type blockingPayloadCaptureRepo struct {
	*sharedSettingRepo
	block   atomic.Bool
	gate    chan struct{}
	entered chan struct{}
}

func (r *blockingPayloadCaptureRepo) GetMultiple(ctx context.Context, keys []string) (map[string]string, error) {
	if r.block.Load() {
		r.entered <- struct{}{}
		<-r.gate
	}
	return r.sharedSettingRepo.GetMultiple(ctx, keys)
}

func TestPayloadCaptureSettingsCachedServesStaleWithoutWaiting(t *testing.T) {
	repo := &blockingPayloadCaptureRepo{
		sharedSettingRepo: newSharedSettingRepo(),
		gate:              make(chan struct{}),
		entered:           make(chan struct{}, 1),
	}
	require.NoError(t, repo.Set(context.Background(), SettingKeyPayloadCaptureEnabled, "true"))
	svc := NewSettingService(repo, &config.Config{})
	require.True(t, svc.GetPayloadCaptureSettingsCached(context.Background()).Enabled)

	// 过期 + 慢库 + 库里已改成关闭：热路径必须立即返回旧值。
	svc.storePayloadCaptureCache(svc.GetPayloadCaptureSettingsCached(context.Background()), -time.Second)
	require.NoError(t, repo.Set(context.Background(), SettingKeyPayloadCaptureEnabled, "false"))
	repo.block.Store(true)

	done := make(chan PayloadCaptureSettings, 1)
	go func() { done <- svc.GetPayloadCaptureSettingsCached(context.Background()) }()
	select {
	case got := <-done:
		require.True(t, got.Enabled, "expired cache must serve the stale value")
	case <-time.After(2 * time.Second):
		t.Fatal("GetPayloadCaptureSettingsCached blocked on a slow repo")
	}

	<-repo.entered // 后台刷新已开始
	// 刷新进行中再读一次仍不阻塞，且不重复发起刷新。
	require.True(t, svc.GetPayloadCaptureSettingsCached(context.Background()).Enabled)
	repo.block.Store(false)
	close(repo.gate)
	require.Eventually(t, func() bool {
		return !svc.GetPayloadCaptureSettingsCached(context.Background()).Enabled
	}, 2*time.Second, 10*time.Millisecond, "background refresh must publish the new value")
}

// staleReadPayloadCaptureRepo 先读出快照再阻塞，模拟「保存之前读库、保存之后才返回」的慢刷新。
type staleReadPayloadCaptureRepo struct {
	*sharedSettingRepo
	block   atomic.Bool
	gate    chan struct{}
	entered chan struct{}
}

func (r *staleReadPayloadCaptureRepo) GetMultiple(ctx context.Context, keys []string) (map[string]string, error) {
	values, err := r.sharedSettingRepo.GetMultiple(ctx, keys)
	if r.block.Load() {
		r.entered <- struct{}{}
		<-r.gate
	}
	return values, err
}

func TestPayloadCaptureBackgroundRefreshDoesNotOverwriteConcurrentSave(t *testing.T) {
	repo := &staleReadPayloadCaptureRepo{
		sharedSettingRepo: newSharedSettingRepo(),
		gate:              make(chan struct{}),
		entered:           make(chan struct{}, 1),
	}
	require.NoError(t, repo.Set(context.Background(), SettingKeyPayloadCaptureEnabled, "false"))
	svc := NewSettingService(repo, &config.Config{})
	require.False(t, svc.GetPayloadCaptureSettingsCached(context.Background()).Enabled)

	// 缓存过期，后台刷新读到旧值 enabled=false 后阻塞。
	svc.storePayloadCaptureCache(DefaultPayloadCaptureSettings(), -time.Second)
	repo.block.Store(true)
	svc.GetPayloadCaptureSettingsCached(context.Background())
	<-repo.entered

	// 刷新在途时保存 enabled=true。
	saved := DefaultPayloadCaptureSettings()
	saved.Enabled = true
	require.NoError(t, svc.SetPayloadCaptureSettings(context.Background(), saved))

	repo.block.Store(false)
	close(repo.gate)
	// 加入在途的后台刷新并等它结束（已结束时只执行空函数），不依赖 sleep。
	_, _, _ = svc.payloadCaptureSF.Do(payloadCaptureRefreshKey, func() (any, error) { return nil, nil })
	require.True(t, svc.GetPayloadCaptureSettingsCached(context.Background()).Enabled,
		"stale background refresh must not overwrite the just-saved settings")
}

func TestPayloadCaptureServicePrimesSettingsCache(t *testing.T) {
	repo := newSharedSettingRepo()
	require.NoError(t, repo.Set(context.Background(), SettingKeyPayloadCaptureEnabled, "true"))
	settings := NewSettingService(repo, &config.Config{})
	require.Nil(t, settings.payloadCaptureCache.Load())
	svc := NewPayloadCaptureServiceWithDir(settings, t.TempDir())
	t.Cleanup(svc.Stop)
	cached, ok := settings.payloadCaptureCache.Load().(*cachedPayloadCaptureSettings)
	require.True(t, ok, "constructor must prime the settings cache")
	require.True(t, cached.settings.Enabled)
}

func TestPayloadCaptureSettingsPreserveInlineBase64RoundTrip(t *testing.T) {
	require.False(t, DefaultPayloadCaptureSettings().PreserveInlineBase64, "默认关闭，行为与 #405 之前一致")
	repo := newSharedSettingRepo()
	svc := NewSettingService(repo, &config.Config{})
	p := DefaultPayloadCaptureSettings()
	p.PreserveInlineBase64 = true
	require.NoError(t, svc.SetPayloadCaptureSettings(context.Background(), p))

	values, err := repo.GetMultiple(context.Background(), []string{SettingKeyPayloadCapturePreserveInlineBase64})
	require.NoError(t, err)
	require.Equal(t, "true", values[SettingKeyPayloadCapturePreserveInlineBase64])

	got, err := svc.GetPayloadCaptureSettings(context.Background())
	require.NoError(t, err)
	require.True(t, got.PreserveInlineBase64)
	require.True(t, svc.GetPayloadCaptureSettingsCached(context.Background()).PreserveInlineBase64)
}
