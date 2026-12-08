package payloadspool

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func decodeHeaderObject(t *testing.T, b []byte) map[string][]string {
	t.Helper()
	var m map[string][]string
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("invalid header JSON %q: %v", b, err)
	}
	return m
}

func TestHeaderRedactorSensitive(t *testing.T) {
	r := NewHeaderRedactor([]string{" X-Vendor-Sig "})
	sensitive := []string{
		"Authorization", "proxy-authorization", "Cookie", "Set-Cookie",
		"X-Api-Key", "api-key", "x-goog-api-key", "anthropic-api-key", "openai-api-key",
		"X-Custom-Token", "x-auth-token", "X-Amz-Security-Token", "x-client-secret",
		"x-session-id", "x_api_key", "x-apikey", "x-accesstoken", "x-db-password",
		"x-credentials", "x-vendor-sig", "X-VENDOR-SIG",
	}
	for _, name := range sensitive {
		if !r.Sensitive(name) {
			t.Errorf("%q should be sensitive", name)
		}
	}
	keep := []string{
		"anthropic-beta", "anthropic-version", "user-agent", "content-type", "content-length",
		"retry-after", "x-ratelimit-remaining-tokens", "x-ratelimit-limit-requests",
		"anthropic-ratelimit-tokens-remaining", "anthropic-ratelimit-input-tokens-limit",
		"request-id", "x-request-id", "cf-ray", "server", "via", "x-trace-id",
		"www-authenticate", "accept-encoding",
	}
	for _, name := range keep {
		if r.Sensitive(name) {
			t.Errorf("%q should not be sensitive", name)
		}
	}
	var nilRedactor *HeaderRedactor
	if !nilRedactor.Sensitive("x-api-key") || nilRedactor.Sensitive("x-vendor-sig") {
		t.Error("nil redactor must apply built-in rules only")
	}
}

func TestEncodeHeadersRedactsAndKeeps(t *testing.T) {
	h := http.Header{}
	h.Set("X-Api-Key", "sk-ant-secret-value")
	h.Set("Authorization", "Bearer sk-live-abc")
	h.Add("Anthropic-Beta", "context-management-2025-06-27")
	h.Add("anthropic-beta", "thinking-display-updates-2026-08-18")
	h.Set("User-Agent", "listener")
	h.Set("Retry-After", "30")
	out := NewHeaderRedactor(nil).EncodeHeaders(h, MaxHeaderGroupBytes)
	if bytes.Contains(out, []byte("sk-")) || bytes.Contains(out, []byte("Bearer")) {
		t.Fatalf("secret leaked: %s", out)
	}
	m := decodeHeaderObject(t, out)
	if got := m["x-api-key"]; len(got) != 1 || got[0] != RedactedValue {
		t.Errorf("x-api-key = %v", got)
	}
	if got := m["authorization"]; len(got) != 1 || got[0] != RedactedValue {
		t.Errorf("authorization = %v", got)
	}
	if got := m["anthropic-beta"]; len(got) != 2 {
		t.Errorf("anthropic-beta multi-value lost: %v", got)
	}
	if got := m["user-agent"]; len(got) != 1 || got[0] != "listener" {
		t.Errorf("user-agent = %v", got)
	}
	if got := m["retry-after"]; len(got) != 1 || got[0] != "30" {
		t.Errorf("retry-after = %v", got)
	}
	// 名字小写、按字母序
	if !bytes.HasPrefix(out, []byte(`{"anthropic-beta":`)) {
		t.Errorf("not sorted/lowercased: %s", out)
	}
}

func TestEncodeHeadersEmpty(t *testing.T) {
	if out := NewHeaderRedactor(nil).EncodeHeaders(nil, MaxHeaderGroupBytes); out != nil {
		t.Fatalf("want nil, got %s", out)
	}
	if out := NewHeaderRedactor(nil).EncodeHeaders(http.Header{}, MaxHeaderGroupBytes); out != nil {
		t.Fatalf("want nil, got %s", out)
	}
}

func TestEncodeHeadersCapsValueAndGroup(t *testing.T) {
	h := http.Header{}
	h.Set("X-Long", strings.Repeat("é", MaxHeaderValueBytes))
	for i := 0; i < 400; i++ {
		h.Set("X-Filler-"+strconv.Itoa(1000+i), strings.Repeat("v", 100))
	}
	out := NewHeaderRedactor(nil).EncodeHeaders(h, MaxHeaderGroupBytes)
	if len(out) > MaxHeaderGroupBytes {
		t.Fatalf("len=%d > %d", len(out), MaxHeaderGroupBytes)
	}
	m := decodeHeaderObject(t, out)
	dropped := m[droppedHeadersKey]
	if len(dropped) != 1 {
		t.Fatalf("missing dropped marker: %v", dropped)
	}
	n, _ := strconv.Atoi(dropped[0])
	if n <= 0 || n+len(m)-1 != 401 {
		t.Errorf("dropped=%d kept=%d, want sum 401", n, len(m)-1)
	}
	if _, ok := m["x-long"]; ok {
		// x-long 排在 x-filler-* 之后，被丢弃也合理；单独验证值截断
		t.Log("x-long kept")
	}
	one := NewHeaderRedactor(nil).EncodeHeaders(http.Header{"X-Long": {strings.Repeat("é", MaxHeaderValueBytes)}}, MaxHeaderGroupBytes)
	v := decodeHeaderObject(t, one)["x-long"][0]
	if len(v) > MaxHeaderValueBytes || !strings.HasSuffix(v, truncatedValueSuffix) {
		t.Errorf("value not capped: len=%d", len(v))
	}
}

func TestUpstreamHeaderCollector(t *testing.T) {
	c := NewUpstreamHeaderCollector(NewHeaderRedactor(nil))
	if c.Encode() != nil {
		t.Fatal("empty collector must encode nil")
	}
	h1 := http.Header{"Retry-After": {"5"}, "Set-Cookie": {"sid=abc"}}
	c.Add(114, 429, h1)
	c.Add(267, 400, http.Header{"Request-Id": {"req_1"}})
	var got []struct {
		Attempt   int                 `json:"attempt"`
		AccountID int64               `json:"account_id"`
		Status    int                 `json:"status"`
		Headers   map[string][]string `json:"headers"`
	}
	out := c.Encode()
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	if len(got) != 2 || got[0].Attempt != 1 || got[0].AccountID != 114 || got[0].Status != 429 ||
		got[1].Attempt != 2 || got[1].AccountID != 267 || got[1].Status != 400 {
		t.Fatalf("attempts = %+v", got)
	}
	if got[0].Headers["set-cookie"][0] != RedactedValue || got[0].Headers["retry-after"][0] != "5" {
		t.Errorf("headers = %v", got[0].Headers)
	}
	if bytes.Contains(out, []byte("sid=abc")) {
		t.Error("cookie leaked")
	}
	// Add 之后修改原 header 不影响已记录的内容
	h1.Set("Retry-After", "999")
	if !bytes.Equal(out, c.Encode()) {
		t.Error("collector must not alias caller headers")
	}
}

func TestUpstreamHeaderCollectorKeepsLatestAttempts(t *testing.T) {
	c := NewUpstreamHeaderCollector(nil)
	for i := 1; i <= MaxUpstreamAttempts+3; i++ {
		c.Add(int64(i), 500, http.Header{"X-Big": {strings.Repeat("a", MaxHeaderValueBytes)}})
	}
	var got []struct {
		Attempt int `json:"attempt"`
	}
	out := c.Encode()
	if len(out) > MaxUpstreamHeadersBytes {
		t.Fatalf("len=%d", len(out))
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || len(got) > MaxUpstreamAttempts || got[len(got)-1].Attempt != MaxUpstreamAttempts+3 {
		t.Fatalf("attempts = %+v", got)
	}

	// 每次都塞满 8 KiB 时，总量上限会进一步丢最早的尝试
	full := NewUpstreamHeaderCollector(nil)
	for i := 1; i <= MaxUpstreamAttempts; i++ {
		h := http.Header{}
		for j := 0; j < 20; j++ {
			h.Set("X-H-"+strconv.Itoa(j), strings.Repeat("b", 500))
		}
		full.Add(int64(i), 200, h)
	}
	out = full.Encode()
	if len(out) > MaxUpstreamHeadersBytes {
		t.Fatalf("len=%d > %d", len(out), MaxUpstreamHeadersBytes)
	}
	got = got[:0]
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got[len(got)-1].Attempt != MaxUpstreamAttempts {
		t.Errorf("latest attempt dropped: %+v", got)
	}
}

func TestUpstreamHeaderCollectorNilAndConcurrent(t *testing.T) {
	var nilC *UpstreamHeaderCollector
	nilC.Add(1, 200, http.Header{"A": {"b"}})
	if nilC.Encode() != nil {
		t.Fatal("nil collector")
	}
	c := NewUpstreamHeaderCollector(nil)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c.Add(int64(i), 200, http.Header{"A": {"b"}})
		}(i)
	}
	wg.Wait()
	var got []map[string]any
	if err := json.Unmarshal(c.Encode(), &got); err != nil || len(got) != MaxUpstreamAttempts {
		t.Fatalf("len=%d err=%v", len(got), err)
	}
}

func TestParseHeaderNameListAndValid(t *testing.T) {
	got := ParseHeaderNameList(" X-A, x-b;\nX-A  x-c ")
	if strings.Join(got, "|") != "x-a|x-b|x-c" {
		t.Fatalf("got %v", got)
	}
	if !ValidHeaderName("x-vendor_sig.v2") || ValidHeaderName("bad name") || ValidHeaderName("a:b") || ValidHeaderName("") {
		t.Error("ValidHeaderName")
	}
}

func TestRecordWithHeadersShapeAndBound(t *testing.T) {
	r := NewHeaderRedactor(nil)
	req := r.EncodeHeaders(http.Header{"X-Api-Key": {"k"}, "Anthropic-Beta": {"a,b"}}, MaxHeaderGroupBytes)
	rec := &Record{TraceID: "t", RequestID: "r", CreatedAt: time.Unix(0, 0), Method: "POST", Path: "/v1/messages",
		Status: 400, RequestHeaders: req, ResponseHeaders: []byte(`{"content-type":["application/json"]}`),
		UpstreamResponseHeaders: []byte(`[{"attempt":1,"account_id":2,"status":400,"headers":{}}]`)}
	line := rec.AppendNDJSON(nil)
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatal(err)
	}
	if m["v"] != float64(1) {
		t.Errorf("v = %v", m["v"])
	}
	s, ok := m["request_headers"].(string)
	if !ok || decodeHeaderObject(t, []byte(s))["anthropic-beta"][0] != "a,b" {
		t.Errorf("request_headers = %#v", m["request_headers"])
	}
	if _, ok := m["response_headers"].(string); !ok {
		t.Error("response_headers missing")
	}
	if _, ok := m["upstream_response_headers"].(string); !ok {
		t.Error("upstream_response_headers missing")
	}

	// 未采集时字段整个省略
	plain := (&Record{TraceID: "t", CreatedAt: time.Unix(0, 0)}).AppendNDJSON(nil)
	if bytes.Contains(plain, []byte("headers")) {
		t.Errorf("empty header fields must be omitted: %s", plain)
	}
	// 超限的文本整段省略，不截断
	over := (&Record{TraceID: "t", CreatedAt: time.Unix(0, 0), RequestHeaders: bytes.Repeat([]byte("a"), MaxHeaderGroupBytes+1)}).AppendNDJSON(nil)
	if bytes.Contains(over, []byte("request_headers")) {
		t.Error("oversized header text must be omitted")
	}
}

func TestRecordMaxLineBoundWithHeaders(t *testing.T) {
	evil := bytes.Repeat([]byte{0xff, 0x01, '"', 0xe2, 0x80, 0xa8}, MaxRequestBodyBytesCap)
	reqBody, _ := TruncateHeadTail(evil, MaxRequestBodyBytesCap, 3, 4)
	respBody, _ := TruncateHeadTail(evil, MaxResponseBodyBytesCap, 3, 4)
	// 头里尽量塞引号和反斜杠，让第二次转义膨胀到最大
	nasty := strings.Repeat(`"\`, MaxHeaderValueBytes)
	h := http.Header{}
	for i := 0; i < 64; i++ {
		h.Set("X-Q-"+strconv.Itoa(i), nasty)
	}
	red := NewHeaderRedactor(nil)
	col := NewUpstreamHeaderCollector(red)
	for i := 0; i < MaxUpstreamAttempts; i++ {
		col.Add(int64(i), 500, h)
	}
	id := strings.Repeat("\x01", 256)
	rec := &Record{TraceID: id, RequestID: id, CreatedAt: time.Now(), Method: "POST", Path: "/v1/messages",
		Status: 200, RequestBody: reqBody, ResponseBody: respBody, RetentionDays: 90,
		RequestHeaders:          red.EncodeHeaders(h, MaxHeaderGroupBytes),
		ResponseHeaders:         red.EncodeHeaders(h, MaxHeaderGroupBytes),
		UpstreamResponseHeaders: col.Encode()}
	if len(rec.RequestHeaders) == 0 || len(rec.UpstreamResponseHeaders) == 0 {
		t.Fatal("headers should be present")
	}
	line := rec.AppendNDJSON(nil)
	if len(line) > MaxLineBytes {
		t.Fatalf("len=%d > %d", len(line), MaxLineBytes)
	}
	if MaxLineBytes != 25314304 {
		t.Fatalf("MaxLineBytes = %d; it is a public contract with the downstream Vector max_line_bytes, update both together", MaxLineBytes)
	}
}
