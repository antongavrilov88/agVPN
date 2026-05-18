// Package domain status constants. These values mirror the CHECK constraints
// in the database schema; changing one without the other will break inserts.
package domain

// SubscriptionStatus enumerates the lifecycle states of a paid subscription.
type SubscriptionStatus string

const (
	SubscriptionStatusActive    SubscriptionStatus = "active"
	SubscriptionStatusExpired   SubscriptionStatus = "expired"
	SubscriptionStatusCancelled SubscriptionStatus = "cancelled"
)

// PaymentProvider identifies the system that fulfilled a subscription payment.
type PaymentProvider string

const (
	PaymentProviderStripe PaymentProvider = "stripe"
	PaymentProviderBTCPay PaymentProvider = "btcpay"
	PaymentProviderPromo  PaymentProvider = "promo"
)

// DiscountType describes how a promo code's value is applied.
type DiscountType string

const (
	DiscountTypeTrialDays  DiscountType = "trial_days"
	DiscountTypeCreditDays DiscountType = "credit_days"
)

// ReferralTriggerType identifies why a referral reward was granted.
type ReferralTriggerType string

const (
	ReferralTriggerMilestone ReferralTriggerType = "milestone"
	ReferralTriggerRecurring ReferralTriggerType = "recurring"
)

// HealthStatus is the result of the most recent health probe against a VPN node.
type HealthStatus string

const (
	HealthStatusHealthy  HealthStatus = "healthy"
	HealthStatusDegraded HealthStatus = "degraded"
	HealthStatusDown     HealthStatus = "down"
)
