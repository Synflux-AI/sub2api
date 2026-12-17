package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestModerationAutoBanOptIn(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		enabled   bool
	}{
		{"missing", "", false}, {"blank", "  ", false}, {"omitted", "{}", false},
		{"enabled", `{"auto_ban_enabled":true}`, true},
		{"disabled", `{"auto_ban_enabled":false}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := &contentModerationTestSettingRepo{values: map[string]string{}}
			if tc.raw != "" {
				settings.values[SettingKeyContentModerationConfig] = tc.raw
			}
			svc := &ContentModerationService{settingRepo: settings}
			cfg, err := svc.loadConfig(context.Background())
			require.NoError(t, err)
			require.Equal(t, tc.enabled, cfg.AutoBanEnabled)
			stat := ModerationKeyStat{ViolationCount: 100, BurstCount: 100, SevereCount: 100}
			require.Equal(t, tc.enabled, stat.BanReasonFor(cfg) != "")
			users := &contentModerationTestUserRepo{user: &User{ID: 1, Status: StatusActive, Role: RoleUser}}
			svc.userRepo = users
			svc.repo = &contentModerationTestRepo{}
			cfg.BanScope = "user"
			cfg.BanThreshold = 1
			event := newContentModerationFlaggedLog(1)
			svc.persistContentModerationLog(context.Background(), cfg, event, "", false, true)
			require.Equal(t, tc.enabled, event.AutoBanned)
			require.Equal(t, tc.enabled, users.user.Status == StatusDisabled)
			require.Equal(t, 1, event.ViolationCount)
		})
	}
}

type moderationAlertRepo struct {
	contentModerationTestRepo
	scope, reason string
}

func (r *moderationAlertRepo) RecordKeyViolation(ctx context.Context, cfg *ContentModerationConfig, event *ContentModerationLog, admin bool) (string, error) {
	event.ID = 1
	event.ViolationCount = 5
	event.AutoBanned = true
	event.AutoBannedScope = r.scope
	event.AutoBanReason = r.reason
	return "synthetic-key-value", r.CreateLog(ctx, event)
}

func TestModerationBanLark(t *testing.T) {
	for _, tc := range []struct{ name, policy, scope, reason, wantScope, wantReason, count string }{
		{"key", "api_key", "api_key", "burst", "API Key", "burst", "5"},
		{"escalation", "api_key", "user", "severe", "用户", "多 Key 升级（severe）", "5"},
		{"user", "user", "user", "", "用户", "cumulative", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &moderationAlertRepo{scope: tc.scope, reason: tc.reason}
			settings := &contentModerationTestSettingRepo{values: map[string]string{
				SettingKeySiteName: "测试站点", SettingKeyOpsLarkNotificationConfig: `{"enabled":true,"webhook_url":"https://example.com/hook"}`,
			}}
			users := &contentModerationTestUserRepo{user: &User{ID: 17, Status: StatusActive, Role: RoleUser}}
			svc := NewContentModerationService(settings, repo, nil, nil, users, nil, nil, nil)
			t.Cleanup(svc.Stop)
			requests := make(chan *http.Request, 1)
			release := make(chan struct{})
			releaseSend := sync.OnceFunc(func() { close(release) })
			defer releaseSend()
			svc.larkService = NewLarkServiceWithHTTPClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests <- req
				select {
				case <-release:
					if tc.name == "user" {
						return nil, context.DeadlineExceeded
					}
					return nil, errors.New("delivery failed")
				case <-req.Context().Done():
					return nil, req.Context().Err()
				}
			})})
			cfg := defaultContentModerationConfig()
			cfg.AutoBanEnabled = true
			cfg.BanScope = tc.policy
			cfg.BanThreshold = 1
			event := newContentModerationFlaggedLog(17)
			keyID := int64(23)
			event.APIKeyID = &keyID
			event.APIKeyName = "demo"
			event.UserEmail = "alice@example.com"
			event.TraceID = "trace-test"
			event.Action = "upstream_block"
			event.Model = "example-model"
			event.InputExcerpt = "private excerpt"
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			go func() {
				svc.persistContentModerationLog(ctx, cfg, event, "", false, true)
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("封禁等待了飞书响应")
			}
			cancel()
			require.True(t, event.AutoBanned)
			require.Len(t, repo.logs, 1)
			select {
			case req := <-requests:
				require.NoError(t, req.Context().Err())
				deadline, ok := req.Context().Deadline()
				require.True(t, ok)
				require.LessOrEqual(t, time.Until(deadline), larkHTTPTimeout)
				var payload struct{ Content struct{ Text string } }
				require.NoError(t, json.NewDecoder(req.Body).Decode(&payload))
				for _, field := range []string{"测试站点", "封禁范围：" + tc.wantScope, "封禁原因：" + tc.wantReason, "alice@example.com（ID 17）", "demo（ID 23）", "模型：example-model", "action：upstream_block", "trace_id：trace-test", "窗口内违规次数：" + tc.count, "北京时间 UTC+8"} {
					require.Contains(t, payload.Content.Text, field)
				}
				require.NotContains(t, payload.Content.Text, "synthetic-key-value")
				require.NotContains(t, payload.Content.Text, "private excerpt")
				releaseSend()
				select {
				case <-req.Context().Done():
				case <-time.After(2 * time.Second):
					t.Fatal("发送失败后未释放通知上下文")
				}
				require.True(t, repo.logs[0].AutoBanned)
				require.Equal(t, tc.scope, repo.logs[0].AutoBannedScope)
			case <-time.After(2 * time.Second):
				t.Fatal("未收到封禁通知")
			}
		})
	}
}

func TestModerationBanLarkTimeAndMissingKey(t *testing.T) {
	event := newContentModerationFlaggedLog(17)
	text := moderationBanMessage(event, "cumulative", time.Date(2025, 1, 1, 18, 30, 0, 0, time.UTC))
	require.Contains(t, text, "2025-01-02 02:30:00（北京时间 UTC+8）")
	require.Contains(t, text, "API Key：—")
}

func TestModerationBanLarkDisabled(t *testing.T) {
	settings := &contentModerationTestSettingRepo{values: map[string]string{}}
	svc := &ContentModerationService{settingRepo: settings, larkService: NewLarkServiceWithHTTPClient(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("未配置或停用时发送了飞书请求")
		return nil, nil
	})})}
	svc.sendModerationBan(context.Background(), "test")
	for _, raw := range []string{`{"enabled":false,"webhook_url":"https://example.com/hook"}`, `{"enabled":true,"alert":{"enabled":false},"webhook_url":"https://example.com/hook"}`, `{"enabled":true}`, `{"enabled":true,"mode":"app"}`} {
		settings.values[SettingKeyOpsLarkNotificationConfig] = raw
		svc.sendModerationBan(context.Background(), "test")
	}
}

type panicModerationSettingRepo struct {
	contentModerationTestSettingRepo
	panicked chan struct{}
}

func (r *panicModerationSettingRepo) GetValue(context.Context, string) (string, error) {
	close(r.panicked)
	panic("sensitive webhook panic value")
}

func TestModerationBanLarkRecoversFromDependencyPanic(t *testing.T) {
	previousLogger := slog.Default()
	logged := make(chan []byte, 1)
	slog.SetDefault(slog.New(slog.NewTextHandler(moderationLogWriter{logged}, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	repo := &panicModerationSettingRepo{panicked: make(chan struct{})}
	svc := &ContentModerationService{settingRepo: repo, larkService: NewLarkService()}
	event := newContentModerationFlaggedLog(1)
	svc.notifyModerationBan(event, "burst")
	select {
	case <-repo.panicked:
	case <-time.After(2 * time.Second):
		t.Fatal("飞书依赖未被调用")
	}
	select {
	case message := <-logged:
		require.Contains(t, string(message), "content_moderation.lark_notification_panicked")
		require.NotContains(t, string(message), "sensitive webhook panic value")
	case <-time.After(2 * time.Second):
		t.Fatal("panic 恢复日志未产生")
	}
}

type moderationLogWriter struct {
	logged chan []byte
}

func (w moderationLogWriter) Write(message []byte) (int, error) {
	w.logged <- append([]byte(nil), message...)
	return len(message), nil
}
