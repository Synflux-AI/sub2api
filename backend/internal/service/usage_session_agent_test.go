//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGatewayRecordUsage_PersistsAgentIDFromContext(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

	ctx := WithClientAgentID(context.Background(), "  cc-agent-gw  ")
	err := svc.RecordUsage(ctx, &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "req_gateway_agent",
			Usage:     ClaudeUsage{InputTokens: 12, OutputTokens: 8},
			Model:     "claude-sonnet-4",
			Duration:  time.Second,
		},
		APIKey:    &APIKey{ID: 101},
		User:      &User{ID: 201},
		Account:   &Account{ID: 301},
		SessionID: "sess-gw-1",
	})
	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.NotNil(t, usageRepo.lastLog.SessionID)
	require.Equal(t, "sess-gw-1", *usageRepo.lastLog.SessionID)
	require.NotNil(t, usageRepo.lastLog.AgentID)
	require.Equal(t, "cc-agent-gw", *usageRepo.lastLog.AgentID)

	usageRepoAbsent := &openAIRecordUsageLogRepoStub{inserted: true}
	svcAbsent := newGatewayRecordUsageServiceForTest(usageRepoAbsent, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
	err = svcAbsent.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "req_gateway_no_agent",
			Usage:     ClaudeUsage{InputTokens: 5, OutputTokens: 4},
			Model:     "claude-sonnet-4",
			Duration:  time.Second,
		},
		APIKey:  &APIKey{ID: 101},
		User:    &User{ID: 201},
		Account: &Account{ID: 301},
	})
	require.NoError(t, err)
	require.NotNil(t, usageRepoAbsent.lastLog)
	require.Nil(t, usageRepoAbsent.lastLog.AgentID)
}

func TestOpenAIRecordUsage_PersistsAgentIDFromContext(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)

	ctx := WithClientAgentID(context.Background(), "codex-thread-oai")
	err := svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID: "req_openai_agent",
			Usage:     OpenAIUsage{InputTokens: 20, OutputTokens: 10},
			Model:     "gpt-5.4",
			Duration:  time.Second,
		},
		APIKey:    &APIKey{ID: 102},
		User:      &User{ID: 202},
		Account:   &Account{ID: 302},
		SessionID: "pck-oai-1",
	})
	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.NotNil(t, usageRepo.lastLog.SessionID)
	require.Equal(t, "pck-oai-1", *usageRepo.lastLog.SessionID)
	require.NotNil(t, usageRepo.lastLog.AgentID)
	require.Equal(t, "codex-thread-oai", *usageRepo.lastLog.AgentID)

	usageRepoAbsent := &openAIRecordUsageLogRepoStub{inserted: true}
	svcAbsent := newOpenAIRecordUsageServiceForTest(usageRepoAbsent, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	err = svcAbsent.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID: "req_openai_no_agent",
			Usage:     OpenAIUsage{InputTokens: 20, OutputTokens: 10},
			Model:     "gpt-5.4",
			Duration:  time.Second,
		},
		APIKey:  &APIKey{ID: 102},
		User:    &User{ID: 202},
		Account: &Account{ID: 302},
	})
	require.NoError(t, err)
	require.NotNil(t, usageRepoAbsent.lastLog)
	require.Nil(t, usageRepoAbsent.lastLog.AgentID)
}
