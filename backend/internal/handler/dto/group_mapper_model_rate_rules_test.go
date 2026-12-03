package dto

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGroupDTO_IncludesModelRateRules(t *testing.T) {
	rules := []service.GroupModelRateRule{
		{Models: []string{"model-alpha-*", "claude-alpha-4-5"}, Mode: service.GroupModelRateModeFixed, Multiplier: 1.5},
		{Models: []string{"*-beta"}, Mode: service.GroupModelRateModeScale, Multiplier: 2.0},
	}
	svcGroup := &service.Group{
		ID:             12,
		Name:           "group-alpha",
		Platform:       service.PlatformOpenAI,
		RateMultiplier: 0.5,
		Status:         service.StatusActive,
		ModelRateRules: rules,
	}

	for name, mapped := range map[string]*Group{
		"GroupFromService":        GroupFromService(svcGroup),
		"GroupFromServiceShallow": GroupFromServiceShallow(svcGroup),
	} {
		require.NotNil(t, mapped, name)
		require.Equal(t, []domain.GroupModelRateRule(rules), mapped.ModelRateRules, name)
		fields := marshalToMap(t, mapped)
		rawRules, ok := fields["model_rate_rules"].([]any)
		require.True(t, ok, "%s should serialize model_rate_rules array", name)
		require.Len(t, rawRules, 2, name)
	}

	adminDTO := GroupFromServiceAdmin(svcGroup)
	require.NotNil(t, adminDTO)
	require.Equal(t, []domain.GroupModelRateRule(rules), adminDTO.ModelRateRules)
	adminFields := marshalToMap(t, adminDTO)
	rawAdminRules, ok := adminFields["model_rate_rules"].([]any)
	require.True(t, ok, "GroupFromServiceAdmin should serialize model_rate_rules array")
	require.Len(t, rawAdminRules, 2)

	// Mutating DTO rules slice does not mutate source service Group.
	adminDTO.ModelRateRules[0].Models[0] = "mutated"
	require.Equal(t, "model-alpha-*", svcGroup.ModelRateRules[0].Models[0])

	// Empty / nil rules serialize cleanly without panic.
	emptyDTO := GroupFromService(&service.Group{ID: 13, Name: "group-empty", Status: service.StatusActive})
	require.NotNil(t, emptyDTO)
	emptyFields := marshalToMap(t, emptyDTO)
	_, hasKey := emptyFields["model_rate_rules"]
	require.True(t, hasKey)
}
