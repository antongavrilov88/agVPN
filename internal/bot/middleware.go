// Package bot: telebot.v3 middleware.
//
// Chain order (applied in bot.go via b.Use, outermost first):
//
//   RecoverPanic → RateLimit → AutoRegister → <handler>
//
// Why this order:
//   1. RecoverPanic wraps everything so a panic anywhere downstream — even
//      inside another middleware — turns into a user-visible apology
//      instead of a crash loop.
//   2. RateLimit runs BEFORE AutoRegister so a flooder can't exhaust the
//      user-creation path (which writes to Postgres + Redis). The cost of
//      INCR+EXPIRE is bounded; the cost of repeated user creation is not.
//   3. AutoRegister is last so handlers can rely on c.Get("user") being a
//      *domain.User without each handler re-running the lookup.
//
// Telebot v3 middleware convention: a middleware is func(HandlerFunc)
// HandlerFunc. To abort the chain, return nil WITHOUT calling next(c).
// There is no Stop helper — the spec explicitly calls this out because
// the original draft assumed a v2-style abort API that no longer exists.
//
// Metrics are deliberately NOT a fourth middleware. Telebot resolves
// handler identity AFTER the middleware chain (the dispatcher picks the
// handler from the route table), so a middleware sees telebot.Context
// but not the handler name. The duration histogram needs the handler
// label, so instrumentation lives at the b.Handle(...) registration site
// via the withMetrics helper in bot.go (Step 7 design note).
package bot

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	telebot "gopkg.in/telebot.v3"

	"github.com/antongavrilov88/vpn-service/internal/identity"
)

// ctxKeyUser is the telebot context store key for the registered
// *domain.User. Handlers retrieve it via c.Get(ctxKeyUser).
const ctxKeyUser = "user"

// ctxKeyJustRegistered is set to true by AutoRegister when it created a
// new user. HandleStart reads this to decide whether the user was created
// without a referral code (and may need to be re-created with one).
const ctxKeyJustRegistered = "just_registered"

// chatID picks the chat ID from a telebot context. Sender-less updates
// (channel posts) fall back to c.Chat().ID — the rate limiter still wants
// to namespace per-chat.
func chatID(c telebot.Context) int64 {
	if s := c.Sender(); s != nil {
		return s.ID
	}
	if ch := c.Chat(); ch != nil {
		return ch.ID
	}
	return 0
}

// AutoRegister returns a middleware that resolves the Telegram sender to a
// *domain.User, creating one on first contact, and stashes it on the
// telebot context under ctxKeyUser. Channel posts (nil Sender) pass through
// untouched.
//
// The middleware uses an empty referral code on purpose — referral binding
// is HandleStart's responsibility (it parses the /start payload). When a
// user IS created here, ctxKeyJustRegistered is set to true so HandleStart
// can distinguish "I just created them, no referral attached" from "they
// already existed before I ran".
func AutoRegister(userSvc *identity.UserService, logger zerolog.Logger) telebot.MiddlewareFunc {
	return func(next telebot.HandlerFunc) telebot.HandlerFunc {
		return func(c telebot.Context) error {
			sender := c.Sender()
			if sender == nil {
				return next(c)
			}
			user, wasCreated, err := userSvc.RegisterOrGet(context.Background(), sender.ID, sender.Username, "")
			if err != nil {
				logger.Error().
					Err(err).
					Int64("telegram_id", sender.ID).
					Str("username", sender.Username).
					Msg("auto-register user")
				if sendErr := c.Send(GenericErrorMessage, telebot.ModeHTML); sendErr != nil {
					logger.Warn().Err(sendErr).Msg("send generic error after auto-register failure")
				}
				return nil
			}
			c.Set(ctxKeyUser, user)
			if wasCreated {
				c.Set(ctxKeyJustRegistered, true)
			}
			return next(c)
		}
	}
}

// RecoverPanic catches panics from any downstream middleware or handler,
// logs the stack at Error level, sends PanicMessage to the user, and
// returns nil so the telebot dispatch loop doesn't double-log via OnError.
// Never re-panics — even if Send itself fails, that error is logged and
// swallowed.
func RecoverPanic(logger zerolog.Logger) telebot.MiddlewareFunc {
	return func(next telebot.HandlerFunc) telebot.HandlerFunc {
		return func(c telebot.Context) (err error) {
			defer func() {
				r := recover()
				if r == nil {
					return
				}
				logger.Error().
					Interface("panic", r).
					Bytes("stack", debug.Stack()).
					Msg("recovered panic in handler")
				if sendErr := c.Send(PanicMessage, telebot.ModeHTML); sendErr != nil {
					logger.Warn().Err(sendErr).Msg("send panic message")
				}
				err = nil
			}()
			return next(c)
		}
	}
}

// RateLimit returns a middleware that allows at most `limit` updates per
// `window` per chat. Defaults: limit=20, window=1 minute. On overflow the
// downstream handler is not called and RateLimitedMessage is sent.
//
// Implementation: INCR the per-chat counter; if it returns 1 (first hit in
// this window), EXPIRE the key to `window`. A Redis error is FAIL-OPEN —
// rate limiting is not a security boundary, and letting Redis outages take
// the bot down would be the wrong availability trade-off.
func RateLimit(rdb *redis.Client, limit int, window time.Duration, logger zerolog.Logger) telebot.MiddlewareFunc {
	if limit <= 0 {
		limit = 20
	}
	if window <= 0 {
		window = time.Minute
	}
	return func(next telebot.HandlerFunc) telebot.HandlerFunc {
		return func(c telebot.Context) error {
			id := chatID(c)
			if id == 0 {
				return next(c)
			}
			key := fmt.Sprintf("bot:rl:%d", id)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			count, err := rdb.Incr(ctx, key).Result()
			if err != nil {
				if !errors.Is(err, context.DeadlineExceeded) {
					logger.Warn().Err(err).Int64("chat_id", id).Msg("rate-limit incr failed; failing open")
				} else {
					logger.Warn().Err(err).Int64("chat_id", id).Msg("rate-limit incr timed out; failing open")
				}
				return next(c)
			}
			if count == 1 {
				if err := rdb.Expire(ctx, key, window).Err(); err != nil {
					logger.Warn().Err(err).Int64("chat_id", id).Msg("rate-limit expire failed")
				}
			}
			if int(count) > limit {
				if sendErr := c.Send(RateLimitedMessage, telebot.ModeHTML); sendErr != nil {
					logger.Warn().Err(sendErr).Msg("send rate-limited message")
				}
				return nil
			}
			return next(c)
		}
	}
}
