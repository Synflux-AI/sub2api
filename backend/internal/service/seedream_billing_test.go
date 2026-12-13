package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func seedreamTestPricing() *ChannelImagePricing {
	return &ChannelImagePricing{PixelTiers: []ImagePixelTier{
		{MaxPixels: 2_621_440, Price: 0.012, Label: "S"},
		{MaxPixels: 4_665_600, Price: 0.021, Label: "M"},
		{MaxPixels: 8_294_400, Price: 0.047, Label: "L"},
	}}
}

func TestSeedreamCost_PixelTiers(t *testing.T) {
	p := seedreamTestPricing()
	cases := []struct {
		w, h  int
		price float64
		label string
	}{
		{2048, 2048, 0.021, "M"},
		{1024, 1024, 0.012, "S"},
		{3840, 2160, 0.047, "L"},
	}
	for _, tc := range cases {
		cost := CalculateSeedreamCost(p, 0, []SeedreamOutputImage{{Width: tc.w, Height: tc.h}})
		require.InDelta(t, tc.price, cost.Total, 1e-12)
		require.Equal(t, tc.label, cost.TopLabel)
		require.Equal(t, map[string]int{tc.label: 1}, cost.Breakdown)
	}
}

func TestSeedreamCost_ReferenceFreeCount(t *testing.T) {
	p := seedreamTestPricing()
	price := 0.002
	p.ReferencePrice = &price
	p.ReferenceFreeCount = 1
	out := []SeedreamOutputImage{{Width: 1024, Height: 1024}}
	require.InDelta(t, 0.012, CalculateSeedreamCost(p, 0, out).Total, 1e-12)
	require.InDelta(t, 0.012, CalculateSeedreamCost(p, 1, out).Total, 1e-12)
	cost := CalculateSeedreamCost(p, 3, out)
	require.InDelta(t, 0.004, cost.ReferenceCost, 1e-12)
	require.InDelta(t, 0.016, cost.Total, 1e-12)
}

func TestSeedreamCost_LayerMixedTiers(t *testing.T) {
	p := seedreamTestPricing()
	p.LayerPixelTiers = []ImagePixelTier{
		{MaxPixels: 1_048_576, Price: 0.0135, Label: "1K"},
		{MaxPixels: 4_194_304, Price: 0.027, Label: "2K"},
	}
	cost := CalculateSeedreamCost(p, 0, []SeedreamOutputImage{
		{Width: 2048, Height: 2048, Layer: true},
		{Width: 512, Height: 512, Layer: true},
		{Width: 300, Height: 200, Layer: true},
	})
	require.InDelta(t, 0.027+0.0135+0.0135, cost.Total, 1e-12)
	require.Equal(t, map[string]int{"layer:2K": 1, "layer:1K": 2}, cost.Breakdown)
	require.Equal(t, "2K", cost.TopLabel)
}

func TestSeedreamCost_LayerFallsBackToPixelTiers(t *testing.T) {
	cost := CalculateSeedreamCost(seedreamTestPricing(), 0, []SeedreamOutputImage{
		{Width: 2048, Height: 2048, Layer: true},
		{Width: 1024, Height: 1024, Layer: true},
	})
	require.InDelta(t, 0.021+0.012, cost.Total, 1e-12)
	require.Equal(t, map[string]int{"layer:M": 1, "layer:S": 1}, cost.Breakdown)
}

func TestSeedreamCost_AboveLastTierUsesLastTier(t *testing.T) {
	cost := CalculateSeedreamCost(seedreamTestPricing(), 0, []SeedreamOutputImage{{Width: 8192, Height: 8192}})
	require.InDelta(t, 0.047, cost.Total, 1e-12)
	require.Equal(t, 1, cost.OverflowCount)
}

func TestSeedreamCost_PixelsOverridesDimensions(t *testing.T) {
	cost := CalculateSeedreamCost(seedreamTestPricing(), 0, []SeedreamOutputImage{{Pixels: 4_194_304}})
	require.InDelta(t, 0.021, cost.Total, 1e-12)
}

func TestSeedreamCost_NoOutputsIsFree(t *testing.T) {
	p := seedreamTestPricing()
	price := 0.002
	p.ReferencePrice = &price
	cost := CalculateSeedreamCost(p, 5, nil)
	require.Zero(t, cost.Total)
	require.Zero(t, cost.ReferenceCost)
}

func TestValidateChannelImagePricing(t *testing.T) {
	require.NoError(t, ValidateChannelImagePricing(nil))
	require.NoError(t, ValidateChannelImagePricing(seedreamTestPricing()))
	neg := -1.0
	bad := []*ChannelImagePricing{
		{PixelTiers: []ImagePixelTier{{MaxPixels: 200, Price: 1}, {MaxPixels: 100, Price: 1}}},
		{PixelTiers: []ImagePixelTier{{MaxPixels: 0, Price: 1}}},
		{PixelTiers: []ImagePixelTier{{MaxPixels: 100, Price: -1}}},
		{PixelTiers: []ImagePixelTier{{MaxPixels: 100, Price: 1}}, ReferenceFreeCount: -1},
		{PixelTiers: []ImagePixelTier{{MaxPixels: 100, Price: 1}}, ReferencePrice: &neg},
		{PixelTiers: []ImagePixelTier{{MaxPixels: 100, Price: 1}}, LayerPixelTiers: []ImagePixelTier{{MaxPixels: 50, Price: 1}, {MaxPixels: 50, Price: 1}}},
		{LayerPixelTiers: []ImagePixelTier{{MaxPixels: 50, Price: 1}}},
	}
	for i, p := range bad {
		require.Error(t, ValidateChannelImagePricing(p), i)
	}
}

func TestChannelImagePricingOnlyForImageMode(t *testing.T) {
	entry := ChannelModelPricing{Models: []string{"seedream-x"}, BillingMode: BillingModeImage, ImagePricing: seedreamTestPricing()}
	require.NoError(t, validatePricingEntries([]ChannelModelPricing{entry}), "image mode with pixel tiers alone is enough")
	entry.BillingMode = BillingModePerRequest
	price := 0.1
	entry.PerRequestPrice = &price
	require.Error(t, validatePricingEntries([]ChannelModelPricing{entry}))
}

func TestChannelModelPricingCloneDeepCopiesImagePricing(t *testing.T) {
	ref := 0.002
	src := ChannelModelPricing{ImagePricing: seedreamTestPricing()}
	src.ImagePricing.ReferencePrice = &ref
	src.ImagePricing.LayerPixelTiers = []ImagePixelTier{{MaxPixels: 10, Price: 1}}
	cp := src.Clone()
	cp.ImagePricing.PixelTiers[0].Price = 9
	cp.ImagePricing.LayerPixelTiers[0].Price = 9
	*cp.ImagePricing.ReferencePrice = 9
	require.Equal(t, 0.012, src.ImagePricing.PixelTiers[0].Price)
	require.Equal(t, 1.0, src.ImagePricing.LayerPixelTiers[0].Price)
	require.Equal(t, 0.002, *src.ImagePricing.ReferencePrice)
}

func TestSeedreamUsageImageSize(t *testing.T) {
	require.Equal(t, "", SeedreamUsageImageSize(nil))
	require.Equal(t, ImageBillingSize1K, SeedreamUsageImageSize([]SeedreamOutputImage{{Width: 1248, Height: 832}}))
	require.Equal(t, ImageBillingSize2K, SeedreamUsageImageSize([]SeedreamOutputImage{{Width: 1536, Height: 1536}}))
	require.Equal(t, ImageBillingSize2K, SeedreamUsageImageSize([]SeedreamOutputImage{{Width: 2816, Height: 1584}}), "2K 预设的宽幅产出仍记 2K")
	require.Equal(t, ImageBillingSize4K, SeedreamUsageImageSize([]SeedreamOutputImage{{Width: 1024, Height: 1024}, {Pixels: 16_777_216}}), "多张取最高档")
	for _, out := range [][]SeedreamOutputImage{{{Width: 640, Height: 480, Layer: true}}, {{Pixels: 4_194_304}}} {
		size := SeedreamUsageImageSize(out)
		require.Contains(t, []string{ImageBillingSize1K, ImageBillingSize2K, ImageBillingSize4K}, size)
		require.LessOrEqual(t, len(size), 10)
	}
}
