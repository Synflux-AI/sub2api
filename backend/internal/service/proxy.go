package service

import (
	"net"
	"net/url"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/proxymetrics"
)

const (
	FallbackModeNone   = "none"
	FallbackModeProxy  = "proxy"
	FallbackModeDirect = "direct"
)

type Proxy struct {
	ID             int64
	Name           string
	Protocol       string
	Host           string
	Port           int
	Username       string
	Password       string
	Status         string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	ExpiresAt      *time.Time
	FallbackMode   string
	BackupProxyID  *int64
	ExpiryWarnDays int
}

func (p *Proxy) IsActive() bool {
	return p.Status == StatusActive
}

// IsExpired 报告代理是否已过期（基于 expires_at，与 status 无关）。
func (p *Proxy) IsExpired(now time.Time) bool {
	return p.ExpiresAt != nil && !p.ExpiresAt.After(now)
}

func (p *Proxy) URL() string {
	u := &url.URL{
		Scheme: p.Protocol,
		Host:   net.JoinHostPort(p.Host, strconv.Itoa(p.Port)),
	}
	if p.Username != "" && p.Password != "" {
		u.User = url.UserPassword(p.Username, p.Password)
	}
	raw := u.String()
	if p.ID > 0 {
		// 注册 URL ↔ proxy_id 映射，供出站拨号按 proxy_id 归集带宽。
		proxymetrics.RegisterProxyURL(p.ID, raw)
	}
	return raw
}

type ProxyWithAccountCount struct {
	Proxy
	AccountCount                     int64
	LatencyMs                        *int64
	LatencyStatus                    string
	LatencyMessage                   string
	IPAddress                        string
	Country                          string
	CountryCode                      string
	Region                           string
	City                             string
	QualityStatus                    string
	QualityScore                     *int
	QualityGrade                     string
	QualitySummary                   string
	QualityChecked                   *int64
	BandwidthStatus                  string
	BandwidthUploadBps               *int64
	BandwidthDownloadBps             *int64
	BandwidthUploadMs                *int64
	BandwidthDownloadMs              *int64
	BandwidthUploadStatus            string
	BandwidthDownloadStatus          string
	BandwidthConcurrentUploadBps     *int64
	BandwidthConcurrentUploadP95Ms   *int64
	BandwidthConcurrentUploadStatus  string
	BandwidthConcurrentUploadSuccess *int
	BandwidthConcurrentUploadTotal   *int
	BandwidthSummary                 string
	BandwidthCheckedAt               *int64
	LatencyChecked                   *time.Time

	// 运行时指标（纯内存，重启清零），字段含义见 proxymetrics.ProxyMetricsSnapshot。
	ActiveConns       int64
	TxBytes           int64
	RxBytes           int64
	TxBps             int64
	RxBps             int64
	Peak1mTxBps       int64
	Peak1mRxBps       int64
	Peak5mTxBps       int64
	Peak5mRxBps       int64
	UploadP50Ms       *int64
	UploadP95Ms       *int64
	UploadSampleCount int64
}

type ProxyAccountSummary struct {
	ID       int64
	Name     string
	Platform string
	Type     string
	Notes    *string
}
