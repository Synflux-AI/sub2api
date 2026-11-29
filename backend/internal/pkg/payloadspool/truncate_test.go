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
			sb.WriteString(alpha[r.Intn(len(alpha))])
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
