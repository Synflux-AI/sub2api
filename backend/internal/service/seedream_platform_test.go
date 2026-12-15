package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
)

// volcengine 账号只承接方舟原生入口（Seedream 生图、Seedance 视频任务），不进入文本入口候选。
func TestVolcengineAccountOnlySupportsArkNativeCapabilities(t *testing.T) {
	account := &Account{
		Platform:    PlatformVolcengine,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://upstream.example.com", "api_key": "sk-test"},
	}
	require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedreamImages))
	require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedance))
	for _, capability := range []OpenAIEndpointCapability{
		"", OpenAIEndpointCapabilityChatCompletions, OpenAIEndpointCapabilityResponses,
		OpenAIEndpointCapabilityEmbeddings, OpenAIEndpointCapabilityMuseVideo,
		OpenAIEndpointCapabilityGrokMediaGeneration,
	} {
		require.False(t, account.SupportsOpenAIEndpointCapability(capability), string(capability))
	}

	noBase := &Account{Platform: PlatformVolcengine, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk"}}
	require.False(t, noBase.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedreamImages))
	require.False(t, noBase.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedance))
	oauth := &Account{Platform: PlatformVolcengine, Type: AccountTypeOAuth, Credentials: map[string]any{"base_url": "https://upstream.example.com"}}
	require.False(t, oauth.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedreamImages))
	require.False(t, oauth.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedance))

	openai := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://upstream.example.com", "api_key": "sk"}}
	require.False(t, openai.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedreamImages))
	require.False(t, openai.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedance))
	require.True(t, openai.SupportsOpenAIEndpointCapability(""))
}

func TestVolcengineRegisteredOnOpenAIGateway(t *testing.T) {
	require.True(t, domain.UsesOpenAIGateway(PlatformVolcengine))
	require.True(t, domain.IsGroupPlatform(PlatformVolcengine))
	require.Equal(t, PlatformVolcengine, NormalizeOpenAICompatiblePlatform(PlatformVolcengine))
	require.True(t, SeedreamEndpointImagesGenerations.IsGenerationRequest())
	require.False(t, SeedreamEndpointImagesGenerations.IsVideoGenerationRequest())
	require.True(t, SeedreamEndpointImagesGenerations.IsSeedream())
}

// volcengine 分组只服务 Seedream 生图：新建默认允许生图，模型列表候选返回 Seedream 默认生图模型，不回落到 Claude 默认列表。
func TestVolcengineGroupDefaults(t *testing.T) {
	require.True(t, DefaultAllowImageGenerationForPlatform(PlatformVolcengine))
	require.Equal(t, DefaultVolcengineModelIDs(), defaultModelsListCandidateIDs(PlatformVolcengine))
}
