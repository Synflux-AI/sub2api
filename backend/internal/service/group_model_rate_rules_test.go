//go:build unit

package service

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

const modelRateRuleTestPricingJSON = `{
	"claude-sonnet-4": {
		"litellm_provider": "anthropic",
		"input_cost_per_token": 0.000003,
		"output_cost_per_token": 0.000015
	},
	"claude-sonnet-4-5": {
		"litellm_provider": "anthropic",
		"input_cost_per_token": 0.000005,
		"output_cost_per_token": 0.000025
	},
	"gpt-5.4": {
		"litellm_provider": "openai",
		"input_cost_per_token": 0.000002,
		"output_cost_per_token": 0.00001
	},
	"gpt-5.1": {
		"litellm_provider": "openai",
		"input_cost_per_token": 0.00000125,
		"output_cost_per_token": 0.00001
	}
}`

func newTestPricingServiceForRateRules(t *testing.T) *PricingService {
	t.Helper()
	pricing := &PricingService{}
	data, err := pricing.parsePricingData([]byte(modelRateRuleTestPricingJSON))
	require.NoError(t, err)
	pricing.pricingData = data
	return pricing
}

type profitGroupRepoStubForRateRules struct {
	GroupRepository
	groups map[int64]*Group
}

func (s *profitGroupRepoStubForRateRules) GetByID(_ context.Context, id int64) (*Group, error) {
	if g, ok := s.groups[id]; ok {
		return g, nil
	}
	return nil, ErrGroupNotFound
}

func (s *profitGroupRepoStubForRateRules) GetByIDLite(_ context.Context, id int64) (*Group, error) {
	return s.GetByID(context.Background(), id)
}

func TestGroupModelRateRules_NormalizeAndValidate(t *testing.T) {
	t.Run("nil and empty normalize to empty", func(t *testing.T) {
		got, err := NormalizeGroupModelRateRules(nil)
		require.NoError(t, err)
		require.Empty(t, got)
		gotEmpty, err := NormalizeGroupModelRateRules([]GroupModelRateRule{})
		require.NoError(t, err)
		require.Empty(t, gotEmpty)
		require.NoError(t, ValidateGroupModelRateRules([]GroupModelRateRule{}))
	})

	t.Run("normalizes patterns modes wildcards and deduplicates", func(t *testing.T) {
		got, err := NormalizeGroupModelRateRules([]GroupModelRateRule{
			{
				Models:     []string{"  Claude-4.5.Sonnet  ", "claude-4-5-sonnet", "model-alpha-***", "*beta**"},
				Mode:       GroupModelRateRuleMode(" FIXED "),
				Multiplier: 1.5,
			},
			{
				Models:     []string{"  gpt-5.4  "},
				Mode:       GroupModelRateRuleMode(" scale "),
				Multiplier: 0,
			},
		})
		require.NoError(t, err)
		require.Equal(t, []GroupModelRateRule{
			{
				Models:     []string{"claude-4-5-sonnet", "model-alpha-*", "*beta*"},
				Mode:       GroupModelRateModeFixed,
				Multiplier: 1.5,
			},
			{
				Models:     []string{"gpt-5.4"},
				Mode:       GroupModelRateModeScale,
				Multiplier: 0,
			},
		}, got)
	})

	t.Run("rejects invalid inputs", func(t *testing.T) {
		cases := []struct {
			name  string
			rules []GroupModelRateRule
		}{
			{
				name:  "empty models",
				rules: []GroupModelRateRule{{Models: []string{}, Mode: GroupModelRateModeFixed, Multiplier: 1}},
			},
			{
				name:  "blank pattern",
				rules: []GroupModelRateRule{{Models: []string{"   "}, Mode: GroupModelRateModeFixed, Multiplier: 1}},
			},
			{
				name:  "pure single star",
				rules: []GroupModelRateRule{{Models: []string{"*"}, Mode: GroupModelRateModeFixed, Multiplier: 1}},
			},
			{
				name:  "pure multi star",
				rules: []GroupModelRateRule{{Models: []string{"***"}, Mode: GroupModelRateModeScale, Multiplier: 1}},
			},
			{
				name:  "invalid mode",
				rules: []GroupModelRateRule{{Models: []string{"model-alpha"}, Mode: "multiply", Multiplier: 1}},
			},
			{
				name:  "negative multiplier",
				rules: []GroupModelRateRule{{Models: []string{"model-alpha"}, Mode: GroupModelRateModeFixed, Multiplier: -0.01}},
			},
			{
				name:  "NaN multiplier",
				rules: []GroupModelRateRule{{Models: []string{"model-alpha"}, Mode: GroupModelRateModeScale, Multiplier: math.NaN()}},
			},
			{
				name:  "positive Inf multiplier",
				rules: []GroupModelRateRule{{Models: []string{"model-alpha"}, Mode: GroupModelRateModeScale, Multiplier: math.Inf(1)}},
			},
			{
				name:  "negative Inf multiplier",
				rules: []GroupModelRateRule{{Models: []string{"model-alpha"}, Mode: GroupModelRateModeFixed, Multiplier: math.Inf(-1)}},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := NormalizeGroupModelRateRules(tc.rules)
				require.Error(t, err)
				require.Error(t, ValidateGroupModelRateRules(tc.rules))
			})
		}
	})
}

func TestResolveModelBaseRateMultiplier(t *testing.T) {
	t.Run("nil group empty rules or empty model returns baseRate", func(t *testing.T) {
		var nilGroup *Group
		require.Equal(t, 0.35, nilGroup.ResolveModelBaseRateMultiplier("model-alpha", 0.35))
		g := &Group{RateMultiplier: 0.35}
		require.Equal(t, 0.35, g.ResolveModelBaseRateMultiplier("model-alpha", 0.35))
		g.ModelRateRules = []GroupModelRateRule{{Models: []string{"model-alpha"}, Mode: GroupModelRateModeFixed, Multiplier: 1.0}}
		require.Equal(t, 0.35, g.ResolveModelBaseRateMultiplier("   ", 0.35))
	})

	t.Run("exact beats earlier wildcard and respects first-match order", func(t *testing.T) {
		g := &Group{
			ModelRateRules: []GroupModelRateRule{
				{Models: []string{"model-alpha-*"}, Mode: GroupModelRateModeFixed, Multiplier: 2.0},
				{Models: []string{"model-*-pro"}, Mode: GroupModelRateModeFixed, Multiplier: 3.0},
				{Models: []string{"model-alpha-pro"}, Mode: GroupModelRateModeFixed, Multiplier: 0.8},
				{Models: []string{"model-alpha-pro"}, Mode: GroupModelRateModeFixed, Multiplier: 4.0},
			},
		}
		// Exact match at index 2 beats earlier wildcards at index 0/1, and beats later duplicate exact at index 3.
		require.Equal(t, 0.8, g.ResolveModelBaseRateMultiplier("model-alpha-pro", 0.15))
		// Wildcard matches pick first wildcard rule in array order.
		require.Equal(t, 2.0, g.ResolveModelBaseRateMultiplier("model-alpha-lite", 0.15))
		require.Equal(t, 3.0, g.ResolveModelBaseRateMultiplier("model-gamma-pro", 0.15))
		// Unmatched falls back to caller's baseRate.
		require.Equal(t, 0.15, g.ResolveModelBaseRateMultiplier("model-delta", 0.15))
	})

	t.Run("wildcard matching prefix suffix contains multi-star and claude normalization", func(t *testing.T) {
		g := &Group{
			ModelRateRules: []GroupModelRateRule{
				{Models: []string{"claude-alpha-4-5"}, Mode: GroupModelRateModeFixed, Multiplier: 1.25},
				{Models: []string{"model-alpha-***"}, Mode: GroupModelRateModeFixed, Multiplier: 1.1},
				{Models: []string{"*-beta"}, Mode: GroupModelRateModeFixed, Multiplier: 1.2},
				{Models: []string{"*gamma*"}, Mode: GroupModelRateModeFixed, Multiplier: 1.3},
				{Models: []string{"model-*-mid-*"}, Mode: GroupModelRateModeFixed, Multiplier: 1.4},
			},
		}
		require.Equal(t, 1.25, g.ResolveModelBaseRateMultiplier("  CLAUDE-ALPHA-4.5  ", 0.5))
		require.Equal(t, 1.1, g.ResolveModelBaseRateMultiplier("model-alpha-v2", 0.5))
		require.Equal(t, 1.2, g.ResolveModelBaseRateMultiplier("x-beta", 0.5))
		require.Equal(t, 1.3, g.ResolveModelBaseRateMultiplier("prefix-gamma-suffix", 0.5))
		require.Equal(t, 1.4, g.ResolveModelBaseRateMultiplier("model-x-mid-y", 0.5))
		require.Equal(t, 0.5, g.ResolveModelBaseRateMultiplier("model-other", 0.5))
	})

	t.Run("openai reasoning suffix fallback and literal priority", func(t *testing.T) {
		g := &Group{
			ModelRateRules: []GroupModelRateRule{
				{Models: []string{"gpt-5.4-high"}, Mode: GroupModelRateModeFixed, Multiplier: 1.8},
				{Models: []string{"gpt-5.4"}, Mode: GroupModelRateModeFixed, Multiplier: 1.5},
				{Models: []string{"*-codex"}, Mode: GroupModelRateModeFixed, Multiplier: 0.9},
			},
		}
		// Literal variant match wins before falling back to base model.
		require.Equal(t, 1.8, g.ResolveModelBaseRateMultiplier("gpt-5.4-high", 0.2))
		// Reasoning variant without literal rule falls back to base model exact rule.
		require.Equal(t, 1.5, g.ResolveModelBaseRateMultiplier("gpt-5.4-xhigh", 0.2))
		// Base model wildcard fallback also applies when literal variant misses.
		require.Equal(t, 0.9, g.ResolveModelBaseRateMultiplier("gpt-5.3-codex-medium", 0.2))
	})

	t.Run("fixed ignores baseRate including zero and scale rounds to 6 decimals", func(t *testing.T) {
		g := &Group{
			ModelRateRules: []GroupModelRateRule{
				{Models: []string{"model-free"}, Mode: GroupModelRateModeFixed, Multiplier: 0},
				{Models: []string{"model-fixed"}, Mode: GroupModelRateModeFixed, Multiplier: 1.0},
				{Models: []string{"model-scale"}, Mode: GroupModelRateModeScale, Multiplier: 1.2},
				{Models: []string{"model-scale-zero"}, Mode: GroupModelRateModeScale, Multiplier: 0},
			},
		}
		require.Equal(t, 0.0, g.ResolveModelBaseRateMultiplier("model-free", 0.5))
		require.Equal(t, 1.0, g.ResolveModelBaseRateMultiplier("model-fixed", 0.15))
		require.Equal(t, 0.36, g.ResolveModelBaseRateMultiplier("model-scale", 0.3))
		require.Equal(t, 0.0, g.ResolveModelBaseRateMultiplier("model-scale-zero", 0.5))
	})
}

func TestGroupModelRateRules_PeakAndMediaBoundaries(t *testing.T) {
	group := newPeakGroup(true, "20:00", "23:00", 1.5)
	group.RateMultiplier = 0.4
	group.ModelRateRules = []GroupModelRateRule{
		{Models: []string{"claude-alpha-*"}, Mode: GroupModelRateModeFixed, Multiplier: 1.0},
	}
	group.ImageRateIndependent = true
	group.ImageRateMultiplier = 0.25
	group.VideoRateIndependent = false
	group.VideoRateMultiplier = 0.99

	apiKey := &APIKey{Group: group}
	effectiveBase := group.ResolveModelBaseRateMultiplier("claude-alpha-pro", group.RateMultiplier)
	require.Equal(t, 1.0, effectiveBase)

	offPeakText, offPeakImg := computePeakAwareMultipliers(apiKey, effectiveBase, at(12, 0))
	require.Equal(t, 1.0, offPeakText)
	require.Equal(t, 0.25, offPeakImg, "independent image rate takes precedence over rule")

	peakText, peakImg := computePeakAwareMultipliers(apiKey, effectiveBase, at(21, 0))
	require.Equal(t, 1.5, peakText)
	require.Equal(t, 0.25, peakImg, "independent image rate ignores rule and peak")

	group.ImageRateIndependent = false
	peakText, inheritedImg := computePeakAwareMultipliers(apiKey, effectiveBase, at(21, 0))
	require.Equal(t, 1.5, peakText)
	require.Equal(t, 1.0, inheritedImg, "non-independent image rate inherits effectiveBase without peak")
	require.Equal(t, 1.0, resolveVideoRateMultiplier(apiKey, inheritedImg), "non-independent video rate inherits effectiveBase without peak")
}

func TestGatewayBilling_ModelRateRules_RecordUsageAndQuote(t *testing.T) {
	t.Run("GatewayService RecordUsage and QuoteUsageCost apply fixed rule with peak while preserving total_cost", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		userRepo := &openAIRecordUsageUserRepoStub{}
		svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{})
		svc.billingService = NewBillingService(svc.cfg, newTestPricingServiceForRateRules(t))

		groupID := int64(11)
		group := newPeakGroup(true, "20:00", "23:00", 1.5)
		group.ID = groupID
		group.Name = "group-alpha"
		group.Platform = PlatformAnthropic
		group.Hydrated = true
		group.RateMultiplier = 0.2
		group.ModelRateRules = []GroupModelRateRule{
			{Models: []string{"claude-sonnet-4"}, Mode: GroupModelRateModeFixed, Multiplier: 1.0},
		}
		apiKey := &APIKey{ID: 101, Quota: 100, GroupID: &groupID, Group: group}
		user := &User{ID: 201}
		acct := &Account{ID: 301, Platform: PlatformAnthropic}

		// Standard pricing for claude-sonnet-4: 1000 input ($0.003) + 500 output ($0.0075) = $0.0105.
		standardCost := 0.0105
		input := &RecordUsageInput{
			Result: &ForwardResult{
				RequestID: "gw-rule-peak",
				Model:     "claude-sonnet-4",
				Usage:     ClaudeUsage{InputTokens: 1000, OutputTokens: 500},
				Duration:  time.Second,
			},
			APIKey:    apiKey,
			User:      user,
			Account:   acct,
			PricingAt: at(21, 0),
		}

		quoted := svc.QuoteUsageCost(context.Background(), input)
		require.InDelta(t, standardCost*1.5, quoted, 1e-12)

		require.NoError(t, svc.RecordUsage(context.Background(), input))
		require.NotNil(t, usageRepo.lastLog)
		require.InDelta(t, standardCost, usageRepo.lastLog.TotalCost, 1e-12, "total_cost stays at official unit price")
		require.InDelta(t, 1.5, usageRepo.lastLog.RateMultiplier, 1e-12, "rate_multiplier = fixed 1.0 * peak 1.5")
		require.InDelta(t, standardCost*1.5, usageRepo.lastLog.ActualCost, 1e-12)
		require.InDelta(t, standardCost*1.5, userRepo.lastAmount, 1e-12)
	})

	t.Run("GatewayService RecordUsage recalculates multiplier when adopting response_model", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		userRepo := &openAIRecordUsageUserRepoStub{}
		svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{})
		svc.billingService = NewBillingService(svc.cfg, newTestPricingServiceForRateRules(t))

		groupID := int64(12)
		group := &Group{
			ID:             groupID,
			Name:           "group-alpha",
			Platform:       PlatformAnthropic,
			Hydrated:       true,
			RateMultiplier: 0.4,
			ModelRateRules: []GroupModelRateRule{
				{Models: []string{"claude-sonnet-4"}, Mode: GroupModelRateModeFixed, Multiplier: 2.0},
			},
		}
		err := svc.RecordUsage(context.Background(), &RecordUsageInput{
			Result: &ForwardResult{
				RequestID:             "gw-rule-resp-model",
				Model:                 "claude-sonnet-4-5",
				UpstreamResponseModel: "claude-sonnet-4",
				Usage:                 ClaudeUsage{InputTokens: 1000, OutputTokens: 1000},
				Duration:              time.Second,
			},
			APIKey:  &APIKey{ID: 102, GroupID: &groupID, Group: group},
			User:    &User{ID: 202},
			Account: &Account{ID: 302, Platform: PlatformAnthropic},
			ChannelUsageFields: ChannelUsageFields{
				ChannelID:          1,
				OriginalModel:      "claude-sonnet-4-5",
				ChannelMappedModel: "claude-sonnet-4-5",
				BillingModelSource: BillingModelSourceResponse,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, usageRepo.lastLog)
		require.Equal(t, "claude-sonnet-4-5", usageRepo.lastLog.Model)
		// Adopted downgrade claude-sonnet-4: 1000*0.000003 + 1000*0.000015 = 0.018; rule fixed 2.0 => 0.036.
		require.InDelta(t, 0.018, usageRepo.lastLog.TotalCost, 1e-12)
		require.InDelta(t, 2.0, usageRepo.lastLog.RateMultiplier, 1e-12)
		require.InDelta(t, 0.036, usageRepo.lastLog.ActualCost, 1e-12)
	})

	t.Run("OpenAIGatewayService RecordUsage fixed ignores user override and scale multiplies user override", func(t *testing.T) {
		override := 0.15
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		userRepo := &openAIRecordUsageUserRepoStub{}
		rateRepo := &openAIUserGroupRateRepoStub{rate: &override}
		svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{}, rateRepo)
		svc.billingService = NewBillingService(svc.cfg, newTestPricingServiceForRateRules(t))

		groupID := int64(13)
		group := &Group{
			ID:             groupID,
			Name:           "group-alpha",
			Platform:       PlatformOpenAI,
			Hydrated:       true,
			RateMultiplier: 0.5,
			ModelRateRules: []GroupModelRateRule{
				{Models: []string{"gpt-5.4"}, Mode: GroupModelRateModeFixed, Multiplier: 1.0},
				{Models: []string{"gpt-5.1"}, Mode: GroupModelRateModeScale, Multiplier: 0.2},
			},
		}
		apiKey := &APIKey{ID: 103, GroupID: &groupID, Group: group}
		user := &User{ID: 203}
		acct := &Account{ID: 303, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

		// gpt-5.4-high falls back to gpt-5.4 -> fixed 1.0 (ignores user override 0.15 and group 0.5).
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID: "oa-rule-fixed",
				Model:     "gpt-5.4-high",
				Usage:     OpenAIUsage{InputTokens: 1000, OutputTokens: 500},
				Duration:  time.Second,
			},
			APIKey:  apiKey,
			User:    user,
			Account: acct,
		}))
		// gpt-5.4 cost: 1000*0.000002 + 500*0.00001 = 0.007.
		require.InDelta(t, 0.007, usageRepo.lastLog.TotalCost, 1e-12)
		require.InDelta(t, 1.0, usageRepo.lastLog.RateMultiplier, 1e-12)
		require.InDelta(t, 0.007, usageRepo.lastLog.ActualCost, 1e-12)

		// gpt-5.1 matches scale 0.2 -> user override 0.15 * 0.2 = 0.03.
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID: "oa-rule-scale",
				Model:     "gpt-5.1",
				Usage:     OpenAIUsage{InputTokens: 1000, OutputTokens: 1000},
				Duration:  time.Second,
			},
			APIKey:  apiKey,
			User:    user,
			Account: acct,
		}))
		// gpt-5.1 cost: 1000*0.00000125 + 1000*0.00001 = 0.01125; * 0.03 = 0.0003375.
		require.InDelta(t, 0.01125, usageRepo.lastLog.TotalCost, 1e-12)
		require.InDelta(t, 0.03, usageRepo.lastLog.RateMultiplier, 1e-12)
		require.InDelta(t, 0.01125*0.03, usageRepo.lastLog.ActualCost, 1e-12)
	})
}

func TestInflightReservation_ModelRateRules(t *testing.T) {
	ctx := context.Background()
	override := 0.15
	groupID := int64(21)

	setupGroup := func(rules []GroupModelRateRule) *APIKey {
		return &APIKey{
			User:    &User{ID: 1},
			GroupID: &groupID,
			Group: &Group{
				ID:             groupID,
				Name:           "group-alpha",
				Platform:       PlatformOpenAI,
				RateMultiplier: 0.15,
				ModelRateRules: rules,
			},
		}
	}

	t.Run("GatewayService inflight reservation uses high rule multiplier instead of user 0.15", func(t *testing.T) {
		svc := newInflightEstimateGateway(t, nil)
		svc.userGroupRateResolver = newUserGroupRateResolver(&userGroupRateResolverRepoStub{rate: &override}, nil, time.Minute, nil, "service.test")
		svc.billingService = NewBillingService(svc.cfg, newTestPricingServiceForRateRules(t))

		keyWithRule := setupGroup([]GroupModelRateRule{
			{Models: []string{"gpt-5.4"}, Mode: GroupModelRateModeFixed, Multiplier: 1.0},
		})
		keyNoRule := setupGroup(nil)

		withRuleCost, priced := svc.EstimateInflightReservation(ctx, keyWithRule, InflightEstimateRequest{
			Model: "gpt-5.4-high", BodyBytes: 4000, MaxTokens: 1000,
		})
		require.True(t, priced)
		noRuleCost, pricedNoRule := svc.EstimateInflightReservation(ctx, keyNoRule, InflightEstimateRequest{
			Model: "gpt-5.4-high", BodyBytes: 4000, MaxTokens: 1000,
		})
		require.True(t, pricedNoRule)
		require.InDelta(t, noRuleCost/0.15, withRuleCost, 1e-12)
	})

	t.Run("fixed zero rule returns zero priced true without failing check", func(t *testing.T) {
		svc := newInflightEstimateGateway(t, nil)
		svc.billingService = NewBillingService(svc.cfg, newTestPricingServiceForRateRules(t))

		keyFree := setupGroup([]GroupModelRateRule{
			{Models: []string{"claude-sonnet-*"}, Mode: GroupModelRateModeFixed, Multiplier: 0},
		})
		cost, priced := svc.EstimateInflightReservation(ctx, keyFree, InflightEstimateRequest{
			Model: "claude-sonnet-4", BodyBytes: 4000, MaxTokens: 1000,
		})
		require.True(t, priced)
		require.Zero(t, cost)
	})

	t.Run("OpenAIGatewayService inflight reservation applies rule multiplier", func(t *testing.T) {
		gwSvc := newInflightEstimateGateway(t, nil)
		gwSvc.userGroupRateResolver = newUserGroupRateResolver(&userGroupRateResolverRepoStub{rate: &override}, nil, time.Minute, nil, "service.test")
		billingSvc := NewBillingService(gwSvc.cfg, newTestPricingServiceForRateRules(t))
		oaSvc := &OpenAIGatewayService{
			cfg:                   gwSvc.cfg,
			billingService:        billingSvc,
			userGroupRateResolver: gwSvc.userGroupRateResolver,
		}

		keyWithRule := setupGroup([]GroupModelRateRule{
			{Models: []string{"gpt-5.4"}, Mode: GroupModelRateModeFixed, Multiplier: 1.0},
		})
		keyNoRule := setupGroup(nil)
		oaWithRule, oaOK := oaSvc.EstimateInflightReservation(ctx, keyWithRule, InflightEstimateRequest{
			Model: "gpt-5.4-high", BodyBytes: 4000, MaxTokens: 1000,
		})
		oaNoRule, oaNoRuleOK := oaSvc.EstimateInflightReservation(ctx, keyNoRule, InflightEstimateRequest{
			Model: "gpt-5.4-high", BodyBytes: 4000, MaxTokens: 1000,
		})
		require.True(t, oaOK)
		require.True(t, oaNoRuleOK)
		require.InDelta(t, oaNoRule/0.15, oaWithRule, 1e-12)
	})
}

func TestProfitControl_ModelRateRules(t *testing.T) {
	t.Run("OpenAI profit control gate applies requested model rule multiplier", func(t *testing.T) {
		group := &Group{
			ID:                   31,
			Name:                 "group-alpha",
			Platform:             PlatformOpenAI,
			Status:               StatusActive,
			Hydrated:             true,
			RateMultiplier:       0.2,
			ProfitControlEnabled: true,
			ProfitMinMargin:      0.25,
			ProfitSafetyBuffer:   0.05,
			ModelRateRules: []GroupModelRateRule{
				{Models: []string{"gpt-5.4"}, Mode: GroupModelRateModeFixed, Multiplier: 1.0},
			},
		}
		svc := &OpenAIGatewayService{
			schedulerSnapshot: &SchedulerSnapshotService{
				groupRepo: &profitGroupRepoStubForRateRules{groups: map[int64]*Group{group.ID: group}},
			},
		}
		ctx := context.WithValue(context.Background(), ctxkey.Group, group)
		ctx = withProfitControlRequestedModel(ctx, "gpt-5.4-high")

		gate := svc.resolveOpenAIProfitControlGate(ctx, &group.ID)
		require.NotNil(t, gate)
		require.Equal(t, "gpt-5.4-high", gate.model)
		// threshold = D(1.0) * (1 - 0.25 - 0.05) = 0.70.
		require.InDelta(t, 0.70, gate.threshold, 1e-12)
	})

	t.Run("OpenAI composite billing group applies its model rate rule on member scheduled group", func(t *testing.T) {
		billingGroup := &Group{
			ID:             32,
			Name:           "group-composite",
			Platform:       PlatformComposite,
			Status:         StatusActive,
			Hydrated:       true,
			RateMultiplier: 0.2,
			ModelRateRules: []GroupModelRateRule{
				{Models: []string{"gpt-5.4"}, Mode: GroupModelRateModeFixed, Multiplier: 1.0},
			},
		}
		memberGroup := &Group{
			ID:                   33,
			Name:                 "group-member",
			Platform:             PlatformOpenAI,
			Status:               StatusActive,
			Hydrated:             true,
			RateMultiplier:       0.5,
			ProfitControlEnabled: true,
			ProfitMinMargin:      0.20,
			ProfitSafetyBuffer:   0.00,
		}
		svc := &OpenAIGatewayService{
			schedulerSnapshot: &SchedulerSnapshotService{
				groupRepo: &profitGroupRepoStubForRateRules{groups: map[int64]*Group{memberGroup.ID: memberGroup}},
			},
		}
		ctx := context.WithValue(context.Background(), ctxkey.Group, billingGroup)
		ctx = withProfitControlRequestedModel(ctx, "gpt-5.4")

		gate := svc.resolveOpenAIProfitControlGate(ctx, &memberGroup.ID)
		require.NotNil(t, gate)
		require.Equal(t, memberGroup.ID, gate.groupID)
		require.Equal(t, "gpt-5.4", gate.model)
		// D resolves against billingGroup rule (1.0) instead of billingGroup default (0.2).
		require.InDelta(t, 0.80, gate.threshold, 1e-12)
	})

	t.Run("Gateway profit control refreshes same-group gate when requestedModel becomes known", func(t *testing.T) {
		group := &Group{
			ID:                   34,
			Name:                 "group-alpha",
			Platform:             PlatformAnthropic,
			Status:               StatusActive,
			Hydrated:             true,
			RateMultiplier:       0.2,
			ProfitControlEnabled: true,
			ProfitMinMargin:      0.20,
			ProfitSafetyBuffer:   0.00,
			ModelRateRules: []GroupModelRateRule{
				{Models: []string{"claude-alpha-*"}, Mode: GroupModelRateModeFixed, Multiplier: 1.0},
			},
		}
		svc := &GatewayService{
			schedulerSnapshot: &SchedulerSnapshotService{
				groupRepo: &profitGroupRepoStubForRateRules{groups: map[int64]*Group{group.ID: group}},
			},
		}

		// Pass 1: gate installed before model extraction -> threshold uses baseRate 0.2 => 0.16.
		ctx := gatewayProfitTestContext(group)
		ctx = svc.withGatewayProfitControlGate(ctx, &group.ID)
		gate1 := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
		require.NotNil(t, gate1)
		require.Empty(t, gate1.model)
		require.InDelta(t, 0.16, gate1.threshold, 1e-12)
		account050Rate := 0.50
		vetoed, _ := openAIProfitControlVetoReason(ctx, &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, RateMultiplier: &account050Rate})
		require.True(t, vetoed, "0.50 > 0.16 must be vetoed before model rule applies")

		// Pass 2: requestedModel extracted -> same group upgrades gate to rule 1.0 => threshold 0.80.
		ctx = withProfitControlRequestedModel(ctx, "claude-alpha-pro")
		ctx = svc.withGatewayProfitControlGate(ctx, &group.ID)
		gate2 := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
		require.NotNil(t, gate2)
		require.Equal(t, "claude-alpha-pro", gate2.model)
		require.InDelta(t, 0.80, gate2.threshold, 1e-12)
		vetoed, _ = openAIProfitControlVetoReason(ctx, &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, RateMultiplier: &account050Rate})
		require.False(t, vetoed, "0.50 <= 0.80 must pass after model rule upgrade")

		account085Rate := 0.85
		vetoed, _ = openAIProfitControlVetoReason(ctx, &Account{ID: 2, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, RateMultiplier: &account085Rate})
		require.True(t, vetoed, "0.85 > 0.80 must still be vetoed")
	})
}

func TestAPIKeyAuthSnapshot_ModelRateRulesRoundtripAndVersion(t *testing.T) {
	require.GreaterOrEqual(t, apiKeyAuthSnapshotVersion, 30, "model_rate_rules 进入快照时升到 v30，之后只增不减")

	apiKey := profitAuthTestAPIKey()
	apiKey.Group.Name = "group-alpha"
	apiKey.Group.ModelRateRules = []GroupModelRateRule{
		{Models: []string{"model-alpha-*"}, Mode: GroupModelRateModeFixed, Multiplier: 1.5},
		{Models: []string{"*-beta"}, Mode: GroupModelRateModeScale, Multiplier: 2.0},
	}

	svc := &APIKeyService{}
	snap := svc.snapshotFromAPIKey(context.Background(), apiKey)
	require.NotNil(t, snap)
	require.NotNil(t, snap.Group)
	require.Equal(t, apiKey.Group.ModelRateRules, snap.Group.ModelRateRules)

	raw, err := json.Marshal(&APIKeyAuthCacheEntry{Snapshot: snap})
	require.NoError(t, err)
	var decoded APIKeyAuthCacheEntry
	require.NoError(t, json.Unmarshal(raw, &decoded))

	restored, found, err := svc.applyAuthCacheEntry("sk-test", &decoded)
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, restored.Group)
	require.Equal(t, apiKey.Group.ModelRateRules, restored.Group.ModelRateRules)

	// Ensure stale pre-v30 cache entries are evicted on decode.
	decoded.Snapshot.Version = apiKeyAuthSnapshotVersion - 1
	restoredOld, foundOld, errOld := svc.applyAuthCacheEntry("sk-test", &decoded)
	require.NoError(t, errOld)
	require.False(t, foundOld)
	require.Nil(t, restoredOld)
}

func TestAdminService_ModelRateRulesCRUDAndDuplicate(t *testing.T) {
	t.Run("CreateGroup normalizes rules and rejects invalid rules", func(t *testing.T) {
		repo := &groupRepoStubForAdmin{}
		svc := &adminServiceImpl{groupRepo: repo}

		created, err := svc.CreateGroup(context.Background(), &CreateGroupInput{
			Name:           "group-alpha",
			Platform:       PlatformOpenAI,
			RateMultiplier: 0.5,
			ModelRateRules: []GroupModelRateRule{
				{Models: []string{"  Model-Alpha-*  ", "claude-alpha-4.5"}, Mode: " FIXED ", Multiplier: 1.0},
			},
		})
		require.NoError(t, err)
		require.Equal(t, []GroupModelRateRule{
			{Models: []string{"model-alpha-*", "claude-alpha-4-5"}, Mode: GroupModelRateModeFixed, Multiplier: 1.0},
		}, created.ModelRateRules)

		_, err = svc.CreateGroup(context.Background(), &CreateGroupInput{
			Name:           "group-invalid",
			Platform:       PlatformOpenAI,
			RateMultiplier: 1.0,
			ModelRateRules: []GroupModelRateRule{
				{Models: []string{"*"}, Mode: GroupModelRateModeFixed, Multiplier: 1.0},
			},
		})
		require.Error(t, err)
	})

	t.Run("UpdateGroup supports tri-state semantics and validates replacements", func(t *testing.T) {
		initial := []GroupModelRateRule{
			{Models: []string{"model-alpha"}, Mode: GroupModelRateModeFixed, Multiplier: 1.2},
		}
		makeRepo := func() (*groupRepoStubForAdmin, *adminServiceImpl, *Group) {
			existing := &Group{
				ID:             51,
				Name:           "group-alpha",
				Platform:       PlatformOpenAI,
				RateMultiplier: 0.5,
				Status:         StatusActive,
				ModelRateRules: CloneGroupModelRateRules(initial),
			}
			repo := &groupRepoStubForAdmin{getByID: existing}
			return repo, &adminServiceImpl{groupRepo: repo}, existing
		}

		// nil preserves existing
		repo, svc, existing := makeRepo()
		_, err := svc.UpdateGroup(context.Background(), existing.ID, &UpdateGroupInput{})
		require.NoError(t, err)
		require.Equal(t, initial, repo.updated.ModelRateRules)

		// empty slice clears
		repo, svc, existing = makeRepo()
		empty := []GroupModelRateRule{}
		_, err = svc.UpdateGroup(context.Background(), existing.ID, &UpdateGroupInput{ModelRateRules: &empty})
		require.NoError(t, err)
		require.Empty(t, repo.updated.ModelRateRules)

		// non-empty replaces and normalizes
		repo, svc, existing = makeRepo()
		replacement := []GroupModelRateRule{{Models: []string{" Claude-4.5-Sonnet ", "*-BETA"}, Mode: " SCALE ", Multiplier: 2.0}}
		_, err = svc.UpdateGroup(context.Background(), existing.ID, &UpdateGroupInput{ModelRateRules: &replacement})
		require.NoError(t, err)
		require.Equal(t, []GroupModelRateRule{
			{Models: []string{"claude-4-5-sonnet", "*-beta"}, Mode: GroupModelRateModeScale, Multiplier: 2.0},
		}, repo.updated.ModelRateRules)

		// invalid replacement errors and does not update
		repo, svc, existing = makeRepo()
		bad := []GroupModelRateRule{{Models: []string{"model-alpha"}, Mode: "invalid", Multiplier: 1}}
		_, err = svc.UpdateGroup(context.Background(), existing.ID, &UpdateGroupInput{ModelRateRules: &bad})
		require.Error(t, err)
		require.Nil(t, repo.updated)
	})

	t.Run("DuplicateGroup deep-copies ModelRateRules", func(t *testing.T) {
		source := &Group{
			ID:       61,
			Name:     "group-alpha",
			Platform: PlatformOpenAI,
			Status:   StatusActive,
			ModelRateRules: []GroupModelRateRule{
				{Models: []string{"model-alpha-*"}, Mode: GroupModelRateModeFixed, Multiplier: 1.5},
			},
		}
		repo := newDuplicateGroupRepoStub(source)
		svc := &adminServiceImpl{groupRepo: repo, groupDuplicateRepo: repo}

		dup, err := svc.DuplicateGroup(context.Background(), source.ID, "admin:1", "dup-rules-key")
		require.NoError(t, err)
		require.Equal(t, source.ModelRateRules, dup.ModelRateRules)

		// Mutate duplicate and confirm source remains unchanged.
		dup.ModelRateRules[0].Models[0] = "mutated-model"
		dup.ModelRateRules[0].Multiplier = 9.9
		require.Equal(t, "model-alpha-*", source.ModelRateRules[0].Models[0])
		require.Equal(t, 1.5, source.ModelRateRules[0].Multiplier)
	})
}

// calculateOpenAIRecordUsageCost supplies a uniform multiplier wrapper for //go:build unit billing tests.
func (s *OpenAIGatewayService) calculateOpenAIRecordUsageCost(
	ctx context.Context,
	result *OpenAIForwardResult,
	apiKey *APIKey,
	billingModels []string,
	multiplier float64,
	imageMultiplier float64,
	videoMultiplier float64,
	webSearchMultiplier float64,
	tokens UsageTokens,
	serviceTier string,
	longContextBillingGate *bool,
	modelLongContextExempt bool,
	pricingAt time.Time,
) (*CostBreakdown, error) {
	cost, _, err := s.calculateOpenAIRecordUsageCostResolved(
		ctx,
		result,
		apiKey,
		billingModels,
		func(string) (float64, float64, float64, float64) {
			return multiplier, imageMultiplier, videoMultiplier, webSearchMultiplier
		},
		tokens,
		serviceTier,
		longContextBillingGate,
		modelLongContextExempt,
		pricingAt,
	)
	return cost, err
}
