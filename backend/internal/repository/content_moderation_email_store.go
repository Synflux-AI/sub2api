package repository

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const (
	moderationEmailBucketPrefix = "cm:mail:digest:bucket:"
	moderationEmailDueZSetKey   = "cm:mail:digest:due"
	moderationEmailDailyPrefix  = "cm:mail:day:"
	moderationEmailKeySep       = "\x1f"
	moderationEmailMaxKeyLabels = 5
	moderationEmailDailyTTLSec  = 25 * 3600
)

var moderationEmailAcquireScript = redis.NewScript(`
local bkey, dueKey, dayKey = KEYS[1], KEYS[2], KEYS[3]
local nowU, dueU, bTTL, dLimit, dTTL = tonumber(ARGV[1]), tonumber(ARGV[2]), tonumber(ARGV[3]), tonumber(ARGV[4]), tonumber(ARGV[5])
local bid, uid, email, evt, cat, winM = ARGV[6], ARGV[7], ARGV[8], ARGV[9], ARGV[10], tonumber(ARGV[11])
local kLabel, lCat, lScore, lModel, lGroup = ARGV[12], ARGV[13], ARGV[14], ARGV[15], ARGV[16]
local lAct, lMode, lErr, lKID, lKName, vCnt = ARGV[17], ARGV[18], ARGV[19], ARGV[20], ARGV[21], ARGV[22]
local sep, maxK = ARGV[23], tonumber(ARGV[24])

if winM > 0 and redis.call('EXISTS', bkey) == 1 then
	local curDue = tonumber(redis.call('HGET', bkey, 'due_at') or '0')
	local supCnt = tonumber(redis.call('HGET', bkey, 'suppressed_count') or '0')
	if curDue > nowU or supCnt > 0 then
		redis.call('HINCRBY', bkey, 'suppressed_count', 1)
		redis.call('HSET', bkey, 'user_email', email, 'latest_category', lCat, 'latest_score', lScore,
			'latest_model', lModel, 'latest_group_name', lGroup, 'latest_action', lAct, 'latest_mode', lMode,
			'latest_error', lErr, 'latest_api_key_id', lKID, 'latest_api_key_name', lKName,
			'latest_at', tostring(nowU), 'violation_count', vCnt)
		if kLabel ~= '' then
			local raw, found, cnt = redis.call('HGET', bkey, 'key_labels') or '', false, 0
			for part in string.gmatch(raw, '[^' .. sep .. ']+') do
				cnt = cnt + 1
				if part == kLabel then found = true break end
			end
			if not found and cnt < maxK then
				redis.call('HSET', bkey, 'key_labels', raw == '' and kLabel or (raw .. sep .. kLabel))
			end
		end
		redis.call('ZADD', dueKey, curDue, bid)
		return 0
	end
end
if dLimit > 0 then
	if tonumber(redis.call('GET', dayKey) or '0') >= dLimit then return -1 end
	redis.call('INCR', dayKey)
	redis.call('EXPIRE', dayKey, dTTL)
end
if winM > 0 then
	redis.call('DEL', bkey)
	redis.call('HSET', bkey, 'user_id', uid, 'user_email', email, 'event', evt, 'category_key', cat,
		'window_minutes', tostring(winM), 'due_at', tostring(dueU), 'suppressed_count', '0', 'key_labels', '',
		'latest_category', lCat, 'latest_score', lScore, 'latest_model', lModel, 'latest_group_name', lGroup,
		'latest_action', lAct, 'latest_mode', lMode, 'latest_error', lErr, 'latest_api_key_id', lKID,
		'latest_api_key_name', lKName, 'latest_at', tostring(nowU), 'violation_count', vCnt)
	redis.call('EXPIRE', bkey, bTTL)
	redis.call('ZADD', dueKey, dueU, bid)
end
return 1
`)

var moderationEmailPopDueScript = redis.NewScript(`
local dueKey, nowU, lim, prefix = KEYS[1], tonumber(ARGV[1]), tonumber(ARGV[2]), ARGV[3]
local out = {}
for _, id in ipairs(redis.call('ZRANGEBYSCORE', dueKey, '-inf', nowU, 'LIMIT', 0, lim)) do
	redis.call('ZREM', dueKey, id)
	local bkey = prefix .. id
	local fields = redis.call('HGETALL', bkey)
	redis.call('DEL', bkey)
	if #fields > 0 then table.insert(out, {id, fields}) end
end
return out
`)

var moderationEmailDailyQuotaScript = redis.NewScript(`
local dayKey, dLimit, dTTL = KEYS[1], tonumber(ARGV[1]), tonumber(ARGV[2])
if dLimit <= 0 then return 1 end
if tonumber(redis.call('GET', dayKey) or '0') >= dLimit then return 0 end
redis.call('INCR', dayKey)
redis.call('EXPIRE', dayKey, dTTL)
return 1
`)

func (c *contentModerationHashCache) AcquireOrAccumulateModerationEmail(
	ctx context.Context, req service.ModerationEmailAcquireInput,
) (service.ModerationEmailAcquireDecision, error) {
	if c == nil || c.rdb == nil {
		return service.ModerationEmailDecisionUnavailable, nil
	}
	nowU := req.Now.Unix()
	dueU := nowU + int64(req.WindowMinutes)*60
	bTTL := max(int64(req.WindowMinutes)*60+86400, 3600)
	dailyKey := fmt.Sprintf("%s%d:%s", moderationEmailDailyPrefix, req.UserID, req.DayKey)
	res, err := moderationEmailAcquireScript.Run(ctx, c.rdb,
		[]string{moderationEmailBucketPrefix + req.BucketID, moderationEmailDueZSetKey, dailyKey},
		nowU, dueU, bTTL, req.DailyLimit, moderationEmailDailyTTLSec,
		req.BucketID, strconv.FormatInt(req.UserID, 10), req.UserEmail, req.Event, req.CategoryKey, req.WindowMinutes,
		req.KeyLabel, req.LatestCategory, strconv.FormatFloat(req.LatestScore, 'f', 6, 64),
		req.LatestModel, req.LatestGroupName, req.LatestAction, req.LatestMode, req.LatestError,
		strconv.FormatInt(req.LatestAPIKeyID, 10), req.LatestAPIKeyName, strconv.Itoa(req.ViolationCount),
		moderationEmailKeySep, moderationEmailMaxKeyLabels,
	).Int()
	if err != nil {
		return service.ModerationEmailDecisionUnavailable, err
	}
	switch res {
	case 1:
		return service.ModerationEmailDecisionSendNow, nil
	case 0:
		return service.ModerationEmailDecisionAggregated, nil
	default:
		return service.ModerationEmailDecisionDailyLimited, nil
	}
}

func (c *contentModerationHashCache) PopDueModerationEmailDigests(
	ctx context.Context, now time.Time, limit int,
) ([]service.ModerationEmailDigestBucket, error) {
	if c == nil || c.rdb == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 64
	}
	raw, err := moderationEmailPopDueScript.Run(ctx, c.rdb,
		[]string{moderationEmailDueZSetKey}, now.Unix(), limit, moderationEmailBucketPrefix,
	).Result()
	if err != nil {
		return nil, err
	}
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil, nil
	}
	out := make([]service.ModerationEmailDigestBucket, 0, len(items))
	for _, item := range items {
		pair, ok := item.([]any)
		if !ok || len(pair) != 2 {
			continue
		}
		bucketID, _ := pair[0].(string)
		kvSlice, ok := pair[1].([]any)
		if !ok || len(kvSlice) == 0 {
			continue
		}
		out = append(out, parseModerationDigestHash(bucketID, kvSlice))
	}
	return out, nil
}

func (c *contentModerationHashCache) ConsumeModerationEmailDailyQuota(
	ctx context.Context, userID int64, dayKey string, dailyLimit int,
) (bool, error) {
	if dailyLimit <= 0 {
		return true, nil
	}
	if c == nil || c.rdb == nil {
		return false, service.ErrModerationEmailStoreUnavailable
	}
	dailyKey := fmt.Sprintf("%s%d:%s", moderationEmailDailyPrefix, userID, dayKey)
	res, err := moderationEmailDailyQuotaScript.Run(ctx, c.rdb, []string{dailyKey}, dailyLimit, moderationEmailDailyTTLSec).Int()
	if err != nil {
		return false, err
	}
	return res == 1, nil
}

func parseModerationDigestHash(bucketID string, kv []any) service.ModerationEmailDigestBucket {
	m := make(map[string]string, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		k, _ := kv[i].(string)
		v, _ := kv[i+1].(string)
		m[k] = v
	}
	i64 := func(k string) int64 { n, _ := strconv.ParseInt(m[k], 10, 64); return n }
	i32 := func(k string) int { n, _ := strconv.Atoi(m[k]); return n }
	score, _ := strconv.ParseFloat(m["latest_score"], 64)
	var labels []string
	for _, part := range strings.Split(m["key_labels"], moderationEmailKeySep) {
		if s := strings.TrimSpace(part); s != "" {
			labels = append(labels, s)
		}
	}
	return service.ModerationEmailDigestBucket{
		BucketID: bucketID, UserID: i64("user_id"), UserEmail: m["user_email"], Event: m["event"], CategoryKey: m["category_key"],
		WindowMinutes: i32("window_minutes"), DueAtUnix: i64("due_at"), SuppressedCount: i32("suppressed_count"), KeyLabels: labels,
		LatestCategory: m["latest_category"], LatestScore: score, LatestModel: m["latest_model"],
		LatestGroupName: m["latest_group_name"], LatestAction: m["latest_action"], LatestMode: m["latest_mode"],
		LatestError: m["latest_error"], LatestAPIKeyID: i64("latest_api_key_id"), LatestAPIKeyName: m["latest_api_key_name"],
		LatestAtUnix: i64("latest_at"), ViolationCount: i32("violation_count"),
	}
}
