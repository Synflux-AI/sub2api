package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func volcengineModelSyncTestAccount(baseURL string) *Account {
	return &Account{
		ID: 301, Platform: PlatformVolcengine, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "test-ark-key", "base_url": baseURL},
	}
}

func volcengineModelListResponse(body string) *http.Response {
	return volcengineModelListResponseWithStatus(http.StatusOK, "application/json", body)
}

func volcengineModelListResponseWithStatus(statusCode int, contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: statusCode,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func volcengineRequestURLs(requests []*http.Request) []string {
	urls := make([]string, 0, len(requests))
	for _, req := range requests {
		urls = append(urls, req.URL.String())
	}
	return urls
}

func TestBuildVolcengineModelsURLAcceptsAllBaseURLForms(t *testing.T) {
	for _, base := range []string{
		"https://upstream.example.com",
		"https://upstream.example.com/",
		"https://upstream.example.com/api/v3",
		"https://upstream.example.com/api/v3/",
	} {
		require.Equal(t, "https://upstream.example.com/api/v3/models", buildVolcengineModelsURL(base), base)
	}
	require.Equal(t, "https://proxy.example.com/ark/v3/models", buildVolcengineModelsURL("https://proxy.example.com/ark/v3"))
}

func TestBuildVolcengineOpenAICompatModelsURLStripsArkSuffix(t *testing.T) {
	for _, base := range []string{
		"https://relay.example.com",
		"https://relay.example.com/",
		"https://relay.example.com/api/v3",
		"https://relay.example.com/api/v3/",
		"https://relay.example.com/v3",
		"https://relay.example.com/v1",
	} {
		require.Equal(t, "https://relay.example.com/v1/models", buildVolcengineOpenAICompatModelsURL(base), base)
	}
	require.Equal(t, "https://relay.example.com/prefix/v1/models", buildVolcengineOpenAICompatModelsURL("https://relay.example.com/prefix/api/v3"))
}

func TestSyncUpstreamModelCatalogFetchesAllVolcengineArkModels(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: volcengineModelListResponse(`{"object":"list","data":[
		{"id":"seedream-test-2","domain":"ImageGeneration"},
		{"id":"chat-test-2","domain":"LLM"},
		{"id":"seedance-test-2","domain":"VideoGeneration"},
		{"id":"no-domain-test-2"}
	]}`)}
	repo := &upstreamModelMetadataRepoStub{}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream, cfg: upstreamModelSyncTestConfig()}

	catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), volcengineModelSyncTestAccount("https://upstream.example.com/api/v3"))
	require.NoError(t, err)
	// 同步 key 可用的全部模型，不按 domain 过滤。
	require.Equal(t, []string{"chat-test-2", "no-domain-test-2", "seedance-test-2", "seedream-test-2"}, catalog.Models)
	// volcengine 不参与 Codex 能力补全：不访问元数据注册表、不写快照、不报不完整告警。
	require.Empty(t, catalog.Warnings)
	require.Nil(t, repo.updates)

	require.Len(t, upstream.requests, 1)
	req := upstream.requests[0]
	require.Equal(t, http.MethodGet, req.Method)
	require.Equal(t, "https://upstream.example.com/api/v3/models", req.URL.String())
	require.Equal(t, "Bearer test-ark-key", req.Header.Get("Authorization"))
}

func TestSyncUpstreamModelCatalogVolcengineFallsBackToOpenAICompatModels(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first *http.Response
	}{
		{name: "ark path not found", first: volcengineModelListResponseWithStatus(http.StatusNotFound, "application/json", `{"error":{"message":"not found"}}`)},
		{name: "ark path method not allowed", first: volcengineModelListResponseWithStatus(http.StatusMethodNotAllowed, "text/plain", "method not allowed")},
		{name: "ark path served html page", first: volcengineModelListResponseWithStatus(http.StatusOK, "text/html", "<!doctype html><html><body></body></html>")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{responses: []*http.Response{
				tc.first,
				volcengineModelListResponse(`{"object":"list","data":[{"id":"seedance-test-4"},{"id":"chat-test-4"}]}`),
			}}
			repo := &upstreamModelMetadataRepoStub{}
			svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream, cfg: upstreamModelSyncTestConfig()}

			catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), volcengineModelSyncTestAccount("https://relay.example.com"))
			require.NoError(t, err)
			require.Equal(t, []string{"chat-test-4", "seedance-test-4"}, catalog.Models)
			require.Empty(t, catalog.DiscoverySource)
			require.Nil(t, repo.updates)

			require.Equal(t, []string{
				"https://relay.example.com/api/v3/models",
				"https://relay.example.com/v1/models",
			}, volcengineRequestURLs(upstream.requests))
			for _, req := range upstream.requests {
				require.Equal(t, "Bearer test-ark-key", req.Header.Get("Authorization"))
			}
		})
	}
}

func TestSyncUpstreamModelCatalogVolcengineDoesNotFallBackOnAuthOrServerErrors(t *testing.T) {
	for _, statusCode := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusBadGateway} {
		t.Run(http.StatusText(statusCode), func(t *testing.T) {
			upstream := &httpUpstreamRecorder{resp: volcengineModelListResponseWithStatus(statusCode, "application/json", `{"error":{}}`)}
			svc := &AccountTestService{httpUpstream: upstream, cfg: upstreamModelSyncTestConfig()}

			_, err := svc.SyncUpstreamModelCatalog(context.Background(), volcengineModelSyncTestAccount("https://relay.example.com"))
			var syncErr *UpstreamModelSyncError
			require.ErrorAs(t, err, &syncErr)
			require.Equal(t, statusCode, syncErr.StatusCode)
			require.Len(t, upstream.requests, 1)
		})
	}
}

func TestSyncUpstreamModelCatalogVolcengineReportsMissingModelListInsteadOfConfiguredFallback(t *testing.T) {
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		volcengineModelListResponseWithStatus(http.StatusNotFound, "application/json", `{}`),
		volcengineModelListResponseWithStatus(http.StatusNotFound, "application/json", `{}`),
	}}
	repo := &upstreamModelMetadataRepoStub{}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream, cfg: upstreamModelSyncTestConfig()}
	account := volcengineModelSyncTestAccount("https://relay.example.com/api/v3")
	// 已配置白名单不得被当作上游结果返回。
	account.Credentials["model_mapping"] = map[string]any{"seedream-test-5": "seedream-test-5"}

	catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), account)
	require.Nil(t, catalog)
	var syncErr *UpstreamModelSyncError
	require.ErrorAs(t, err, &syncErr)
	require.Equal(t, UpstreamModelSyncErrorUpstream, syncErr.Kind)
	require.Contains(t, syncErr.SafeMessage(), "/api/v3/models (HTTP 404)")
	require.Contains(t, syncErr.SafeMessage(), "/v1/models (HTTP 404)")
	require.NotContains(t, syncErr.SafeMessage(), "relay.example.com")
	require.Nil(t, repo.updates)
	require.Equal(t, []string{
		"https://relay.example.com/api/v3/models",
		"https://relay.example.com/v1/models",
	}, volcengineRequestURLs(upstream.requests))
}

func TestSyncUpstreamModelCatalogVolcengineRequiresBaseURLAndAPIKey(t *testing.T) {
	for _, tc := range []struct {
		name        string
		credentials map[string]any
	}{
		{name: "missing base url", credentials: map[string]any{"api_key": "test-ark-key"}},
		{name: "missing api key", credentials: map[string]any{"base_url": "https://upstream.example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{}
			svc := &AccountTestService{httpUpstream: upstream, cfg: upstreamModelSyncTestConfig()}
			_, err := svc.SyncUpstreamModelCatalog(context.Background(), &Account{
				Platform: PlatformVolcengine, Type: AccountTypeAPIKey, Credentials: tc.credentials,
			})
			var syncErr *UpstreamModelSyncError
			require.ErrorAs(t, err, &syncErr)
			require.Equal(t, UpstreamModelSyncErrorConfiguration, syncErr.Kind)
			require.Empty(t, upstream.requests)
		})
	}
}

func TestSyncUpstreamModelCatalogVolcengineReportsEmptyCatalogWithoutFallback(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: volcengineModelListResponse(`{"object":"list","data":[]}`)}
	svc := &AccountTestService{httpUpstream: upstream, cfg: upstreamModelSyncTestConfig()}

	_, err := svc.SyncUpstreamModelCatalog(context.Background(), volcengineModelSyncTestAccount("https://upstream.example.com"))
	var syncErr *UpstreamModelSyncError
	require.ErrorAs(t, err, &syncErr)
	require.Equal(t, UpstreamModelSyncErrorUpstream, syncErr.Kind)
	require.Len(t, upstream.requests, 1)
}
