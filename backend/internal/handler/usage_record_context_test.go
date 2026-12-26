package handler

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// UsageRecordWorkerPool.execute builds task contexts from context.Background(),
// so any correlation ID not copied here is gone by the time the usage row (and
// its business-event projection) is written.
func TestUsageRecordContextCarriesAllCorrelationIDs(t *testing.T) {
	parent := context.WithValue(context.Background(), ctxkey.TraceID, "trace-abc")
	parent = context.WithValue(parent, ctxkey.RequestID, "req-def")
	parent = context.WithValue(parent, ctxkey.ClientRequestID, "client-ghi")
	parent = context.WithValue(parent, ctxkey.IngressHost, "Edge.Example.COM")
	parent = context.WithValue(parent, ctxkey.IngressNode, "Edge-Node-1")
	parent = context.WithValue(parent, ctxkey.SessionIDFallback, "  sess-fallback-1  ")
	parent = context.WithValue(parent, ctxkey.AgentID, "  agent-1  ")
	parent = service.WithClientContentMetaSlot(parent)
	parentMeta := service.ContentMeta{Kind: service.ContentKindAsk, Initiator: service.ContentInitiatorMain}
	slot, ok := parent.Value(ctxkey.ContentMeta).(*atomic.Pointer[service.ContentMeta])
	require.True(t, ok)
	slot.Store(&parentMeta)

	got := usageRecordContext(parent, context.Background())
	// Mutating the parent atomic slot after snapshot must not alter the snapshotted context.
	laterMeta := service.ContentMeta{Kind: service.ContentKindTool, Initiator: service.ContentInitiatorSubagent}
	slot.Store(&laterMeta)

	require.Equal(t, "trace-abc", got.Value(ctxkey.TraceID))
	require.Equal(t, "req-def", got.Value(ctxkey.RequestID))
	require.Equal(t, "client-ghi", got.Value(ctxkey.ClientRequestID))
	require.Equal(t, "edge.example.com", got.Value(ctxkey.IngressHost))
	require.Equal(t, "edge-node-1", got.Value(ctxkey.IngressNode))
	require.Equal(t, "sess-fallback-1", got.Value(ctxkey.SessionIDFallback))
	require.Equal(t, "agent-1", got.Value(ctxkey.AgentID))
	require.Equal(t, parentMeta, service.ClientContentMetaFromContext(got))
}

func TestUsageRecordContextTrimsAndSkipsBlankIDs(t *testing.T) {
	parent := context.WithValue(context.Background(), ctxkey.TraceID, "  trace-abc  ")
	parent = context.WithValue(parent, ctxkey.RequestID, "   ")

	got := usageRecordContext(parent, context.Background())

	require.Equal(t, "trace-abc", got.Value(ctxkey.TraceID))
	require.Nil(t, got.Value(ctxkey.RequestID))
}

// A background settlement has no inbound request; it must not inherit a
// neighbouring request's trace.
func TestUsageRecordContextWithNilParentStaysBare(t *testing.T) {
	got := usageRecordContext(nil, context.Background()) //nolint:staticcheck // 显式验证 nil parent 的防御分支

	require.Nil(t, got.Value(ctxkey.TraceID))
	require.Nil(t, got.Value(ctxkey.RequestID))
	require.Nil(t, got.Value(ctxkey.ClientRequestID))
	require.Nil(t, got.Value(ctxkey.IngressHost))
	require.Nil(t, got.Value(ctxkey.IngressNode))
	require.Nil(t, got.Value(ctxkey.SessionIDFallback))
	require.Nil(t, got.Value(ctxkey.AgentID))
	require.Nil(t, got.Value(ctxkey.ContentMeta))
}

func TestWrapUsageRecordTaskContextPropagatesToTask(t *testing.T) {
	parent := context.WithValue(context.Background(), ctxkey.TraceID, "trace-abc")

	var seen string
	task := service.UsageRecordTask(func(ctx context.Context) {
		seen, _ = ctx.Value(ctxkey.TraceID).(string)
	})

	wrapped, abandon := wrapUsageRecordTaskContext(parent, task)
	t.Cleanup(abandon)
	wrapped(context.Background())

	require.Equal(t, "trace-abc", seen)
}
