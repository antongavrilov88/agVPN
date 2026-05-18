// Package bot tests for the three telebot middlewares.
//
// Scope choice: RateLimit and RecoverPanic are exhaustively covered here
// because they are pure middleware (no UserService dependency).
// AutoRegister's happy path is covered by the handler tests where a real
// *identity.UserService is already wired; this file only exercises the
// nil-Sender short-circuit, which is the path the handler tests can't
// reach without faking a Telegram channel-post update.
package bot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	telebot "gopkg.in/telebot.v3"
)

// newTestRedis returns a *redis.Client backed by a fresh miniredis. The
// miniredis instance is closed via t.Cleanup. Cribbed verbatim from the
// identity package's test helpers — same trade-off (real Redis surface,
// no Docker).
func newTestRedis(t *testing.T) (*redis.Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client, mr
}

// passthrough is a HandlerFunc that records whether it was called. Used to
// observe whether a middleware called next(c) or aborted the chain.
type passthrough struct {
	called bool
	err    error
}

func (p *passthrough) handler() telebot.HandlerFunc {
	return func(_ telebot.Context) error {
		p.called = true
		return p.err
	}
}

// TestRateLimit_AllowsUnderLimit confirms a request count up to `limit`
// passes through. The 20th call must reach the downstream handler.
func TestRateLimit_AllowsUnderLimit(t *testing.T) {
	rdb, _ := newTestRedis(t)
	mw := RateLimit(rdb, 20, time.Minute, zerolog.Nop())
	p := &passthrough{}
	chained := mw(p.handler())

	ctx := newFakeContext()
	ctx.chat = &telebot.Chat{ID: 1}
	for i := 0; i < 20; i++ {
		p.called = false
		if err := chained(ctx); err != nil {
			t.Fatalf("call %d returned err: %v", i, err)
		}
		if !p.called {
			t.Fatalf("call %d should have passed through, but next was not invoked", i)
		}
	}
}

// TestRateLimit_BlocksOverLimit confirms the 21st request inside the
// window gets stopped: the downstream handler is NOT called, and the
// user-facing RateLimitedMessage is sent.
func TestRateLimit_BlocksOverLimit(t *testing.T) {
	rdb, _ := newTestRedis(t)
	mw := RateLimit(rdb, 20, time.Minute, zerolog.Nop())
	p := &passthrough{}
	chained := mw(p.handler())

	ctx := newFakeContext()
	ctx.chat = &telebot.Chat{ID: 2}
	for i := 0; i < 20; i++ {
		_ = chained(ctx)
	}
	p.called = false
	if err := chained(ctx); err != nil {
		t.Fatalf("21st call returned err: %v", err)
	}
	if p.called {
		t.Errorf("21st call should have been blocked, but next was called")
	}
	if !ctx.hasSent(RateLimitedMessage) {
		t.Errorf("21st call should have sent RateLimitedMessage, got sends: %v", ctx.sentTexts())
	}
}

// TestRateLimit_RedisFailureIsFailOpen: when Redis is unreachable, the
// middleware must call next(c). Rate limiting is not a security boundary —
// taking the bot down with Redis would be the wrong trade-off.
func TestRateLimit_RedisFailureIsFailOpen(t *testing.T) {
	rdb, mr := newTestRedis(t)
	mr.Close() // simulate Redis down
	mw := RateLimit(rdb, 20, time.Minute, zerolog.Nop())
	p := &passthrough{}
	chained := mw(p.handler())

	ctx := newFakeContext()
	ctx.chat = &telebot.Chat{ID: 3}
	if err := chained(ctx); err != nil {
		t.Errorf("fail-open expected, got err: %v", err)
	}
	if !p.called {
		t.Errorf("fail-open should have passed through; next was not called")
	}
}

// TestRecoverPanic_CatchesPanic: a handler that panics must be turned into
// a nil-error return + PanicMessage to the user, and no re-panic.
func TestRecoverPanic_CatchesPanic(t *testing.T) {
	mw := RecoverPanic(zerolog.Nop())
	chained := mw(func(_ telebot.Context) error { panic("boom") })

	ctx := newFakeContext()
	ctx.chat = &telebot.Chat{ID: 4}
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("RecoverPanic re-panicked: %v", r)
			}
		}()
		err = chained(ctx)
	}()
	if err != nil {
		t.Errorf("RecoverPanic should swallow the panic and return nil, got: %v", err)
	}
	if !ctx.hasSent(PanicMessage) {
		t.Errorf("RecoverPanic should send PanicMessage, got sends: %v", ctx.sentTexts())
	}
}

// TestRecoverPanic_NoPanicPassesThrough: a non-panicking handler is called
// normally and its return value is propagated.
func TestRecoverPanic_NoPanicPassesThrough(t *testing.T) {
	mw := RecoverPanic(zerolog.Nop())
	sentinel := errors.New("downstream error")
	chained := mw(func(_ telebot.Context) error { return sentinel })

	ctx := newFakeContext()
	if err := chained(ctx); !errors.Is(err, sentinel) {
		t.Errorf("RecoverPanic should pass through downstream errors, got: %v", err)
	}
	if len(ctx.sentTexts()) != 0 {
		t.Errorf("RecoverPanic should not send anything on the no-panic path, got: %v", ctx.sentTexts())
	}
}

// TestAutoRegister_NilSenderShortCircuits: channel posts have no Sender;
// the middleware must call next(c) without touching the user service.
// Passing a nil *identity.UserService here is intentional — if the
// middleware tried to deref it before the Sender check, the test would
// panic and fail loudly.
func TestAutoRegister_NilSenderShortCircuits(t *testing.T) {
	mw := AutoRegister(nil, zerolog.Nop())
	p := &passthrough{}
	chained := mw(p.handler())

	ctx := newFakeContext() // sender is nil by default
	if err := chained(ctx); err != nil {
		t.Errorf("AutoRegister: %v", err)
	}
	if !p.called {
		t.Errorf("AutoRegister should have called next(c) when sender is nil")
	}
	if ctx.Get("user") != nil {
		t.Errorf("AutoRegister should not set 'user' on the no-sender path")
	}
}

// Reference imports to silence "imported and not used" if a test is later
// reshuffled. Keeps the test file robust to copy/paste churn.
var _ = context.Background
