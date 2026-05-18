# Step 5 — Telegram Bot

> Paste this as the seed message in a fresh thread. It is self-contained:
> it names every contract from Steps 1–4 the implementer needs, calls out
> the two AGENTS.md rules most likely to be violated, and corrects four
> telebot.v3 API specifics that the original draft got wrong.

---

**Project context:** Go VPN service monorepo. Steps 1–4 complete. The Telegram bot is the sole user-facing interface.

**Library:** `gopkg.in/telebot.v3`. **Project rules:** see `AGENTS.md`. Two non-obvious constraints to honour:
- **Money is `int64` minor units (cents).** Never `float64`. (AGENTS.md §5)
- **The existing env var `TELEGRAM_BOT_TOKEN` binds to `TelegramConfig.BotToken`.** Do NOT rename it. New env vars in this step (`TELEGRAM_USE_WEBHOOK`, etc.) are *additions* — `.env.example` and `deploy/docker-compose.yml` must be updated in the same PR.

Key existing services and their signatures:
- `identity.UserService` — `RegisterOrGet(ctx, telegramID int64, username string, referralCode string) (*domain.User, bool, error)`, `GetByTelegramID(ctx, int64) (*domain.User, error)`
  - **Note:** when `referralCode != ""` and processing succeeds, `RegisterOrGet` returns `(user, wasCreated=true, nil)`; the referral edge is written inside the same tx. The handler can rely on `(wasCreated && referralCode != "")` to know the referral was recorded.
- `billing.SubscriptionService` — `GetActive(ctx, userID) (*domain.Subscription, error)`, `CreateFromPromo(ctx, userID, *domain.PromoCode) (*domain.Subscription, error)`, `CreateFromPayment(ctx, userID, planID string, provider, paymentRef) (*domain.Subscription, error)`
- `promotions.PromoService` — `RedeemCode(ctx, code string) (*domain.PromoCode, error)`, `GenerateUserCode(ctx, *domain.User) (*domain.PromoCode, error)`
- `promotions.ReferralService` — `ProcessMilestone(ctx, referrerUserID uuid.UUID) error`
- `transport.ProvisioningService` — `GetSubscriptionURLs(ctx, userID) ([]string, error)`
- `domain.DiscountType` — `DiscountTypeCreditDays`, `DiscountTypeTrialDays` (trial_days = full subscription, credit_days = referral tracking only)
- `billing.Plans` — `Plan1Month`, `Plan3Month`, `Plan6Month`, `Plan12Month` constants
- `domain.ErrNotFound`, `domain.ErrPromoInvalid`, `domain.ErrPromoExpired`, `domain.ErrPromoExhausted`

---

## Part A — Bot FSM state (`internal/bot/state.go`)

```go
type StateKey string

const (
    StateIdle               StateKey = "idle"
    StateAwaitingPromoCode  StateKey = "awaiting_promo_code"
    StateAwaitingPlanSelect StateKey = "awaiting_plan_select"
    StateAwaitingPayMethod  StateKey = "awaiting_pay_method"
)

type ConversationState struct {
    Key    StateKey `json:"key"`
    PlanID string   `json:"plan_id,omitempty"` // carried between plan-select and pay-method steps
}
```

`StateStore` wraps `*redis.Client`:
- `Get(ctx, chatID int64) (*ConversationState, error)` — returns `&ConversationState{Key: StateIdle}` if key missing (never returns `ErrNotFound` to callers)
- `Set(ctx, chatID int64, state *ConversationState) error` — TTL 10 minutes, key = `bot:state:{chatID}`
- `Reset(ctx, chatID int64) error` — deletes the key (missing key is not an error)

---

## Part B — Middleware (`internal/bot/middleware.go`)

Three middleware functions for `telebot.v3`. In v3 a middleware is `func(telebot.HandlerFunc) telebot.HandlerFunc`; to abort the chain, return `nil` without calling `next(c)`. **Do NOT use `StopReplyingTo` — it does not exist in v3.**

1. **`AutoRegister(userSvc *identity.UserService, logger zerolog.Logger) telebot.MiddlewareFunc`**
   - If `c.Sender() == nil`, call `next(c)` (channel posts, etc.) — don't try to register.
   - Extract `telegramID` and `username` from `c.Sender()`.
   - Call `userSvc.RegisterOrGet` with empty referral code (referral code is parsed by `HandleStart` from the `/start` payload, not from middleware).
   - On success: store `*domain.User` in telebot context via `c.Set("user", user)` and call `next(c)`.
   - On error: log at Error level, send `messages.GenericErrorMessage`, return `nil` (do not call `next`).

2. **`RecoverPanic(logger zerolog.Logger) telebot.MiddlewareFunc`**
   - `defer recover()` around `next(c)`.
   - On panic: log Error with stack trace (`debug.Stack()`), send `messages.PanicMessage` to the user, return `nil`.
   - Never re-panic.

3. **`RateLimit(rdb *redis.Client, limit int, window time.Duration) telebot.MiddlewareFunc`**
   - Key: `bot:rl:{chatID}`. Use `INCR` then `EXPIRE` on the first hit (`if count == 1 { EXPIRE }`). Defaults: `limit=20`, `window=1*time.Minute`.
   - If `count > limit`: send `messages.RateLimitedMessage`, return `nil`.
   - Redis failure: log and **fail-open** (call `next(c)`). Rate-limiting is not a security boundary; a Redis outage shouldn't take the bot down.

---

## Part C — Handlers (`internal/bot/handlers.go`)

```go
type Handlers struct {
    userSvc         *identity.UserService
    subSvc          *billing.SubscriptionService
    promoSvc        *promotions.PromoService
    referralSvc     *promotions.ReferralService
    provisioningSvc *transport.ProvisioningService
    stateStore      *StateStore
    logger          zerolog.Logger
}
```

**`HandleStart(c telebot.Context) error`**
- Read deep-link payload via `c.Message().Payload` (the part after `/start `).
- If non-empty: call `userSvc.RegisterOrGet(ctx, telegramID, username, payload)`.
  - On `ErrPromoInvalid`: send `messages.InvalidReferralWelcome`, then `RegisterOrGet` again with empty code to actually create the user, then send `MainMenu`.
  - On success with `wasCreated=true && payload != ""`: send `messages.WelcomeReferredMessage`.
  - On success with `wasCreated=true && payload == ""`: send `messages.WelcomeMessage`.
  - On success with `wasCreated=false`: send `messages.WelcomeBackMessage`.
- Always end by sending `MainMenu`.
- Note: the `AutoRegister` middleware **already created** the user with no referral. `HandleStart` must skip the middleware-created user when a payload is present and bind the referral itself. Implementation hint: have `AutoRegister` set a flag `c.Set("just_registered", true)` when `wasCreated == true`; `HandleStart` reads it to decide whether to recreate.
  - *Alternative:* skip `AutoRegister` for `/start` specifically (telebot allows per-route middleware via `b.Handle("/start", h.HandleStart, skipAutoRegister)`). Pick one; document the choice in `AGENTS.md`.

**`HandleStatus(c telebot.Context) error`**
- `user := c.Get("user").(*domain.User)`.
- `sub, err := subSvc.GetActive(ctx, user.ID)`.
- `ErrNotFound` → send `messages.NoSubscriptionMessage` + `BuyMenu`.
- Active → send `messages.StatusMessage(sub)` + `MainMenu`.

**`HandleMyConfig(c telebot.Context) error`**
- `urls, err := provisioningSvc.GetSubscriptionURLs(ctx, user.ID)`.
- Empty slice → send `messages.NoConfigMessage`.
- For each URL: `c.Send("<code>"+url+"</code>", telebot.ModeHTML)` so the user can tap-to-copy.
- After URLs: send `messages.ConfigInstructions`.

**`HandleReferral(c telebot.Context) error`**
- `code, err := promoSvc.GenerateUserCode(ctx, user)`.
- `refs, days, err := referralSvc.GetStats(ctx, user.ID)`. **Add this method to `ReferralService`** — calls `referrals.CountConvertedByReferrer` + `rewards.SumGrantedDaysByUserID`. Update the mocks. The brief in Step 4 already requires the underlying repo methods.
- Build share URL: `https://t.me/{botUsername}?start={code}`. Bot username comes from `c.Bot().Me.Username`.
- Send `messages.ReferralMessage(code.Code, shareURL, refs, days)`.

**`HandleRedeemCode(c telebot.Context) error`**
- `stateStore.Set(ctx, chatID, &ConversationState{Key: StateAwaitingPromoCode})`.
- Send `messages.EnterPromoCodePrompt`.

**`HandleTextMessage(c telebot.Context) error`** — catch-all for plain text
- Load current state; on `StateAwaitingPromoCode` delegate to `handlePromoCodeInput(c, c.Text())`. Anything else: send `MainMenu`.

**`handlePromoCodeInput(c telebot.Context, code string) error`** (private)
- Trim and uppercase input.
- `pc, err := promoSvc.RedeemCode(ctx, code)`. Map errors:
  - `ErrPromoInvalid` → `messages.PromoNotFoundMessage`
  - `ErrPromoExpired` → `messages.PromoExpiredMessage`
  - `ErrPromoExhausted` → `messages.PromoExhaustedMessage`
- On success: branch on `pc.DiscountType`:
  - `DiscountTypeCreditDays` → `messages.PromoIsReferralTrackingMessage` (these aren't redeemable as subscriptions)
  - `DiscountTypeTrialDays` → `subSvc.CreateFromPromo(ctx, user.ID, pc)`, then send `messages.PromoRedeemedMessage(sub)`.
- Always: `stateStore.Reset(ctx, chatID)`.

**`HandleBuy(c telebot.Context) error`**
- Send plan keyboard (Part D). `stateStore.Set(ctx, chatID, &ConversationState{Key: StateAwaitingPlanSelect})`.

**`HandlePlanCallback(c telebot.Context) error`**
- Parse `c.Callback().Data` — convention: `"plan:1m"`. Reject if format invalid or planID unknown (`billing.PlanDuration` returns error).
- Persist `PlanID` in state, transition to `StateAwaitingPayMethod`.
- Send pay-method keyboard.
- Always call `c.Respond()` to ack the callback (clears Telegram's loading spinner).

**`HandlePayMethodCallback(c telebot.Context) error`**
- Parse `c.Callback().Data` — convention: `"pay:stripe"` or `"pay:crypto"`.
- Load `PlanID` from state. If state has expired (idle), send `messages.SessionExpiredMessage` and abort.
- **Step 6 stub:** send `messages.PaymentLinkPlaceholder(planID, method)` — the real payment URL comes in the next step. This is an *intentional, documented* stub; mark it as such in the message text so users understand.
- `stateStore.Reset(ctx, chatID)`. `c.Respond()`.

---

## Part D — Keyboards and messages (`internal/bot/keyboards.go`, `internal/bot/messages.go`)

Telebot v3 inline keyboards are **built imperatively**:

```go
func MainMenu() *telebot.ReplyMarkup {
    m := &telebot.ReplyMarkup{}
    btnStatus := m.Data("📊 Status", "menu", "status")
    btnConfig := m.Data("🔒 My VPN Config", "menu", "config")
    // ... etc.
    m.Inline(m.Row(btnStatus, btnConfig), m.Row(btnReferral, btnBuy), m.Row(btnRedeem))
    return m
}
```

Each `m.Data(text, unique, data...)` produces a `telebot.Btn` whose callback can be routed with `b.Handle(&btn, handler)` (matched by `Unique` field) OR caught by a single dispatcher that reads `c.Callback().Unique` + `Data`. **Pick the dispatcher pattern for parameterized callbacks** (plans, pay methods) — it scales without one Handle call per option.

`keyboards.go` exports:
- `MainMenu() *telebot.ReplyMarkup`
- `BuyMenu() *telebot.ReplyMarkup` (single "💳 Buy Subscription" button + back)
- `PlanKeyboard() *telebot.ReplyMarkup` — reads `billing.PlanPriceCents` for labels
- `PayMethodKeyboard() *telebot.ReplyMarkup`
- `BackButton telebot.Btn` (shared)

**Add to `internal/billing/plans.go`:**

```go
// PlanPriceCents maps plan ID to price in USD minor units (cents).
// Money is int64 cents project-wide — see AGENTS.md §5.
var PlanPriceCents = map[string]int64{
    Plan1Month:  599,   // $5.99
    Plan3Month:  1499,  // $14.99
    Plan6Month:  2499,  // $24.99
    Plan12Month: 3999,  // $39.99
}

// FormatUSD renders cents as "$X.YZ" for display.
func FormatUSD(cents int64) string { ... }
```

`messages.go` — all user-facing strings as `const` or formatter functions. Zero string literals in handlers. Use HTML parse mode everywhere; HTML-escape any user-supplied substring (`html.EscapeString`).

Required constants/functions:
- `WelcomeMessage`, `WelcomeBackMessage`, `WelcomeReferredMessage`, `InvalidReferralWelcome`
- `GenericErrorMessage`, `PanicMessage`, `RateLimitedMessage`, `SessionExpiredMessage`
- `NoSubscriptionMessage`, `NoConfigMessage`, `EnterPromoCodePrompt`, `ConfigInstructions`
- `PromoNotFoundMessage`, `PromoExpiredMessage`, `PromoExhaustedMessage`, `PromoIsReferralTrackingMessage`
- `StatusMessage(sub *domain.Subscription) string`
- `ReferralMessage(code, shareURL string, referrals, daysGranted int) string`
- `PromoRedeemedMessage(sub *domain.Subscription) string`
- `PaymentLinkPlaceholder(planID, method string) string` — must include "Step 6 stub: payment integration coming soon" so neither operators nor users mistake it for a real link.

---

## Part E — Bot setup and routing (`internal/bot/bot.go`)

**Config additions** (`pkg/config/config.go`) — ADD to existing `TelegramConfig`, do NOT rename `BotToken`:

```go
type TelegramConfig struct {
    BotToken    string `env:"TELEGRAM_BOT_TOKEN" env-required:"true"`        // existing
    UseWebhook  bool   `env:"TELEGRAM_USE_WEBHOOK" env-default:"false"`     // new
    WebhookURL  string `env:"TELEGRAM_WEBHOOK_URL"`                          // new; required when UseWebhook
    WebhookPort int    `env:"TELEGRAM_WEBHOOK_PORT" env-default:"8443"`     // new
}
```

Add the three new vars to `.env.example` and `deploy/docker-compose.yml`. `MustLoad` should refuse to start if `UseWebhook=true && WebhookURL==""` — fail-fast at boot, not at the first incoming update.

```go
type Bot struct {
    tbot     *telebot.Bot
    handlers *Handlers
    logger   zerolog.Logger
}

func New(cfg config.TelegramConfig, h *Handlers, rdb *redis.Client, logger zerolog.Logger) (*Bot, error)
// - Construct telebot.Settings with telebot.LongPoller{Timeout: 10s} or
//   telebot.Webhook{Listen: ":"+port, Endpoint: &telebot.WebhookEndpoint{PublicURL: cfg.WebhookURL}}
// - Apply middleware in order: RecoverPanic → RateLimit → AutoRegister
//   (panic recovery wraps everything; rate limiting before user lookup
//    so a flooder can't exhaust the user-creation path)
// - Wire routes:
//     /start, /status, /config, /referral, /redeem, /buy → corresponding handler
//     telebot.OnText → HandleTextMessage
//     dispatcher handler for "menu:*", "plan:*", "pay:*" callbacks

func (b *Bot) Start()  // blocking; b.tbot.Start()
func (b *Bot) Stop()   // graceful; b.tbot.Stop()
```

**`cmd/bot/main.go`:** replace the placeholder `<-ctx.Done()` so the bot runs. The pattern:

```go
botSvc, err := bot.New(cfg.Telegram, handlers, redisClient, zl)
// ...
go botSvc.Start()
<-ctx.Done()
botSvc.Stop()
```

---

## Part F — Tests (`internal/bot/handlers_test.go`)

No external testing framework. Hand-roll a `fakeContext` that **embeds `telebot.Context`** so unimplemented methods nil-panic (matches the project's panic-on-unset-mock convention from `TransportClientMock`). The fake records calls to `Send`, `Reply`, `Respond` and exposes them via accessor methods.

Required test cases:
- `TestHandleStart_NoReferral` — `MainMenu` sent, no `RegisterOrGet` referral path
- `TestHandleStart_WithValidReferral` — `RegisterOrGet` invoked with payload, `WelcomeReferredMessage` sent
- `TestHandleStart_WithInvalidReferral` — `ErrPromoInvalid` → `InvalidReferralWelcome` sent + user still created
- `TestHandleStatus_ActiveSub` — `StatusMessage` formatter contents asserted (days remaining math)
- `TestHandleStatus_NoSub` — `NoSubscriptionMessage` + `BuyMenu` sent
- `TestHandlePromoCodeInput_ValidTrialCode` — `CreateFromPromo` invoked, success message sent, state reset
- `TestHandlePromoCodeInput_Exhausted` — `PromoExhaustedMessage`, state reset
- `TestHandlePromoCodeInput_ReferralCodeRejected` — `DiscountTypeCreditDays` → `PromoIsReferralTrackingMessage`
- `TestRateLimit_Blocks` — 21st request inside the window gets throttled (use miniredis)
- `TestStateStore_GetMissingReturnsIdle` — missing key returns `StateIdle`, no error (use miniredis)
- `TestFormatUSD` — `599 → "$5.99"`, `3999 → "$39.99"`, `100 → "$1.00"` (cents math sanity)

---

## Quality requirements

- All user-facing strings in `messages.go` — **zero** string literals in handler files
- All keyboard construction in `keyboards.go` — handlers never build `*telebot.ReplyMarkup` inline
- HTML parse mode everywhere; HTML-escape user-supplied substrings
- Handlers never call `log.Fatal` or `os.Exit`; errors → log + user-facing message + return `nil`
- `internal/bot/` must not import `internal/store/` directly — wire services in `cmd/bot/main.go`
- **Money is `int64` cents project-wide.** `PlanPriceCents` + `FormatUSD`, never `float`.
- `ReferralService.GetStats(ctx, userID) (refs int, days int, err error)` added; mock updated
- `AGENTS.md` — append Step 5 block:
  - FSM-in-Redis pattern (10-min TTL, key shape, fail-soft on Redis outage for rate-limit)
  - Middleware chain order and why (`RecoverPanic → RateLimit → AutoRegister`)
  - The `/start` referral-vs-AutoRegister tension and the resolution chosen
  - Webhook vs polling config; `MustLoad` fail-fast when `UseWebhook=true && WebhookURL==""`
  - **Step 6 stub** rationale: `PaymentLinkPlaceholder` is intentional, marked in user-visible text, removed in Step 6
  - Project rule reinforced: money is `int64` cents, `PlanPriceCents` is the catalogue
