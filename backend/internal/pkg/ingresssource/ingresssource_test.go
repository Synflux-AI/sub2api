package ingresssource

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestNormalize(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "empty",
			raw:  "",
			want: "",
		},
		{
			name: "whitespace only",
			raw:  "   \t\r\n\f\v  ",
			want: "",
		},
		{
			name: "control chars only",
			raw:  "\x00\x07\x1b\x1f\x7f",
			want: "",
		},
		{
			name: "trim and lowercase host",
			raw:  "  API.Edge.Example.COM  ",
			want: "api.edge.example.com",
		},
		{
			name: "trim and lowercase node",
			raw:  "\tEdge-Node-01\n",
			want: "edge-node-01",
		},
		{
			name: "strip embedded control chars and whitespace",
			raw:  "Edge\x00-Node\r\n\t 01\x1f\x7f",
			want: "edge-node01",
		},
		{
			name: "strip unicode whitespace and c1 controls",
			raw:  "\u00a0edge\u0085-node\u2003-02\u009f",
			want: "edge-node-02",
		},
		{
			name: "drop invalid utf8 bytes",
			raw:  "\xff\xfeEdge.Example.Com\xfe",
			want: "edge.example.com",
		},
		{
			name: "exact 128 ascii bytes kept",
			raw:  strings.Repeat("A", MaxBytes),
			want: strings.Repeat("a", MaxBytes),
		},
		{
			name: "truncate over 128 ascii bytes",
			raw:  strings.Repeat("B", MaxBytes+50),
			want: strings.Repeat("b", MaxBytes),
		},
		{
			name: "truncate after stripping whitespace and controls",
			raw:  "  \r\n" + strings.Repeat("C", MaxBytes) + "ddd",
			want: strings.Repeat("c", MaxBytes),
		},
		{
			name: "truncate cleanly on utf8 rune boundary",
			raw:  strings.Repeat("a", MaxBytes-1) + "中",
			want: strings.Repeat("a", MaxBytes-1),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Normalize(tc.raw)
			require.Equal(t, tc.want, got)
			require.LessOrEqual(t, len(got), MaxBytes)
			require.True(t, utf8.ValidString(got))
		})
	}
}

func TestContextRoundTrip(t *testing.T) {
	t.Parallel()

	ctx := WithContext(context.Background(), "  Edge.Example.COM ", " Edge-Node-1\r\n")
	require.Equal(t, "edge.example.com", HostFromContext(ctx))
	require.Equal(t, "edge-node-1", NodeFromContext(ctx))

	emptyCtx := WithContext(context.Background(), "   ", "\x00\n")
	require.Nil(t, emptyCtx.Value(ctxkey.IngressHost))
	require.Nil(t, emptyCtx.Value(ctxkey.IngressNode))
	require.Empty(t, HostFromContext(emptyCtx))
	require.Empty(t, NodeFromContext(emptyCtx))

	require.Empty(t, HostFromContext(nil)) //nolint:staticcheck // 显式验证 nil ctx 防御分支
	require.Empty(t, NodeFromContext(nil)) //nolint:staticcheck // 显式验证 nil ctx 防御分支
}
