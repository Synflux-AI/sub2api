//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	seedreamHandlerModel    = "seedream-public"
	seedreamHandlerUpstream = "ep-seedream-upstream"
	seedreamHandlerGroupID  = int64(24)
)

type seedreamUsageRepo struct {
	service.UsageLogRepository
	mu   sync.Mutex
	logs []*service.UsageLog
}

func (r *seedreamUsageRepo) Create(_ context.Context, log *service.UsageLog) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, log)
	return true, nil
}

func (r *seedreamUsageRepo) all() []*service.UsageLog {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*service.UsageLog(nil), r.logs...)
}

type seedreamHandlerFixture struct {
	h        *OpenAIGatewayHandler
	slots    *grokMediaSlotsCache
	upstream *grokMediaSlotUpstream
	usage    *seedreamUsageRepo
}

func seedreamTestPixelPricing() *service.ChannelImagePricing {
	ref := 0.002
	return &service.ChannelImagePricing{
		PixelTiers: []service.ImagePixelTier{
			{MaxPixels: 2_621_440, Price: 0.012, Label: "S"},
			{MaxPixels: 4_665_600, Price: 0.021, Label: "M"},
			{MaxPixels: 8_294_400, Price: 0.047, Label: "L"},
		},
		ReferencePrice:     &ref,
		ReferenceFreeCount: 1,
	}
}

// newSeedreamHandlerFixture 构造一个只有 volcengine 账号的网关实例；baseURL 为账号的上游基址。
func newSeedreamHandlerFixture(t *testing.T, baseURL string) *seedreamHandlerFixture {
	return newSeedreamHandlerFixtureWithMapping(t, baseURL, true)
}

func newSeedreamHandlerFixtureWithMapping(t *testing.T, baseURL string, mapModel bool) *seedreamHandlerFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	accounts := make([]service.Account, 2)
	for i := range accounts {
		accounts[i] = service.Account{ID: int64(i + 1), Platform: service.PlatformVolcengine, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 50, Priority: i,
			GroupIDs: []int64{seedreamHandlerGroupID}, Credentials: map[string]any{
				"api_key": "ark-test", "base_url": baseURL,
			}}
		if mapModel {
			accounts[i].Credentials["model_mapping"] = map[string]any{seedreamHandlerModel: seedreamHandlerUpstream}
		}
	}
	slots := &grokMediaSlotsCache{accounts: map[string]int64{}, users: map[string]int64{}}
	concurrency := service.NewConcurrencyService(slots)
	upstream := &grokMediaSlotUpstream{call: func(*http.Request, int64) (*http.Response, error) {
		return seedreamJSONResponse(http.StatusOK, `{"model":"`+seedreamHandlerUpstream+`","data":[{"url":"https://cdn.example/1.png","size":"2048x2048"}],"usage":{"generated_images":1}}`), nil
	}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.Scheduling.StickySessionWaitTimeout = 20 * time.Millisecond
	cfg.Gateway.Scheduling.StickySessionMaxWaiting = 3
	repo := grokMediaSlotRepo{openAIImagesFailoverAccountRepo: openAIImagesFailoverAccountRepo{accounts: accounts}}
	billingService := service.NewBillingService(cfg, nil)
	usage := &seedreamUsageRepo{}
	gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, &grokMediaSlotBindings{owner: 1}, cfg, nil, concurrency,
		billingService, nil, nil, upstream, nil, nil, nil, service.NewModelPricingResolver(nil, billingService), nil, nil, nil, nil)
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	h := NewOpenAIGatewayHandler(gateway, concurrency, billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	return &seedreamHandlerFixture{h: h, slots: slots, upstream: upstream, usage: usage}
}

func seedreamJSONResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func seedreamHandlerContext(groupPlatform string, priced bool, body string, headers map[string]string) (*gin.Context, *httptest.ResponseRecorder) {
	groupID := seedreamHandlerGroupID
	req := httptest.NewRequest(http.MethodPost, "/api/v3/images/generations", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	group := &service.Group{ID: groupID, Platform: groupPlatform, AllowImageGeneration: true, RateMultiplier: 1}
	if priced {
		group.ModelPricing = []service.ChannelModelPricing{{
			Models: []string{seedreamHandlerModel}, BillingMode: service.BillingModeImage, ImagePricing: seedreamTestPixelPricing(),
		}}
	}
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 20, UserID: 10, GroupID: &groupID, Group: group, User: &service.User{ID: 10}})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 10, Concurrency: 5})
	return c, w
}

const seedreamHandlerBody = `{"model":"seedream-public","prompt":"a cat","image":["https://a.example/1.png","https://a.example/2.png"],"size":"2K","response_format":"b64_json"}`

func TestSeedreamHandlerPassthroughAndBilling(t *testing.T) {
	f := newSeedreamHandlerFixture(t, "https://upstream.example.com")
	var forwardedModel, idempotencyKey string
	original := f.upstream.call
	f.upstream.call = func(req *http.Request, id int64) (*http.Response, error) {
		body, _ := io.ReadAll(req.Body)
		forwardedModel = gjson.GetBytes(body, "model").String()
		idempotencyKey = req.Header.Get("Idempotency-Key")
		require.Equal(t, "https://upstream.example.com/api/v3/images/generations", req.URL.String())
		return original(req, id)
	}
	c, w := seedreamHandlerContext(service.PlatformVolcengine, true, seedreamHandlerBody, map[string]string{"Idempotency-Key": "idem-7"})
	f.h.SeedreamImages(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, seedreamHandlerUpstream, forwardedModel)
	require.Equal(t, "idem-7", idempotencyKey)
	require.Equal(t, seedreamHandlerModel, gjson.Get(w.Body.String(), "model").String())
	f.slots.assertReleased(t)

	logs := f.usage.all()
	require.Len(t, logs, 1)
	require.Equal(t, 1, logs[0].ImageCount)
	require.InDelta(t, 0.002+0.021, logs[0].TotalCost, 1e-12)
	require.Equal(t, 2, *logs[0].ImageReferenceCount)
	require.Equal(t, map[string]int{"M": 1}, logs[0].ImageSizeBreakdown)
}

func TestSeedreamHandlerRejectsUnpricedModel(t *testing.T) {
	f := newSeedreamHandlerFixture(t, "https://upstream.example.com")
	c, w := seedreamHandlerContext(service.PlatformVolcengine, false, seedreamHandlerBody, nil)
	f.h.SeedreamImages(c)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), "Seedream image pricing is not configured")
	require.Zero(t, f.upstream.calls)
	require.Empty(t, f.usage.all())
}

func TestSeedreamHandlerValidatesBody(t *testing.T) {
	f := newSeedreamHandlerFixture(t, "https://upstream.example.com")
	for _, body := range []string{`{"prompt":"p"}`, `{"model":"seedream-public"}`, `not json`} {
		c, w := seedreamHandlerContext(service.PlatformVolcengine, true, body, nil)
		f.h.SeedreamImages(c)
		require.Equal(t, http.StatusBadRequest, w.Code, body)
	}
	require.Zero(t, f.upstream.calls)
}

func TestSeedreamHandlerFailoverOnlyBeforeBillableWork(t *testing.T) {
	t.Run("429 switches account", func(t *testing.T) {
		f := newSeedreamHandlerFixture(t, "https://upstream.example.com")
		var seen []int64
		original := f.upstream.call
		f.upstream.call = func(req *http.Request, id int64) (*http.Response, error) {
			seen = append(seen, id)
			if len(seen) == 1 {
				return seedreamJSONResponse(http.StatusTooManyRequests, `{"error":{"code":"RateLimitExceeded"}}`), nil
			}
			return original(req, id)
		}
		c, w := seedreamHandlerContext(service.PlatformVolcengine, true, seedreamHandlerBody, nil)
		f.h.SeedreamImages(c)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Len(t, seen, 2)
		require.NotEqual(t, seen[0], seen[1])
		require.Len(t, f.usage.all(), 1)
		f.slots.assertReleased(t)
	})
	t.Run("500 is returned without retry or billing", func(t *testing.T) {
		f := newSeedreamHandlerFixture(t, "https://upstream.example.com")
		f.upstream.call = func(*http.Request, int64) (*http.Response, error) {
			return seedreamJSONResponse(http.StatusInternalServerError, `{"error":{"code":"InternalServiceError"}}`), nil
		}
		c, w := seedreamHandlerContext(service.PlatformVolcengine, true, seedreamHandlerBody, nil)
		f.h.SeedreamImages(c)
		require.Equal(t, http.StatusInternalServerError, w.Code)
		require.Contains(t, w.Body.String(), "InternalServiceError")
		require.Equal(t, 1, f.upstream.calls)
		require.Empty(t, f.usage.all())
		f.slots.assertReleased(t)
	})
	t.Run("200 without images is not billed", func(t *testing.T) {
		f := newSeedreamHandlerFixture(t, "https://upstream.example.com")
		f.upstream.call = func(*http.Request, int64) (*http.Response, error) {
			return seedreamJSONResponse(http.StatusOK, `{"data":[{"error":{"code":"OutputImageSensitiveContentDetected"}}]}`), nil
		}
		c, w := seedreamHandlerContext(service.PlatformVolcengine, true, seedreamHandlerBody, nil)
		f.h.SeedreamImages(c)
		require.Equal(t, http.StatusOK, w.Code)
		require.Empty(t, f.usage.all())
	})
}

func TestSeedreamHandlerCompositeGroupUsesVolcengineAccounts(t *testing.T) {
	f := newSeedreamHandlerFixture(t, "https://upstream.example.com")
	c, w := seedreamHandlerContext(service.PlatformComposite, true, seedreamHandlerBody, nil)
	f.h.SeedreamImages(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, f.usage.all(), 1)
}

// 两跳：前一跳 volcengine 账号指向后一跳网关，后一跳再到模拟上游；两跳计费口径一致。
func TestSeedreamTwoHopBillingConsistent(t *testing.T) {
	back := newSeedreamHandlerFixture(t, "https://upstream.example.com")
	var upstreamIdempotencyKey string
	back.upstream.call = func(req *http.Request, _ int64) (*http.Response, error) {
		upstreamIdempotencyKey = req.Header.Get("Idempotency-Key")
		body, _ := io.ReadAll(req.Body)
		require.Equal(t, seedreamHandlerUpstream, gjson.GetBytes(body, "model").String())
		require.True(t, gjson.GetBytes(body, "layer_decomposition").Bool())
		return seedreamJSONResponse(http.StatusOK, `{"model":"`+seedreamHandlerUpstream+`","data":[`+
			`{"b64_json":"AAAA","size":"2048x2048"},{"b64_json":"BBBB","size":"640x480"},{"b64_json":"CCCC","size":"3840x2160"}]}`), nil
	}

	backServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/v3/images/generations", r.URL.Path)
		body, _ := io.ReadAll(r.Body)
		headers := map[string]string{}
		if key := r.Header.Get("Idempotency-Key"); key != "" {
			headers["Idempotency-Key"] = key
		}
		c, rec := seedreamHandlerContext(service.PlatformVolcengine, true, string(body), headers)
		back.h.SeedreamImages(c)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	defer backServer.Close()

	// 前一跳账号不做模型映射，把公开模型名原样转给后一跳。
	front := newSeedreamHandlerFixtureWithMapping(t, backServer.URL, false)
	front.upstream.call = func(req *http.Request, _ int64) (*http.Response, error) {
		out, err := http.NewRequestWithContext(context.Background(), req.Method, req.URL.String(), req.Body)
		if err != nil {
			return nil, err
		}
		out.Header = req.Header.Clone()
		return http.DefaultClient.Do(out)
	}
	body := `{"model":"seedream-public","prompt":"poster","image":["https://a.example/1.png","https://a.example/2.png","https://a.example/3.png"],"layer_decomposition":true}`
	c, w := seedreamHandlerContext(service.PlatformVolcengine, true, body, map[string]string{"Idempotency-Key": "idem-two-hop"})
	front.h.SeedreamImages(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, seedreamHandlerModel, gjson.Get(w.Body.String(), "model").String())
	require.Equal(t, "idem-two-hop", upstreamIdempotencyKey)

	frontLogs, backLogs := front.usage.all(), back.usage.all()
	require.Len(t, frontLogs, 1)
	require.Len(t, backLogs, 1)
	for _, log := range []*service.UsageLog{frontLogs[0], backLogs[0]} {
		require.Equal(t, 3, log.ImageCount)
		require.Equal(t, 3, *log.ImageReferenceCount)
		require.Equal(t, service.ImageModeLayer, *log.ImageMode)
		require.Equal(t, map[string]int{"layer:M": 1, "layer:S": 1, "layer:L": 1}, log.ImageSizeBreakdown)
		require.InDelta(t, 2*0.002+0.021+0.012+0.047, log.TotalCost, 1e-12)
	}
	require.InDelta(t, frontLogs[0].TotalCost, backLogs[0].TotalCost, 1e-12)
}
