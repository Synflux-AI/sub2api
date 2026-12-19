package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestUserUsageList_NeverExposesModerationSummaryFieldsOrFilters(t *testing.T) {
	status := service.ModerationUsageStatusErrorBypass
	score := 0.47
	category := "harassment"
	tokens := 640
	modErr := "context deadline exceeded"
	repo := &userUsageRepoCapture{
		listRows: []service.UsageLog{
			{
				ID:                        101,
				UserID:                    42,
				APIKeyID:                  7,
				AccountID:                 9,
				RequestID:                 "req-user-boundary",
				Model:                     "gpt-5.4",
				RequestedModel:            "gpt-5.4",
				InputTokens:               100,
				OutputTokens:              50,
				ModerationStatus:          &status,
				ModerationHighestScore:    &score,
				ModerationHighestCategory: &category,
				ModerationInputTokens:     &tokens,
				ModerationError:           &modErr,
			},
		},
	}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(
		http.MethodGet,
		"/usage?moderation_status=passed&moderation_score_min=0.3&moderation_score_max=0.8",
		nil,
	)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	// 普通用户侧绝不接受或透传风控筛选条件，防止通过区间二分试探阈值。
	require.Empty(t, repo.listFilters.ModerationStatus)
	require.Nil(t, repo.listFilters.ModerationScoreMin)
	require.Nil(t, repo.listFilters.ModerationScoreMax)

	// 普通用户侧响应 JSON 严禁包含任何风控摘要字段。
	raw := rec.Body.String()
	for _, forbidden := range []string{
		"moderation_status",
		"moderation_highest_score",
		"moderation_highest_category",
		"moderation_input_tokens",
		"moderation_error",
	} {
		require.NotContains(t, raw, forbidden, "regular user usage response must never leak %s", forbidden)
	}
}

func TestUsageRecordContext_PreservesModerationSummary(t *testing.T) {
	score := 0.31
	category := "violence"
	tokens := 256
	parent := service.WithUsageModerationSummary(context.Background(), &service.UsageModerationSummary{
		Status:          service.ModerationUsageStatusPassed,
		HighestScore:    &score,
		HighestCategory: &category,
		InputTokens:     &tokens,
	})
	copied := usageRecordContext(parent, context.Background())
	summary := service.UsageModerationSummaryFromContext(copied)
	require.NotNil(t, summary)
	require.Equal(t, service.ModerationUsageStatusPassed, summary.Status)
	require.NotNil(t, summary.HighestScore)
	require.InDelta(t, 0.31, *summary.HighestScore, 1e-9)
	require.NotNil(t, summary.HighestCategory)
	require.Equal(t, "violence", *summary.HighestCategory)
	require.NotNil(t, summary.InputTokens)
	require.Equal(t, 256, *summary.InputTokens)
}

type stubLegacyEngine struct {
	decision *securityaudit.LegacyDecision
}

func (s *stubLegacyEngine) Check(context.Context, securityaudit.Request) (*securityaudit.LegacyDecision, error) {
	return s.decision, nil
}

func TestRunSecurityAudit_AttachesAndClearsModerationSummaryOnContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	score := 0.27
	category := "hate"
	tokens := 180
	coord := securityaudit.NewCoordinator(&stubLegacyEngine{
		decision: &securityaudit.LegacyDecision{
			Allowed: true,
			Action:  service.ContentModerationActionAllow,
			UsageSummary: &service.UsageModerationSummary{
				Status:          service.ModerationUsageStatusPassed,
				HighestScore:    &score,
				HighestCategory: &category,
				InputTokens:     &tokens,
			},
		},
	}, nil)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set(securityAuditWSTurnContextKey, 1)

	body, _ := json.Marshal(map[string]any{"model": "gpt-5.4", "input": "turn 1"})
	dec := runSecurityAudit(c, nil, coord, nil, nil, middleware2.AuthSubject{UserID: 7}, service.ContentModerationProtocolOpenAIResponses, "gpt-5.4", body, "first_turn")
	require.NotNil(t, dec)
	require.True(t, dec.AllowNextStage)

	got := service.UsageModerationSummaryFromContext(c.Request.Context())
	require.NotNil(t, got)
	require.Equal(t, service.ModerationUsageStatusPassed, got.Status)
	require.InDelta(t, 0.27, *got.HighestScore, 1e-9)
	require.Equal(t, "hate", *got.HighestCategory)
	require.Equal(t, 180, *got.InputTokens)

	// Subsequent WS turn where moderation is skipped must clear previous turn's summary.
	coordSkip := securityaudit.NewCoordinator(&stubLegacyEngine{
		decision: &securityaudit.LegacyDecision{Allowed: true, Action: service.ContentModerationActionAllow},
	}, nil)
	c.Set(securityAuditWSTurnContextKey, 2)
	body2, _ := json.Marshal(map[string]any{"model": "gpt-5.4", "input": "turn 2"})
	dec2 := runSecurityAudit(c, nil, coordSkip, nil, nil, middleware2.AuthSubject{UserID: 7}, service.ContentModerationProtocolOpenAIResponses, "gpt-5.4", body2, "subsequent_turn")
	require.NotNil(t, dec2)
	require.True(t, dec2.AllowNextStage)
	require.Nil(t, service.UsageModerationSummaryFromContext(c.Request.Context()))
}
