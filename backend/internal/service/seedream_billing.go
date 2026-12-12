package service

import (
	"fmt"
	"strconv"
)

// ImagePixelTier 是按单张图片像素总数（宽×高）分档的单价。档位按 MaxPixels 升序，
// 单张图片落入第一个 MaxPixels >= 像素数的档位。
type ImagePixelTier struct {
	MaxPixels int64   `json:"max_pixels"`
	Price     float64 `json:"price"` // USD/张
	// Label 是该档在 image_size_breakdown / image_size 中展示的名称；为空时用 "<=<MaxPixels>px"。
	Label string `json:"label,omitempty"`
}

// ChannelImagePricing 是渠道定价「图片」模式下的按张扩展配置（Seedream 等按像素
// 总数分档、参考图按张收费、拆层逐张计价的生图模型）。PixelTiers 为空表示未配置，
// 此时图片计费沿用按尺寸档 × 张数的旧口径。
type ChannelImagePricing struct {
	PixelTiers []ImagePixelTier `json:"pixel_tiers"`
	// LayerPixelTiers 是拆层产物（底图与各图层）的档位表；为空时沿用 PixelTiers。
	LayerPixelTiers []ImagePixelTier `json:"layer_pixel_tiers,omitempty"`
	// ReferencePrice 是参考图（输入图）单价，USD/张；nil 视为 0。
	ReferencePrice *float64 `json:"reference_price,omitempty"`
	// ReferenceFreeCount 是每次请求免费的参考图张数。
	ReferenceFreeCount int `json:"reference_free_count,omitempty"`
}

// Configured 报告是否配置了像素档位表（未配置时不启用按像素计价）。
func (p *ChannelImagePricing) Configured() bool {
	return p != nil && len(p.PixelTiers) > 0
}

// Clone 返回深拷贝。
func (p *ChannelImagePricing) Clone() *ChannelImagePricing {
	if p == nil {
		return nil
	}
	cp := *p
	cp.PixelTiers = append([]ImagePixelTier(nil), p.PixelTiers...)
	if p.LayerPixelTiers != nil {
		cp.LayerPixelTiers = append([]ImagePixelTier(nil), p.LayerPixelTiers...)
	}
	if p.ReferencePrice != nil {
		v := *p.ReferencePrice
		cp.ReferencePrice = &v
	}
	return &cp
}

// ValidateChannelImagePricing 校验按张扩展配置的合法性；nil 合法。
func ValidateChannelImagePricing(p *ChannelImagePricing) error {
	if p == nil {
		return nil
	}
	if len(p.PixelTiers) == 0 && (len(p.LayerPixelTiers) > 0 || p.ReferencePrice != nil || p.ReferenceFreeCount != 0) {
		return fmt.Errorf("image_pricing: pixel_tiers is required when other image pricing fields are set")
	}
	if err := validateImagePixelTiers("pixel_tiers", p.PixelTiers); err != nil {
		return err
	}
	if err := validateImagePixelTiers("layer_pixel_tiers", p.LayerPixelTiers); err != nil {
		return err
	}
	if p.ReferencePrice != nil && *p.ReferencePrice < 0 {
		return fmt.Errorf("image_pricing: reference_price must be >= 0")
	}
	if p.ReferenceFreeCount < 0 {
		return fmt.Errorf("image_pricing: reference_free_count must be >= 0")
	}
	return nil
}

func validateImagePixelTiers(name string, tiers []ImagePixelTier) error {
	var prev int64
	for i, tier := range tiers {
		if tier.MaxPixels <= 0 {
			return fmt.Errorf("image_pricing: %s #%d max_pixels must be > 0", name, i+1)
		}
		if tier.MaxPixels <= prev {
			return fmt.Errorf("image_pricing: %s must be strictly ascending by max_pixels", name)
		}
		if tier.Price < 0 {
			return fmt.Errorf("image_pricing: %s #%d price must be >= 0", name, i+1)
		}
		prev = tier.MaxPixels
	}
	return nil
}

// SeedreamOutputImage 是一张实际产出的图片。
type SeedreamOutputImage struct {
	// Width / Height 仅用于展示，未知时为 0。
	Width, Height int
	// Pixels 是计价用的像素总数；为 0 时取 Width*Height。
	Pixels int64
	// Layer 标记拆层请求的产物（底图与各图层），按拆层档位表计价。
	Layer bool
}

func (o SeedreamOutputImage) pixelCount() int64 {
	if o.Pixels > 0 {
		return o.Pixels
	}
	return int64(o.Width) * int64(o.Height)
}

// SeedreamCost 是按张计价结果（未乘倍率）。
type SeedreamCost struct {
	ReferenceCost float64
	OutputCost    float64
	Total         float64
	// Breakdown 为档位标签 -> 张数；拆层产物的键带 "layer:" 前缀。
	Breakdown map[string]int
	// TopLabel 是命中的最高档标签（写入 usage_logs.image_size）。
	TopLabel string
	// OverflowCount 是像素超出最后一档、按最后一档计价的张数。
	OverflowCount int
}

// CalculateSeedreamCost 计算：
//
//	max(0, 参考图 − 免费张数) × 参考图单价 + Σ 每张输出 档位单价(像素总数)
//
// 没有任何产出时不计费（参考图费也不收）。
func CalculateSeedreamCost(p *ChannelImagePricing, referenceCount int, outputs []SeedreamOutputImage) SeedreamCost {
	result := SeedreamCost{Breakdown: map[string]int{}}
	if !p.Configured() || len(outputs) == 0 {
		return result
	}
	if p.ReferencePrice != nil {
		if billable := referenceCount - p.ReferenceFreeCount; billable > 0 {
			result.ReferenceCost = float64(billable) * *p.ReferencePrice
		}
	}
	topRank, topLayerRank := -1, -1
	topLayerLabel := ""
	for _, output := range outputs {
		tiers := p.PixelTiers
		if output.Layer && len(p.LayerPixelTiers) > 0 {
			tiers = p.LayerPixelTiers
		}
		idx, overflow := matchImagePixelTier(tiers, output.pixelCount())
		if overflow {
			result.OverflowCount++
		}
		tier := tiers[idx]
		result.OutputCost += tier.Price
		label := imagePixelTierLabel(tier)
		if output.Layer {
			result.Breakdown["layer:"+label]++
			if idx > topLayerRank {
				topLayerRank, topLayerLabel = idx, label
			}
			continue
		}
		result.Breakdown[label]++
		if idx > topRank {
			topRank, result.TopLabel = idx, label
		}
	}
	if result.TopLabel == "" {
		result.TopLabel = topLayerLabel
	}
	result.Total = result.ReferenceCost + result.OutputCost
	return result
}

// matchImagePixelTier 返回像素数落入的档位下标；超出最后一档时返回最后一档且 overflow=true。
func matchImagePixelTier(tiers []ImagePixelTier, pixels int64) (int, bool) {
	for i, tier := range tiers {
		if pixels <= tier.MaxPixels {
			return i, false
		}
	}
	return len(tiers) - 1, true
}

func imagePixelTierLabel(tier ImagePixelTier) string {
	if tier.Label != "" {
		return tier.Label
	}
	return "<=" + strconv.FormatInt(tier.MaxPixels, 10) + "px"
}
