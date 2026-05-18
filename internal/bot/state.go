// Package bot: Redis-backed conversational FSM.
//
// The bot drives multi-step flows (promo redemption, plan purchase) where
// the second user message has to know what the first one was. We persist
// that minimal context per-chat in Redis rather than per-process memory so
// a bot restart doesn't strand mid-flow users, and so horizontally scaling
// the webhook receiver "just works".
//
// Get returns StateIdle on a miss — handlers must never see ErrNotFound
// from this layer. Reset is idempotent (missing key is a no-op).
package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// StateKey enumerates the conversational states the bot can be in. New
// states need both a constant here and a handler that transitions out of
// them — otherwise a user can get pinned (until the 10-minute TTL fires).
type StateKey string

const (
	StateIdle               StateKey = "idle"
	StateAwaitingPromoCode  StateKey = "awaiting_promo_code"
	StateAwaitingPlanSelect StateKey = "awaiting_plan_select"
	StateAwaitingPayMethod  StateKey = "awaiting_pay_method"
)

// stateTTL bounds how long an abandoned conversation pins state in Redis.
// 10 minutes is long enough that a slow user (looking up their card) keeps
// their session, but short enough that a forgotten chat reverts to Idle
// before the user wanders back.
const stateTTL = 10 * time.Minute

// ConversationState is the per-chat payload. PlanID is carried between
// plan-select and pay-method steps; it's omitted from idle/promo states.
type ConversationState struct {
	Key    StateKey `json:"key"`
	PlanID string   `json:"plan_id,omitempty"`
}

// StateStore is a thin wrapper over *redis.Client that namespaces and
// JSON-encodes ConversationState entries.
type StateStore struct {
	client *redis.Client
}

// NewStateStore constructs a StateStore backed by the supplied Redis client.
func NewStateStore(client *redis.Client) *StateStore {
	return &StateStore{client: client}
}

func stateKey(chatID int64) string { return fmt.Sprintf("bot:state:%d", chatID) }

// Get returns the current conversational state for the chat. A missing key
// is NOT an error — callers receive &ConversationState{Key: StateIdle} so
// the dispatcher never has to special-case "first message ever".
func (s *StateStore) Get(ctx context.Context, chatID int64) (*ConversationState, error) {
	payload, err := s.client.Get(ctx, stateKey(chatID)).Bytes()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return &ConversationState{Key: StateIdle}, nil
		}
		return nil, fmt.Errorf("bot: get state: %w", err)
	}
	var st ConversationState
	if err := json.Unmarshal(payload, &st); err != nil {
		return nil, fmt.Errorf("bot: unmarshal state: %w", err)
	}
	return &st, nil
}

// Set writes the state under bot:state:{chatID} with the 10-minute TTL.
func (s *StateStore) Set(ctx context.Context, chatID int64, state *ConversationState) error {
	payload, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("bot: marshal state: %w", err)
	}
	if err := s.client.Set(ctx, stateKey(chatID), payload, stateTTL).Err(); err != nil {
		return fmt.Errorf("bot: set state: %w", err)
	}
	return nil
}

// Reset removes any state held for the chat. A missing key is not an error.
func (s *StateStore) Reset(ctx context.Context, chatID int64) error {
	if err := s.client.Del(ctx, stateKey(chatID)).Err(); err != nil {
		return fmt.Errorf("bot: reset state: %w", err)
	}
	return nil
}
