package payloadspool

import (
	"bytes"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEscapedLen(t *testing.T) {
	if got := EscapedLen([]byte("a\"\n\x01é")); got != 1+2+2+6+2 {
		t.Fatalf("got %d", got)
	}
	if got := EscapedLen([]byte("\u2028\u2029")); got != 12 {
		t.Fatalf("u2028 got %d", got)
	}
}

func TestTruncateHeadTailUnderLimitReturnsSame(t *testing.T) {
	in := []byte("hello")
	out, tr := TruncateHeadTail(in, 100, 3, 4)
	if tr || &out[0] != &in[0] {
		t.Fatal("expected same slice")
	}
}

func TestTruncateHeadTailRatio34(t *testing.T) {
	in := make([]byte, 10*1024)
	for i := range in {
		in[i] = byte('a' + i%26)
	}
	out, tr := TruncateHeadTail(in, 4096, 3, 4)
	if !tr {
		t.Fatal("expected truncated")
	}
	if !bytes.HasPrefix(out, in[:100]) || !bytes.HasSuffix(out, in[len(in)-100:]) {
		t.Fatal("head/tail mismatch")
	}
	if !strings.Contains(string(out), "…<truncated ") {
		t.Fatal("marker missing")
	}
	if EscapedLen(out) > 4096 {
		t.Fatal("over bound")
	}
}

func TestTruncateEscapedBoundAdversarial(t *testing.T) {
	alpha := []string{"\"", "\n", "\x01", "中", "😀", "a"}
	for seed := int64(0); seed < 200; seed++ {
		r := rand.New(rand.NewSource(seed))
		n := 1 + r.Intn(64*1024)
		var sb strings.Builder
		for sb.Len() < n {
			_, _ = sb.WriteString(alpha[r.Intn(len(alpha))])
		}
		in := []byte(sb.String())
		for _, max := range []int{1024, 4097, 65536} {
			for _, ratio := range [][2]int{{3, 4}, {1, 2}} {
				out, _ := TruncateHeadTail(in, max, ratio[0], ratio[1])
				if EscapedLen(out) > max {
					t.Fatalf("seed %d max %d: %d", seed, max, EscapedLen(out))
				}
				if !utf8.Valid(out) {
					t.Fatalf("seed %d invalid utf8", seed)
				}
			}
		}
	}
}

func TestTruncateTinyMax(t *testing.T) {
	in := []byte(strings.Repeat("中", 100))
	for max := 0; max < 40; max++ {
		out, _ := TruncateHeadTail(in, max, 3, 4)
		if EscapedLen(out) > max || !utf8.Valid(out) {
			t.Fatalf("max %d bad", max)
		}
	}
}

func TestIsBinary(t *testing.T) {
	if !IsBinary("multipart/form-data; boundary=x", []byte("a")) {
		t.Fatal("multipart")
	}
	if IsBinary("application/json", []byte(`{"a":1}`)) {
		t.Fatal("json")
	}
	if !IsBinary("application/json", []byte("\xff")) {
		t.Fatal("invalid utf8")
	}
	if !IsBinary("image/png", []byte("a")) || !IsBinary("application/octet-stream", nil) {
		t.Fatal("types")
	}
}

func TestOmitBinary(t *testing.T) {
	if got := OmitBinary(12, "image/png; x=y"); got != "…<omitted binary 12 bytes: image/png>…" {
		t.Fatal(got)
	}
}

func TestRedactBase64(t *testing.T) {
	a := strings.Repeat("A", 2048)
	got := string(RedactBase64([]byte(`{"b64_json":"` + a + `","x":"short"}`)))
	if !strings.Contains(got, "…<omitted base64 2048 bytes>…") || !strings.Contains(got, `"x":"short"`) || strings.Contains(got, "AAAA") {
		t.Fatal(got)
	}
	d := "data:image/png;base64," + a
	got = string(RedactBase64([]byte(`{"u":"` + d + `"}`)))
	if !strings.Contains(got, "…<omitted base64 ") || strings.Contains(got, "AAAA") {
		t.Fatal(got)
	}
	in := []byte(`{"b":"` + strings.Repeat("A", 1000) + `"}`)
	out := RedactBase64(in)
	if &out[0] != &in[0] || len(out) != len(in) {
		t.Fatal("1000 should not be replaced")
	}
	got = string(RedactBase64([]byte(`{"b":"` + a)))
	if !strings.Contains(got, "…<omitted base64 2048 bytes>…") {
		t.Fatal(got)
	}
	in = []byte(`{"a":"hello \" world","b":1}`)
	out = RedactBase64(in)
	if &out[0] != &in[0] {
		t.Fatal("no-hit must return same slice")
	}
	// 含 \n 转义的 base64
	got = string(RedactBase64([]byte(`{"b":"` + strings.Repeat("QUJD\\n", 300) + `"}`)))
	if !strings.Contains(got, "omitted base64") {
		t.Fatal(got)
	}
	// 普通长文本不替换
	in = []byte(`{"t":"` + strings.Repeat("hello world ", 200) + `"}`)
	if out = RedactBase64(in); &out[0] != &in[0] {
		t.Fatal("text replaced")
	}
}

func TestTruncateHeadTailRedactedUnderLimit(t *testing.T) {
	b := []byte(`{"img":"` + strings.Repeat("QUJD", 400) + `","t":"x"}`)
	out, truncated := TruncateHeadTailRedacted(b, EscapedLen(b), 3, 4)
	if truncated || !bytes.Equal(out, RedactBase64(b)) {
		t.Fatalf("got %q truncated=%v", out, truncated)
	}
}

func TestTruncateHeadTailRedactedBase64AcrossSeam(t *testing.T) {
	const limit = 8 << 10
	b := []byte(`{"image":"data:image/png;base64,` + strings.Repeat("QUJD", 1<<20) + `","x":"tail-end"}`)
	out, truncated := TruncateHeadTailRedacted(b, limit, 3, 4)
	if !truncated {
		t.Fatalf("expected truncated")
	}
	if EscapedLen(out) > limit {
		t.Fatalf("escaped %d > %d", EscapedLen(out), limit)
	}
	s := string(out)
	if !strings.HasPrefix(s, `{"image":"…<omitted base64 `) {
		t.Fatalf("head not redacted: %.80q", s)
	}
	if !strings.HasSuffix(s, `…","x":"tail-end"}`) {
		t.Fatalf("tail not redacted or wrong pairing: %q", s[len(s)-80:])
	}
	if strings.Contains(s, strings.Repeat("QUJD", 64)) {
		t.Fatalf("base64 run survived: %d bytes", len(s))
	}
	if !strings.Contains(s, "…<truncated ") {
		t.Fatalf("missing truncation marker")
	}
}

func TestTruncateHeadTailRedactedSeamInPlainStringKeepsPairing(t *testing.T) {
	const limit = 12 << 10
	b64 := strings.Repeat("QUJD", 500)
	b := []byte(`{"text":"` + strings.Repeat("hello world ", 2000) + `","img":"` + b64 + `"}`)
	out, truncated := TruncateHeadTailRedacted(b, limit, 3, 4)
	if !truncated || EscapedLen(out) > limit {
		t.Fatalf("truncated=%v escaped=%d", truncated, EscapedLen(out))
	}
	if !strings.HasSuffix(string(out), `","img":"…<omitted base64 2000 bytes>…"}`) {
		t.Fatalf("tail string not redacted: %q", out[len(out)-80:])
	}
}

func TestTruncateHeadTailRedactedEscapeAtSeam(t *testing.T) {
	// 截断点落在转义序列中间也不能把配对弄反。
	for pad := 0; pad < 8; pad++ {
		b := []byte(`{"a":"` + strings.Repeat(`x\"`, 3000+pad) + `","img":"` + strings.Repeat("QUJD", 300) + `"}`)
		out, _ := TruncateHeadTailRedacted(b, 8<<10, 3, 4)
		if EscapedLen(out) > 8<<10 {
			t.Fatalf("pad %d escaped %d", pad, EscapedLen(out))
		}
		if !strings.HasSuffix(string(out), `"img":"…<omitted base64 1200 bytes>…"}`) {
			t.Fatalf("pad %d: %q", pad, out[len(out)-60:])
		}
	}
}

func TestTruncateHeadTailRedactedRandomBound(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	parts := []string{`"`, `\`, `\"`, "QUJD", strings.Repeat("QUJD", 300), "中", "\x01", " ", "data:image/png;base64,"}
	for iter := 0; iter < 500; iter++ {
		var sb strings.Builder
		for n := rng.Intn(20000); sb.Len() < n; {
			_, _ = sb.WriteString(parts[rng.Intn(len(parts))])
		}
		b := []byte(sb.String())
		limit := 1024 + rng.Intn(4096)
		out, _ := TruncateHeadTailRedacted(b, limit, 3, 4)
		if EscapedLen(out) > limit {
			t.Fatalf("iter %d escaped %d > %d", iter, EscapedLen(out), limit)
		}
		if !utf8.Valid(out) {
			t.Fatalf("iter %d invalid utf8", iter)
		}
	}
}

func TestRedactBase64FromEscapePending(t *testing.T) {
	b64 := strings.Repeat("QUJD", 300)
	b := []byte(`{"a":"x\"y","img":"` + b64 + `"}`)
	from := bytes.IndexByte(b, '\\') + 1 // 落在被转义的引号上
	got := string(redactBase64From(b, from))
	want := `"y","img":"…<omitted base64 1200 bytes>…"}`
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	// 落在 base64 串内部：按原文整串判定。
	from = bytes.Index(b, []byte(b64)) + 10
	got = string(redactBase64From(b, from))
	if got != `…<omitted base64 1190 bytes>…"}` {
		t.Fatalf("got %q", got)
	}
}

func TestRedactBase64NoContextLeadingInStringRun(t *testing.T) {
	b64 := strings.Repeat("QUJD", 1024)
	in := []byte(b64 + `"}],"note":"short"}`)
	out := string(RedactBase64NoContext(in))
	if out != "…<omitted base64 4096 bytes>…\"}],\"note\":\"short\"}" {
		t.Fatalf("got %q", out)
	}
	// 引号奇偶被切错：片段从普通短字符串中间开始，后面的 base64 值仍被省略。
	in = []byte(`abc","b64_json":"` + b64 + `"}`)
	out = string(RedactBase64NoContext(in))
	if strings.Contains(out, "QUJDQUJD") || !strings.HasPrefix(out, `abc","b64_json":"`) {
		t.Fatalf("got %q", out)
	}
	// 短段与带其他转义的段保持原样；\n 转义计入连续段。
	short := []byte(strings.Repeat("A", base64MinLen-1) + `\"x`)
	if got := RedactBase64NoContext(short); string(got) != string(short) {
		t.Fatalf("short run changed: %q", got)
	}
	withNL := []byte(strings.Repeat(`QUJD\n`, 300))
	if got := string(RedactBase64NoContext(withNL)); got != "…<omitted base64 1800 bytes>…" {
		t.Fatalf("got %q", got)
	}
	if got := RedactBase64NoContext([]byte(`\`)); string(got) != `\` {
		t.Fatalf("got %q", got)
	}
}

func TestRedactBase64FromShortFragmentOfLargeString(t *testing.T) {
	b := []byte(`{"b64_json":"` + strings.Repeat("QUJD", 1024) + `"}`)
	from := len(b) - 2 - 100 // 尾段只含 base64 串的最后 100 字节
	got := string(RedactBase64From(b, from))
	if got != "…<omitted base64 100 bytes>…\"}" {
		t.Fatalf("got %q", got)
	}
	from = len(b) - 2 - 10 // 片段短于占位符：保留原文，保证只会变短
	if got := string(RedactBase64From(b, from)); got != strings.Repeat("QUJD", 4)[6:]+`"}` {
		t.Fatalf("got %q", got)
	}
}

func TestOmitBinaryCapsMediaType(t *testing.T) {
	if got := OmitBinary(3, "image/png; charset=x"); got != "…<omitted binary 3 bytes: image/png>…" {
		t.Fatalf("got %q", got)
	}
	long := "application/" + strings.Repeat("中", 100) // 解析失败时回退为原始文本
	got := OmitBinary(7, long)
	mt := strings.TrimSuffix(strings.TrimPrefix(got, "…<omitted binary 7 bytes: "), ">…")
	if len(mt) > maxOmitMediaTypeBytes || !utf8.ValidString(got) || !strings.HasPrefix(mt, "application/") {
		t.Fatalf("len=%d valid=%v got=%q", len(mt), utf8.ValidString(got), got)
	}
	got = OmitBinary(1, "x/"+strings.Repeat("a", 1<<20))
	if len(got) > maxOmitMediaTypeBytes+64 {
		t.Fatalf("placeholder len=%d", len(got))
	}
}
