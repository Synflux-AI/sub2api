//go:build unit

package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

const channelModelPricingImagePricingJSON = `{"pixel_tiers":[{"max_pixels":2621440,"price":0.012,"label":"S"}],"reference_price":0.002,"reference_free_count":1}`

func TestChannelModelPricingImagePricingRoundTrip(t *testing.T) {
	ref := 0.002
	pricing := &service.ChannelModelPricing{
		ID: 11, ChannelID: 7, Platform: service.PlatformVolcengine, Models: []string{"seedream-x"},
		BillingMode: service.BillingModeImage,
		ImagePricing: &service.ChannelImagePricing{
			PixelTiers:         []service.ImagePixelTier{{MaxPixels: 2_621_440, Price: 0.012, Label: "S"}},
			ReferencePrice:     &ref,
			ReferenceFreeCount: 1,
		},
	}

	t.Run("create writes JSON", func(t *testing.T) {
		repo, mock := newChannelModelPricingTimePricingRepo(t)
		mock.ExpectQuery(regexp.QuoteMeta("INSERT INTO channel_model_pricing (")).
			WithArgs(
				int64(7), service.PlatformVolcengine, []byte(`["seedream-x"]`), service.BillingModeImage,
				nil, nil, nil, nil, nil, nil, nil, nil, nil, "{}", nil, nil, nil, nil, channelModelPricingImagePricingJSON,
			).
			WillReturnRows(sqlmock.NewRows([]string{"id", "created_at", "updated_at"}).AddRow(int64(11), time.Time{}, time.Time{}))
		require.NoError(t, repo.CreateModelPricing(context.Background(), pricing))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("update writes JSON", func(t *testing.T) {
		repo, mock := newChannelModelPricingTimePricingRepo(t)
		mock.ExpectExec(`(?s)UPDATE channel_model_pricing.*image_pricing = \$18.*WHERE id = \$19`).
			WithArgs(
				[]byte(`["seedream-x"]`), service.BillingModeImage,
				nil, nil, nil, nil, nil, nil, nil, nil, nil, "{}", nil, nil, nil, nil, service.PlatformVolcengine, channelModelPricingImagePricingJSON, int64(11),
			).
			WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, repo.UpdateModelPricing(context.Background(), pricing))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("list reads JSON and NULL", func(t *testing.T) {
		for _, stored := range []any{channelModelPricingImagePricingJSON, nil} {
			repo, mock := newChannelModelPricingTimePricingRepo(t)
			rows := sqlmock.NewRows(channelModelPricingTimePricingColumns).AddRow(
				int64(11), int64(7), service.PlatformVolcengine, `["seedream-x"]`, service.BillingModeImage,
				nil, nil, nil, nil, nil, nil, nil, nil, nil, "{}", nil, nil, nil, nil, stored,
				time.Time{}, time.Time{},
			)
			mock.ExpectQuery(`(?s)SELECT .*image_pricing.*FROM channel_model_pricing`).WithArgs(int64(7)).WillReturnRows(rows)
			expectEmptyModelPricingIntervals(mock)
			list, err := repo.ListModelPricing(context.Background(), 7)
			require.NoError(t, err)
			require.Len(t, list, 1)
			if stored == nil {
				require.Nil(t, list[0].ImagePricing)
				continue
			}
			require.Equal(t, pricing.ImagePricing, list[0].ImagePricing)
		}
	})
}
