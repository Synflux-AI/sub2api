package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// AccountExtraOpenAIImageSizeTiers 是旧版账号允许承接的生图尺寸档位列表（1K/2K/4K）。
// 仅在账号没有 AccountExtraOpenAIImageCapabilities 时读取：允许的档位视为支持全部质量，
// 缺省、空列表或三档齐全表示不限。
const AccountExtraOpenAIImageSizeTiers = "openai_image_size_tiers"

// AccountExtraOpenAIImageCapabilities 是账号允许承接的生图「尺寸档位 × 质量」矩阵，
// 形如 {"1K":["auto","low"],"2K":["low"]}；缺少的尺寸表示不支持。键存在时优先于旧版档位列表，
// 空对象或全部格子都勾选表示不限。
const AccountExtraOpenAIImageCapabilities = "openai_image_capabilities"

const openAIImageSizeTierUnsupportedReason = "image_size_tier_unsupported"

var openAIImageSizeTierOrder = ImageSizeTierOrder

// openAIImageSizeTestSizes 是测试连接按账号最低允许档位发送的尺寸，各档取该档内的常用尺寸。
var openAIImageSizeTestSizes = map[string]string{
	ImageBillingSize1K: "1024x1024",
	ImageBillingSize2K: "1536x1024",
	ImageBillingSize4K: "3840x2160",
}

func accountExtraStringList(raw any) []string {
	switch values := raw.(type) {
	case []any:
		out := make([]string, 0, len(values))
		for _, item := range values {
			if value, ok := item.(string); ok {
				out = append(out, value)
			}
		}
		return out
	case []string:
		return values
	}
	return nil
}

// legacyOpenAIImageSizeTiers 按旧版档位列表返回允许的档位；不限时返回 nil。
func legacyOpenAIImageSizeTiers(raw any) []string {
	values := accountExtraStringList(raw)
	tiers := make([]string, 0, len(openAIImageSizeTierOrder))
	for _, tier := range openAIImageSizeTierOrder {
		for _, value := range values {
			if strings.EqualFold(strings.TrimSpace(value), tier) {
				tiers = append(tiers, tier)
				break
			}
		}
	}
	if len(tiers) == 0 || len(tiers) == len(openAIImageSizeTierOrder) {
		return nil
	}
	return tiers
}

// OpenAIImageCapabilities 返回账号允许承接的「尺寸档位 × 质量」矩阵，档位与质量均按矩阵顺序排列，
// 只包含至少支持一种质量的档位；不限时返回 nil。
func (a *Account) OpenAIImageCapabilities() map[string][]string {
	if a == nil || a.Extra == nil {
		return nil
	}
	if raw, ok := a.Extra[AccountExtraOpenAIImageCapabilities]; ok && raw != nil {
		return parseOpenAIImageCapabilities(raw)
	}
	tiers := legacyOpenAIImageSizeTiers(a.Extra[AccountExtraOpenAIImageSizeTiers])
	if tiers == nil {
		return nil
	}
	capabilities := make(map[string][]string, len(tiers))
	for _, tier := range tiers {
		capabilities[tier] = append([]string(nil), ImageQualityOrder...)
	}
	return capabilities
}

func parseOpenAIImageCapabilities(raw any) map[string][]string {
	rows := map[string][]string{}
	switch value := raw.(type) {
	case map[string]any:
		for key, item := range value {
			rows[key] = accountExtraStringList(item)
		}
	case map[string][]string:
		for key, item := range value {
			rows[key] = item
		}
	case map[string][]any:
		for key, item := range value {
			rows[key] = accountExtraStringList(item)
		}
	default:
		return nil
	}
	capabilities := make(map[string][]string, len(openAIImageSizeTierOrder))
	cells := 0
	for rawTier, values := range rows {
		tier, ok := normalizeImageSizeTierKey(rawTier)
		if !ok {
			continue
		}
		qualities := make([]string, 0, len(ImageQualityOrder))
		for _, quality := range ImageQualityOrder {
			for _, value := range values {
				if strings.EqualFold(strings.TrimSpace(value), quality) {
					qualities = append(qualities, quality)
					break
				}
			}
		}
		if len(qualities) == 0 {
			continue
		}
		if existing, dup := capabilities[tier]; dup {
			cells -= len(existing)
			qualities = mergeOrderedQualities(existing, qualities)
		}
		capabilities[tier] = qualities
		cells += len(qualities)
	}
	if cells == 0 || cells == len(openAIImageSizeTierOrder)*len(ImageQualityOrder) {
		return nil
	}
	return capabilities
}

func mergeOrderedQualities(a, b []string) []string {
	merged := make([]string, 0, len(ImageQualityOrder))
	for _, quality := range ImageQualityOrder {
		if slices.Contains(a, quality) || slices.Contains(b, quality) {
			merged = append(merged, quality)
		}
	}
	return merged
}

// openAIImageTiersForQuality 返回账号对 quality 允许的档位：quality 为空表示不限质量（任一质量即可）。
// 三档都允许时返回 nil，一档都不允许时返回空切片。
func (a *Account) openAIImageTiersForQuality(quality string) []string {
	capabilities := a.OpenAIImageCapabilities()
	if capabilities == nil {
		return nil
	}
	tiers := make([]string, 0, len(openAIImageSizeTierOrder))
	for _, tier := range openAIImageSizeTierOrder {
		qualities := capabilities[tier]
		if len(qualities) == 0 {
			continue
		}
		if quality == "" || slices.Contains(qualities, quality) {
			tiers = append(tiers, tier)
		}
	}
	if len(tiers) == len(openAIImageSizeTierOrder) {
		return nil
	}
	return tiers
}

// OpenAIImageSizeTiers 按 1K、2K、4K 顺序返回账号至少支持一种质量的尺寸档位；三档都支持时返回 nil。
func (a *Account) OpenAIImageSizeTiers() []string {
	return a.openAIImageTiersForQuality("")
}

// SupportsOpenAIImageSizeTier 报告账号是否允许承接该尺寸档位（任一质量）。
func (a *Account) SupportsOpenAIImageSizeTier(tier string) bool {
	return a.SupportsOpenAIImageRequest(tier, "")
}

// SupportsOpenAIImageRequest 报告账号是否允许承接「tier × quality」：tier 为空表示任一档位，
// quality 为空表示不受质量约束。
func (a *Account) SupportsOpenAIImageRequest(tier string, quality string) bool {
	tiers := a.openAIImageTiersForQuality(quality)
	if tiers == nil {
		return true
	}
	if tier == "" {
		return len(tiers) > 0
	}
	return slices.Contains(tiers, tier)
}

// OpenAIImageTestSize 返回测试连接应发送的尺寸：不限档位时为空（沿用上游默认），
// 否则取账号最低允许档位的代表尺寸。
func (a *Account) OpenAIImageTestSize() string {
	tiers := a.OpenAIImageSizeTiers()
	if len(tiers) == 0 {
		return ""
	}
	return openAIImageSizeTestSizes[tiers[0]]
}

// OpenAIImageTestQuality 返回测试连接应发送的质量：账号测试档位支持 auto/不传 时为空（不传 quality），
// 否则取该档位允许的最低质量。
func (a *Account) OpenAIImageTestQuality() string {
	capabilities := a.OpenAIImageCapabilities()
	if capabilities == nil {
		return ""
	}
	for _, tier := range openAIImageSizeTierOrder {
		qualities := capabilities[tier]
		if len(qualities) == 0 {
			continue
		}
		if slices.Contains(qualities, ImageQualityAuto) {
			return ""
		}
		return qualities[0]
	}
	return ""
}

type openAIImageSizeRoutingCtxKey struct{}

type openAIImageSizePassCtxKey struct{}

// WithOpenAIImageSizeRouting 记录生图请求的尺寸参数，OpenAI 选号据此按账号尺寸档位分流。
func WithOpenAIImageSizeRouting(ctx context.Context, size string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, openAIImageSizeRoutingCtxKey{}, strings.TrimSpace(size))
}

type openAIImageQualityRoutingCtxKey struct{}

// WithOpenAIImageRouting 记录生图请求的尺寸与质量参数，OpenAI 选号据此按账号「尺寸档位 × 质量」矩阵分流。
// quality 为请求原值：缺省与 auto 归入 auto/不传 列，矩阵外的取值（standard、hd 等）不受质量约束。
func WithOpenAIImageRouting(ctx context.Context, size string, quality string) context.Context {
	ctx = WithOpenAIImageSizeRouting(ctx, size)
	normalized, ok := NormalizeImageQuality(quality)
	if !ok {
		normalized = ""
	}
	return context.WithValue(ctx, openAIImageQualityRoutingCtxKey{}, normalized)
}

// openAIImageQualityRoutingFromContext 返回 ctx 记录的质量列；未记录或不受质量约束时返回空。
func openAIImageQualityRoutingFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	quality, _ := ctx.Value(openAIImageQualityRoutingCtxKey{}).(string)
	return quality
}

func openAIImageSizeRoutingFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	size, ok := ctx.Value(openAIImageSizeRoutingCtxKey{}).(string)
	return size, ok
}

type openAIImageSizeStickyAccountsCtxKey struct{}

// withOpenAIImageSizeStickyAccount 在未指定尺寸的选号轮次中标记请求已粘在 accountID 上
// （会话粘性、previous_response_id），档位偏好不约束这些账号；其他请求原样返回 ctx。
func withOpenAIImageSizeStickyAccount(ctx context.Context, accountID int64) context.Context {
	if ctx == nil || accountID <= 0 {
		return ctx
	}
	if pass, _ := ctx.Value(openAIImageSizePassCtxKey{}).(*openAIImageSizePass); pass == nil || pass.tier != "" {
		return ctx
	}
	prev, _ := ctx.Value(openAIImageSizeStickyAccountsCtxKey{}).([]int64)
	if slices.Contains(prev, accountID) {
		return ctx
	}
	ids := make([]int64, len(prev), len(prev)+1)
	copy(ids, prev)
	return context.WithValue(ctx, openAIImageSizeStickyAccountsCtxKey{}, append(ids, accountID))
}

func isOpenAIImageSizeStickyAccount(ctx context.Context, account *Account) bool {
	if ctx == nil || account == nil {
		return false
	}
	ids, _ := ctx.Value(openAIImageSizeStickyAccountsCtxKey{}).([]int64)
	return slices.Contains(ids, account.ID)
}

// openAIImageSizePass 是一轮选号的尺寸档位约束。
type openAIImageSizePass struct {
	// tier 非空时只放行允许该档位的账号（请求尺寸可识别）。
	tier string
	// rank 在 tier 为空时生效：只放行档位偏好层级等于 rank 的账号，
	// 请求已粘在其上的账号（会话粘性、previous_response_id）不受约束。
	rank int
	// queuedIDs 是较早轮次只能排队的账号，本轮不再选它们。
	queuedIDs map[int64]struct{}
	// nextRank 是本轮排除过的后续层级中最小的一级；为 openAIImageSizePreferenceRanks 时后续各轮没有候选。
	nextRank atomic.Int32
}

func (p *openAIImageSizePass) noteLaterRank(rank int) {
	for {
		current := p.nextRank.Load()
		if int32(rank) >= current || p.nextRank.CompareAndSwap(current, int32(rank)) {
			return
		}
	}
}

// openAIImageSizePreferenceRanks 是未指定尺寸请求的选号层级数，见 openAIImageSizePreferenceRank。
const openAIImageSizePreferenceRanks = 4

// openAIImageSizePreferenceRank 返回账号在未指定尺寸请求中的偏好层级：
// 不限档位为 0，允许 4K 为 1，允许 2K（不含 4K）为 2，仅 1K 为 3。
func openAIImageSizePreferenceRank(tiers []string) int {
	switch {
	case tiers == nil:
		return 0
	case slices.Contains(tiers, ImageBillingSize4K):
		return 1
	case slices.Contains(tiers, ImageBillingSize2K):
		return 2
	default:
		return 3
	}
}

// openAIImageSizeVetoReason 判定账号是否被当前选号轮次的尺寸档位约束排除。
func openAIImageSizeVetoReason(ctx context.Context, account *Account) (bool, string) {
	if ctx == nil || account == nil {
		return false, ""
	}
	pass, _ := ctx.Value(openAIImageSizePassCtxKey{}).(*openAIImageSizePass)
	if pass == nil {
		return false, ""
	}
	tiers := account.openAIImageTiersForQuality(openAIImageQualityRoutingFromContext(ctx))
	if pass.tier != "" {
		if tiers == nil || slices.Contains(tiers, pass.tier) {
			return false, ""
		}
		return true, openAIImageSizeTierUnsupportedReason
	}
	if tiers != nil && len(tiers) == 0 {
		// 账号在任何档位都不支持请求的质量，会话粘性也不能放行。
		return true, openAIImageSizeTierUnsupportedReason
	}
	if _, queued := pass.queuedIDs[account.ID]; queued {
		return true, openAIImageSizeTierUnsupportedReason
	}
	if isOpenAIImageSizeStickyAccount(ctx, account) {
		return false, ""
	}
	rank := openAIImageSizePreferenceRank(tiers)
	if rank == pass.rank {
		return false, ""
	}
	if rank > pass.rank {
		pass.noteLaterRank(rank)
	}
	return true, openAIImageSizeTierUnsupportedReason
}

// openAIImageSizeRoutingUsesPreference 报告 ctx 记录的生图尺寸是否按偏好层级逐层选号（未传、auto 或无法识别的尺寸）。
func openAIImageSizeRoutingUsesPreference(ctx context.Context) bool {
	size, ok := openAIImageSizeRoutingFromContext(ctx)
	if !ok {
		return false
	}
	_, explicit := ClassifyImageBillingTier(size)
	return !explicit
}

// openAIImageSizeSpilloverPass 报告本轮是否在较早轮次只拿到排队结果之后进行。这些轮次选号时不写会话粘性绑定，
// 抢到槽位后由 bindOpenAIImageSizeSpilloverAccount 处理绑定。
func openAIImageSizeSpilloverPass(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	pass, _ := ctx.Value(openAIImageSizePassCtxKey{}).(*openAIImageSizePass)
	return pass != nil && len(pass.queuedIDs) > 0
}

// bindOpenAIImageSizeSpilloverAccount 处理溢出轮次抢到槽位的选号结果的会话粘性绑定：会话仍绑定在首轮选号前的
// 账号 initialAccountID 上时保留该绑定，溢出选中的账号只服务本次请求；首轮选号前没有绑定，或绑定已在选号过程中
// 被清除、改写时，绑定选中的账号。选号结果带利润门时由 handler 在终检通过后绑定，会话保留守护父账号绑定时不改写，
// 这两种情况这里都不绑定。
func (s *OpenAIGatewayService) bindOpenAIImageSizeSpilloverAccount(ctx context.Context, groupID *int64, sessionHash string, initialAccountID int64, selection *AccountSelectionResult) {
	if strings.TrimSpace(sessionHash) == "" || selection == nil || selection.Account == nil || selection.Account.ID <= 0 || selection.Account.IsDraining() {
		return
	}
	if selection.ProfitGateActive() || preserveOpenAIGuardianParentBinding(ctx, sessionHash) {
		return
	}
	if initialAccountID > 0 {
		if current, err := s.getStickySessionAccountID(ctx, groupID, sessionHash); err == nil && current == initialAccountID {
			return
		}
	}
	_ = s.BindStickySession(ctx, groupID, sessionHash, selection.Account.ID)
}

type openAIAccountSelectFunc func(ctx context.Context) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error)

// selectOpenAIAccountByImageSizePasses 按尺寸档位约束选号，ctx 未记录生图尺寸时直接选号。
// 可识别档位的请求只选一轮，只放行允许该档位的账号。未传、auto 或无法识别的尺寸按偏好层级逐层选号：
// 先选不限档位的账号，再依次降级到允许 4K、2K、1K 的账号，跳过本轮未见到账号的层级。
// 较早轮次抢到槽位的结果优先；某轮只能排队时把该账号留作后备并继续尝试后续层级，
// 都抢不到槽位时返回最早的排队结果。返回的 LatencyMs 是各轮合计耗时。
func selectOpenAIAccountByImageSizePasses(ctx context.Context, selectFn openAIAccountSelectFunc) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	size, ok := openAIImageSizeRoutingFromContext(ctx)
	if !ok {
		return selectFn(ctx)
	}
	if tier, explicit := ClassifyImageBillingTier(size); explicit {
		return selectFn(context.WithValue(ctx, openAIImageSizePassCtxKey{}, &openAIImageSizePass{tier: tier}))
	}
	start := time.Now()
	var (
		waiting         *AccountSelectionResult
		waitingDecision OpenAIAccountScheduleDecision
		lastDecision    OpenAIAccountScheduleDecision
		lastErr         error
	)
	queuedIDs := make(map[int64]struct{})
	finish := func(selection *AccountSelectionResult, decision OpenAIAccountScheduleDecision, err error) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
		decision.LatencyMs = time.Since(start).Milliseconds()
		return selection, decision, err
	}
	for rank := 0; rank < openAIImageSizePreferenceRanks; {
		pass := &openAIImageSizePass{rank: rank, queuedIDs: queuedIDs}
		pass.nextRank.Store(openAIImageSizePreferenceRanks)
		selection, decision, err := selectFn(context.WithValue(ctx, openAIImageSizePassCtxKey{}, pass))
		switch {
		case err == nil && selection != nil && selection.Account != nil:
			if selection.Acquired || selection.WaitPlan == nil {
				return finish(selection, decision, nil)
			}
			if waiting == nil {
				waiting, waitingDecision = selection, decision
			}
			queuedIDs[selection.Account.ID] = struct{}{}
		case err != nil && !errors.Is(err, ErrNoAvailableAccounts) && !errors.Is(err, ErrNoAvailableCompactAccounts):
			if waiting != nil {
				return finish(waiting, waitingDecision, nil)
			}
			return finish(selection, decision, err)
		default:
			lastDecision, lastErr = decision, err
		}
		rank = int(pass.nextRank.Load())
	}
	if waiting != nil {
		return finish(waiting, waitingDecision, nil)
	}
	return finish(nil, lastDecision, lastErr)
}

// OpenAIImageRequestUnsupported 报告分组内持久可调度、支持该模型且具备所需端点与生图能力的
// OpenAI 账号是否都不允许请求的「尺寸档位 × 质量」，并返回给客户端的错误信息。查询绕过调度快照、
// 忽略限流冷却等临时状态；尺寸与质量都不受约束、分组内没有满足模型与能力的账号或查询失败时返回 false。
func (s *OpenAIGatewayService) OpenAIImageRequestUnsupported(
	ctx context.Context,
	groupID *int64,
	requestedModel string,
	size string,
	quality string,
	requiredCapability OpenAIEndpointCapability,
	requiredImageCapability OpenAIImagesCapability,
) (string, bool) {
	tier, _ := ClassifyImageBillingTier(size)
	qualityColumn, ok := NormalizeImageQuality(quality)
	if !ok {
		qualityColumn = ""
	}
	if (tier == "" && qualityColumn == "") || s == nil || s.accountRepo == nil {
		return "", false
	}
	requestedModel = strings.TrimSpace(requestedModel)
	queryGroupID := groupID
	includeGrouped := false
	if s.cfg.UsesSharedSimpleModePool() {
		queryGroupID = nil
		includeGrouped = true
	}
	accounts, err := s.accountRepo.ListModelAvailabilityCandidates(ctx, queryGroupID, []string{PlatformOpenAI}, includeGrouped)
	if err != nil {
		return "", false
	}
	accounts = FilterReservedAccounts(ctx, accounts)
	hasModelSupport := false
	for i := range accounts {
		if requestedModel != "" && !accounts[i].IsModelSupported(requestedModel) {
			continue
		}
		if !accountSupportsOpenAICapabilities(&accounts[i], requiredCapability, requiredImageCapability) {
			continue
		}
		hasModelSupport = true
		if accounts[i].SupportsOpenAIImageRequest(tier, qualityColumn) {
			return "", false
		}
	}
	if !hasModelSupport {
		return "", false
	}
	return openAIImageRequestUnsupportedMessage(size, tier, qualityColumn), true
}

// openAIImageRequestUnsupportedMessage 是分组缺少某「尺寸档位 × 质量」账号时返回给客户端的错误信息。
func openAIImageRequestUnsupportedMessage(size string, tier string, quality string) string {
	switch {
	case tier != "" && quality != "":
		return fmt.Sprintf("Image size %q (%s tier) with quality %q is not supported by any account in this group", strings.TrimSpace(size), tier, quality)
	case tier != "":
		return fmt.Sprintf("Image size %q (%s tier) is not supported by any account in this group", strings.TrimSpace(size), tier)
	default:
		return fmt.Sprintf("Image quality %q is not supported by any account in this group", quality)
	}
}

// OpenAIResponsesImageRequestSize 返回 Responses 请求生图工具声明的尺寸，工具未声明时取顶层 size。
func OpenAIResponsesImageRequestSize(body []byte) string {
	cfg, _ := resolveOpenAIResponsesImageBillingConfigDetailedFromBody(body, "")
	return cfg.InputSize
}

// OpenAIResponsesImageRequestQuality 返回 Responses 请求生图工具声明的质量，工具未声明时取顶层 quality。
func OpenAIResponsesImageRequestQuality(body []byte) string {
	cfg, _ := resolveOpenAIResponsesImageBillingConfigDetailedFromBody(body, "")
	return cfg.InputQuality
}
