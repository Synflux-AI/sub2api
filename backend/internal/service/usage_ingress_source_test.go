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

type videoIngressAPIKeyRepoStub struct{ APIKeyRepository }

func (videoIngressAPIKeyRepoStub) GetByID(_ context.Context, id int64) (*APIKey, error) {
	return &APIKey{ID: id, Group: &Group{ID: 3, RateMultiplier: 1}}, nil
}

type videoIngressUserRepoStub struct{ openAIRecordUsageUserRepoStub }

func (*videoIngressUserRepoStub) GetByID(_ context.Context, id int64) (*User, error) {
	return &User{ID: id}, nil
}

type videoIngressAccountRepoStub struct{ AccountRepository }

func (videoIngressAccountRepoStub) GetByID(_ context.Context, id int64) (*Account, error) {
	return &Account{ID: id}, nil
}

// 视频任务在后台结算，ctx 不带原请求的入口来源：从创建时的快照恢复；旧任务没有该字段时仍为 NULL。
func TestVideoTaskSettlementRecordUsage_RestoresIngressSourceFromSnapshot(t *testing.T) {
	record := func(snapshot map[string]any) *UsageLog {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		gateway := newOpenAIRecordUsageServiceForTest(usageRepo, &videoIngressUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
		gateway.accountRepo = videoIngressAccountRepoStub{}
		svc := NewVideoTaskSettlementService(gateway, NewMemoryVideoTaskRepository(), &APIKeyService{apiKeyRepo: videoIngressAPIKeyRepoStub{}}, DefaultVideoTaskSettlementConfig())
		task := &VideoTask{
			Provider: VideoTaskProviderSeedance, TaskKey: "seedance:t1", UserID: 1, APIKeyID: 2, GroupID: 3, AccountID: 4,
			Model: "video-model", BillingModel: "video-model", BillingMode: VideoTaskBillingModePerSecond,
			RequestedResolution: "720p", RequestedDurationSeconds: 5, CreatedAt: time.Now(), RequestSnapshot: snapshot,
		}
		require.NoError(t, svc.recordUsage(context.Background(), task, &CostBreakdown{TotalCost: 0.5, ActualCost: 0.5}))
		require.NotNil(t, usageRepo.lastLog)
		return usageRepo.lastLog
	}

	restored := record(map[string]any{"ingress_host": "edge.example.com", "ingress_node": "edge-node-01", "agent_id": "agent-video-1"})
	require.NotNil(t, restored.IngressHost)
	require.Equal(t, "edge.example.com", *restored.IngressHost)
	require.NotNil(t, restored.IngressNode)
	require.Equal(t, "edge-node-01", *restored.IngressNode)
	require.NotNil(t, restored.AgentID)
	require.Equal(t, "agent-video-1", *restored.AgentID)

	legacy := record(map[string]any{"ip": "203.0.113.1"})
	require.Nil(t, legacy.IngressHost)
	require.Nil(t, legacy.IngressNode)
	require.Nil(t, legacy.AgentID)
}
