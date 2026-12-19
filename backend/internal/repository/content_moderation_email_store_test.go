package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestModerationEmailStore_RedisAggregationAndAtomicPop(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	store, ok := NewContentModerationHashCache(client).(service.ContentModerationEmailStore)
	require.True(t, ok)
	ctx := context.Background()
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	req := service.ModerationEmailAcquireInput{
		BucketID: "42:content_moderation.violation_notice:sexual", UserID: 42, UserEmail: "user@example.com",
		Event: service.NotificationEmailEventContentModerationViolation, CategoryKey: "sexual", DayKey: "20261219",
		Now: base, WindowMinutes: 30, DailyLimit: 3, KeyLabel: "key-a", LatestCategory: "sexual/minors",
		LatestScore: 0.95, LatestModel: "gpt-5", LatestGroupName: "default", LatestAction: service.ContentModerationActionBlock,
		LatestMode: service.ContentModerationModePreBlock, LatestAPIKeyID: 10, LatestAPIKeyName: "key-a", ViolationCount: 1,
	}
	dec, err := store.AcquireOrAccumulateModerationEmail(ctx, req)
	require.NoError(t, err)
	require.Equal(t, service.ModerationEmailDecisionSendNow, dec)

	for i, keyName := range []string{"key-b", "key-b", "key-c", "key-d", "key-e", "key-f", "key-g"} {
		in := req
		in.Now, in.KeyLabel, in.LatestAPIKeyName, in.ViolationCount = base.Add(time.Duration(i+1)*time.Minute), keyName, keyName, i+2
		dec, err = store.AcquireOrAccumulateModerationEmail(ctx, in)
		require.NoError(t, err)
		require.Equal(t, service.ModerationEmailDecisionAggregated, dec)
	}

	early, err := store.PopDueModerationEmailDigests(ctx, base.Add(29*time.Minute), 10)
	require.NoError(t, err)
	require.Empty(t, early)

	// Hit arriving in [due_at, next_scan] gap must accumulate into pending bucket instead of overwriting it.
	gapHit := req
	gapHit.Now = base.Add(30*time.Minute + 5*time.Second)
	gapHit.KeyLabel = "key-gap"
	dec, err = store.AcquireOrAccumulateModerationEmail(ctx, gapHit)
	require.NoError(t, err)
	require.Equal(t, service.ModerationEmailDecisionAggregated, dec)

	var wg sync.WaitGroup
	var mu sync.Mutex
	var popped []service.ModerationEmailDigestBucket
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			items, popErr := store.PopDueModerationEmailDigests(ctx, base.Add(30*time.Minute+10*time.Second), 10)
			require.NoError(t, popErr)
			mu.Lock()
			popped = append(popped, items...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	require.Len(t, popped, 1)
	require.Equal(t, 8, popped[0].SuppressedCount)
	require.Equal(t, []string{"key-b", "key-c", "key-d", "key-e", "key-f"}, popped[0].KeyLabels)

	for _, want := range []bool{true, true, false} {
		ok, qErr := store.ConsumeModerationEmailDailyQuota(ctx, 42, "20261219", 3)
		require.NoError(t, qErr)
		require.Equal(t, want, ok)
	}

	nilStore, ok := NewContentModerationHashCache(nil).(service.ContentModerationEmailStore)
	require.True(t, ok)
	_, err = nilStore.ConsumeModerationEmailDailyQuota(ctx, 42, "20261219", 3)
	require.ErrorIs(t, err, service.ErrModerationEmailStoreUnavailable)
}
