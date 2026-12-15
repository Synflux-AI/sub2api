//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestSeedanceHandlerLifecycleAndOwnership(t *testing.T) {
	h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false, service.PlatformVolcengine)
	var owner int64
	upstream.call = func(req *http.Request, id int64) (*http.Response, error) {
		body := `{"id":"task-ark","status":"queued"}`
		if req.Method == http.MethodPost {
			owner = id
		} else {
			require.Equal(t, owner, id)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	newContext := func(method string) (*gin.Context, *httptest.ResponseRecorder) {
		c, w := grokMediaSlotContext(context.Background(), method == http.MethodPost)
		key, _ := middleware.GetAPIKeyFromContext(c)
		key.Group.Platform = service.PlatformVolcengine
		body := ""
		if method == http.MethodPost {
			body = `{"model":"doubao-seedance","content":[{"type":"text","text":"waves"}]}`
		}
		c.Request = httptest.NewRequest(method, "/api/v3/contents/generations/tasks", strings.NewReader(body))
		c.Params = gin.Params{{Key: "task_id", Value: "task-ark"}}
		return c, w
	}
	c, w := newContext(http.MethodPost)
	h.SeedanceTasks(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Positive(t, owner)
	require.Len(t, bindings.pending, 1)
	slots.assertReleased(t)
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		c, w = newContext(method)
		h.SeedanceTasks(c)
		require.Equal(t, 200, w.Code, w.Body.String())
		slots.assertReleased(t)
	}
	for _, other := range []string{"user", "key", "group", "task", "provider"} {
		c, w = newContext(http.MethodGet)
		key, _ := middleware.GetAPIKeyFromContext(c)
		switch other {
		case "user":
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 11, Concurrency: 5})
		case "key":
			key.ID = 21
		case "group":
			group := int64(25)
			key.GroupID = &group
		case "task":
			c.Params = gin.Params{{Key: "task_id", Value: "other"}}
		case "provider":
			c.Params = gin.Params{{Key: "request_id", Value: "task-ark"}}
		}
		before := upstream.calls
		if other == "provider" {
			h.GrokVideoStatus(c)
		} else {
			h.SeedanceTasks(c)
		}
		require.Equal(t, 404, w.Code, other+": "+w.Body.String())
		require.Equal(t, before, upstream.calls)
		slots.assertReleased(t)
	}
	c, _ = newContext(http.MethodGet)
	key, _ := middleware.GetAPIKeyFromContext(c)
	subject, _ := middleware.GetAuthSubjectFromContext(c)
	result := &service.OpenAIForwardResult{Usage: service.OpenAIUsage{OutputTokens: 12345}, ResponseID: "seedance:task-ark", VideoTaskSucceeded: true}
	for i := range 20 {
		billed := prepareSeedanceCompletionBilling(context.Background(), h, nil, c, key, subject, result.ResponseID, result)
		if i == 0 {
			require.NotNil(t, billed)
			require.Equal(t, "doubao-seedance", billed.BillingModel)
			require.Equal(t, 12345, billed.Usage.OutputTokens)
			require.Zero(t, billed.VideoCount)
		} else {
			require.Nil(t, billed)
		}
	}
	require.Len(t, bindings.billed, 1)
}

func TestSeedancePerSecondLifecycleBillsOnceAndProxiesContent(t *testing.T) {
	h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false, service.PlatformVolcengine)
	upstream.call = func(req *http.Request, _ int64) (*http.Response, error) {
		switch {
		case req.Method == http.MethodPost:
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"task-ps"}`))}, nil
		case strings.HasPrefix(req.URL.String(), "https://upstream.example.com/"):
			require.Empty(t, req.Header.Get("Authorization"))
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"video/mp4"}}, Body: io.NopCloser(strings.NewReader("mp4"))}, nil
		default:
			body := `{"id":"task-ps","model":"ep-upstream","status":"succeeded","duration":6,"resolution":"720p","content":{"video_url":"https://upstream.example.com/v.mp4?sig=1"}}`
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
	}
	newContext := func(method, path, body string) (*gin.Context, *httptest.ResponseRecorder) {
		c, w := grokMediaSlotContext(context.Background(), method == http.MethodPost)
		key, _ := middleware.GetAPIKeyFromContext(c)
		key.Group.Platform = service.PlatformVolcengine
		key.Group.VideoModelPrices = map[string]map[string]float64{"doubao-seedance": {"720p": 0.2}}
		c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "task_id", Value: "task-ps"}}
		return c, w
	}

	// 未配置价格的分辨率被拒绝，不会到达上游。
	c, w := newContext(http.MethodPost, "/api/v3/contents/generations/tasks", `{"model":"doubao-seedance","content":[{"type":"text","text":"waves"}],"resolution":"1080p","duration":6}`)
	before := upstream.calls
	h.SeedanceTasks(c)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Equal(t, before, upstream.calls)

	c, w = newContext(http.MethodPost, "/api/v3/contents/generations/tasks", `{"model":"doubao-seedance","content":[{"type":"text","text":"waves"}],"resolution":"720p","duration":6}`)
	h.SeedanceTasks(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	slots.assertReleased(t)
	var snapshot service.GrokVideoPendingBilling
	for _, raw := range bindings.pending {
		require.NoError(t, json.Unmarshal(raw, &snapshot))
	}
	require.Equal(t, service.SeedanceBillingModePerSecond, snapshot.VideoBillingMode)
	require.Equal(t, 6, snapshot.VideoDurationSeconds)
	require.Equal(t, "720p", snapshot.VideoResolution)

	c, w = newContext(http.MethodGet, "/api/v3/contents/generations/tasks/task-ps", "")
	h.SeedanceTasks(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "upstream.example.com")
	require.NotContains(t, w.Body.String(), "ep-upstream")
	require.Contains(t, w.Body.String(), "/api/v3/contents/generations/tasks/task-ps/content")
	require.Len(t, bindings.billed, 1)

	c, w = newContext(http.MethodGet, "/api/v3/contents/generations/tasks/task-ps/content", "")
	h.SeedanceTaskContent(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "mp4", w.Body.String())
	require.Len(t, bindings.billed, 1, "status and content share one billing claim")
	slots.assertReleased(t)
}

func TestSeedanceSucceededWithoutUsageIsClaimedOnceAndNotBilled(t *testing.T) {
	h, _, bindings, _ := newGrokMediaSlotHandler(t, false, false, service.PlatformVolcengine)
	c, _ := grokMediaSlotContext(context.Background(), false)
	key, _ := middleware.GetAPIKeyFromContext(c)
	subject, _ := middleware.GetAuthSubjectFromContext(c)
	require.NoError(t, h.gatewayService.StoreGrokVideoPendingBilling(context.Background(), "seedance:task-nousage", subject.UserID, key.ID, service.GrokVideoPendingBilling{Model: "doubao-seedance"}))
	result := &service.OpenAIForwardResult{ResponseID: "seedance:task-nousage", VideoTaskSucceeded: true}
	for range 5 {
		require.Nil(t, prepareSeedanceCompletionBilling(context.Background(), h, zap.NewNop(), c, key, subject, "seedance:task-nousage", result))
	}
	require.Len(t, bindings.billed, 1, "missing usage is claimed once so it is reported once")
}

// Seedance 入口只接受 volcengine 或组合分组；OpenAI 分组在选号前即被拒绝。
func TestSeedanceRejectsOpenAIGroup(t *testing.T) {
	h, _, _, upstream := newGrokMediaSlotHandler(t, false, false, service.PlatformVolcengine)
	for _, path := range []string{"/api/v3/contents/generations/tasks", "/api/v3/contents/generations/tasks/task-ark/content"} {
		c, w := grokMediaSlotContext(context.Background(), true)
		key, _ := middleware.GetAPIKeyFromContext(c)
		key.Group.Platform = service.PlatformOpenAI
		key.Group.AllowVideoGeneration = true
		method := http.MethodPost
		body := `{"model":"doubao-seedance","content":[{"type":"text","text":"waves"}]}`
		if strings.HasSuffix(path, "/content") {
			method, body = http.MethodGet, ""
		}
		c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
		c.Params = gin.Params{{Key: "task_id", Value: "task-ark"}}
		if method == http.MethodPost {
			h.SeedanceTasks(c)
		} else {
			h.SeedanceTaskContent(c)
		}
		require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "volcengine or composite group")
	}
	require.Zero(t, upstream.calls)
}

// 组合分组下 Seedance 按 volcengine 平台选号，落到 volcengine 账号。
func TestSeedanceCompositeGroupRoutesToVolcengine(t *testing.T) {
	h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false, service.PlatformVolcengine)
	var selected int64
	upstream.call = func(req *http.Request, id int64) (*http.Response, error) {
		selected = id
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"task-ark","status":"queued"}`))}, nil
	}
	c, w := grokMediaSlotContext(context.Background(), true)
	key, _ := middleware.GetAPIKeyFromContext(c)
	key.Group.Platform = service.PlatformComposite
	key.Group.AllowVideoGeneration = true
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v3/contents/generations/tasks",
		strings.NewReader(`{"model":"doubao-seedance","content":[{"type":"text","text":"waves"}]}`))

	h.SeedanceTasks(c)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Positive(t, selected)
	require.Len(t, bindings.pending, 1)
	slots.assertReleased(t)
}
