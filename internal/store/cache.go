// Package store: Redis-backed look-aside cache for hot user reads.
//
// The cache is never authoritative. Callers must read from the repository
// on a miss, then populate the cache via Set*; writers must invalidate on
// any user mutation. The TTL bounds staleness for cases where invalidation
// is missed (crashes, racy concurrent writes).
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// DefaultCacheTTL is applied when a caller passes ttl <= 0.
const DefaultCacheTTL = 5 * time.Minute

// UserCache stores cached User records and the Telegram-ID → user-ID
// mapping needed to short-circuit the most common bot lookup.
type UserCache struct {
	client *redis.Client
}

// NewUserCache constructs a UserCache backed by the supplied Redis client.
func NewUserCache(client *redis.Client) *UserCache {
	return &UserCache{client: client}
}

func userKey(id uuid.UUID) string         { return "user:" + id.String() }
func telegramKey(telegramID int64) string { return fmt.Sprintf("tg:%d", telegramID) }

// SetUser writes the User JSON to user:{id} with the given TTL. A non-positive
// ttl falls back to DefaultCacheTTL.
func (c *UserCache) SetUser(ctx context.Context, user *domain.User, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	payload, err := json.Marshal(user)
	if err != nil {
		return fmt.Errorf("store: marshal user for cache: %w", err)
	}
	if err := c.client.Set(ctx, userKey(user.ID), payload, ttl).Err(); err != nil {
		return fmt.Errorf("store: set user cache: %w", err)
	}
	return nil
}

// GetUser reads the cached User or returns ErrNotFound on a miss.
func (c *UserCache) GetUser(ctx context.Context, id uuid.UUID) (*domain.User, error) {
	payload, err := c.client.Get(ctx, userKey(id)).Bytes()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, domain.ErrNotFound
		}
		return nil, fmt.Errorf("store: get user cache: %w", err)
	}
	var user domain.User
	if err := json.Unmarshal(payload, &user); err != nil {
		return nil, fmt.Errorf("store: unmarshal user from cache: %w", err)
	}
	return &user, nil
}

// InvalidateUser removes the cached User entry for the given id. A missing
// key is not an error.
func (c *UserCache) InvalidateUser(ctx context.Context, id uuid.UUID) error {
	if err := c.client.Del(ctx, userKey(id)).Err(); err != nil {
		return fmt.Errorf("store: invalidate user cache: %w", err)
	}
	return nil
}

// SetUserByTelegramID maps a Telegram ID to an internal user UUID.
func (c *UserCache) SetUserByTelegramID(
	ctx context.Context,
	telegramID int64,
	userID uuid.UUID,
	ttl time.Duration,
) error {
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	if err := c.client.Set(ctx, telegramKey(telegramID), userID.String(), ttl).Err(); err != nil {
		return fmt.Errorf("store: set telegram mapping: %w", err)
	}
	return nil
}

// GetUserIDByTelegramID resolves a Telegram ID to an internal user UUID via
// the cache. Returns ErrNotFound on a miss.
func (c *UserCache) GetUserIDByTelegramID(ctx context.Context, telegramID int64) (uuid.UUID, error) {
	val, err := c.client.Get(ctx, telegramKey(telegramID)).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return uuid.Nil, domain.ErrNotFound
		}
		return uuid.Nil, fmt.Errorf("store: get telegram mapping: %w", err)
	}
	id, err := uuid.Parse(val)
	if err != nil {
		return uuid.Nil, fmt.Errorf("store: parse cached user id: %w", err)
	}
	return id, nil
}
