package payloadspool

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRecordAppendNDJSONShape(t *testing.T) {
	r := &Record{
		TraceID: "t-123", RequestID: "req-1",
		CreatedAt: time.Date(2026, 1, 1, 8, 0, 0, 0, time.FixedZone("x", 8*3600)),
		Method:    "POST", Path: "/v1/messages", Status: 200, Stream: true,
		RequestBody: []byte(`{"a":"b"}`), RequestBodyBytes: 123, RequestTruncated: true,
		ResponseBody: []byte("line1\nline2"), ResponseBodyBytes: 456,
		RetentionDays: 30, Reserved: 99,
	}
	line := r.AppendNDJSON(nil)
	if line[len(line)-1] != '\n' || bytes.Count(line, []byte("\n")) != 1 {
		t.Fatalf("line must end with exactly one newline: %q", line)
	}
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatal(err)
	}
	if len(m) != 15 {
		t.Fatalf("keys=%d: %v", len(m), m)
	}
	want := map[string]any{
		"v": float64(1), "trace_id": "t-123", "request_id": "req-1",
		"created_at": "2026-01-01T00:00:00.000Z", "method": "POST", "path": "/v1/messages",
		"status": float64(200), "stream": true,
		"request_body": `{"a":"b"}`, "request_body_bytes": float64(123), "request_truncated": true,
		"response_body": "line1\nline2", "response_body_bytes": float64(456), "response_truncated": false,
		"retention_days": float64(30),
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %#v, want %#v", k, m[k], v)
		}
	}
	if !strings.HasPrefix(string(line), `{"v":1,"trace_id":"t-123","request_id":"req-1","created_at":`) {
		t.Errorf("field order: %s", line)
	}
}

func TestRecordMaxLineBound(t *testing.T) {
	evil := bytes.Repeat([]byte{0xff, 0x01, '"', 0xe2, 0x80, 0xa8}, MaxRequestBodyBytesCap)
	reqBody, _ := TruncateHeadTail(evil, MaxRequestBodyBytesCap, 3, 4)
	respBody, _ := TruncateHeadTail(evil, MaxResponseBodyBytesCap, 3, 4)
	id := strings.Repeat("\x01", 256)
	r := &Record{TraceID: id, RequestID: id, CreatedAt: time.Now(), Method: "POST", Path: "/v1/messages",
		Status: 200, RequestBody: reqBody, ResponseBody: respBody, RequestBodyBytes: len(evil), ResponseBodyBytes: len(evil), RetentionDays: 90}
	line := r.AppendNDJSON(nil)
	if len(line) > MaxLineBytes {
		t.Fatalf("len=%d > %d", len(line), MaxLineBytes)
	}
}

func TestRecordNoHTMLEscape(t *testing.T) {
	r := &Record{RequestBody: []byte("<a&b>"), CreatedAt: time.Now()}
	if !bytes.Contains(r.AppendNDJSON(nil), []byte(`"request_body":"<a&b>"`)) {
		t.Fatal("html escaped")
	}
}

func TestAppendJSONStringMatchesEncodingJSON(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	pool := []rune{'a', 'Z', '"', '\\', '\n', '\r', '\t', 0, 1, 8, 12, 0x1f, 0x7f, '<', '>', '&', '中', '😀', 0x2028, 0x2029, 0xfffd}
	for i := 0; i < 2000; i++ {
		var sb strings.Builder
		for j, n := 0, rng.Intn(40); j < n; j++ {
			_, _ = sb.WriteRune(pool[rng.Intn(len(pool))])
		}
		in := sb.String()
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(in); err != nil {
			t.Fatal(err)
		}
		want := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
		got := appendJSONString(nil, []byte(in))
		if !bytes.Equal(got, want) {
			t.Fatalf("in=%q got=%s want=%s", in, got, want)
		}
	}
}

func TestAppendJSONStringBoundedByEscapedLen(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	for i := 0; i < 2000; i++ {
		in := make([]byte, rng.Intn(64))
		_, _ = rng.Read(in)
		out := appendJSONString(nil, in)
		if len(out)-2 > EscapedLen(in) {
			t.Fatalf("in=%x len=%d escaped=%d", in, len(out)-2, EscapedLen(in))
		}
		var s string
		if err := json.Unmarshal(out, &s); err != nil {
			t.Fatalf("invalid json %s: %v", out, err)
		}
	}
}

func TestRecordOversizedIdentifiersBounded(t *testing.T) {
	evil := bytes.Repeat([]byte{0xff, 0x01, '"', 0xe2, 0x80, 0xa8}, MaxRequestBodyBytesCap)
	reqBody, _ := TruncateHeadTail(evil, MaxRequestBodyBytesCap, 3, 4)
	respBody, _ := TruncateHeadTail(evil, MaxResponseBodyBytesCap, 3, 4)
	big := strings.Repeat(`"`, 1<<20)
	r := &Record{TraceID: big, RequestID: big, Path: big, Method: big, CreatedAt: time.Now(),
		RequestBody: reqBody, ResponseBody: respBody}
	line := r.AppendNDJSON(nil)
	if len(line) > MaxLineBytes {
		t.Fatalf("len=%d > %d", len(line), MaxLineBytes)
	}
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatal(err)
	}
	traceID, _ := m["trace_id"].(string)
	path, _ := m["path"].(string)
	method, _ := m["method"].(string)
	if len(traceID) != maxTraceIDBytes || len(path) != maxPathBytes || len(method) != maxMethodBytes {
		t.Fatal("caps not applied")
	}
}

func TestCapStringRuneBoundary(t *testing.T) {
	s := strings.Repeat("中", 200) // 3 bytes each
	for _, n := range []int{0, 1, 2, 3, 4, 256, 599} {
		got := capString(s, n)
		if !utf8.ValidString(got) || len(got) > n {
			t.Fatalf("n=%d got len=%d valid=%v", n, len(got), utf8.ValidString(got))
		}
	}
	r := &Record{TraceID: s, CreatedAt: time.Now()}
	var m map[string]any
	if err := json.Unmarshal(r.AppendNDJSON(nil), &m); err != nil {
		t.Fatal(err)
	}
	traceID, ok := m["trace_id"].(string)
	if !ok || !utf8.ValidString(traceID) || strings.ContainsRune(traceID, utf8.RuneError) {
		t.Fatal("capped trace_id invalid")
	}
}
