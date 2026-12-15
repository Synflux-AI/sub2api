//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// 视频任务创建只看 allow_video_generation，与 allow_image_generation 互不影响（#368）。
func TestGrokMediaVideoCreationGatedByVideoFlagOnly(t *testing.T) {
	cases := []struct {
		name         string
		allowImage   bool
		allowVideo   bool
		wantRejected bool
	}{
		{name: "image only rejects video", allowImage: true, allowVideo: false, wantRejected: true},
		{name: "video only allows video", allowImage: false, allowVideo: true, wantRejected: false},
		{name: "both off rejects video", allowImage: false, allowVideo: false, wantRejected: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, slots, _, upstream := newGrokMediaSlotHandler(t, false, false)
			c, w := grokMediaSlotContext(context.Background(), true)
			key, _ := middleware.GetAPIKeyFromContext(c)
			key.Group.AllowImageGeneration = tc.allowImage
			key.Group.AllowVideoGeneration = tc.allowVideo

			h.GrokVideoGeneration(c)

			slots.assertReleased(t)
			if tc.wantRejected {
				require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
				require.Contains(t, w.Body.String(), service.VideoGenerationPermissionMessage())
				require.Zero(t, upstream.calls)
				return
			}
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Equal(t, 1, upstream.calls)
		})
	}
}

func TestSeedanceCreationGatedByVideoFlag(t *testing.T) {
	h, _, _, upstream := newGrokMediaSlotHandler(t, false, false, service.PlatformVolcengine)
	c, w := grokMediaSlotContext(context.Background(), true)
	key, _ := middleware.GetAPIKeyFromContext(c)
	key.Group.Platform = service.PlatformVolcengine
	key.Group.AllowImageGeneration = true
	key.Group.AllowVideoGeneration = false
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v3/contents/generations/tasks",
		strings.NewReader(`{"model":"doubao-seedance","content":[{"type":"text","text":"waves"}]}`))

	h.SeedanceTasks(c)

	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), service.VideoGenerationPermissionMessage())
	require.Zero(t, upstream.calls)
}

// 视频状态查询不受生视频开关影响，已提交的任务关掉开关后仍能取回结果。
func TestGrokMediaVideoLookupIgnoresVideoFlag(t *testing.T) {
	h, _, _, _ := newGrokMediaSlotHandler(t, false, false)
	c, w := grokMediaSlotContext(context.Background(), false)
	key, _ := middleware.GetAPIKeyFromContext(c)
	key.Group.AllowImageGeneration = false
	key.Group.AllowVideoGeneration = false

	h.GrokVideoStatus(c)

	require.NotEqual(t, http.StatusForbidden, w.Code, w.Body.String())
}
