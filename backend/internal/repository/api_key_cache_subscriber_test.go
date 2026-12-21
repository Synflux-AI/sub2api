package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyCacheSubscriber_BlocksUntilContextCancellation(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer func() { _ = client.Close() }()
	cache := NewAPIKeyCache(client)
	ctx, cancel := context.WithCancel(context.Background())
	received := make(chan string, 1)
	returned := make(chan error, 1)
	go func() {
		returned <- cache.SubscribeAuthCacheInvalidation(ctx, func(value string) { received <- value })
	}()

	var value string
	require.Eventually(t, func() bool {
		require.NoError(t, client.Publish(context.Background(), authCacheInvalidateChannel, "hash").Err())
		select {
		case value = <-received:
			return true
		default:
			return false
		}
	}, time.Second, 10*time.Millisecond)
	require.Equal(t, "hash", value)
	select {
	case err := <-returned:
		t.Fatalf("subscriber returned while connection was active: %v", err)
	default:
	}
	cancel()
	select {
	case err := <-returned:
		require.True(t, errors.Is(err, context.Canceled))
	case <-time.After(time.Second):
		t.Fatal("subscriber did not stop after context cancellation")
	}
}

func TestAuthCacheGenerationRejectsLateWriter(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer func() { _ = client.Close() }()
	ctx := context.Background()
	reader, writer := &apiKeyCache{rdb: client}, &apiKeyCache{rdb: client}
	before, err := reader.AuthCacheGeneration(ctx, "abcd")
	require.NoError(t, err)
	require.NoError(t, writer.DeleteAuthCache(ctx, "abcd"))
	entry := &service.APIKeyAuthCacheEntry{Snapshot: &service.APIKeyAuthSnapshot{Status: service.StatusActive}}
	stored, err := reader.SetAuthCacheIfCurrent(ctx, "abcd", entry, time.Minute, before)
	require.NoError(t, err)
	require.False(t, stored)
	_, err = reader.GetAuthCache(ctx, "abcd")
	require.ErrorIs(t, err, redis.Nil)
	current, err := reader.AuthCacheGeneration(ctx, "abcd")
	require.NoError(t, err)
	entry.Snapshot.Status = "inactive"
	stored, err = reader.SetAuthCacheIfCurrent(ctx, "abcd", entry, time.Minute, current)
	require.NoError(t, err)
	require.True(t, stored)
	cached, err := reader.GetAuthCache(ctx, "abcd")
	require.NoError(t, err)
	require.Equal(t, "inactive", cached.Snapshot.Status)
}
