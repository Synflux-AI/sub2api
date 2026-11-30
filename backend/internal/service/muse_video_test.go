//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// museVideoTestCache 是内存版 GatewayCache，只实现视频任务映射 / 绑定 / 计费抢占用到的方法。
type museVideoTestCache struct {
	GatewayCache
	mu       sync.Mutex
	sessions map[string]int64
	pending  map[string][]byte
	claims   map[string]bool
	failSet  bool
}

func newMuseVideoTestCache() *museVideoTestCache {
	return &museVideoTestCache{sessions: map[string]int64{}, pending: map[string][]byte{}, claims: map[string]bool{}}
}

func (m *museVideoTestCache) SetSessionAccountID(_ context.Context, _ int64, key string, accountID int64, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[key] = accountID
	return nil
}

func (m *museVideoTestCache) GetSessionAccountID(_ context.Context, _ int64, key string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[key], nil
}

func (m *museVideoTestCache) SetGrokVideoPendingBilling(_ context.Context, key string, payload []byte, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failSet {
		return errors.New("cache unavailable")
	}
	m.pending[key] = payload
	return nil
}

func (m *museVideoTestCache) GetGrokVideoPendingBilling(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pending[key], nil
}

func (m *museVideoTestCache) ClaimGrokVideoBilled(_ context.Context, key string, _ time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.claims[key] {
		return false, nil
	}
	m.claims[key] = true
	return true, nil
}

func (m *museVideoTestCache) ReleaseGrokVideoBilled(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.claims, key)
	return nil
}

// museVideoErrUpstream 在首次调用时返回传输错误。
type museVideoErrUpstream struct {
	err      error
	requests int
}

func (u *museVideoErrUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	u.requests++
	return nil, u.err
}

func (u *museVideoErrUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func museVideoTestAccount() *Account {
	return &Account{
		ID: 21, Name: "video-a", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":             "video-secret",
			"base_url":            "https://upstream.example.com",
			"openai_capabilities": []string{"muse_video"},
			"model_mapping":       map[string]any{"video-model": "upstream-video-model"},
		},
	}
}

func museVideoTestOwner() VideoTaskOwner {
	groupID := int64(5)
	return VideoTaskOwner{GroupID: &groupID, UserID: 7, APIKeyID: 8, OriginalModel: "video-model"}
}

func museVideoResponse(status int, body string) *http.Response {
	resp := grokMediaContentStatusResponse(body)
	resp.StatusCode = status
	return resp
}

func TestParseMuseVideoRequestAliasesAndValidation(t *testing.T) {
	req, err := ParseMuseVideoRequest([]byte(`{"model":"video-model","prompt":"waves","seconds":"12","ratio":"16:9","size":"1920x1080",
		"images":["https://example.com/a.png",{"url":"https://example.com/b.png"}],"videos":{"video_url":{"url":"https://example.com/v.mp4"}},
		"first_image_url":"https://example.com/first.png","lastImageUrl":{"image_url":"https://example.com/last.png"}}`))
	require.NoError(t, err)
	require.Equal(t, "video-model", req.Model)
	require.Equal(t, 12, req.DurationSeconds)
	require.Equal(t, VideoBillingResolution1080P, req.Resolution)
	require.Equal(t, []string{"https://example.com/a.png", "https://example.com/b.png"}, req.ReferenceImages)
	require.Equal(t, []string{"https://example.com/v.mp4"}, req.ReferenceVideos)
	require.Equal(t, "https://example.com/first.png", req.InputReference)
	require.Equal(t, "https://example.com/last.png", req.LastFrame)

	info := req.RequestInfo()
	require.Equal(t, 12, info.DurationSeconds)
	require.Contains(t, string(info.ModerationBody()), "waves")
	require.Contains(t, string(info.ModerationBody()), "https://example.com/first.png")

	defaults, err := ParseMuseVideoRequest([]byte(`{"model":"video-model","prompt":"waves","duration":0}`))
	require.NoError(t, err)
	require.Zero(t, defaults.DurationSeconds)
	require.Equal(t, openAIVideosDefaultDefaultDuration, defaults.RequestInfo().DurationSeconds)
	require.Equal(t, VideoBillingResolution720P, defaults.RequestInfo().Resolution)

	for name, body := range map[string]string{
		"not object":     `[]`,
		"missing model":  `{"prompt":"waves"}`,
		"missing prompt": `{"model":"video-model"}`,
		"auto duration":  `{"model":"video-model","prompt":"waves","duration":"auto"}`,
		"fractional":     `{"model":"video-model","prompt":"waves","duration":2.5}`,
		"negative":       `{"model":"video-model","prompt":"waves","duration":-1}`,
		"batch":          `{"model":"video-model","prompt":"waves","n":2}`,
		"bad resolution": `{"model":"video-model","prompt":"waves","resolution":"4k"}`,
		"bad media":      `{"model":"video-model","prompt":"waves","reference_images":[{}]}`,
		"two frames":     `{"model":"video-model","prompt":"waves","input_reference":["https://a.example/1.png","https://a.example/2.png"]}`,
	} {
		_, err := ParseMuseVideoRequest([]byte(body))
		require.Error(t, err, name)
	}
}

func TestMuseVideoTaskIDs(t *testing.T) {
	id := NewMuseVideoTaskID()
	require.True(t, IsMuseVideoTaskID(id))
	require.NotEqual(t, id, NewMuseVideoTaskID())
	for _, bad := range []string{"", "vid_", "request-123", "vid_../x", "vid_a/b"} {
		require.False(t, IsMuseVideoTaskID(bad), bad)
	}
	a := MuseVideoTaskIDForIdempotencyKey(7, 8, "key-1")
	require.Equal(t, a, MuseVideoTaskIDForIdempotencyKey(7, 8, "key-1"))
	require.NotEqual(t, a, MuseVideoTaskIDForIdempotencyKey(7, 9, "key-1"), "same key from another API key must not collide")
	require.True(t, IsMuseVideoTaskID(a))
	require.Error(t, ValidateMuseVideoIdempotencyKey(strings.Repeat("k", 256)))
}

func TestMuseVideoBillingSeconds(t *testing.T) {
	for _, tc := range []struct {
		actual         float64
		requested, max int
		want           int
	}{
		{actual: 7.2, requested: 10, max: 60, want: 8}, // 实际秒数向上取整
		{actual: 12, requested: 10, max: 60, want: 10}, // 以请求时长封顶
		{actual: 0, requested: 30, max: 60, want: 30},  // 无实际秒数按请求时长
		{actual: 45, requested: 45, max: 60, want: 45}, // 不受 Grok 15 秒上限影响
		{actual: 90, requested: 0, max: 60, want: 60},  // 以模型上限封顶
		{actual: 6.0000001, requested: 6, max: 60, want: 6},
	} {
		require.Equal(t, tc.want, MuseVideoBillingSeconds(tc.actual, tc.requested, tc.max), "%+v", tc)
	}
	require.Equal(t, 15, NormalizeVideoBillingDurationSecondsWithMax(40, 0), "legacy Grok cap unchanged")
	require.Equal(t, 40, NormalizeVideoBillingDurationSecondsWithMax(40, 60))
}

func TestCalculateVideoCostWithMaxDurationBillsLongVideos(t *testing.T) {
	svc := &BillingService{}
	price := 0.1
	cfg := &VideoPriceConfig{ModelPrices: map[string]map[string]float64{"video-model": {"720p": price}}}
	long := svc.CalculateVideoCostWithMaxDuration("video-model", "720p", 1, 40, 60, cfg, 1)
	require.InDelta(t, 4.0, long.ActualCost, 1e-9)
	legacy := svc.CalculateVideoCost("video-model", "720p", 1, 40, cfg, 1)
	require.InDelta(t, 1.5, legacy.ActualCost, 1e-9, "callers without a model limit keep the 15s cap")
}

func TestMuseVideoCapabilityRequiresExplicitOptIn(t *testing.T) {
	a := museVideoTestAccount()
	require.True(t, a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityMuseVideo))
	delete(a.Credentials, "openai_capabilities")
	require.False(t, a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityMuseVideo), "unconfigured capability set must not enable video")
	a = museVideoTestAccount()
	delete(a.Credentials, "base_url")
	require.False(t, a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityMuseVideo))
	a = museVideoTestAccount()
	a.Type = AccountTypeOAuth
	require.False(t, a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityMuseVideo))
}

func TestMuseVideoCreatePassesBodyThrough(t *testing.T) {
	cache := newMuseVideoTestCache()
	upstream := &grokMediaContentUpstreamStub{response: museVideoResponse(http.StatusAccepted, `{"id":"up-task-1","status":"queued"}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream, cache: cache}
	c, w := grokMediaContentTestContext(http.MethodPost, "/v1/videos", map[string]string{"Idempotency-Key": "client-key"})
	taskID := MuseVideoTaskIDForIdempotencyKey(7, 8, "client-key")
	// 未配置映射：别名归一为标准字段后发出；素材格式与未知字段原样转发。
	body := []byte(`{"model":"video-model","prompt":"waves","duration":20,"ratio":"9:16","resolution":"1080p",
		"image":"data:image/png;base64,AAAA","reference_images":["https://example.com/a.png"],
		"last_frame":"https://example.com/last.png","future_field":{"keep":true}}`)

	result, err := svc.ForwardMuseVideo(context.Background(), c, museVideoTestAccount(), MuseVideoEndpointCreate, museVideoTestOwner(), taskID, body)
	require.NoError(t, err)
	require.Equal(t, taskID, result.ResponseID)
	require.Zero(t, result.VideoCount, "create must not bill")

	require.Equal(t, "https://upstream.example.com/v1/videos", upstream.request.URL.String())
	require.Equal(t, "Bearer video-secret", upstream.request.Header.Get("Authorization"))
	idem := upstream.request.Header.Get("Idempotency-Key")
	require.NotEmpty(t, idem)
	require.NotEqual(t, "client-key", idem, "client key must be namespaced before reaching the upstream")
	forwarded, err := io.ReadAll(upstream.request.Body)
	require.NoError(t, err)
	require.Equal(t, "upstream-video-model", gjson.GetBytes(forwarded, "model").String())
	for _, field := range []string{"prompt", "duration", "resolution", "reference_images", "last_frame", "future_field"} {
		require.Equal(t, gjson.GetBytes(body, field).Raw, gjson.GetBytes(forwarded, field).Raw, field)
	}
	require.Equal(t, "9:16", gjson.GetBytes(forwarded, "aspect_ratio").String(), "alias ratio is normalized to aspect_ratio")
	require.Equal(t, "data:image/png;base64,AAAA", gjson.GetBytes(forwarded, "input_reference").String(), "alias image is normalized to input_reference")
	require.False(t, gjson.GetBytes(forwarded, "ratio").Exists())
	require.False(t, gjson.GetBytes(forwarded, "image").Exists())

	require.Equal(t, http.StatusOK, w.Code)
	out := w.Body.Bytes()
	require.Equal(t, taskID, gjson.GetBytes(out, "id").String())
	require.Equal(t, "video-model", gjson.GetBytes(out, "model").String())
	require.Equal(t, "queued", gjson.GetBytes(out, "status").String())
	require.Equal(t, "20", gjson.GetBytes(out, "seconds").String())
	require.NotContains(t, w.Body.String(), "up-task-1", "upstream task ID must stay internal")

	pending, err := svc.LoadGrokVideoPendingBilling(context.Background(), taskID, 7, 8)
	require.NoError(t, err)
	require.NotNil(t, pending)
	require.Equal(t, "up-task-1", pending.UpstreamTaskID)
	require.Equal(t, int64(21), pending.AccountID)
	require.Equal(t, 20, pending.VideoDurationSeconds, "must not be truncated to 15s")
	require.Equal(t, 60, pending.VideoDurationMaxSeconds)
	require.Equal(t, VideoBillingResolution1080P, pending.VideoResolution)
	bound, err := svc.ResolveGrokMediaVideoRequestAccount(context.Background(), museVideoTestOwner().GroupID, taskID, 7, 8)
	require.NoError(t, err)
	require.Equal(t, int64(21), bound)
}

func TestMuseVideoCreateDefaults(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: museVideoResponse(http.StatusOK, `{"id":"up-task-2","status":"queued"}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
	c, _ := grokMediaContentTestContext(http.MethodPost, "/v1/videos", nil)
	taskID := NewMuseVideoTaskID()

	_, err := svc.ForwardMuseVideo(context.Background(), c, museVideoTestAccount(), MuseVideoEndpointCreate, museVideoTestOwner(), taskID, []byte(`{"model":"video-model","prompt":"waves"}`))
	require.NoError(t, err)
	require.Equal(t, taskID, upstream.request.Header.Get("Idempotency-Key"), "gateway generates an idempotency key when the client sends none")
	forwarded, err := io.ReadAll(upstream.request.Body)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(forwarded, "duration").Exists(), "omitted duration is left to the upstream default")

	pending, err := svc.LoadGrokVideoPendingBilling(context.Background(), taskID, 7, 8)
	require.NoError(t, err)
	require.Equal(t, 6, pending.VideoDurationSeconds)
	require.Equal(t, VideoBillingResolution720P, pending.VideoResolution)
}

func TestMuseVideoCreateDurationLimitFromAccount(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{}
	svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
	c, _ := grokMediaContentTestContext(http.MethodPost, "/v1/videos", nil)
	_, err := svc.ForwardMuseVideo(context.Background(), c, museVideoTestAccount(), MuseVideoEndpointCreate, museVideoTestOwner(), NewMuseVideoTaskID(), []byte(`{"model":"video-model","prompt":"waves","duration":61}`))
	var validation *GrokMediaInputValidationError
	require.ErrorAs(t, err, &validation)
	require.Empty(t, upstream.requests)

	account := museVideoTestAccount()
	account.Extra = map[string]any{VideoMaxDurationExtraKey: 90}
	upstream = &grokMediaContentUpstreamStub{response: museVideoResponse(http.StatusOK, `{"id":"up-task-4"}`)}
	svc = &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
	c, _ = grokMediaContentTestContext(http.MethodPost, "/v1/videos", nil)
	_, err = svc.ForwardMuseVideo(context.Background(), c, account, MuseVideoEndpointCreate, museVideoTestOwner(), NewMuseVideoTaskID(), []byte(`{"model":"video-model","prompt":"waves","duration":75}`))
	require.NoError(t, err)
}

func TestMuseVideoCreatePassesUpstreamRejectionThrough(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: museVideoResponse(http.StatusBadRequest, `{"error":{"code":"invalid_reference","message":"reference_images must be https URLs"}}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
	c, w := grokMediaContentTestContext(http.MethodPost, "/v1/videos", nil)
	_, err := svc.ForwardMuseVideo(context.Background(), c, museVideoTestAccount(), MuseVideoEndpointCreate, museVideoTestOwner(), NewMuseVideoTaskID(),
		[]byte(`{"model":"video-model","prompt":"waves","reference_images":["data:image/png;base64,AAAA"]}`))
	require.NoError(t, err)
	require.Len(t, upstream.requests, 1, "media format is not checked locally")
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Equal(t, "invalid_reference", gjson.Get(w.Body.String(), "error.code").String())
	require.Equal(t, "reference_images must be https URLs", gjson.Get(w.Body.String(), "error.message").String())
}

func TestMuseVideoCreateErrorClassification(t *testing.T) {
	body := []byte(`{"model":"video-model","prompt":"waves"}`)
	run := func(t *testing.T, upstream HTTPUpstream) (*OpenAIForwardResult, error, int, string) {
		svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
		c, w := grokMediaContentTestContext(http.MethodPost, "/v1/videos", nil)
		result, err := svc.ForwardMuseVideo(context.Background(), c, museVideoTestAccount(), MuseVideoEndpointCreate, museVideoTestOwner(), NewMuseVideoTaskID(), body)
		return result, err, w.Code, w.Body.String()
	}

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		_, err, _, _ := run(t, &grokMediaContentUpstreamStub{response: museVideoResponse(status, `{"error":{"message":"busy"}}`)})
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover, "status %d must be retried on another account", status)
		require.True(t, failover.ShouldRetryNextAccount())
	}

	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusGatewayTimeout} {
		_, err, code, out := run(t, &grokMediaContentUpstreamStub{response: museVideoResponse(status, `{"error":{"message":"boom"}}`)})
		var failover *UpstreamFailoverError
		require.False(t, errors.As(err, &failover), "status %d is ambiguous and must not switch accounts", status)
		require.Equal(t, http.StatusBadGateway, code)
		require.Equal(t, "video_task_outcome_unknown", gjson.Get(out, "error.code").String())
	}

	_, err, code, out := run(t, &grokMediaContentUpstreamStub{response: museVideoResponse(http.StatusAccepted, `{"error":{"code":"task_outcome_unknown"}}`)})
	require.Error(t, err, "accepted without a task ID is ambiguous")
	require.Equal(t, http.StatusBadGateway, code)
	require.Contains(t, out, "video_task_outcome_unknown")

	result, err, code, out := run(t, &grokMediaContentUpstreamStub{response: museVideoResponse(http.StatusBadRequest, `{"error":{"code":"invalid_prompt","message":"prompt rejected"}}`)})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, "prompt rejected", gjson.Get(out, "error.message").String())

	timeout := &museVideoErrUpstream{err: context.DeadlineExceeded}
	_, err, code, out = run(t, timeout)
	var failover *UpstreamFailoverError
	require.False(t, errors.As(err, &failover), "timeouts must not switch accounts")
	require.Equal(t, http.StatusBadGateway, code)
	require.Contains(t, out, "video_task_outcome_unknown")

	refused := &museVideoErrUpstream{err: syscall.ECONNREFUSED}
	_, err, _, _ = run(t, refused)
	require.ErrorAs(t, err, &failover, "connection refused never reached the upstream and may switch accounts")
}

func TestMuseVideoCreateFailsClosedWhenTaskCannotBeTracked(t *testing.T) {
	cache := newMuseVideoTestCache()
	cache.failSet = true
	upstream := &grokMediaContentUpstreamStub{response: museVideoResponse(http.StatusOK, `{"id":"up-task-3"}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream, cache: cache}
	c, w := grokMediaContentTestContext(http.MethodPost, "/v1/videos", nil)
	_, err := svc.ForwardMuseVideo(context.Background(), c, museVideoTestAccount(), MuseVideoEndpointCreate, museVideoTestOwner(), NewMuseVideoTaskID(), []byte(`{"model":"video-model","prompt":"waves"}`))
	require.Error(t, err)
	require.Equal(t, http.StatusBadGateway, w.Code)
	require.Equal(t, "video_task_tracking_failed", gjson.Get(w.Body.String(), "error.code").String())
}

func museVideoSeedTask(t *testing.T, svc *OpenAIGatewayService, taskID string, requested int) {
	t.Helper()
	require.NoError(t, svc.StoreGrokVideoPendingBilling(context.Background(), taskID, 7, 8, GrokVideoPendingBilling{
		Provider: museVideoProvider, Model: "video-model", BillingModel: "video-model", UpstreamModel: "upstream-video-model",
		OriginalModel: "video-model", VideoResolution: "720p", VideoDurationSeconds: requested, VideoDurationMaxSeconds: 60,
		UpstreamTaskID: "up-task-9", AccountID: 21, CreatedAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano),
	}))
}

func TestMuseVideoStatusNormalizesAndBillsActualSeconds(t *testing.T) {
	for _, tc := range []struct {
		name, body               string
		requested                int
		wantStatus               string
		wantVideoCount, wantSecs int
		wantErrCode              string
	}{
		{name: "queued", body: `{"id":"up-task-9","status":"pending"}`, requested: 10, wantStatus: "queued"},
		{name: "running", body: `{"id":"up-task-9","status":"processing","progress":40}`, requested: 10, wantStatus: "in_progress"},
		{name: "completed seconds string", body: `{"id":"up-task-9","status":"completed","seconds":"7.2","url":"https://cdn.upstream.example.com/v.mp4"}`, requested: 10, wantStatus: "completed", wantVideoCount: 1, wantSecs: 8},
		{name: "completed beyond grok cap", body: `{"id":"up-task-9","status":"succeeded","video":{"duration":30,"url":"https://cdn.upstream.example.com/v.mp4"}}`, requested: 30, wantStatus: "completed", wantVideoCount: 1, wantSecs: 30},
		{name: "completed no seconds", body: `{"id":"up-task-9","status":"completed"}`, requested: 12, wantStatus: "completed", wantVideoCount: 1, wantSecs: 12},
		{name: "not generated", body: `{"id":"up-task-9","status":"failed","error":{"code":"video_not_generated","message":"nothing produced"}}`, requested: 10, wantStatus: "failed", wantErrCode: "video_not_generated"},
		{name: "outcome unknown", body: `{"id":"up-task-9","status":"failed","failure_reason":"task_outcome_unknown"}`, requested: 10, wantStatus: "failed", wantErrCode: "task_outcome_unknown"},
		{name: "generic failure", body: `{"id":"up-task-9","status":"failed","text":"blocked"}`, requested: 10, wantStatus: "failed", wantErrCode: "video_generation_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &grokMediaContentUpstreamStub{response: museVideoResponse(http.StatusOK, tc.body)}
			svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
			taskID := NewMuseVideoTaskID()
			museVideoSeedTask(t, svc, taskID, tc.requested)
			c, w := grokMediaContentTestContext(http.MethodGet, "/v1/videos/"+taskID, nil)

			result, err := svc.ForwardMuseVideo(context.Background(), c, museVideoTestAccount(), MuseVideoEndpointStatus, museVideoTestOwner(), taskID, nil)
			require.NoError(t, err)
			require.Equal(t, "https://upstream.example.com/v1/videos/up-task-9", upstream.request.URL.String())
			out := w.Body.Bytes()
			require.Equal(t, taskID, gjson.GetBytes(out, "id").String())
			require.Equal(t, tc.wantStatus, gjson.GetBytes(out, "status").String())
			require.NotContains(t, w.Body.String(), "upstream.example.com", "upstream URLs must not leak")
			require.Equal(t, tc.wantVideoCount, result.VideoCount)
			if tc.wantVideoCount > 0 {
				require.Equal(t, tc.wantSecs, result.VideoDurationSeconds)
				require.Equal(t, 60, result.VideoDurationMaxSeconds)
				require.Equal(t, "720p", result.VideoResolution)
				require.Equal(t, "/v1/videos/"+taskID+"/content", gjson.GetBytes(out, "url").String())
				require.Equal(t, "/v1/videos/"+taskID+"/content", gjson.GetBytes(out, "video.url").String())
				require.Equal(t, int64(tc.wantSecs), gjson.GetBytes(out, "video.duration").Int())
				require.Greater(t, result.Duration, 30*time.Second, "duration is measured from create")
			}
			if tc.wantErrCode != "" {
				require.Equal(t, tc.wantErrCode, gjson.GetBytes(out, "error.code").String())
			}
		})
	}
}

func TestMuseVideoLookupRequiresOwnedTask(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: museVideoResponse(http.StatusOK, `{"status":"completed"}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
	taskID := NewMuseVideoTaskID()
	museVideoSeedTask(t, svc, taskID, 6)

	other := museVideoTestOwner()
	other.APIKeyID = 99
	c, w := grokMediaContentTestContext(http.MethodGet, "/v1/videos/"+taskID, nil)
	result, err := svc.ForwardMuseVideo(context.Background(), c, museVideoTestAccount(), MuseVideoEndpointStatus, other, taskID, nil)
	require.NoError(t, err)
	require.Zero(t, result.VideoCount)
	require.Equal(t, http.StatusNotFound, w.Code)
	require.Empty(t, upstream.requests)

	wrongAccount := museVideoTestAccount()
	wrongAccount.ID = 22
	c, w = grokMediaContentTestContext(http.MethodGet, "/v1/videos/"+taskID, nil)
	_, err = svc.ForwardMuseVideo(context.Background(), c, wrongAccount, MuseVideoEndpointStatus, museVideoTestOwner(), taskID, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusNotFound, w.Code)
	require.Empty(t, upstream.requests)
}

func TestMuseVideoContentStreamsAndBills(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{responses: []*http.Response{
		museVideoResponse(http.StatusOK, `{"status":"completed","seconds":"5"}`),
		{
			StatusCode: http.StatusPartialContent,
			Header:     http.Header{"Content-Type": []string{"video/mp4"}, "Content-Range": []string{"bytes 0-4/10"}},
			Body:       io.NopCloser(strings.NewReader("vid01")),
		},
	}}
	svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
	taskID := NewMuseVideoTaskID()
	museVideoSeedTask(t, svc, taskID, 6)
	c, w := grokMediaContentTestContext(http.MethodGet, "/v1/videos/"+taskID+"/content", map[string]string{"Range": "bytes=0-4"})

	result, err := svc.ForwardMuseVideo(context.Background(), c, museVideoTestAccount(), MuseVideoEndpointContent, museVideoTestOwner(), taskID, nil)
	require.NoError(t, err)
	require.Len(t, upstream.requests, 2)
	require.Equal(t, "/v1/videos/up-task-9/content", upstream.requests[1].URL.Path)
	require.Equal(t, "bytes=0-4", upstream.requests[1].Header.Get("Range"))
	require.Equal(t, http.StatusPartialContent, w.Code)
	require.Equal(t, "vid01", w.Body.String())
	require.Equal(t, 1, result.VideoCount)
	require.Equal(t, 5, result.VideoDurationSeconds)
}

func TestMuseVideoContentPassesThroughExpiry(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{responses: []*http.Response{
		museVideoResponse(http.StatusOK, `{"status":"completed"}`),
		museVideoResponse(http.StatusGone, `{"error":{"message":"file expired"}}`),
	}}
	svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
	taskID := NewMuseVideoTaskID()
	museVideoSeedTask(t, svc, taskID, 6)
	c, w := grokMediaContentTestContext(http.MethodGet, "/v1/videos/"+taskID+"/content", nil)

	_, err := svc.ForwardMuseVideo(context.Background(), c, museVideoTestAccount(), MuseVideoEndpointContent, museVideoTestOwner(), taskID, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusGone, w.Code)
}

func TestVideoUsageResultUsesResultMarker(t *testing.T) {
	require.True(t, isVideoUsageResult(&OpenAIForwardResult{Model: "video-model", VideoCount: 1}))
	require.False(t, isVideoUsageResult(&OpenAIForwardResult{Model: "grok-imagine-video"}))
	require.False(t, isVideoUsageResult(nil))
}

// 下载必须先确认完成态：状态查询失败或未完成时不放行成片，避免没抢占计费权就交付（漏扣）。
func TestMuseVideoContentRequiresConfirmedCompletion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   *http.Response
		wantCode int
	}{
		{"status upstream error", museVideoResponse(http.StatusServiceUnavailable, `{"error":{"message":"busy"}}`), http.StatusBadGateway},
		{"status rate limited", museVideoResponse(http.StatusTooManyRequests, `{"error":{"message":"slow down"}}`), http.StatusTooManyRequests},
		{"still running", museVideoResponse(http.StatusOK, `{"status":"in_progress","progress":40}`), http.StatusConflict},
		{"failed", museVideoResponse(http.StatusOK, `{"status":"failed","error":{"message":"rejected"}}`), http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &grokMediaContentUpstreamStub{responses: []*http.Response{
				tc.status,
				{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"video/mp4"}}, Body: io.NopCloser(strings.NewReader("vid01"))},
			}}
			svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
			taskID := NewMuseVideoTaskID()
			museVideoSeedTask(t, svc, taskID, 6)
			c, w := grokMediaContentTestContext(http.MethodGet, "/v1/videos/"+taskID+"/content", nil)

			result, _ := svc.ForwardMuseVideo(context.Background(), c, museVideoTestAccount(), MuseVideoEndpointContent, museVideoTestOwner(), taskID, nil)
			require.Len(t, upstream.requests, 1, "content must not be fetched")
			require.Equal(t, tc.wantCode, w.Code)
			require.NotContains(t, w.Body.String(), "vid01")
			if result != nil {
				require.Zero(t, result.VideoCount)
			}
		})
	}
}
