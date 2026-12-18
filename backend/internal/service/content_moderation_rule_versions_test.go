package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/stretchr/testify/require"
)

type memoryRuleVersionRepo struct {
	contentModerationTestRepo
	rmu      sync.Mutex
	nextID   int64
	versions []ContentModerationRuleVersion
}

func (r *memoryRuleVersionRepo) ListRuleVersions(_ context.Context, engine string) ([]ContentModerationRuleVersion, error) {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	out := make([]ContentModerationRuleVersion, 0, len(r.versions))
	for i := len(r.versions) - 1; i >= 0; i-- {
		v := r.versions[i]
		if v.Engine != engine {
			continue
		}
		v.Rules = cloneModerationRuleMap(v.Rules)
		v.EnabledCategories = cloneStringSlice(v.EnabledCategories)
		out = append(out, v)
	}
	return out, nil
}

func (r *memoryRuleVersionRepo) GetActiveRuleVersion(_ context.Context, engine string) (*ContentModerationRuleVersion, error) {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	for i := range r.versions {
		if r.versions[i].Engine == engine && r.versions[i].IsActive {
			v := r.versions[i]
			v.Rules = cloneModerationRuleMap(v.Rules)
			v.EnabledCategories = cloneStringSlice(v.EnabledCategories)
			return &v, nil
		}
	}
	return nil, nil
}

func (r *memoryRuleVersionRepo) CreateRuleVersion(_ context.Context, version *ContentModerationRuleVersion) (*ContentModerationRuleVersion, error) {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	for _, existing := range r.versions {
		if existing.Engine == version.Engine && existing.VersionCode == version.VersionCode {
			return nil, ErrContentModerationRuleVersionConflict
		}
	}
	if version.IsActive {
		for i := range r.versions {
			if r.versions[i].Engine == version.Engine {
				r.versions[i].IsActive = false
			}
		}
	}
	r.nextID++
	now := time.Now().UTC().Add(time.Duration(r.nextID) * time.Second)
	saved := *version
	saved.ID = r.nextID
	saved.Rules = cloneModerationRuleMap(version.Rules)
	saved.EnabledCategories = cloneStringSlice(version.EnabledCategories)
	saved.IsBuiltin = false
	saved.CreatedAt = &now
	r.versions = append(r.versions, saved)
	ret := saved
	ret.Rules = cloneModerationRuleMap(saved.Rules)
	ret.EnabledCategories = cloneStringSlice(saved.EnabledCategories)
	return &ret, nil
}

func (r *memoryRuleVersionRepo) ActivateRuleVersion(_ context.Context, engine string, versionCode string) (*ContentModerationRuleVersion, error) {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	targetIdx := -1
	for i := range r.versions {
		if r.versions[i].Engine == engine && r.versions[i].VersionCode == versionCode {
			targetIdx = i
			break
		}
	}
	if targetIdx == -1 {
		return nil, ErrContentModerationRuleVersionNotFound
	}
	for i := range r.versions {
		if r.versions[i].Engine == engine {
			r.versions[i].IsActive = i == targetIdx
		}
	}
	ret := r.versions[targetIdx]
	ret.Rules = cloneModerationRuleMap(ret.Rules)
	ret.EnabledCategories = cloneStringSlice(ret.EnabledCategories)
	return &ret, nil
}

func (r *memoryRuleVersionRepo) DeactivateRuleVersions(_ context.Context, engine string) error {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	for i := range r.versions {
		if r.versions[i].Engine == engine {
			r.versions[i].IsActive = false
		}
	}
	return nil
}

func sampleValidTypeSafeRules(suffix string) map[string]string {
	rules := make(map[string]string, len(typeSafeModerationRules))
	for k, v := range typeSafeModerationRules {
		rules[k] = v + suffix
	}
	return rules
}

func TestContentModerationRuleVersionValidation(t *testing.T) {
	repo := &memoryRuleVersionRepo{}
	svc := &ContentModerationService{repo: repo}
	ctx := context.Background()

	// Invalid engine
	_, err := svc.ListRuleVersions(ctx, "openai")
	require.Error(t, err)
	require.Contains(t, err.Error(), "typesafe")

	// Empty common_prefix is allowed (optional to save tokens)
	createdNoPrefix, err := svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		VersionCode:  "v-empty-prefix",
		CommonPrefix: "   ",
		Rules:        sampleValidTypeSafeRules(""),
	})
	require.NoError(t, err)
	require.Equal(t, "", createdNoPrefix.Version.CommonPrefix)
	require.Equal(t, ContentModerationCategories(), createdNoPrefix.Version.EnabledCategories)

	// Too long common_prefix (>1000 runes)
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix: strings.Repeat("测", 1001),
		Rules:        sampleValidTypeSafeRules(""),
	})
	require.Error(t, err)

	// Empty enabled_categories slice is rejected
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix:      TypeSafeModerationCommonPrefix,
		Rules:             sampleValidTypeSafeRules(""),
		EnabledCategories: []string{},
	})
	require.Error(t, err)

	// Unknown enabled_categories entry is rejected
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix:      TypeSafeModerationCommonPrefix,
		Rules:             sampleValidTypeSafeRules(""),
		EnabledCategories: []string{"sexual", "nonexistent"},
	})
	require.Error(t, err)

	// Enabled subset: deduplicated & canonically ordered; disabled categories may be omitted or empty; response includes all 13 keys
	subsetRes, err := svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		VersionCode:       "v-subset",
		CommonPrefix:      "",
		EnabledCategories: []string{"sexual/minors", "illicit", "sexual/minors"},
		Rules: map[string]string{
			"illicit":       "  违法规则  ",
			"sexual/minors": "未成年规则",
			"harassment":    "保留但停用的规则",
			"hate":          "   ",
		},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"illicit", "sexual/minors"}, subsetRes.Version.EnabledCategories)
	require.Len(t, subsetRes.Version.Rules, 13)
	require.Equal(t, "违法规则", subsetRes.Version.Rules["illicit"])
	require.Equal(t, "保留但停用的规则", subsetRes.Version.Rules["harassment"])
	require.Equal(t, "", subsetRes.Version.Rules["hate"])
	require.Equal(t, "", subsetRes.Version.Rules["violence"])

	// Missing enabled category rule fails
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix:      "",
		EnabledCategories: []string{"illicit", "sexual/minors"},
		Rules: map[string]string{
			"illicit": "违法规则",
		},
	})
	require.Error(t, err)

	// Missing category when enabled_categories is nil (defaults to all 13)
	missing := sampleValidTypeSafeRules("")
	delete(missing, "sexual")
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix: TypeSafeModerationCommonPrefix,
		Rules:        missing,
	})
	require.Error(t, err)

	// Extra unknown category
	extra := sampleValidTypeSafeRules("")
	extra["unknown_cat"] = "规则"
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix: TypeSafeModerationCommonPrefix,
		Rules:        extra,
	})
	require.Error(t, err)

	// Empty rule text
	emptyRule := sampleValidTypeSafeRules("")
	emptyRule["hate"] = "   "
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix: TypeSafeModerationCommonPrefix,
		Rules:        emptyRule,
	})
	require.Error(t, err)

	// Rule text >1000 runes
	longRule := sampleValidTypeSafeRules("")
	longRule["hate"] = strings.Repeat("规", 1001)
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix: TypeSafeModerationCommonPrefix,
		Rules:        longRule,
	})
	require.Error(t, err)

	// Note >500 runes
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix: TypeSafeModerationCommonPrefix,
		Rules:        sampleValidTypeSafeRules(""),
		Note:         strings.Repeat("注", 501),
	})
	require.Error(t, err)

	// Invalid version_code format
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		VersionCode:  "-bad code!",
		CommonPrefix: TypeSafeModerationCommonPrefix,
		Rules:        sampleValidTypeSafeRules(""),
	})
	require.Error(t, err)

	// Reserved builtin and draft version_codes rejected
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		VersionCode:  TypeSafeModerationRulesVersion,
		CommonPrefix: TypeSafeModerationCommonPrefix,
		Rules:        sampleValidTypeSafeRules(""),
	})
	require.ErrorIs(t, err, ErrContentModerationRuleVersionConflict)

	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		VersionCode:  TypeSafeModerationDraftRulesVersion,
		CommonPrefix: TypeSafeModerationCommonPrefix,
		Rules:        sampleValidTypeSafeRules(""),
	})
	require.ErrorIs(t, err, ErrContentModerationRuleVersionConflict)
}

func TestContentModerationRuleVersionLifecycleAndAutoIncrement(t *testing.T) {
	repo := &memoryRuleVersionRepo{}
	hashCache := &contentModerationTestHashCache{hashes: map[string]struct{}{"h1": {}, "h2": {}}}
	svc := &ContentModerationService{repo: repo, hashCache: hashCache}
	ctx := context.Background()

	// Empty DB -> builtin is active
	list, err := svc.ListRuleVersions(ctx, "")
	require.NoError(t, err)
	require.Equal(t, ContentModerationEngineTypeSafe, list.Engine)
	require.Equal(t, TypeSafeModerationRulesVersion, list.ActiveVersion)
	require.Equal(t, TypeSafeModerationRulesVersion, list.BuiltinVersion)
	require.Len(t, list.Versions, 1)
	require.True(t, list.Versions[0].IsBuiltin)
	require.True(t, list.Versions[0].IsActive)

	// Auto-generate v2 and activate by default, clearing flagged hashes
	createdV2, err := svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix:       TypeSafeModerationCommonPrefix,
		Rules:              sampleValidTypeSafeRules(" [v2]"),
		Note:               "first custom",
		CreatedBy:          "admin@example.com",
		ClearFlaggedHashes: true,
	})
	require.NoError(t, err)
	require.Equal(t, "v2", createdV2.Version.VersionCode)
	require.True(t, createdV2.Version.IsActive)
	require.Equal(t, "v2", createdV2.ActiveVersion)
	require.Equal(t, int64(2), createdV2.ClearedFlaggedHashes)
	require.Empty(t, hashCache.hashes)

	// Duplicate manual version returns conflict
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		VersionCode:  "v2",
		CommonPrefix: TypeSafeModerationCommonPrefix,
		Rules:        sampleValidTypeSafeRules(" [dup]"),
	})
	require.ErrorIs(t, err, ErrContentModerationRuleVersionConflict)

	// Manual v5 inactive draft does not switch active version and does not clear hashes
	hashCache.hashes["h3"] = struct{}{}
	activateFalse := false
	createdV5, err := svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		VersionCode:        "v5",
		CommonPrefix:       TypeSafeModerationCommonPrefix,
		Rules:              sampleValidTypeSafeRules(" [v5]"),
		Activate:           &activateFalse,
		ClearFlaggedHashes: true,
	})
	require.NoError(t, err)
	require.Equal(t, "v5", createdV5.Version.VersionCode)
	require.False(t, createdV5.Version.IsActive)
	require.Equal(t, "v2", createdV5.ActiveVersion)
	require.Zero(t, createdV5.ClearedFlaggedHashes)
	require.Len(t, hashCache.hashes, 1)

	// Next auto-generated version jumps to v6
	createdV6, err := svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix: TypeSafeModerationCommonPrefix,
		Rules:        sampleValidTypeSafeRules(" [v6]"),
	})
	require.NoError(t, err)
	require.Equal(t, "v6", createdV6.Version.VersionCode)
	require.Equal(t, "v6", createdV6.ActiveVersion)

	// Activate v5 and clear hashes
	activatedV5, err := svc.ActivateRuleVersion(ctx, ActivateContentModerationRuleVersionInput{
		VersionCode:        "v5",
		ClearFlaggedHashes: true,
	})
	require.NoError(t, err)
	require.Equal(t, "v5", activatedV5.ActiveVersion)
	require.True(t, activatedV5.Version.IsActive)
	require.Equal(t, int64(1), activatedV5.ClearedFlaggedHashes)

	// Activating missing version returns NotFound
	_, err = svc.ActivateRuleVersion(ctx, ActivateContentModerationRuleVersionInput{
		VersionCode: "v999",
	})
	require.ErrorIs(t, err, ErrContentModerationRuleVersionNotFound)

	// Rollback to builtin baseline
	rolledBack, err := svc.ActivateRuleVersion(ctx, ActivateContentModerationRuleVersionInput{
		VersionCode: TypeSafeModerationRulesVersion,
	})
	require.NoError(t, err)
	require.Equal(t, TypeSafeModerationRulesVersion, rolledBack.ActiveVersion)
	require.True(t, rolledBack.Version.IsBuiltin)
	require.True(t, rolledBack.Version.IsActive)

	// List order: DB newest first (v6, v5, v2) then builtin
	list, err = svc.ListRuleVersions(ctx, ContentModerationEngineTypeSafe)
	require.NoError(t, err)
	require.Equal(t, TypeSafeModerationRulesVersion, list.ActiveVersion)
	require.Len(t, list.Versions, 4)
	require.Equal(t, "v6", list.Versions[0].VersionCode)
	require.Equal(t, "v5", list.Versions[1].VersionCode)
	require.Equal(t, "v2", list.Versions[2].VersionCode)
	require.Equal(t, TypeSafeModerationRulesVersion, list.Versions[3].VersionCode)
	require.True(t, list.Versions[3].IsActive)
}

func TestContentModerationRuleVersionHotReloadAndCleanCacheInvalidation(t *testing.T) {
	var upstreamCalls atomic.Int32
	var seenInstructions []string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		var req typesafe.Request
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		mu.Lock()
		seenInstructions = append(seenInstructions, req.Questions["sexual"].Instructions)
		mu.Unlock()
		answers := map[string]any{}
		for _, k := range ContentModerationCategories() {
			answers[k] = map[string]any{"type": "noul", "noul": 0.1}
		}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"model": "jev-hot", "answers": answers}))
	}))
	defer server.Close()

	cfg := defaultContentModerationConfig()
	cfg.Enabled = true
	cfg.Mode = ContentModerationModePreBlock
	cfg.Engine = ContentModerationEngineTypeSafe
	cfg.TypeSafe = moderationEngineDefaults(ContentModerationEngineTypeSafe)
	cfg.TypeSafe.BaseURL = server.URL
	cfg.TypeSafe.APIKeys = []string{"ts-key"}
	rawCfg, err := json.Marshal(cfg)
	require.NoError(t, err)

	settingRepo := &contentModerationRuntimeSettingRepo{values: map[string]string{
		SettingKeyRiskControlEnabled:      "true",
		SettingKeyContentModerationConfig: string(rawCfg),
	}}
	ruleRepo := &memoryRuleVersionRepo{}
	svc := &ContentModerationService{
		settingRepo:     settingRepo,
		repo:            ruleRepo,
		httpClient:      server.Client(),
		runtimeCacheTTL: time.Hour,
		keyHealth:       map[string]*contentModerationKeyHealth{},
	}
	ctx := context.Background()

	// Initial snapshot uses builtin baseline
	snap1, err := svc.loadRuntimeSnapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, TypeSafeModerationRulesVersion, snap1.effectiveTypeSafeRules().versionCode)

	// First check populates 5-min clean cache; second check hits cache (no second upstream call)
	content := ContentModerationInput{Text: "hello world"}
	hash := content.Hash()
	decision := svc.checkSync(ctx, ContentModerationCheckInput{UserID: 1}, snap1.config, content, hash, nil, true)
	require.True(t, decision.Allowed)
	require.Equal(t, int32(1), upstreamCalls.Load())
	decision = svc.checkSync(ctx, ContentModerationCheckInput{UserID: 1}, snap1.config, content, hash, nil, true)
	require.True(t, decision.Allowed)
	require.Equal(t, int32(1), upstreamCalls.Load())

	// Publishing v2 immediately refreshes runtimeSnapshot AND changes evalDigest/rulesDigest
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix: "新前缀：",
		Rules:        sampleValidTypeSafeRules(" [v2]"),
	})
	require.NoError(t, err)

	snap2, err := svc.loadRuntimeSnapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, "v2", snap2.effectiveTypeSafeRules().versionCode)
	require.Equal(t, snap1.configDigest, snap2.configDigest)
	require.NotEqual(t, snap1.rulesDigest, snap2.rulesDigest)
	require.NotEqual(t, snap1.evalDigest, snap2.evalDigest)

	// Clean cache must miss because evalDigest changed -> upstream called with v2 instructions!
	decision = svc.checkSync(ctx, ContentModerationCheckInput{UserID: 1}, snap2.config, content, hash, nil, true)
	require.True(t, decision.Allowed)
	require.Equal(t, int32(2), upstreamCalls.Load())
	mu.Lock()
	require.Contains(t, seenInstructions[0], TypeSafeModerationCommonPrefix)
	require.Contains(t, seenInstructions[1], "新前缀：")
	require.Contains(t, seenInstructions[1], "[v2]")
	mu.Unlock()

	// Simulate another node: DB changes active rule without changing config JSON -> refreshRuntimeSnapshot MUST rebuild snapshot
	_, err = ruleRepo.CreateRuleVersion(ctx, &ContentModerationRuleVersion{
		Engine:       ContentModerationEngineTypeSafe,
		VersionCode:  "v3",
		CommonPrefix: "远端节点前缀：",
		Rules:        sampleValidTypeSafeRules(" [v3]"),
		IsActive:     true,
	})
	require.NoError(t, err)

	snap3, err := svc.refreshRuntimeSnapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, "v3", snap3.effectiveTypeSafeRules().versionCode)
	require.Equal(t, snap2.configDigest, snap3.configDigest)
	require.NotEqual(t, snap2.rulesDigest, snap3.rulesDigest)
	require.NotEqual(t, snap2.evalDigest, snap3.evalDigest)

	// Verify audit logs record active custom version on both success and failure
	cfgRecord := cloneContentModerationConfig(snap3.config)
	cfgRecord.Mode = ContentModerationModeObserve
	cfgRecord.RecordNonHits = true
	_ = svc.checkSync(ctx, ContentModerationCheckInput{UserID: 2}, cfgRecord, ContentModerationInput{Text: "audit-v3"}, "h-v3", nil, false)
	logs := ruleRepo.snapshotLogs()
	require.Len(t, logs, 1)
	require.NotNil(t, logs[0].EngineMeta)
	require.Equal(t, "v3", logs[0].EngineMeta.RulesVersion)

	// Error log also records active custom version via moderationAttemptMeta
	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failServer.Close()
	cfgFail := cloneContentModerationConfig(cfgRecord)
	cfgFail.BaseURL = failServer.URL
	cfgFail.RetryCount = 0
	cfgFail.APIKeys = []string{"fail-key"}
	_ = svc.checkSync(ctx, ContentModerationCheckInput{UserID: 2}, cfgFail, ContentModerationInput{Text: "audit-v3-err"}, "h-v3-err", nil, false)
	logs = ruleRepo.snapshotLogs()
	require.Len(t, logs, 2)
	require.Equal(t, ContentModerationActionError, logs[1].Action)
	require.NotNil(t, logs[1].EngineMeta)
	require.Equal(t, "v3", logs[1].EngineMeta.RulesVersion)
}

func TestContentModerationTestAPIKeysRuleOverrideAndCompareWithActive(t *testing.T) {
	var seenPrefixes []string
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req typesafe.Request
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		instr := req.Questions["sexual"].Instructions
		seenPrefixes = append(seenPrefixes, instr)
		score := 0.2
		if strings.HasPrefix(instr, "草稿前缀：") {
			score = 0.88
		}
		answers := map[string]any{}
		for _, k := range ContentModerationCategories() {
			answers[k] = map[string]any{"type": "noul", "noul": 0.1}
		}
		answers["sexual"] = map[string]any{"type": "noul", "noul": score}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"model": "jev-dryrun", "answers": answers}))
	}))
	defer server.Close()

	cfg := defaultContentModerationConfig()
	cfg.Engine = ContentModerationEngineTypeSafe
	cfg.TypeSafe = moderationEngineDefaults(ContentModerationEngineTypeSafe)
	cfg.TypeSafe.BaseURL = server.URL
	cfg.TypeSafe.APIKeys = []string{"ts-key"}
	rawCfg, err := json.Marshal(cfg)
	require.NoError(t, err)

	settingRepo := &contentModerationTestSettingRepo{values: map[string]string{
		SettingKeyContentModerationConfig: string(rawCfg),
	}}
	ruleRepo := &memoryRuleVersionRepo{}
	hashCache := &contentModerationTestHashCache{hashes: map[string]struct{}{}}
	svc := &ContentModerationService{
		settingRepo: settingRepo,
		repo:        ruleRepo,
		hashCache:   hashCache,
		httpClient:  server.Client(),
		keyHealth:   map[string]*contentModerationKeyHealth{},
	}
	ctx := context.Background()

	// Seed active DB version v2
	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix: "线上前缀：",
		Rules:        sampleValidTypeSafeRules(" [active]"),
	})
	require.NoError(t, err)

	// Invalid rule_override fails validation before calling upstream (empty enabled_categories)
	_, err = svc.TestAPIKeys(ctx, TestContentModerationAPIKeysInput{
		Engine: ContentModerationEngineTypeSafe,
		Prompt: "sample text",
		RuleOverride: &ContentModerationRuleOverride{
			CommonPrefix:      "",
			Rules:             sampleValidTypeSafeRules(""),
			EnabledCategories: []string{},
		},
	})
	require.Error(t, err)
	require.Zero(t, calls.Load())

	// rule_override rejected on openai engine
	_, err = svc.TestAPIKeys(ctx, TestContentModerationAPIKeysInput{
		Engine: ContentModerationEngineOpenAI,
		Prompt: "sample text",
		RuleOverride: &ContentModerationRuleOverride{
			CommonPrefix: "草稿前缀：",
			Rules:        sampleValidTypeSafeRules(" [draft]"),
		},
	})
	require.Error(t, err)

	// Dry-run with rule_override + compare_with_active=true
	res, err := svc.TestAPIKeys(ctx, TestContentModerationAPIKeysInput{
		Engine: ContentModerationEngineTypeSafe,
		Prompt: "sample text",
		RuleOverride: &ContentModerationRuleOverride{
			CommonPrefix: "草稿前缀：",
			Rules:        sampleValidTypeSafeRules(" [draft]"),
		},
		CompareWithActive: true,
	})
	require.NoError(t, err)
	require.Equal(t, int32(2), calls.Load())
	require.NotNil(t, res.AuditResult)
	require.NotNil(t, res.ActiveResult)
	require.Equal(t, TypeSafeModerationDraftRulesVersion, res.AuditResult.RulesVersion)
	require.Equal(t, TypeSafeModerationDraftRulesVersion, res.AuditResult.EngineMeta.RulesVersion)
	require.True(t, res.AuditResult.Flagged)
	require.Equal(t, "sexual", res.AuditResult.HighestCategory)
	require.InDelta(t, 0.88, res.AuditResult.HighestScore, 1e-6)

	require.Equal(t, "v2", res.ActiveResult.RulesVersion)
	require.Equal(t, "v2", res.ActiveResult.EngineMeta.RulesVersion)
	require.False(t, res.ActiveResult.Flagged)
	require.InDelta(t, 0.2, res.ActiveResult.HighestScore, 1e-6)

	// Dry-run writes zero moderation logs and zero flagged hashes
	require.Empty(t, ruleRepo.snapshotLogs())
	require.Empty(t, hashCache.hashes)

	// Dry-run with rule_override only (compare_with_active=false) makes 1 call and omits ActiveResult
	resOnly, err := svc.TestAPIKeys(ctx, TestContentModerationAPIKeysInput{
		Engine: ContentModerationEngineTypeSafe,
		Prompt: "sample text",
		RuleOverride: &ContentModerationRuleOverride{
			CommonPrefix: "草稿前缀：",
			Rules:        sampleValidTypeSafeRules(" [draft]"),
		},
		CompareWithActive: false,
	})
	require.NoError(t, err)
	require.Equal(t, int32(3), calls.Load())
	require.NotNil(t, resOnly.AuditResult)
	require.Nil(t, resOnly.ActiveResult)
}

func TestContentModerationEnabledCategoriesCompileSendDigestAndTokens(t *testing.T) {
	highRisk5 := []string{"illicit", "illicit/violent", "self-harm/instructions", "sexual/minors", "violence/graphic"}

	// 1. Compile with empty common_prefix and subset -> only sends enabled questions, no leading space
	compiled5, err := compileTypeSafeRules("v2", "", sampleValidTypeSafeRules(""), highRisk5)
	require.NoError(t, err)
	require.Len(t, compiled5.questions, 5)
	require.Equal(t, highRisk5, compiled5.enabledCategories)
	require.Equal(t, typeSafeModerationRules["illicit"], compiled5.questions["illicit"].Instructions)
	require.NotContains(t, compiled5.questions, "harassment")

	// Changing only enabled_categories changes both rulesDigest and evalDigest
	compiled13, err := compileTypeSafeRules("v2", "", sampleValidTypeSafeRules(""), ContentModerationCategories())
	require.NoError(t, err)
	require.NotEqual(t, compiled5.digest, compiled13.digest)
	cfgDigest := defaultContentModerationConfig()
	cfgDigest.Engine = ContentModerationEngineTypeSafe
	require.NotEqual(t, computeModerationEvalDigest(cfgDigest, compiled5), computeModerationEvalDigest(cfgDigest, compiled13))

	// 2. Upstream verifies only enabled categories are transmitted and returns input_tokens
	var sentQuestionCounts []int
	var seenKeys [][]string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req typesafe.Request
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		keys := make([]string, 0, len(req.Questions))
		answers := make(map[string]any, len(req.Questions))
		for k := range req.Questions {
			keys = append(keys, k)
			score := 0.1
			if k == "illicit" {
				score = 0.25
			}
			answers[k] = map[string]any{"type": "noul", "noul": score}
		}
		mu.Lock()
		sentQuestionCounts = append(sentQuestionCounts, len(req.Questions))
		seenKeys = append(seenKeys, keys)
		mu.Unlock()
		inputTokens := 1380
		if len(req.Questions) == 5 {
			inputTokens = 290
		}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"model":   "jev-subset",
			"usage":   map[string]int{"input_tokens": inputTokens, "output_tokens": 12},
			"answers": answers,
		}))
	}))
	defer server.Close()

	cfg := defaultContentModerationConfig()
	cfg.Enabled = true
	cfg.Mode = ContentModerationModePreBlock
	cfg.Engine = ContentModerationEngineTypeSafe
	cfg.TypeSafe = moderationEngineDefaults(ContentModerationEngineTypeSafe)
	cfg.TypeSafe.BaseURL = server.URL
	cfg.TypeSafe.APIKeys = []string{"ts-key"}
	rawCfg, err := json.Marshal(cfg)
	require.NoError(t, err)

	settingRepo := &contentModerationRuntimeSettingRepo{values: map[string]string{
		SettingKeyRiskControlEnabled:      "true",
		SettingKeyContentModerationConfig: string(rawCfg),
	}}
	ruleRepo := &memoryRuleVersionRepo{}
	svc := &ContentModerationService{
		settingRepo:     settingRepo,
		repo:            ruleRepo,
		httpClient:      server.Client(),
		runtimeCacheTTL: time.Hour,
		keyHealth:       map[string]*contentModerationKeyHealth{},
	}
	ctx := context.Background()

	// Dry-run compare: draft (5 dims, empty prefix) vs active (builtin 13 dims)
	dryRes, err := svc.TestAPIKeys(ctx, TestContentModerationAPIKeysInput{
		Engine: ContentModerationEngineTypeSafe,
		Prompt: "sample text",
		RuleOverride: &ContentModerationRuleOverride{
			CommonPrefix:      "",
			Rules:             map[string]string{"illicit": "r1", "illicit/violent": "r2", "self-harm/instructions": "r3", "sexual/minors": "r4", "violence/graphic": "r5"},
			EnabledCategories: highRisk5,
		},
		CompareWithActive: true,
	})
	require.NoError(t, err)
	require.NotNil(t, dryRes.AuditResult)
	require.NotNil(t, dryRes.ActiveResult)
	require.Equal(t, highRisk5, dryRes.AuditResult.EnabledCategories)
	require.Equal(t, 290, dryRes.AuditResult.InputTokens)
	require.Len(t, dryRes.AuditResult.CategoryScores, 5)
	require.False(t, dryRes.AuditResult.Flagged)
	require.Equal(t, "illicit", dryRes.AuditResult.HighestCategory)
	require.Equal(t, ContentModerationCategories(), dryRes.ActiveResult.EnabledCategories)
	require.Equal(t, 1380, dryRes.ActiveResult.InputTokens)
	require.Len(t, dryRes.ActiveResult.CategoryScores, 13)

	mu.Lock()
	require.Equal(t, []int{5, 13}, sentQuestionCounts)
	require.ElementsMatch(t, highRisk5, seenKeys[0])
	mu.Unlock()

	// Publish 5-dim version and verify clean cache invalidates when switching enabled_categories
	snap1, err := svc.loadRuntimeSnapshot(ctx)
	require.NoError(t, err)
	content := ContentModerationInput{Text: "cache-test-input"}
	hash := content.Hash()
	dec := svc.checkSync(ctx, ContentModerationCheckInput{UserID: 1}, snap1.config, content, hash, nil, true)
	require.True(t, dec.Allowed)
	// Second check hits clean cache (still 3 upstream calls total: 2 dry-run + 1 checkSync)
	decCached := svc.checkSync(ctx, ContentModerationCheckInput{UserID: 1}, snap1.config, content, hash, nil, true)
	require.True(t, decCached.Allowed)
	mu.Lock()
	require.Len(t, sentQuestionCounts, 3)
	mu.Unlock()

	_, err = svc.CreateRuleVersion(ctx, CreateContentModerationRuleVersionInput{
		CommonPrefix:      "",
		Rules:             sampleValidTypeSafeRules(""),
		EnabledCategories: highRisk5,
	})
	require.NoError(t, err)

	snap2, err := svc.loadRuntimeSnapshot(ctx)
	require.NoError(t, err)
	require.NotEqual(t, snap1.evalDigest, snap2.evalDigest)
	cfgRec := cloneContentModerationConfig(snap2.config)
	cfgRec.Mode = ContentModerationModeObserve
	cfgRec.RecordNonHits = true
	// Set disabled category threshold to 0 to prove disabled categories never trigger false flags
	cfgRec.Thresholds["harassment"] = 0
	dec2 := svc.checkSync(ctx, ContentModerationCheckInput{UserID: 1}, cfgRec, content, hash, nil, false)
	require.True(t, dec2.Allowed)
	require.False(t, dec2.Flagged)
	require.Equal(t, "illicit", dec2.HighestCategory)
	mu.Lock()
	require.Equal(t, []int{5, 13, 13, 5}, sentQuestionCounts)
	mu.Unlock()
	logs := ruleRepo.snapshotLogs()
	require.Len(t, logs, 1)
	require.NotNil(t, logs[0].EngineMeta)
	require.Equal(t, "v2", logs[0].EngineMeta.RulesVersion)
}
