//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ingresssource"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func seedanceTestAccount() *Account {
	return &Account{ID: 9, Platform: PlatformVolcengine, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_key": "ark-secret", "base_url": "https://ark.cn-beijing.volces.com/api/v3",
		"model_mapping": map[string]any{"video": "ep-seedance"},
	}}
}

func TestSeedanceNativeForwarding(t *testing.T) {
	body := []byte(`{"model":"video","content":[{"type":"text","text":"waves"},{"type":"image_url","image_url":{"url":"https://example.com/first.png"},"role":"first_frame"},{"type":"audio_url","audio_url":{"url":"https://example.com/audio.mp3"}}],"duration":-1,"generate_audio":true,"future_field":{"keep":true}}`)
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"id":"task-1"}`)}
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	c, w := grokMediaContentTestContext(http.MethodPost, "/api/v3/contents/generations/tasks", nil)
	result, err := svc.ForwardSeedance(context.Background(), c, seedanceTestAccount(), SeedanceEndpointCreate, VideoTaskOwner{}, "", body)
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"task-1"}`, w.Body.String())
	require.Equal(t, "seedance:task-1", result.ResponseID)
	require.Zero(t, result.Usage.OutputTokens)
	require.Equal(t, "video", result.BillingModel)
	require.Equal(t, "ep-seedance", result.UpstreamModel)
	require.Equal(t, "https://ark.cn-beijing.volces.com/api/v3/contents/generations/tasks", upstream.request.URL.String())
	require.Equal(t, "Bearer ark-secret", upstream.request.Header.Get("Authorization"))
	forwarded, err := io.ReadAll(upstream.request.Body)
	require.NoError(t, err)
	require.Equal(t, "ep-seedance", gjson.GetBytes(forwarded, "model").String())
	for _, field := range []string{"content", "duration", "generate_audio", "future_field"} {
		require.Equal(t, gjson.GetBytes(body, field).Raw, gjson.GetBytes(forwarded, field).Raw)
	}
}

func TestSeedanceStatusAndDelete(t *testing.T) {
	for _, status := range []string{"queued", "running", "failed", "cancelled", "expired", "succeeded"} {
		t.Run(status, func(t *testing.T) {
			body := `{"id":"task-1","status":"` + status + `","model":"ep-seedance","content":{"video_url":"https://cdn.example/video.mp4"},"usage":{"completion_tokens":12345}}`
			upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(body)}
			svc := &OpenAIGatewayService{httpUpstream: upstream}
			c, w := grokMediaContentTestContext(http.MethodGet, "/api/v3/contents/generations/tasks/task-1", nil)
			result, err := svc.ForwardSeedance(context.Background(), c, seedanceTestAccount(), SeedanceEndpointStatus, VideoTaskOwner{}, "seedance:task-1", nil)
			require.NoError(t, err)
			require.NotContains(t, w.Body.String(), "cdn.example", "upstream video URL must not leak")
			require.Equal(t, "http://example.com/api/v3/contents/generations/tasks/task-1/content", gjson.Get(w.Body.String(), "content.video_url").String())
			require.Equal(t, status, gjson.Get(w.Body.String(), "status").String())
			require.Equal(t, "/api/v3/contents/generations/tasks/task-1", upstream.request.URL.Path)
			if status == "succeeded" {
				require.Equal(t, 12345, result.Usage.OutputTokens)
				require.True(t, result.VideoTaskSucceeded)
			} else {
				require.Zero(t, result.Usage.OutputTokens)
				require.False(t, result.VideoTaskSucceeded)
			}
			require.Zero(t, result.VideoCount, "without a per-second snapshot Seedance stays on token billing")
		})
	}
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse("")}
	upstream.response.StatusCode = http.StatusNoContent
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	c, w := grokMediaContentTestContext(http.MethodDelete, "/api/v3/contents/generations/tasks/task-1", nil)
	_, err := svc.ForwardSeedance(context.Background(), c, seedanceTestAccount(), SeedanceEndpointDelete, VideoTaskOwner{}, "seedance:task-1", nil)
	require.NoError(t, err)
	require.Equal(t, http.MethodDelete, upstream.request.Method)
	require.Equal(t, http.StatusNoContent, w.Code)
}

func TestSeedanceValidationAndCapability(t *testing.T) {
	for _, body := range []string{`{`, `[]`, `{}`, `{"model":12,"content":[{}]}`, `{"model":"x","content":[]}`} {
		_, err := ParseSeedanceRequest([]byte(body))
		require.Error(t, err)
	}
	info, err := ParseSeedanceRequest([]byte(`{"model":"x","content":[{"type":"text","text":"first"},{"type":"text","text":"second"},{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}`))
	require.NoError(t, err)
	require.Contains(t, string(info.ModerationBody()), "first")
	require.Contains(t, string(info.ModerationBody()), "second")
	require.Contains(t, string(info.ModerationBody()), "https://example.com/a.png")
	for _, id := range []string{"", "..", "a/b", "a?b", "a#b", "%2e%2e"} {
		_, err := buildSeedanceURL("https://example.com", SeedanceEndpointStatus, id)
		require.Error(t, err, id)
	}
	for _, base := range []string{"https://example.com", "https://example.com/api/v3/", "https://example.com/v3"} {
		url, err := buildSeedanceURL(base, SeedanceEndpointCreate, "")
		require.NoError(t, err)
		require.NotContains(t, url, "/v3/api/v3")
	}
	a := seedanceTestAccount()
	require.True(t, a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedance))
	a.Type = AccountTypeOAuth
	require.False(t, a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedance))
	a.Type = AccountTypeAPIKey
	delete(a.Credentials, "base_url")
	require.False(t, a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedance))
}

// Seedance 只由 volcengine 账号承接：OpenAI 账号即便勾选了 seedance 能力也不再选中。
func TestSeedanceRequiresVolcenginePlatform(t *testing.T) {
	openai := &Account{ID: 10, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_key": "sk-test", "base_url": "https://upstream.example.com/api/v3",
		"openai_capabilities": []string{"seedance"},
	}}
	require.False(t, openai.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedance))

	svc := &OpenAIGatewayService{httpUpstream: &grokMediaContentUpstreamStub{}}
	c, _ := grokMediaContentTestContext(http.MethodPost, "/api/v3/contents/generations/tasks", nil)
	_, err := svc.ForwardSeedance(context.Background(), c, openai, SeedanceEndpointCreate, VideoTaskOwner{}, "", []byte(`{"model":"video","content":[{"type":"text","text":"waves"}]}`))
	require.Error(t, err)
}

func TestSeedancePreservesUpstreamErrorsWithoutRetry(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"error":{"code":"QuotaExceeded","message":"quota exhausted"}}`)}
	upstream.response.StatusCode = 429
	svc := &OpenAIGatewayService{httpUpstream: upstream}
	c, w := grokMediaContentTestContext(http.MethodPost, "/api/v3/contents/generations/tasks", nil)
	_, err := svc.ForwardSeedance(context.Background(), c, seedanceTestAccount(), SeedanceEndpointCreate, VideoTaskOwner{}, "", []byte(`{"model":"video","content":[{"type":"text","text":"waves"}]}`))
	require.Error(t, err)
	require.Equal(t, 429, w.Code)
	require.Contains(t, w.Body.String(), "QuotaExceeded")
	require.Len(t, upstream.requests, 1)
}

func TestSeedanceContentProxyURLIngressHost(t *testing.T) {
	prefixes := []string{"/api/v3", "/v3", "/v1", ""}
	cases := []struct {
		name        string
		ingressHost string
		proto       string
		wantHost    string
		wantScheme  string
	}{
		{name: "ingress host preferred", ingressHost: "api.example.com", proto: "https", wantHost: "api.example.com", wantScheme: "https"},
		{name: "ingress host normalized", ingressHost: "  API.Example.COM ", proto: "https", wantHost: "api.example.com", wantScheme: "https"},
		{name: "ingress host with port", ingressHost: "api.example.com:8443", proto: "https", wantHost: "api.example.com:8443", wantScheme: "https"},
		{name: "ingress ipv6 with port", ingressHost: "[2001:db8::1]:8443", wantHost: "[2001:db8::1]:8443", wantScheme: "http"},
		{name: "no ingress falls back to host", wantHost: "origin.example.com", wantScheme: "http"},
		{name: "no ingress keeps forwarded proto", proto: "https", wantHost: "origin.example.com", wantScheme: "https"},
		{name: "ingress with path rejected", ingressHost: "api.example.com/evil", proto: "https", wantHost: "origin.example.com", wantScheme: "https"},
		{name: "ingress with userinfo rejected", ingressHost: "user@api.example.com", wantHost: "origin.example.com", wantScheme: "http"},
		{name: "ingress with query rejected", ingressHost: "api.example.com?x=1", wantHost: "origin.example.com", wantScheme: "http"},
		{name: "ingress with fragment rejected", ingressHost: "api.example.com#x", wantHost: "origin.example.com", wantScheme: "http"},
		{name: "ingress with scheme rejected", ingressHost: "https://api.example.com", wantHost: "origin.example.com", wantScheme: "http"},
		{name: "ingress with backslash rejected", ingressHost: `api.example.com\evil`, wantHost: "origin.example.com", wantScheme: "http"},
		{name: "ingress with bad port rejected", ingressHost: "api.example.com:abc", wantHost: "origin.example.com", wantScheme: "http"},
		{name: "ingress port only rejected", ingressHost: ":8443", wantHost: "origin.example.com", wantScheme: "http"},
	}
	for _, prefix := range prefixes {
		for _, tc := range cases {
			t.Run(prefix+"/"+tc.name, func(t *testing.T) {
				headers := map[string]string{}
				if tc.proto != "" {
					headers["X-Forwarded-Proto"] = tc.proto
				}
				c, _ := grokMediaContentTestContext(http.MethodGet, prefix+"/contents/generations/tasks/task-1", headers)
				c.Request.Host = "origin.example.com"
				if tc.ingressHost != "" {
					c.Request = c.Request.WithContext(ingresssource.WithContext(c.Request.Context(), tc.ingressHost, ""))
				}
				want := tc.wantScheme + "://" + tc.wantHost + prefix + "/contents/generations/tasks/task-1/content"
				require.Equal(t, want, seedanceContentProxyURL(c, "task-1"))
			})
		}
	}
}

func TestSeedanceStatusVideoURLUsesIngressHost(t *testing.T) {
	svc := &OpenAIGatewayService{httpUpstream: &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"id":"task-1","status":"succeeded","content":{"video_url":"https://upstream.example.com/v.mp4"},"usage":{"completion_tokens":1}}`)}}
	c, w := grokMediaContentTestContext(http.MethodGet, "/api/v3/contents/generations/tasks/task-1", map[string]string{"X-Forwarded-Proto": "https"})
	c.Request.Host = "origin.example.com"
	c.Request = c.Request.WithContext(ingresssource.WithContext(c.Request.Context(), "api.example.com", ""))
	_, err := svc.ForwardSeedance(c.Request.Context(), c, seedanceTestAccount(), SeedanceEndpointStatus, VideoTaskOwner{}, "seedance:task-1", nil)
	require.NoError(t, err)
	require.Equal(t, "https://api.example.com/api/v3/contents/generations/tasks/task-1/content", gjson.Get(w.Body.String(), "content.video_url").String())
	require.NotContains(t, w.Body.String(), "origin.example.com")
}
