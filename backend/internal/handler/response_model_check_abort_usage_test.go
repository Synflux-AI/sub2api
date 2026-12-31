//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// ── 后置校验中途拦截：handler 照常提交 Forward 带回的部分用量，并按结束原因免收客户费用 ──

type rmcAbortSettingRepo struct {
	service.SettingRepository
	raw string
}

func (r *rmcAbortSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	if key == service.SettingKeyResponseModelCheckConfig {
		return r.raw, nil
	}
	return "", service.ErrSettingNotFound
}

// installHandlerResponseModelCheckBlockAll 注册「全部拦截」的后置校验配置；测试结束换成未配置的
// provider（等同关闭），避免影响同包其他用例。
func installHandlerResponseModelCheckBlockAll(t *testing.T) {
	t.Helper()
	cfg := service.DefaultResponseModelCheckConfig()
	cfg.Mode = service.ResponseModelCheckModeBlock
	cfg.Rules = []service.ResponseModelCheckRule{{
		AllGroups:   true,
		ModelFilter: service.ContentModerationModelFilter{Type: "all"},
		UserFilter:  service.ContentModerationUserFilter{Mode: "all"},
		Block:       true,
	}}
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	service.NewContentModerationService(&rmcAbortSettingRepo{raw: string(raw)}, nil, nil, nil, nil, nil, nil, nil)
	t.Cleanup(func() {
		service.NewContentModerationService(nil, nil, nil, nil, nil, nil, nil, nil)
	})
}

type rmcAbortStreamUpstream struct {
	service.HTTPUpstream
	body string
}

func (u *rmcAbortStreamUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if req.Body != nil {
		_, _ = io.ReadAll(req.Body)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(u.body)),
	}, nil
}

func rmcAbortGeminiChunk(model, text string) string {
	return `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"` + text + `"}]}}],` +
		`"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5},"modelVersion":"` + model + `"}` + "\n\n"
}

func newRMCAbortGeminiEnv(t *testing.T, upstreamBody string) *cachedBillingEnv {
	t.Helper()
	env := newCachedBillingEnv(t, 500, 951)
	env.accounts[951].Credentials = map[string]any{"api_key": "gemini-key-951"}
	env.h.geminiCompatService = service.NewGeminiMessagesCompatService(
		&cachedBillingAccountRepo{accounts: env.accounts},
		nil, nil, nil, nil, nil, &rmcAbortStreamUpstream{body: upstreamBody}, nil, &config.Config{}, nil,
	)
	return env
}

func requireRMCAbortUsageWaived(t *testing.T, env *cachedBillingEnv) {
	t.Helper()
	env.waitForUsage(t, 1)
	logEntry := env.usage.first()
	require.Equal(t, 3, logEntry.InputTokens)
	require.Equal(t, 2, logEntry.OutputTokens)
	require.Zero(t, logEntry.ActualCost, "customer cost is waived for a response-model-check abort")
	require.NotNil(t, logEntry.BillingWaivedReason)
	require.Equal(t, service.BillingWaivedReasonResponseModelMismatch, *logEntry.BillingWaivedReason)
}

func TestGeminiV1BetaModels_ResponseModelCheckAbortRecordsWaivedUsage(t *testing.T) {
	installHandlerResponseModelCheckBlockAll(t)
	env := newRMCAbortGeminiEnv(t, rmcAbortGeminiChunk("gemini-2.5-pro", "hello")+rmcAbortGeminiChunk("gemini-test-flash", " world"))

	rec := env.serve(
		http.MethodPost,
		"/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		gin.Params{{Key: "modelAction", Value: "/gemini-2.5-pro:streamGenerateContent"}},
		env.h.GeminiV1BetaModels,
	)
	require.Contains(t, rec.Body.String(), "hello")
	require.NotContains(t, rec.Body.String(), " world")
	requireRMCAbortUsageWaived(t, env)
}

func TestGeminiV1BetaInteractions_ResponseModelCheckAbortRecordsWaivedUsage(t *testing.T) {
	installHandlerResponseModelCheckBlockAll(t)
	body := `data: {"event_type":"interaction.created","interaction":{"id":"v1_rmc","model":"gemini-2.5-pro","status":"in_progress"}}` + "\n\n" +
		`data: {"event_type":"interaction.completed","interaction":{"id":"v1_rmc","model":"gemini-test-flash","status":"completed","usage":{"total_input_tokens":3,"total_output_tokens":2}}}` + "\n\n"
	env := newRMCAbortGeminiEnv(t, body)

	rec := env.serve(
		http.MethodPost,
		"/v1beta/interactions",
		`{"model":"models/gemini-2.5-pro","stream":true,"input":"hi"}`,
		nil,
		env.h.GeminiV1BetaInteractions,
	)
	require.Contains(t, rec.Body.String(), "interaction.created")
	require.Contains(t, rec.Body.String(), "event: error")
	requireRMCAbortUsageWaived(t, env)
}

func TestGatewayMessagesGeminiGroup_ResponseModelCheckAbortRecordsWaivedUsage(t *testing.T) {
	installHandlerResponseModelCheckBlockAll(t)
	env := newRMCAbortGeminiEnv(t, rmcAbortGeminiChunk("gemini-2.5-pro", "hello")+rmcAbortGeminiChunk("gemini-test-flash", " world"))

	rec := env.serve(
		http.MethodPost,
		"/v1/messages",
		`{"model":"gemini-2.5-pro","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`,
		nil,
		env.h.Messages,
	)
	require.Contains(t, rec.Body.String(), "event: error")
	require.NotContains(t, rec.Body.String(), "message_stop")
	requireRMCAbortUsageWaived(t, env)
}
