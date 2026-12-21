//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ingresssource"
	"github.com/stretchr/testify/require"
)

func TestGatewayRecordUsage_PersistsIngressSourceFromContext(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

	ctx := ingresssource.WithContext(context.Background(), "  Edge.Example.COM ", " Edge-Node-01\r\n")
	err := svc.RecordUsage(ctx, &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "req_gateway_ingress",
			Usage:     ClaudeUsage{InputTokens: 12, OutputTokens: 8},
			Model:     "claude-sonnet-4",
			Duration:  time.Second,
		},
		APIKey:  &APIKey{ID: 101},
		User:    &User{ID: 201},
		Account: &Account{ID: 301},
	})
	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.NotNil(t, usageRepo.lastLog.IngressHost)
	require.Equal(t, "edge.example.com", *usageRepo.lastLog.IngressHost)
	require.NotNil(t, usageRepo.lastLog.IngressNode)
	require.Equal(t, "edge-node-01", *usageRepo.lastLog.IngressNode)

	// Missing headers map to nil (SQL NULL).
	usageRepoAbsent := &openAIRecordUsageLogRepoStub{inserted: true}
	svcAbsent := newGatewayRecordUsageServiceForTest(usageRepoAbsent, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
	err = svcAbsent.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "req_gateway_no_ingress",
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
	require.Nil(t, usageRepoAbsent.lastLog.IngressHost)
	require.Nil(t, usageRepoAbsent.lastLog.IngressNode)
}

func TestOpenAIRecordUsage_PersistsIngressSourceFromContext(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)

	ctx := ingresssource.WithContext(context.Background(), "Gateway.Example.COM", "Direct-Node-1")
	err := svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID: "req_openai_ingress",
			Usage:     OpenAIUsage{InputTokens: 20, OutputTokens: 10},
			Model:     "gpt-5.4",
			Duration:  time.Second,
		},
		APIKey:  &APIKey{ID: 102},
		User:    &User{ID: 202},
		Account: &Account{ID: 302},
	})
	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.NotNil(t, usageRepo.lastLog.IngressHost)
	require.Equal(t, "gateway.example.com", *usageRepo.lastLog.IngressHost)
	require.NotNil(t, usageRepo.lastLog.IngressNode)
	require.Equal(t, "direct-node-1", *usageRepo.lastLog.IngressNode)

	usageRepoAbsent := &openAIRecordUsageLogRepoStub{inserted: true}
	svcAbsent := newOpenAIRecordUsageServiceForTest(usageRepoAbsent, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	err = svcAbsent.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID: "req_openai_no_ingress",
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
	require.Nil(t, usageRepoAbsent.lastLog.IngressHost)
	require.Nil(t, usageRepoAbsent.lastLog.IngressNode)
}
