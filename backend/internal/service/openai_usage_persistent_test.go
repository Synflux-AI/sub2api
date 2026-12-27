//go:build unit

package service

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	persistentModel = "gpt-6.3-astra"
	modeMessage     = `{"type":"message","role":"developer","content":[{"type":"input_text","text":"<persistent_mode>\nStay on task.\n</persistent_mode>"}]}`
	budgetMessage   = `{"type":"message","role":"developer","content":[{"type":"input_text","text":"<developer_instructions>Budget</developer_instructions>\n\nThe task deadline is 2030-01-02 12:00:00 UTC."}]}`
	userMessage     = `{"type":"message","role":"user","content":"hello"}`
	reminderMessage = `{"type":"message","role":"developer","content":[{"type":"input_text","text":"<current_time_reminder>It is 2030-01-01 12:00:00 UTC.</current_time_reminder>"}]}`
	nativeInput     = modeMessage + `,` + budgetMessage + `,` + userMessage + `,` + reminderMessage
	disabledUpdate  = `{"type":"configuration_update","reasoning":{"effort":"disabled"}}`
	lowUpdate       = `{"type":"configuration_update","reasoning":{"effort":"low"}}`
)

func TestUsageRequestedReasoningEffortPersistent(t *testing.T) {
	for _, test := range []struct{ name, reasoning, input, want string }{
		{"explicit", `{"effort":"persistent"}`, "", "persistent"},
		{"explicit update", `{"effort":"low"}`, `{"type":"configuration_update","reasoning":{"effort":"persistent"}}`, "persistent"},
		{"deadline", `{"experimental":{"persistent":{"deadline":"24h"}}}`, "", "persistent"},
		{"invalid deadline", `{"experimental":{"persistent":{"deadline":"oops"}}}`, "", ""},
		{"empty object", `{"experimental":{"persistent":{}}}`, "", ""},
		{"native", `{"effort":"disabled"}`, nativeInput, "persistent"},
		{"switch on", `{"effort":"low"}`, lowUpdate + `,` + nativeInput + `,` + disabledUpdate, "persistent"},
		{"same mode", `{"effort":"low"}`, nativeInput + `,` + disabledUpdate + `,` + budgetMessage + `,` + userMessage + `,` + reminderMessage, "persistent"},
		{"switch off", `{"effort":"disabled"}`, nativeInput + `,` + disabledUpdate + `,` + lowUpdate, "low"},
		{"override explicit", `{"effort":"persistent"}`, lowUpdate, "low"},
		{"partial update", `{"effort":"high"}`, nativeInput + `,` + disabledUpdate + `,{"type":"configuration_update","text":{}}`, "persistent"},
		{"invalid update", `{"effort":"disabled"}`, nativeInput + `,{"type":"configuration_update","reasoning":{"effort":42}}`, ""},
		{"unknown", `{"effort":"future"}`, nativeInput, ""},
		{"missing", `{}`, nativeInput, ""},
		{"empty", `{"effort":""}`, nativeInput, ""},
		{"ordinary", `{"effort":"max"}`, nativeInput, "max"},
		{"weak signals", `{"effort":"disabled","context":"all_turns"}`, userMessage, ""},
		{"history", `{"effort":"disabled"}`, nativeInput + `,` + userMessage, ""},
		{"stale budget", `{"effort":"disabled"}`, nativeInput + `,` + userMessage + `,` + reminderMessage, ""},
		{"tool continuation", `{"effort":"disabled"}`, nativeInput + `,{"type":"function_call_output"},` + reminderMessage, "persistent"},
		{"old mode", `{"effort":"disabled"}`, nativeInput + `,` + lowUpdate + `,` + disabledUpdate, ""},
		{"user content", `{"effort":"disabled"}`, strings.Replace(nativeInput, "developer", "user", 1), ""},
		{"quoted", `{"effort":"disabled"}`, strings.Replace(nativeInput, "<persistent_mode>", "Example: <persistent_mode>", 1), ""},
		{"revoked", `{"effort":"disabled"}`, strings.Replace(nativeInput, "Stay on task.", "The previously provided persistent-mode instructions no longer apply.", 1), ""},
		{"no budget", `{"effort":"disabled"}`, modeMessage + `,` + reminderMessage, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := []byte(`{"type":"response.create","reasoning":` + test.reasoning + `,"input":[` + test.input + `]}`)
			meta := newOpenAIWSPassthroughUsageMeta(persistentModel, body)
			meta.captureRequestedReasoningEffort(body, persistentModel)
			require.Equal(t, test.want, optionalStringValue(meta.requestedReasoningEffort.Load()))
			meta.captureRequestedReasoningEffort([]byte(`{"type":"response.create","model":"other","reasoning":{"effort":"disabled"},"input":[`+nativeInput+`]}`), "other", "other")
			require.Nil(t, meta.requestedReasoningEffort.Load())
		})
	}
}

func TestPersistentUsagePreservesBilling(t *testing.T) {
	body := []byte(`{"model":"gpt-6.3-astra","reasoning":{"effort":"disabled"},"input":[` + nativeInput + `]}`)
	requested := UsageRequestedReasoningEffort(body, persistentModel, CanonicalRequestedReasoningEffort(body))
	require.Equal(t, "persistent", optionalStringValue(requested))
	for _, accountType := range []string{AccountTypeAPIKey, AccountTypeOAuth} {
		t.Run(accountType, func(t *testing.T) {
			repo := &openAIRecordUsageLogRepoStub{inserted: true}
			svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
			svc.resolver = NewModelPricingResolver(nil, svc.billingService)
			price := 0.001
			groupID := int64(77)
			key := &APIKey{ID: 10, GroupID: &groupID, Group: &Group{
				ID: groupID, Platform: PlatformOpenAI, Hydrated: true, Status: StatusActive, RateMultiplier: 1,
				ModelPricing: []ChannelModelPricing{{
					Models: []string{persistentModel}, BillingMode: BillingModeToken,
					InputPrice: &price, OutputPrice: &price,
					ReasoningEffortMultipliers: map[string]float64{"high": 1.5},
				}},
			}}
			forwarded := "high"
			input := &OpenAIRecordUsageInput{
				APIKey: key, User: &User{ID: 20}, Account: &Account{ID: 30, Type: accountType, Platform: PlatformOpenAI},
				Result: &OpenAIForwardResult{
					RequestID: "resp_test", Model: persistentModel, Usage: OpenAIUsage{InputTokens: 100},
					ReasoningEffort: &forwarded, RequestedReasoningEffort: requested,
				},
			}
			require.NoError(t, svc.RecordUsage(context.Background(), input))
			log := repo.lastLog
			require.NotNil(t, log)
			require.Equal(t, requested, log.RequestedReasoningEffort)
			require.Equal(t, &forwarded, log.ReasoningEffort)
			require.InDelta(t, 0.15, log.ActualCost, 1e-12)
			params := &postUsageBillingParams{
				APIKey: key, User: input.User, Account: input.Account,
				Cost: &CostBreakdown{ActualCost: log.ActualCost, TotalCost: log.TotalCost},
			}
			cmd := buildUsageBillingCommand(log.RequestID, log, params)
			require.NotEmpty(t, cmd.RequestFingerprint)
			log.RequestedReasoningEffort = nil
			require.Equal(t, cmd, buildUsageBillingCommand(log.RequestID, log, params))
		})
	}
}
