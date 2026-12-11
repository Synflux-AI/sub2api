//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGeminiImageSizeTiers(t *testing.T) {
	cases := []struct {
		name  string
		extra map[string]any
		want  []string
	}{
		{"未配置视为不限", nil, nil},
		{"空列表视为不限", map[string]any{AccountExtraGeminiImageSizeTiers: []any{}}, nil},
		{"四档齐全视为不限", map[string]any{AccountExtraGeminiImageSizeTiers: []any{"1K", "2K", "4K", "8K"}}, nil},
		{"按档位顺序且大小写不敏感", map[string]any{AccountExtraGeminiImageSizeTiers: []any{"8k", " 1K ", "bogus"}}, []string{"1K", "8K"}},
		{"无有效档位视为不限", map[string]any{AccountExtraGeminiImageSizeTiers: []any{"16K"}}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{Platform: PlatformGemini, Extra: tc.extra}
			require.Equal(t, tc.want, account.GeminiImageSizeTiers())
		})
	}
}

func TestExtractGeminiImageSizeTier(t *testing.T) {
	require.Equal(t, "", ExtractGeminiImageSizeTier([]byte(`{"contents":[]}`)), "未传尺寸")
	require.Equal(t, "1K", ExtractGeminiImageSizeTier([]byte(`{"generationConfig":{"imageConfig":{"imageSize":"1K"}}}`)))
	require.Equal(t, "8K", ExtractGeminiImageSizeTier([]byte(`{"generationConfig":{"imageConfig":{"imageSize":"8k"}}}`)))
	require.Equal(t, "", ExtractGeminiImageSizeTier([]byte(`not json`)))
}

func TestGeminiImageSizeRoutingAllows(t *testing.T) {
	limited := &Account{Platform: PlatformGemini, Extra: map[string]any{AccountExtraGeminiImageSizeTiers: []any{"1K", "2K"}}}
	unlimited := &Account{Platform: PlatformGemini}
	otherPlatform := &Account{Platform: PlatformAntigravity, Extra: map[string]any{AccountExtraGeminiImageSizeTiers: []any{"1K"}}}

	noSize := context.Background()
	require.True(t, geminiImageSizeRoutingAllows(noSize, limited), "未指定尺寸不受限制")

	want8K := WithGeminiImageSizeRouting(context.Background(), ImageBillingSize8K)
	require.False(t, geminiImageSizeRoutingAllows(want8K, limited))
	require.True(t, geminiImageSizeRoutingAllows(want8K, unlimited))
	require.True(t, geminiImageSizeRoutingAllows(want8K, otherPlatform), "只约束 Gemini 平台账号")

	want2K := WithGeminiImageSizeRouting(context.Background(), ImageBillingSize2K)
	require.True(t, geminiImageSizeRoutingAllows(want2K, limited))
}

func TestClassifyImageBillingTier8K(t *testing.T) {
	tier, ok := ClassifyImageBillingTier("8K")
	require.True(t, ok)
	require.Equal(t, ImageBillingSize8K, tier)
	tier, ok = ClassifyImageBillingTier("7680x4320")
	require.True(t, ok)
	require.Equal(t, ImageBillingSize4K, tier, "按像素推导的尺寸最高归 4K，不影响 OpenAI")
}

func TestImagePriceTiersForPlatform(t *testing.T) {
	require.Equal(t, []string{"1K", "2K", "4K", "8K"}, ImagePriceTiersForPlatform(PlatformGemini))
	for _, platform := range []string{PlatformOpenAI, PlatformComposite, PlatformAntigravity, PlatformGrok} {
		require.Equal(t, []string{"1K", "2K", "4K"}, ImagePriceTiersForPlatform(platform), platform)
	}
	prices, err := NormalizeImageQualityPrices(map[string]map[string]float64{"8k": {"auto": 0.5}})
	require.NoError(t, err)
	require.InDelta(t, 0.5, *prices.Lookup(ImageBillingSize8K, ImageQualityAuto), 1e-9)
}
