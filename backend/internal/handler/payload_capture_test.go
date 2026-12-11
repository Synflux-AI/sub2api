//go:build unit

package handler

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/payloadspool"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// payloadCaptureSettingRepo 是内存版 settings 表。
type payloadCaptureSettingRepo struct {
	mu     sync.Mutex
	values map[string]string
}

func (r *payloadCaptureSettingRepo) Get(context.Context, string) (*service.Setting, error) {
	return nil, service.ErrSettingNotFound
}

func (r *payloadCaptureSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.values[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return v, nil
}

func (r *payloadCaptureSettingRepo) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.values[key] = value
	return nil
}

func (r *payloadCaptureSettingRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := r.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (r *payloadCaptureSettingRepo) SetMultiple(_ context.Context, settings map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, v := range settings {
		r.values[k] = v
	}
	return nil
}

func (r *payloadCaptureSettingRepo) GetAll(context.Context) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func (r *payloadCaptureSettingRepo) Delete(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.values, key)
	return nil
}

type payloadCaptureEnv struct {
	svc      *service.PayloadCaptureService
	settings *service.SettingService
	dir      string
	cfg      service.PayloadCaptureSettings
}

func newPayloadCaptureEnv(t *testing.T, mutate func(p *service.PayloadCaptureSettings)) *payloadCaptureEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	repo := &payloadCaptureSettingRepo{values: map[string]string{}}
	settings := service.NewSettingService(repo, &config.Config{})
	p := service.DefaultPayloadCaptureSettings()
	p.Enabled = true
	if mutate != nil {
		mutate(&p)
	}
	require.NoError(t, settings.SetPayloadCaptureSettings(context.Background(), p))
	dir := t.TempDir()
	svc := service.NewPayloadCaptureServiceWithDir(settings, dir)
	t.Cleanup(svc.Stop)
	return &payloadCaptureEnv{svc: svc, settings: settings, dir: dir, cfg: p}
}

func (e *payloadCaptureEnv) update(t *testing.T, mutate func(p *service.PayloadCaptureSettings)) {
	t.Helper()
	mutate(&e.cfg)
	require.NoError(t, e.settings.SetPayloadCaptureSettings(context.Background(), e.cfg))
}

// rows 停止 writer（刷盘）后读出全部记录。
func (e *payloadCaptureEnv) rows(t *testing.T) []map[string]any {
	t.Helper()
	e.svc.Stop()
	entries, err := os.ReadDir(e.dir)
	require.NoError(t, err)
	var out []map[string]any
	for _, ent := range entries {
		if !strings.HasSuffix(ent.Name(), ".ndjson") {
			continue
		}
		f, err := os.Open(filepath.Join(e.dir, ent.Name()))
		require.NoError(t, err)
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 1<<20), payloadspool.MaxLineBytes)
		for sc.Scan() {
			var row map[string]any
			require.NoError(t, json.Unmarshal(sc.Bytes(), &row))
			out = append(out, row)
		}
		require.NoError(t, sc.Err())
		require.NoError(t, f.Close())
	}
	return out
}

var payloadCaptureTestSeq atomic.Int64

// payloadCaptureTestIDs 模拟 RequestLogger：写入 RequestID/TraceID。
func payloadCaptureTestIDs() gin.HandlerFunc {
	return func(c *gin.Context) {
		rid := c.GetHeader("X-Request-Id")
		if rid == "" {
			rid = fmt.Sprintf("req-%d", payloadCaptureTestSeq.Add(1))
		}
		ctx := context.WithValue(c.Request.Context(), ctxkey.RequestID, rid)
		if c.GetHeader("X-Test-No-Trace") == "" {
			tid := c.GetHeader("X-Trace-Id")
			if tid == "" {
				tid = rid
			}
			ctx = context.WithValue(ctx, ctxkey.TraceID, tid)
		}
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// payloadCapturePreread 模拟网关读取请求体后以 PrereadBody 回填。
func payloadCapturePreread() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body != nil && c.Request.Body != http.NoBody {
			body, err := io.ReadAll(c.Request.Body)
			if err == nil {
				c.Request.Body = httputil.NewPrereadBody(body)
			}
		}
		c.Next()
	}
}

func newPayloadCaptureRouter(env *payloadCaptureEnv, extra ...gin.HandlerFunc) *gin.Engine {
	r := gin.New()
	r.Use(payloadCaptureTestIDs(), PayloadCaptureMiddleware(env.svc))
	r.Use(extra...)
	return r
}

func setPayloadCaptureSample(t *testing.T, fn func(int) bool) {
	t.Helper()
	prev := payloadCaptureSample
	payloadCaptureSample = fn
	t.Cleanup(func() { payloadCaptureSample = prev })
}

func rowString(t *testing.T, row map[string]any, key string) string {
	t.Helper()
	v, ok := row[key].(string)
	require.True(t, ok, "field %s not a string: %#v", key, row[key])
	return v
}

func rowInt(t *testing.T, row map[string]any, key string) int {
	t.Helper()
	v, ok := row[key].(float64)
	require.True(t, ok, "field %s not a number: %#v", key, row[key])
	return int(v)
}

func rowBool(t *testing.T, row map[string]any, key string) bool {
	t.Helper()
	v, ok := row[key].(bool)
	require.True(t, ok, "field %s not a bool: %#v", key, row[key])
	return v
}

func TestPayloadCaptureDisabledDoesNotWrap(t *testing.T) {
	check := func(t *testing.T, env *payloadCaptureEnv) {
		var outer gin.ResponseWriter
		r := gin.New()
		r.Use(func(c *gin.Context) { outer = c.Writer; c.Next() })
		r.Use(payloadCaptureTestIDs(), PayloadCaptureMiddleware(env.svc))
		wrapped := true
		r.GET("/v1/models", func(c *gin.Context) {
			wrapped = c.Writer != outer
			c.String(http.StatusOK, "ok")
		})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, wrapped)
		require.Empty(t, env.rows(t))
	}

	t.Run("disabled", func(t *testing.T) {
		env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.Enabled = false })
		check(t, env)
	})
	t.Run("sample miss", func(t *testing.T) {
		var got atomic.Int64
		setPayloadCaptureSample(t, func(p int) bool { got.Store(int64(p)); return false })
		env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.SamplePercent = 1 })
		check(t, env)
		require.Equal(t, int64(1), got.Load())
	})
	t.Run("nil service", func(t *testing.T) {
		r := gin.New()
		r.Use(PayloadCaptureMiddleware(nil))
		r.GET("/x", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
		require.Equal(t, "ok", rec.Body.String())
	})
}

func TestPayloadCaptureRecordsJSONRequestAndResponse(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	r := newPayloadCaptureRouter(env, payloadCapturePreread())
	reqBody := `{"model":"m","messages":[{"role":"user","content":"hi alice@example.com"}]}`
	respBody := `{"id":"msg_1","type":"message","content":[{"type":"text","text":"hello"}]}`
	r.POST("/v1/messages", func(c *gin.Context) {
		body, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
		require.NoError(t, err)
		require.Equal(t, reqBody, string(body))
		c.Data(http.StatusOK, "application/json", []byte(respBody))
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Trace-Id", "t-json-1")
	req.Header.Set("X-Request-Id", "r-json-1")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, respBody, rec.Body.String())

	rows := env.rows(t)
	require.Len(t, rows, 1)
	row := rows[0]
	require.Equal(t, "t-json-1", rowString(t, row, "trace_id"))
	require.Equal(t, "r-json-1", rowString(t, row, "request_id"))
	require.Equal(t, http.MethodPost, rowString(t, row, "method"))
	require.Equal(t, "/v1/messages", rowString(t, row, "path"))
	require.Equal(t, http.StatusOK, rowInt(t, row, "status"))
	require.False(t, rowBool(t, row, "stream"))
	require.Equal(t, reqBody, rowString(t, row, "request_body"))
	require.Equal(t, len(reqBody), rowInt(t, row, "request_body_bytes"))
	require.False(t, rowBool(t, row, "request_truncated"))
	require.Equal(t, respBody, rowString(t, row, "response_body"))
	require.Equal(t, len(respBody), rowInt(t, row, "response_body_bytes"))
	require.False(t, rowBool(t, row, "response_truncated"))
	require.Equal(t, 7, rowInt(t, row, "retention_days"))
	require.NotEmpty(t, rowString(t, row, "created_at"))
	require.Equal(t, int64(0), env.svc.Writer().Budget().Used())
}

func TestPayloadCaptureRouteTemplatePath(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	r := newPayloadCaptureRouter(env)
	r.GET("/v1beta/models/:model", func(c *gin.Context) { c.String(http.StatusOK, "ok") })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1beta/models/gemini-x", nil))
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/no/such/route", nil))
	require.Equal(t, http.StatusNotFound, rec.Code)

	rows := env.rows(t)
	require.Len(t, rows, 2)
	paths := []string{rowString(t, rows[0], "path"), rowString(t, rows[1], "path")}
	require.ElementsMatch(t, []string{"/v1beta/models/:model", "/no/such/route"}, paths)
}

func TestPayloadCaptureRecordsClientBodyNotRewritten(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	bodyA := []byte(`{"model":"public-model","input":"hi"}`)
	bodyB := []byte(`{"model":"upstream-model","input":"hi"}`)
	r := newPayloadCaptureRouter(env,
		func(c *gin.Context) {
			_, _ = io.ReadAll(c.Request.Body)
			requestmodel.ResetRequestBody(c.Request, bodyA)
			c.Next()
		},
		func(c *gin.Context) {
			requestmodel.ResetRequestBody(c.Request, bodyB)
			c.Next()
		},
	)
	r.POST("/v1/responses", func(c *gin.Context) {
		body, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
		require.NoError(t, err)
		require.Equal(t, string(bodyB), string(body))
		c.String(http.StatusOK, "ok")
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(bodyA))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(httptest.NewRecorder(), req)

	rows := env.rows(t)
	require.Len(t, rows, 1)
	require.Equal(t, string(bodyA), rowString(t, rows[0], "request_body"))
	require.Equal(t, len(bodyA), rowInt(t, rows[0], "request_body_bytes"))
}

func payloadCaptureSSEEvent(i int) string {
	return fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"片段-%03d \\\"q\\\"\"}}\n\n", i)
}

func TestPayloadCaptureSSEKeepsTerminalAndErrorFrames(t *testing.T) {
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.MaxResponseBodyBytes = 2 << 10 })
	r := newPayloadCaptureRouter(env)
	errFrame := "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"
	stopFrame := "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	var sent strings.Builder
	r.POST("/v1/messages", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusOK)
		for i := 0; i < 200; i++ {
			frame := payloadCaptureSSEEvent(i)
			switch i {
			case 100:
				frame = errFrame
			case 199:
				frame = stopFrame
			}
			sent.WriteString(frame)
			_, _ = c.Writer.WriteString(frame)
			c.Writer.Flush()
		}
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader("{}")))
	require.Equal(t, sent.String(), rec.Body.String())

	rows := env.rows(t)
	require.Len(t, rows, 1)
	row := rows[0]
	body := rowString(t, row, "response_body")
	require.True(t, rowBool(t, row, "stream"))
	require.True(t, rowBool(t, row, "response_truncated"))
	require.Equal(t, sent.Len(), rowInt(t, row, "response_body_bytes"))
	require.Contains(t, body, errFrame)
	require.True(t, strings.HasSuffix(body, stopFrame), "tail must end with message_stop")
	require.True(t, strings.HasPrefix(body, payloadCaptureSSEEvent(0)), "head must start with first event")
	require.Contains(t, body, "…<truncated ")
	require.True(t, utf8.ValidString(body))
	require.LessOrEqual(t, payloadspool.EscapedLen([]byte(body)), 2<<10)
	require.Equal(t, int64(0), env.svc.Writer().Budget().Used())
}

func TestPayloadCaptureSSEUntruncatedExact(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	r := newPayloadCaptureRouter(env)
	stream := "event: a\r\ndata: 1\r\n\r\nevent: b\rdata: 2\r\rdata: 3\n\n"
	r.GET("/v1/stream", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream; charset=utf-8")
		for i := 0; i < len(stream); i += 5 {
			_, _ = c.Writer.WriteString(stream[i:min(i+5, len(stream))])
		}
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/stream", nil))
	rows := env.rows(t)
	require.Len(t, rows, 1)
	require.True(t, rowBool(t, rows[0], "stream"))
	require.False(t, rowBool(t, rows[0], "response_truncated"))
	require.Equal(t, stream, rowString(t, rows[0], "response_body"))
}

func TestPayloadCaptureSSEEscapedBoundHolds(t *testing.T) {
	const limit = 1 << 10
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.MaxResponseBodyBytes = limit })
	r := newPayloadCaptureRouter(env)
	// 每个控制字节转义为 6 字节：原始字节虽在 max/2 内，转义后必然超限。
	ctrl := strings.Repeat("\x01", 300)
	stop := "event: message_stop\r\ndata: {}\r\n\r\n"
	r.GET("/v1/stream", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		for i := 0; i < 20; i++ {
			_, _ = c.Writer.WriteString("data: " + ctrl + "\r\n\r\n")
		}
		// 单事件超过 max/2：只保留最后 max/2 字节。
		_, _ = c.Writer.WriteString("data: " + strings.Repeat("y", 3*limit) + "\n\n")
		_, _ = c.Writer.WriteString(stop)
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/stream", nil))
	rows := env.rows(t)
	require.Len(t, rows, 1)
	body := rowString(t, rows[0], "response_body")
	require.True(t, rowBool(t, rows[0], "response_truncated"))
	require.LessOrEqual(t, payloadspool.EscapedLen([]byte(body)), limit)
	require.True(t, strings.HasSuffix(body, stop))
}

func TestPayloadCaptureLargeJSONResponseHeadTail(t *testing.T) {
	const limit = 4 << 10
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.MaxResponseBodyBytes = limit })
	r := newPayloadCaptureRouter(env)
	var full bytes.Buffer
	full.WriteString(`{"head":"`)
	for i := 0; i < 2000; i++ {
		fmt.Fprintf(&full, "中%04d\\n", i)
	}
	full.WriteString(`","end":"TAIL-MARK"}`)
	payload := full.Bytes()
	r.POST("/v1/chat/completions", func(c *gin.Context) {
		c.Header("Content-Type", "application/json")
		for i := 0; i < len(payload); i += 333 {
			_, _ = c.Writer.Write(payload[i:min(i+333, len(payload))])
		}
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}")))
	require.Equal(t, full.String(), rec.Body.String())

	rows := env.rows(t)
	require.Len(t, rows, 1)
	body := rowString(t, rows[0], "response_body")
	require.True(t, rowBool(t, rows[0], "response_truncated"))
	require.False(t, rowBool(t, rows[0], "stream"))
	require.Equal(t, len(payload), rowInt(t, rows[0], "response_body_bytes"))
	require.True(t, strings.HasPrefix(body, `{"head":"中0000\n`))
	require.True(t, strings.HasSuffix(body, `","end":"TAIL-MARK"}`))
	require.Contains(t, body, "…<truncated ")
	require.True(t, utf8.ValidString(body))
	require.LessOrEqual(t, payloadspool.EscapedLen([]byte(body)), limit)
}

func TestPayloadCaptureRedactsBase64(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	r := newPayloadCaptureRouter(env, payloadCapturePreread())
	b64 := strings.Repeat("QUJD", 600)
	reqBody := `{"image":"data:image/png;base64,` + b64 + `"}`
	respBody := `{"b64_json":"` + b64 + `"}`
	r.POST("/v1/images/edits", func(c *gin.Context) {
		c.Data(http.StatusOK, "application/json", []byte(respBody))
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(httptest.NewRecorder(), req)
	rows := env.rows(t)
	require.Len(t, rows, 1)
	require.NotContains(t, rowString(t, rows[0], "request_body"), b64)
	require.Contains(t, rowString(t, rows[0], "request_body"), "…<omitted base64 ")
	require.NotContains(t, rowString(t, rows[0], "response_body"), b64)
	require.Contains(t, rowString(t, rows[0], "response_body"), "…<omitted base64 ")
}

func TestPayloadCaptureSnapshotFixedForInFlight(t *testing.T) {
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.MaxRequestBodyBytes = 1 << 20 })
	r := newPayloadCaptureRouter(env, payloadCapturePreread())
	var calls atomic.Int64
	r.POST("/v1/messages", func(c *gin.Context) {
		if calls.Add(1) == 1 {
			env.update(t, func(p *service.PayloadCaptureSettings) { p.MaxRequestBodyBytes = 1 << 10 })
		}
		c.String(http.StatusOK, "ok")
	})
	reqBody := `{"text":"` + strings.Repeat("hello, world ", 160) + `"}`
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Request-Id", fmt.Sprintf("r-snap-%d", i))
		r.ServeHTTP(httptest.NewRecorder(), req)
	}
	rows := env.rows(t)
	require.Len(t, rows, 2)
	byID := map[string]map[string]any{}
	for _, row := range rows {
		byID[rowString(t, row, "request_id")] = row
	}
	first, second := byID["r-snap-0"], byID["r-snap-1"]
	require.NotNil(t, first)
	require.NotNil(t, second)
	require.False(t, rowBool(t, first, "request_truncated"))
	require.Equal(t, reqBody, rowString(t, first, "request_body"))
	require.True(t, rowBool(t, second, "request_truncated"))
	require.LessOrEqual(t, payloadspool.EscapedLen([]byte(rowString(t, second, "request_body"))), 1<<10)
	require.Equal(t, len(reqBody), rowInt(t, second, "request_body_bytes"))
}

func TestPayloadCaptureMemoryBudgetDropsWithoutAffectingResponse(t *testing.T) {
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.MemoryMaxBytes = 16 << 20 })
	budget := env.svc.Writer().Budget()
	const pre = 16<<20 - 10
	require.True(t, budget.TryReserve(pre, 16<<20))
	r := newPayloadCaptureRouter(env, payloadCapturePreread())
	respBody := strings.Repeat("r", 4<<10)
	r.POST("/v1/messages", func(c *gin.Context) {
		c.Data(http.StatusOK, "application/json", []byte(respBody))
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"a":1}`)))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, respBody, rec.Body.String())

	require.Empty(t, env.rows(t))
	require.Equal(t, int64(1), env.svc.Stats().Dropped[string(payloadspool.DropMemoryBudget)])
	require.Equal(t, int64(pre), budget.Used())
	budget.Release(pre)
	require.Equal(t, int64(0), budget.Used())
}

func TestPayloadCaptureMemoryBudgetDropsOnFinalCopy(t *testing.T) {
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.MemoryMaxBytes = 16 << 20 })
	budget := env.svc.Writer().Budget()
	const pre = 16<<20 - 10
	require.True(t, budget.TryReserve(pre, 16<<20))
	r := newPayloadCaptureRouter(env, payloadCapturePreread())
	// 无响应写入（不触发 tee 预留），请求体拷贝的预留失败。
	r.POST("/v1/messages", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(strings.Repeat("x", 100))))
	require.Empty(t, env.rows(t))
	require.Equal(t, int64(1), env.svc.Stats().Dropped[string(payloadspool.DropMemoryBudget)])
	require.Equal(t, int64(pre), budget.Used())
	budget.Release(pre)
}

func TestPayloadCaptureBudgetLimitChangeAppliesNextEnqueue(t *testing.T) {
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.MemoryMaxBytes = 16 << 20 })
	budget := env.svc.Writer().Budget()
	const pre = 16<<20 - 10
	require.True(t, budget.TryReserve(pre, 16<<20))
	r := newPayloadCaptureRouter(env, payloadCapturePreread())
	r.POST("/v1/messages", func(c *gin.Context) {
		c.Data(http.StatusOK, "application/json", []byte(`{"ok":true}`))
	})
	send := func() {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"a":1}`)))
	}
	send()
	env.update(t, func(p *service.PayloadCaptureSettings) { p.MemoryMaxBytes = 512 << 20 })
	send()

	rows := env.rows(t)
	require.Len(t, rows, 1)
	require.Equal(t, int64(1), env.svc.Stats().Dropped[string(payloadspool.DropMemoryBudget)])
	require.Equal(t, int64(pre), budget.Used())
	budget.Release(pre)
}

func TestPayloadCaptureReleasesBudgetOnPanic(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	r := gin.New()
	r.Use(gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) {
		c.AbortWithStatus(http.StatusInternalServerError)
	}))
	r.Use(payloadCaptureTestIDs(), PayloadCaptureMiddleware(env.svc), payloadCapturePreread())
	r.POST("/v1/messages", func(c *gin.Context) {
		c.Header("Content-Type", "application/json")
		_, _ = c.Writer.Write(bytes.Repeat([]byte("p"), 200<<10))
		panic("boom")
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"a":1}`)))
	require.Equal(t, int64(0), env.svc.Writer().Budget().Used())
	require.Empty(t, env.rows(t))
	require.Equal(t, int64(0), env.svc.Writer().Budget().Used())
}

func TestPayloadCaptureNoPrereadBodyRecordsEmpty(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	r := newPayloadCaptureRouter(env)
	r.GET("/v1/models", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"data": []string{}}) })
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("X-Request-Id", "r-only")
	req.Header.Set("X-Test-No-Trace", "1")
	r.ServeHTTP(httptest.NewRecorder(), req)
	rows := env.rows(t)
	require.Len(t, rows, 1)
	require.Equal(t, "", rowString(t, rows[0], "request_body"))
	require.Equal(t, 0, rowInt(t, rows[0], "request_body_bytes"))
	require.False(t, rowBool(t, rows[0], "request_truncated"))
	require.Equal(t, "r-only", rowString(t, rows[0], "trace_id"), "trace_id falls back to request_id")
}

func TestPayloadCaptureRequestCopyNotAliased(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	original := []byte(`{"model":"m","input":"alias-check"}`)
	var held []byte
	r := newPayloadCaptureRouter(env, func(c *gin.Context) {
		held = append([]byte(nil), original...)
		c.Request.Body = httputil.NewPrereadBody(held)
		c.Next()
	})
	r.POST("/v1/responses", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(original))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(httptest.NewRecorder(), req)
	held[0] = 'X'
	rows := env.rows(t)
	require.Len(t, rows, 1)
	require.Equal(t, string(original), rowString(t, rows[0], "request_body"))
}

func TestPayloadCaptureBinaryOmitted(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	r := newPayloadCaptureRouter(env, payloadCapturePreread())
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0xff, 0x00}, 512)...)
	r.POST("/v1/images/edits", func(c *gin.Context) {
		c.Data(http.StatusOK, "image/png", png)
	})
	ct := "multipart/form-data; boundary=xyz"
	reqBody := "--xyz\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nm\r\n--xyz--\r\n"
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", ct)
	r.ServeHTTP(httptest.NewRecorder(), req)

	rows := env.rows(t)
	require.Len(t, rows, 1)
	row := rows[0]
	require.Equal(t, payloadspool.OmitBinary(len(reqBody), ct), rowString(t, row, "request_body"))
	require.Equal(t, "…<omitted binary "+fmt.Sprint(len(reqBody))+" bytes: multipart/form-data>…", rowString(t, row, "request_body"))
	require.True(t, rowBool(t, row, "request_truncated"))
	require.Equal(t, len(reqBody), rowInt(t, row, "request_body_bytes"))
	require.Equal(t, payloadspool.OmitBinary(len(png), "image/png"), rowString(t, row, "response_body"))
	require.True(t, rowBool(t, row, "response_truncated"))
	require.Equal(t, len(png), rowInt(t, row, "response_body_bytes"))
}

func TestPayloadCaptureWebSocketUpgradeSkipped(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	var outer gin.ResponseWriter
	r := gin.New()
	r.Use(func(c *gin.Context) { outer = c.Writer; c.Next() })
	r.Use(payloadCaptureTestIDs(), PayloadCaptureMiddleware(env.svc))
	wrapped := true
	r.GET("/v1/responses", func(c *gin.Context) {
		wrapped = c.Writer != outer
		c.String(http.StatusOK, "ok")
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "WebSocket")
	r.ServeHTTP(httptest.NewRecorder(), req)
	require.False(t, wrapped)
	require.Empty(t, env.rows(t))
}

func TestPayloadCaptureHijackNoRecord(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	done := make(chan struct{})
	r := gin.New()
	r.Use(func(c *gin.Context) { defer close(done); c.Next() })
	r.Use(payloadCaptureTestIDs(), PayloadCaptureMiddleware(env.svc))
	r.GET("/v1/hijack", func(c *gin.Context) {
		conn, buf, err := c.Writer.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
		_ = buf.Flush()
	})
	srv := httptest.NewServer(r)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/v1/hijack")
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, "ok", string(body))
	<-done
	require.Empty(t, env.rows(t))
	require.Equal(t, int64(0), env.svc.Writer().Budget().Used())
}

func TestPayloadCaptureFlushPassesThrough(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	r := newPayloadCaptureRouter(env)
	var sawWrapped bool
	r.GET("/v1/stream", func(c *gin.Context) {
		_, sawWrapped = c.Writer.(*payloadCaptureWriter)
		_, _ = c.Writer.WriteString("x")
		c.Writer.Flush()
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/stream", nil))
	require.True(t, sawWrapped)
	require.True(t, rec.Flushed)
	require.Len(t, env.rows(t), 1)
}

func TestPayloadCaptureSameTraceTwoRows(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	r := newPayloadCaptureRouter(env)
	r.GET("/v1/models", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.Header.Set("X-Trace-Id", "t-same")
		r.ServeHTTP(httptest.NewRecorder(), req)
	}
	rows := env.rows(t)
	require.Len(t, rows, 2)
	require.Equal(t, "t-same", rowString(t, rows[0], "trace_id"))
	require.Equal(t, "t-same", rowString(t, rows[1], "trace_id"))
	require.NotEqual(t, rowString(t, rows[0], "request_id"), rowString(t, rows[1], "request_id"))
}

func TestPayloadCaptureLateWriteAfterRequestIsDropped(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	r := newPayloadCaptureRouter(env)
	var leaked gin.ResponseWriter
	r.GET("/v1/models", func(c *gin.Context) {
		leaked = c.Writer
		c.String(http.StatusOK, "ok")
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	n, err := leaked.Write([]byte("late"))
	require.Error(t, err)
	require.Equal(t, 0, n)
	require.Equal(t, "ok", rec.Body.String())
	require.Len(t, env.rows(t), 1)
	require.Equal(t, int64(0), env.svc.Writer().Budget().Used())
}

func TestPayloadCapturePooledStateResetBetweenRequests(t *testing.T) {
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.MaxResponseBodyBytes = 1 << 10 })
	r := newPayloadCaptureRouter(env)
	r.GET("/v1/stream", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		for i := 0; i < 50; i++ {
			_, _ = c.Writer.WriteString(payloadCaptureSSEEvent(i))
		}
	})
	r.GET("/v1/json", func(c *gin.Context) { c.Data(http.StatusOK, "application/json", []byte(`{"small":true}`)) })
	for i := 0; i < 3; i++ {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/stream", nil))
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/json", nil))
	}
	rows := env.rows(t)
	require.Len(t, rows, 6)
	for _, row := range rows {
		if rowString(t, row, "path") == "/v1/json" {
			require.False(t, rowBool(t, row, "stream"))
			require.Equal(t, `{"small":true}`, rowString(t, row, "response_body"))
			require.False(t, rowBool(t, row, "response_truncated"))
		} else {
			require.True(t, rowBool(t, row, "stream"))
			require.True(t, rowBool(t, row, "response_truncated"))
		}
	}
	require.Equal(t, int64(0), env.svc.Writer().Budget().Used())
}

// TestPayloadCaptureStateRandomizedBound 随机内容/切块下校验：转义上界恒成立，未截断时逐字节一致，
// 非流式截断时 head/tail 分别是原文前缀/后缀，预算在结束后全部归还。
func TestPayloadCaptureStateRandomizedBound(t *testing.T) {
	alphabet := []string{"a", " ", "中", "\"", "\x01", "\r", "\n", "\n\n", "\r\n\r\n", "data: x", "😀"}
	rng := rand.New(rand.NewPCG(1, 2))
	var budget payloadspool.Budget
	limit := func() int64 { return 1 << 30 }
	for iter := 0; iter < 400; iter++ {
		maxBody := 1<<10 + rng.IntN(3<<10)
		stream := iter%2 == 0
		var src strings.Builder
		for n := rng.IntN(4 * maxBody); src.Len() < n; {
			src.WriteString(alphabet[rng.IntN(len(alphabet))])
		}
		original := []byte(src.String())
		header := http.Header{}
		if stream {
			header.Set("Content-Type", "text/event-stream")
		} else {
			header.Set("Content-Type", "application/json")
		}
		st := acquirePayloadCaptureState(&budget, limit, maxBody)
		for rest := original; len(rest) > 0; {
			k := min(len(rest), 1+rng.IntN(700))
			st.tee(rest[:k], header)
			rest = rest[k:]
		}
		res := st.result(header.Get("Content-Type"))
		body := string(res.body)
		require.LessOrEqual(t, payloadspool.EscapedLen(res.body), maxBody, "iter %d", iter)
		require.True(t, utf8.Valid(res.body), "iter %d: output must stay valid UTF-8", iter)
		if !res.truncated {
			require.Equal(t, string(original), body, "iter %d", iter)
		} else {
			before, after, found := strings.Cut(body, "…<truncated ")
			require.True(t, found, "iter %d", iter)
			require.True(t, strings.HasPrefix(string(original), before), "iter %d head not a prefix", iter)
			_, kept, ok := strings.Cut(after, " bytes>…")
			require.True(t, ok)
			if !stream {
				require.True(t, strings.HasSuffix(string(original), kept), "iter %d tail not a suffix", iter)
			}
		}
		require.Equal(t, stream && len(original) > 0, st.stream)
		releasePayloadCaptureState(st)
		require.Equal(t, int64(0), budget.Used(), "iter %d", iter)
	}
}

func TestPayloadCaptureSSECutKeepsValidUTF8(t *testing.T) {
	var budget payloadspool.Budget
	header := http.Header{"Content-Type": []string{"text/event-stream"}}
	st := acquirePayloadCaptureState(&budget, func() int64 { return 1 << 30 }, 1001)
	st.tee([]byte("data: a"+strings.Repeat("中", 200)+"\n\n"), header)
	st.tee([]byte("data: "+strings.Repeat("x", 300)+"\n\n"), header)
	st.tee([]byte("data: "+strings.Repeat("y", 300)+"\n\n"), header)
	res := st.result("text/event-stream")
	releasePayloadCaptureState(st)
	require.True(t, res.truncated)
	require.True(t, utf8.Valid(res.body), "body: %q", res.body)
	require.LessOrEqual(t, payloadspool.EscapedLen(res.body), 1001)
	require.Equal(t, int64(0), budget.Used())
}

func TestPayloadCaptureRawCutKeepsValidUTF8(t *testing.T) {
	var budget payloadspool.Budget
	header := http.Header{"Content-Type": []string{"application/json"}}
	for shift := 0; shift < 3; shift++ {
		st := acquirePayloadCaptureState(&budget, func() int64 { return 1 << 30 }, 1024)
		st.tee([]byte(strings.Repeat("a", shift)+strings.Repeat("中", 2000)), header)
		res := st.result("application/json")
		releasePayloadCaptureState(st)
		require.True(t, res.truncated)
		require.True(t, utf8.Valid(res.body), "shift %d", shift)
		require.False(t, strings.HasPrefix(string(res.body), "…<omitted binary"), "shift %d", shift)
	}
	require.Equal(t, int64(0), budget.Used())
}

func TestPayloadCaptureSSEPinnedErrorBeatsEscapedTail(t *testing.T) {
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.MaxResponseBodyBytes = 1 << 10 })
	r := newPayloadCaptureRouter(env)
	errFrame := "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n"
	stopFrame := "event: message_stop\ndata: {}\n\n"
	r.GET("/v1/stream", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		for i := 0; i < 10; i++ { // 先填满 head
			_, _ = c.Writer.WriteString(payloadCaptureSSEEvent(i))
		}
		_, _ = c.Writer.WriteString(errFrame)
		for i := 0; i < 30; i++ { // 控制字节转义 6 倍，tail 原始字节在 max/2 内但转义后远超预算
			_, _ = c.Writer.WriteString("data: " + strings.Repeat("\x01", 100) + "\n\n")
		}
		_, _ = c.Writer.WriteString(stopFrame)
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/stream", nil))
	rows := env.rows(t)
	require.Len(t, rows, 1)
	body := rowString(t, rows[0], "response_body")
	require.True(t, rowBool(t, rows[0], "response_truncated"))
	require.Contains(t, body, errFrame)
	require.True(t, strings.HasSuffix(body, stopFrame))
	require.LessOrEqual(t, payloadspool.EscapedLen([]byte(body)), 1<<10)
	require.Equal(t, int64(0), env.svc.Writer().Budget().Used())
}

func TestPayloadCaptureSSEPinnedOversizedFrameKeepsSuffix(t *testing.T) {
	var budget payloadspool.Budget
	header := http.Header{"Content-Type": []string{"text/event-stream"}}
	const maxBody = 4 << 10
	st := acquirePayloadCaptureState(&budget, func() int64 { return 1 << 30 }, maxBody)
	st.tee([]byte("data: "+strings.Repeat("h", maxBody)+"\n\n"), header) // 填满 head
	bigErr := "event: error\ndata: {\"type\":\"error\",\"message\":\"" + strings.Repeat("中", 600) + "END\"}\n\n"
	st.tee([]byte(bigErr), header)
	for i := 0; i < 40; i++ {
		st.tee([]byte(payloadCaptureSSEEvent(i)), header)
	}
	res := st.result("text/event-stream")
	releasePayloadCaptureState(st)
	body := string(res.body)
	require.True(t, utf8.ValidString(body))
	require.LessOrEqual(t, payloadspool.EscapedLen(res.body), maxBody)
	require.Contains(t, body, "END\"}\n\n", "oversized pinned frame keeps its last max/4 bytes")
	require.True(t, strings.HasSuffix(body, payloadCaptureSSEEvent(39)))
	require.Equal(t, int64(0), budget.Used())
}

func TestPayloadCaptureLargeBase64RequestBounded(t *testing.T) {
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.MaxRequestBodyBytes = 1 << 10 })
	r := newPayloadCaptureRouter(env, payloadCapturePreread())
	r.POST("/v1/images/edits", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	reqBody := `{"image":"data:image/png;base64,` + strings.Repeat("QUJD", 1<<20) + `","prompt":"p"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(httptest.NewRecorder(), req)
	rows := env.rows(t)
	require.Len(t, rows, 1)
	got := rowString(t, rows[0], "request_body")
	require.True(t, rowBool(t, rows[0], "request_truncated"))
	require.Equal(t, len(reqBody), rowInt(t, rows[0], "request_body_bytes"))
	require.LessOrEqual(t, payloadspool.EscapedLen([]byte(got)), 1<<10)
	require.True(t, strings.Contains(got, "…<truncated ") || strings.Contains(got, "…<omitted base64 "))
	require.True(t, strings.HasSuffix(got, `","prompt":"p"}`))
	require.Equal(t, int64(0), env.svc.Writer().Budget().Used())
}

// payloadCaptureLongestB64Run 返回 s 中最长的 base64 字母表连续段长度。
func payloadCaptureLongestB64Run(s string) int {
	longest, cur := 0, 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '=' || c == '-' || c == '_' {
			cur++
			longest = max(longest, cur)
			continue
		}
		cur = 0
	}
	return longest
}

func payloadCaptureB64(n int) string {
	return strings.Repeat("QUJDRA", n/6+1)[:n]
}

func TestPayloadCaptureTruncatedImageResponseRedactsBase64Tail(t *testing.T) {
	const maxBody = 64 << 10
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.MaxResponseBodyBytes = maxBody })
	r := newPayloadCaptureRouter(env)
	respBody := `{"created":1,"data":[{"b64_json":"` + payloadCaptureB64(2<<20) + `"}]}`
	r.POST("/v1/images/generations", func(c *gin.Context) {
		c.Header("Content-Type", "application/json")
		for off := 0; off < len(respBody); off += 32 << 10 { // 分块写入，环形缓冲回绕
			_, _ = c.Writer.WriteString(respBody[off:min(off+32<<10, len(respBody))])
		}
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{}`)))
	rows := env.rows(t)
	require.Len(t, rows, 1)
	body := rowString(t, rows[0], "response_body")
	require.True(t, rowBool(t, rows[0], "response_truncated"))
	require.Less(t, payloadCaptureLongestB64Run(body), 1024, "body: %.300q", body)
	require.Contains(t, body, "…<omitted base64 ")
	require.True(t, strings.HasSuffix(body, `"}]}`), "tail keeps closing structure: %.200q", body[max(0, len(body)-200):])
	require.LessOrEqual(t, payloadspool.EscapedLen([]byte(body)), maxBody)
	require.True(t, utf8.ValidString(body))
}

func TestPayloadCaptureTruncatedContiguousResponseRedactsBase64Tail(t *testing.T) {
	// 原始字节 <= max（未回绕、有连续原文）但转义后超限：尾段从 base64 串中间开始。
	const maxBody = 64 << 10
	var budget payloadspool.Budget
	header := http.Header{"Content-Type": []string{"application/json"}}
	st := acquirePayloadCaptureState(&budget, func() int64 { return 1 << 30 }, maxBody)
	respBody := `{"pad":"` + strings.Repeat(`\"`, 8<<10) + `","b64_json":"` + payloadCaptureB64(40<<10) + `"}`
	require.Less(t, len(respBody), maxBody)
	st.tee([]byte(respBody), header)
	res := st.result("application/json")
	releasePayloadCaptureState(st)
	body := string(res.body)
	require.True(t, res.truncated)
	require.Less(t, payloadCaptureLongestB64Run(body), 1024, "body tail: %.300q", body[max(0, len(body)-300):])
	require.True(t, strings.HasSuffix(body, `bytes>…"}`), "tail: %q", body[max(0, len(body)-80):])
	require.LessOrEqual(t, payloadspool.EscapedLen(res.body), maxBody)
	require.True(t, utf8.ValidString(body))
	require.Equal(t, int64(0), budget.Used())
}

func TestPayloadCaptureTruncatedSSERedactsBase64InCutEvent(t *testing.T) {
	const maxBody = 64 << 10
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.MaxResponseBodyBytes = maxBody })
	r := newPayloadCaptureRouter(env)
	bigEvent := "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"image_generation_call\",\"result\":\"" +
		payloadCaptureB64(2<<20) + "\"}}\n\n"
	r.POST("/v1/responses", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		for i := 0; i < 5; i++ {
			_, _ = c.Writer.WriteString(payloadCaptureSSEEvent(i))
		}
		for off := 0; off < len(bigEvent); off += 16 << 10 {
			_, _ = c.Writer.WriteString(bigEvent[off:min(off+16<<10, len(bigEvent))])
		}
		// 超长事件是最后一个事件：tail 只剩它被裁掉开头的后半段，从 base64 中间开始。
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{}`)))
	rows := env.rows(t)
	require.Len(t, rows, 1)
	body := rowString(t, rows[0], "response_body")
	require.True(t, rowBool(t, rows[0], "response_truncated"))
	require.Less(t, payloadCaptureLongestB64Run(body), 1024)
	require.Contains(t, body, "…<omitted base64 ")
	require.True(t, strings.HasSuffix(body, "bytes>…\"}}\n\n"), "tail: %q", body[max(0, len(body)-80):])
	require.LessOrEqual(t, payloadspool.EscapedLen([]byte(body)), maxBody)
	require.True(t, utf8.ValidString(body))
}

func TestPayloadCaptureSSEPinnedFrameRedactsBase64(t *testing.T) {
	// 超过 pinned 上限的错误帧被裁掉开头，保留部分从 base64 中间开始。
	const maxBody = 1 << 20
	var budget payloadspool.Budget
	header := http.Header{"Content-Type": []string{"text/event-stream"}}
	st := acquirePayloadCaptureState(&budget, func() int64 { return 1 << 30 }, maxBody)
	st.tee([]byte("data: "+strings.Repeat(".", maxBody/2)+"\n\n"), header) // 填满 head
	bigErr := "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"echo\":\"" +
		payloadCaptureB64(200<<10) + "\"}}\n\n"
	st.tee([]byte(bigErr), header)
	filler := "data: " + strings.Repeat(".", 4<<10) + "\n\n"
	for i := 0; i < 200; i++ { // 把错误帧挤出 tail
		st.tee([]byte(filler), header)
	}
	res := st.result("text/event-stream")
	releasePayloadCaptureState(st)
	body := string(res.body)
	require.True(t, res.truncated)
	require.Contains(t, body, "\"}}\n\n", "pinned error frame suffix kept")
	require.Less(t, payloadCaptureLongestB64Run(body), 1024)
	require.LessOrEqual(t, payloadspool.EscapedLen(res.body), maxBody)
	require.True(t, utf8.ValidString(body))
	require.Equal(t, int64(0), budget.Used())
}

func TestPayloadCaptureLargeStateNotPooled(t *testing.T) {
	var budget payloadspool.Budget
	header := http.Header{"Content-Type": []string{"application/json"}}
	st := acquirePayloadCaptureState(&budget, func() int64 { return 1 << 30 }, 4<<20)
	st.tee(bytes.Repeat([]byte("a"), 2<<20), header)
	require.Greater(t, cap(st.head), payloadCapturePoolMaxCap)
	releasePayloadCaptureState(st)
	require.Equal(t, 1<<20, payloadCapturePoolMaxCap)
	for i := 0; i < 4; i++ {
		got := acquirePayloadCaptureState(&budget, nil, 0)
		require.LessOrEqual(t, cap(got.head), payloadCapturePoolMaxCap, "oversized buffers must not return to the pool")
		releasePayloadCaptureState(got)
	}
	require.Equal(t, int64(0), budget.Used())
}

func postPayloadCaptureJSON(r *gin.Engine, body string) {
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(httptest.NewRecorder(), req)
}

func TestPayloadCapturePreserveInlineBase64UnderLimit(t *testing.T) {
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) { p.PreserveInlineBase64 = true })
	r := newPayloadCaptureRouter(env, payloadCapturePreread())
	r.POST("/v1/messages", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	b64 := strings.Repeat("QUJD", 600)
	reqBody := `{"messages":[{"content":[{"type":"image","source":{"type":"base64","data":"` + b64 +
		`"}},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + b64 + `"}}]}]}`
	postPayloadCaptureJSON(r, reqBody)
	rows := env.rows(t)
	require.Len(t, rows, 1)
	require.Equal(t, reqBody, rowString(t, rows[0], "request_body"), "未超限必须原样完整保存")
	require.False(t, rowBool(t, rows[0], "request_truncated"))
	require.Equal(t, len(reqBody), rowInt(t, rows[0], "request_body_bytes"))
}

func TestPayloadCapturePreserveInlineBase64OverLimitRedactsBeforeTruncating(t *testing.T) {
	const limit = 64 << 10
	env := newPayloadCaptureEnv(t, func(p *service.PayloadCaptureSettings) {
		p.PreserveInlineBase64 = true
		p.MaxRequestBodyBytes = limit
	})
	r := newPayloadCaptureRouter(env, payloadCapturePreread())
	r.POST("/v1/messages", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	b64 := strings.Repeat("QUJD", 64<<10) // 256KiB 图片在前
	text := strings.Repeat("hello, world ", 2000)
	reqBody := `{"image":"data:image/png;base64,` + b64 + `","text":"` + text + `"}`
	postPayloadCaptureJSON(r, reqBody)
	rows := env.rows(t)
	require.Len(t, rows, 1)
	body := rowString(t, rows[0], "request_body")
	require.True(t, rowBool(t, rows[0], "request_truncated"))
	require.Contains(t, body, "…<omitted base64 ")
	require.NotContains(t, body, b64[:2048])
	require.Contains(t, body, text, "省略图片后放得下，文本必须完整")
	require.NotContains(t, body, "…<truncated ")
	require.LessOrEqual(t, payloadspool.EscapedLen([]byte(body)), limit)
	require.Equal(t, len(reqBody), rowInt(t, rows[0], "request_body_bytes"))
}

func TestPayloadCaptureDefaultStillRedactsUnderLimit(t *testing.T) {
	env := newPayloadCaptureEnv(t, nil)
	require.False(t, env.svc.Snapshot(context.Background()).PreserveInlineBase64, "默认关闭")
	r := newPayloadCaptureRouter(env, payloadCapturePreread())
	r.POST("/v1/messages", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	b64 := strings.Repeat("QUJD", 600)
	postPayloadCaptureJSON(r, `{"image":"`+b64+`"}`)
	rows := env.rows(t)
	require.Len(t, rows, 1)
	require.NotContains(t, rowString(t, rows[0], "request_body"), b64)
	require.False(t, rowBool(t, rows[0], "request_truncated"))
}
