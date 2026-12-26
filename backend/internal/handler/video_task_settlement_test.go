//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

// Grok 视频创建：上游确认后写入 video_tasks（绑定账号、冻结单价），不写 Redis 计费快照。
func TestGrokVideoCreatePersistsTaskForSettlement(t *testing.T) {
	h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false)
	var owner int64
	upstream.call = func(_ *http.Request, id int64) (*http.Response, error) {
		owner = id
		return jsonResponse(200, `{"request_id":"grok-new","status":"pending"}`), nil
	}
	c, w := grokMediaSlotContext(context.Background(), true)
	c.Request.Header.Set("X-Linky-Ingress-Host", "Edge.Example.com")
	c.Request.Header.Set("X-Linky-Ingress-Node", "edge-node-01")
	c.Request.Header.Set("X-Claude-Code-Agent-Id", "agent-video-1")
	h.GrokVideoGeneration(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	slots.assertReleased(t)

	task, err := bindings.tasks.GetByProviderTaskKey(context.Background(), service.VideoTaskProviderGrok, "grok-new")
	require.NoError(t, err)
	require.NotNil(t, task)
	require.Equal(t, owner, task.AccountID)
	require.Equal(t, "grok-new", task.UpstreamTaskID)
	require.Equal(t, service.VideoTaskStatusPending, task.Status)
	require.Equal(t, 6, task.RequestedDurationSeconds)
	require.Equal(t, "480p", task.RequestedResolution, "xAI default resolution")
	require.Equal(t, 15, task.DurationMaxSeconds)
	require.NotNil(t, service.PriceSnapshotFromMap(task.PriceSnapshot))
	require.Empty(t, bindings.pending)
	require.Equal(t, "edge.example.com", task.RequestSnapshot["ingress_host"], "后台结算要靠快照恢复入口来源")
	require.Equal(t, "edge-node-01", task.RequestSnapshot["ingress_node"])
	require.Equal(t, "agent-video-1", task.RequestSnapshot["agent_id"])
}

// 上游明确拒绝创建：任务终止为 create_failed，不占用任务 ID。
func TestGrokVideoCreateRejectedLeavesNoTrackedTask(t *testing.T) {
	h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false)
	upstream.call = func(*http.Request, int64) (*http.Response, error) {
		return jsonResponse(400, `{"error":{"message":"bad prompt"}}`), nil
	}
	c, w := grokMediaSlotContext(context.Background(), true)
	h.GrokVideoGeneration(c)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	slots.assertReleased(t)
	var failed int
	for _, task := range bindings.tasks.All() {
		if task.LocalID == "seed-task" {
			continue
		}
		require.Equal(t, service.VideoTaskStatusCreateFailed, task.Status)
		require.Empty(t, task.TaskKey)
		failed++
	}
	require.Equal(t, 1, failed)
}

// Seedance DELETE：已成功的任务先进入结算再转发删除（避免删除后漏收）；排队中的任务取消并终止。
func TestSeedanceDeleteSettlesSucceededAndCancelsQueued(t *testing.T) {
	for _, tc := range []struct {
		name, status, wantStatus string
	}{
		{"succeeded", "succeeded", service.VideoTaskStatusSettling},
		{"queued", "queued", service.VideoTaskStatusCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false, service.PlatformVolcengine)
			snap := (&service.VideoTaskPriceSnapshot{BillingMode: service.VideoTaskBillingModePerSecond, PerSecond: map[string]float64{"720p": 0.2}, Multiplier: 1}).Map()
			seeded := bindings.tasks.Seed(&service.VideoTask{Provider: service.VideoTaskProviderSeedance, TaskKey: "seedance:task-del", UpstreamTaskID: "task-del",
				LocalID: "del", UserID: 10, APIKeyID: 20, GroupID: 24, AccountID: 1, Status: service.VideoTaskStatusPending,
				Model: "doubao-seedance", BillingMode: service.VideoTaskBillingModePerSecond, RequestedResolution: "720p",
				RequestedDurationSeconds: 5, DurationMaxSeconds: service.SeedanceMaxBillingDurationSeconds, PriceSnapshot: snap})
			var methods []string
			upstream.call = func(req *http.Request, _ int64) (*http.Response, error) {
				methods = append(methods, req.Method)
				if req.Method == http.MethodDelete {
					return jsonResponse(200, `{}`), nil
				}
				return jsonResponse(200, `{"id":"task-del","status":"`+tc.status+`","duration":5,"resolution":"720p"}`), nil
			}
			c, w := grokMediaSlotContext(context.Background(), false)
			key, _ := middleware.GetAPIKeyFromContext(c)
			key.Group.Platform = service.PlatformVolcengine
			c.Request = httptest.NewRequest(http.MethodDelete, "/api/v3/contents/generations/tasks/task-del", nil)
			c.Params = gin.Params{{Key: "task_id", Value: "task-del"}}
			h.SeedanceTasks(c)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			slots.assertReleased(t)
			require.Equal(t, []string{http.MethodGet, http.MethodDelete}, methods, "status is checked before deleting")
			got := bindings.tasks.Get(seeded.ID)
			require.Equal(t, tc.wantStatus, got.Status)
			if tc.wantStatus == service.VideoTaskStatusSettling {
				require.EqualValues(t, 5, got.ObservedUnits["duration_seconds"])
			}
		})
	}
}

// 查询归属：其他分组（API Key 被移动后）不能访问原分组创建的任务。
func TestVideoLookupRequiresSameGroup(t *testing.T) {
	h, _, _, upstream := newGrokMediaSlotHandler(t, false, false)
	c, w := grokMediaSlotContext(context.Background(), false)
	key, _ := middleware.GetAPIKeyFromContext(c)
	other := int64(25)
	key.GroupID = &other
	before := upstream.calls
	h.GrokVideoStatus(c)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	require.Equal(t, before, upstream.calls)
}
