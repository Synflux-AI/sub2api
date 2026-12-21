//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

const seedreamTestModel = "seedream-public"

func newSeedreamChannelService(groupID int64, entry *ChannelModelPricing) *ChannelService {
	cache := newEmptyChannelCache()
	if entry != nil {
		cache.pricingByGroupModel[channelModelKey{groupID: groupID, model: seedreamTestModel}] = entry
	}
	cache.channelByGroupID[groupID] = &Channel{ID: groupID, Status: StatusActive}
	cache.groupPlatform[groupID] = ""
	cache.loadedAt = time.Now()
	cs := &ChannelService{}
	cs.cache.Store(cache)
	return cs
}

func seedreamTestImagePricingEntry() *ChannelModelPricing {
	ref := 0.002
	return &ChannelModelPricing{
		BillingMode: BillingModeImage,
		ImagePricing: &ChannelImagePricing{
			PixelTiers: []ImagePixelTier{
				{MaxPixels: 2_621_440, Price: 0.012, Label: "S"},
				{MaxPixels: 4_665_600, Price: 0.021, Label: "M"},
				{MaxPixels: 8_294_400, Price: 0.047, Label: "L"},
			},
			ReferencePrice:     &ref,
			ReferenceFreeCount: 1,
		},
	}
}

func seedreamTestAPIKey(groupID int64, rate float64) *APIKey {
	return &APIKey{
		ID:      groupID + 10000,
		GroupID: i64p(groupID),
		Group:   &Group{ID: groupID, Platform: PlatformVolcengine, RateMultiplier: rate},
	}
}

func recordSeedreamUsage(t *testing.T, resolver *ModelPricingResolver, apiKey *APIKey, account *Account, usage *SeedreamUsage) *UsageLog {
	t.Helper()
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	svc.resolver = resolver
	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID:     "seedream-req-" + account.Platform,
			Model:         seedreamTestModel,
			BillingModel:  seedreamTestModel,
			UpstreamModel: "ep-seedream-upstream",
			ImageCount:    len(usage.Outputs),
			ImageEndpoint: true,
			Duration:      time.Second,
			Seedream:      usage,
		},
		APIKey:  apiKey,
		User:    &User{ID: 20001},
		Account: account,
	})
	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	return usageRepo.lastLog
}

func TestRecordUsage_SeedreamPixelTierCost(t *testing.T) {
	groupID := int64(4101)
	resolver := NewModelPricingResolver(newSeedreamChannelService(groupID, seedreamTestImagePricingEntry()), NewBillingService(&config.Config{}, nil))
	log := recordSeedreamUsage(t, resolver, seedreamTestAPIKey(groupID, 0.8), &Account{ID: 1, Platform: PlatformVolcengine}, &SeedreamUsage{
		ReferenceCount: 2,
		Outputs:        []SeedreamOutputImage{{Width: 2048, Height: 2048}},
		SizeSource:     ImageSizeSourceOutput,
	})
	require.InDelta(t, 0.002+0.021, log.TotalCost, 1e-12)
	require.InDelta(t, (0.002+0.021)*0.8, log.ActualCost, 1e-12)
	require.InDelta(t, 0.002, log.ImageInputCost, 1e-12)
	require.InDelta(t, 0.021, log.ImageOutputCost, 1e-12)
	require.Equal(t, 1, log.ImageCount)
	require.Equal(t, ImageBillingSize2K, *log.ImageSize, "image_size 只能写库约束允许的 1K/2K/4K，档位名称只进 breakdown")
	require.Equal(t, map[string]int{"M": 1}, log.ImageSizeBreakdown)
	require.Equal(t, ImageSizeSourceOutput, *log.ImageSizeSource)
	require.NotNil(t, log.ImageReferenceCount)
	require.Equal(t, 2, *log.ImageReferenceCount)
	require.Nil(t, log.ImageMode)
	require.Equal(t, string(BillingModeImage), *log.BillingMode)
}

func TestRecordUsage_SeedreamLayerMarksImageMode(t *testing.T) {
	groupID := int64(4102)
	entry := seedreamTestImagePricingEntry()
	entry.ImagePricing.LayerPixelTiers = []ImagePixelTier{{MaxPixels: 1_048_576, Price: 0.006, Label: "1K"}, {MaxPixels: 4_194_304, Price: 0.01, Label: "2K"}}
	resolver := NewModelPricingResolver(newSeedreamChannelService(groupID, entry), NewBillingService(&config.Config{}, nil))
	log := recordSeedreamUsage(t, resolver, seedreamTestAPIKey(groupID, 1), &Account{ID: 1, Platform: PlatformVolcengine}, &SeedreamUsage{
		Layer: true,
		Outputs: []SeedreamOutputImage{
			{Width: 2048, Height: 2048, Layer: true},
			{Width: 400, Height: 300, Layer: true},
			{Width: 640, Height: 480, Layer: true},
		},
	})
	require.InDelta(t, 0.01+0.006+0.006, log.TotalCost, 1e-12)
	require.Equal(t, 3, log.ImageCount)
	require.Equal(t, map[string]int{"layer:2K": 1, "layer:1K": 2}, log.ImageSizeBreakdown)
	require.Equal(t, ImageBillingSize2K, *log.ImageSize)
	require.NotNil(t, log.ImageMode)
	require.Equal(t, ImageModeLayer, *log.ImageMode)
	require.Equal(t, 0, *log.ImageReferenceCount)
}

func TestRecordUsage_SeedreamWithoutPixelTiersFallsBackToLegacy(t *testing.T) {
	groupID := int64(4103)
	price := 0.05
	entry := &ChannelModelPricing{BillingMode: BillingModeImage, PerRequestPrice: &price}
	resolver := NewModelPricingResolver(newSeedreamChannelService(groupID, entry), NewBillingService(&config.Config{}, nil))
	log := recordSeedreamUsage(t, resolver, seedreamTestAPIKey(groupID, 1), &Account{ID: 1, Platform: PlatformVolcengine}, &SeedreamUsage{
		ReferenceCount: 3,
		Outputs:        []SeedreamOutputImage{{Width: 2048, Height: 2048}, {Width: 1024, Height: 1024}},
	})
	require.InDelta(t, 0.1, log.TotalCost, 1e-12, "legacy per-image price × count")
}

// 组合池下同一模型的客户价不能随选中的账号平台变化。
func TestRecordUsage_SeedreamCustomerPriceIndependentOfAccountPlatform(t *testing.T) {
	groupID := int64(4104)
	resolver := NewModelPricingResolver(newSeedreamChannelService(groupID, seedreamTestImagePricingEntry()), NewBillingService(&config.Config{}, nil))
	apiKey := seedreamTestAPIKey(groupID, 1)
	apiKey.Group.Platform = PlatformComposite
	usage := func() *SeedreamUsage {
		return &SeedreamUsage{ReferenceCount: 4, Outputs: []SeedreamOutputImage{{Width: 3840, Height: 2160}}}
	}
	volc := recordSeedreamUsage(t, resolver, apiKey, &Account{ID: 1, Platform: PlatformVolcengine}, usage())
	openai := recordSeedreamUsage(t, resolver, apiKey, &Account{ID: 2, Platform: PlatformOpenAI}, usage())
	require.InDelta(t, volc.ActualCost, openai.ActualCost, 1e-12)
	require.InDelta(t, 3*0.002+0.047, volc.ActualCost, 1e-12)
}

// 组合分组下，即使上游映射名也配置了像素档价，仍按客户请求的模型计价（与入口预检、余额预占同口径），
// 与 volcengine 分组的扣费一致。
func TestRecordUsage_SeedreamCompositeBillsClientModelNotUpstreamName(t *testing.T) {
	groupID := int64(4107)
	cs := newSeedreamChannelService(groupID, seedreamTestImagePricingEntry())
	cache := cs.cache.Load().(*channelCache)
	cache.pricingByGroupModel[channelModelKey{groupID: groupID, model: "ep-seedream-upstream"}] = &ChannelModelPricing{
		BillingMode:  BillingModeImage,
		ImagePricing: &ChannelImagePricing{PixelTiers: []ImagePixelTier{{MaxPixels: 16_777_216, Price: 0.001}}},
	}
	resolver := NewModelPricingResolver(cs, NewBillingService(&config.Config{}, nil))
	usage := func() *SeedreamUsage {
		return &SeedreamUsage{Outputs: []SeedreamOutputImage{{Width: 2048, Height: 2048}}}
	}
	volc := recordSeedreamUsage(t, resolver, seedreamTestAPIKey(groupID, 1), &Account{ID: 1, Platform: PlatformVolcengine}, usage())
	compositeKey := seedreamTestAPIKey(groupID, 1)
	compositeKey.Group.Platform = PlatformComposite
	composite := recordSeedreamUsage(t, resolver, compositeKey, &Account{ID: 1, Platform: PlatformVolcengine}, usage())
	require.InDelta(t, 0.021, volc.ActualCost, 1e-12)
	require.InDelta(t, volc.ActualCost, composite.ActualCost, 1e-12)
}

func TestHasSeedreamImagePricing(t *testing.T) {
	groupID := int64(4105)
	svc := &OpenAIGatewayService{}
	svc.resolver = NewModelPricingResolver(newSeedreamChannelService(groupID, seedreamTestImagePricingEntry()), NewBillingService(&config.Config{}, nil))
	require.True(t, svc.HasSeedreamImagePricing(context.Background(), seedreamTestAPIKey(groupID, 1), seedreamTestModel))
	require.False(t, svc.HasSeedreamImagePricing(context.Background(), seedreamTestAPIKey(groupID, 1), "other-model"))
	require.False(t, svc.HasSeedreamImagePricing(context.Background(), &APIKey{}, seedreamTestModel))

	price := 0.05
	svc.resolver = NewModelPricingResolver(newSeedreamChannelService(groupID, &ChannelModelPricing{BillingMode: BillingModeImage, PerRequestPrice: &price}), NewBillingService(&config.Config{}, nil))
	require.False(t, svc.HasSeedreamImagePricing(context.Background(), seedreamTestAPIKey(groupID, 1), seedreamTestModel), "image mode without pixel tiers")

	// 分组卡片定价同样生效。
	svc.resolver = NewModelPricingResolver(newSeedreamChannelService(groupID, nil), NewBillingService(&config.Config{}, nil))
	apiKey := seedreamTestAPIKey(groupID, 1)
	card := seedreamTestImagePricingEntry()
	card.Models = []string{seedreamTestModel}
	apiKey.Group.ModelPricing = []ChannelModelPricing{*card}
	require.True(t, svc.HasSeedreamImagePricing(context.Background(), apiKey, seedreamTestModel))
}

func TestInflightEstimate_SeedreamUsesReferencePlusOneOutput(t *testing.T) {
	groupID := int64(4106)
	svc := newInflightEstimateGateway(t, newSeedreamChannelService(groupID, seedreamTestImagePricingEntry()))
	apiKey := seedreamTestAPIKey(groupID, 1)
	apiKey.User = &User{ID: 1}

	est, priced := svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{
		Model: seedreamTestModel, Kind: InflightEstimateSeedreamImage, SeedreamReferenceCount: 3, SeedreamPixels: 1024 * 1024,
	})
	require.True(t, priced)
	require.InDelta(t, 2*0.002+0.012, est, 1e-9)

	est, priced = svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{
		Model: seedreamTestModel, Kind: InflightEstimateSeedreamImage,
	})
	require.True(t, priced)
	require.InDelta(t, 0.021, est, 1e-9, "unknown size estimates the default 2K output")

	pixels4K, ok := SeedreamRequestedPixels("4K")
	require.True(t, ok)
	est, priced = svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{
		Model: seedreamTestModel, Kind: InflightEstimateSeedreamImage, SeedreamPixels: pixels4K,
	})
	require.True(t, priced)
	require.InDelta(t, 0.047, est, 1e-9, "4K preset estimates the 4K tier instead of falling back to 2K")
}
