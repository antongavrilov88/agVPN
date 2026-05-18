// Package identity tests. UserService talks to repository mocks plus a real
// *store.UserCache wired against an in-process miniredis — that's the
// "fast unit test" budget the AGENTS.md spec calls for: no Docker, no
// network, and the same Redis surface area the service uses in production.
package identity

import (
	"context"
	"errors"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/domain/mocks"
	"github.com/antongavrilov88/vpn-service/internal/store"
)

// newTestCache stands up an in-process Redis and a *store.UserCache pointing
// at it. The miniredis instance is closed at test-end via t.Cleanup.
func newTestCache(t *testing.T) *store.UserCache {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return store.NewUserCache(client)
}

// newTestService assembles a UserService whose repositories are mocks. Each
// test mutates the returned mocks' Fn fields to dictate behaviour. The
// transactor mock's default WithTxFn is a passthrough, so multi-write paths
// behave as if a real tx had been opened.
func newTestService(t *testing.T) (
	*UserService,
	*mocks.UserRepository,
	*mocks.ReferralRepository,
	*mocks.PromoCodeRepository,
	*mocks.Transactor,
) {
	t.Helper()
	users := &mocks.UserRepository{}
	referrals := &mocks.ReferralRepository{}
	promos := &mocks.PromoCodeRepository{}
	tx := &mocks.Transactor{}
	svc := NewUserService(users, newTestCache(t), referrals, promos, tx, zerolog.Nop())
	return svc, users, referrals, promos, tx
}

// TestRegisterOrGet_NewUser_NoReferral is the happy path with no referral
// code attached.
func TestRegisterOrGet_NewUser_NoReferral(t *testing.T) {
	svc, users, referrals, promos, _ := newTestService(t)

	users.GetByTelegramIDFn = func(_ context.Context, _ int64) (*domain.User, error) {
		return nil, domain.ErrNotFound
	}
	createCalls := 0
	users.CreateFn = func(_ context.Context, u *domain.User) error {
		createCalls++
		if u.ID == uuid.Nil {
			u.ID = uuid.New()
		}
		return nil
	}
	referrals.CreateFn = func(context.Context, *domain.Referral) error {
		t.Fatalf("referral should not be created when no code is provided")
		return nil
	}
	promos.GetByCodeFn = func(context.Context, string) (*domain.PromoCode, error) {
		t.Fatalf("promo code should not be looked up when no code is provided")
		return nil, nil
	}

	user, created, err := svc.RegisterOrGet(context.Background(), 1001, "alice", "")
	if err != nil {
		t.Fatalf("RegisterOrGet: %v", err)
	}
	if !created {
		t.Errorf("want created=true, got false")
	}
	if user == nil || user.TelegramID != 1001 {
		t.Errorf("returned user mismatch: %+v", user)
	}
	if createCalls != 1 {
		t.Errorf("want 1 Create call, got %d", createCalls)
	}
}

// TestRegisterOrGet_ExistingUser returns the existing user and never
// touches the create path.
func TestRegisterOrGet_ExistingUser(t *testing.T) {
	svc, users, _, _, _ := newTestService(t)
	existing := &domain.User{ID: uuid.New(), TelegramID: 1002, Username: "bob"}
	users.GetByTelegramIDFn = func(_ context.Context, _ int64) (*domain.User, error) {
		return existing, nil
	}
	users.CreateFn = func(context.Context, *domain.User) error {
		t.Fatalf("Create should not be called for an existing user")
		return nil
	}

	got, created, err := svc.RegisterOrGet(context.Background(), 1002, "bob", "")
	if err != nil {
		t.Fatalf("RegisterOrGet: %v", err)
	}
	if created {
		t.Errorf("want created=false, got true")
	}
	if got != existing {
		t.Errorf("returned user mismatch")
	}
}

// TestRegisterOrGet_WithValidReferralCode confirms that user creation and
// referral creation happen inside a single tx (we observe both inside the
// WithTx callback) and that the referral edge points at the code owner.
func TestRegisterOrGet_WithValidReferralCode(t *testing.T) {
	svc, users, referrals, promos, tx := newTestService(t)

	referrerID := uuid.New()
	codeID := uuid.New()

	users.GetByTelegramIDFn = func(_ context.Context, _ int64) (*domain.User, error) {
		return nil, domain.ErrNotFound
	}

	var createdInsideTx bool
	var referralCreatedInsideTx bool
	tx.WithTxFn = func(ctx context.Context, fn func(context.Context) error) error {
		users.CreateFn = func(_ context.Context, u *domain.User) error {
			createdInsideTx = true
			u.ID = uuid.New()
			return nil
		}
		referrals.CreateFn = func(_ context.Context, r *domain.Referral) error {
			referralCreatedInsideTx = true
			if r.ReferrerUserID != referrerID {
				t.Errorf("referrer mismatch: got %s, want %s", r.ReferrerUserID, referrerID)
			}
			if r.PromoCodeID != codeID {
				t.Errorf("promo code id mismatch: got %s, want %s", r.PromoCodeID, codeID)
			}
			return nil
		}
		return fn(ctx)
	}
	promos.GetByCodeFn = func(_ context.Context, code string) (*domain.PromoCode, error) {
		if code != "REFCODE" {
			t.Errorf("looked up code %q, want REFCODE", code)
		}
		return &domain.PromoCode{ID: codeID, Code: "REFCODE", CreatedByUserID: &referrerID}, nil
	}

	if _, _, err := svc.RegisterOrGet(context.Background(), 1003, "carol", "REFCODE"); err != nil {
		t.Fatalf("RegisterOrGet: %v", err)
	}
	if !createdInsideTx || !referralCreatedInsideTx {
		t.Errorf("expected both user and referral writes inside tx (user=%v, referral=%v)",
			createdInsideTx, referralCreatedInsideTx)
	}
}

// TestRegisterOrGet_WithInvalidReferralCode surfaces ErrPromoInvalid and
// rolls back the user create (we observe the tx callback returning an
// error; since the mock transactor is a passthrough, the rollback is
// modelled by the service short-circuiting before returning the user).
func TestRegisterOrGet_WithInvalidReferralCode(t *testing.T) {
	svc, users, _, promos, _ := newTestService(t)

	users.GetByTelegramIDFn = func(_ context.Context, _ int64) (*domain.User, error) {
		return nil, domain.ErrNotFound
	}
	users.CreateFn = func(_ context.Context, u *domain.User) error {
		u.ID = uuid.New()
		return nil
	}
	promos.GetByCodeFn = func(_ context.Context, _ string) (*domain.PromoCode, error) {
		return nil, domain.ErrNotFound
	}

	user, created, err := svc.RegisterOrGet(context.Background(), 1004, "dave", "BOGUS")
	if !errors.Is(err, domain.ErrPromoInvalid) {
		t.Errorf("want ErrPromoInvalid, got %v", err)
	}
	if user != nil {
		t.Errorf("user should be nil on error path, got %+v", user)
	}
	if created {
		t.Errorf("created should be false on error path")
	}
}
