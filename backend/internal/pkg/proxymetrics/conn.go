package proxymetrics

import (
	"context"
	"net"
	"net/url"
	"sync"
)

// countingConn 统计经过代理连接的上下行字节数，并在关闭时释放活跃连接计数。
type countingConn struct {
	net.Conn
	collector *Collector
	proxyID   int64
	closeOnce sync.Once
	closeErr  error
}

// WrapConn 使用默认采集器包装连接。
func WrapConn(conn net.Conn, proxyID int64) net.Conn {
	return WrapConnWithCollector(conn, proxyID, DefaultCollector())
}

// WrapConnWithCollector 使用指定采集器包装连接。
// proxyID <= 0 或 collector 为 nil 时原样返回，避免无谓包装。
func WrapConnWithCollector(conn net.Conn, proxyID int64, collector *Collector) net.Conn {
	if conn == nil || proxyID <= 0 || collector == nil {
		return conn
	}
	if existing, ok := conn.(*countingConn); ok {
		return existing
	}
	collector.AcquireConn(proxyID)
	return &countingConn{Conn: conn, collector: collector, proxyID: proxyID}
}

func (c *countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.collector.RecordRX(c.proxyID, int64(n))
	}
	return n, err
}

func (c *countingConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.collector.RecordTX(c.proxyID, int64(n))
	}
	return n, err
}

func (c *countingConn) Close() error {
	c.closeOnce.Do(func() {
		c.collector.ReleaseConn(c.proxyID)
		c.closeErr = c.Conn.Close()
	})
	return c.closeErr
}

// WrapDialContextForProxyURL 包装拨号函数，把新建连接计入 proxyURL 对应的 proxy_id。
func WrapDialContextForProxyURL(base func(ctx context.Context, network, addr string) (net.Conn, error), proxyURL *url.URL) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if base == nil {
		return nil
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := base(ctx, network, addr)
		if err != nil || conn == nil {
			return conn, err
		}
		return WrapConn(conn, ResolveProxyIDFromURL(ctx, proxyURL)), nil
	}
}
