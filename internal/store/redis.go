// Package store: Redis client helper.
package store

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"

	"github.com/antongavrilov88/vpn-service/pkg/config"
)

// NewRedisClient constructs a *redis.Client from the supplied configuration
// and verifies connectivity with a Ping.
func NewRedisClient(ctx context.Context, cfg config.RedisConfig) (*redis.Client, error) {
	client := redis.NewClient(&redis.Options{
		Addr:     cfg.Addr,
		Password: cfg.Password,
		DB:       cfg.DB,
	})

	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("store: ping redis: %w", err)
	}

	return client, nil
}
