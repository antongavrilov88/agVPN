// Package domain sentinel errors. Use errors.Is to test for them; concrete
// store and service implementations wrap these with fmt.Errorf("...: %w", err)
// so callers can match by identity without coupling to the cause string.
package domain

import "errors"

var (
	// ErrNotFound is returned when a lookup by id/key matches no row.
	ErrNotFound = errors.New("not found")

	// ErrAlreadyExists is returned when an insert violates a unique constraint.
	ErrAlreadyExists = errors.New("already exists")

	// ErrPromoExpired is returned when a promo code's expires_at is in the past.
	ErrPromoExpired = errors.New("promo code expired")

	// ErrPromoExhausted is returned when a promo code has hit its max_uses cap.
	ErrPromoExhausted = errors.New("promo code exhausted")

	// ErrPromoInvalid is returned when a promo code is malformed, unknown, or
	// otherwise not redeemable for reasons other than expiry/exhaustion.
	ErrPromoInvalid = errors.New("promo code invalid")

	// ErrVersionConflict is returned by optimistic-lock updates when the
	// caller-supplied version no longer matches the stored row.
	ErrVersionConflict = errors.New("optimistic lock conflict")

	// ErrNoActiveNode is returned by node selection when no healthy, active
	// VPN node is available to fulfil a provisioning request.
	ErrNoActiveNode = errors.New("no active vpn node available")

	// ErrWebhookSignature is returned by payment webhook handlers when
	// signature verification fails. The HTTP layer translates this to 400
	// so that Stripe/BTCPay do NOT retry (retries are 5xx); a 400 means
	// "the request itself is not authentic, don't bother retrying".
	ErrWebhookSignature = errors.New("invalid webhook signature")

	// ErrPromoInUse is returned by PromoCodeRepository.DeleteIfUnused when
	// the code has already been redeemed at least once. Predicate-in-DELETE
	// means we never have to check uses_count from the handler — the SQL
	// statement is the lock.
	ErrPromoInUse = errors.New("promo code in use")

	// ErrNodeActive is returned by VPNNodeRepository.DeleteIfInactive when
	// the node is still flagged active. Operators must deactivate before
	// deleting so traffic does not get routed to a half-deleted node.
	ErrNodeActive = errors.New("vpn node is active")

	// ErrGrantInvalid is returned by SubscriptionService.Grant when the
	// admin-supplied days or reason fail validation. The admin API maps
	// this to HTTP 422.
	ErrGrantInvalid = errors.New("invalid grant arguments")
)
