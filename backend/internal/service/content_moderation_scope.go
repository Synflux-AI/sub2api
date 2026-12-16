package service

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

type ContentModerationScopeRule struct {
	Name        string                       `json:"name,omitempty"`
	AllGroups   bool                         `json:"all_groups"`
	GroupIDs    []int64                      `json:"group_ids"`
	ModelFilter ContentModerationModelFilter `json:"model_filter"`
	UserFilter  ContentModerationUserFilter  `json:"user_filter"`
}

func (r *ContentModerationScopeRule) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return infraerrors.BadRequest("INVALID_CONTENT_MODERATION_SCOPE", "审计范围规则不能为 null")
	}
	type rule ContentModerationScopeRule
	value := rule{AllGroups: true}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*r = ContentModerationScopeRule(value)
	return nil
}

func cloneScopeRules(rules []ContentModerationScopeRule) []ContentModerationScopeRule {
	out := make([]ContentModerationScopeRule, len(rules))
	for i, r := range rules {
		r.GroupIDs = append([]int64{}, r.GroupIDs...)
		r.UserFilter.UserIDs = append([]int64{}, r.UserFilter.UserIDs...)
		r.ModelFilter.Models = append([]string{}, r.ModelFilter.Models...)
		out[i] = r
	}
	return out
}

func (cfg *ContentModerationConfig) normalizeScopeRules() {
	cfg.ExcludedUserIDs = normalizeInt64IDs(cfg.ExcludedUserIDs)
	for i := range cfg.ScopeRules {
		r := &cfg.ScopeRules[i]
		r.Name = strings.TrimSpace(r.Name)
		r.GroupIDs = normalizeInt64IDs(r.GroupIDs)
		r.UserFilter = r.UserFilter.normalized()
		kind := strings.ToLower(strings.TrimSpace(r.ModelFilter.Type))
		r.ModelFilter = normalizeContentModerationModelFilter(r.ModelFilter)
		// 保留未知模式供校验，避免误扩为全部模型。
		if kind != "" && kind != r.ModelFilter.Type {
			r.ModelFilter.Type = kind
		}
	}
}

func (cfg *ContentModerationConfig) legacyScope() ContentModerationScopeRule {
	return ContentModerationScopeRule{AllGroups: cfg.AllGroups, GroupIDs: cfg.GroupIDs, ModelFilter: cfg.ModelFilter, UserFilter: cfg.UserFilter}
}

func (s *ContentModerationService) validateScopes(ctx context.Context, cfg *ContentModerationConfig) error {
	if len(cfg.ScopeRules) == 0 {
		return s.validateScope(ctx, cfg.legacyScope())
	}
	if len(cfg.ScopeRules) > 50 {
		return infraerrors.BadRequest("INVALID_CONTENT_MODERATION_SCOPE", "审计范围规则最多 50 条")
	}
	for _, r := range cfg.ScopeRules {
		if utf8.RuneCountInString(r.Name) > 80 || (!r.AllGroups && len(r.GroupIDs) == 0) {
			return infraerrors.BadRequest("INVALID_CONTENT_MODERATION_SCOPE", "规则名称最多 80 字，限定分组时至少选择一个分组")
		}
		if err := s.validateScope(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

type compiledScopeRule struct {
	allGroups           bool
	groups, users       map[int64]struct{}
	models              map[string]struct{}
	modelType, userMode string
}

func moderationIDSet(ids []int64) map[int64]struct{} {
	set := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		if id > 0 {
			set[id] = struct{}{}
		}
	}
	return set
}

func compileScopeRule(r ContentModerationScopeRule) compiledScopeRule {
	models := make(map[string]struct{}, len(r.ModelFilter.Models))
	for _, model := range r.ModelFilter.Models {
		if key := strings.ToLower(strings.TrimSpace(model)); key != "" {
			models[key] = struct{}{}
		}
	}
	return compiledScopeRule{allGroups: r.AllGroups, groups: moderationIDSet(r.GroupIDs), users: moderationIDSet(r.UserFilter.UserIDs), models: models, modelType: r.ModelFilter.Type, userMode: r.UserFilter.Mode}
}

func matchesModerationFilter(mode string, selected bool) bool {
	return mode == "" || mode == "all" || (mode == "include" && selected) || (mode == "exclude" && !selected)
}

func (r compiledScopeRule) matchesTarget(groupID *int64, model string) bool {
	if !r.allGroups {
		if _, ok := r.groups[contentModerationLogGroupID(groupID)]; !ok {
			return false
		}
	}
	_, ok := r.models[model]
	return matchesModerationFilter(r.modelType, ok)
}

func (s *contentModerationRuntimeSnapshot) matchesScope(userID int64, groupID *int64, model string) bool {
	scope := s.compiled
	if scope == nil {
		scope = buildModerationCompiledScope(s.config)
	}
	if _, excluded := scope.excludedUsers[userID]; excluded {
		return false
	}
	model = strings.ToLower(strings.TrimSpace(model))
	for _, rule := range scope.compiledScopeRules {
		_, selected := rule.users[userID]
		if matchesModerationFilter(rule.userMode, selected) && rule.matchesTarget(groupID, model) {
			return true
		}
	}
	return false
}

// 旧配置只为指定分组和模型留证。新规则范围外的拒绝也留证，处罚另按完整规则判断。
func (s *contentModerationRuntimeSnapshot) recordsUpstream(groupID *int64, model string) bool {
	if len(s.config.ScopeRules) > 0 {
		return true
	}
	if s.compiled == nil {
		return s.config.includesGroup(groupID) && s.config.includesModel(model)
	}
	return s.compiled.compiledScopeRules[0].matchesTarget(groupID, strings.ToLower(strings.TrimSpace(model)))
}
