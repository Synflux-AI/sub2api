package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// AccountExtraGeminiImageSizeTiers 是 Gemini 账号允许承接的生图尺寸档位列表（1K/2K/4K/8K）。
// 缺省、空列表或四档齐全表示不限。
const AccountExtraGeminiImageSizeTiers = "gemini_image_size_tiers"

// GeminiImageSizeTiers 按 1K/2K/4K/8K 顺序返回 Gemini 账号允许承接的尺寸档位；不限时返回 nil。
func (a *Account) GeminiImageSizeTiers() []string {
	if a == nil || a.Extra == nil {
		return nil
	}
	values := accountExtraStringList(a.Extra[AccountExtraGeminiImageSizeTiers])
	tiers := make([]string, 0, len(GeminiImageSizeTierOrder))
	for _, tier := range GeminiImageSizeTierOrder {
		for _, value := range values {
			if strings.EqualFold(strings.TrimSpace(value), tier) {
				tiers = append(tiers, tier)
				break
			}
		}
	}
	if len(tiers) == 0 || len(tiers) == len(GeminiImageSizeTierOrder) {
		return nil
	}
	return tiers
}

// SupportsGeminiImageSizeTier 报告 Gemini 账号是否允许承接该尺寸档位；tier 为空表示请求未指定尺寸，不受限制。
func (a *Account) SupportsGeminiImageSizeTier(tier string) bool {
	if tier == "" {
		return true
	}
	tiers := a.GeminiImageSizeTiers()
	return tiers == nil || slices.Contains(tiers, tier)
}

type geminiImageSizeRoutingCtxKey struct{}

// ExtractGeminiImageSizeTier 从 Gemini 原生请求体读取 generationConfig.imageConfig.imageSize 并归入档位；
// 未传或无法识别时返回空，表示不按尺寸选号。
func ExtractGeminiImageSizeTier(body []byte) string {
	tier, ok := ClassifyImageBillingTier((&GeminiMessagesCompatService{}).extractImageInputSize(body))
	if !ok {
		return ""
	}
	return tier
}

// WithGeminiImageSizeRouting 记录 Gemini 生图请求的尺寸档位，选号时只放行允许该档位的 Gemini 账号。
// tier 为空时原样返回 ctx。
func WithGeminiImageSizeRouting(ctx context.Context, tier string) context.Context {
	if ctx == nil || tier == "" {
		return ctx
	}
	return context.WithValue(ctx, geminiImageSizeRoutingCtxKey{}, tier)
}

func geminiImageSizeRoutingFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	tier, _ := ctx.Value(geminiImageSizeRoutingCtxKey{}).(string)
	return tier
}

// geminiImageSizeRoutingAllows 报告账号是否满足 ctx 记录的 Gemini 生图尺寸约束；只约束 Gemini 平台账号。
func geminiImageSizeRoutingAllows(ctx context.Context, account *Account) bool {
	if account == nil || account.Platform != PlatformGemini {
		return true
	}
	return account.SupportsGeminiImageSizeTier(geminiImageSizeRoutingFromContext(ctx))
}

// GeminiImageSizeUnsupported 在分组内有支持该模型的 Gemini 账号、但没有任何一个允许请求尺寸时返回提示与 true，
// 供 handler 在选号失败后返回 400 而不是 503。
func (s *GatewayService) GeminiImageSizeUnsupported(ctx context.Context, groupID *int64, requestedModel string, tier string) (string, bool) {
	if tier == "" || s == nil || s.accountRepo == nil {
		return "", false
	}
	queryGroupID := groupID
	includeGrouped := false
	if s.cfg != nil && s.cfg.UsesSharedSimpleModePool() {
		queryGroupID = nil
		includeGrouped = true
	}
	accounts, err := s.accountRepo.ListModelAvailabilityCandidates(ctx, queryGroupID, []string{PlatformGemini}, includeGrouped)
	if err != nil {
		return "", false
	}
	accounts = FilterReservedAccounts(ctx, accounts)
	requestedModel = strings.TrimSpace(requestedModel)
	hasModelSupport := false
	for i := range accounts {
		if requestedModel != "" && !accounts[i].IsModelSupported(requestedModel) {
			continue
		}
		hasModelSupport = true
		if accounts[i].SupportsGeminiImageSizeTier(tier) {
			return "", false
		}
	}
	if !hasModelSupport {
		return "", false
	}
	return fmt.Sprintf("No account in this group supports image size %s", tier), true
}
