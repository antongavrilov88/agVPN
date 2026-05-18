// Package bot tests for the conversational FSM state store.
package bot

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// newTestStateStore stands up a fresh miniredis + StateStore. The miniredis
// instance is closed via t.Cleanup. We return the miniredis handle as well
// so tests can drive TTL-related assertions through its FastForward helper.
func newTestStateStore(t *testing.T) (*StateStore, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return NewStateStore(client), mr
}

// TestStateStore_GetMissingReturnsIdle: a chat that has never had state
// written returns StateIdle with a nil error — handlers must never see
// ErrNotFound from this layer (the spec explicitly forbids it).
func TestStateStore_GetMissingReturnsIdle(t *testing.T) {
	store, _ := newTestStateStore(t)
	got, err := store.Get(context.Background(), 12345)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got == nil {
		t.Fatalf("Get returned nil state, want &ConversationState{Key: StateIdle}")
	}
	if got.Key != StateIdle {
		t.Errorf("Key: got %q, want %q", got.Key, StateIdle)
	}
	if got.PlanID != "" {
		t.Errorf("PlanID: got %q, want empty", got.PlanID)
	}
}

// TestStateStore_SetThenGet roundtrips Key + PlanID — the PlanID is the
// payload carried between plan-select and pay-method steps.
func TestStateStore_SetThenGet(t *testing.T) {
	store, _ := newTestStateStore(t)
	ctx := context.Background()
	chatID := int64(42)

	in := &ConversationState{Key: StateAwaitingPayMethod, PlanID: "3m"}
	if err := store.Set(ctx, chatID, in); err != nil {
		t.Fatalf("Set: %v", err)
	}

	got, err := store.Get(ctx, chatID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Key != StateAwaitingPayMethod {
		t.Errorf("Key: got %q, want %q", got.Key, StateAwaitingPayMethod)
	}
	if got.PlanID != "3m" {
		t.Errorf("PlanID: got %q, want %q", got.PlanID, "3m")
	}
}

// TestStateStore_Reset deletes the key. A second Reset on a missing key
// must not error — Reset is called on every successful terminal handler
// (promo redeem, pay method) without checking state existence first.
func TestStateStore_Reset(t *testing.T) {
	store, _ := newTestStateStore(t)
	ctx := context.Background()
	chatID := int64(99)

	if err := store.Set(ctx, chatID, &ConversationState{Key: StateAwaitingPromoCode}); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := store.Reset(ctx, chatID); err != nil {
		t.Fatalf("Reset (first): %v", err)
	}
	if err := store.Reset(ctx, chatID); err != nil {
		t.Errorf("Reset on missing key returned error: %v", err)
	}
	got, err := store.Get(ctx, chatID)
	if err != nil || got.Key != StateIdle {
		t.Errorf("after Reset: got (%v, %v), want (&{Idle}, nil)", got, err)
	}
}

// TestStateStore_TTL verifies the 10-minute TTL on Set. We drive miniredis
// past 10 minutes and expect the entry to be gone — the spec mandates this
// so an abandoned conversation can't pin state forever.
func TestStateStore_TTL(t *testing.T) {
	store, mr := newTestStateStore(t)
	ctx := context.Background()
	chatID := int64(7)

	if err := store.Set(ctx, chatID, &ConversationState{Key: StateAwaitingPromoCode}); err != nil {
		t.Fatalf("Set: %v", err)
	}
	mr.FastForward(stateTTL + time.Second)

	got, err := store.Get(ctx, chatID)
	if err != nil {
		t.Fatalf("Get after TTL: %v", err)
	}
	if got.Key != StateIdle {
		t.Errorf("Key after TTL: got %q, want %q", got.Key, StateIdle)
	}
}
