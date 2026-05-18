// Package domain models. These structs mirror the database schema; the `db`
// struct tags are used by pgx's RowToStructByName to scan query results.
// Field nullability matches the corresponding column: pointer types for
// nullable columns, plain types where the schema forbids NULL (or where
// stored NULLs are normalised to the zero value at the SQL layer via
// COALESCE).
package domain

import (
	"time"

	"github.com/google/uuid"
)

// User is the canonical record for a Telegram user inside this service.
type User struct {
	ID         uuid.UUID  `db:"id"          json:"id"`
	TelegramID int64      `db:"telegram_id" json:"telegram_id"`
	Username   string     `db:"username"    json:"username"`
	CreatedAt  time.Time  `db:"created_at"  json:"created_at"`
	UpdatedAt  time.Time  `db:"updated_at"  json:"updated_at"`
	DeletedAt  *time.Time `db:"deleted_at"  json:"deleted_at,omitempty"`
}

// Subscription represents one paid (or promo-granted) access window for a user.
// Version is an optimistic-lock counter; callers must pass the expected
// version to UpdateStatus and handle ErrVersionConflict.
type Subscription struct {
	ID              uuid.UUID          `db:"id"               json:"id"`
	UserID          uuid.UUID          `db:"user_id"          json:"user_id"`
	Status          SubscriptionStatus `db:"status"           json:"status"`
	PlanID          string             `db:"plan_id"          json:"plan_id"`
	StartsAt        time.Time          `db:"starts_at"        json:"starts_at"`
	EndsAt          time.Time          `db:"ends_at"          json:"ends_at"`
	PaymentProvider PaymentProvider    `db:"payment_provider" json:"payment_provider"`
	PaymentRef      string             `db:"payment_ref"      json:"payment_ref"`
	Version         int                `db:"version"          json:"version"`
	CreatedAt       time.Time          `db:"created_at"       json:"created_at"`
}

// PromoCode is a redeemable code that grants either trial days or credit days.
// CreatedByUserID is set for user-generated referral codes and nil for
// codes minted by an operator.
type PromoCode struct {
	ID              uuid.UUID    `db:"id"                  json:"id"`
	Code            string       `db:"code"                json:"code"`
	CreatedByUserID *uuid.UUID   `db:"created_by_user_id"  json:"created_by_user_id,omitempty"`
	DiscountType    DiscountType `db:"discount_type"       json:"discount_type"`
	DiscountValue   int          `db:"discount_value"      json:"discount_value"`
	MaxUses         *int         `db:"max_uses"            json:"max_uses,omitempty"`
	UsesCount       int          `db:"uses_count"          json:"uses_count"`
	ExpiresAt       *time.Time   `db:"expires_at"          json:"expires_at,omitempty"`
	CreatedAt       time.Time    `db:"created_at"          json:"created_at"`
}

// Referral records the directed edge from referrer to referee, mediated by
// the promo code the referrer's link carried. ConvertedAt is populated when
// the referee makes their first paid subscription.
type Referral struct {
	ID             uuid.UUID  `db:"id"                json:"id"`
	ReferrerUserID uuid.UUID  `db:"referrer_user_id"  json:"referrer_user_id"`
	RefereeUserID  uuid.UUID  `db:"referee_user_id"   json:"referee_user_id"`
	PromoCodeID    uuid.UUID  `db:"promo_code_id"     json:"promo_code_id"`
	ConvertedAt    *time.Time `db:"converted_at"      json:"converted_at,omitempty"`
	CreatedAt      time.Time  `db:"created_at"        json:"created_at"`
}

// ReferralReward is a grant of free days to a user as the result of a
// referral milestone or a recurring reward rule.
type ReferralReward struct {
	ID               uuid.UUID           `db:"id"                  json:"id"`
	UserID           uuid.UUID           `db:"user_id"             json:"user_id"`
	TriggerType      ReferralTriggerType `db:"trigger_type"        json:"trigger_type"`
	DaysGranted      int                 `db:"days_granted"        json:"days_granted"`
	SourceReferralID *uuid.UUID          `db:"source_referral_id"  json:"source_referral_id,omitempty"`
	GrantedAt        time.Time           `db:"granted_at"          json:"granted_at"`
}

// VPNNode is one Marzban panel instance the service can provision against.
type VPNNode struct {
	ID                uuid.UUID    `db:"id"                    json:"id"`
	Name              string       `db:"name"                  json:"name"`
	Region            string       `db:"region"                json:"region"`
	MarzbanURL        string       `db:"marzban_url"           json:"marzban_url"`
	IsActive          bool         `db:"is_active"             json:"is_active"`
	LastHealthCheckAt *time.Time   `db:"last_health_check_at"  json:"last_health_check_at,omitempty"`
	HealthStatus      HealthStatus `db:"health_status"         json:"health_status"`
	CreatedAt         time.Time    `db:"created_at"            json:"created_at"`
}

// VPNAccount is a single user's account on a single Marzban node.
type VPNAccount struct {
	ID              uuid.UUID `db:"id"                json:"id"`
	UserID          uuid.UUID `db:"user_id"           json:"user_id"`
	NodeID          uuid.UUID `db:"node_id"           json:"node_id"`
	MarzbanUsername string    `db:"marzban_username"  json:"marzban_username"`
	SubscriptionURL string    `db:"subscription_url"  json:"subscription_url"`
	IsActive        bool      `db:"is_active"         json:"is_active"`
	CreatedAt       time.Time `db:"created_at"        json:"created_at"`
}

// PaymentEvent records a webhook delivery that has already been processed.
// The unique (provider, event_id) constraint at the SQL layer is the
// idempotency lock — see PaymentEventRepository.Record for the contract.
// UserID is nullable because we may want to record events whose metadata
// failed to resolve to a user (diagnostic value > strict referential
// integrity at this surface).
type PaymentEvent struct {
	ID          uuid.UUID  `db:"id"           json:"id"`
	Provider    string     `db:"provider"     json:"provider"`
	EventID     string     `db:"event_id"     json:"event_id"`
	UserID      *uuid.UUID `db:"user_id"      json:"user_id,omitempty"`
	PlanID      string     `db:"plan_id"      json:"plan_id"`
	ProcessedAt time.Time  `db:"processed_at" json:"processed_at"`
}

// UserWithActiveEnd is the row shape returned by UserRepository.ListWithActiveEnd:
// a User plus the ends_at of their currently-active subscription, or nil if
// they have none. The single-query LEFT JOIN behind it avoids the N+1 that a
// "List + per-row GetActiveByUserID" would produce on the admin users page.
type UserWithActiveEnd struct {
	User
	ActiveEndsAt *time.Time `db:"active_ends_at" json:"active_ends_at,omitempty"`
}

// IsActive reports whether the subscription is in the active state and has
// not yet reached its end timestamp.
func (s *Subscription) IsActive() bool {
	return s.Status == SubscriptionStatusActive && s.EndsAt.After(time.Now())
}

// IsUsable reports whether the promo code can still be redeemed: it is not
// past its expiry and (if it has a usage cap) has remaining uses.
func (p *PromoCode) IsUsable() bool {
	now := time.Now()
	if p.ExpiresAt != nil && !p.ExpiresAt.After(now) {
		return false
	}
	if p.MaxUses != nil && p.UsesCount >= *p.MaxUses {
		return false
	}
	return true
}
