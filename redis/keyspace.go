package redis

import (
	"context"
	"log"
	"strconv"
	"strings"

	goredis "github.com/redis/go-redis/v9"
)

const resvKeyPrefix = "fund:resv:"

// StartExpiryRollback subscribes to key expiry events and restores inventory when a reservation expires.
// Requires Redis: config set notify-keyspace-events Ex
func (c *Client) StartExpiryRollback(ctx context.Context) {
	go func() {
		pubsub := c.RDB.PSubscribe(ctx, "__keyevent@*__:expired")
		defer pubsub.Close()

		ch := pubsub.Channel()
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				if msg == nil || msg.Channel == "" || msg.Payload == "" {
					continue
				}
				if !strings.HasPrefix(msg.Payload, resvKeyPrefix) {
					continue
				}
				reservedID := strings.TrimPrefix(msg.Payload, resvKeyPrefix)
				if err := c.restoreInventoryOnExpiry(context.Background(), reservedID); err != nil {
					log.Printf("keyspace rollback: reservedId=%s: %v", reservedID, err)
				}
			}
		}
	}()
}

func (c *Client) restoreInventoryOnExpiry(ctx context.Context, reservedID string) error {
	rbKey := RollbackKey(reservedID)
	raw, err := c.RDB.Get(ctx, rbKey).Result()
	if err == goredis.Nil {
		// Confirm/cancel may have deleted rollback key already; another consumer; or TTL race.
		return nil
	}
	if err != nil {
		return err
	}
	parts := strings.SplitN(raw, ":", 2)
	if len(parts) != 2 {
		_ = c.RDB.Del(ctx, rbKey).Err()
		return nil
	}
	fundCode, scaledStr := parts[0], parts[1]
	scaled, err := strconv.ParseInt(scaledStr, 10, 64)
	if err != nil {
		_ = c.RDB.Del(ctx, rbKey).Err()
		return nil
	}

	inv := InvKey(fundCode)
	pipe := c.RDB.Pipeline()
	pipe.IncrBy(ctx, inv, scaled)
	pipe.Del(ctx, rbKey)
	_, err = pipe.Exec(ctx)
	if err != nil {
		return err
	}
	log.Printf("expiry rollback: restored %d scaled units to %s for reservation %s", scaled, inv, reservedID)
	return nil
}
