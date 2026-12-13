//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Seedream 使用记录必须能通过 usage_logs 的真实库约束：image_size 只能是 1K/2K/4K/mixed 且为 VARCHAR(10)，
// 管理员自定义的档位名称（含默认的 "<=Npx"）只能进 image_size_breakdown。写入失败会造成已扣费却无使用记录。
func TestUsageLogRepository_SeedreamImageRowSatisfiesConstraints(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	repo := newUsageLogRepositoryWithSQL(client, tx)

	user := mustCreateUser(t, client, &service.User{Email: "seedream@example.com"})
	apiKey := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "sk-seedream-it", Name: "k"})
	account := mustCreateAccount(t, client, &service.Account{Name: "acc-seedream"})

	cases := []struct {
		name    string
		outputs []service.SeedreamOutputImage
		layer   bool
		labels  map[string]int
	}{
		{"custom label", []service.SeedreamOutputImage{{Width: 1536, Height: 1536}}, false, map[string]int{"1.5K": 1}},
		{"default long label", []service.SeedreamOutputImage{{Width: 2816, Height: 1584}}, false, map[string]int{"<=16777216px": 1}},
		{"layer", []service.SeedreamOutputImage{{Width: 1254, Height: 836, Layer: true}, {Width: 1237, Height: 847, Layer: true}}, true, map[string]int{"layer:L": 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			size := service.SeedreamUsageImageSize(tc.outputs)
			usage := &service.SeedreamUsage{ReferenceCount: 1, Layer: tc.layer, Outputs: tc.outputs}
			refs := usage.ReferenceCount
			billingMode := string(service.BillingModeImage)
			log := &service.UsageLog{
				UserID:              user.ID,
				APIKeyID:            apiKey.ID,
				AccountID:           account.ID,
				RequestID:           uuid.New().String(),
				Model:               "seedream-public",
				ImageCount:          len(tc.outputs),
				ImageSize:           &size,
				ImageSizeBreakdown:  tc.labels,
				ImageReferenceCount: &refs,
				BillingMode:         &billingMode,
				TotalCost:           0.02,
				ActualCost:          0.02,
			}
			if tc.layer {
				mode := service.ImageModeLayer
				log.ImageMode = &mode
			}
			_, err := repo.Create(ctx, log)
			require.NoError(t, err)
			require.NotZero(t, log.ID)

			got, err := repo.GetByID(ctx, log.ID)
			require.NoError(t, err)
			require.Equal(t, size, *got.ImageSize)
			require.Equal(t, tc.labels, got.ImageSizeBreakdown)
			require.Equal(t, 1, *got.ImageReferenceCount)
		})
	}
}
