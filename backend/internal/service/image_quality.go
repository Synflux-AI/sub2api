package service

import (
	"fmt"
	"math"
	"strings"
)

// 生图质量档位，口径与 OpenAI Images API 的 quality 参数一致。auto 同时代表请求未传 quality。
const (
	ImageQualityAuto   = "auto"
	ImageQualityLow    = "low"
	ImageQualityMedium = "medium"
	ImageQualityHigh   = "high"
	ImageQualityXHigh  = "xhigh"
	ImageQualityMax    = "max"
)

// imageQualityRecordMaxLen 与 usage_logs.image_quality 列宽一致。
const imageQualityRecordMaxLen = 16

// ImageQualityOrder 是账号能力矩阵与分组价格矩阵的列顺序。
var ImageQualityOrder = []string{ImageQualityAuto, ImageQualityLow, ImageQualityMedium, ImageQualityHigh, ImageQualityXHigh, ImageQualityMax}

// imageAutoQualityOnly 是只按 auto/不传 列计价的平台使用的质量列。
var imageAutoQualityOnly = []string{ImageQualityAuto}

// ImagePriceQualitiesForPlatform 返回分组平台实际参与计价的质量列。只有 OpenAI 请求会携带
// quality 并按质量取价，因此 OpenAI 与可能包含 OpenAI 账号的 composite 分组使用完整矩阵；
// 其他平台（Gemini、Antigravity、Grok 等）只按 auto/不传 列计价。返回值为只读共享切片。
func ImagePriceQualitiesForPlatform(platform string) []string {
	switch platform {
	case PlatformOpenAI, PlatformComposite:
		return ImageQualityOrder
	default:
		return imageAutoQualityOnly
	}
}

// ImageSizeTierOrder 是 OpenAI 账号能力矩阵与分组价格矩阵的行顺序。
var ImageSizeTierOrder = []string{ImageBillingSize1K, ImageBillingSize2K, ImageBillingSize4K}

// GeminiImageSizeTierOrder 是 Gemini 账号尺寸档位与 Gemini 分组价格表的行顺序，比 OpenAI 多出 8K。
var GeminiImageSizeTierOrder = []string{ImageBillingSize1K, ImageBillingSize2K, ImageBillingSize4K, ImageBillingSize8K}

// ImagePriceTiersForPlatform 返回分组价格表的尺寸行：Gemini 分组为 1K/2K/4K/8K，其他平台为 1K/2K/4K。
// 返回值为只读共享切片。
func ImagePriceTiersForPlatform(platform string) []string {
	if platform == PlatformGemini {
		return GeminiImageSizeTierOrder
	}
	return ImageSizeTierOrder
}

// NormalizeImageQuality 把请求的 quality 归入矩阵的列：缺省与 auto 归为 auto，
// low/medium/high/xhigh/max 归为对应列；其他取值（standard、hd 等）返回 false，表示不受质量约束。
func NormalizeImageQuality(raw string) (string, bool) {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	if normalized == "" {
		return ImageQualityAuto, true
	}
	for _, quality := range ImageQualityOrder {
		if normalized == quality {
			return quality, true
		}
	}
	return "", false
}

// ImageQualityForRecord 返回写入使用记录的质量：缺省记为 auto，矩阵内取值记为对应列，
// 其他取值按小写原样记录（截断到列宽）。
func ImageQualityForRecord(raw string) string {
	if quality, ok := NormalizeImageQuality(raw); ok {
		return quality
	}
	normalized := strings.ToLower(strings.TrimSpace(raw))
	if len(normalized) > imageQualityRecordMaxLen {
		normalized = normalized[:imageQualityRecordMaxLen]
	}
	return normalized
}

// ImageBillingQualityOrDefault 返回计费使用的质量列：矩阵外的取值按 auto 计价。
func ImageBillingQualityOrDefault(raw string) string {
	if quality, ok := NormalizeImageQuality(raw); ok {
		return quality
	}
	return ImageQualityAuto
}

// normalizeImageSizeTierKey 规范化价格矩阵的尺寸键。8K 对所有平台都可存储，
// 只有 Gemini 分组会展示并按它计价；其他平台的请求不会归入 8K 档。
func normalizeImageSizeTierKey(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	for _, tier := range GeminiImageSizeTierOrder {
		if strings.EqualFold(trimmed, tier) {
			return tier, true
		}
	}
	return "", false
}

// ImageQualityPrices 是分组的图片单价矩阵：尺寸档位 -> 质量 -> 单价（USD/张）。缺少的格子表示未配置。
type ImageQualityPrices map[string]map[string]float64

// Lookup 返回指定尺寸与质量的单价，未配置时返回 nil。
func (p ImageQualityPrices) Lookup(tier, quality string) *float64 {
	if len(p) == 0 {
		return nil
	}
	row, ok := p[tier]
	if !ok {
		return nil
	}
	price, ok := row[quality]
	if !ok {
		return nil
	}
	return &price
}

// IsEmpty 报告矩阵是否没有任何已配置的格子。
func (p ImageQualityPrices) IsEmpty() bool {
	for _, row := range p {
		if len(row) > 0 {
			return false
		}
	}
	return true
}

// Clone 深拷贝矩阵；空矩阵返回 nil。
func (p ImageQualityPrices) Clone() ImageQualityPrices {
	if p.IsEmpty() {
		return nil
	}
	out := make(ImageQualityPrices, len(p))
	for tier, row := range p {
		if len(row) == 0 {
			continue
		}
		copied := make(map[string]float64, len(row))
		for quality, price := range row {
			copied[quality] = price
		}
		out[tier] = copied
	}
	return out
}

// NormalizeImageQualityPrices 校验并规范化管理端提交的价格矩阵：尺寸与质量键必须在矩阵内，
// 单价必须是非负有限数。空矩阵返回 nil。
func NormalizeImageQualityPrices(in map[string]map[string]float64) (ImageQualityPrices, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make(ImageQualityPrices, len(in))
	for rawTier, row := range in {
		tier, ok := normalizeImageSizeTierKey(rawTier)
		if !ok {
			return nil, fmt.Errorf("invalid image size tier %q in image_quality_prices", rawTier)
		}
		for rawQuality, price := range row {
			quality := strings.ToLower(strings.TrimSpace(rawQuality))
			if normalized, ok := NormalizeImageQuality(quality); !ok || quality == "" || normalized != quality {
				return nil, fmt.Errorf("invalid image quality %q in image_quality_prices", rawQuality)
			}
			if price < 0 || math.IsNaN(price) || math.IsInf(price, 0) {
				return nil, fmt.Errorf("image_quality_prices[%s][%s] must be a non-negative number", tier, quality)
			}
			if out[tier] == nil {
				out[tier] = make(map[string]float64, len(ImageQualityOrder))
			}
			out[tier][quality] = price
		}
	}
	if out.IsEmpty() {
		return nil, nil
	}
	return out, nil
}

// GroupImageCapabilities 是分组内 OpenAI 账号生图「尺寸档位 × 质量」能力的并集。
type GroupImageCapabilities struct {
	// Unlimited 为 true 时所有格子都可用：分组内没有 OpenAI 账号，或至少一个账号不限。
	Unlimited bool `json:"unlimited"`
	// Capabilities 是能力并集，档位与质量均按矩阵顺序排列；Unlimited 时为全部格子。
	Capabilities map[string][]string `json:"capabilities"`
}

func fullOpenAIImageCapabilities() map[string][]string {
	out := make(map[string][]string, len(ImageSizeTierOrder))
	for _, tier := range ImageSizeTierOrder {
		out[tier] = append([]string(nil), ImageQualityOrder...)
	}
	return out
}

// unionOpenAIImageCapabilities 计算账号生图能力并集，只统计 OpenAI 账号。
func unionOpenAIImageCapabilities(accounts []Account) *GroupImageCapabilities {
	union := make(map[string]map[string]struct{}, len(ImageSizeTierOrder))
	openAIAccounts := 0
	for i := range accounts {
		if accounts[i].Platform != PlatformOpenAI {
			continue
		}
		openAIAccounts++
		capabilities := accounts[i].OpenAIImageCapabilities()
		if capabilities == nil {
			return &GroupImageCapabilities{Unlimited: true, Capabilities: fullOpenAIImageCapabilities()}
		}
		for tier, qualities := range capabilities {
			if union[tier] == nil {
				union[tier] = make(map[string]struct{}, len(ImageQualityOrder))
			}
			for _, quality := range qualities {
				union[tier][quality] = struct{}{}
			}
		}
	}
	if openAIAccounts == 0 {
		return &GroupImageCapabilities{Unlimited: true, Capabilities: fullOpenAIImageCapabilities()}
	}
	out := make(map[string][]string, len(union))
	cells := 0
	for _, tier := range ImageSizeTierOrder {
		set := union[tier]
		if len(set) == 0 {
			continue
		}
		qualities := make([]string, 0, len(set))
		for _, quality := range ImageQualityOrder {
			if _, ok := set[quality]; ok {
				qualities = append(qualities, quality)
			}
		}
		out[tier] = qualities
		cells += len(qualities)
	}
	return &GroupImageCapabilities{
		Unlimited:    cells == len(ImageSizeTierOrder)*len(ImageQualityOrder),
		Capabilities: out,
	}
}

// ImageQualityPricesFromSizePrices 把按尺寸的单价扩展为价格矩阵（同一尺寸的全部质量同价），
// 口径与迁移 258 一致；nil 表示该尺寸未配置。
func ImageQualityPricesFromSizePrices(price1K, price2K, price4K *float64) ImageQualityPrices {
	out := ImageQualityPrices{}
	for tier, price := range map[string]*float64{ImageBillingSize1K: price1K, ImageBillingSize2K: price2K, ImageBillingSize4K: price4K} {
		if price == nil {
			continue
		}
		row := make(map[string]float64, len(ImageQualityOrder))
		for _, quality := range ImageQualityOrder {
			row[quality] = *price
		}
		out[tier] = row
	}
	if out.IsEmpty() {
		return nil
	}
	return out
}
