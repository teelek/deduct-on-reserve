package redis

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// ScaleFactor is the multiplier for Decimal(18,4) fixed-point storage in Redis (10_000).
const ScaleFactor int64 = 10_000

// EnvTTL defaults (override with RESERVE_TTL_SECONDS / ROLLBACK_TTL_BUFFER_SECONDS).
const (
	DefaultReserveTTLSeconds        = 60
	DefaultRollbackTTLBufferSeconds = 10
)

// Client wraps go-redis with PoC helpers.
type Client struct {
	RDB *goredis.Client

	mu sync.RWMutex
	// reserveTTL applies to reservation hash, idempotency lock, and API expireAt (mutable at runtime for demos).
	reserveTTL int
	// rollbackBuffer is added on top of reserveTTL for fund:rb:* so expiry rollback can read metadata.
	rollbackBuffer int
}

func NewClient() (*Client, error) {
	addr := getenv("REDIS_ADDR", "127.0.0.1:6379")
	db, _ := strconv.Atoi(getenv("REDIS_DB", "0"))

	reserveTTL, err := parseIntEnv("RESERVE_TTL_SECONDS", DefaultReserveTTLSeconds, 1, 604800)
	if err != nil {
		return nil, fmt.Errorf("ttl config: %w", err)
	}
	bufferTTL, err := parseIntEnv("ROLLBACK_TTL_BUFFER_SECONDS", DefaultRollbackTTLBufferSeconds, 1, 86400)
	if err != nil {
		return nil, fmt.Errorf("ttl config: %w", err)
	}

	rdb := goredis.NewClient(&goredis.Options{
		Addr: addr,
		DB:   db,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		return nil, fmt.Errorf("redis ping: %w", err)
	}
	return &Client{
		RDB:            rdb,
		reserveTTL:     reserveTTL,
		rollbackBuffer: bufferTTL,
	}, nil
}

// ReserveTTL returns the active reservation TTL in seconds (Lua script + expireAt).
func (c *Client) ReserveTTL() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.reserveTTL
}

// RollbackTTLBuffer returns extra seconds on fund:rb:* beyond reserve TTL.
func (c *Client) RollbackTTLBuffer() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.rollbackBuffer
}

// SetReserveTTL updates reservation TTL for subsequent reserves (in-memory; env used again after restart).
func (c *Client) SetReserveTTL(seconds int) error {
	if seconds < 1 || seconds > 604800 {
		return fmt.Errorf("reserveTTLSeconds must be between 1 and 604800 inclusive")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reserveTTL = seconds
	return nil
}

func parseIntEnv(key string, def, min, max int) (int, error) {
	s := os.Getenv(key)
	if s == "" {
		return def, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", key)
	}
	if v < min || v > max {
		return 0, fmt.Errorf("%s must be between %d and %d inclusive", key, min, max)
	}
	return v, nil
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func InvKey(fundCode string) string {
	return "fund:inv:" + fundCode
}

func ResvKey(reservedID string) string {
	return "fund:resv:" + reservedID
}

func LockKey(transactionNo string) string {
	return "fund:lock:" + transactionNo
}

// RollbackKey holds fundCode:scaledUnits past reservation TTL so keyspace expiry can restore inventory.
func RollbackKey(reservedID string) string {
	return "fund:rb:" + reservedID
}
