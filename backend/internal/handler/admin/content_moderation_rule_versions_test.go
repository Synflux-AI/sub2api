package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type handlerRuleVersionSettings struct {
	service.SettingRepository
	value string
}

func (r *handlerRuleVersionSettings) GetValue(context.Context, string) (string, error) {
	return r.value, nil
}

func (r *handlerRuleVersionSettings) Set(_ context.Context, _ string, value string) error {
	r.value = value
	return nil
}

func (r *handlerRuleVersionSettings) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if k == service.SettingKeyContentModerationConfig {
			out[k] = r.value
		}
	}
	return out, nil
}

type handlerRuleVersionStubRepo struct {
	service.ContentModerationRepository
	mu       sync.Mutex
	nextID   int64
	versions []service.ContentModerationRuleVersion
}

func (r *handlerRuleVersionStubRepo) ListRuleVersions(_ context.Context, engine string) ([]service.ContentModerationRuleVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]service.ContentModerationRuleVersion, 0, len(r.versions))
	for i := len(r.versions) - 1; i >= 0; i-- {
		if r.versions[i].Engine == engine {
			out = append(out, r.versions[i])
		}
	}
	return out, nil
}

func (r *handlerRuleVersionStubRepo) GetActiveRuleVersion(_ context.Context, engine string) (*service.ContentModerationRuleVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.versions {
		if r.versions[i].Engine == engine && r.versions[i].IsActive {
			v := r.versions[i]
			return &v, nil
		}
	}
	return nil, nil
}

func (r *handlerRuleVersionStubRepo) CreateRuleVersion(_ context.Context, version *service.ContentModerationRuleVersion) (*service.ContentModerationRuleVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, existing := range r.versions {
		if existing.Engine == version.Engine && existing.VersionCode == version.VersionCode {
			return nil, service.ErrContentModerationRuleVersionConflict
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
	now := time.Now().UTC()
	saved := *version
	saved.ID = r.nextID
	saved.CreatedAt = &now
	r.versions = append(r.versions, saved)
	return &saved, nil
}

func (r *handlerRuleVersionStubRepo) ActivateRuleVersion(_ context.Context, engine string, versionCode string) (*service.ContentModerationRuleVersion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	idx := -1
	for i := range r.versions {
		if r.versions[i].Engine == engine && r.versions[i].VersionCode == versionCode {
			idx = i
			break
		}
	}
	if idx == -1 {
		return nil, service.ErrContentModerationRuleVersionNotFound
	}
	for i := range r.versions {
		if r.versions[i].Engine == engine {
			r.versions[i].IsActive = i == idx
		}
	}
	v := r.versions[idx]
	return &v, nil
}

func (r *handlerRuleVersionStubRepo) DeactivateRuleVersions(_ context.Context, engine string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.versions {
		if r.versions[i].Engine == engine {
			r.versions[i].IsActive = false
		}
	}
	return nil
}

type handlerHashCacheStub struct {
	service.ContentModerationHashCache
	cleared int64
}

func (c *handlerHashCacheStub) RecordFlaggedInputHash(context.Context, string) error { return nil }
func (c *handlerHashCacheStub) HasFlaggedInputHash(context.Context, string) (bool, error) {
	return false, nil
}
func (c *handlerHashCacheStub) DeleteFlaggedInputHash(context.Context, string) (bool, error) {
	return false, nil
}
func (c *handlerHashCacheStub) CountFlaggedInputHashes(context.Context) (int64, error) {
	return c.cleared, nil
}
func (c *handlerHashCacheStub) ClearFlaggedInputHashes(context.Context) (int64, error) {
	v := c.cleared
	c.cleared = 0
	return v, nil
}

func handlerAllRuleCategories(text string) map[string]string {
	out := make(map[string]string)
	for _, cat := range service.ContentModerationCategories() {
		out[cat] = text + ":" + cat
	}
	return out
}

func TestContentModerationRuleVersionsHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	settings := &handlerRuleVersionSettings{value: `{}`}
	repo := &handlerRuleVersionStubRepo{}
	hashCache := &handlerHashCacheStub{cleared: 3}
	svc := service.NewContentModerationService(settings, repo, hashCache, nil, nil, nil, nil, nil)
	defer svc.Stop()
	h := NewContentModerationHandler(svc)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(middleware.ContextKeyAuthEmail, "ops@example.com")
		c.Next()
	})
	router.GET("/admin/risk-control/rule-versions", h.ListRuleVersions)
	router.POST("/admin/risk-control/rule-versions", h.CreateRuleVersion)
	router.POST("/admin/risk-control/rule-versions/:version_code/activate", h.ActivateRuleVersion)

	// 1. GET initial list returns builtin active with all 13 enabled_categories
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/risk-control/rule-versions", nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"active_version":"content-audit-13-zh-v1"`)
	require.Contains(t, w.Body.String(), `"is_builtin":true`)
	require.Contains(t, w.Body.String(), `"enabled_categories":[`)

	// 2. POST create auto-version with enabled_categories subset, empty common_prefix, and clear_flagged_hashes=true
	payload, err := json.Marshal(map[string]any{
		"common_prefix":        "",
		"enabled_categories":   []string{"sexual/minors", "illicit"},
		"rules":                map[string]string{"sexual/minors": "未成年规则", "illicit": "违法规则"},
		"note":                 "初始调优",
		"clear_flagged_hashes": true,
	})
	require.NoError(t, err)
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/risk-control/rule-versions", strings.NewReader(string(payload)))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"version_code":"v2"`)
	require.Contains(t, w.Body.String(), `"active_version":"v2"`)
	require.Contains(t, w.Body.String(), `"created_by":"ops@example.com"`)
	require.Contains(t, w.Body.String(), `"cleared_flagged_hashes":3`)
	require.Contains(t, w.Body.String(), `"enabled_categories":["illicit","sexual/minors"]`)

	// 2b. POST empty enabled_categories returns 400
	emptyEnabledPayload, err := json.Marshal(map[string]any{
		"common_prefix":      "",
		"enabled_categories": []string{},
		"rules":              handlerAllRuleCategories("规则文本"),
	})
	require.NoError(t, err)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/risk-control/rule-versions", strings.NewReader(string(emptyEnabledPayload)))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)

	// 2c. POST reserved version_code "draft" returns 409 Conflict
	draftPayload, err := json.Marshal(map[string]any{
		"version_code":  "draft",
		"common_prefix": "",
		"rules":         handlerAllRuleCategories("规则文本"),
	})
	require.NoError(t, err)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/risk-control/rule-versions", strings.NewReader(string(draftPayload)))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusConflict, w.Code)

	// 3. POST duplicate version returns 409 Conflict
	dupPayload, err := json.Marshal(map[string]any{
		"version_code":  "v2",
		"common_prefix": "测试前缀",
		"rules":         handlerAllRuleCategories("规则文本"),
	})
	require.NoError(t, err)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/risk-control/rule-versions", strings.NewReader(string(dupPayload)))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusConflict, w.Code)

	// 4. POST activate builtin with empty body rolls back
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/risk-control/rule-versions/content-audit-13-zh-v1/activate", nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"active_version":"content-audit-13-zh-v1"`)

	// 5. POST activate unknown version returns 404
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/risk-control/rule-versions/does-not-exist/activate", strings.NewReader(`{}`)))
	require.Equal(t, http.StatusNotFound, w.Code)

	// 6. GET with unsupported engine returns 400
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/risk-control/rule-versions?engine=openai", nil))
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestContentModerationTestAPIKeysHandlerRuleOverrideCompare(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Questions map[string]any `json:"questions"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		answers := map[string]any{}
		for cat := range body.Questions {
			answers[cat] = map[string]any{"type": "noul", "noul": 0.15}
		}
		tokens := len(body.Questions) * 100
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"model":   "jev-test",
			"usage":   map[string]int{"input_tokens": tokens, "output_tokens": 10},
			"answers": answers,
		}))
	}))
	defer upstream.Close()

	settings := &handlerRuleVersionSettings{
		value: `{"engine":"typesafe","typesafe":{"base_url":"` + upstream.URL + `","model":"jev-latest","api_keys":["ts-key"]}}`,
	}
	repo := &handlerRuleVersionStubRepo{}
	svc := service.NewContentModerationService(settings, repo, nil, nil, nil, nil, nil, nil)
	defer svc.Stop()
	h := NewContentModerationHandler(svc)

	router := gin.New()
	router.POST("/admin/risk-control/api-keys/test", h.TestAPIKeys)

	payload, err := json.Marshal(map[string]any{
		"engine":              "typesafe",
		"prompt":              "测试输入文本",
		"compare_with_active": true,
		"rule_override": map[string]any{
			"common_prefix":      "",
			"enabled_categories": []string{"illicit", "sexual/minors"},
			"rules":              map[string]string{"illicit": "违法规则", "sexual/minors": "未成年规则"},
		},
	})
	require.NoError(t, err)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/risk-control/api-keys/test", strings.NewReader(string(payload)))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"audit_result"`)
	require.Contains(t, w.Body.String(), `"active_result"`)
	require.Contains(t, w.Body.String(), `"rules_version":"draft"`)
	require.Contains(t, w.Body.String(), `"rules_version":"content-audit-13-zh-v1"`)
	require.Contains(t, w.Body.String(), `"input_tokens":200`)
	require.Contains(t, w.Body.String(), `"input_tokens":1300`)
	require.Contains(t, w.Body.String(), `"enabled_categories":["illicit","sexual/minors"]`)
}
