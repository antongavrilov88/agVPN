package store

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// TestPaymentEventRepository_RecordIsIdempotent verifies the load-bearing
// idempotency contract: a second Record with the same (provider, event_id)
// returns ErrAlreadyExists. The unique constraint is what the webhook
// handler relies on to short-circuit duplicate deliveries.
func TestPaymentEventRepository_RecordIsIdempotent(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	users := NewUserRepository(testPool)
	events := NewPaymentEventRepository(testPool)

	user := &domain.User{TelegramID: 3001, Username: "alice"}
	if err := users.Create(ctx, user); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	event := &domain.PaymentEvent{
		Provider: "stripe",
		EventID:  "evt_test_1",
		UserID:   &user.ID,
		PlanID:   "1m",
	}
	if err := events.Record(ctx, event); err != nil {
		t.Fatalf("first record: %v", err)
	}

	// Duplicate (same provider + event_id) must trip the unique constraint
	// and surface as ErrAlreadyExists.
	dup := &domain.PaymentEvent{
		Provider: "stripe",
		EventID:  "evt_test_1",
		UserID:   &user.ID,
		PlanID:   "1m",
	}
	err := events.Record(ctx, dup)
	if !errors.Is(err, domain.ErrAlreadyExists) {
		t.Fatalf("duplicate Record: got %v, want ErrAlreadyExists", err)
	}

	// Different event_id under the same provider is fine.
	other := &domain.PaymentEvent{
		Provider: "stripe",
		EventID:  "evt_test_2",
		UserID:   &user.ID,
		PlanID:   "3m",
	}
	if err := events.Record(ctx, other); err != nil {
		t.Fatalf("distinct event: %v", err)
	}

	// Same event_id under a different provider is also fine — the constraint
	// is on (provider, event_id), not event_id alone.
	cross := &domain.PaymentEvent{
		Provider: "btcpay",
		EventID:  "evt_test_1",
		UserID:   &user.ID,
		PlanID:   "1m",
	}
	if err := events.Record(ctx, cross); err != nil {
		t.Fatalf("cross-provider event: %v", err)
	}
}

func TestPaymentEventRepository_IsProcessed(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	events := NewPaymentEventRepository(testPool)

	processed, err := events.IsProcessed(ctx, "stripe", "evt_missing")
	if err != nil {
		t.Fatalf("missing: %v", err)
	}
	if processed {
		t.Errorf("missing event reported processed")
	}

	if err := events.Record(ctx, &domain.PaymentEvent{
		Provider: "stripe",
		EventID:  "evt_present",
		PlanID:   "6m",
	}); err != nil {
		t.Fatalf("record: %v", err)
	}

	processed, err = events.IsProcessed(ctx, "stripe", "evt_present")
	if err != nil {
		t.Fatalf("present: %v", err)
	}
	if !processed {
		t.Errorf("present event reported not processed")
	}
}

func TestPaymentEventRepository_NullableUserID(t *testing.T) {
	// Diagnostic flow: record an event whose metadata didn't resolve to a
	// user (e.g. malformed metadata). The schema allows NULL user_id; the
	// repo must round-trip that without complaint.
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	events := NewPaymentEventRepository(testPool)
	event := &domain.PaymentEvent{
		ID:       uuid.New(),
		Provider: "stripe",
		EventID:  "evt_no_user",
		UserID:   nil,
		PlanID:   "unknown",
	}
	if err := events.Record(ctx, event); err != nil {
		t.Fatalf("record null user: %v", err)
	}
	ok, err := events.IsProcessed(ctx, "stripe", "evt_no_user")
	if err != nil || !ok {
		t.Fatalf("IsProcessed null-user event: ok=%v err=%v", ok, err)
	}
}
