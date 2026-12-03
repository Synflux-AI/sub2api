//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// Key 级模型白名单：创建与更新都要归一化，nil 不动，关闭即清空。

type modelAllowlistAPIKeyRepoStub struct {
	*apiKeyRepoStub
	createdKey   *APIKey
	currentKey   *APIKey
	updatedKey   *APIKey
	updateFields APIKeyUpdateFields
}

func (s *modelAllowlistAPIKeyRepoStub) Create(_ context.Context, key *APIKey) error {
	s.createdKey = key
	key.ID = 99
	return nil
}

func (s *modelAllowlistAPIKeyRepoStub) GetByID(context.Context, int64) (*APIKey, error) {
	clone := *s.currentKey
	return &clone, nil
}

func (s *modelAllowlistAPIKeyRepoStub) Update(_ context.Context, key *APIKey, fields APIKeyUpdateFields) error {
	s.updatedKey = key
	s.updateFields = fields
	return nil
}

func newModelAllowlistAPIKeyService(key *APIKey) (*APIKeyService, *modelAllowlistAPIKeyRepoStub) {
	repo := &modelAllowlistAPIKeyRepoStub{apiKeyRepoStub: &apiKeyRepoStub{}, currentKey: key}
	svc := &APIKeyService{
		apiKeyRepo: repo,
		userRepo:   &userRepoStub{user: &User{ID: 7}},
		cfg:        &config.Config{},
	}
	return svc, repo
}

func TestAPIKeyCreate_NormalizesModelAllowlist(t *testing.T) {
	svc, repo := newModelAllowlistAPIKeyService(nil)

	key, err := svc.Create(context.Background(), 7, CreateAPIKeyRequest{
		Name: "k",
		ModelAllowlist: &GroupModelAllowlist{
			Enabled: true,
			Models:  []string{" gpt-5.4 ", "GPT-5.4", "gpt-5.5-*"},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, repo.createdKey)
	require.True(t, key.ModelAllowlist.Enabled)
	require.Equal(t, []string{"gpt-5.4", "gpt-5.5-*"}, key.ModelAllowlist.Models)
}

func TestAPIKeyCreate_RejectsEnabledEmptyModelAllowlist(t *testing.T) {
	svc, repo := newModelAllowlistAPIKeyService(nil)

	_, err := svc.Create(context.Background(), 7, CreateAPIKeyRequest{
		Name:           "k",
		ModelAllowlist: &GroupModelAllowlist{Enabled: true},
	})
	require.Error(t, err)
	require.Nil(t, repo.createdKey, "配置非法时不得落库")
}

func TestAPIKeyUpdate_ModelAllowlistNilLeavesUnchanged(t *testing.T) {
	svc, repo := newModelAllowlistAPIKeyService(&APIKey{
		ID: 1, UserID: 7, Key: "sk-test", Status: StatusActive,
		ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"gpt-5.4"}},
	})

	key, err := svc.Update(context.Background(), 1, 7, UpdateAPIKeyRequest{})
	require.NoError(t, err)
	require.False(t, repo.updateFields.ModelAllowlist, "nil 不应写入 model_allowlist 列")
	require.Equal(t, []string{"gpt-5.4"}, key.ModelAllowlist.Models)
}

func TestAPIKeyUpdate_ModelAllowlistNormalizesAndWrites(t *testing.T) {
	svc, repo := newModelAllowlistAPIKeyService(&APIKey{
		ID: 1, UserID: 7, Key: "sk-test", Status: StatusActive,
	})

	key, err := svc.Update(context.Background(), 1, 7, UpdateAPIKeyRequest{
		ModelAllowlist: &GroupModelAllowlist{
			Enabled: true,
			Models:  []string{"claude-sonnet-4.5", " claude-sonnet-4.5 ", "claude-opus-4.6"},
		},
	})
	require.NoError(t, err)
	require.True(t, repo.updateFields.ModelAllowlist)
	require.True(t, key.ModelAllowlist.Enabled)
	require.Equal(t, []string{"claude-sonnet-4.5", "claude-opus-4.6"}, key.ModelAllowlist.Models)
}

func TestAPIKeyUpdate_ModelAllowlistDisabledClears(t *testing.T) {
	svc, repo := newModelAllowlistAPIKeyService(&APIKey{
		ID: 1, UserID: 7, Key: "sk-test", Status: StatusActive,
		ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"gpt-5.4"}},
	})

	key, err := svc.Update(context.Background(), 1, 7, UpdateAPIKeyRequest{
		ModelAllowlist: &GroupModelAllowlist{Enabled: false},
	})
	require.NoError(t, err)
	require.True(t, repo.updateFields.ModelAllowlist)
	require.False(t, key.ModelAllowlist.Enabled)
	require.Empty(t, key.ModelAllowlist.Models)
}

func TestAPIKeyUpdate_RejectsEnabledEmptyModelAllowlist(t *testing.T) {
	svc, repo := newModelAllowlistAPIKeyService(&APIKey{
		ID: 1, UserID: 7, Key: "sk-test", Status: StatusActive,
	})

	_, err := svc.Update(context.Background(), 1, 7, UpdateAPIKeyRequest{
		ModelAllowlist: &GroupModelAllowlist{Enabled: true, Models: []string{"   "}},
	})
	require.Error(t, err)
	require.False(t, repo.updateFields.ModelAllowlist)
}

// Key 级白名单是用户自助写入的，却参与每个请求的准入匹配；
// 必须有硬上限，避免单把 Key 塞几万条把鉴权热路径拖垮。
func TestAPIKeyCreate_RejectsOversizedModelAllowlist(t *testing.T) {
	svc, repo := newModelAllowlistAPIKeyService(nil)

	models := make([]string, apiKeyModelAllowlistMaxEntries+1)
	for i := range models {
		models[i] = fmt.Sprintf("model-%d", i)
	}

	_, err := svc.Create(context.Background(), 7, CreateAPIKeyRequest{
		Name:           "k",
		ModelAllowlist: &GroupModelAllowlist{Enabled: true, Models: models},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "model allowlist")
	require.Nil(t, repo.createdKey, "超限时不得落库")
}

func TestAPIKeyCreate_AcceptsModelAllowlistAtLimit(t *testing.T) {
	svc, repo := newModelAllowlistAPIKeyService(nil)

	models := make([]string, apiKeyModelAllowlistMaxEntries)
	for i := range models {
		models[i] = fmt.Sprintf("model-%d", i)
	}

	key, err := svc.Create(context.Background(), 7, CreateAPIKeyRequest{
		Name:           "k",
		ModelAllowlist: &GroupModelAllowlist{Enabled: true, Models: models},
	})
	require.NoError(t, err)
	require.Len(t, key.ModelAllowlist.Models, apiKeyModelAllowlistMaxEntries)
	require.NotNil(t, repo.createdKey)
}

func TestAPIKeyUpdate_RejectsOversizedModelAllowlist(t *testing.T) {
	svc, repo := newModelAllowlistAPIKeyService(&APIKey{
		ID: 1, UserID: 7, Key: "sk-test", Status: StatusActive,
		ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"gpt-5.4"}},
	})

	models := make([]string, apiKeyModelAllowlistMaxEntries+1)
	for i := range models {
		models[i] = fmt.Sprintf("model-%d", i)
	}

	_, err := svc.Update(context.Background(), 1, 7, UpdateAPIKeyRequest{
		ModelAllowlist: &GroupModelAllowlist{Enabled: true, Models: models},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "model allowlist")
	require.False(t, repo.updateFields.ModelAllowlist, "超限时不得写入")
}

// Key 级准入依赖认证缓存快照携带白名单；漏带会让缓存命中时静默退化为不限制。
func TestAPIKeyService_SnapshotRoundTrip_PreservesModelAllowlist(t *testing.T) {
	svc := NewAPIKeyService(nil, nil, nil, nil, nil, nil, &config.Config{})
	apiKey := &APIKey{
		ID:     1,
		UserID: 2,
		Key:    "sk-allowlist",
		Status: StatusActive,
		ModelAllowlist: GroupModelAllowlist{
			Enabled: true,
			Models:  []string{"gpt-5.4", "gpt-5.5-*"},
		},
		User: &User{ID: 2, Status: StatusActive, Role: RoleUser, Balance: 10, Concurrency: 3},
	}

	entry := &APIKeyAuthCacheEntry{Snapshot: svc.snapshotFromAPIKey(context.Background(), apiKey)}
	payload, err := json.Marshal(entry)
	require.NoError(t, err)
	var cached APIKeyAuthCacheEntry
	require.NoError(t, json.Unmarshal(payload, &cached))

	roundTrip := svc.snapshotToAPIKey(apiKey.Key, cached.Snapshot)
	require.NotNil(t, roundTrip)
	require.True(t, roundTrip.ModelAllowlist.Enabled)
	require.Equal(t, []string{"gpt-5.4", "gpt-5.5-*"}, roundTrip.ModelAllowlist.Models)
	require.True(t, roundTrip.AllowsModel("gpt-5.4"))
	require.True(t, roundTrip.AllowsModel("gpt-5.5-codex-high"))
	require.False(t, roundTrip.AllowsModel("gpt-4.1"))
}

// 两层白名单取交集：Key 放开的模型只要被分组禁止，依然不允许。
func TestAPIKey_AllowsModelIntersectsGroupAndKeyAllowlist(t *testing.T) {
	key := &APIKey{
		ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"gpt-5.4", "gpt-5.5-*"}},
		Group: &Group{
			ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"gpt-5.*"}},
		},
	}

	require.True(t, key.AllowsModel("gpt-5.4"))
	require.True(t, key.AllowsModel("gpt-5.5-codex"))
	require.False(t, key.AllowsModel("gpt-4.1"), "Key 白名单外")
	require.False(t, key.AllowsModel("gpt-6"), "分组白名单外")

	// 只开 Key 白名单时不看分组。
	keyOnly := &APIKey{ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"gpt-5.4"}}}
	require.True(t, keyOnly.AllowsModel("gpt-5.4"))
	require.False(t, keyOnly.AllowsModel("gpt-5.5"))

	// 未开启时全部放行。
	require.True(t, (&APIKey{}).AllowsModel("anything"))
}

func TestAPIKey_FilterModelsForListingAppliesKeyThenGroup(t *testing.T) {
	key := &APIKey{
		ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"gpt-5.4", "gpt-5.5-*", "gpt-6"}},
		Group: &Group{
			ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"gpt-5.*"}},
		},
	}
	source := []string{"gpt-5.4", "gpt-5.5-codex", "gpt-6", "gpt-4.1"}
	require.Equal(t, []string{"gpt-5.4", "gpt-5.5-codex"}, key.FilterModelsForListing(source))
}
