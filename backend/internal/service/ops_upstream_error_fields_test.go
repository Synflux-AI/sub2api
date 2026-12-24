package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stubTimedHTTPUpstream struct {
	fn func(req *http.Request) (*http.Response, error)
}

func (s *stubTimedHTTPUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return s.fn(req)
}

func (s *stubTimedHTTPUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.fn(req)
}

func TestParseOpsUpstreamErrorCodeAndType(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantCode string
		wantType string
	}{
		{
			name:     "openai insufficient_quota",
			raw:      `{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","code":"insufficient_quota"}}`,
			wantCode: "insufficient_quota",
			wantType: "insufficient_quota",
		},
		{
			name:     "openai model_not_found",
			raw:      `{"error":{"message":"model does not exist","type":"invalid_request_error","code":"model_not_found"}}`,
			wantCode: "model_not_found",
			wantType: "invalid_request_error",
		},
		{
			name:     "openai null code falls back to error.type",
			raw:      `{"error":{"message":"bad input","type":"invalid_request_error","code":null}}`,
			wantCode: "invalid_request_error",
			wantType: "invalid_request_error",
		},
		{
			name:     "anthropic overloaded_error",
			raw:      `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
			wantCode: "overloaded_error",
			wantType: "overloaded_error",
		},
		{
			name:     "anthropic rate_limit_error with explicit code",
			raw:      `{"type":"error","error":{"type":"rate_limit_error","code":"rpm_limit","message":"Too many requests"}}`,
			wantCode: "rpm_limit",
			wantType: "rate_limit_error",
		},
		{
			name:     "gemini status with ErrorInfo reason",
			raw:      `{"error":{"code":429,"message":"Quota exceeded","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED"}]}}`,
			wantCode: "RATE_LIMIT_EXCEEDED",
			wantType: "RESOURCE_EXHAUSTED",
		},
		{
			name:     "gemini status without ErrorInfo ignores numeric HTTP code",
			raw:      `{"error":{"code":429,"message":"Quota exceeded","status":"RESOURCE_EXHAUSTED"}}`,
			wantCode: "RESOURCE_EXHAUSTED",
			wantType: "RESOURCE_EXHAUSTED",
		},
		{
			name:     "gemini array wrapped error",
			raw:      `[{"error":{"code":503,"message":"Unavailable","status":"UNAVAILABLE"}}]`,
			wantCode: "UNAVAILABLE",
			wantType: "UNAVAILABLE",
		},
		{
			name:     "newapi nested json in error.message with trailing request id",
			raw:      `{"error":{"message":"{\"error\":{\"message\":\"bad key\",\"type\":\"authentication_error\",\"code\":\"invalid_api_key\"}} (request id: req-123)"}}`,
			wantCode: "invalid_api_key",
			wantType: "authentication_error",
		},
		{
			name:     "top-level code and type",
			raw:      `{"type":"error","code":"INSUFFICIENT_BALANCE","message":"balance empty"}`,
			wantCode: "INSUFFICIENT_BALANCE",
			wantType: "",
		},
		{
			name:     "numeric non-http code without type or status",
			raw:      `{"error":{"code":1001,"message":"quota exhausted"}}`,
			wantCode: "1001",
			wantType: "",
		},
		{
			name:     "aws bedrock __type with namespace",
			raw:      `{"__type":"com.amazon.bedrock#ThrottlingException","message":"Too many requests"}`,
			wantCode: "ThrottlingException",
			wantType: "ThrottlingException",
		},
		{
			name:     "oauth2 compact token error string",
			raw:      `{"error":"invalid_grant","error_description":"token expired"}`,
			wantCode: "invalid_grant",
			wantType: "",
		},
		{
			name:     "sentence error string ignored",
			raw:      `{"error":"something went wrong upstream"}`,
			wantCode: "",
			wantType: "",
		},
		{
			name:     "sse response.failed infers error type from code",
			raw:      "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"server_is_overloaded\",\"message\":\"busy\"}}}\n\n",
			wantCode: "server_is_overloaded",
			wantType: "overloaded_error",
		},
		{
			name:     "sse error frame with explicit type and code",
			raw:      "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"code\":\"rate_limit_exceeded\",\"message\":\"slow down\"}}\n\n",
			wantCode: "rate_limit_exceeded",
			wantType: "rate_limit_error",
		},
		{
			name:     "truncated json still extracts leading type and code",
			raw:      `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"` + strings.Repeat("x", 2200),
			wantCode: "context_length_exceeded",
			wantType: "invalid_request_error",
		},
		{
			name:     "unstructured json without code or type stays empty",
			raw:      `{"error":{"message":"plain failure"}}`,
			wantCode: "",
			wantType: "",
		},
		{
			name:     "newapi nested json with numeric HTTP code extracts inner code and type",
			raw:      `{"error":{"code":429,"message":"{\"error\":{\"type\":\"rate_limit_error\",\"code\":\"rate_limit_exceeded\",\"message\":\"too fast\"}} (request id: req-1)"}}`,
			wantCode: "rate_limit_exceeded",
			wantType: "rate_limit_error",
		},
		{
			name:     "http status numeric code 500 is filtered out",
			raw:      `{"error":{"code":500,"message":"Internal Server Error"}}`,
			wantCode: "",
			wantType: "",
		},
		{
			name:     "non-http numeric business code preserved alongside error.type",
			raw:      `{"error":{"code":1001,"type":"new_api_error","message":"quota"}}`,
			wantCode: "1001",
			wantType: "new_api_error",
		},
		{
			name:     "normal sse message_start and ping do not misreport error",
			raw:      "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\"}}\n\nevent: ping\ndata: {\"type\":\"ping\"}\n\n",
			wantCode: "",
			wantType: "",
		},
		{
			name:     "normal sse response.created and completed do not misreport error",
			raw:      "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\"}\n\n",
			wantCode: "",
			wantType: "",
		},
		{
			name:     "bare sse data frame with explicit error object extracts fields",
			raw:      "data: {\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n",
			wantCode: "overloaded_error",
			wantType: "overloaded_error",
		},
		{
			name:     "bare sse data frame with response.error extracts fields",
			raw:      "data: {\"response\":{\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"slow\"}}}\n\n",
			wantCode: "rate_limit_exceeded",
			wantType: "rate_limit_error",
		},
		{
			name:     "free-text error.type and error.code rejected",
			raw:      `{"error":{"type":"upstream failed unexpectedly","code":"please try again later","status":"502"}}`,
			wantCode: "",
			wantType: "",
		},
		{
			name:     "bare secret in error.code and details.reason rejected",
			raw:      `{"error":{"type":"authentication_error","code":"sk-proj-1234567890abcdef","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"AIzaSyAbcdefghijklmnopqrstuvwx"}]}}`,
			wantCode: "authentication_error",
			wantType: "authentication_error",
		},
		{
			name:     "invalid __type free text rejected",
			raw:      `{"__type":"not a valid error identifier","message":"boom"}`,
			wantCode: "",
			wantType: "",
		},
		{
			name:     "plain text error stays empty",
			raw:      "upstream connection reset by peer",
			wantCode: "",
			wantType: "",
		},
		{
			name:     "html error page stays empty",
			raw:      "<html><body>502 Bad Gateway</body></html>",
			wantCode: "",
			wantType: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotCode, gotType := parseOpsUpstreamErrorCodeAndType(tc.raw)
			require.Equal(t, tc.wantCode, gotCode)
			require.Equal(t, tc.wantType, gotType)
		})
	}
}

func TestOpsUpstreamErrorTagSanitizeAndCap(t *testing.T) {
	got := sanitizeOpsUpstreamErrorTag("  err\r\n\t?api_key=secret-value&x=1 " + strings.Repeat("a", 200))
	require.NotContains(t, got, "secret-value")
	require.NotContains(t, got, "\r")
	require.NotContains(t, got, "\n")
	require.NotContains(t, got, "\t")
	require.LessOrEqual(t, len(got), opsUpstreamErrorTagMaxLen)

	secretCases := []struct {
		raw    string
		leaked string
	}{
		{raw: "token=abc123def", leaked: "abc123def"},
		{raw: `token: "abc123def"`, leaked: "abc123def"},
		{raw: "sk-proj-1234567890abcdef", leaked: "1234567890abcdef"},
		{raw: "sk-ant-api03-1234567890abcdef", leaked: "1234567890abcdef"},
		{raw: "AIzaSyAbcdefghijklmnopqrstuvwx", leaked: "AIzaSyAbcdefghijklmnopqrstuvwx"},
		{raw: "ya29.a0ARrdaM1234567890abcdef", leaked: "a0ARrdaM1234567890abcdef"},
		{raw: "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjMifQ.abcdefghijklmnop", leaked: "eyJzdWIiOiIxMjMifQ"},
	}
	for _, tc := range secretCases {
		sanitized := sanitizeOpsUpstreamErrorTag(tc.raw)
		require.NotContains(t, sanitized, tc.leaked, "raw=%q sanitized=%q", tc.raw, sanitized)
		require.Contains(t, sanitized, upstreamSensitiveMask)
	}
	require.Empty(t, parseAmznErrorTypeHeader("not a valid header:detail"))
	require.Empty(t, parseAmznErrorTypeHeader("sk-proj-1234567890abcdef:detail"))
}

func TestOpsUpstreamAttemptSniffingAndTiming(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("timedUpstreamDo sniffs HTTP error body when detail is empty", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		upstream := &stubTimedHTTPUpstream{
			fn: func(_ *http.Request) (*http.Response, error) {
				time.Sleep(5 * time.Millisecond)
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"rate_limit_error","message":"limit hit"}}`)),
				}, nil
			},
		}
		SetOpsUpstreamModel(c, "claude-sonnet-4-5")
		SetOpsGroupID(c, 42)

		req := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/messages", nil)
		resp, err := timedUpstreamDo(c, upstream, req, "", 7, 1)
		require.NoError(t, err)
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyName:          opsProxyNameDirect,
			Platform:           PlatformAnthropic,
			AccountID:          7,
			UpstreamStatusCode: http.StatusTooManyRequests,
			Kind:               "http_error",
			Message:            "limit hit",
		})

		ev := lastOpsUpstreamEvent(t, c)
		require.Equal(t, "rate_limit_error", ev.UpstreamErrorCode)
		require.Equal(t, "rate_limit_error", ev.UpstreamErrorType)
		require.Greater(t, ev.AttemptDurationMs, int64(0))
		require.Equal(t, "claude-sonnet-4-5", ev.UpstreamModel)
		require.Equal(t, int64(42), ev.GroupID)
	})

	t.Run("timedGatewayUpstreamDoWithTLS captures X-Amzn-Errortype header", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		svc := &GatewayService{
			httpUpstream: &stubTimedHTTPUpstream{
				fn: func(_ *http.Request) (*http.Response, error) {
					time.Sleep(5 * time.Millisecond)
					h := http.Header{}
					h.Set("X-Amzn-Errortype", "ThrottlingException:http://internal.amazon.com/coral/com.amazon.bedrock/")
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Header:     h,
						Body:       io.NopCloser(strings.NewReader("throttled")),
					}, nil
				},
			},
		}

		req := httptest.NewRequest(http.MethodPost, "https://bedrock.example/invoke", nil)
		resp, err := svc.timedGatewayUpstreamDoWithTLS(c, req, "", 9, 1, nil)
		require.NoError(t, err)
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyName:          opsProxyNameDirect,
			Platform:           PlatformAnthropic,
			AccountID:          9,
			UpstreamStatusCode: http.StatusTooManyRequests,
			Kind:               "http_error",
			Message:            "throttled",
		})

		ev := lastOpsUpstreamEvent(t, c)
		require.Equal(t, "ThrottlingException", ev.UpstreamErrorCode)
		require.Equal(t, "ThrottlingException", ev.UpstreamErrorType)
		require.Greater(t, ev.AttemptDurationMs, int64(0))
	})

	t.Run("timedDoOpenAIUpstream records transport error duration", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		svc := &OpenAIGatewayService{
			httpUpstream: &stubTimedHTTPUpstream{
				fn: func(_ *http.Request) (*http.Response, error) {
					time.Sleep(5 * time.Millisecond)
					return nil, errors.New("dial tcp: connection refused")
				},
			},
		}
		account := &Account{ID: 11, Platform: PlatformOpenAI, Concurrency: 1}

		req := httptest.NewRequest(http.MethodPost, "https://openai.example/v1/responses", nil)
		_, err := svc.timedDoOpenAIUpstream(c, req, "", account)
		require.Error(t, err)

		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyName: opsProxyNameDirect,
			Platform:  PlatformOpenAI,
			AccountID: 11,
			Kind:      "request_error",
			Message:   "dial tcp: connection refused",
		})

		ev := lastOpsUpstreamEvent(t, c)
		require.Empty(t, ev.UpstreamErrorCode)
		require.Empty(t, ev.UpstreamErrorType)
		require.Greater(t, ev.AttemptDurationMs, int64(0))
	})

	t.Run("HTTP 200 SSE mid-stream failure measures elapsed attempt duration", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		upstream := &stubTimedHTTPUpstream{
			fn: func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader("data: ok\n\n")),
				}, nil
			},
		}

		req := httptest.NewRequest(http.MethodPost, "https://openai.example/v1/responses", nil)
		resp, err := timedUpstreamDo(c, upstream, req, "", 13, 1)
		require.NoError(t, err)
		_ = resp.Body.Close()
		time.Sleep(15 * time.Millisecond)

		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyName:          opsProxyNameDirect,
			Platform:           PlatformOpenAI,
			AccountID:          13,
			UpstreamStatusCode: http.StatusOK,
			Kind:               "stream_failed",
			Detail:             `{"type":"error","error":{"type":"server_error","code":"server_is_overloaded","message":"busy"}}`,
		})

		ev := lastOpsUpstreamEvent(t, c)
		require.GreaterOrEqual(t, ev.AttemptDurationMs, int64(10))
		require.Equal(t, "server_is_overloaded", ev.UpstreamErrorCode)
		require.Equal(t, "server_error", ev.UpstreamErrorType)
	})

	t.Run("ClearOpsUpstreamError prevents leaking prior attempt duration or sniffed body", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		attempt := beginOpsUpstreamAttempt(c, 21)
		resp := &http.Response{
			StatusCode: http.StatusBadGateway,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"api_error","code":"boom"}}`)),
		}
		time.Sleep(5 * time.Millisecond)
		finishOpsUpstreamAttempt(attempt, resp, nil)
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		ClearOpsUpstreamError(c)
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyName:          opsProxyNameDirect,
			Platform:           PlatformAnthropic,
			AccountID:          21,
			UpstreamStatusCode: http.StatusBadGateway,
			Kind:               "request_error",
			Message:            "new error",
		})

		ev := lastOpsUpstreamEvent(t, c)
		require.Equal(t, int64(0), ev.AttemptDurationMs)
		require.Empty(t, ev.UpstreamErrorCode)
		require.Empty(t, ev.UpstreamErrorType)
	})
}

func TestOpsUpstreamErrorFieldsGroupIDResolutionAndOverrides(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("resolves group_id from ctxkey.Group, api_key, ops_fallback_api_key, and SetOpsGroupID", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 101})
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(ctx)
		require.Equal(t, int64(101), resolveOpsAttemptGroupID(c))

		SetOpsGroupID(c, 202)
		require.Equal(t, int64(202), resolveOpsAttemptGroupID(c))

		c2, _ := gin.CreateTestContext(httptest.NewRecorder())
		gid := int64(303)
		c2.Set("api_key", &APIKey{GroupID: &gid})
		require.Equal(t, int64(303), resolveOpsAttemptGroupID(c2))

		c3, _ := gin.CreateTestContext(httptest.NewRecorder())
		c3.Set("ops_fallback_api_key", &APIKey{Group: &Group{ID: 404}})
		require.Equal(t, int64(404), resolveOpsAttemptGroupID(c3))
	})

	t.Run("explicit event fields take precedence over context values", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		SetOpsUpstreamModel(c, "ctx-model")
		SetOpsGroupID(c, 10)

		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyName:         opsProxyNameDirect,
			Platform:          PlatformOpenAI,
			AccountID:         1,
			UpstreamErrorCode: "custom_code",
			UpstreamErrorType: "custom_type",
			AttemptDurationMs: 77,
			UpstreamModel:     "explicit-model",
			GroupID:           99,
			Kind:              "http_error",
			Message:           "fail",
		})

		ev := lastOpsUpstreamEvent(t, c)
		require.Equal(t, "custom_code", ev.UpstreamErrorCode)
		require.Equal(t, "custom_type", ev.UpstreamErrorType)
		require.Equal(t, int64(77), ev.AttemptDurationMs)
		require.Equal(t, "explicit-model", ev.UpstreamModel)
		require.Equal(t, int64(99), ev.GroupID)
	})
}

func TestOpsUpstreamErrorFieldsOmitemptyAndQueueSanitize(t *testing.T) {
	// Zero-value new fields are omitted in JSON.
	raw, err := json.Marshal(OpsUpstreamErrorEvent{
		ProxyName:          opsProxyNameDirect,
		UpstreamStatusCode: 500,
		Message:            "err",
	})
	require.NoError(t, err)
	for _, key := range []string{"upstream_error_code", "upstream_error_type", "attempt_duration_ms", "upstream_model", "group_id"} {
		require.NotContains(t, string(raw), key)
	}

	// Legacy JSON without new fields parses cleanly.
	legacy := `[{"proxy_id":null,"proxy_name":"direct/no_proxy","upstream_status_code":502,"message":"bad gateway"}]`
	parsed, err := ParseOpsUpstreamErrors(legacy)
	require.NoError(t, err)
	require.Len(t, parsed, 1)
	require.Empty(t, parsed[0].UpstreamErrorCode)
	require.Equal(t, int64(0), parsed[0].AttemptDurationMs)
	normalized, err := normalizeOpsUpstreamErrorsJSON(legacy)
	require.NoError(t, err)
	require.Contains(t, normalized, `"upstream_status_code":502`)

	// Queue sanitization preserves scalar fields on events older than body window
	// while sanitizing/capping strings and clamping negatives.
	entry := &OpsInsertErrorLogInput{}
	for i := 0; i < opsUpstreamErrorsBodyWindow+2; i++ {
		entry.UpstreamErrors = append(entry.UpstreamErrors, &OpsUpstreamErrorEvent{
			AtUnixMs:           int64(i + 1),
			ProxyName:          opsProxyNameDirect,
			UpstreamStatusCode: 502,
			UpstreamErrorCode:  "code_?access_token=tok_" + strings.Repeat("c", 150),
			UpstreamErrorType:  "type\n" + strings.Repeat("t", 150),
			AttemptDurationMs:  int64(100 + i),
			UpstreamModel:      strings.Repeat("m", 150),
			GroupID:            55,
			Message:            "upstream failed",
			Detail:             `{"error":{"message":"body"}}`,
		})
	}
	entry.UpstreamErrors[0].AttemptDurationMs = -5
	entry.UpstreamErrors[0].GroupID = -9

	require.NoError(t, SanitizeOpsUpstreamErrorsForQueue(entry))
	require.NotNil(t, entry.UpstreamErrorsJSON)
	events, err := ParseOpsUpstreamErrors(*entry.UpstreamErrorsJSON)
	require.NoError(t, err)
	require.Len(t, events, opsUpstreamErrorsBodyWindow+2)

	oldest := events[0]
	require.Empty(t, oldest.Detail)
	require.NotContains(t, oldest.UpstreamErrorCode, "tok_")
	require.LessOrEqual(t, len(oldest.UpstreamErrorCode), opsUpstreamErrorTagMaxLen)
	require.NotContains(t, oldest.UpstreamErrorType, "\n")
	require.LessOrEqual(t, len(oldest.UpstreamErrorType), opsUpstreamErrorTagMaxLen)
	require.LessOrEqual(t, len(oldest.UpstreamModel), opsUpstreamErrorTagMaxLen)
	require.Equal(t, int64(0), oldest.AttemptDurationMs)
	require.Equal(t, int64(0), oldest.GroupID)

	secondOldest := events[1]
	require.Empty(t, secondOldest.Detail)
	require.Equal(t, int64(101), secondOldest.AttemptDurationMs)
	require.Equal(t, int64(55), secondOldest.GroupID)
	require.NotEmpty(t, secondOldest.UpstreamErrorCode)
	require.NotEmpty(t, secondOldest.UpstreamErrorType)
	require.NotEmpty(t, secondOldest.UpstreamModel)
}

func TestOpsUpstreamAttemptStateRestoreOnDiscardedRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	attempt1 := beginOpsUpstreamAttempt(c, 31)
	time.Sleep(8 * time.Millisecond)
	resp1 := &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","code":"bad_sig"}}`)),
	}
	d1 := finishOpsUpstreamAttempt(attempt1, resp1, nil)
	_, _ = io.ReadAll(resp1.Body)
	_ = resp1.Body.Close()

	prev := currentOpsUpstreamAttemptState(c)
	attempt2 := beginOpsUpstreamAttempt(c, 31)
	finishOpsUpstreamAttempt(attempt2, nil, errors.New("dial timeout"))
	restoreOpsUpstreamAttemptState(c, prev)

	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyName:          opsProxyNameDirect,
		Platform:           PlatformAnthropic,
		AccountID:          31,
		UpstreamStatusCode: http.StatusBadRequest,
		Kind:               "http_error",
		Message:            "signature error",
	})

	ev := lastOpsUpstreamEvent(t, c)
	require.Equal(t, "bad_sig", ev.UpstreamErrorCode)
	require.Equal(t, "invalid_request_error", ev.UpstreamErrorType)
	require.Equal(t, d1, ev.AttemptDurationMs)
}

func TestBeginOpsStreamTurnClearsAttemptState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	attempt := beginOpsUpstreamAttempt(c, 41)
	time.Sleep(5 * time.Millisecond)
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded"}}`)),
	}
	finishOpsUpstreamAttempt(attempt, resp, nil)
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	BeginOpsStreamTurn(c, 2)
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyName:          opsProxyNameDirect,
		Platform:           PlatformOpenAI,
		AccountID:          41,
		UpstreamStatusCode: http.StatusTooManyRequests,
		Kind:               "http_error",
		Message:            "turn 2 error",
	})

	ev := lastOpsUpstreamEvent(t, c)
	require.Equal(t, int64(0), ev.AttemptDurationMs)
	require.Empty(t, ev.UpstreamErrorCode)
	require.Empty(t, ev.UpstreamErrorType)
}

func TestDescribeGrokComposerImageRestoresUpstreamModelOnSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := &Account{ID: 51, Name: "grok-acc", Platform: PlatformGrok, Type: AccountTypeAPIKey, Concurrency: 1}

	t.Run("success restores prior model", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		SetOpsUpstreamModel(c, "grok-composer-1")
		svc := &OpenAIGatewayService{
			httpUpstream: &stubTimedHTTPUpstream{
				fn: func(_ *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"output":[{"type":"message","content":[{"type":"output_text","text":"a red cat"}]}]}`)),
					}, nil
				},
			},
		}
		desc, _, err := svc.describeGrokComposerImage(context.Background(), c, account, "test-token", "https://example.com/a.png", 1)
		require.NoError(t, err)
		require.Equal(t, "a red cat", desc)
		require.Equal(t, "grok-composer-1", c.GetString(OpsUpstreamModelKey))
	})

	t.Run("error keeps bridge vision model", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		SetOpsUpstreamModel(c, "grok-composer-1")
		svc := &OpenAIGatewayService{
			httpUpstream: &stubTimedHTTPUpstream{
				fn: func(_ *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"api_error","code":"bridge_fail","message":"boom"}}`)),
					}, nil
				},
			},
		}
		_, _, err := svc.describeGrokComposerImage(context.Background(), c, account, "test-token", "https://example.com/a.png", 1)
		require.Error(t, err)
		ev := lastOpsUpstreamEvent(t, c)
		require.Equal(t, grokComposerImageBridgeVisionModel, ev.UpstreamModel)
		require.Equal(t, "bridge_fail", ev.UpstreamErrorCode)
	})
}

func TestForwardGrokVoiceSetsModelAndRecordsAttemptError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/audio/speech", nil)
	account := &Account{
		ID:          61,
		Name:        "grok-voice",
		Platform:    PlatformGrok,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "test-key"},
	}
	svc := &OpenAIGatewayService{
		httpUpstream: &stubTimedHTTPUpstream{
			fn: func(_ *http.Request) (*http.Response, error) {
				time.Sleep(5 * time.Millisecond)
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"rate_limit_error","message":"slow down"}}`)),
				}, nil
			},
		},
	}

	_, err := svc.ForwardGrokVoice(context.Background(), c, account, "tts", []byte(`{"input":"hi"}`), "application/json")
	require.Error(t, err)
	require.Equal(t, "tts", c.GetString(OpsUpstreamModelKey))
	ev := lastOpsUpstreamEvent(t, c)
	require.Equal(t, "tts", ev.UpstreamModel)
	require.Equal(t, "rate_limit_error", ev.UpstreamErrorCode)
	require.Equal(t, "rate_limit_error", ev.UpstreamErrorType)
	require.Greater(t, ev.AttemptDurationMs, int64(0))
}
