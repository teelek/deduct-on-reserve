package redis

import (
	"context"

	goredis "github.com/redis/go-redis/v9"
)

// ReserveScript atomically idempotency-checks lock, verifies inventory, DECRBY inventory,
// writes reservation hash, lock string, rollback helper string, and TTL on reservation.
const ReserveScript = `
local inv = KEYS[1]
local lockKey = KEYS[2]
local resvKey = KEYS[3]
local rbKey = KEYS[4]

local scaledUnits = ARGV[1]
local reservedId = ARGV[2]
local fundCode = ARGV[3]
local transactionNo = ARGV[4]
local transactionType = ARGV[5]
local ttl = tonumber(ARGV[6])
local rbTtl = tonumber(ARGV[7])

local existingLock = redis.call('GET', lockKey)
if existingLock then
	return {2, existingLock}
end

local amt = tonumber(scaledUnits)
local cur = tonumber(redis.call('GET', inv) or '0')
if cur < amt then
	return {0, tostring(cur)}
end

redis.call('DECRBY', inv, amt)

redis.call('HSET', resvKey,
	'fundCode', fundCode,
	'scaledUnits', scaledUnits,
	'transactionNo', transactionNo,
	'transactionType', transactionType
)
redis.call('EXPIRE', resvKey, ttl)

redis.call('SET', lockKey, reservedId, 'EX', ttl)
redis.call('SET', rbKey, fundCode .. ':' .. scaledUnits, 'EX', rbTtl)

return {1, reservedId}
`

var reserveSHA string

func (c *Client) LoadScripts(ctx context.Context) error {
	s, err := c.RDB.ScriptLoad(ctx, ReserveScript).Result()
	if err != nil {
		return err
	}
	reserveSHA = s
	return nil
}

func (c *Client) EvalReserve(ctx context.Context, keys []string, args ...interface{}) *goredis.Cmd {
	return c.RDB.EvalSha(ctx, reserveSHA, keys, args...)
}
