package service

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

// ImageModeLayer 是使用记录 image_mode 的拆层标记。
const ImageModeLayer = "layer"

// seedreamImagePricing 返回分组可见定价中该模型的按像素扩展配置；未配置返回 nil。
// 定价只按分组与模型解析、与选中账号的平台无关，同一模型的客户价不随落点账号变化。
func seedreamImagePricing(resolved *ResolvedPricing) *ChannelImagePricing {
	if resolved == nil || resolved.Mode != BillingModeImage || resolved.channelPricing == nil {
		return nil
	}
	if !resolved.channelPricing.ImagePricing.Configured() {
		return nil
	}
	return resolved.channelPricing.ImagePricing
}

// HasSeedreamImagePricing 报告分组是否为该模型配置了像素档位价；未配置时入口拒绝请求，
// 避免按 0 元或按尺寸档旧口径计费。
func (s *OpenAIGatewayService) HasSeedreamImagePricing(ctx context.Context, apiKey *APIKey, model string) bool {
	if apiKey == nil || apiKey.Group == nil {
		return false
	}
	return seedreamImagePricing(s.resolveOpenAIChannelPricing(ctx, model, apiKey)) != nil
}

// calculateSeedreamImageCost 按参考图与每张输出像素档计费，并把档位明细回写到 result
// 供使用记录展示。未配置像素档时返回 ok=false，由调用方回落旧图片计费。
func (s *OpenAIGatewayService) calculateSeedreamImageCost(
	ctx context.Context,
	billingModel string,
	apiKey *APIKey,
	result *OpenAIForwardResult,
	multiplier float64,
) (*CostBreakdown, bool) {
	pricing := seedreamImagePricing(s.resolveOpenAIChannelPricing(ctx, billingModel, apiKey))
	if pricing == nil {
		return nil, false
	}
	usage := result.Seedream
	cost := CalculateSeedreamCost(pricing, usage.ReferenceCount, usage.Outputs)
	if cost.OverflowCount > 0 {
		logger.L().Warn("seedream.image_pixels_above_last_tier",
			zap.String("model", billingModel),
			zap.Int("overflow_count", cost.OverflowCount),
		)
	}
	result.ImageCount = len(usage.Outputs)
	result.ImageSize = SeedreamUsageImageSize(usage.Outputs)
	result.ImageSizeBreakdown = cost.Breakdown
	result.ImageSizeSource = usage.SizeSource
	if multiplier < 0 {
		multiplier = 0
	}
	return &CostBreakdown{
		ImageInputCost:  cost.ReferenceCost,
		ImageOutputCost: cost.OutputCost,
		TotalCost:       cost.Total,
		ActualCost:      cost.Total * multiplier,
		BillingMode:     string(BillingModeImage),
	}, true
}

// seedreamUsageLogFields 返回使用记录的参考图张数与拆层标记。
func seedreamUsageLogFields(usage *SeedreamUsage) (*int, *string) {
	if usage == nil {
		return nil, nil
	}
	refs := usage.ReferenceCount
	if !usage.Layer {
		return &refs, nil
	}
	mode := ImageModeLayer
	return &refs, &mode
}
