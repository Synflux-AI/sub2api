package payloadspool

import (
	"sync"
	"testing"
)

func TestBudgetTryReserveRespectsDynamicLimit(t *testing.T) {
	var b Budget
	if !b.TryReserve(60, 100) {
		t.Fatal("reserve 60 under 100 should succeed")
	}
	if b.TryReserve(50, 100) {
		t.Fatal("reserve 50 beyond 100 should fail")
	}
	if !b.TryReserve(50, 200) {
		t.Fatal("reserve 50 under raised limit 200 should succeed")
	}
	if got := b.Used(); got != 110 {
		t.Fatalf("Used=%d want 110", got)
	}
	b.Release(60)
	if got := b.Used(); got != 50 {
		t.Fatalf("Used=%d want 50", got)
	}
}

func TestBudgetConcurrentNeverExceeds(t *testing.T) {
	var b Budget
	const limit = 500
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if b.TryReserve(7, limit) {
					if u := b.Used(); u > limit {
						t.Errorf("Used=%d exceeds %d", u, limit)
					}
					b.Release(7)
				}
			}
		}()
	}
	wg.Wait()
	if got := b.Used(); got != 0 {
		t.Fatalf("Used=%d want 0", got)
	}
}
