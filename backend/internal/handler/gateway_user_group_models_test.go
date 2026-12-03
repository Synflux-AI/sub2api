package handler

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// 用户建 Key 时看到的目录必须与 /v1/models 同源：OpenAI 分组启用 pinned Codex
// manifest 时按固定账号清单出列表，而不是回落到账号映射。
func TestUserGroupModelCatalogUsesPinnedCodexManifest(t *testing.T) {
	const groupID int64 = 501
	repo := &codexModelsFailoverAccountRepo{accounts: []service.Account{
		{
			ID:          1,
			Type:        service.AccountTypeAPIKey,
			Platform:    service.PlatformOpenAI,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 1,
			Credentials: map[string]any{
				"api_key":  "sk-test",
				"base_url": "https://upstream.example/v1",
			},
		},
	}}
	upstream := &codexModelsFailoverHTTPUpstream{
		firstBody: `{"object":"list","data":[{"id":"pinned-only-model"}]}`,
	}
	openAI := service.NewOpenAIGatewayService(
		repo,
		nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil, nil, nil, nil, nil,
		upstream,
		nil, nil, nil, nil, nil, nil, nil, nil,
	)

	h := newGatewayModelsHandlerForTest(repo)
	h.openAIGatewayService = openAI
	h.maxAccountSwitches = 1

	group := &service.Group{
		ID:                        groupID,
		Platform:                  service.PlatformOpenAI,
		CodexModelsManifestConfig: service.GroupCodexModelsManifestConfig{Enabled: true, AccountIDs: []int64{1}},
	}

	got := h.userGroupModelCatalog(context.Background(), group)
	require.Equal(t, []string{"pinned-only-model"}, got,
		"pinned manifest must be the picker source, not discovered account mappings")
}

// 没有可用固定账号时回落到调度目录，picker 不能因此变空。
func TestUserGroupModelCatalogFallsBackWithoutPinnedAccounts(t *testing.T) {
	const groupID int64 = 502
	repo := &codexModelsFailoverAccountRepo{accounts: []service.Account{
		{
			ID:       2,
			Type:     service.AccountTypeAPIKey,
			Platform: service.PlatformOpenAI,
			Credentials: map[string]any{
				"model_mapping": map[string]any{"gpt-4.1": "gpt-4.1"},
			},
		},
	}}
	openAI := service.NewOpenAIGatewayService(
		repo,
		nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil, nil, nil, nil, nil,
		&codexModelsFailoverHTTPUpstream{},
		nil, nil, nil, nil, nil, nil, nil, nil,
	)

	h := newGatewayModelsHandlerForTest(repo)
	h.openAIGatewayService = openAI
	h.maxAccountSwitches = 1

	group := &service.Group{
		ID:                        groupID,
		Platform:                  service.PlatformOpenAI,
		CodexModelsManifestConfig: service.GroupCodexModelsManifestConfig{Enabled: true},
	}

	got := h.userGroupModelCatalog(context.Background(), group)
	require.Contains(t, got, "gpt-4.1")
}
