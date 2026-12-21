package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	maxContentModerationRulePrefixRunes    = 1000
	maxContentModerationRuleTextRunes      = 1000
	maxContentModerationRuleNoteRunes      = 500
	maxContentModerationRuleCreatedByRunes = 255
	maxAutoRuleVersionRetries              = 5
)

var (
	ErrContentModerationRuleVersionNotFound = infraerrors.NotFound(
		"CONTENT_MODERATION_RULE_VERSION_NOT_FOUND",
		"风控规则版本不存在",
	)
	ErrContentModerationRuleVersionConflict = infraerrors.Conflict(
		"CONTENT_MODERATION_RULE_VERSION_CONFLICT",
		"风控规则版本号已存在",
	)

	contentModerationRuleVersionCodePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	contentModerationAutoRuleVersionPattern = regexp.MustCompile(`^v([1-9][0-9]*)$`)
)

// ContentModerationRuleVersion 表示一条内容审计规则版本记录（或内置只读基线）。
type ContentModerationRuleVersion struct {
	ID                int64             `json:"id"`
	Engine            string            `json:"engine"`
	VersionCode       string            `json:"version_code"`
	CommonPrefix      string            `json:"common_prefix"`
	Rules             map[string]string `json:"rules"`
	EnabledCategories []string          `json:"enabled_categories,omitempty"`
	Note              string            `json:"note"`
	CreatedBy         string            `json:"created_by"`
	IsActive          bool              `json:"is_active"`
	IsBuiltin         bool              `json:"is_builtin"`
	CreatedAt         *time.Time        `json:"created_at"`
}

// ContentModerationRuleOverride 表示试跑接口传入的草稿规则覆盖。
type ContentModerationRuleOverride struct {
	CommonPrefix      string            `json:"common_prefix"`
	Rules             map[string]string `json:"rules"`
	EnabledCategories []string          `json:"enabled_categories,omitempty"`
}

// ContentModerationRuleVersionsResult 表示规则版本列表响应。
type ContentModerationRuleVersionsResult struct {
	Engine         string                         `json:"engine"`
	ActiveVersion  string                         `json:"active_version"`
	BuiltinVersion string                         `json:"builtin_version"`
	Versions       []ContentModerationRuleVersion `json:"versions"`
}

// CreateContentModerationRuleVersionInput 表示创建新规则版本的入参。
type CreateContentModerationRuleVersionInput struct {
	Engine             string
	VersionCode        string
	CommonPrefix       string
	Rules              map[string]string
	EnabledCategories  []string
	Note               string
	CreatedBy          string
	Activate           *bool
	ClearFlaggedHashes bool
}

// ActivateContentModerationRuleVersionInput 表示激活/回滚指定规则版本的入参。
type ActivateContentModerationRuleVersionInput struct {
	Engine             string
	VersionCode        string
	ClearFlaggedHashes bool
}

// ContentModerationRuleVersionMutationResult 表示创建或激活规则版本后的响应。
type ContentModerationRuleVersionMutationResult struct {
	Version              ContentModerationRuleVersion `json:"version"`
	ActiveVersion        string                       `json:"active_version"`
	ClearedFlaggedHashes int64                        `json:"cleared_flagged_hashes"`
}

// ContentModerationRuleVersionRepository 定义内容审计规则版本的持久化仓储接口。
type ContentModerationRuleVersionRepository interface {
	ListRuleVersions(ctx context.Context, engine string) ([]ContentModerationRuleVersion, error)
	GetActiveRuleVersion(ctx context.Context, engine string) (*ContentModerationRuleVersion, error)
	CreateRuleVersion(ctx context.Context, version *ContentModerationRuleVersion) (*ContentModerationRuleVersion, error)
	ActivateRuleVersion(ctx context.Context, engine string, versionCode string) (*ContentModerationRuleVersion, error)
	DeactivateRuleVersions(ctx context.Context, engine string) error
}

func (s *ContentModerationService) ruleVersionRepo() ContentModerationRuleVersionRepository {
	if s == nil || s.repo == nil {
		return nil
	}
	repo, ok := s.repo.(ContentModerationRuleVersionRepository)
	if !ok {
		return nil
	}
	return repo
}

func normalizeRuleVersionEngine(engine string) (string, error) {
	engine = strings.TrimSpace(engine)
	if engine == "" {
		return ContentModerationEngineTypeSafe, nil
	}
	if engine != ContentModerationEngineTypeSafe {
		return "", infraerrors.BadRequest("INVALID_CONTENT_MODERATION_RULE_ENGINE", "仅支持 typesafe 引擎的规则版本管理")
	}
	return engine, nil
}

func validateAndNormalizeEnabledModerationCategories(enabledCategories []string) ([]string, error) {
	categories := ContentModerationCategories()
	if enabledCategories == nil {
		return categories, nil
	}
	if len(enabledCategories) == 0 {
		return nil, infraerrors.BadRequest("INVALID_CONTENT_MODERATION_ENABLED_CATEGORIES", "至少启用 1 个风控规则类别")
	}
	allowed := make(map[string]struct{}, len(categories))
	for _, cat := range categories {
		allowed[cat] = struct{}{}
	}
	seen := make(map[string]struct{}, len(enabledCategories))
	for _, rawCat := range enabledCategories {
		cat := strings.TrimSpace(rawCat)
		if _, ok := allowed[cat]; !ok {
			return nil, infraerrors.BadRequest("INVALID_CONTENT_MODERATION_ENABLED_CATEGORIES", fmt.Sprintf("不支持的风控规则类别: %s", rawCat))
		}
		seen[cat] = struct{}{}
	}
	normalized := make([]string, 0, len(seen))
	for _, cat := range categories {
		if _, ok := seen[cat]; ok {
			normalized = append(normalized, cat)
		}
	}
	return normalized, nil
}

func effectiveEnabledModerationCategories(enabledCategories []string) []string {
	categories := ContentModerationCategories()
	if len(enabledCategories) == 0 {
		return categories
	}
	seen := make(map[string]struct{}, len(enabledCategories))
	for _, rawCat := range enabledCategories {
		seen[strings.TrimSpace(rawCat)] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for _, cat := range categories {
		if _, ok := seen[cat]; ok {
			out = append(out, cat)
		}
	}
	if len(out) == 0 {
		return categories
	}
	return out
}

func completeModerationRuleMap(in map[string]string) map[string]string {
	categories := ContentModerationCategories()
	out := make(map[string]string, len(categories))
	for _, cat := range categories {
		if in != nil {
			out[cat] = in[cat]
		} else {
			out[cat] = ""
		}
	}
	return out
}

func validateAndNormalizeTypeSafeRuleContent(commonPrefix string, rules map[string]string, enabledCategories []string) (string, map[string]string, []string, error) {
	enabled, err := validateAndNormalizeEnabledModerationCategories(enabledCategories)
	if err != nil {
		return "", nil, nil, err
	}
	prefix := strings.TrimSpace(commonPrefix)
	if utf8.RuneCountInString(prefix) > maxContentModerationRulePrefixRunes {
		return "", nil, nil, infraerrors.BadRequest("INVALID_CONTENT_MODERATION_COMMON_PREFIX", fmt.Sprintf("公共前缀长度不能超过 %d 字符", maxContentModerationRulePrefixRunes))
	}
	categories := ContentModerationCategories()
	allowed := make(map[string]struct{}, len(categories))
	for _, cat := range categories {
		allowed[cat] = struct{}{}
	}
	for cat := range rules {
		if _, ok := allowed[cat]; !ok {
			return "", nil, nil, infraerrors.BadRequest("INVALID_CONTENT_MODERATION_RULE_CATEGORY", fmt.Sprintf("不支持的风控规则类别: %s", cat))
		}
	}
	enabledSet := make(map[string]struct{}, len(enabled))
	for _, cat := range enabled {
		enabledSet[cat] = struct{}{}
	}
	normalized := make(map[string]string, len(categories))
	for _, cat := range categories {
		raw, ok := rules[cat]
		trimmed := strings.TrimSpace(raw)
		if utf8.RuneCountInString(trimmed) > maxContentModerationRuleTextRunes {
			return "", nil, nil, infraerrors.BadRequest("CONTENT_MODERATION_RULE_TOO_LONG", fmt.Sprintf("风控规则类别 %s 长度不能超过 %d 字符", cat, maxContentModerationRuleTextRunes))
		}
		if _, isEnabled := enabledSet[cat]; isEnabled {
			if !ok {
				return "", nil, nil, infraerrors.BadRequest("MISSING_CONTENT_MODERATION_RULE_CATEGORY", fmt.Sprintf("缺少风控规则类别: %s", cat))
			}
			if trimmed == "" {
				return "", nil, nil, infraerrors.BadRequest("EMPTY_CONTENT_MODERATION_RULE", fmt.Sprintf("风控规则类别 %s 不能为空", cat))
			}
		}
		normalized[cat] = trimmed
	}
	return prefix, normalized, enabled, nil
}

func validateRuleVersionNote(note string) (string, error) {
	trimmed := strings.TrimSpace(note)
	if utf8.RuneCountInString(trimmed) > maxContentModerationRuleNoteRunes {
		return "", infraerrors.BadRequest("INVALID_CONTENT_MODERATION_RULE_NOTE", fmt.Sprintf("版本备注长度不能超过 %d 字符", maxContentModerationRuleNoteRunes))
	}
	return trimmed, nil
}

func validateCustomRuleVersionCode(code string) (string, error) {
	trimmed := strings.TrimSpace(code)
	if !contentModerationRuleVersionCodePattern.MatchString(trimmed) {
		return "", infraerrors.BadRequest("INVALID_CONTENT_MODERATION_RULE_VERSION_CODE", "版本号须以字母或数字开头，仅允许字母、数字、点、下划线和连字符，最长 64 位")
	}
	if trimmed == TypeSafeModerationRulesVersion || trimmed == TypeSafeModerationDraftRulesVersion {
		return "", infraerrors.Conflict("CONTENT_MODERATION_RULE_VERSION_CONFLICT", "版本号不能与内置基线或保留版本号重名")
	}
	return trimmed, nil
}

func nextAutoRuleVersionCode(existing []ContentModerationRuleVersion) string {
	used := make(map[string]struct{}, len(existing)+1)
	used[TypeSafeModerationRulesVersion] = struct{}{}
	maxNum := 1
	for _, item := range existing {
		code := strings.TrimSpace(item.VersionCode)
		if code == "" {
			continue
		}
		used[code] = struct{}{}
		matches := contentModerationAutoRuleVersionPattern.FindStringSubmatch(code)
		if len(matches) == 2 {
			if n, err := strconv.Atoi(matches[1]); err == nil && n > maxNum {
				maxNum = n
			}
		}
	}
	next := maxNum + 1
	for {
		candidate := fmt.Sprintf("v%d", next)
		if _, exists := used[candidate]; !exists {
			return candidate
		}
		next++
	}
}

func builtinTypeSafeRuleVersion(active bool) ContentModerationRuleVersion {
	return ContentModerationRuleVersion{
		ID:                0,
		Engine:            ContentModerationEngineTypeSafe,
		VersionCode:       TypeSafeModerationRulesVersion,
		CommonPrefix:      TypeSafeModerationCommonPrefix,
		Rules:             cloneModerationRuleMap(typeSafeModerationRules),
		EnabledCategories: ContentModerationCategories(),
		Note:              "",
		CreatedBy:         "",
		IsActive:          active,
		IsBuiltin:         true,
		CreatedAt:         nil,
	}
}

func cloneModerationRuleMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (s *ContentModerationService) ListRuleVersions(ctx context.Context, engine string) (*ContentModerationRuleVersionsResult, error) {
	normalizedEngine, err := normalizeRuleVersionEngine(engine)
	if err != nil {
		return nil, err
	}
	var dbVersions []ContentModerationRuleVersion
	if repo := s.ruleVersionRepo(); repo != nil {
		dbVersions, err = repo.ListRuleVersions(ctx, normalizedEngine)
		if err != nil {
			return nil, fmt.Errorf("list content moderation rule versions: %w", err)
		}
	}
	activeVersion := TypeSafeModerationRulesVersion
	hasActiveDB := false
	versions := make([]ContentModerationRuleVersion, 0, len(dbVersions)+1)
	for _, item := range dbVersions {
		item.Engine = normalizedEngine
		item.IsBuiltin = false
		item.Rules = completeModerationRuleMap(item.Rules)
		item.EnabledCategories = effectiveEnabledModerationCategories(item.EnabledCategories)
		if item.IsActive {
			activeVersion = item.VersionCode
			hasActiveDB = true
		}
		versions = append(versions, item)
	}
	versions = append(versions, builtinTypeSafeRuleVersion(!hasActiveDB))
	return &ContentModerationRuleVersionsResult{
		Engine:         normalizedEngine,
		ActiveVersion:  activeVersion,
		BuiltinVersion: TypeSafeModerationRulesVersion,
		Versions:       versions,
	}, nil
}

func (s *ContentModerationService) CreateRuleVersion(ctx context.Context, input CreateContentModerationRuleVersionInput) (*ContentModerationRuleVersionMutationResult, error) {
	engine, err := normalizeRuleVersionEngine(input.Engine)
	if err != nil {
		return nil, err
	}
	prefix, rules, enabledCategories, err := validateAndNormalizeTypeSafeRuleContent(input.CommonPrefix, input.Rules, input.EnabledCategories)
	if err != nil {
		return nil, err
	}
	note, err := validateRuleVersionNote(input.Note)
	if err != nil {
		return nil, err
	}
	repo := s.ruleVersionRepo()
	if repo == nil {
		return nil, infraerrors.InternalServer("CONTENT_MODERATION_RULE_VERSION_REPO_UNAVAILABLE", "风控规则版本仓储不可用")
	}

	activate := true
	if input.Activate != nil {
		activate = *input.Activate
	}
	createdBy := trimRunes(strings.TrimSpace(input.CreatedBy), maxContentModerationRuleCreatedByRunes)
	customCode := strings.TrimSpace(input.VersionCode)

	var created *ContentModerationRuleVersion
	if customCode != "" {
		validCode, codeErr := validateCustomRuleVersionCode(customCode)
		if codeErr != nil {
			return nil, codeErr
		}
		created, err = repo.CreateRuleVersion(ctx, &ContentModerationRuleVersion{
			Engine:            engine,
			VersionCode:       validCode,
			CommonPrefix:      prefix,
			Rules:             rules,
			EnabledCategories: enabledCategories,
			Note:              note,
			CreatedBy:         createdBy,
			IsActive:          activate,
		})
		if err != nil {
			return nil, err
		}
	} else {
		for attempt := 0; attempt < maxAutoRuleVersionRetries; attempt++ {
			existing, listErr := repo.ListRuleVersions(ctx, engine)
			if listErr != nil {
				return nil, fmt.Errorf("list existing rule versions: %w", listErr)
			}
			candidate := nextAutoRuleVersionCode(existing)
			created, err = repo.CreateRuleVersion(ctx, &ContentModerationRuleVersion{
				Engine:            engine,
				VersionCode:       candidate,
				CommonPrefix:      prefix,
				Rules:             rules,
				EnabledCategories: enabledCategories,
				Note:              note,
				CreatedBy:         createdBy,
				IsActive:          activate,
			})
			if err == nil {
				break
			}
			if !errors.Is(err, ErrContentModerationRuleVersionConflict) {
				return nil, err
			}
		}
		if err != nil {
			return nil, err
		}
	}

	created.IsBuiltin = false
	created.Rules = completeModerationRuleMap(created.Rules)
	created.EnabledCategories = effectiveEnabledModerationCategories(created.EnabledCategories)
	activeVersion := created.VersionCode
	var cleared int64
	if activate {
		compiled, compileErr := compileTypeSafeRules(created.VersionCode, created.CommonPrefix, created.Rules, created.EnabledCategories)
		if compileErr != nil {
			return nil, fmt.Errorf("compile created rule version: %w", compileErr)
		}
		s.syncRuntimeTypeSafeRules(ctx, compiled)
		if input.ClearFlaggedHashes && s.hashCache != nil {
			cleared, err = s.hashCache.ClearFlaggedInputHashes(ctx)
			if err != nil {
				return nil, fmt.Errorf("clear flagged input hashes after rule publish: %w", err)
			}
		}
	} else {
		active, activeErr := repo.GetActiveRuleVersion(ctx, engine)
		if activeErr != nil {
			return nil, fmt.Errorf("get active rule version after draft creation: %w", activeErr)
		}
		if active != nil {
			activeVersion = active.VersionCode
		} else {
			activeVersion = TypeSafeModerationRulesVersion
		}
	}

	return &ContentModerationRuleVersionMutationResult{
		Version:              *created,
		ActiveVersion:        activeVersion,
		ClearedFlaggedHashes: cleared,
	}, nil
}

func (s *ContentModerationService) ActivateRuleVersion(ctx context.Context, input ActivateContentModerationRuleVersionInput) (*ContentModerationRuleVersionMutationResult, error) {
	engine, err := normalizeRuleVersionEngine(input.Engine)
	if err != nil {
		return nil, err
	}
	versionCode := strings.TrimSpace(input.VersionCode)
	if versionCode == "" {
		return nil, infraerrors.BadRequest("INVALID_CONTENT_MODERATION_RULE_VERSION_CODE", "版本号不能为空")
	}
	repo := s.ruleVersionRepo()
	if repo == nil {
		return nil, infraerrors.InternalServer("CONTENT_MODERATION_RULE_VERSION_REPO_UNAVAILABLE", "风控规则版本仓储不可用")
	}

	var (
		version  ContentModerationRuleVersion
		compiled *compiledTypeSafeRules
	)
	if versionCode == TypeSafeModerationRulesVersion {
		if err := repo.DeactivateRuleVersions(ctx, engine); err != nil {
			return nil, fmt.Errorf("rollback content moderation rule version to builtin: %w", err)
		}
		version = builtinTypeSafeRuleVersion(true)
		compiled = builtinCompiledTypeSafeRules
	} else {
		activated, activateErr := repo.ActivateRuleVersion(ctx, engine, versionCode)
		if activateErr != nil {
			return nil, activateErr
		}
		activated.IsBuiltin = false
		activated.Rules = completeModerationRuleMap(activated.Rules)
		activated.EnabledCategories = effectiveEnabledModerationCategories(activated.EnabledCategories)
		version = *activated
		compiled, err = compileTypeSafeRules(activated.VersionCode, activated.CommonPrefix, activated.Rules, activated.EnabledCategories)
		if err != nil {
			return nil, fmt.Errorf("compile activated rule version: %w", err)
		}
	}

	s.syncRuntimeTypeSafeRules(ctx, compiled)
	var cleared int64
	if input.ClearFlaggedHashes && s.hashCache != nil {
		cleared, err = s.hashCache.ClearFlaggedInputHashes(ctx)
		if err != nil {
			return nil, fmt.Errorf("clear flagged input hashes after rule activation: %w", err)
		}
	}

	return &ContentModerationRuleVersionMutationResult{
		Version:              version,
		ActiveVersion:        version.VersionCode,
		ClearedFlaggedHashes: cleared,
	}, nil
}

func (s *ContentModerationService) loadActiveTypeSafeRules(ctx context.Context) (*compiledTypeSafeRules, error) {
	repo := s.ruleVersionRepo()
	if repo == nil {
		return builtinCompiledTypeSafeRules, nil
	}
	active, err := repo.GetActiveRuleVersion(ctx, ContentModerationEngineTypeSafe)
	if err != nil {
		return nil, fmt.Errorf("get active content moderation rule version: %w", err)
	}
	if active == nil {
		return builtinCompiledTypeSafeRules, nil
	}
	compiled, err := compileTypeSafeRules(active.VersionCode, active.CommonPrefix, active.Rules, active.EnabledCategories)
	if err != nil {
		return nil, fmt.Errorf("compile active content moderation rule version %s: %w", active.VersionCode, err)
	}
	return compiled, nil
}

func (s *ContentModerationService) currentTypeSafeRules() *compiledTypeSafeRules {
	if s != nil {
		if snap := s.runtimeSnapshot.Load(); snap != nil {
			return snap.effectiveTypeSafeRules()
		}
	}
	return builtinCompiledTypeSafeRules
}

func (s *contentModerationRuntimeSnapshot) effectiveTypeSafeRules() *compiledTypeSafeRules {
	if s != nil && s.typeSafeRules != nil {
		return s.typeSafeRules
	}
	return builtinCompiledTypeSafeRules
}

func (s *ContentModerationService) syncRuntimeTypeSafeRules(ctx context.Context, rules *compiledTypeSafeRules) {
	if s == nil {
		return
	}
	if rules == nil {
		rules = builtinCompiledTypeSafeRules
	}
	s.runtimeRefreshMu.Lock()
	defer s.runtimeRefreshMu.Unlock()
	if s.settingRepo != nil {
		if _, err := s.refreshRuntimeSnapshot(ctx); err == nil {
			return
		}
	}
	current := s.runtimeSnapshot.Load()
	if current == nil {
		return
	}
	s.runtimeSnapshot.Store(&contentModerationRuntimeSnapshot{
		allowlistedUsers:   current.allowlistedUsers,
		riskControlEnabled: current.riskControlEnabled,
		config:             current.config,
		keywordMatcher:     current.keywordMatcher,
		compiled:           current.compiled,
		typeSafeRules:      rules,
		evalDigest:         computeModerationEvalDigest(current.config, rules),
		configDigest:       current.configDigest,
		rulesDigest:        rules.digest,
		loadedAt:           time.Now(),
	})
}
