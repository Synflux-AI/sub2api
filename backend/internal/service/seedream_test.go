//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"syscall"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func seedreamTestAccount() *Account {
	return &Account{ID: 21, Platform: PlatformVolcengine, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_key": "ark-secret", "base_url": "https://upstream.example.com",
		"model_mapping": map[string]any{"seedream-public": "ep-seedream-upstream"},
	}}
}

// seedreamErrUpstream 返回传输错误，wrote=true 时先触发 WroteRequest 回调模拟请求已写出。
type seedreamErrUpstream struct {
	err   error
	wrote bool
}

func (s *seedreamErrUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if s.wrote {
		if trace := httptrace.ContextClientTrace(req.Context()); trace != nil && trace.WroteRequest != nil {
			trace.WroteRequest(httptrace.WroteRequestInfo{})
		}
	}
	return nil, s.err
}

func (s *seedreamErrUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, accountConcurrency)
}

func TestCountSeedreamReferenceImages(t *testing.T) {
	cases := map[string]int{
		`{"model":"m","prompt":"p","image":"https://a.example/x.png"}`:          1,
		`{"model":"m","prompt":"p","image":["https://a.example/1","b64",""]}`:   2,
		`{"model":"m","prompt":"p","image":null}`:                               0,
		`{"model":"m","prompt":"p","image":""}`:                                 0,
		`{"model":"m","prompt":"p"}`:                                            0,
		`{"model":"m","prompt":"p","image":["  ",123,{"url":"x"}]}`:             0,
		`{"model":"m","prompt":"p","image":["data:image/png;base64,AAAA","u"]}`: 2,
	}
	for body, want := range cases {
		info, err := ParseSeedreamRequest([]byte(body))
		require.NoError(t, err, body)
		require.Equal(t, want, info.ReferenceCount, body)
	}
}

func TestParseSeedreamRequest_LayerFlagsAndValidation(t *testing.T) {
	info, err := ParseSeedreamRequest([]byte(`{"model":"m","prompt":"p","size":"2K","layer_decomposition":true,"layer_decomposition_options":{"max_images":10,"text_recognition":true}}`))
	require.NoError(t, err)
	require.True(t, info.Layer)
	require.True(t, info.TextRecognition)
	require.Equal(t, "2K", info.Size)

	info, err = ParseSeedreamRequest([]byte(`{"model":"m","prompt":"p","stream":false}`))
	require.NoError(t, err)
	require.False(t, info.Layer)
	require.False(t, info.TextRecognition)

	for _, body := range []string{`{`, `[]`, `{"prompt":"p"}`, `{"model":"","prompt":"p"}`, `{"model":1,"prompt":"p"}`, `{"model":"m"}`, `{"model":"m","prompt":"p","stream":true}`} {
		_, err := ParseSeedreamRequest([]byte(body))
		require.Error(t, err, body)
	}
}

func TestSeedreamRequestedPixels(t *testing.T) {
	cases := []struct {
		size string
		px   int64
		ok   bool
	}{
		{"1K", 1024 * 1024, true},
		{"1.5k", 1536 * 1536, true},
		{"2K", 2048 * 2048, true},
		{"3K", 3072 * 3072, true},
		{"4K", 4096 * 4096, true},
		{"4k", 4096 * 4096, true},
		{"2048x1152", 2048 * 1152, true},
		{"3840x2160", 3840 * 2160, true},
		{"8K", 0, false},
		{"", 0, false},
		{"axb", 0, false},
		{"0x100", 0, false},
	}
	for _, tc := range cases {
		px, ok := SeedreamRequestedPixels(tc.size)
		require.Equal(t, tc.ok, ok, tc.size)
		require.Equal(t, tc.px, px, tc.size)
	}
}

func TestParseSeedreamResponseOutputs_SkipsErrorItems(t *testing.T) {
	body := []byte(`{"data":[{"url":"https://cdn.example/1.png","size":"2048x2048"},{"error":{"code":"x"}},{"b64_json":"AAAA","size":"1024x1024"}]}`)
	outputs, source := ParseSeedreamResponseOutputs(body, false, "")
	require.Equal(t, []SeedreamOutputImage{{Width: 2048, Height: 2048}, {Width: 1024, Height: 1024}}, outputs)
	require.Equal(t, ImageSizeSourceOutput, source)

	outputs, source = ParseSeedreamResponseOutputs([]byte(`{"data":[{"error":{}}]}`), false, "2K")
	require.Empty(t, outputs)
	require.Empty(t, source)
	outputs, _ = ParseSeedreamResponseOutputs([]byte(`not json`), false, "2K")
	require.Empty(t, outputs)
}

func TestParseSeedreamResponseOutputs_SizeFallbackOrder(t *testing.T) {
	outputs, source := ParseSeedreamResponseOutputs([]byte(`{"data":[{"url":"u"}]}`), true, "1K")
	require.Equal(t, []SeedreamOutputImage{{Pixels: 1024 * 1024, Layer: true}}, outputs)
	require.Equal(t, ImageSizeSourceInput, source)

	outputs, source = ParseSeedreamResponseOutputs([]byte(`{"data":[{"url":"u"}]}`), false, "4K")
	require.Equal(t, []SeedreamOutputImage{{Pixels: 4096 * 4096}}, outputs)
	require.Equal(t, ImageSizeSourceInput, source)

	outputs, source = ParseSeedreamResponseOutputs([]byte(`{"data":[{"url":"u","size":"2048x2048"},{"url":"v"}]}`), false, "")
	require.Equal(t, []SeedreamOutputImage{{Width: 2048, Height: 2048}, {Pixels: SeedreamDefaultPixels}}, outputs)
	require.Equal(t, ImageSizeSourceDefault, source)
}

func TestBuildSeedreamURL(t *testing.T) {
	for _, base := range []string{"https://upstream.example.com", "https://upstream.example.com/proxy/api/v3/", "https://upstream.example.com/v3"} {
		url := buildSeedreamURL(base)
		require.True(t, strings.HasSuffix(url, "/images/generations"), url)
		require.NotContains(t, url, "/v3/api/v3")
	}
	require.Equal(t, "https://upstream.example.com/api/v3/images/generations", buildSeedreamURL("https://upstream.example.com/"))
}

func TestForwardSeedream_RewritesModelBothWaysAndPassesIdempotencyKey(t *testing.T) {
	body := []byte(`{"model":"seedream-public","prompt":"a cat","image":["https://a.example/1.png","https://a.example/2.png"],"size":"2K","watermark":false,"layer_decomposition_options":{"max_images":5},"future_field":{"keep":true}}`)
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"model":"ep-seedream-upstream","created":1,"data":[{"url":"https://cdn.example/1.png","size":"2048x2048"}],"usage":{"generated_images":1}}`)}
	upstream.response.Header.Set("X-Request-Id", "req-upstream-1")
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	c, w := grokMediaContentTestContext(http.MethodPost, "/api/v3/images/generations", map[string]string{"Idempotency-Key": "idem-1"})

	result, err := svc.ForwardSeedream(context.Background(), c, seedreamTestAccount(), body, "seedream-public")
	require.NoError(t, err)
	require.Equal(t, "https://upstream.example.com/api/v3/images/generations", upstream.request.URL.String())
	require.Equal(t, "Bearer ark-secret", upstream.request.Header.Get("Authorization"))
	require.Equal(t, "idem-1", upstream.request.Header.Get("Idempotency-Key"))
	forwarded, err := io.ReadAll(upstream.request.Body)
	require.NoError(t, err)
	require.Equal(t, "ep-seedream-upstream", gjson.GetBytes(forwarded, "model").String())
	for _, field := range []string{"prompt", "image", "size", "watermark", "layer_decomposition_options", "future_field"} {
		require.Equal(t, gjson.GetBytes(body, field).Raw, gjson.GetBytes(forwarded, field).Raw, field)
	}

	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "seedream-public", gjson.Get(w.Body.String(), "model").String())
	require.Equal(t, "https://cdn.example/1.png", gjson.Get(w.Body.String(), "data.0.url").String())
	require.Equal(t, 1, result.ImageCount)
	require.Equal(t, "seedream-public", result.BillingModel)
	require.Equal(t, "ep-seedream-upstream", result.UpstreamModel)
	require.NotNil(t, result.Seedream)
	require.Equal(t, 2, result.Seedream.ReferenceCount)
	require.Equal(t, []SeedreamOutputImage{{Width: 2048, Height: 2048}}, result.Seedream.Outputs)
	require.Equal(t, ImageSizeSourceOutput, result.Seedream.SizeSource)
}

func TestForwardSeedream_NoImagesStillWritesResponse(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"data":[{"error":{"code":"OutputImageSensitiveContentDetected"}}]}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	c, w := grokMediaContentTestContext(http.MethodPost, "/api/v3/images/generations", nil)
	result, err := svc.ForwardSeedream(context.Background(), c, seedreamTestAccount(), []byte(`{"model":"seedream-public","prompt":"p","image":"u"}`), "")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code)
	require.Zero(t, result.ImageCount)
	require.Empty(t, result.Seedream.Outputs)
}

func TestSeedreamFailoverMatrix(t *testing.T) {
	statusCases := []struct {
		status   int
		failover bool
	}{
		{http.StatusUnauthorized, true},
		{http.StatusForbidden, true},
		{http.StatusTooManyRequests, true},
		{http.StatusBadRequest, false},
		{http.StatusRequestEntityTooLarge, false},
		{http.StatusInternalServerError, false},
		{http.StatusServiceUnavailable, false},
	}
	for _, tc := range statusCases {
		upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"error":{"code":"Upstream","message":"m"}}`)}
		upstream.response.StatusCode = tc.status
		svc := &OpenAIGatewayService{httpUpstream: upstream}
		c, w := grokMediaContentTestContext(http.MethodPost, "/api/v3/images/generations", nil)
		_, err := svc.ForwardSeedream(context.Background(), c, seedreamTestAccount(), []byte(`{"model":"seedream-public","prompt":"p"}`), "")
		require.Error(t, err)
		var failoverErr *UpstreamFailoverError
		require.Equal(t, tc.failover, errors.As(err, &failoverErr), tc.status)
		if tc.failover {
			require.Equal(t, tc.status, failoverErr.StatusCode)
			require.False(t, c.Writer.Written(), "failover must not write the client response")
			continue
		}
		require.Equal(t, tc.status, w.Code)
		require.Contains(t, w.Body.String(), "Upstream")
	}

	transportCases := []struct {
		name     string
		err      error
		wrote    bool
		failover bool
	}{
		{"connect refused before write", syscall.ECONNREFUSED, false, true},
		{"tls handshake before write", errors.New("tls: handshake failure"), false, true},
		{"timeout after write", errors.New("net/http: timeout awaiting response headers"), true, false},
		{"reset after write", errors.New("read: connection reset by peer"), true, false},
	}
	for _, tc := range transportCases {
		svc := &OpenAIGatewayService{httpUpstream: &seedreamErrUpstream{err: tc.err, wrote: tc.wrote}}
		c, _ := grokMediaContentTestContext(http.MethodPost, "/api/v3/images/generations", nil)
		_, err := svc.ForwardSeedream(context.Background(), c, seedreamTestAccount(), []byte(`{"model":"seedream-public","prompt":"p"}`), "")
		require.Error(t, err, tc.name)
		var failoverErr *UpstreamFailoverError
		require.Equal(t, tc.failover, errors.As(err, &failoverErr), tc.name)
		require.False(t, c.Writer.Written(), tc.name)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc := &OpenAIGatewayService{httpUpstream: &seedreamErrUpstream{err: context.Canceled}}
	c, _ := grokMediaContentTestContext(http.MethodPost, "/api/v3/images/generations", nil)
	_, err := svc.ForwardSeedream(ctx, c, seedreamTestAccount(), []byte(`{"model":"seedream-public","prompt":"p"}`), "")
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr), "client cancel must not fail over")
}

func TestForwardSeedream_RejectsNonVolcengineAccount(t *testing.T) {
	account := seedreamTestAccount()
	account.Platform = PlatformOpenAI
	svc := &OpenAIGatewayService{httpUpstream: &grokMediaContentUpstreamStub{}}
	c, _ := grokMediaContentTestContext(http.MethodPost, "/api/v3/images/generations", nil)
	_, err := svc.ForwardSeedream(context.Background(), c, account, []byte(`{"model":"m","prompt":"p"}`), "")
	require.Error(t, err)
}
