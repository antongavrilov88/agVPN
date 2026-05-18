// Package domain repository interfaces. Concrete implementations live in
// internal/store. Consumers MUST depend on these interfaces, not on the
// concrete pgx-backed types — that boundary is what lets us swap the store,
// inject mocks in tests, and keep bounded contexts loosely coupled.
package domain

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// UserRepository persists and retrieves User records.
type UserRepository interface {
	// Create inserts a new user. Returns ErrAlreadyExists if the telegram_id
	// is already taken.
	Create(ctx context.Context, user *User) error
	// GetByID fetches a user by primary key. Returns ErrNotFound if absent.
	GetByID(ctx context.Context, id uuid.UUID) (*User, error)
	// GetByTelegramID fetches a user by Telegram ID. Returns ErrNotFound if absent.
	GetByTelegramID(ctx context.Context, telegramID int64) (*User, error)
	// SoftDelete sets deleted_at to NOW(). Idempotent for already-deleted users.
	SoftDelete(ctx context.Context, id uuid.UUID) error
}

// SubscriptionRepository persists and retrieves Subscription records.
type SubscriptionRepository interface {
	// Create inserts a new subscription row.
	Create(ctx context.Context, sub *Subscription) error
	// GetActiveByUserID returns the single active subscription for the user,
	// or ErrNotFound if none exists. "Active" means status='active' AND
	// ends_at > NOW().
	GetActiveByUserID(ctx context.Context, userID uuid.UUID) (*Subscription, error)
	// GetByID fetches a subscription by primary key. Returns ErrNotFound if absent.
	GetByID(ctx context.Context, id uuid.UUID) (*Subscription, error)
	// UpdateStatus performs an optimistic-lock update: it sets status and
	// bumps version, but only if the stored version matches `version`.
	// Returns ErrVersionConflict on mismatch (or if the row no longer exists).
	UpdateStatus(ctx context.Context, id uuid.UUID, status SubscriptionStatus, version int) error
	// ExtendEndsAt performs an optimistic-lock update that bumps ends_at and
	// the version counter. Used by the billing layer to extend an active
	// subscription on renewal rather than create overlapping rows.
	// Returns ErrVersionConflict on version mismatch.
	ExtendEndsAt(ctx context.Context, id uuid.UUID, newEndsAt time.Time, version int) error
	// ListExpiring returns active subscriptions whose ends_at is before the
	// given cutoff. Used by the expiry sweeper.
	ListExpiring(ctx context.Context, before time.Time) ([]*Subscription, error)
}

// PromoCodeRepository persists and retrieves PromoCode records and performs
// race-free redemption increments.
type PromoCodeRepository interface {
	// Create inserts a new promo code. Returns ErrAlreadyExists on duplicate code.
	Create(ctx context.Context, code *PromoCode) error
	// GetByCode fetches a promo code by its textual code. Returns ErrNotFound if absent.
	GetByCode(ctx context.Context, code string) (*PromoCode, error)
	// AtomicIncrement bumps uses_count by 1 in a single UPDATE that also
	// validates max_uses and expires_at. Returns ErrPromoExhausted if no row
	// was updated (cap reached or expired). The caller does not need to read
	// the row first — the predicate is enforced atomically in the database.
	AtomicIncrement(ctx context.Context, id uuid.UUID) error
}

// ReferralRepository persists and retrieves Referral records.
type ReferralRepository interface {
	// Create inserts a new referral edge.
	Create(ctx context.Context, referral *Referral) error
	// GetByRefereeID returns the referral edge for which the given user is the
	// referee, or ErrNotFound if the user was not referred.
	GetByRefereeID(ctx context.Context, refereeUserID uuid.UUID) (*Referral, error)
	// MarkConverted stamps converted_at on the referral.
	MarkConverted(ctx context.Context, id uuid.UUID, at time.Time) error
	// CountConvertedByReferrer returns how many referrals by the given user
	// have a non-null converted_at.
	CountConvertedByReferrer(ctx context.Context, referrerUserID uuid.UUID) (int, error)
	// ListReferrers returns the distinct referrer_user_id values across all
	// referrals that have converted (converted_at IS NOT NULL). Used by the
	// recurring-reward worker to drive ReferralService.ProcessRecurring.
	ListReferrers(ctx context.Context) ([]uuid.UUID, error)
}

// ReferralRewardRepository persists and retrieves ReferralReward records.
type ReferralRewardRepository interface {
	// Create inserts a new reward grant.
	Create(ctx context.Context, reward *ReferralReward) error
	// SumGrantedDaysByUserID returns the total days_granted across all
	// rewards for the user. Returns 0 if the user has no rewards.
	SumGrantedDaysByUserID(ctx context.Context, userID uuid.UUID) (int, error)
}

// VPNNodeRepository persists and retrieves VPNNode records.
type VPNNodeRepository interface {
	// ListActive returns all nodes with is_active=true.
	ListActive(ctx context.Context) ([]*VPNNode, error)
	// GetByID fetches a node by primary key. Returns ErrNotFound if absent.
	GetByID(ctx context.Context, id uuid.UUID) (*VPNNode, error)
	// UpdateHealth sets health_status and last_health_check_at.
	UpdateHealth(ctx context.Context, id uuid.UUID, status HealthStatus, checkedAt time.Time) error
}

// PaymentEventRepository persists processed-webhook records. The unique
// (provider, event_id) constraint is the idempotency lock for at-least-once
// webhook delivery — concrete implementations translate the unique violation
// to ErrAlreadyExists on Record.
type PaymentEventRepository interface {
	// Record inserts a new event row. Returns ErrAlreadyExists when the
	// (provider, event_id) pair already exists — that's the unique
	// constraint acting as the lock. Callers wrap this in transactor.WithTx
	// so the event-row insert and the subscription mutation commit together.
	Record(ctx context.Context, event *PaymentEvent) error

	// IsProcessed is for diagnostic lookups (admin tooling, log correlation).
	// The webhook hot path MUST NOT branch on this — use Record +
	// ErrAlreadyExists instead, which is race-free.
	IsProcessed(ctx context.Context, provider, eventID string) (bool, error)
}

// VPNAccountRepository persists and retrieves VPNAccount records.
type VPNAccountRepository interface {
	// Create inserts a new VPN account.
	Create(ctx context.Context, account *VPNAccount) error
	// GetByUserID returns all VPN accounts owned by the user (active or not).
	GetByUserID(ctx context.Context, userID uuid.UUID) ([]*VPNAccount, error)
	// DeactivateByUserID flips is_active=false for every account owned by the user.
	DeactivateByUserID(ctx context.Context, userID uuid.UUID) error
}
