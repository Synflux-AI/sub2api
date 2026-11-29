package payloadspool

import "sync/atomic"

// Budget 是进程内共享的内存预算：在途响应缓冲与写入队列共用。
// 上限随每次调用传入，管理员在线调整后下一次预留即生效。
type Budget struct {
	used atomic.Int64
}

// TryReserve 在 used+n <= limit 时预留 n 字节并返回 true。
func (b *Budget) TryReserve(n, limit int64) bool {
	if n < 0 {
		return false
	}
	for {
		cur := b.used.Load()
		if cur+n > limit {
			return false
		}
		if b.used.CompareAndSwap(cur, cur+n) {
			return true
		}
	}
}

// Release 归还 n 字节。
func (b *Budget) Release(n int64) {
	b.used.Add(-n)
}

// Used 返回当前已预留字节数。
func (b *Budget) Used() int64 {
	return b.used.Load()
}
