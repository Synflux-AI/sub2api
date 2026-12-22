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
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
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

func TestExtractVolcengineUpstreamModelIDsKeepsOnlyMediaDomains(t *testing.T) {
	models, err := extractVolcengineUpstreamModelIDs([]byte(`{"object":"list","data":[
		{"id":"seedream-test-1","domain":"ImageGeneration"},
		{"id":"seedance-test-1","domain":"VideoGeneration"},
		{"id":"chat-test-1","domain":"LLM"},
		{"id":"vision-test-1","domain":"VLM"},
		{"id":"embedding-test-1","domain":"Embedding"},
		{"id":"unknown-domain-test","domain":""},
		{"id":" seedream-test-1 ","domain":"imagegeneration"},
		{"id":"","domain":"ImageGeneration"}
	]}`))
	require.NoError(t, err)
	require.Equal(t, []string{"seedance-test-1", "seedream-test-1", "unknown-domain-test"}, models)

	_, err = extractVolcengineUpstreamModelIDs([]byte(`not json`))
	require.Error(t, err)
}

func TestSyncUpstreamModelCatalogFetchesVolcengineArkModels(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: volcengineModelListResponse(`{"object":"list","data":[
		{"id":"seedream-test-2","domain":"ImageGeneration"},
		{"id":"chat-test-2","domain":"LLM"},
		{"id":"seedance-test-2","domain":"VideoGeneration"}
	]}`)}
	repo := &upstreamModelMetadataRepoStub{}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream, cfg: upstreamModelSyncTestConfig()}

	catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), volcengineModelSyncTestAccount("https://upstream.example.com/api/v3"))
	require.NoError(t, err)
	require.Equal(t, []string{"seedance-test-2", "seedream-test-2"}, catalog.Models)
	// 媒体模型不参与 Codex 能力补全：不访问元数据注册表、不写快照、不报不完整告警。
	require.Empty(t, catalog.Warnings)
	require.Nil(t, repo.updates)

	require.Len(t, upstream.requests, 1)
	req := upstream.requests[0]
	require.Equal(t, http.MethodGet, req.Method)
	require.Equal(t, "https://upstream.example.com/api/v3/models", req.URL.String())
	require.Equal(t, "Bearer test-ark-key", req.Header.Get("Authorization"))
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

func TestSyncUpstreamModelCatalogVolcengineReportsEmptyMediaCatalog(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: volcengineModelListResponse(`{"object":"list","data":[{"id":"chat-test-3","domain":"LLM"}]}`)}
	svc := &AccountTestService{httpUpstream: upstream, cfg: upstreamModelSyncTestConfig()}

	_, err := svc.SyncUpstreamModelCatalog(context.Background(), volcengineModelSyncTestAccount("https://upstream.example.com"))
	var syncErr *UpstreamModelSyncError
	require.ErrorAs(t, err, &syncErr)
	require.Equal(t, UpstreamModelSyncErrorUpstream, syncErr.Kind)
}
