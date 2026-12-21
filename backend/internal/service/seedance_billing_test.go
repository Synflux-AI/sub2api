//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func seedancePerSecondAPIKey(prices map[string]map[string]float64) *APIKey {
	return &APIKey{ID: 21, Group: &Group{ID: 5, Platform: PlatformVolcengine, VideoModelPrices: prices}}
}

func TestPlanSeedanceBillingTokenModeWhenNoModelPrice(t *testing.T) {
	svc := &OpenAIGatewayService{cache: newMuseVideoTestCache()}
	// 只有分组通用视频价时不切换口径，保持 token 计费且不做额外校验。
	key := seedancePerSecondAPIKey(nil)
	p720 := 0.5
	key.Group.VideoPrice720P = &p720
	plan, err := svc.PlanSeedanceBilling(context.Background(), key, 1, "seedance-video", []byte(`{"model":"seedance-video","content":[{"type":"text","text":"x"}],"duration":-1,"resolution":"4k"}`))
	require.NoError(t, err)
	require.False(t, plan.PerSecond)
}

func TestPlanSeedanceBillingPerSecond(t *testing.T) {
	prices := map[string]map[string]float64{"seedance-video": {"480p": 0.1, "720p": 0.2, "1080p": 0.4}}
	svc := &OpenAIGatewayService{cache: newMuseVideoTestCache()}
	key := seedancePerSecondAPIKey(prices)
	cases := []struct {
		name       string
		body       string
		resolution string
		seconds    int
	}{
		{"defaults", `{"content":[{"type":"text","text":"x"}]}`, "720p", SeedanceDefaultDurationSeconds},
		{"explicit", `{"content":[{"type":"text","text":"x"}],"resolution":"1080P","duration":12}`, "1080p", 12},
		{"draft", `{"content":[{"type":"text","text":"x"}],"draft":true,"duration":5}`, "480p", 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := svc.PlanSeedanceBilling(context.Background(), key, 1, "seedance-video", []byte(tc.body))
			require.NoError(t, err)
			require.True(t, plan.PerSecond)
			require.Equal(t, tc.resolution, plan.Resolution)
			require.Equal(t, tc.seconds, plan.DurationSeconds)
		})
	}

	for name, body := range map[string]string{
		"auto duration":    `{"content":[{"type":"text","text":"x"}],"duration":-1}`,
		"zero duration":    `{"content":[{"type":"text","text":"x"}],"duration":0}`,
		"fraction":         `{"content":[{"type":"text","text":"x"}],"duration":2.5}`,
		"string duration":  `{"content":[{"type":"text","text":"x"}],"duration":"5"}`,
		"too long":         `{"content":[{"type":"text","text":"x"}],"duration":3601}`,
		"unknown tier":     `{"content":[{"type":"text","text":"x"}],"resolution":"4k"}`,
		"missing draft id": `{"content":[{"type":"draft_task","draft_task":{}}]}`,
		"unknown draft":    `{"content":[{"type":"draft_task","draft_task":{"id":"task-missing"}}]}`,
		"non-string tier":  `{"content":[{"type":"text","text":"x"}],"resolution":720}`,
	} {
		_, err := svc.PlanSeedanceBilling(context.Background(), key, 1, "seedance-video", []byte(body))
		var planErr *SeedanceBillingPlanError
		require.ErrorAs(t, err, &planErr, name)
		require.Equal(t, http.StatusBadRequest, planErr.StatusCode, name)
	}
}

func TestPlanSeedanceBillingRejectsUnpricedResolution(t *testing.T) {
	svc := &OpenAIGatewayService{cache: newMuseVideoTestCache()}
	key := seedancePerSecondAPIKey(map[string]map[string]float64{"seedance-video": {"720p": 0.2}})
	_, err := svc.PlanSeedanceBilling(context.Background(), key, 1, "seedance-video", []byte(`{"content":[{"type":"text","text":"x"}],"resolution":"1080p"}`))
	var planErr *SeedanceBillingPlanError
	require.ErrorAs(t, err, &planErr)
	require.Equal(t, http.StatusForbidden, planErr.StatusCode)
}

func TestPlanSeedanceBillingDraftTaskInheritsDraftDuration(t *testing.T) {
	repo := NewMemoryVideoTaskRepository()
	svc := &OpenAIGatewayService{cache: newMuseVideoTestCache(), videoTaskRepo: repo}
	key := seedancePerSecondAPIKey(map[string]map[string]float64{"seedance-video": {"480p": 0.1, "1080p": 0.4}})
	repo.Seed(&VideoTask{Provider: VideoTaskProviderSeedance, TaskKey: SeedanceTaskKey("task-draft"), LocalID: "draft",
		UserID: 1, APIKeyID: key.ID, Model: "seedance-video", BillingMode: VideoTaskBillingModePerSecond,
		RequestedResolution: "480p", RequestedDurationSeconds: 8, Status: VideoTaskStatusPending})
	plan, err := svc.PlanSeedanceBilling(context.Background(), key, 1, "seedance-video", []byte(`{"content":[{"type":"draft_task","draft_task":{"id":"task-draft"}}]}`))
	require.NoError(t, err)
	require.Equal(t, SeedanceBillingPlan{PerSecond: true, Resolution: "1080p", DurationSeconds: 8}, plan)

	// 其他 API Key 的样片不可继承。
	_, err = svc.PlanSeedanceBilling(context.Background(), key, 2, "seedance-video", []byte(`{"content":[{"type":"draft_task","draft_task":{"id":"task-draft"}}]}`))
	require.Error(t, err)
}

func TestSeedanceCompletionResultPerSecond(t *testing.T) {
	pending := &GrokVideoPendingBilling{VideoBillingMode: SeedanceBillingModePerSecond, VideoResolution: "720p", VideoDurationSeconds: 5, VideoDurationMaxSeconds: SeedanceMaxBillingDurationSeconds}

	result := &OpenAIForwardResult{}
	seedanceCompletionResult(result, []byte(`{"status":"running","duration":5}`), pending)
	require.False(t, result.VideoTaskSucceeded)
	require.Zero(t, result.VideoCount)

	// 上游回传的 duration / resolution 优先于创建快照；不读取 usage。
	result = &OpenAIForwardResult{}
	seedanceCompletionResult(result, []byte(`{"status":"succeeded","duration":10,"resolution":"1080p","usage":{"completion_tokens":999}}`), pending)
	require.True(t, result.VideoTaskSucceeded)
	require.Equal(t, 1, result.VideoCount)
	require.Equal(t, 10, result.VideoDurationSeconds)
	require.Equal(t, "1080p", result.VideoResolution)
	require.Zero(t, result.Usage.OutputTokens)

	// 上游未回传时使用快照。
	result = &OpenAIForwardResult{}
	seedanceCompletionResult(result, []byte(`{"status":"succeeded"}`), pending)
	require.Equal(t, 5, result.VideoDurationSeconds)
	require.Equal(t, "720p", result.VideoResolution)

	// token 口径。
	result = &OpenAIForwardResult{}
	seedanceCompletionResult(result, []byte(`{"status":"succeeded","usage":{"completion_tokens":321}}`), &GrokVideoPendingBilling{})
	require.Zero(t, result.VideoCount)
	require.Equal(t, 321, result.Usage.OutputTokens)
}

func TestRewriteSeedanceStatusBodyHidesUpstream(t *testing.T) {
	body := []byte(`{"id":"task-1","model":"upstream-model","status":"succeeded","content":{"video_url":"https://upstream.example.com/v.mp4?sig=1","last_frame_url":"https://upstream.example.com/f.png"},"duration":5,"usage":{"completion_tokens":12}}`)
	out := rewriteSeedanceStatusBody(body, "https://gw.example.com/api/v3/contents/generations/tasks/task-1/content", "seedance-video")
	require.NotContains(t, string(out), "upstream.example.com")
	require.NotContains(t, string(out), "upstream-model")
	require.Equal(t, "seedance-video", gjson.GetBytes(out, "model").String())
	require.Equal(t, "https://gw.example.com/api/v3/contents/generations/tasks/task-1/content", gjson.GetBytes(out, "content.video_url").String())
	require.Equal(t, int64(5), gjson.GetBytes(out, "duration").Int())
	require.Equal(t, int64(12), gjson.GetBytes(out, "usage.completion_tokens").Int())

	// 非成功态没有 content 时保持结构。
	failed := []byte(`{"id":"task-1","status":"failed","error":{"code":"VideoGenerationFailed","message":"x"}}`)
	require.JSONEq(t, string(failed), string(rewriteSeedanceStatusBody(failed, "x", "")))
}

func TestSeedanceStatusRewritesModelFromSnapshot(t *testing.T) {
	svc := &OpenAIGatewayService{httpUpstream: &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"id":"task-1","model":"ep-seedance","status":"succeeded","content":{"video_url":"https://upstream.example.com/v.mp4"},"duration":6,"resolution":"720p"}`)}, cache: newMuseVideoTestCache()}
	owner := VideoTaskOwner{UserID: 1, APIKeyID: 21}
	taskCtx := WithVideoTask(context.Background(), &VideoTask{Provider: VideoTaskProviderSeedance, TaskKey: "seedance:task-1", UpstreamTaskID: "task-1",
		UserID: 1, APIKeyID: 21, Model: "seedance-video", OriginalModel: "public-seedance", BillingMode: VideoTaskBillingModePerSecond,
		RequestedResolution: "720p", RequestedDurationSeconds: 5, DurationMaxSeconds: SeedanceMaxBillingDurationSeconds, Status: VideoTaskStatusPending})
	c, w := grokMediaContentTestContext(http.MethodGet, "/v1/contents/generations/tasks/task-1", nil)
	result, err := svc.ForwardSeedance(taskCtx, c, seedanceTestAccount(), SeedanceEndpointStatus, owner, "seedance:task-1", nil)
	require.NoError(t, err)
	require.Equal(t, "public-seedance", gjson.Get(w.Body.String(), "model").String())
	require.Equal(t, "http://example.com/v1/contents/generations/tasks/task-1/content", gjson.Get(w.Body.String(), "content.video_url").String())
	require.Equal(t, 1, result.VideoCount)
	require.Equal(t, 6, result.VideoDurationSeconds)
}

func TestSeedanceForwardsIdempotencyKey(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	c, _ := grokMediaContentTestContext(http.MethodDelete, "/api/v3/contents/generations/tasks/task-1", map[string]string{"Idempotency-Key": "op-1"})
	_, err := svc.ForwardSeedance(context.Background(), c, seedanceTestAccount(), SeedanceEndpointDelete, VideoTaskOwner{}, "seedance:task-1", nil)
	require.NoError(t, err)
	require.Equal(t, "op-1", upstream.request.Header.Get("Idempotency-Key"))
}

func TestSeedanceContentProxy(t *testing.T) {
	statusBody := `{"id":"task-1","status":"succeeded","content":{"video_url":"https://upstream.example.com/v.mp4?sig=abc"},"usage":{"completion_tokens":10}}`

	t.Run("not ready", func(t *testing.T) {
		upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"id":"task-1","status":"running"}`)}
		svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
		c, w := grokMediaContentTestContext(http.MethodGet, "/api/v3/contents/generations/tasks/task-1/content", nil)
		result, err := svc.ForwardSeedance(context.Background(), c, seedanceTestAccount(), SeedanceEndpointContent, VideoTaskOwner{}, "seedance:task-1", nil)
		require.NoError(t, err)
		require.False(t, result.VideoTaskSucceeded, "content must not be billed before success")
		require.Equal(t, http.StatusConflict, w.Code)
		require.Len(t, upstream.requests, 1)
	})

	t.Run("streams with range and without account credentials", func(t *testing.T) {
		upstream := &grokMediaContentUpstreamStub{responses: []*http.Response{
			grokMediaContentStatusResponse(statusBody),
			{StatusCode: http.StatusPartialContent, Header: http.Header{"Content-Type": []string{"video/mp4"}, "Content-Range": []string{"bytes 0-4/10"}}, Body: io.NopCloser(strings.NewReader("video"))},
		}}
		svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
		c, w := grokMediaContentTestContext(http.MethodGet, "/api/v3/contents/generations/tasks/task-1/content", map[string]string{"Range": "bytes=0-4"})
		result, err := svc.ForwardSeedance(context.Background(), c, seedanceTestAccount(), SeedanceEndpointContent, VideoTaskOwner{}, "seedance:task-1", nil)
		require.NoError(t, err)
		require.True(t, result.VideoTaskSucceeded)
		require.Equal(t, 10, result.Usage.OutputTokens)
		require.Equal(t, http.StatusPartialContent, w.Code)
		require.Equal(t, "video", w.Body.String())
		require.Len(t, upstream.requests, 2)
		download := upstream.requests[1]
		require.Equal(t, "https://upstream.example.com/v.mp4?sig=abc", download.URL.String())
		require.Empty(t, download.Header.Get("Authorization"))
		require.Equal(t, "bytes=0-4", download.Header.Get("Range"))
	})

	t.Run("upstream download error is masked", func(t *testing.T) {
		upstream := &grokMediaContentUpstreamStub{responses: []*http.Response{
			grokMediaContentStatusResponse(statusBody),
			{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`expired link for upstream.example.com`))},
		}}
		svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
		c, w := grokMediaContentTestContext(http.MethodGet, "/api/v3/contents/generations/tasks/task-1/content", nil)
		_, err := svc.ForwardSeedance(context.Background(), c, seedanceTestAccount(), SeedanceEndpointContent, VideoTaskOwner{}, "seedance:task-1", nil)
		require.NoError(t, err)
		require.Equal(t, http.StatusBadGateway, w.Code)
		require.NotContains(t, w.Body.String(), "upstream.example.com")
		var payload map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
	})
}
