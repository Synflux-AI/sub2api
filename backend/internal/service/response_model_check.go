package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// 后置校验（响应模型一致性）：上游在 HTTP 200 响应里声明的模型与请求不一致时，
// 按管理员配置的范围记录、告警或拦截。与内容审计共用风控中心的作用域结构与日志表，
// 但运行模式、配置键互相独立。
const (
	SettingKeyResponseModelCheckConfig = "response_model_check_config"

	ResponseModelCheckModeOff     = "off"
	ResponseModelCheckModeObserve = "observe"
	ResponseModelCheckModeBlock   = "block"

	// ContentModerationActionResponseModelMismatch 是拦截日志里的命中类别。
	ContentModerationActionResponseModelMismatch = "response_model_mismatch"

	// 拦截日志 check_stage 取值。
	ResponseModelCheckStageObserve              = "observe"
	ResponseModelCheckStagePreOutputFailover    = "pre_output_failover"
	ResponseModelCheckStageMidStreamAbort       = "mid_stream_abort"
	defaultResponseModelCheckBlockStatus        = http.StatusBadGateway
	defaultResponseModelCheckBlockMessage       = "上游返回的模型与请求不一致，已拦截本次请求，请稍后重试"
	maxResponseModelCheckRules                  = 50
	maxResponseModelCheckEquivalentPairs        = 200
	maxResponseModelCheckExcludedAccounts       = 500
	maxResponseModelCheckPatternLength          = 128
	maxResponseModelCheckBlockMessageLength     = 500
	responseModelCheckRuntimeCacheTTL           = 5 * time.Second
	responseModelCheckRuntimeRefreshTimeout     = 3 * time.Second
	responseModelCheckRecordTimeout             = 5 * time.Second
	responseModelCheckMaxConcurrentRecords      = 32
	responseModelCheckModelMaxLength            = 200
	responseModelCheckWildcardPair              = "*"
	responseModelCheckEquivalentPairAnyPlatform = ""
)

// ResponseModelCheckRule 复用内容审计的作用域语义（分组 × 模型 × 用户），另带处置。
// 不内嵌 ContentModerationScopeRule：它的 UnmarshalJSON 会被提升并吞掉处置字段。
type ResponseModelCheckRule struct {
	Name        string                       `json:"name,omitempty"`
	AllGroups   bool                         `json:"all_groups"`
	GroupIDs    []int64                      `json:"group_ids"`
	ModelFilter ContentModerationModelFilter `json:"model_filter"`
	UserFilter  ContentModerationUserFilter  `json:"user_filter"`
	// Block 为 true 时在 block 模式下拦截（换号或中断）；Alert 为 true 时写入的拦截日志
	// 带告警标记，供外部告警服务读取并发送通知。两者都为 false 时仅记录。
	Block bool `json:"block"`
	Alert bool `json:"alert"`
}

func (r *ResponseModelCheckRule) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return infraerrors.BadRequest("INVALID_RESPONSE_MODEL_CHECK_RULE", "校验范围规则不能为 null")
	}
	type rule ResponseModelCheckRule
	value := rule{AllGroups: true}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*r = ResponseModelCheckRule(value)
	return nil
}

func (r ResponseModelCheckRule) scope() ContentModerationScopeRule {
	return ContentModerationScopeRule{Name: r.Name, AllGroups: r.AllGroups, GroupIDs: r.GroupIDs, ModelFilter: r.ModelFilter, UserFilter: r.UserFilter}
}

// ResponseModelEquivalentPair 声明「发给上游 Sent、上游返回 Response」属于正常现象。
// 两侧支持 * 通配，不区分大小写；Platform 为空表示所有平台。
type ResponseModelEquivalentPair struct {
	Sent     string `json:"sent"`
	Response string `json:"response"`
	Platform string `json:"platform,omitempty"`
}

type ResponseModelCheckConfig struct {
	Mode                  string                        `json:"mode"`
	Rules                 []ResponseModelCheckRule      `json:"rules"`
	ExcludedAccountIDs    []int64                       `json:"excluded_account_ids"`
	IgnoreVersionVariants bool                          `json:"ignore_version_variants"`
	IgnoreMapping         bool                          `json:"ignore_mapping"`
	EquivalentPairs       []ResponseModelEquivalentPair `json:"equivalent_pairs"`
	BlockStatus           int                           `json:"block_status"`
	BlockMessage          string                        `json:"block_message"`
}

func DefaultResponseModelCheckConfig() *ResponseModelCheckConfig {
	return &ResponseModelCheckConfig{
		Mode:                  ResponseModelCheckModeOff,
		Rules:                 []ResponseModelCheckRule{},
		ExcludedAccountIDs:    []int64{},
		IgnoreVersionVariants: true,
		IgnoreMapping:         true,
		EquivalentPairs:       []ResponseModelEquivalentPair{},
		BlockStatus:           defaultResponseModelCheckBlockStatus,
		BlockMessage:          defaultResponseModelCheckBlockMessage,
	}
}

func (cfg *ResponseModelCheckConfig) normalize() {
	cfg.Mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	if cfg.Mode == "" {
		cfg.Mode = ResponseModelCheckModeOff
	}
	if cfg.Rules == nil {
		cfg.Rules = []ResponseModelCheckRule{}
	}
	for i := range cfg.Rules {
		r := &cfg.Rules[i]
		r.Name = strings.TrimSpace(r.Name)
		r.GroupIDs = normalizeInt64IDs(r.GroupIDs)
		r.UserFilter = r.UserFilter.normalized()
		kind := strings.ToLower(strings.TrimSpace(r.ModelFilter.Type))
		r.ModelFilter = normalizeContentModerationModelFilter(r.ModelFilter)
		if kind != "" && kind != r.ModelFilter.Type {
			r.ModelFilter.Type = kind
		}
	}
	cfg.ExcludedAccountIDs = normalizeInt64IDs(cfg.ExcludedAccountIDs)
	if cfg.ExcludedAccountIDs == nil {
		cfg.ExcludedAccountIDs = []int64{}
	}
	pairs := make([]ResponseModelEquivalentPair, 0, len(cfg.EquivalentPairs))
	seen := make(map[ResponseModelEquivalentPair]struct{}, len(cfg.EquivalentPairs))
	for _, p := range cfg.EquivalentPairs {
		p.Sent = collapseResponseModelWildcards(strings.ToLower(strings.TrimSpace(p.Sent)))
		p.Response = collapseResponseModelWildcards(strings.ToLower(strings.TrimSpace(p.Response)))
		p.Platform = strings.ToLower(strings.TrimSpace(p.Platform))
		if p.Sent == "" && p.Response == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		pairs = append(pairs, p)
	}
	cfg.EquivalentPairs = pairs
	if cfg.BlockStatus == 0 {
		cfg.BlockStatus = defaultResponseModelCheckBlockStatus
	}
	cfg.BlockMessage = strings.TrimSpace(cfg.BlockMessage)
	if cfg.BlockMessage == "" {
		cfg.BlockMessage = defaultResponseModelCheckBlockMessage
	}
}

func (s *ContentModerationService) validateResponseModelCheckConfig(ctx context.Context, cfg *ResponseModelCheckConfig) error {
	switch cfg.Mode {
	case ResponseModelCheckModeOff, ResponseModelCheckModeObserve, ResponseModelCheckModeBlock:
	default:
		return infraerrors.BadRequest("INVALID_RESPONSE_MODEL_CHECK_MODE", "后置校验运行模式无效")
	}
	if len(cfg.Rules) > maxResponseModelCheckRules {
		return infraerrors.BadRequest("INVALID_RESPONSE_MODEL_CHECK_RULE", fmt.Sprintf("校验范围规则最多 %d 条", maxResponseModelCheckRules))
	}
	for _, r := range cfg.Rules {
		if utf8.RuneCountInString(r.Name) > 80 || (!r.AllGroups && len(r.GroupIDs) == 0) {
			return infraerrors.BadRequest("INVALID_RESPONSE_MODEL_CHECK_RULE", "规则名称最多 80 字，限定分组时至少选择一个分组")
		}
		if err := s.validateScope(ctx, r.scope()); err != nil {
			return err
		}
	}
	if len(cfg.ExcludedAccountIDs) > maxResponseModelCheckExcludedAccounts {
		return infraerrors.BadRequest("INVALID_RESPONSE_MODEL_CHECK_ACCOUNTS", fmt.Sprintf("排除上游账号最多 %d 个", maxResponseModelCheckExcludedAccounts))
	}
	if len(cfg.EquivalentPairs) > maxResponseModelCheckEquivalentPairs {
		return infraerrors.BadRequest("INVALID_RESPONSE_MODEL_CHECK_PAIR", fmt.Sprintf("等价模型对最多 %d 条", maxResponseModelCheckEquivalentPairs))
	}
	for _, p := range cfg.EquivalentPairs {
		if p.Sent == "" || p.Response == "" {
			return infraerrors.BadRequest("INVALID_RESPONSE_MODEL_CHECK_PAIR", "等价模型对的发送模型与返回模型都不能为空")
		}
		if utf8.RuneCountInString(p.Sent) > maxResponseModelCheckPatternLength || utf8.RuneCountInString(p.Response) > maxResponseModelCheckPatternLength {
			return infraerrors.BadRequest("INVALID_RESPONSE_MODEL_CHECK_PAIR", fmt.Sprintf("等价模型对单项最多 %d 字符", maxResponseModelCheckPatternLength))
		}
		if p.Sent == responseModelCheckWildcardPair && p.Response == responseModelCheckWildcardPair {
			return infraerrors.BadRequest("INVALID_RESPONSE_MODEL_CHECK_PAIR", "不允许 * → * 的等价模型对，它会让校验整体失效")
		}
		if p.Platform != responseModelCheckEquivalentPairAnyPlatform && !domain.IsConcretePlatform(p.Platform) {
			return infraerrors.BadRequest("INVALID_RESPONSE_MODEL_CHECK_PAIR", fmt.Sprintf("等价模型对的平台 %q 无效", p.Platform))
		}
	}
	if cfg.BlockStatus < 400 || cfg.BlockStatus > 599 {
		return infraerrors.BadRequest("INVALID_RESPONSE_MODEL_CHECK_STATUS", "拦截状态码必须在 400–599 之间")
	}
	if utf8.RuneCountInString(cfg.BlockMessage) > maxResponseModelCheckBlockMessageLength {
		return infraerrors.BadRequest("INVALID_RESPONSE_MODEL_CHECK_MESSAGE", fmt.Sprintf("拦截提示最多 %d 字", maxResponseModelCheckBlockMessageLength))
	}
	return nil
}

func parseResponseModelCheckConfig(raw string) (*ResponseModelCheckConfig, error) {
	cfg := DefaultResponseModelCheckConfig()
	if strings.TrimSpace(raw) == "" {
		return cfg, nil
	}
	if err := json.Unmarshal([]byte(raw), cfg); err != nil {
		return nil, fmt.Errorf("parse response model check config: %w", err)
	}
	cfg.normalize()
	return cfg, nil
}

// GetResponseModelCheckConfig 读取后置校验配置；未配置时返回默认值（停用）。
func (s *ContentModerationService) GetResponseModelCheckConfig(ctx context.Context) (*ResponseModelCheckConfig, error) {
	if s == nil || s.settingRepo == nil {
		return nil, errors.New("content moderation setting repository unavailable")
	}
	raw, err := s.settingRepo.GetValue(ctx, SettingKeyResponseModelCheckConfig)
	if err != nil {
		if errors.Is(err, ErrSettingNotFound) {
			return DefaultResponseModelCheckConfig(), nil
		}
		return nil, err
	}
	return parseResponseModelCheckConfig(raw)
}

// UpdateResponseModelCheckConfig 整体替换后置校验配置，校验通过后立即刷新本实例运行时快照。
func (s *ContentModerationService) UpdateResponseModelCheckConfig(ctx context.Context, cfg *ResponseModelCheckConfig) (*ResponseModelCheckConfig, error) {
	if s == nil || s.settingRepo == nil {
		return nil, errors.New("content moderation setting repository unavailable")
	}
	if cfg == nil {
		return nil, infraerrors.BadRequest("INVALID_RESPONSE_MODEL_CHECK_CONFIG", "后置校验配置不能为空")
	}
	next := *cfg
	next.Rules = append([]ResponseModelCheckRule{}, cfg.Rules...)
	next.ExcludedAccountIDs = append([]int64{}, cfg.ExcludedAccountIDs...)
	next.EquivalentPairs = append([]ResponseModelEquivalentPair{}, cfg.EquivalentPairs...)
	next.normalize()
	if err := s.validateResponseModelCheckConfig(ctx, &next); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(&next)
	if err != nil {
		return nil, fmt.Errorf("marshal response model check config: %w", err)
	}
	if err := s.settingRepo.Set(ctx, SettingKeyResponseModelCheckConfig, string(raw)); err != nil {
		return nil, err
	}
	s.storeResponseModelCheckSnapshot(&next)
	return &next, nil
}

// ── 运行时快照 ──

type compiledResponseModelCheckRule struct {
	scope compiledScopeRule
	block bool
	alert bool
}

type compiledResponseModelEquivalentPair struct {
	sent, response *regexp.Regexp
	platform       string
}

type responseModelCheckSnapshot struct {
	loadedAt         time.Time
	config           *ResponseModelCheckConfig
	rules            []compiledResponseModelCheckRule
	excludedAccounts map[int64]struct{}
	pairs            []compiledResponseModelEquivalentPair
}

func compileResponseModelCheckSnapshot(cfg *ResponseModelCheckConfig) *responseModelCheckSnapshot {
	snap := &responseModelCheckSnapshot{loadedAt: time.Now(), config: cfg, excludedAccounts: moderationIDSet(cfg.ExcludedAccountIDs)}
	for _, r := range cfg.Rules {
		snap.rules = append(snap.rules, compiledResponseModelCheckRule{scope: compileScopeRule(r.scope()), block: r.Block, alert: r.Alert})
	}
	for _, p := range cfg.EquivalentPairs {
		snap.pairs = append(snap.pairs, compiledResponseModelEquivalentPair{
			sent:     compileResponseModelWildcard(p.Sent),
			response: compileResponseModelWildcard(p.Response),
			platform: p.Platform,
		})
	}
	return snap
}

var responseModelWildcardRun = regexp.MustCompile(`\*{2,}`)

// collapseResponseModelWildcards 把连续的 * 折叠成一个：** 与 * 语义相同，
// 不折叠的话 ** → * 能绕过「禁止 * → *」的校验。
func collapseResponseModelWildcards(pattern string) string {
	if !strings.Contains(pattern, "**") {
		return pattern
	}
	return responseModelWildcardRun.ReplaceAllString(pattern, "*")
}

func compileResponseModelWildcard(pattern string) *regexp.Regexp {
	parts := strings.Split(strings.ToLower(pattern), "*")
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}
	return regexp.MustCompile("^" + strings.Join(parts, ".*") + "$")
}

// responseModelCheckProvider 是网关各 Forward 路径取后置校验配置的入口。
// 转发服务有十几个且各自注入，逐个加构造参数代价过高；ContentModerationService 是单例，
// 构造时把自己登记进来。未登记（单测、未装配）时后置校验整体不生效。
var responseModelCheckProvider atomic.Pointer[ContentModerationService]

type responseModelCheckRuntime struct {
	snapshot  atomic.Pointer[responseModelCheckSnapshot]
	refreshMu sync.Mutex
}

func registerResponseModelCheckProvider(s *ContentModerationService) {
	if s != nil && s.settingRepo != nil {
		responseModelCheckProvider.Store(s)
	}
}

func (s *ContentModerationService) storeResponseModelCheckSnapshot(cfg *ResponseModelCheckConfig) {
	if s == nil || cfg == nil {
		return
	}
	s.responseModelCheck.snapshot.Store(compileResponseModelCheckSnapshot(cfg))
}

// loadResponseModelCheckSnapshot 读缓存快照；过期时异步刷新、继续用旧值，首次加载同步读。
// 读失败时按「不校验」放行：校验是附加保护，不能因配置读失败拦正常流量。
func (s *ContentModerationService) loadResponseModelCheckSnapshot() *responseModelCheckSnapshot {
	if s == nil || s.settingRepo == nil {
		return nil
	}
	if snap := s.responseModelCheck.snapshot.Load(); snap != nil {
		if time.Since(snap.loadedAt) >= responseModelCheckRuntimeCacheTTL && s.responseModelCheck.refreshMu.TryLock() {
			go func() {
				defer s.responseModelCheck.refreshMu.Unlock()
				s.refreshResponseModelCheckSnapshot()
			}()
		}
		return snap
	}
	s.responseModelCheck.refreshMu.Lock()
	defer s.responseModelCheck.refreshMu.Unlock()
	if snap := s.responseModelCheck.snapshot.Load(); snap != nil {
		return snap
	}
	return s.refreshResponseModelCheckSnapshot()
}

func (s *ContentModerationService) refreshResponseModelCheckSnapshot() *responseModelCheckSnapshot {
	ctx, cancel := context.WithTimeout(context.Background(), responseModelCheckRuntimeRefreshTimeout)
	defer cancel()
	cfg, err := s.GetResponseModelCheckConfig(ctx)
	if err != nil {
		slog.Warn("response_model_check.snapshot_load_failed", "error", err)
		if old := s.responseModelCheck.snapshot.Load(); old != nil {
			// 保留旧配置，推迟到下一个 TTL 再试，避免每个请求都打一次数据库。
			retry := *old
			retry.loadedAt = time.Now()
			s.responseModelCheck.snapshot.Store(&retry)
			return &retry
		}
		// 首次加载就失败（启动时库抖动、存储的 JSON 无法解析）：缓存一份 off 快照，
		// 按「不校验」放行并推迟到下一个 TTL 后台重试。否则每个请求都会排队抢 refreshMu
		// 同步查库，单次最多阻塞 refresh 超时，整个网关被串行化。
		fallback := compileResponseModelCheckSnapshot(DefaultResponseModelCheckConfig())
		s.responseModelCheck.snapshot.Store(fallback)
		return fallback
	}
	snap := compileResponseModelCheckSnapshot(cfg)
	s.responseModelCheck.snapshot.Store(snap)
	return snap
}

// responseModelCheckDecision 是一次尝试命中的范围与处置。nil 表示不校验。
type responseModelCheckDecision struct {
	snapshot  *responseModelCheckSnapshot
	block     bool // 已合并 mode：只有 block 模式且规则勾选拦截才为 true
	alert     bool
	accountID int64
	platform  string
	userID    int64
	apiKeyID  int64
	groupID   *int64
}

// resolve 按「任意一条规则命中」取最严格处置（拦截 > 告警 > 记录）。
func (snap *responseModelCheckSnapshot) resolve(userID int64, groupID *int64, model string, accountID int64) (matched, block, alert bool) {
	if snap == nil || snap.config == nil || snap.config.Mode == ResponseModelCheckModeOff || len(snap.rules) == 0 {
		return false, false, false
	}
	if _, excluded := snap.excludedAccounts[accountID]; excluded && accountID > 0 {
		return false, false, false
	}
	model = strings.ToLower(strings.TrimSpace(model))
	for _, rule := range snap.rules {
		_, selected := rule.scope.users[userID]
		if !matchesModerationFilter(rule.scope.userMode, selected) || !rule.scope.matchesTarget(groupID, model) {
			continue
		}
		matched = true
		block = block || rule.block
		alert = alert || rule.alert
	}
	if snap.config.Mode != ResponseModelCheckModeBlock {
		block = false
	}
	return matched, block, alert
}

// ── 判定 ──

var responseModelVersionSuffix = regexp.MustCompile(`-(latest|\d{4}-\d{2}-\d{2}|\d{8})$`)

// normalizeResponseModelVersion 剥离 models/ 前缀与末尾 -latest、-YYYY-MM-DD、-YYYYMMDD，
// 与告警中心「忽略版本变体」同一口径。
func normalizeResponseModelVersion(model string) string {
	model = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(model)), "models/")
	for {
		trimmed := responseModelVersionSuffix.ReplaceAllString(model, "")
		if trimmed == model {
			return model
		}
		model = trimmed
	}
}

// matches 判断上游声明的模型是否可接受。sentModel 是发给上游的模型，clientModel 是客户原请求模型。
func (snap *responseModelCheckSnapshot) matches(platform, sentModel, clientModel, observed string) bool {
	observed = strings.TrimSpace(observed)
	if observed == "" {
		return true
	}
	sentModel = strings.TrimSpace(sentModel)
	clientModel = strings.TrimSpace(clientModel)
	if sentModel == "" {
		sentModel = clientModel
	}
	candidates := []string{sentModel}
	if snap.config.IgnoreMapping && clientModel != "" && !strings.EqualFold(clientModel, sentModel) {
		candidates = append(candidates, clientModel)
	}
	for _, expected := range candidates {
		if expected == "" {
			continue
		}
		if upstreamModelsMatchForAudit(expected, observed) {
			return true
		}
		if snap.config.IgnoreVersionVariants && normalizeResponseModelVersion(expected) == normalizeResponseModelVersion(observed) {
			return true
		}
	}
	lowerObserved := strings.ToLower(observed)
	platform = strings.ToLower(strings.TrimSpace(platform))
	for _, pair := range snap.pairs {
		if pair.platform != responseModelCheckEquivalentPairAnyPlatform && pair.platform != platform {
			continue
		}
		if !pair.response.MatchString(lowerObserved) {
			continue
		}
		for _, expected := range candidates {
			if expected != "" && pair.sent.MatchString(strings.ToLower(expected)) {
				return true
			}
		}
	}
	return false
}

func truncateResponseModel(model string) string {
	model = strings.TrimSpace(model)
	if len(model) > responseModelCheckModelMaxLength {
		return model[:responseModelCheckModelMaxLength]
	}
	return model
}

// ResponseModelCheckConfigView 是管理端读取视图：在配置之外回填规则里用户与排除账号的简要信息，
// 供页面显示名称而非裸 ID。已删除的账号、用户不返回。
type ResponseModelCheckConfigView struct {
	*ResponseModelCheckConfig
	RuleUsers        []ContentModerationUser            `json:"rule_users"`
	ExcludedAccounts []ContentModerationExcludedAccount `json:"excluded_accounts"`
}

// ResponseModelCheckConfigView 读取配置并回填名称；回填失败不影响配置本身返回。
func (s *ContentModerationService) ResponseModelCheckConfigView(ctx context.Context, cfg *ResponseModelCheckConfig) *ResponseModelCheckConfigView {
	view := &ResponseModelCheckConfigView{ResponseModelCheckConfig: cfg, RuleUsers: []ContentModerationUser{}, ExcludedAccounts: []ContentModerationExcludedAccount{}}
	if s == nil || s.repo == nil || cfg == nil {
		return view
	}
	var userIDs []int64
	for _, r := range cfg.Rules {
		userIDs = append(userIDs, r.UserFilter.UserIDs...)
	}
	if userIDs = normalizeInt64IDs(userIDs); len(userIDs) > 0 {
		if users, err := s.repo.ListModerationUsersByIDs(ctx, userIDs); err == nil && users != nil {
			view.RuleUsers = users
		} else if err != nil {
			slog.Warn("response_model_check.list_rule_users_failed", "error", err)
		}
	}
	if len(cfg.ExcludedAccountIDs) > 0 {
		if accounts, err := s.repo.ListModerationAccountsByIDs(ctx, cfg.ExcludedAccountIDs); err == nil && accounts != nil {
			view.ExcludedAccounts = accounts
		} else if err != nil {
			slog.Warn("response_model_check.list_excluded_accounts_failed", "error", err)
		}
	}
	return view
}
