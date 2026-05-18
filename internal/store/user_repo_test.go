package store

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// TestUserRepository_CreateAndGet exercises the happy path plus the two
// failure cases the rest of the system relies on: duplicate-telegram_id
// inserts must surface ErrAlreadyExists, and unknown ids must surface
// ErrNotFound.
func TestUserRepository_CreateAndGet(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	var repo domain.UserRepository = NewUserRepository(testPool)

	user := &domain.User{
		TelegramID: 1001,
		Username:   "alice",
	}
	if err := repo.Create(ctx, user); err != nil {
		t.Fatalf("create: %v", err)
	}
	if user.ID == uuid.Nil {
		t.Fatal("Create did not populate ID")
	}

	got, err := repo.GetByID(ctx, user.ID)
	if err != nil {
		t.Fatalf("get by id: %v", err)
	}
	if got.TelegramID != user.TelegramID || got.Username != user.Username {
		t.Errorf("get by id mismatch: got %+v", got)
	}

	byTG, err := repo.GetByTelegramID(ctx, user.TelegramID)
	if err != nil {
		t.Fatalf("get by telegram id: %v", err)
	}
	if byTG.ID != user.ID {
		t.Errorf("get by telegram id: got %s, want %s", byTG.ID, user.ID)
	}

	dup := &domain.User{TelegramID: user.TelegramID, Username: "alice2"}
	if err := repo.Create(ctx, dup); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Errorf("expected ErrAlreadyExists on duplicate telegram_id, got %v", err)
	}

	if _, err := repo.GetByID(ctx, uuid.New()); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("expected ErrNotFound for unknown id, got %v", err)
	}

	if err := repo.SoftDelete(ctx, user.ID); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	deleted, err := repo.GetByID(ctx, user.ID)
	if err != nil {
		t.Fatalf("get after soft delete: %v", err)
	}
	if deleted.DeletedAt == nil {
		t.Error("soft delete did not stamp deleted_at")
	}
}
