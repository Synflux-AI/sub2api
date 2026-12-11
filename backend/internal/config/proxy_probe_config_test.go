//go:build unit

package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeProxyProbeURLs(t *testing.T) {
	t.Parallel()

	got, err := normalizeProxyProbeURLs([]ProbeURLConfig{
		{URL: " https://chatgpt.com/cdn-cgi/trace ", Parser: " CHATGPT-TRACE "},
		{URL: "https://api64.ipify.org?format=json", Parser: "ipify"},
	})
	require.NoError(t, err)
	require.Equal(t, []ProbeURLConfig{
		{URL: "https://chatgpt.com/cdn-cgi/trace", Parser: "chatgpt-trace"},
		{URL: "https://api64.ipify.org?format=json", Parser: "ipify"},
	}, got)
}

func TestNormalizeProxyProbeURLsRejectsInvalidEntries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		target  ProbeURLConfig
		wantErr string
	}{
		{name: "missing URL", target: ProbeURLConfig{Parser: "ipify"}, wantErr: "url is required"},
		{name: "missing parser", target: ProbeURLConfig{URL: "https://example.com"}, wantErr: "parser is required"},
		{name: "unknown parser", target: ProbeURLConfig{URL: "https://example.com", Parser: "ip_api"}, wantErr: "unsupported parser"},
		{name: "relative URL", target: ProbeURLConfig{URL: "/cdn-cgi/trace", Parser: "chatgpt-trace"}, wantErr: "invalid url"},
		{name: "unsupported scheme", target: ProbeURLConfig{URL: "ftp://example.com/file", Parser: "ipify"}, wantErr: "scheme must be http or https"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := normalizeProxyProbeURLs([]ProbeURLConfig{tt.target})
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestNormalizeProxyBandwidthProbeConfig(t *testing.T) {
	t.Parallel()

	got, err := normalizeProxyBandwidthProbeConfig(ProxyBandwidthProbeConfig{})
	require.NoError(t, err)
	require.Equal(t, ProxyBandwidthProbeConfig{}, got)

	got, err = normalizeProxyBandwidthProbeConfig(ProxyBandwidthProbeConfig{
		UploadURL:     " https://speed.cloudflare.com/__up ",
		DownloadURL:   " https://speed.cloudflare.com/__down?bytes={bytes} ",
		UploadBytes:   512 * 1024,
		DownloadBytes: 2 * 1024 * 1024,
		TimeoutSec:    15,
	})
	require.NoError(t, err)
	require.Equal(t, "https://speed.cloudflare.com/__up", got.UploadURL)
	require.Equal(t, "https://speed.cloudflare.com/__down?bytes={bytes}", got.DownloadURL)
	require.Equal(t, int64(512*1024), got.UploadBytes)
	require.Equal(t, int64(2*1024*1024), got.DownloadBytes)
	require.Equal(t, 15, got.TimeoutSec)
}

func TestNormalizeProxyBandwidthProbeConfigRejectsInvalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     ProxyBandwidthProbeConfig
		wantErr string
	}{
		{name: "invalid upload url", cfg: ProxyBandwidthProbeConfig{UploadURL: "/__up"}, wantErr: "invalid upload_url"},
		{name: "bad upload scheme", cfg: ProxyBandwidthProbeConfig{UploadURL: "ftp://speed.example.com/__up"}, wantErr: "upload_url scheme"},
		{name: "invalid download url", cfg: ProxyBandwidthProbeConfig{DownloadURL: "/__down"}, wantErr: "invalid download_url"},
		{name: "bad download scheme", cfg: ProxyBandwidthProbeConfig{DownloadURL: "socks5://speed.example.com/__down"}, wantErr: "download_url scheme"},
		{name: "upload bytes too small", cfg: ProxyBandwidthProbeConfig{UploadBytes: 1024}, wantErr: "upload_bytes must be between"},
		{name: "upload bytes too large", cfg: ProxyBandwidthProbeConfig{UploadBytes: 20 * 1024 * 1024}, wantErr: "upload_bytes must be between"},
		{name: "download bytes too small", cfg: ProxyBandwidthProbeConfig{DownloadBytes: 1024}, wantErr: "download_bytes must be between"},
		{name: "download bytes too large", cfg: ProxyBandwidthProbeConfig{DownloadBytes: 50 * 1024 * 1024}, wantErr: "download_bytes must be between"},
		{name: "timeout too small", cfg: ProxyBandwidthProbeConfig{TimeoutSec: 1}, wantErr: "timeout_sec must be between"},
		{name: "timeout too large", cfg: ProxyBandwidthProbeConfig{TimeoutSec: 120}, wantErr: "timeout_sec must be between"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := normalizeProxyBandwidthProbeConfig(tt.cfg)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}
