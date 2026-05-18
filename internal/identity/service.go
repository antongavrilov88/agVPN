// Package identity: UserService — the application-layer entry point for the
// Telegram → internal-UUID mapping and first-touch user creation.
//
// All multi-write paths (e.g. RegisterOrGet with a referral code) go through
// domain.Transactor so the user row and the referral edge commit together or
// not at all. Cache writes happen AFTER the tx commits — Redis is a
// side-channel; coupling it to the tx would hold DB locks across network
// I/O and would still leave the cache un-rollback-able.
package identity

import (
	"context"
	"errors"
	"fmt"

	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/store"
)

// UserService owns the user lifecycle: registration, lookup, and the
// cache-aside read path that absorbs the bot's hottest query.
type UserService struct {
	users      domain.UserRepository
	cache      *store.UserCache
	referrals  domain.ReferralRepository
	promoCodes domain.PromoCodeRepository
	transactor domain.Transactor
	logger     zerolog.Logger
}

// NewUserService wires UserService's dependencies. The cache is concrete on
// purpose — it's infrastructure, not a swappable domain port — while the
// repositories and transactor stay behind interfaces so the service is unit-
// testable against the mocks package.
func NewUserService(
	users domain.UserRepository,
	cache *store.UserCache,
	referrals domain.ReferralRepository,
	promoCodes domain.PromoCodeRepository,
	transactor domain.Transactor,
	logger zerolog.Logger,
) *UserService {
	return &UserService{
		users:      users,
		cache:      cache,
		referrals:  referrals,
		promoCodes: promoCodes,
		transactor: transactor,
		logger:     logger.With().Str("component", "identity").Logger(),
	}
}

// RegisterOrGet returns the existing user for telegramID, or creates a new
// one. If referralCode is non-empty AND the new user was just created, the
// promo code's owner is recorded as the referrer in the same transaction;
// the referral's converted_at stays nil until the referee's first paid
// subscription (BillingService.CreateFromPayment handles that flip).
//
// The wasCreated bool lets bot handlers decide whether to send a "welcome"
// flow vs a "welcome back" flow.
//
// Referral code resolution:
//   - unknown code        → ErrPromoInvalid, no user created
//   - code with nil owner → ErrPromoInvalid (operator-minted, not a referral
//     vehicle even if otherwise redeemable)
//   - valid code          → Referral{referrer: owner, referee: new user}
func (s *UserService) RegisterOrGet(
	ctx context.Context,
	telegramID int64,
	username string,
	referralCode string,
) (*domain.User, bool, error) {
	existing, err := s.users.GetByTelegramID(ctx, telegramID)
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, domain.ErrNotFound) {
		return nil, false, fmt.Errorf("identity: lookup user by telegram id: %w", err)
	}

	newUser := &domain.User{
		TelegramID: telegramID,
		Username:   username,
	}

	txErr := s.transactor.WithTx(ctx, func(txCtx context.Context) error {
		if err := s.users.Create(txCtx, newUser); err != nil {
			return fmt.Errorf("identity: create user: %w", err)
		}

		if referralCode == "" {
			return nil
		}

		code, err := s.promoCodes.GetByCode(txCtx, referralCode)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				return domain.ErrPromoInvalid
			}
			return fmt.Errorf("identity: lookup referral code: %w", err)
		}
		if code.CreatedByUserID == nil {
			return domain.ErrPromoInvalid
		}

		ref := &domain.Referral{
			ReferrerUserID: *code.CreatedByUserID,
			RefereeUserID:  newUser.ID,
			PromoCodeID:    code.ID,
		}
		if err := s.referrals.Create(txCtx, ref); err != nil {
			return fmt.Errorf("identity: create referral: %w", err)
		}
		return nil
	})
	if txErr != nil {
		return nil, false, txErr
	}

	if err := s.cache.SetUser(ctx, newUser, 0); err != nil {
		// Cache misses are tolerable; a write failure is not fatal — log and continue.
		s.logger.Warn().Err(err).Msg("populate user cache after create")
	}
	if err := s.cache.SetUserByTelegramID(ctx, newUser.TelegramID, newUser.ID, 0); err != nil {
		s.logger.Warn().Err(err).Msg("populate telegram mapping after create")
	}

	return newUser, true, nil
}

// GetByTelegramID resolves a Telegram ID to the internal user via the
// cache-aside pattern: tg-id → user-id from Redis, then user-id → user
// from Redis; on either miss, fall through to the DB and back-fill both
// keys. Cache failures degrade silently to a DB hit — Redis is never
// authoritative.
func (s *UserService) GetByTelegramID(ctx context.Context, telegramID int64) (*domain.User, error) {
	if userID, err := s.cache.GetUserIDByTelegramID(ctx, telegramID); err == nil {
		if user, err := s.cache.GetUser(ctx, userID); err == nil {
			return user, nil
		} else if !errors.Is(err, domain.ErrNotFound) {
			s.logger.Warn().Err(err).Msg("read user from cache")
		}
	} else if !errors.Is(err, domain.ErrNotFound) {
		s.logger.Warn().Err(err).Msg("read telegram mapping from cache")
	}

	user, err := s.users.GetByTelegramID(ctx, telegramID)
	if err != nil {
		return nil, err
	}

	if err := s.cache.SetUser(ctx, user, 0); err != nil {
		s.logger.Warn().Err(err).Msg("backfill user cache")
	}
	if err := s.cache.SetUserByTelegramID(ctx, user.TelegramID, user.ID, 0); err != nil {
		s.logger.Warn().Err(err).Msg("backfill telegram mapping")
	}
	return user, nil
}
