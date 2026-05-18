# Step 6 — Payments + Workers

> Paste this as the seed message in a fresh thread. It is self-contained:
> it names every contract Steps 1–5 left for this step to consume, calls
> out the four AGENTS.md rules most likely to be violated, and corrects
> the *double-extension race*, the Stripe checkout-expiry mismatch, and
> the dead `userRepo` dependency that earlier drafts of this prompt got
> wrong. The webhook-idempotency contract in Part B is the load-bearing
> change — do not paste an earlier version.

---

**Project context:** Go VPN service monorepo. Steps 1–5 are complete. The Telegram bot is wired and serves a `PaymentLinkPlaceholder` "Step 6 stub" — your job is to replace it with real payment flows (Stripe + BTCPay), build the webhook receiver, and stand up the two scheduled workers (expiry sweeper, recurring-referral drip).

**Project rules (AGENTS.md):** Read AGENTS.md §5 + the "Step 5 — Key design notes" block. Four constraints to honour:

- **Money is `int64` minor units (cents). Never `float64`.** `billing.PlanPriceCents` is the catalogue, `billing.FormatUSD` is the renderer. BTCPay's HTTP body wants a decimal string (`"5.99"`) — convert at the boundary only; never store or compute in floats.
- **Webhook handlers MUST be idempotent under `at-least-once` delivery.** Both Stripe and BTCPay can fire the same event multiple times within seconds. The double-extension race (two webhooks both pass `IsProcessed`, both call `CreateFromPayment`, the second `Record` loses) is real — the *only* correct ordering is `Record → CreateFromPayment` inside a single `transactor.WithTx`. See Part B for the contract.
- **Workers belong in `cmd/worker`, not goroutines in `cmd/bot`.** The bot crashing must not stop scheduled jobs. Each worker is a ticker loop with a `done chan struct{}` shutdown; no job queue at this scale.
- **HTML parse mode + escape user-supplied substrings.** Subscription URLs and payment URLs go through `c.Send(..., telebot.ModeHTML)`. Use `m.URL(text, url)` for the "open payment page" button — `m.Data` would route through your callback dispatcher and never open the browser.

**Key existing contracts** (Step 1–5 — these exist today, do NOT redefine them):

- `billing.SubscriptionService` — `CreateFromPayment(ctx, userID, planID string, provider domain.PaymentProvider, paymentRef string) (*domain.Subscription, error)`, `GetActive(ctx, userID uuid.UUID) (*domain.Subscription, error)`, `Expire(ctx, sub *domain.Subscription) error`. The optimistic-lock retry budget is 3 (`maxOptimisticRetries`).
- `billing.PlanPriceCents map[string]int64` — `Plan1Month:599, Plan3Month:1499, Plan6Month:2499, Plan12Month:3999`. `billing.FormatUSD(cents int64) string`.
- `billing.PlanDuration(planID string) (time.Duration, error)` — error on unknown plan.
- `domain.SubscriptionRepository.ListExpiring(ctx, before time.Time) ([]*domain.Subscription, error)` — drives the expiry sweeper.
- `promotions.ReferralService.ProcessRecurring(ctx) error` — drives the monthly drip.
- `domain.PaymentProvider` — `PaymentProviderStripe`, `PaymentProviderBTCPay`, `PaymentProviderPromo`.
- `domain.Transactor` — `WithTx(ctx, fn)`. **Verify the implementation in `internal/store/transactor.go` supports a nested `WithTx` call (reuse the outer tx via `TxFromContext`) BEFORE writing Part B.** If it doesn't yet, fix the transactor in the same PR — the idempotency contract depends on this.
- `bot.Handlers` — bot handler struct; Step 5 wired it without payment services. Part E adds `stripeSvc` + `btcpaySvc` fields and replaces the stub in `HandlePayMethodCallback`.
- `cmd/admin/main.go` is currently a pure `<-ctx.Done()` placeholder. `cmd/worker/main.go` is partly wired — it builds repos, marzban, provisioning, `SubscriptionService`, and `ReferralService` then discards them with `_ = ...` because no workers consume them yet. Expect to *uncomment* and connect, not greenfield.
- `pkg/config/config.go` — has `StripeConfig{SecretKey, WebhookSecret}` and `BTCPayConfig{URL, APIKey, StoreID}`. You'll add an `AdminConfig` in Part D.

**Tool-use note for the implementer:** before writing Part C, run a context7 lookup against the actual BTCPay Server v1 API to confirm (a) the invoice-create JSON schema, (b) the webhook event type name for a settled invoice (likely `InvoiceSettled` but verify), and (c) the HMAC header name + prefix format (likely `BTCPay-Sig: sha256=...` but the historical API also used `X-Btcpay-Sig` — pin the one that matches your version). Hallucinating an API field name here is the most likely failure mode of this step.

---

## Part 0 — Prerequisite: nested `WithTx` support in the transactor

Stop here before writing Parts A–G. The webhook-idempotency contract requires that `s.transactor.WithTx(ctx, func(txCtx) { ... s.subSvc.CreateFromPayment(txCtx, ...) ... })` runs the inner `CreateFromPayment` work inside the *same* transaction as the outer `Record`. `CreateFromPayment` itself wraps its body in `s.transactor.WithTx(ctx, fn)` (see `internal/billing/service.go` — `CreateFromPayment` at the `s.transactor.WithTx(...)` call), so the outer/inner relationship is nested by construction.

**The current `PgxTransactor.WithTx` does NOT support this.** It unconditionally calls `t.pool.BeginTx(ctx, ...)` and never checks `TxFromContext(ctx)`. With it as-is: the outer tx holds the `payment_events` row; the inner tx starts a *separate* transaction against the pool and commits the subscription independently. A failure between the inner commit and the outer commit leaves a subscription with no idempotency row — duplicate webhook re-creates the subscription. The idempotency invariant is silently broken.

Fix it first, in the same PR, with a passthrough:

```go
// internal/store/transactor.go
func (t *PgxTransactor) WithTx(ctx context.Context, fn func(ctx context.Context) error) error {
    // If a tx is already in flight on ctx, reuse it. The OUTER caller owns
    // commit/rollback — nested calls just run inside the existing scope.
    // Savepoints would be the gold-plated answer, but a passthrough is
    // sufficient here because Step 4's contract is "outer caller owns the tx".
    if existing := TxFromContext(ctx); existing != nil {
        return fn(ctx)
    }

    tx, err := t.pool.BeginTx(ctx, pgx.TxOptions{})
    if err != nil {
        return fmt.Errorf("store: begin tx: %w", err)
    }
    // ... rest of the existing body unchanged
}
```

Add a unit test in `internal/store/transactor_test.go` (or wherever the transactor's tests live): two nested `WithTx` calls, inner returns an error, assert the OUTER tx rolls back and nothing is persisted. Then a happy-path test: nested `WithTx`, both succeed, single commit observed.

Once Part 0 is committed (or staged with the rest of the PR), proceed to Part A.

---

## Part A — Payment events table + repo

**`migrations/00X_payment_events.up.sql`** (run `ls migrations/` and pick the next sequence number — at time of writing it's `003`):

```sql
CREATE TABLE IF NOT EXISTS payment_events (
    id          UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    provider    TEXT NOT NULL CHECK (provider IN ('stripe', 'btcpay')),
    event_id    TEXT NOT NULL,
    user_id     UUID REFERENCES users(id),
    plan_id     TEXT NOT NULL,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (provider, event_id)
);
CREATE INDEX IF NOT EXISTS idx_payment_events_user ON payment_events(user_id);
```

`down.sql`: `DROP TABLE IF EXISTS payment_events;`

**`internal/domain/models.go`** — add:

```go
type PaymentEvent struct {
    ID          uuid.UUID  `db:"id"           json:"id"`
    Provider    string     `db:"provider"     json:"provider"`
    EventID     string     `db:"event_id"     json:"event_id"`
    UserID      *uuid.UUID `db:"user_id"      json:"user_id,omitempty"`
    PlanID      string     `db:"plan_id"      json:"plan_id"`
    ProcessedAt time.Time  `db:"processed_at" json:"processed_at"`
}
```

**`internal/domain/repository.go`** — add:

```go
type PaymentEventRepository interface {
    // Record inserts a new event row. Returns ErrAlreadyExists on duplicate
    // (provider, event_id) — that's the unique constraint acting as the
    // idempotency lock. Callers wrap this in transactor.WithTx so the
    // event-row insert and the subscription mutation commit together.
    Record(ctx context.Context, event *PaymentEvent) error

    // IsProcessed is provided for diagnostic lookups (admin tooling, log
    // correlation). The webhook hot path MUST NOT branch on this — use
    // Record + ErrAlreadyExists instead, which is race-free.
    IsProcessed(ctx context.Context, provider, eventID string) (bool, error)
}
```

**`internal/store/payment_event_repo.go`** — follow existing repo conventions: `q(ctx)` helper, `pgx.RowToAddrOfStructByName`, unique-violation → `ErrAlreadyExists` translation via the existing `isUniqueViolation(err)` helper (see how `subscription_repo.go`'s `Create` uses it), parameterised SQL. **`internal/domain/mocks/payment_event_repository.go`** — repo-mock style (return zero values when Fn is nil, NOT the panic-on-unset style used by `TransportClientMock`).

Repository integration tests follow Step 2's testcontainers pattern.

---

## Part B — Stripe service (`internal/billing/stripe_service.go`)

Use `github.com/stripe/stripe-go@latest` (`go get`; whatever version is current — earlier drafts of this prompt pinned v76, which is now stale). Note the package import path: as of v76 it was `github.com/stripe/stripe-go/v76`; newer majors use a different path. Pin whatever `go get` resolves and stay on that line.

```go
type StripeService struct {
    secretKey     string
    webhookSecret string
    botUsername   string
    subSvc        *SubscriptionService
    eventRepo     domain.PaymentEventRepository
    transactor    domain.Transactor
    logger        zerolog.Logger
}

func NewStripeService(
    cfg config.StripeConfig,
    botUsername string,
    subSvc *SubscriptionService,
    eventRepo domain.PaymentEventRepository,
    transactor domain.Transactor,
    logger zerolog.Logger,
) *StripeService
```

**No `userRepo`** — neither method needs it. The webhook reads `user_id` from session metadata and hands it straight to `CreateFromPayment`; nothing reads the user row at the payment layer.

### `CreateCheckoutSession(ctx, userID uuid.UUID, planID string) (sessionURL string, err error)`

- Lookup `cents, ok := PlanPriceCents[planID]` — `!ok` → return error (unknown plan should never reach here, but defence-in-depth).
- Construct a `stripe.CheckoutSessionParams`:
  - `Mode`: `stripe.String(string(stripe.CheckoutSessionModePayment))` — one-time payment, not Stripe Subscriptions. We manage our own subscription state.
  - `LineItems`: one item with `PriceData` (no pre-created Price object), `Currency: "usd"`, `UnitAmount: stripe.Int64(cents)`, `ProductData.Name = "agVPN — " + planID`.
  - `Metadata`: `{"user_id": userID.String(), "plan_id": planID}` — this is how the webhook identifies the buyer.
  - `SuccessURL`: `https://t.me/{botUsername}?start=payment_success`.
  - `CancelURL`: `https://t.me/{botUsername}?start=payment_cancel`.
  - **`ExpiresAt: stripe.Int64(time.Now().Add(30 * time.Minute).Unix())`** — must match the bot message (`PaymentLinkMessage` says "expires in 30 minutes"). Stripe's minimum is 30 min, default 24 h; without setting this the bot is lying to the user.
- Call `session.New(params)` and return `session.URL`.

### `HandleWebhook(ctx context.Context, payload []byte, signature string) error`

```go
// pseudocode — the contract is load-bearing
event, err := webhook.ConstructEvent(payload, signature, webhookSecret)
if err != nil { return fmt.Errorf("stripe: verify signature: %w", domain.ErrWebhookSignature) }
if event.Type != "checkout.session.completed" { return nil } // ignore everything else

var session stripe.CheckoutSession
if err := json.Unmarshal(event.Data.Raw, &session); err != nil { return ... }
userID, planID, err := extractMetadata(session.Metadata)
if err != nil { return ... } // missing/malformed metadata is a hard error, not idempotent-success

return s.transactor.WithTx(ctx, func(txCtx context.Context) error {
    recErr := s.eventRepo.Record(txCtx, &domain.PaymentEvent{
        Provider: "stripe",
        EventID:  session.ID,
        UserID:   &userID,
        PlanID:   planID,
    })
    if errors.Is(recErr, domain.ErrAlreadyExists) {
        return nil // someone else got here first; idempotent no-op
    }
    if recErr != nil { return fmt.Errorf("stripe: record event: %w", recErr) }

    if _, err := s.subSvc.CreateFromPayment(txCtx, userID, planID, domain.PaymentProviderStripe, session.ID); err != nil {
        return fmt.Errorf("stripe: create subscription: %w", err) // rolls back Record → Stripe retries cleanly
    }
    return nil
})
```

Critical invariants:

1. **`Record` first, `CreateFromPayment` second, both in one tx.** The unique constraint is the lock. If `CreateFromPayment` fails (panic, DB error, transport-layer issue), the tx rolls back and Stripe's retry succeeds. The naive `IsProcessed → CreateFromPayment → Record` ordering doubles the subscription on a duplicate webhook — do not reintroduce it.
2. **A signature-verification failure returns `domain.ErrWebhookSignature`.** The HTTP layer in Part D translates this to 400; everything else is 500. Stripe retries 5xx but NOT 4xx — so a 400 must mean "genuinely don't retry."
3. **Never log raw payloads.** May contain PII or partial card data. Log `event.ID`, `event.Type`, `userID`, `planID` and that's it.

Add `domain.ErrWebhookSignature = errors.New("invalid webhook signature")` to `internal/domain/errors.go`.

---

## Part C — BTCPay service (`internal/billing/btcpay_service.go`)

**Do not use a BTCPay Go SDK** — the official one is not production-ready. Use `net/http` directly with a 10-second-timeout client.

**Before writing this file, verify against current BTCPay Server v1 docs** (context7 query):
- POST endpoint for invoice create (likely `/api/v1/stores/{storeId}/invoices` but confirm).
- Settled-invoice webhook event type (likely `InvoiceSettled`; older docs said `InvoicePaymentSettled` — verify).
- HMAC header name + value format. Both `BTCPay-Sig` and `X-Btcpay-Sig` have shipped historically; pin the one the current version sends.
- Whether `metadata` from invoice-create is echoed on the webhook payload, or whether you need to look it up via the invoice ID.

```go
type BTCPayService struct {
    baseURL       string
    apiKey        string
    storeID       string
    webhookSecret string
    botUsername   string
    httpClient    *http.Client
    subSvc        *SubscriptionService
    eventRepo     domain.PaymentEventRepository
    transactor    domain.Transactor
    logger        zerolog.Logger
}

func NewBTCPayService(
    cfg config.BTCPayConfig,
    webhookSecret string, // separate env var, see Part D
    botUsername string,
    subSvc *SubscriptionService,
    eventRepo domain.PaymentEventRepository,
    transactor domain.Transactor,
    logger zerolog.Logger,
) *BTCPayService
```

`httpClient` is a `&http.Client{Timeout: 10 * time.Second}` — same pattern as `MarzbanClient`. **No `userRepo`** (same rationale as StripeService).

### `CreateInvoice(ctx, userID uuid.UUID, planID string) (invoiceURL string, err error)`

- Compute `cents := PlanPriceCents[planID]`; convert to a decimal string with `fmt.Sprintf("%d.%02d", cents/100, cents%100)`. The string conversion is the *only* place floats touch — and we don't use floats here, we use integer division. Stays compliant with the int64-cents project rule.
- POST to `{baseURL}/api/v1/stores/{storeID}/invoices` with:
  ```json
  {
    "amount": "5.99",
    "currency": "USD",
    "metadata": {"user_id": "<UUID>", "plan_id": "1m"},
    "checkout": {
      "redirectURL": "https://t.me/<botUsername>?start=payment_success",
      "redirectAutomatically": true,
      "expirationMinutes": 30
    }
  }
  ```
- Header: `Authorization: token <apiKey>`, `Content-Type: application/json`.
- On non-2xx: read body, return `fmt.Errorf("btcpay: invoice create returned %d: %s", status, body)`.
- Return `response.checkoutLink` (field name to verify against docs).

### `HandleWebhook(ctx context.Context, payload []byte, sigHeader string) error`

- **HMAC verification:**
  ```go
  mac := hmac.New(sha256.New, []byte(s.webhookSecret))
  mac.Write(payload)
  expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
  if !hmac.Equal([]byte(expected), []byte(sigHeader)) {
      return fmt.Errorf("btcpay: %w", domain.ErrWebhookSignature)
  }
  ```
  Constant-time comparison only — `==` on strings leaks timing. Apply `strings.ToLower(sigHeader)` before the compare (or lowercase both sides): `hex.EncodeToString` returns lowercase hex, and some BTCPay versions ship the signature header in mixed case. A byte-equal failure on a correct HMAC because of case mismatch is the silent failure mode here.
- Unmarshal the payload to get `type`, `invoiceId`, `metadata.user_id`, `metadata.plan_id`. If `metadata` is NOT echoed on the webhook (verify in step C0), fall back to a GET against `/api/v1/stores/{storeID}/invoices/{invoiceId}` to fetch it.
- Only handle the settled-invoice event type (e.g. `InvoiceSettled`). All others → return nil.
- Same `transactor.WithTx` + `Record → CreateFromPayment` pattern as Stripe. Same critical invariants. `provider = "btcpay"`, `EventID = invoiceId`.

---

## Part D — Webhook HTTP server (`internal/webhook/server.go`)

Minimal `net/http`. No framework. Lives in `cmd/admin` — admin's binary becomes the public HTTP edge for this step, with two route-level concerns:

- `/health` and `/webhooks/*` — **public**, no auth (webhooks authenticate via payload signature).
- Future `/admin/*` routes — operator-only, will gate on auth middleware in a later step. Document this split in AGENTS.md so a future contributor doesn't add unauthenticated `/admin/*` routes by accident.

```go
type Server struct {
    port   int
    stripe *billing.StripeService
    btcpay *billing.BTCPayService
    logger zerolog.Logger
    srv    *http.Server
}

func New(port int, stripe *billing.StripeService, btcpay *billing.BTCPayService, logger zerolog.Logger) *Server
func (s *Server) Start() error                 // non-blocking; spawns the listener goroutine
func (s *Server) Stop(ctx context.Context) error // graceful — http.Server.Shutdown(ctx)
```

### Routes

| Method | Path | Behaviour |
|--------|------|-----------|
| `POST` | `/webhooks/stripe` | Read body via `io.LimitReader(r.Body, 65536)`. Read `Stripe-Signature` header. Call `stripeService.HandleWebhook(r.Context(), body, sig)`. Map error → status: `ErrWebhookSignature` → 400, any other non-nil → 500, nil → 200. Always respond JSON: `{"ok":true}` or `{"error":"..."}`. |
| `POST` | `/webhooks/btcpay` | Same shape; read `BTCPay-Sig` header (or whatever Part C0 pinned). |
| `GET` | `/health` | Returns `{"status":"ok"}` 200. |

**Why 65536:** matches the typical max webhook payload from both providers with margin; prevents memory exhaustion if a hostile client opens a connection and never closes it.

### `pkg/config/config.go` — add:

```go
type AdminConfig struct {
    Port                 int    `env:"ADMIN_PORT" env-default:"8080"`
    BotUsername          string `env:"TELEGRAM_BOT_USERNAME" env-required:"true"`
    BTCPayWebhookSecret  string `env:"BTCPAY_WEBHOOK_SECRET" env-required:"true"`
}
```

Plus in the top-level `Config` struct: `Admin AdminConfig`. Update `.env.example` and `deploy/docker-compose.yml`.

`TELEGRAM_BOT_USERNAME` is required because the bot username is needed at config-load time for Stripe/BTCPay return URLs; we can't wait for `c.Bot().Me.Username` here because the admin binary doesn't connect to Telegram.

**Drift risk:** this becomes a second source of truth for the bot username. The bot binary reads the live `c.Bot().Me.Username` at runtime (see `HandleReferral` building the share URL). Rename the bot in BotFather without updating `TELEGRAM_BOT_USERNAME` and payment redirects will point at the stale username while the referral share URL keeps working. Call this out in the AGENTS.md Step 6 block so a future operator catches it.

### `cmd/admin/main.go`

Mirror `cmd/bot/main.go`'s wiring style: build `pool`, `redisClient`, repos, services (`UserService`, `SubscriptionService`, the new `StripeService` + `BTCPayService` + `PaymentEventRepository`), then `webhook.New(...)`, `srv.Start()`, block on signal, `srv.Stop(ctx)`.

---

## Part E — Wire the bot payment flow (`internal/bot/handlers.go`)

Add two fields to `Handlers`:

```go
stripeSvc *billing.StripeService
btcpaySvc *billing.BTCPayService
```

Update `NewHandlers` and `cmd/bot/main.go` accordingly.

Replace `HandlePayMethodCallback`. The current stub sends `PaymentLinkPlaceholder`; the new version calls one of the two services and sends a real URL. Both branches reset state in a **`defer`** at the top of the function (load-bearing — see Step 5 design notes: an early error mid-function would otherwise pin the user in `StateAwaitingPayMethod`).

```go
func (h *Handlers) HandlePayMethodCallback(c telebot.Context) error {
    defer func() { _ = c.Respond() }()
    chatID := chatIDFromCtx(c)
    defer func() {
        if err := h.stateStore.Reset(context.Background(), chatID); err != nil {
            h.logger.Warn().Err(err).Int64("chat_id", chatID).Msg("reset state after pay-method")
        }
    }()

    cb := c.Callback()
    if cb == nil { return nil }

    state, err := h.stateStore.Get(context.Background(), chatID)
    if err != nil {
        // Redis errors are operator concerns, not "your session expired" —
        // keep them split so the user-facing copy matches the failure mode.
        h.logger.Warn().Err(err).Int64("chat_id", chatID).Msg("read pay-method state")
        return c.Send(GenericErrorMessage, htmlOpts)
    }
    if state.Key != StateAwaitingPayMethod || state.PlanID == "" {
        return c.Send(SessionExpiredMessage, MainMenu(), htmlOpts)
    }
    user := h.userFromCtx(c)
    if user == nil { return c.Send(GenericErrorMessage, htmlOpts) }

    method := strings.TrimSpace(cb.Data)
    var url string
    switch method {
    case PayStripe:
        url, err = h.stripeSvc.CreateCheckoutSession(context.Background(), user.ID, state.PlanID)
    case PayCrypto:
        url, err = h.btcpaySvc.CreateInvoice(context.Background(), user.ID, state.PlanID)
    default:
        h.logger.Warn().Str("method", method).Msg("unknown pay method")
        return c.Send(GenericErrorMessage, htmlOpts)
    }
    if err != nil {
        h.logger.Error().Err(err).Str("plan", state.PlanID).Str("method", method).Msg("create payment link")
        return c.Send(GenericErrorMessage, htmlOpts)
    }
    return c.Send(PaymentLinkMessage(method, state.PlanID), PaymentLinkKeyboard(method, url), htmlOpts)
}
```

### `internal/bot/messages.go` — add:

```go
// PaymentLinkMessage renders the lead-in for a generated payment URL. Pairs
// with PaymentLinkKeyboard, which carries the actual clickable URL button.
// The 30-minute expiry text MUST stay in sync with Stripe's
// CheckoutSessionParams.ExpiresAt and BTCPay's expirationMinutes (both
// pinned to 30 min in Part B/C).
func PaymentLinkMessage(method, planID string) string
```

### `internal/bot/keyboards.go` — add:

```go
// PaymentLinkKeyboard returns a single-row inline keyboard with a URL
// button (telebot.ReplyMarkup.URL — NOT m.Data). m.Data routes through
// the callback dispatcher and never opens the browser; m.URL is the
// "open in client" variant.
func PaymentLinkKeyboard(method, url string) *telebot.ReplyMarkup
```

The button label is method-dependent: `"💳 Complete Payment"` for Stripe, `"₿ Pay with Crypto"` for BTCPay. `m.URL(text, url)` produces a `Btn` whose `URL` field is set.

### Remove the now-dead `PaymentLinkPlaceholder` from `messages.go`

It was an intentional Step 5 stub. Step 6 replaces it. **Also remove `TestPaymentLinkPlaceholder_AnnouncesStub`** from `messages_test.go` — that test was a guard against accidentally promoting the stub; once the stub is gone, the guard is dead code.

**Ordering matters:** rewrite `HandlePayMethodCallback` FIRST (the new version no longer references `PaymentLinkPlaceholder`), THEN delete the function and its test in the same commit. Reverse order leaves `handlers.go` with a dangling call site and a compile failure mid-step.

---

## Part F — Workers (`internal/worker/`)

Both workers live in their own files under `internal/worker/`. The shared shutdown pattern is `done chan struct{}`, NOT `context.WithCancel` — simpler and sufficient for a ticker loop. Between items within one tick, do a non-blocking `select` to stay responsive to shutdown when the work list is long.

### Prerequisite: `SubscriptionService.ListExpiring` pass-through

`SubscriptionRepository.ListExpiring` exists today (Step 2) but `SubscriptionService` does NOT expose it — only `Expire(ctx, sub)` lives there. The worker as written calls `w.subSvc.ListExpiring(...)`, so add a one-line pass-through to `internal/billing/service.go` before writing the worker, to keep the worker's dependency on the service rather than the repo:

```go
// ListExpiring delegates to the subscription repository. Pass-through so
// the expiry worker depends on SubscriptionService — the same surface every
// other consumer of subscriptions already uses — rather than reaching into
// SubscriptionRepository directly.
func (s *SubscriptionService) ListExpiring(ctx context.Context, before time.Time) ([]*domain.Subscription, error) {
    return s.subs.ListExpiring(ctx, before)
}
```

The Part G `expirySource` interface in `internal/worker/` then has `*billing.SubscriptionService` as its concrete implementer for free.

### `internal/worker/expiry_checker.go`

```go
type ExpiryChecker struct {
    subSvc *billing.SubscriptionService
    logger zerolog.Logger
    done   chan struct{}
}

func NewExpiryChecker(subSvc *billing.SubscriptionService, logger zerolog.Logger) *ExpiryChecker
func (w *ExpiryChecker) Start()
func (w *ExpiryChecker) Stop()  // close(w.done), wait via wg
```

Run loop:

```go
ticker := time.NewTicker(jittered(time.Hour, 5*time.Minute))
defer ticker.Stop()
for {
    select {
    case <-w.done: return
    case <-ticker.C:
        // jitter the next tick too
        ticker.Reset(jittered(time.Hour, 5*time.Minute))
        subs, err := w.subSvc.ListExpiring(ctx, time.Now().UTC())
        if err != nil { logErr; continue }
        for _, sub := range subs {
            // CRITICAL: shutdown responsiveness mid-list.
            select {
            case <-w.done: return
            default:
            }
            if err := w.subSvc.Expire(ctx, sub); err != nil {
                w.logger.Error().Err(err).Str("sub_id", sub.ID.String()).Msg("expire subscription")
                continue // don't kill the loop on one bad row
            }
            w.logger.Info().Str("sub_id", sub.ID.String()).Msg("expired subscription")
        }
    }
}
```

`jittered(base, spread)` adds ±spread to base — prevents thundering herd if multiple worker instances run concurrently (which they shouldn't, but defence in depth).

**Note on `ListExpiring`:** the existing repo signature `ListExpiring(ctx, before time.Time) ([]*Subscription, error)` returns active subs whose `ends_at < before`. The worker uses `time.Now().UTC()` (Step 2's "UTC everywhere" convention) so any sub past its end-time becomes a target — and so logs/tests assert on UTC timestamps consistently.

### `internal/worker/referral_cron.go`

Same shape, ticker = 24h. Calls `referralSvc.ProcessRecurring(ctx)` once per tick. Logs the count of rewards granted at Info (extend `ProcessRecurring`'s return signature if needed, or count via repo).

### `cmd/worker/main.go`

Mirror `cmd/bot/main.go`'s wiring. Build the service graph (no Stripe/BTCPay needed here — workers don't process payments). Start both workers, block on signal, stop them in **reverse order**: referral cron first, expiry checker second (the expiry checker has more in-flight items per tick, so giving it the longer drain window helps).

---

## Part G — Tests

Follow the project's test conventions (Step 2 → testcontainers for repos; Step 3 → `httptest`/`http.RoundTripper` for clients; Step 4/5 → hand-rolled mocks for services).

**`internal/billing/stripe_service_test.go`** — use `stripe.SetBackend("api", &stripe.BackendImpl{URL: testServer.URL, ...})` to point the SDK at an `httptest.Server`. (This is the v76/v77 test-backend API; newer Stripe Go majors moved to a per-client injection model. Verify the incantation against whichever major `go get` actually resolves — don't copy-paste this verbatim without confirming.) Required cases:

- `TestCreateCheckoutSession_Success` — mock returns a session URL; service returns it; `ExpiresAt` is within ±5s of `now + 30min`.
- `TestHandleWebhook_ValidEvent_CreatesSubscription` — valid sig + `checkout.session.completed` → `CreateFromPayment` invoked exactly once with the metadata user_id/plan_id.
- `TestHandleWebhook_InvalidSignature` — `webhook.ConstructEvent` fails → returns `ErrWebhookSignature`.
- `TestHandleWebhook_Idempotent_RecordReturnsAlreadyExists` — first call succeeds; `eventRepo.RecordFn` returns `ErrAlreadyExists` on the second call; `CreateFromPayment` called only once total.
- `TestHandleWebhook_CreateFailureRollsBackEventRecord` — `CreateFromPayment` returns an error; verify `Record` was committed *only* if the tx succeeded (using a transactor mock that asserts on commit vs rollback).
- `TestHandleWebhook_UnknownEventType` — `event.Type = "customer.created"` → nil error, no Record, no CreateFromPayment.

**`internal/billing/btcpay_service_test.go`** — use `httptest.Server` + replace `httpClient.Transport`. Required cases:

- `TestCreateInvoice_Success` — server returns `{"checkoutLink": "https://btcpay/.../i/123"}`; service returns it. Request body asserts the amount is `"5.99"` for `Plan1Month` (cents-to-string conversion sanity).
- `TestHandleWebhook_ValidHMAC_InvoiceSettled` — correct HMAC + settled event → sub created.
- `TestHandleWebhook_InvalidHMAC` — wrong sig → `ErrWebhookSignature`.
- `TestHandleWebhook_NotSettledEvent` — `type = "InvoiceExpired"` → nil, no Record.
- `TestHandleWebhook_HMACComparisonIsConstantTime` — supply two sigs of identical length, verify the comparison path uses `hmac.Equal` (read the source via `go test -run ... -v` is insufficient — assert by mutating a single byte and verifying the rejection; this is a behavioural test, not an implementation test).

**`internal/worker/expiry_checker_test.go`** — inject a mock `*billing.SubscriptionService` is awkward (it's concrete); instead, give the worker access to its dependencies through an interface inside the worker package:

```go
type expirySource interface {
    ListExpiring(ctx context.Context, before time.Time) ([]*domain.Subscription, error)
    Expire(ctx context.Context, sub *domain.Subscription) error
}
```

`*billing.SubscriptionService` satisfies this implicitly; tests stub it. Required cases:

- `TestExpiryChecker_CallsExpireForEachExpiredSub` — mock returns 3 subs; manually trigger one iteration (factor the inner loop out as a private method); assert Expire called 3 times.
- `TestExpiryChecker_ContinuesAfterSingleExpireError` — first Expire returns an error; second and third still called.
- `TestExpiryChecker_StopReturnsBeforeFinishingList` — close `done` mid-iteration via the inner `select`; verify the loop exits without calling Expire on remaining items.

**`internal/webhook/server_test.go`** — HTTP-level tests with `httptest.NewServer`. Required cases:

- `TestStripeWebhookEndpoint_Returns400OnBadSig` — POST with bad signature → 400 + JSON error body.
- `TestStripeWebhookEndpoint_Returns500OnDownstreamError` — service returns a generic error → 500.
- `TestBTCPayWebhookEndpoint_Returns200OnValid` — valid HMAC → 200 `{"ok":true}`.
- `TestWebhookEndpoint_RejectsOversizedBody` — POST with 200KB body → reading via `io.LimitReader` truncates; signature verification fails on the truncated bytes → 400. (We don't test for 413 specifically — the LimitReader pattern silently truncates rather than rejecting; the signature failure is the load-bearing rejection.)
- `TestHealthEndpoint` — GET /health → 200 `{"status":"ok"}`.

---

## Quality requirements

- **Money is `int64` cents project-wide.** `PlanPriceCents` + `FormatUSD` are the only places amounts are computed/rendered. BTCPay's HTTP body uses a decimal string built from integer-division (`cents/100`, `cents%100`) — no floats.
- **Webhook idempotency is `Record → CreateFromPayment` inside `transactor.WithTx`.** The unique constraint on `(provider, event_id)` is the lock. Any other ordering is a bug.
- **Signature verification is constant-time.** Stripe via the official SDK function; BTCPay via `hmac.Equal`. No `==` on signatures.
- **`io.LimitReader(r.Body, 65536)` on every webhook route.** Prevents memory exhaustion.
- **Never log raw webhook payloads.** Log event IDs, user IDs, plan IDs only. PII / partial card data may be in the body.
- **Workers shutdown is `done chan struct{}` with a mid-loop `select-default` between items.** Not `context.WithCancel`.
- **Handlers never call `log.Fatal` or `os.Exit`.** `cmd/admin/main.go` and `cmd/worker/main.go` may, at boot only, via the existing `logger.Logger.Fatal` pattern.
- **The `defer` state-reset pattern from Step 5 carries over to `HandlePayMethodCallback`.** Reset is at the top of the function, not on the happy path.
- **`AGENTS.md` — append Step 6 block:**
  - Why webhook idempotency is `Record → CreateFromPayment` in a tx (not the naive `IsProcessed → ...` ordering, which is buggy).
  - `payment_events` table shape and what owns it.
  - Workers in `cmd/worker`, not bot goroutines; ticker pattern with jitter; `done chan` shutdown; mid-loop select-default for responsiveness.
  - Why no BTCPay SDK (their Go SDK isn't production-ready) and the context7 verification step before writing the client.
  - `cmd/admin` route split: public `/health` + `/webhooks/*` today; future `/admin/*` will gate on auth middleware.
  - Stripe checkout `ExpiresAt = 30min` must stay in sync with `PaymentLinkMessage` copy and with BTCPay's `expirationMinutes`.
  - Money rule reinforced: int64 cents, no floats anywhere — BTCPay's decimal string is the only conversion site.
