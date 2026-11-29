//go:build unit

package httputil

import (
	"context"
	"sync"
	"testing"
)

func TestFirstBodyRecorderNoRecorderIsNoop(t *testing.T) {
	ctx := context.Background()
	RecordFirstBody(ctx, []byte("a"))
	if _, ok := FirstRecordedBody(ctx); ok {
		t.Fatalf("expected no recorded body without recorder")
	}
	var nilCtx context.Context
	RecordFirstBody(nilCtx, []byte("a"))
	if _, ok := FirstRecordedBody(nilCtx); ok {
		t.Fatalf("expected no recorded body for nil ctx")
	}
}

func TestFirstBodyRecorderFirstCallWinsWithoutCopy(t *testing.T) {
	ctx := WithFirstBodyRecorder(context.Background())
	if _, ok := FirstRecordedBody(ctx); ok {
		t.Fatalf("expected nothing recorded yet")
	}
	first := []byte("first")
	RecordFirstBody(ctx, first)
	RecordFirstBody(ctx, []byte("second"))

	child := context.WithValue(ctx, struct{}{}, 1)
	got, ok := FirstRecordedBody(child)
	if !ok || string(got) != "first" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
	if &got[0] != &first[0] {
		t.Fatalf("expected recorded slice to alias the original")
	}
}

func TestFirstBodyRecorderEmptyBodyCountsAsRecorded(t *testing.T) {
	ctx := WithFirstBodyRecorder(context.Background())
	RecordFirstBody(ctx, nil)
	RecordFirstBody(ctx, []byte("later"))
	got, ok := FirstRecordedBody(ctx)
	if !ok || len(got) != 0 {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestFirstBodyRecorderConcurrent(t *testing.T) {
	ctx := WithFirstBodyRecorder(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			RecordFirstBody(ctx, []byte{byte('a' + i)})
			_, _ = FirstRecordedBody(ctx)
		}(i)
	}
	wg.Wait()
	got, ok := FirstRecordedBody(ctx)
	if !ok || len(got) != 1 {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}
