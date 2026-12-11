package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeImageQuality(t *testing.T) {
	cases := map[string]struct {
		want string
		ok   bool
	}{
		"":         {ImageQualityAuto, true},
		" AUTO ":   {ImageQualityAuto, true},
		"low":      {ImageQualityLow, true},
		"Medium":   {ImageQualityMedium, true},
		"high":     {ImageQualityHigh, true},
		"xhigh":    {ImageQualityXHigh, true},
		"max":      {ImageQualityMax, true},
		"standard": {"", false},
		"hd":       {"", false},
	}
	for raw, tc := range cases {
		got, ok := NormalizeImageQuality(raw)
		require.Equal(t, tc.ok, ok, raw)
		require.Equal(t, tc.want, got, raw)
	}

	require.Equal(t, ImageQualityAuto, ImageQualityForRecord(""))
	require.Equal(t, ImageQualityHigh, ImageQualityForRecord(" High "))
	require.Equal(t, "hd", ImageQualityForRecord("HD"))
	require.Len(t, ImageQualityForRecord("an-extremely-long-quality-value"), imageQualityRecordMaxLen)

	require.Equal(t, ImageQualityAuto, ImageBillingQualityOrDefault("standard"))
	require.Equal(t, ImageQualityLow, ImageBillingQualityOrDefault("low"))
}

func TestNormalizeImageQualityPrices(t *testing.T) {
	prices, err := NormalizeImageQualityPrices(map[string]map[string]float64{"1k": {"LOW": 0.01, "auto": 0}, "2K": {}})
	require.NoError(t, err)
	require.Equal(t, ImageQualityPrices{"1K": {"low": 0.01, "auto": 0}}, prices)

	prices, err = NormalizeImageQualityPrices(map[string]map[string]float64{"2K": {}})
	require.NoError(t, err)
	require.Nil(t, prices)

	for _, invalid := range []map[string]map[string]float64{
		{"16K": {"low": 0.1}},
		{"1K": {"standard": 0.1}},
		{"1K": {"": 0.1}},
		{"1K": {"low": -1}},
	} {
		_, err := NormalizeImageQualityPrices(invalid)
		require.Error(t, err, invalid)
	}
}

func TestImageQualityPricesFromSizePrices(t *testing.T) {
	price := 0.04
	prices := ImageQualityPricesFromSizePrices(nil, &price, nil)
	for _, quality := range ImageQualityOrder {
		require.InDelta(t, 0.04, *prices.Lookup(ImageBillingSize2K, quality), 1e-9)
	}
	require.Nil(t, prices.Lookup(ImageBillingSize1K, ImageQualityAuto))
	require.Nil(t, ImageQualityPricesFromSizePrices(nil, nil, nil))
}

func TestGroupGetImagePriceByQuality(t *testing.T) {
	group := &Group{ImageQualityPrices: ImageQualityPrices{
		"1K": {"auto": 0.05, "low": 0.01, "high": 0.17},
		"2K": {"auto": 0.08},
	}}
	require.InDelta(t, 0.01, *group.GetImagePrice("1K", "low"), 1e-9)
	require.InDelta(t, 0.17, *group.GetImagePrice("1K", "HIGH"), 1e-9)
	require.InDelta(t, 0.05, *group.GetImagePrice("1K", ""), 1e-9, "omitted quality uses the auto column")
	require.InDelta(t, 0.05, *group.GetImagePrice("1K", "hd"), 1e-9, "qualities outside the matrix use the auto column")
	require.Nil(t, group.GetImagePrice("1K", "medium"))
	require.InDelta(t, 0.08, *group.GetImagePrice("mixed", "auto"), 1e-9, "unknown sizes bill as 2K")
	require.True(t, group.HasImagePrices())
	require.False(t, (&Group{}).HasImagePrices())
}

func TestCalculateImageCostUsesQualityColumn(t *testing.T) {
	svc := &BillingService{}
	prices := ImageQualityPrices{"1K": {"low": 0.01, "high": 0.2}}

	cost := svc.CalculateImageCost("gpt-image-2", "1K", 2, &ImagePriceConfig{Prices: prices, Quality: "high"}, 1)
	require.InDelta(t, 0.4, cost.TotalCost, 1e-9)
	cost = svc.CalculateImageCost("gpt-image-2", "1K", 1, &ImagePriceConfig{Prices: prices, Quality: "low"}, 1)
	require.InDelta(t, 0.01, cost.TotalCost, 1e-9)

	defaultCost := svc.CalculateImageCost("gpt-image-2", "1K", 1, nil, 1)
	cost = svc.CalculateImageCost("gpt-image-2", "1K", 1, &ImagePriceConfig{Prices: prices, Quality: "medium"}, 1)
	require.InDelta(t, defaultCost.TotalCost, cost.TotalCost, 1e-9, "unconfigured cells fall back to the default price")
}

func newOpenAIImageCapabilityTestAccount(id int64, priority int, capabilities map[string]any) Account {
	account := newOpenAIImageSizeTestAccount(id, priority)
	if capabilities != nil {
		account.Extra[AccountExtraOpenAIImageCapabilities] = capabilities
	}
	return account
}

func TestAccountOpenAIImageCapabilities(t *testing.T) {
	all := map[string]any{}
	for _, tier := range ImageSizeTierOrder {
		all[tier] = []any{"auto", "low", "medium", "high", "xhigh", "max"}
	}
	cases := []struct {
		name  string
		extra map[string]any
		want  map[string][]string
	}{
		{name: "missing", extra: nil, want: nil},
		{name: "empty object is unlimited", extra: map[string]any{AccountExtraOpenAIImageCapabilities: map[string]any{}}, want: nil},
		{name: "all cells is unlimited", extra: map[string]any{AccountExtraOpenAIImageCapabilities: all}, want: nil},
		{name: "not an object", extra: map[string]any{AccountExtraOpenAIImageCapabilities: []any{"1K"}}, want: nil},
		{
			name:  "ordered and normalized",
			extra: map[string]any{AccountExtraOpenAIImageCapabilities: map[string]any{"2k": []any{"HIGH", "auto", "hd"}, "4K": []any{}}},
			want:  map[string][]string{"2K": {"auto", "high"}},
		},
		{
			name: "new key wins over legacy tiers",
			extra: map[string]any{
				AccountExtraOpenAIImageCapabilities: map[string]any{"1K": []any{"low"}},
				AccountExtraOpenAIImageSizeTiers:    []any{"4K"},
			},
			want: map[string][]string{"1K": {"low"}},
		},
		{
			name:  "empty new key overrides restrictive legacy tiers",
			extra: map[string]any{AccountExtraOpenAIImageCapabilities: map[string]any{}, AccountExtraOpenAIImageSizeTiers: []any{"4K"}},
			want:  nil,
		},
		{
			name:  "legacy tiers expand to full rows",
			extra: map[string]any{AccountExtraOpenAIImageSizeTiers: []any{"1K"}},
			want:  map[string][]string{"1K": ImageQualityOrder},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{Platform: PlatformOpenAI, Extra: tc.extra}
			require.Equal(t, tc.want, account.OpenAIImageCapabilities())
		})
	}

	account := &Account{Extra: map[string]any{AccountExtraOpenAIImageCapabilities: map[string]any{
		"1K": []any{"auto", "low", "high"},
		"2K": []any{"low"},
	}}}
	require.True(t, account.SupportsOpenAIImageRequest("1K", "high"))
	require.False(t, account.SupportsOpenAIImageRequest("2K", "high"))
	require.False(t, account.SupportsOpenAIImageRequest("4K", ""))
	require.True(t, account.SupportsOpenAIImageRequest("", "low"))
	require.False(t, account.SupportsOpenAIImageRequest("", "max"))
	require.True(t, account.SupportsOpenAIImageRequest("2K", ""), "an unconstrained quality only needs the tier")
	require.Equal(t, []string{"1K", "2K"}, account.OpenAIImageSizeTiers())
	require.Equal(t, "1024x1024", account.OpenAIImageTestSize())
	require.Empty(t, account.OpenAIImageTestQuality(), "the test tier allows auto/omitted")

	lowOnly := &Account{Extra: map[string]any{AccountExtraOpenAIImageCapabilities: map[string]any{"2K": []any{"medium", "low"}}}}
	require.Equal(t, "1536x1024", lowOnly.OpenAIImageTestSize())
	require.Equal(t, ImageQualityLow, lowOnly.OpenAIImageTestQuality())
	require.Empty(t, (&Account{}).OpenAIImageTestQuality())
}

func selectOpenAIImageQualityTestAccount(t *testing.T, svc *OpenAIGatewayService, groupID int64, sessionHash string, size string, quality string) (*AccountSelectionResult, error) {
	t.Helper()
	ctx := WithOpenAIImageRouting(context.Background(), size, quality)
	selection, _, err := svc.SelectAccountWithSchedulerForImages(ctx, &groupID, sessionHash, "gpt-image-2", nil, OpenAIImagesCapabilityNative)
	return selection, err
}

func TestSelectAccountWithSchedulerForImages_ExplicitSizeAndQuality(t *testing.T) {
	for _, mode := range openAIImageSizeSchedulerModes {
		t.Run(mode.name, func(t *testing.T) {
			groupID := int64(93101)
			accounts := []Account{
				// 优先级更高（数值更小），但只接 1K low/medium。
				newOpenAIImageCapabilityTestAccount(82001, 0, map[string]any{"1K": []any{"low", "medium"}}),
				newOpenAIImageCapabilityTestAccount(82002, 5, map[string]any{"1K": []any{"auto", "high"}, "2K": []any{"high"}}),
			}
			svc := newOpenAIImageSizeSchedulerTestService(mode, accounts, nil, schedulerTestConcurrencyCache{})

			selection, err := selectOpenAIImageQualityTestAccount(t, svc, groupID, "", "1024x1024", "low")
			require.NoError(t, err)
			require.Equal(t, int64(82001), selection.Account.ID)

			selection, err = selectOpenAIImageQualityTestAccount(t, svc, groupID, "", "1024x1024", "high")
			require.NoError(t, err)
			require.Equal(t, int64(82002), selection.Account.ID)

			selection, err = selectOpenAIImageQualityTestAccount(t, svc, groupID, "", "1024x1024", "")
			require.NoError(t, err)
			require.Equal(t, int64(82002), selection.Account.ID, "omitted quality needs the auto/omitted column")

			lowOnlySvc := newOpenAIImageSizeSchedulerTestService(mode, accounts[:1], nil, schedulerTestConcurrencyCache{})
			selection, err = selectOpenAIImageQualityTestAccount(t, lowOnlySvc, groupID, "", "1024x1024", "hd")
			require.NoError(t, err)
			require.Equal(t, int64(82001), selection.Account.ID, "qualities outside the matrix are unconstrained")

			selection, err = selectOpenAIImageQualityTestAccount(t, svc, groupID, "", "1536x1024", "low")
			require.Error(t, err)
			require.True(t, errors.Is(err, ErrNoAvailableAccounts))
			require.Nil(t, selection)
		})
	}
}

func TestSelectAccountWithSchedulerForImages_UnspecifiedSizeFiltersQuality(t *testing.T) {
	for _, mode := range openAIImageSizeSchedulerModes {
		t.Run(mode.name, func(t *testing.T) {
			groupID := int64(93102)
			sessionHash := "image-quality-sticky"
			accounts := []Account{
				newOpenAIImageCapabilityTestAccount(82011, 0, map[string]any{"1K": []any{"low"}, "2K": []any{"low"}, "4K": []any{"low"}}),
				newOpenAIImageCapabilityTestAccount(82012, 9, map[string]any{"1K": []any{"auto", "max"}}),
			}
			for i := range accounts {
				accounts[i].GroupIDs = []int64{groupID}
			}
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + sessionHash: 82011}}
			svc := newOpenAIImageSizeSchedulerTestService(mode, accounts, cache, schedulerTestConcurrencyCache{})

			selection, err := selectOpenAIImageQualityTestAccount(t, svc, groupID, sessionHash, "", "low")
			require.NoError(t, err)
			require.Equal(t, int64(82011), selection.Account.ID)

			cache.sessionBindings["openai:"+sessionHash] = 82011
			selection, err = selectOpenAIImageQualityTestAccount(t, svc, groupID, sessionHash, "auto", "max")
			require.NoError(t, err)
			require.Equal(t, int64(82012), selection.Account.ID, "a sticky account without the quality is left")

			cache.sessionBindings["openai:"+sessionHash] = 82011
			selection, err = selectOpenAIImageQualityTestAccount(t, svc, groupID, sessionHash, "", "")
			require.NoError(t, err)
			require.Equal(t, int64(82012), selection.Account.ID, "omitted quality skips accounts without auto/omitted")
		})
	}
}

func TestOpenAIImageRequestUnsupported_Quality(t *testing.T) {
	groupID := int64(93103)
	lowOnly := newOpenAIImageCapabilityTestAccount(82021, 0, map[string]any{"1K": []any{"low"}, "2K": []any{"low", "high"}})
	svc := &OpenAIGatewayService{accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{lowOnly}}}

	message, unsupported := svc.OpenAIImageRequestUnsupported(context.Background(), &groupID, "gpt-image-2", "1024x1024", "high", "", OpenAIImagesCapabilityNative)
	require.True(t, unsupported)
	require.Equal(t, `Image size "1024x1024" (1K tier) with quality "high" is not supported by any account in this group`, message)

	_, unsupported = svc.OpenAIImageRequestUnsupported(context.Background(), &groupID, "gpt-image-2", "1536x1024", "high", "", OpenAIImagesCapabilityNative)
	require.False(t, unsupported)

	message, unsupported = svc.OpenAIImageRequestUnsupported(context.Background(), &groupID, "gpt-image-2", "auto", "", "", OpenAIImagesCapabilityNative)
	require.True(t, unsupported)
	require.Equal(t, `Image quality "auto" is not supported by any account in this group`, message)

	_, unsupported = svc.OpenAIImageRequestUnsupported(context.Background(), &groupID, "gpt-image-2", "auto", "standard", "", OpenAIImagesCapabilityNative)
	require.False(t, unsupported, "size and quality both unconstrained")

	svc.accountRepo = schedulerTestOpenAIAccountRepo{accounts: []Account{lowOnly, newOpenAIImageSizeTestAccount(82022, 0)}}
	_, unsupported = svc.OpenAIImageRequestUnsupported(context.Background(), &groupID, "gpt-image-2", "1024x1024", "high", "", OpenAIImagesCapabilityNative)
	require.False(t, unsupported, "an unlimited account serves every cell")
}

func TestUnionOpenAIImageCapabilities(t *testing.T) {
	a := newOpenAIImageCapabilityTestAccount(1, 0, map[string]any{"1K": []any{"low"}})
	b := newOpenAIImageCapabilityTestAccount(2, 0, map[string]any{"1K": []any{"high"}, "4K": []any{"auto"}})
	other := Account{ID: 3, Platform: PlatformAnthropic}

	got := unionOpenAIImageCapabilities([]Account{a, b, other})
	require.False(t, got.Unlimited)
	require.Equal(t, map[string][]string{"1K": {"low", "high"}, "4K": {"auto"}}, got.Capabilities)

	got = unionOpenAIImageCapabilities([]Account{a, newOpenAIImageSizeTestAccount(4, 0)})
	require.True(t, got.Unlimited)
	require.Len(t, got.Capabilities, len(ImageSizeTierOrder))

	got = unionOpenAIImageCapabilities([]Account{other})
	require.True(t, got.Unlimited, "groups without OpenAI accounts allow every cell")
}

func TestOpenAIResponsesImageRequestQuality(t *testing.T) {
	require.Equal(t, "high", OpenAIResponsesImageRequestQuality([]byte(`{"model":"gpt-5.4","tools":[{"type":"image_generation","quality":"high"}]}`)))
	require.Equal(t, "low", OpenAIResponsesImageRequestQuality([]byte(`{"model":"gpt-5.4","quality":"low","tools":[{"type":"image_generation"}]}`)))
	require.Empty(t, OpenAIResponsesImageRequestQuality([]byte(`{"model":"gpt-5.4","tools":[{"type":"image_generation"}]}`)))

	cfg, err := resolveOpenAIResponsesImageBillingConfigDetailed(map[string]any{
		"model": "gpt-5.4",
		"tools": []any{map[string]any{"type": "image_generation", "quality": "medium"}},
	}, "")
	require.NoError(t, err)
	require.Equal(t, "medium", cfg.InputQuality)
}
