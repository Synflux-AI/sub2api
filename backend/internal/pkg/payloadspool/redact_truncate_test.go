package payloadspool

import (
	"bytes"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRedactThenTruncateFitsAfterRedaction(t *testing.T) {
	b64 := strings.Repeat("QUJD", 1<<16)
	text := strings.Repeat("hello world ", 500)
	b := []byte(`{"image":"data:image/png;base64,` + b64 + `","text":"` + text + `"}`)
	limit := 16 << 10
	out, truncated := RedactThenTruncate(b, limit, 3, 4)
	if !truncated {
		t.Fatal("expected truncated")
	}
	if !bytes.Equal(out, RedactBase64(b)) {
		t.Fatalf("省略后放得下时应等价于 RedactBase64：%.120q", out)
	}
	if !strings.Contains(string(out), text) {
		t.Fatal("文本必须完整保留")
	}
	if strings.Contains(string(out), "…<truncated ") {
		t.Fatal("省略后放得下不应截断")
	}
}

func TestRedactThenTruncateStillOverLimit(t *testing.T) {
	b64 := strings.Repeat("QUJD", 1<<16)
	text := strings.Repeat("hello world ", 5000)
	b := []byte(`{"image":"` + b64 + `","text":"` + text + `","end":"tail-end"}`)
	const limit = 8 << 10
	out, truncated := RedactThenTruncate(b, limit, 3, 4)
	if !truncated || EscapedLen(out) > limit {
		t.Fatalf("truncated=%v escaped=%d", truncated, EscapedLen(out))
	}
	s := string(out)
	if !strings.HasPrefix(s, `{"image":"…<omitted base64 262144 bytes>…","text":"hello world`) {
		t.Fatalf("head: %.120q", s)
	}
	if !strings.HasSuffix(s, `","end":"tail-end"}`) {
		t.Fatalf("tail: %q", s[len(s)-60:])
	}
	if !strings.Contains(s, "…<truncated ") {
		t.Fatal("missing truncation marker")
	}
}

func TestRedactThenTruncatePlaceholderNotSplit(t *testing.T) {
	b64 := strings.Repeat("QUJD", 400)
	var sb strings.Builder
	_, _ = sb.WriteString(`[`)
	for i := 0; i < 200; i++ {
		_, _ = sb.WriteString(`"` + b64 + `",`)
	}
	_, _ = sb.WriteString(`"end"]`)
	b := []byte(sb.String())
	for limit := 200; limit < 1200; limit += 7 {
		out, _ := RedactThenTruncate(b, limit, 3, 4)
		if EscapedLen(out) > limit {
			t.Fatalf("limit %d escaped %d", limit, EscapedLen(out))
		}
		s := string(out)
		// 去掉完整占位符与截断标记后，不应残留占位符碎片。
		s = strings.ReplaceAll(s, `"…<omitted base64 1600 bytes>…"`, "")
		if i := strings.Index(s, "…<truncated "); i >= 0 {
			j := strings.Index(s[i:], ">…")
			s = s[:i] + s[i+j+len(">…"):]
		}
		if strings.Contains(s, "omitted") || strings.Contains(s, "QUJD") {
			t.Fatalf("limit %d: placeholder split or base64 leaked: %q", limit, out)
		}
	}
}

func TestRedactThenTruncateNoBase64MatchesTruncateHeadTail(t *testing.T) {
	b := []byte(`{"t":"` + strings.Repeat("中文 hello ", 3000) + `"}`)
	got, gotTr := RedactThenTruncate(b, 4096, 3, 4)
	want, wantTr := TruncateHeadTail(b, 4096, 3, 4)
	if gotTr != wantTr || !bytes.Equal(got, want) {
		t.Fatalf("got %v %.80q want %v %.80q", gotTr, got, wantTr, want)
	}
}

func TestRedactThenTruncateTinyLimitMarkerOnly(t *testing.T) {
	b := []byte(`{"i":"` + strings.Repeat("QUJD", 1000) + `","t":"` + strings.Repeat("x", 100) + `"}`)
	out, truncated := RedactThenTruncate(b, 10, 3, 4)
	if !truncated || EscapedLen(out) > 10 {
		t.Fatalf("truncated=%v escaped=%d %q", truncated, EscapedLen(out), out)
	}
}

func TestRedactThenTruncateRandomBound(t *testing.T) {
	rng := rand.New(rand.NewSource(405))
	parts := []string{`"`, `\`, `\"`, "QUJD", strings.Repeat("QUJD", 300), "中", "\x01", " ", "data:image/png;base64,", `","`}
	for iter := 0; iter < 1000; iter++ {
		var sb strings.Builder
		for n := rng.Intn(20000); sb.Len() < n; {
			_, _ = sb.WriteString(parts[rng.Intn(len(parts))])
		}
		b := []byte(sb.String())
		limit := rng.Intn(6000)
		out, _ := RedactThenTruncate(b, limit, 3, 4)
		if EscapedLen(out) > limit {
			t.Fatalf("iter %d escaped %d > %d", iter, EscapedLen(out), limit)
		}
		if !utf8.Valid(out) {
			t.Fatalf("iter %d invalid utf8", iter)
		}
		// 省略后放得下时必须等价于 RedactBase64。
		if r := RedactBase64(b); EscapedLen(r) <= limit && !bytes.Equal(out, r) {
			t.Fatalf("iter %d: fits after redaction but output differs", iter)
		}
	}
}

func TestRedactThenTruncateAllocBoundedByLimit(t *testing.T) {
	// 原文 32MiB 纯文本 + 图片：输出分配只与上限有关，不能按原文大小分配。
	b := []byte(`{"i":"` + strings.Repeat("QUJD", 1<<20) + `","t":"` + strings.Repeat("y", 28<<20) + `"}`)
	const limit = 64 << 10
	out, _ := RedactThenTruncate(b, limit, 3, 4)
	if cap(out) > 2*limit {
		t.Fatalf("cap %d exceeds bound", cap(out))
	}
}
