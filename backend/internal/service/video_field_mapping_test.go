//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func museVideoMappedAccount(extra map[string]any) *Account {
	a := museVideoTestAccount()
	a.Extra = extra
	return a
}

func TestNormalizeMuseVideoRequestBodyAliases(t *testing.T) {
	out, err := normalizeMuseVideoRequestBody([]byte(`{"model":"m","seconds":"12","ratio":"16:9","images":["https://example.com/a.png"],
		"first_image_url":"https://example.com/f.png","lastImageUrl":"https://example.com/l.png","videos":["https://example.com/v.mp4"],"keep":1}`))
	require.NoError(t, err)
	require.Equal(t, `"12"`, gjson.GetBytes(out, "duration").Raw)
	require.Equal(t, "16:9", gjson.GetBytes(out, "aspect_ratio").String())
	require.Equal(t, "https://example.com/a.png", gjson.GetBytes(out, "reference_images.0").String())
	require.Equal(t, "https://example.com/f.png", gjson.GetBytes(out, "input_reference").String())
	require.Equal(t, "https://example.com/l.png", gjson.GetBytes(out, "last_frame").String())
	require.Equal(t, "https://example.com/v.mp4", gjson.GetBytes(out, "reference_videos.0").String())
	require.Equal(t, int64(1), gjson.GetBytes(out, "keep").Int())
	for _, alias := range []string{"seconds", "ratio", "images", "first_image_url", "lastImageUrl", "videos"} {
		require.False(t, gjson.GetBytes(out, alias).Exists(), alias)
	}

	// 标准字段已存在时以标准字段为准，别名被删除。
	out, err = normalizeMuseVideoRequestBody([]byte(`{"aspect_ratio":"1:1","ratio":"16:9","input_reference":null,"image":"https://example.com/i.png"}`))
	require.NoError(t, err)
	require.Equal(t, "1:1", gjson.GetBytes(out, "aspect_ratio").String())
	require.False(t, gjson.GetBytes(out, "ratio").Exists())
	require.Equal(t, "https://example.com/i.png", gjson.GetBytes(out, "input_reference").String(), "null standard field falls back to the alias")
}

func TestParseMuseVideoRequestNormalizesDuration(t *testing.T) {
	req, err := ParseMuseVideoRequest([]byte(`{"model":"m","prompt":"p","seconds":"12"}`))
	require.NoError(t, err)
	require.Equal(t, 12, req.DurationSeconds)
	require.Equal(t, `12`, gjson.GetBytes(req.RawBody, "duration").Raw, "string seconds become an integer duration")

	req, err = ParseMuseVideoRequest([]byte(`{"model":"m","prompt":"p","duration":0}`))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(req.RawBody, "duration").Exists(), "zero duration is left to the upstream default")
}

func TestApplyMuseVideoRequestFieldMap(t *testing.T) {
	body := []byte(`{"model":"m","aspect_ratio":"16:9","reference_images":["https://example.com/a.png"],"input_reference":"data:x","images":["stale"],"prompt":"p"}`)
	out, err := applyMuseVideoRequestFieldMap(body, map[string]string{
		"aspect_ratio":     "input.ratio",
		"reference_images": "images",
		"input_reference":  "image",
		"last_frame":       "end_image", // 请求里没有该字段：不新增
	})
	require.NoError(t, err)
	require.Equal(t, "16:9", gjson.GetBytes(out, "input.ratio").String())
	require.Equal(t, "https://example.com/a.png", gjson.GetBytes(out, "images.0").String(), "standard value overrides a client-sent upstream field")
	require.Equal(t, "data:x", gjson.GetBytes(out, "image").String())
	require.Equal(t, "p", gjson.GetBytes(out, "prompt").String())
	for _, gone := range []string{"aspect_ratio", "reference_images", "input_reference"} {
		require.False(t, gjson.GetBytes(out, gone).Exists(), gone)
	}
	require.False(t, gjson.GetBytes(out, "end_image").Exists())

	// a→b、b→c 不串联：b 的原值去 c，a 的值去 b。
	out, err = applyMuseVideoRequestFieldMap([]byte(`{"a":1,"b":2}`), map[string]string{"a": "b", "b": "c"})
	require.NoError(t, err)
	require.Equal(t, int64(1), gjson.GetBytes(out, "b").Int())
	require.Equal(t, int64(2), gjson.GetBytes(out, "c").Int())
	require.False(t, gjson.GetBytes(out, "a").Exists())
}

func TestValidateMuseVideoFieldMappingExtra(t *testing.T) {
	require.NoError(t, ValidateMuseVideoFieldMappingExtra(nil))
	require.NoError(t, ValidateMuseVideoFieldMappingExtra(map[string]any{
		VideoRequestFieldMapExtraKey:  map[string]any{"aspect_ratio": "ratio", "reference_images": "input.images"},
		VideoResponseFieldMapExtraKey: map[string]any{"id": "data.task_id", "status": "data.state", "seconds": "data.result.0.duration"},
		VideoStatusValueMapExtraKey:   map[string]any{"SUCCESS": "completed", "2": "in_progress"},
	}))
	require.NoError(t, ValidateMuseVideoFieldMappingExtra(map[string]any{VideoRequestFieldMapExtraKey: map[string]any{}}))

	for name, extra := range map[string]map[string]any{
		"request not object":     {VideoRequestFieldMapExtraKey: "ratio"},
		"request non string":     {VideoRequestFieldMapExtraKey: map[string]any{"aspect_ratio": 1}},
		"request nested source":  {VideoRequestFieldMapExtraKey: map[string]any{"a.b": "c"}},
		"request bad target":     {VideoRequestFieldMapExtraKey: map[string]any{"aspect_ratio": "ratio|@this"}},
		"request wildcard":       {VideoRequestFieldMapExtraKey: map[string]any{"aspect_ratio": "data.*"}},
		"request empty target":   {VideoRequestFieldMapExtraKey: map[string]any{"aspect_ratio": ""}},
		"request maps model":     {VideoRequestFieldMapExtraKey: map[string]any{"model": "model_name"}},
		"request into model":     {VideoRequestFieldMapExtraKey: map[string]any{"prompt": "model"}},
		"request dup target":     {VideoRequestFieldMapExtraKey: map[string]any{"aspect_ratio": "x", "prompt": "x"}},
		"response unknown field": {VideoResponseFieldMapExtraKey: map[string]any{"url": "data.url"}},
		"response bad path":      {VideoResponseFieldMapExtraKey: map[string]any{"status": "data.#.state"}},
		"status bad target":      {VideoStatusValueMapExtraKey: map[string]any{"SUCCESS": "done"}},
		"status empty key":       {VideoStatusValueMapExtraKey: map[string]any{"": "completed"}},
		"status dup ignorecase":  {VideoStatusValueMapExtraKey: map[string]any{"ok": "completed", "OK": "failed"}},
	} {
		require.Error(t, ValidateMuseVideoFieldMappingExtra(extra), name)
	}
}

func TestMuseVideoCreateAppliesRequestFieldMap(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: museVideoResponse(http.StatusOK, `{"data":{"task_id":"up-task-7","state":"PENDING"}}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
	account := museVideoMappedAccount(map[string]any{
		VideoRequestFieldMapExtraKey:  map[string]any{"aspect_ratio": "ratio", "reference_images": "images", "input_reference": "image"},
		VideoResponseFieldMapExtraKey: map[string]any{"id": "data.task_id", "status": "data.state"},
		VideoStatusValueMapExtraKey:   map[string]any{"PENDING": "queued"},
	})
	c, w := grokMediaContentTestContext(http.MethodPost, "/v1/videos", nil)
	taskID := NewMuseVideoTaskID()
	// 客户端用别名 ratio 也一样：先归一为 aspect_ratio，再按账号映射改回 ratio。
	body := []byte(`{"model":"video-model","prompt":"waves","ratio":"16:9","reference_images":["https://example.com/a.png"],"input_reference":"https://example.com/f.png"}`)

	_, err := svc.ForwardMuseVideo(context.Background(), c, account, MuseVideoEndpointCreate, museVideoTestOwner(), taskID, body)
	require.NoError(t, err)
	forwarded, err := io.ReadAll(upstream.request.Body)
	require.NoError(t, err)
	require.Equal(t, "upstream-video-model", gjson.GetBytes(forwarded, "model").String())
	require.Equal(t, "16:9", gjson.GetBytes(forwarded, "ratio").String())
	require.Equal(t, "https://example.com/a.png", gjson.GetBytes(forwarded, "images.0").String())
	require.Equal(t, "https://example.com/f.png", gjson.GetBytes(forwarded, "image").String())
	for _, gone := range []string{"aspect_ratio", "reference_images", "input_reference"} {
		require.False(t, gjson.GetBytes(forwarded, gone).Exists(), gone)
	}

	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "queued", gjson.Get(w.Body.String(), "status").String())
	pending, err := svc.LoadGrokVideoPendingBilling(context.Background(), taskID, 7, 8)
	require.NoError(t, err)
	require.Equal(t, "up-task-7", pending.UpstreamTaskID, "task ID is read from the mapped response path")
}

func TestMuseVideoStatusAppliesResponseAndStatusMaps(t *testing.T) {
	account := museVideoMappedAccount(map[string]any{
		VideoResponseFieldMapExtraKey: map[string]any{
			"status": "data.state", "progress": "data.percent", "seconds": "data.output.length",
			"error.code": "data.fail_code", "error.message": "data.fail_reason",
		},
		VideoStatusValueMapExtraKey: map[string]any{"success": "completed", "2": "in_progress", "FAIL": "failed"},
	})
	for _, tc := range []struct {
		name, body                 string
		wantStatus                 string
		wantProgress, wantSecs     int64
		wantVideoCount             int
		wantErrCode, wantErrSubstr string
	}{
		{name: "mapped running numeric", body: `{"data":{"state":2,"percent":"35"}}`, wantStatus: "in_progress", wantProgress: 35},
		{name: "mapped completed case-insensitive", body: `{"data":{"state":"SUCCESS","output":{"length":"7.4"}}}`, wantStatus: "completed", wantVideoCount: 1, wantSecs: 8},
		{name: "mapped failure fields", body: `{"data":{"state":"FAIL","fail_code":"video_not_generated","fail_reason":"nothing produced"}}`, wantStatus: "failed", wantErrCode: "video_not_generated", wantErrSubstr: "nothing produced"},
		{name: "fallback to default paths", body: `{"status":"completed","seconds":"5"}`, wantStatus: "completed", wantVideoCount: 1, wantSecs: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &grokMediaContentUpstreamStub{response: museVideoResponse(http.StatusOK, tc.body)}
			svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
			taskID := NewMuseVideoTaskID()
			museVideoSeedTask(t, svc, taskID, 10)
			c, w := grokMediaContentTestContext(http.MethodGet, "/v1/videos/"+taskID, nil)

			result, err := svc.ForwardMuseVideo(context.Background(), c, account, MuseVideoEndpointStatus, museVideoTestOwner(), taskID, nil)
			require.NoError(t, err)
			out := w.Body.String()
			require.Equal(t, tc.wantStatus, gjson.Get(out, "status").String())
			if tc.wantProgress > 0 {
				require.Equal(t, tc.wantProgress, gjson.Get(out, "progress").Int())
			}
			require.Equal(t, tc.wantVideoCount, result.VideoCount)
			if tc.wantVideoCount > 0 {
				require.Equal(t, int(tc.wantSecs), result.VideoDurationSeconds)
			}
			if tc.wantErrCode != "" {
				require.Equal(t, tc.wantErrCode, gjson.Get(out, "error.code").String())
				require.Contains(t, gjson.Get(out, "error.message").String(), tc.wantErrSubstr)
			}
		})
	}
}

func TestMuseVideoUnmappedStatusValueIsRejected(t *testing.T) {
	// 未配置的自定义状态值仍按内置规则识别；识别不了时不臆测完成，不计费。
	upstream := &grokMediaContentUpstreamStub{response: museVideoResponse(http.StatusOK, `{"status":"WEIRD_STATE"}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
	taskID := NewMuseVideoTaskID()
	museVideoSeedTask(t, svc, taskID, 6)
	c, _ := grokMediaContentTestContext(http.MethodGet, "/v1/videos/"+taskID, nil)
	result, err := svc.ForwardMuseVideo(context.Background(), c, museVideoTestAccount(), MuseVideoEndpointStatus, museVideoTestOwner(), taskID, nil)
	require.Error(t, err)
	require.Nil(t, result)
}

func TestMuseVideoCreateErrorUsesMappedMessage(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: museVideoResponse(http.StatusBadRequest, `{"data":{"fail_code":"bad_ratio","fail_reason":"ratio not allowed"}}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream, cache: newMuseVideoTestCache()}
	account := museVideoMappedAccount(map[string]any{
		VideoResponseFieldMapExtraKey: map[string]any{"error.code": "data.fail_code", "error.message": "data.fail_reason"},
	})
	c, w := grokMediaContentTestContext(http.MethodPost, "/v1/videos", nil)
	_, err := svc.ForwardMuseVideo(context.Background(), c, account, MuseVideoEndpointCreate, museVideoTestOwner(), NewMuseVideoTaskID(), []byte(`{"model":"video-model","prompt":"waves"}`))
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Equal(t, "bad_ratio", gjson.Get(w.Body.String(), "error.code").String())
	require.Equal(t, "ratio not allowed", gjson.Get(w.Body.String(), "error.message").String())
}

func TestMuseVideoFieldMappingIgnoresInvalidStoredEntries(t *testing.T) {
	m := museVideoFieldMappingFromAccount(museVideoMappedAccount(map[string]any{
		VideoRequestFieldMapExtraKey:  map[string]any{"aspect_ratio": "ratio", "model": "x", "prompt": "a|b"},
		VideoResponseFieldMapExtraKey: map[string]any{"status": "data.state", "url": "data.url"},
		VideoStatusValueMapExtraKey:   map[string]any{"OK": "completed", "BAD": "done"},
	}))
	require.Equal(t, map[string]string{"aspect_ratio": "ratio"}, m.Request)
	require.Equal(t, map[string]string{"status": "data.state"}, m.Response)
	require.Equal(t, map[string]string{"ok": "completed"}, m.Status)
}
