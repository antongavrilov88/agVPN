// Package billing: SubscriptionService — the lifecycle owner of every
// paid (or promo-granted) subscription.
//
// Two orthogonal responsibilities live here:
//  1. Translate inbound events ("user paid via Stripe", "user redeemed a
//     promo code", "expiry sweep tagged this sub as past EndsAt") into the
//     correct sequence of UpdateStatus / ExtendEndsAt / Create writes on
//     the subscription row.
//  2. Coordinate the side effects that fan out from a subscription change:
//     ProvisioningService.{Provision,Extend}User on activation/renewal,
//     ReferralService.ProcessMilestone on first paid conversion.
//
// Ownership rules to keep this from sprawling:
//   - The PromoService is NOT held here. Callers pass in an already-redeemed
//     *PromoCode via CreateFromPromo. Atomic redemption is PromoService's
//     job, not billing's.
//   - The milestone trigger is held as an interface (MilestoneProcessor),
//     not a concrete *promotions.ReferralService — that breaks an otherwise
//     import cycle between billing and promotions while keeping the wiring
//     explicit at the cmd layer.
package billing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/transport"
)

// maxOptimisticRetries bounds the retry loop on ErrVersionConflict. Under
// contention with 2 concurrent writers, the second writer succeeds on its
// second attempt with overwhelming probability; setting this higher just
// hides pathological contention.
const maxOptimisticRetries = 3

// MilestoneProcessor is the callback ReferralService.ProcessMilestone
// satisfies. Holding it as an interface here breaks the
// billing → promotions → billing import cycle that a concrete dependency
// would create. The cmd layer wires the real *promotions.ReferralService in.
type MilestoneProcessor interface {
	ProcessMilestone(ctx context.Context, referrerUserID uuid.UUID) error
}

// SubscriptionService owns the subscription state machine.
type SubscriptionService struct {
	subs         domain.SubscriptionRepository
	provisioning *transport.ProvisioningService
	referrals    domain.ReferralRepository
	rewards      domain.ReferralRewardRepository
	milestones   MilestoneProcessor
	transactor   domain.Transactor
	logger       zerolog.Logger
}

// NewSubscriptionService wires SubscriptionService. The milestones argument
// may be nil for the worker process which doesn't process new payments —
// nil-guarded at the call sites that depend on it.
func NewSubscriptionService(
	subs domain.SubscriptionRepository,
	provisioning *transport.ProvisioningService,
	referrals domain.ReferralRepository,
	rewards domain.ReferralRewardRepository,
	milestones MilestoneProcessor,
	transactor domain.Transactor,
	logger zerolog.Logger,
) *SubscriptionService {
	return &SubscriptionService{
		subs:         subs,
		provisioning: provisioning,
		referrals:    referrals,
		rewards:      rewards,
		milestones:   milestones,
		transactor:   transactor,
		logger:       logger.With().Str("component", "billing").Logger(),
	}
}

// CreateFromPromo creates a subscription from a previously-redeemed promo
// code. The promo's DiscountValue is the duration in days. After committing
// the subscription row, ProvisioningService.ProvisionUser is invoked to
// stand up the user on every healthy node.
//
// Promo subscriptions don't run the referral-conversion path — promo trials
// are not "paid" for the purposes of the referral program. CreateFromPayment
// is the trigger for that side effect.
func (s *SubscriptionService) CreateFromPromo(
	ctx context.Context,
	userID uuid.UUID,
	code *domain.PromoCode,
) (*domain.Subscription, error) {
	now := time.Now().UTC()
	endsAt := now.AddDate(0, 0, code.DiscountValue)

	sub := &domain.Subscription{
		UserID:          userID,
		Status:          domain.SubscriptionStatusActive,
		PlanID:          "promo",
		StartsAt:        now,
		EndsAt:          endsAt,
		PaymentProvider: domain.PaymentProviderPromo,
		PaymentRef:      code.Code,
	}

	if err := s.transactor.WithTx(ctx, func(txCtx context.Context) error {
		return s.subs.Create(txCtx, sub)
	}); err != nil {
		return nil, fmt.Errorf("billing: create promo subscription: %w", err)
	}

	if _, err := s.provisioning.ProvisionUser(ctx, userID, endsAt); err != nil {
		// Provisioning failure after the DB commit is a real concern but
		// not a reason to roll back the subscription — the recovery worker
		// will re-attempt provisioning. We surface the error so callers
		// can surface a "your account is being set up" message.
		return sub, fmt.Errorf("billing: provision after promo create: %w", err)
	}
	return sub, nil
}

// CreateFromPayment creates a subscription from a confirmed payment. If an
// active subscription already exists for the user, EndsAt is extended via
// ExtendEndsAt under optimistic lock (retrying up to maxOptimisticRetries
// times). Otherwise a fresh row is inserted.
//
// When the user is someone's referee AND this is their FIRST paid
// subscription (Referral.ConvertedAt is nil), the referral is marked
// converted and the milestone callback fires for the referrer.
func (s *SubscriptionService) CreateFromPayment(
	ctx context.Context,
	userID uuid.UUID,
	planID string,
	provider domain.PaymentProvider,
	paymentRef string,
) (*domain.Subscription, error) {
	duration, err := PlanDuration(planID)
	if err != nil {
		return nil, err
	}

	var resultSub *domain.Subscription
	var convertedReferral *domain.Referral

	txErr := s.transactor.WithTx(ctx, func(txCtx context.Context) error {
		active, getErr := s.subs.GetActiveByUserID(txCtx, userID)
		switch {
		case getErr == nil:
			// Extend the existing subscription with retry on version conflict.
			extended, err := s.extendWithRetry(txCtx, userID, active, duration)
			if err != nil {
				return err
			}
			resultSub = extended
		case errors.Is(getErr, domain.ErrNotFound):
			now := time.Now().UTC()
			fresh := &domain.Subscription{
				UserID:          userID,
				Status:          domain.SubscriptionStatusActive,
				PlanID:          planID,
				StartsAt:        now,
				EndsAt:          now.Add(duration),
				PaymentProvider: provider,
				PaymentRef:      paymentRef,
			}
			if err := s.subs.Create(txCtx, fresh); err != nil {
				return fmt.Errorf("billing: create subscription: %w", err)
			}
			resultSub = fresh
		default:
			return fmt.Errorf("billing: lookup active subscription: %w", getErr)
		}

		// Referral conversion (idempotent: only fires on the FIRST paid sub).
		// A nil ref with nil err means "no referral" — collapse that into the
		// ErrNotFound branch so the rest of the path stays simple.
		ref, refErr := s.referrals.GetByRefereeID(txCtx, userID)
		switch {
		case refErr != nil && !errors.Is(refErr, domain.ErrNotFound):
			return fmt.Errorf("billing: lookup referral by referee: %w", refErr)
		case ref != nil && ref.ConvertedAt == nil:
			if err := s.referrals.MarkConverted(txCtx, ref.ID, time.Now().UTC()); err != nil {
				return fmt.Errorf("billing: mark referral converted: %w", err)
			}
			convertedReferral = ref
		}
		return nil
	})
	if txErr != nil {
		return nil, txErr
	}

	// Side effects outside the tx: provisioning fans out across nodes,
	// milestone callback fires the reward grant. Both can fail without
	// invalidating the subscription that was committed.
	if _, err := s.provisioning.ProvisionUser(ctx, userID, resultSub.EndsAt); err != nil {
		s.logger.Warn().Err(err).Msg("provision after payment")
	}
	if convertedReferral != nil && s.milestones != nil {
		if err := s.milestones.ProcessMilestone(ctx, convertedReferral.ReferrerUserID); err != nil {
			s.logger.Warn().Err(err).Msg("process milestone after conversion")
		}
	}
	return resultSub, nil
}

// extendWithRetry runs ExtendEndsAt with optimistic-lock retry. On each
// conflict it re-reads the active subscription so the retry uses the
// freshly-bumped version.
func (s *SubscriptionService) extendWithRetry(
	ctx context.Context,
	userID uuid.UUID,
	active *domain.Subscription,
	duration time.Duration,
) (*domain.Subscription, error) {
	current := active
	for attempt := 0; attempt < maxOptimisticRetries; attempt++ {
		newEndsAt := current.EndsAt.Add(duration)
		err := s.subs.ExtendEndsAt(ctx, current.ID, newEndsAt, current.Version)
		if err == nil {
			current.EndsAt = newEndsAt
			current.Version++
			return current, nil
		}
		if !errors.Is(err, domain.ErrVersionConflict) {
			return nil, fmt.Errorf("billing: extend subscription: %w", err)
		}
		refreshed, err := s.subs.GetActiveByUserID(ctx, userID)
		if err != nil {
			return nil, fmt.Errorf("billing: refresh subscription for retry: %w", err)
		}
		current = refreshed
	}
	return nil, fmt.Errorf("billing: extend subscription: %w", domain.ErrVersionConflict)
}

// Expire transitions a subscription to expired and deprovisions the user.
// Called by the expiry worker against rows returned from ListExpiring.
// Optimistic lock uses the version on the supplied sub — caller is
// responsible for handing in a fresh read.
func (s *SubscriptionService) Expire(ctx context.Context, sub *domain.Subscription) error {
	if err := s.subs.UpdateStatus(ctx, sub.ID, domain.SubscriptionStatusExpired, sub.Version); err != nil {
		return fmt.Errorf("billing: expire subscription: %w", err)
	}
	if err := s.provisioning.DeprovisionUser(ctx, sub.UserID); err != nil {
		s.logger.Warn().Err(err).Msg("deprovision after expire")
	}
	return nil
}

// GetActive returns the user's active subscription, or ErrNotFound.
func (s *SubscriptionService) GetActive(ctx context.Context, userID uuid.UUID) (*domain.Subscription, error) {
	sub, err := s.subs.GetActiveByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}
	return sub, nil
}

// ListExpiring delegates to the subscription repository. Pass-through so the
// expiry worker depends on SubscriptionService — the same surface every other
// consumer of subscriptions already uses — rather than reaching into
// SubscriptionRepository directly.
func (s *SubscriptionService) ListExpiring(ctx context.Context, before time.Time) ([]*domain.Subscription, error) {
	return s.subs.ListExpiring(ctx, before)
}
