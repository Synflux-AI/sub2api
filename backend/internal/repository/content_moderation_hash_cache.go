package repository

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const contentModerationFlaggedHashSetKey = "content_moderation:flagged_hashes"

type contentModerationHashCache struct {
	rdb *redis.Client
}

func NewContentModerationHashCache(rdb *redis.Client) service.ContentModerationHashCache {
	return &contentModerationHashCache{rdb: rdb}
}

const cooldownPrefix = "content_moderation:session:v1:"

func (c *contentModerationHashCache) StartSessionCooldown(ctx context.Context, key string, ttl time.Duration, meta *service.SessionCooldownMetadata) error {
	if c == nil || c.rdb == nil || key == "" || ttl <= 0 {
		return nil
	}
	payload := "1"
	if meta != nil {
		if raw, err := json.Marshal(meta); err == nil {
			payload = string(raw)
		}
	}
	return c.rdb.SetNX(ctx, cooldownPrefix+key, payload, ttl).Err()
}

func (c *contentModerationHashCache) SessionCoolingDown(ctx context.Context, key string) (bool, *service.SessionCooldownMetadata, error) {
	if c == nil || c.rdb == nil || key == "" {
		return false, nil, nil
	}
	raw, err := c.rdb.Get(ctx, cooldownPrefix+key).Result()
	if errors.Is(err, redis.Nil) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "1" || !strings.HasPrefix(trimmed, "{") {
		return true, nil, nil
	}
	var meta service.SessionCooldownMetadata
	if err := json.Unmarshal([]byte(trimmed), &meta); err != nil {
		return true, nil, nil
	}
	return true, &meta, nil
}

func (c *contentModerationHashCache) RecordFlaggedInputHash(ctx context.Context, inputHash string) error {
	inputHash = strings.TrimSpace(inputHash)
	if c == nil || c.rdb == nil || inputHash == "" {
		return nil
	}
	return c.rdb.SAdd(ctx, contentModerationFlaggedHashSetKey, inputHash).Err()
}

func (c *contentModerationHashCache) HasFlaggedInputHash(ctx context.Context, inputHash string) (bool, error) {
	inputHash = strings.TrimSpace(inputHash)
	if c == nil || c.rdb == nil || inputHash == "" {
		return false, nil
	}
	return c.rdb.SIsMember(ctx, contentModerationFlaggedHashSetKey, inputHash).Result()
}

func (c *contentModerationHashCache) DeleteFlaggedInputHash(ctx context.Context, inputHash string) (bool, error) {
	inputHash = strings.TrimSpace(inputHash)
	if c == nil || c.rdb == nil || inputHash == "" {
		return false, nil
	}
	deleted, err := c.rdb.SRem(ctx, contentModerationFlaggedHashSetKey, inputHash).Result()
	if err != nil {
		return false, err
	}
	return deleted > 0, nil
}

func (c *contentModerationHashCache) ClearFlaggedInputHashes(ctx context.Context) (int64, error) {
	if c == nil || c.rdb == nil {
		return 0, nil
	}
	deleted, err := c.rdb.SCard(ctx, contentModerationFlaggedHashSetKey).Result()
	if err != nil {
		return 0, err
	}
	if deleted == 0 {
		return 0, nil
	}
	if err := c.rdb.Del(ctx, contentModerationFlaggedHashSetKey).Err(); err != nil {
		return 0, err
	}
	return deleted, nil
}

func (c *contentModerationHashCache) CountFlaggedInputHashes(ctx context.Context) (int64, error) {
	if c == nil || c.rdb == nil {
		return 0, nil
	}
	return c.rdb.SCard(ctx, contentModerationFlaggedHashSetKey).Result()
}
