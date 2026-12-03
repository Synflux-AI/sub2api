package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type validatingModelRateRulesAdminService struct {
	*stubAdminService
}

func (s *validatingModelRateRulesAdminService) CreateGroup(ctx context.Context, input *service.CreateGroupInput) (*service.Group, error) {
	normalized, err := service.NormalizeGroupModelRateRules(input.ModelRateRules)
	if err != nil {
		return nil, err
	}
	input.ModelRateRules = normalized
	created, err := s.stubAdminService.CreateGroup(ctx, input)
	if err != nil {
		return nil, err
	}
	created.ModelRateRules = normalized
	return created, nil
}

func (s *validatingModelRateRulesAdminService) UpdateGroup(ctx context.Context, id int64, input *service.UpdateGroupInput) (*service.Group, error) {
	if input.ModelRateRules != nil {
		normalized, err := service.NormalizeGroupModelRateRules(*input.ModelRateRules)
		if err != nil {
			return nil, err
		}
		input.ModelRateRules = &normalized
	}
	updated, err := s.stubAdminService.UpdateGroup(ctx, id, input)
	if err != nil {
		return nil, err
	}
	if input.ModelRateRules != nil {
		updated.ModelRateRules = *input.ModelRateRules
	}
	return updated, nil
}

func TestUpdateGroupRequestModelRateRulesTriState(t *testing.T) {
	t.Run("omitted means nil", func(t *testing.T) {
		var req UpdateGroupRequest
		require.NoError(t, json.Unmarshal([]byte(`{"name":"group-alpha"}`), &req))
		require.Nil(t, req.ModelRateRules)
	})

	t.Run("empty array means non-nil empty clear", func(t *testing.T) {
		var req UpdateGroupRequest
		require.NoError(t, json.Unmarshal([]byte(`{"model_rate_rules":[]}`), &req))
		require.NotNil(t, req.ModelRateRules)
		require.Empty(t, *req.ModelRateRules)
	})

	t.Run("non-empty array means replace", func(t *testing.T) {
		var req UpdateGroupRequest
		require.NoError(t, json.Unmarshal([]byte(`{
			"model_rate_rules":[{"models":["model-alpha-*"],"mode":"fixed","multiplier":1.5}]
		}`), &req))
		require.NotNil(t, req.ModelRateRules)
		require.Equal(t, []service.GroupModelRateRule{
			{Models: []string{"model-alpha-*"}, Mode: service.GroupModelRateModeFixed, Multiplier: 1.5},
		}, *req.ModelRateRules)
	})
}

func TestGroupHandlerModelRateRulesEndpoints(t *testing.T) {
	t.Run("create and tri-state update pass model_rate_rules through router", func(t *testing.T) {
		router, adminSvc := setupAdminRouter()

		createPayload := map[string]any{
			"name":              "group-alpha",
			"platform":          "openai",
			"subscription_type": "standard",
			"rate_multiplier":   0.5,
			"model_rate_rules": []map[string]any{
				{"models": []string{"model-alpha-*"}, "mode": "fixed", "multiplier": 1.2},
			},
		}
		raw, err := json.Marshal(createPayload)
		require.NoError(t, err)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/groups", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Len(t, adminSvc.createdGroups, 1)
		require.Equal(t, []service.GroupModelRateRule{
			{Models: []string{"model-alpha-*"}, Mode: service.GroupModelRateModeFixed, Multiplier: 1.2},
		}, adminSvc.createdGroups[0].ModelRateRules)

		// Omitted keeps pointer nil.
		raw, _ = json.Marshal(map[string]any{"name": "group-alpha"})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/groups/2", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Len(t, adminSvc.updatedGroups, 1)
		require.Nil(t, adminSvc.updatedGroups[0].ModelRateRules)

		// Empty array clears.
		raw = []byte(`{"model_rate_rules":[]}`)
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/groups/2", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Len(t, adminSvc.updatedGroups, 2)
		require.NotNil(t, adminSvc.updatedGroups[1].ModelRateRules)
		require.Empty(t, *adminSvc.updatedGroups[1].ModelRateRules)

		// Non-empty replaces.
		raw = []byte(`{"model_rate_rules":[{"models":["*-beta"],"mode":"scale","multiplier":2}]}`)
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/groups/2", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Len(t, adminSvc.updatedGroups, 3)
		require.NotNil(t, adminSvc.updatedGroups[2].ModelRateRules)
		require.Equal(t, []service.GroupModelRateRule{
			{Models: []string{"*-beta"}, Mode: service.GroupModelRateModeScale, Multiplier: 2},
		}, *adminSvc.updatedGroups[2].ModelRateRules)
	})

	t.Run("validating admin service returns 400 on invalid rules and serialized rules on valid create", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		router := gin.New()
		stub := newStubAdminService()
		handler := NewGroupHandler(&validatingModelRateRulesAdminService{stubAdminService: stub}, nil, nil)
		router.POST("/api/v1/admin/groups", handler.Create)
		router.PUT("/api/v1/admin/groups/:id", handler.Update)

		// Invalid pure "*" rejected with 400.
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/groups", bytes.NewBufferString(`{
			"name":"group-alpha",
			"platform":"openai",
			"subscription_type":"standard",
			"model_rate_rules":[{"models":["*"],"mode":"fixed","multiplier":1}]
		}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusBadRequest, rec.Code)

		// Negative multiplier on update rejected with 400.
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/groups/2", bytes.NewBufferString(`{
			"model_rate_rules":[{"models":["model-alpha"],"mode":"fixed","multiplier":-1}]
		}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusBadRequest, rec.Code)

		// Valid create serializes normalized model_rate_rules in response data.
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/v1/admin/groups", bytes.NewBufferString(`{
			"name":"group-alpha",
			"platform":"openai",
			"subscription_type":"standard",
			"model_rate_rules":[{"models":[" Claude-Alpha-4.5 "],"mode":" FIXED ","multiplier":1.5}]
		}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), `"model_rate_rules"`)
		require.Contains(t, rec.Body.String(), `"claude-alpha-4-5"`)
		require.Contains(t, rec.Body.String(), `"fixed"`)
	})
}
